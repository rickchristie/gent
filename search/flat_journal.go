package search

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// The first frame is a full catalog. Each later frame names the previous checksum
// and contains only deletions, replacements and new vectors. A separate head makes
// truncation at an exact frame boundary detectable. An interrupted commit can
// require a rebuild. These files are disposable, unlike the durable run archive.
const journalHeader = "GentFlatIndex\x02"

type cachePosition struct {
	exists   bool
	head     cacheDigest
	size     int
	baseSize int
	modified os.FileInfo
}

func (b *flatBuild[Doc]) persistChanges(ctx context.Context, full *cachedCatalog) error {
	c := b.index.cache
	path := filepath.Join(c.config.Path, cacheFileName)
	current := false
	if old := c.file.modified; old != nil && !c.dirty && !b.rebuild {
		info, err := os.Stat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		current = err == nil && os.SameFile(info, old) && info.Size() == old.Size() &&
			info.ModTime() == old.ModTime()
	}
	if current && b.base.revision == b.patch.revision {
		return ctx.Err()
	}
	// Bound startup replay and reclaim deleted records. Keep the original Swap
	// replacement behavior. A tight MaxBytes can also force earlier compaction.
	compact := c.file.size-c.file.baseSize >= max(c.file.baseSize, 64<<10)
	if current && !compact && b.operation != swapCatalog {
		err := c.appendFrame(ctx, path, b.patch, b.removed)
		if !errors.Is(err, errCacheSize) {
			return err
		}
	}
	if full == nil {
		var err error
		full, err = b.snapshot(ctx)
		if err != nil {
			return err
		}
	}
	return c.replace(ctx, path, full)
}

func (c *FlatIndexCache) replace(
	ctx context.Context, path string, full *cachedCatalog,
) (err error) {
	tmp := path + ".tmp"
	// The directory has one writer. Reclaim the reserved temporary name after a
	// crash. Exclusive creation prevents following a link or overwriting the cache.
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("search: clean interrupted cache write: %w", err)
	}
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("search: create cache: %w", err)
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("search: publish cache: %w", errors.Join(err, os.Remove(tmp)))
		}
	}()
	pos := cachePosition{size: len(journalHeader) + sha256.Size}
	_, err = file.WriteString(journalHeader)
	if err == nil {
		err = pos.write(ctx, file, full, nil, c.config.MaxBytes)
	}
	if err = errors.Join(err, file.Close(), ctx.Err()); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	pos.baseSize = pos.size
	c.file = pos
	return nil
}

func (c *FlatIndexCache) appendFrame(
	ctx context.Context, path string, patch *cachedCatalog, removed []string,
) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("search: open flat journal: %w", err)
	}
	next := c.file
	err = next.write(ctx, file, patch, removed, c.config.MaxBytes)
	if err != nil {
		// Keep the preceding generation readable after a normal write failure.
		_, restore := file.WriteAt(c.file.head[:], int64(len(journalHeader)))
		rollback := errors.Join(restore, file.Truncate(int64(c.file.size)), file.Sync(), file.Close())
		if rollback != nil {
			return fmt.Errorf("search: restore flat journal: %w", errors.Join(err, rollback))
		}
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	c.file = next
	return nil
}

func (p *cachePosition) write(ctx context.Context, file *os.File, catalog *cachedCatalog,
	removed []string, limit int) error {
	if _, err := file.Seek(int64(p.size+8), io.SeekStart); err != nil {
		return err
	}
	digest := sha256.New()
	out := io.MultiWriter(file, digest)
	header := append([]byte(nil), p.head[:]...)
	header = append(header, catalog.revision[:]...)
	header = binary.AppendUvarint(header, uint64(len(removed)))
	remaining := limit - p.size - 8 - sha256.Size
	for _, id := range removed {
		if err := ctx.Err(); err != nil {
			return err
		}
		header = binary.AppendUvarint(header, uint64(len(id)))
		if len(id) > remaining-len(header) {
			return errCacheSize
		}
		header = append(header, id...)
	}
	if len(header) > remaining {
		return errCacheSize
	}
	if _, err := out.Write(header); err != nil {
		return err
	}
	if err := writeRecords(ctx, out, catalog, remaining-len(header)); err != nil {
		return err
	}
	sum := digest.Sum(nil)
	if _, err := file.Write(sum); err != nil {
		return err
	}
	end, err := file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	length := binary.LittleEndian.AppendUint64(nil, uint64(end)-uint64(p.size+8))
	if _, err := file.WriteAt(length, int64(p.size)); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := file.WriteAt(sum, int64(len(journalHeader))); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	p.exists, p.head, p.size, p.modified = true, cacheDigest(sum), int(end), info
	return nil
}

