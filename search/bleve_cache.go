package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/index/upsidedown"
	"github.com/blevesearch/bleve/v2/index/upsidedown/store/boltdb"
	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/gofrs/flock"
)

// BleveCacheConfig identifies one persistent lexical catalog.
type BleveCacheConfig struct {
	// Path is a private local directory. The index can contain the entire source text.
	Path string
	// IndexVersion identifies the adapter's conversion and fingerprint rules.
	// Change it when those rules change. Gent checks the mapping separately.
	IndexVersion string
}

// WithBlevePersistentCache uses native Bleve storage. One index owns Path until Close.
func WithBlevePersistentCache(config BleveCacheConfig) BleveOption {
	return func(c *bleveConfig) { c.cache = &config }
}

type bleveStore struct {
	lock     *flock.Flock
	path     string
	identity cacheDigest
	exists   bool
	active   bool
}

var catalogKey = []byte("gent:catalog")
var errBleveDamage = errors.New("search: damaged Bleve catalog")

func fingerprintKey(id string) []byte { return []byte("gent:fingerprint:" + id) }

func openBleveStore(
	cfg BleveCacheConfig, m mapping.IndexMapping, canSkip bool,
) (*bleveStore, error) {
	if cfg.Path == "" || cfg.IndexVersion == "" {
		return nil, errors.New("search: Bleve cache Path and IndexVersion are required")
	}
	fields, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("search: encode Bleve mapping: %w", err)
	}
	key := fmt.Appendf(fields, " gent-bleve-v1 %q %t", cfg.IndexVersion, canSkip)
	path, err := filepath.Abs(cfg.Path)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(path, "gent-bleve.lock"), flock.SetPermissions(0600))
	held, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("search: lock Bleve cache: %w", err)
	}
	if !held {
		return nil, fmt.Errorf("search: Bleve cache %q already has a writer", path)
	}
	return &bleveStore{
		path: filepath.Join(path, "gent-bleve"), identity: sha256.Sum256(key), lock: lock,
	}, nil
}

func (s *bleveStore) receipt(revision generation, docs int) []byte {
	data := append([]byte(nil), s.identity[:]...)
	data = append(data, revision[:]...)
	return binary.LittleEndian.AppendUint64(data, uint64(docs))
}

func (s *bleveStore) create(m mapping.IndexMapping) (bleve.Index, error) {
	// Only replace Gent's own files. Never recursively delete an application path.
	if s.exists {
		for _, name := range []string{"checksum", "index_meta.json", "store"} {
			err := os.Remove(filepath.Join(s.path, name))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
	}
	// The same index type as NewMemOnly preserves scoring and term locations.
	// Bolt commits the document changes and private metadata as one durable batch.
	idx, err := bleve.NewUsing(s.path, m, upsidedown.Name, boltdb.Name, nil)
	if err != nil {
		return nil, fmt.Errorf("search: create Bleve catalog: %w", err)
	}
	if err := os.Chmod(filepath.Join(s.path, "index_meta.json"), 0600); err != nil {
		return nil, errors.Join(err, idx.Close())
	}
	return idx, nil
}

func (s *bleveStore) open(ctx context.Context) (
	bleve.Index, generation, map[string]cacheDigest, error,
) {
	var none generation
	info, err := os.Lstat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.exists = false
		return nil, none, nil, nil
	}
	if err != nil {
		return nil, none, nil, err
	}
	if !info.IsDir() {
		return nil, none, nil, errors.New("search: Bleve catalog path must be a local directory")
	}
	s.exists = true
	if err := s.verify(ctx); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = errors.Join(errBleveDamage, err)
		}
		return nil, none, nil, err
	}
	idx, err := bleve.Open(s.path)
	if err != nil {
		return nil, none, nil, fmt.Errorf("%w: open: %w", errBleveDamage, err)
	}
	rev, docs, err := s.read(ctx, idx)
	if err != nil || docs == nil {
		return nil, none, nil, errors.Join(err, idx.Close())
	}
	return idx, rev, docs, nil
}

func (s *bleveStore) read(ctx context.Context, idx bleve.Index) (
	revision generation, docs map[string]cacheDigest, err error,
) {
	record, err := idx.GetInternal(catalogKey)
	if err != nil {
		return revision, nil, err
	}
	if len(record) != sha256.Size+len(revision)+8 {
		return revision, nil, errBleveDamage
	}
	if cacheDigest(record) != s.identity {
		return revision, nil, nil
	}
	revision = generation(record[sha256.Size:])
	count := binary.LittleEndian.Uint64(record[sha256.Size+len(revision):])
	advanced, err := idx.Advanced()
	if err != nil {
		return revision, nil, err
	}
	reader, err := advanced.Reader()
	if err != nil {
		return revision, nil, err
	}
	defer func() { err = errors.Join(err, reader.Close()) }()
	ids, err := reader.DocIDReaderAll()
	if err != nil {
		return revision, nil, err
	}
	defer func() { err = errors.Join(err, ids.Close()) }()
	docs = make(map[string]cacheDigest)
	for {
		if err := ctx.Err(); err != nil {
			return revision, nil, err
		}
		key, err := ids.Next()
		if err != nil {
			return revision, nil, err
		}
		if key == nil {
			break
		}
		id, err := reader.ExternalID(key)
		if err != nil {
			return revision, nil, err
		}
		raw, err := reader.GetInternal(fingerprintKey(id))
		if err != nil {
			return revision, nil, err
		}
		if len(raw) != sha256.Size {
			return revision, nil, errBleveDamage
		}
		docs[id] = cacheDigest(raw)
	}
	if uint64(len(docs)) != count || revision == (generation{}) {
		return revision, nil, errBleveDamage
	}
	return revision, docs, nil
}

// Bolt protects transaction boundaries. Check the closed files too, since a damaged
// posting list can leave the document count and the fingerprints unchanged. Hash once
// on shutdown and startup, never on the single-document update path.
func (s *bleveStore) checksum(ctx context.Context) ([]byte, error) {
	digest := sha256.New()
	buf := make([]byte, 64<<10)
	for _, name := range []string{"index_meta.json", "store"} {
		path := filepath.Join(s.path, name)
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return nil, errBleveDamage
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		for err == nil {
			if err = ctx.Err(); err != nil {
				break
			}
			var n int
			n, err = file.Read(buf)
			digest.Write(buf[:n])
		}
		if err == io.EOF {
			err = nil
		}
		if err = errors.Join(err, file.Close()); err != nil {
			return nil, err
		}
	}
	return digest.Sum(nil), nil
}

func (s *bleveStore) verify(ctx context.Context) error {
	path := filepath.Join(s.path, "checksum")
	expected, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	digest, err := s.checksum(ctx)
	if err != nil {
		return err
	}
	// After an unclean exit, Bolt recovers the last commit. The native receipt
	// and per-document fingerprints must still pass all checks in read.
	if expected == nil {
		return nil
	}
	if !bytes.Equal(expected, digest) {
		return errBleveDamage
	}
	return os.Remove(path)
}

func (s *bleveStore) close() error {
	var err error
	if s.active {
		var digest []byte
		digest, err = s.checksum(context.Background())
		if err == nil {
			err = os.WriteFile(filepath.Join(s.path, "checksum"), digest, 0600)
		}
	}
	return errors.Join(err, s.lock.Close())
}
