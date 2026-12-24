package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/blevesearch/bleve/v2/index/scorch"
)

// Bleve.Open selects its engine from index_meta.json. Check it before opening anything.
// In particular, the storage label alone cannot distinguish Scorch from UpsideDown.
func (s *bleveStore) verify(ctx context.Context) (compatible bool, latest []byte, err error) {
	meta, err := s.readFile("index_meta.json")
	if err != nil {
		return false, nil, err
	}
	var engine struct {
		Type string `json:"index_type"`
	}
	if err := json.Unmarshal(meta, &engine); err != nil {
		return false, nil, fmt.Errorf("%w: read index type: %w", errBleveDamage, err)
	}
	if engine.Type == "" {
		return false, nil, errBleveDamage
	}
	if engine.Type != scorch.Name {
		return false, nil, nil
	}

	expected, err := s.readFile("checksum")
	if errors.Is(err, os.ErrNotExist) {
		latest, err = s.latestReceipt(ctx)
		return err == nil, latest, err
	}
	if err != nil {
		return false, nil, err
	}
	digest, err := s.checksum(ctx)
	if err != nil {
		return false, nil, err
	}
	if !bytes.Equal(expected, digest) {
		return false, nil, errBleveDamage
	}
	// Scorch can merge segments as soon as it opens. Only a closed index has a stable checksum.
	return true, nil, os.Remove(filepath.Join(s.path, "checksum"))
}

func (s *bleveStore) readFile(name string) ([]byte, error) {
	path := filepath.Join(s.path, name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errBleveDamage
	}
	return os.ReadFile(path)
}

// After a worker exit there is no shutdown checksum. Scorch can skip an unreadable snapshot
// and open an older one. Get the newest committed receipt first so read can detect a rollback.
func (s *bleveStore) latestReceipt(ctx context.Context) ([]byte, error) {
	if _, err := s.storeFiles(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	points, err := scorch.RollbackPoints(filepath.Join(s.path, "store"))
	if err != nil {
		return nil, fmt.Errorf("%w: read Scorch snapshots: %w", errBleveDamage, err)
	}
	if len(points) == 0 || points[0].GetInternal(catalogKey) == nil {
		return nil, errBleveDamage
	}
	return points[0].GetInternal(catalogKey), ctx.Err()
}

// Only touch native files. In particular, do not follow links or let Scorch's orphan
// cleanup remove an unrelated .zap file. ReadDir returns names in deterministic order.
func (s *bleveStore) storeFiles() ([]string, error) {
	dir := filepath.Join(s.path, "store")
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errBleveDamage
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || (name != "root.bolt" && !scorchSegment(name)) {
			return nil, fmt.Errorf("%w: unexpected Scorch file %q", errBleveDamage, name)
		}
		names = append(names, filepath.Join("store", name))
	}
	return names, nil
}

func scorchSegment(name string) bool {
	id, ok := strings.CutSuffix(name, ".zap")
	return ok && len(id) >= 12 && len(id) <= 16 && strings.Trim(id, "0123456789abcdef") == ""
}

// Replace native files only after a complete catalog passes preflight.
// Never recursively delete a directory supplied by the application.
func (s *bleveStore) clear() error {
	dir := filepath.Join(s.path, "store")
	info, err := os.Lstat(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var files []string
	if info != nil && !info.Mode().IsRegular() {
		files, err = s.storeFiles()
		if err != nil {
			return err
		}
	}
	for _, name := range append(files, "store", "index_meta.json", "checksum") {
		err := os.Remove(filepath.Join(s.path, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Hash the complete closed index, including filenames and boundaries. A damaged posting
// list can leave the catalog receipt and all document fingerprints intact. Do this once
// at shutdown and startup. Individual updates must not scan the whole catalog.
func (s *bleveStore) checksum(ctx context.Context) ([]byte, error) {
	names, err := s.storeFiles()
	if err != nil {
		return nil, err
	}
	digest := sha256.New()
	buf := make([]byte, 64<<10)
	for _, name := range append(names, "index_meta.json") {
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
		fmt.Fprintf(digest, "%s:%d:", filepath.ToSlash(name), info.Size())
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