func (c *FlatIndexCache) read(ctx context.Context, model cacheDigest, dimensions int) (
	catalog *cachedCatalog, pos cachePosition, err error,
) {
	path := filepath.Join(c.config.Path, cacheFileName)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, pos, nil
	}
	if err != nil {
		return nil, pos, fmt.Errorf("search: inspect cache: %w", err)
	}
	pos.exists = true
	if !info.Mode().IsRegular() {
		return nil, pos, errors.New("search: flat index cache is not a regular file")
	}
	if info.Size() > int64(c.config.MaxBytes) {
		return nil, pos, errCacheSize
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, pos, fmt.Errorf("search: read cache: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	data := make([]byte, int(info.Size()))
	for start := 0; start < len(data); {
		if err := ctx.Err(); err != nil {
			return nil, pos, err
		}
		end := start + min(64<<10, len(data)-start)
		if _, err := io.ReadFull(file, data[start:end]); err != nil {
			return nil, pos, fmt.Errorf("search: read cache: %w", err)
		}
		start = end
	}
	if bytes.HasPrefix(data, []byte(cacheHeader)) {
		// The old file covers Swap only. It can seed an authoritative rebuild, but
		// cannot certify the result of any later Add or Remove.
		if len(data) < len(cacheHeader)+sha256.Size {
			return nil, pos, errCacheDamaged
		}
		n := len(data) - sha256.Size
		if sha256.Sum256(data[:n]) != cacheDigest(data[n:]) {
			return nil, pos, errCacheDamaged
		}
		old, err := decodeCatalog(ctx, data[:n], model, dimensions, nil)
		if err != nil || old == nil {
			return nil, pos, err
		}
		if err := old.indexReferences(ctx); err != nil {
			return nil, pos, err
		}
		return old, pos, nil
	}
	pos.modified = info
	catalog, err = pos.decode(ctx, data, model, dimensions)
	return catalog, pos, err
}

func (p *cachePosition) decode(ctx context.Context, data []byte, model cacheDigest,
	dimensions int) (*cachedCatalog, error) {
	if !bytes.HasPrefix(data, []byte(journalHeader)) || len(data) < len(journalHeader)+sha256.Size {
		return nil, errCacheDamaged
	}
	head := cacheDigest(data[len(journalHeader):])
	p.size = len(journalHeader) + sha256.Size
	var catalog *cachedCatalog
	for p.size < len(data) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(data)-p.size < 8 {
			return nil, errCacheDamaged
		}
		size := binary.LittleEndian.Uint64(data[p.size:])
		p.size += 8
		if size > uint64(len(data)-p.size) || size < 2*sha256.Size+16 {
			return nil, errCacheDamaged
		}
		end := p.size + int(size)
		body := data[p.size : end-sha256.Size]
		sum := cacheDigest(data[end-sha256.Size : end])
		// Verify before trusting counts or allocating decoded storage.
		digest := sha256.New()
		for block := body; len(block) > 0; {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			n := min(len(block), 64<<10)
			digest.Write(block[:n])
			block = block[n:]
		}
		if sum != cacheDigest(digest.Sum(nil)) || cacheDigest(body) != p.head {
			return nil, errCacheDamaged
		}
		rev := generation(body[sha256.Size:])
		r := cacheReader{data: body[sha256.Size+len(rev):]}
		var removed []string
		for count := r.count(); count > 0; count-- {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			id := r.text()
			if r.invalid || catalog == nil || catalog.documents[id] == nil {
				return nil, errCacheDamaged
			}
			removed = append(removed, id)
		}
		if r.invalid || rev == (generation{}) {
			return nil, errCacheDamaged
		}
		patch, err := decodeCatalog(ctx, r.data, model, dimensions, catalog)
		if err != nil {
			return nil, err
		}
		if patch == nil && catalog == nil {
			return nil, nil
		}
		if patch == nil {
			return nil, errCacheDamaged
		}
		patch.revision = rev
		if catalog == nil {
			if err := patch.indexReferences(ctx); err != nil {
				return nil, err
			}
			catalog = patch
			p.baseSize = end
		} else {
			if patch.chunking != catalog.chunking {
				return nil, errCacheDamaged
			}
			catalog.apply(patch, removed)
		}
		p.head, p.size = sum, end
	}
	if catalog == nil || p.head != head {
		return nil, errCacheDamaged
	}
	return catalog, ctx.Err()
}
