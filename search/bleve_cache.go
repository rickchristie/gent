package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/index/scorch"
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

// WithBlevePersistentCache uses Scorch storage. One index owns Path until Close.
// An index from another engine needs a complete Sync before it can serve searches.
func WithBlevePersistentCache(config BleveCacheConfig) BleveOption {
	return func(c *bleveConfig) { c.cache = &config }
}

type bleveStore struct {
	lock     *flock.Flock
	path     string
	mapping  mapping.IndexMapping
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
	key := fmt.Appendf(fields, " gent-bleve-v2 %s %q %t", scorch.Name, cfg.IndexVersion, canSkip)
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
		path: filepath.Join(path, "gent-bleve"), mapping: m, identity: sha256.Sum256(key), lock: lock,
	}, nil
}

func (s *bleveStore) receipt(revision generation, docs int) []byte {
	data := append([]byte(nil), s.identity[:]...)
	data = append(data, revision[:]...)
	return binary.LittleEndian.AppendUint64(data, uint64(docs))
}

func (s *bleveStore) create() (bleve.Index, error) {
	if s.exists {
		if err := s.clear(); err != nil {
			return nil, err
		}
	}
	idx, err := newScorchIndex(s.path, s.mapping)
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
	compatible, latest, err := s.verify(ctx)
	if err != nil || !compatible {
		if errors.Is(err, os.ErrNotExist) {
			err = errors.Join(errBleveDamage, err)
		}
		return nil, none, nil, err
	}
	idx, err := bleve.Open(s.path)
	if err != nil {
		return nil, none, nil, fmt.Errorf("%w: open: %w", errBleveDamage, err)
	}
	rev, docs, err := s.read(ctx, idx, latest)
	if err != nil || docs == nil {
		return nil, none, nil, errors.Join(err, idx.Close())
	}
	return idx, rev, docs, nil
}

func (s *bleveStore) read(ctx context.Context, idx bleve.Index, latest []byte) (
	revision generation, docs map[string]cacheDigest, err error,
) {
	record, err := idx.GetInternal(catalogKey)
	if err != nil {
		return revision, nil, err
	}
	if latest != nil && !bytes.Equal(record, latest) {
		return revision, nil, fmt.Errorf("%w: Scorch opened an older catalog", errBleveDamage)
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
