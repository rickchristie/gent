package search

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
)

// This is disposable search data, separate from Gent's durable run documents.
// Store each unique vector once, followed by documents with ordered references.
// A checksum covers the header and all records, including snippets and offsets.
const (
	cacheFileName = "gent-flat-index.cache"
	cacheHeader   = "GentFlatIndex\x01"
)

var (
	errCacheSize    = errors.New("search: flat index cache exceeds MaxBytes")
	errCacheDamaged = errors.New("search: damaged flat index cache")
)

func (c *FlatIndexCache) write(ctx context.Context, catalog *cachedCatalog) (err error) {
	path := filepath.Join(c.config.Path, cacheFileName)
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
	err = writeCatalog(ctx, file, catalog, c.config.MaxBytes)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close(), ctx.Err()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Write bounded blocks so saving an index does not require a second copy of all vectors.
func writeCatalog(ctx context.Context, dst io.Writer, catalog *cachedCatalog, limit int) error {
	digest := sha256.New()
	out := bufio.NewWriterSize(io.MultiWriter(dst, digest), 64<<10)
	left := limit - sha256.Size
	write := func(block []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(block) > left {
			return errCacheSize
		}
		left -= len(block)
		_, err := out.Write(block)
		return err
	}

	buf := append([]byte(cacheHeader), catalog.model[:]...)
	buf = append(buf, catalog.chunking[:]...)
	buf = binary.AppendUvarint(buf, uint64(len(catalog.vectors)))
	if err := write(buf); err != nil {
		return err
	}
	for key, vector := range catalog.vectors {
		buf = append(buf[:0], key[:]...)
		for _, value := range vector {
			buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(value))
		}
		if err := write(buf); err != nil {
			return err
		}
	}
	for id, doc := range catalog.documents {
		buf = binary.AppendUvarint(buf[:0], uint64(len(id)))
		buf = append(buf, id...)
		buf = append(buf, doc.fingerprint[:]...)
		buf = binary.AppendUvarint(buf, uint64(len(doc.chunks)))
		if err := write(buf); err != nil {
			return err
		}
		for _, chunk := range doc.chunks {
			buf = append(buf[:0], chunk.input[:]...)
			// Zero represents an absent location. Byte zero is a valid location.
			offset := uint64(0)
			if chunk.offset != nil {
				offset = uint64(*chunk.offset) + 1
			}
			buf = binary.AppendUvarint(buf, offset)
			buf = binary.AppendUvarint(buf, uint64(len(chunk.snippet)))
			buf = append(buf, chunk.snippet...)
			if err := write(buf); err != nil {
				return err
			}
		}
	}
	if err := out.Flush(); err != nil {
		return err
	}
	_, err := dst.Write(digest.Sum(nil))
	return err
}

func (c *FlatIndexCache) read(
	ctx context.Context, model cacheDigest, dimensions int,
) (catalog *cachedCatalog, err error) {
	path := filepath.Join(c.config.Path, cacheFileName)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("search: inspect cache: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("search: flat index cache is not a regular file")
	}
	if info.Size() > int64(c.config.MaxBytes) {
		return nil, errCacheSize
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("search: read cache: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()

	// Verify the checksum before trusting lengths or allocating decoded storage.
	data := make([]byte, int(info.Size()))
	digest := sha256.New()
	n := len(data) - sha256.Size
	if n < len(cacheHeader)+2*sha256.Size {
		return nil, errCacheDamaged
	}
	for start := 0; start < n; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := start + min(n-start, 64<<10)
		block := data[start:end]
		if _, err := io.ReadFull(file, block); err != nil {
			return nil, fmt.Errorf("search: read cache: %w", err)
		}
		digest.Write(block)
		start = end
	}
	if _, err := io.ReadFull(file, data[n:]); err != nil {
		return nil, fmt.Errorf("search: read checksum: %w", err)
	}
	if !bytes.Equal(data[n:], digest.Sum(nil)) {
		return nil, errCacheDamaged
	}
	return decodeCatalog(ctx, data[:n], model, dimensions)
}

func decodeCatalog(
	ctx context.Context, data []byte, model cacheDigest, dimensions int,
) (*cachedCatalog, error) {
	if !bytes.HasPrefix(data, []byte(cacheHeader)) {
		return nil, errCacheDamaged
	}
	r := cacheReader{data: data[len(cacheHeader):]}
	if r.digest() != model {
		return nil, nil
	}
	catalog := &cachedCatalog{
		model: model, chunking: r.digest(), documents: make(map[string]*cachedDocument),
		vectors: make(map[cacheDigest][]float32),
	}
	for count := r.count(); count > 0; count-- {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key := r.digest()
		if r.invalid || dimensions <= 0 || dimensions > len(r.data)/4 || catalog.vectors[key] != nil {
			return nil, errCacheDamaged
		}
		vector := make([]float32, dimensions)
		for i := range vector {
			vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(r.data))
			r.data = r.data[4:]
		}
		catalog.vectors[key] = vector
	}
	for len(r.data) != 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		id := r.text()
		fingerprint := r.digest()
		count := r.count()
		if r.invalid || count > len(r.data)/(sha256.Size+2) || catalog.documents[id] != nil {
			return nil, errCacheDamaged
		}
		doc := &cachedDocument{fingerprint: fingerprint, chunks: make([]cachedChunk, count)}
		for i := range doc.chunks {
			if i%64 == 0 && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			key := r.digest()
			offset := r.number()
			snippet := r.text()
			if r.invalid || catalog.vectors[key] == nil || offset > math.MaxInt+1 {
				return nil, errCacheDamaged
			}
			doc.chunks[i] = cachedChunk{input: key, snippet: snippet}
			if offset != 0 {
				start := int(offset - 1)
				doc.chunks[i].offset = &start
			}
		}
		catalog.documents[id] = doc
	}
	if r.invalid {
		return nil, errCacheDamaged
	}
	return catalog, nil
}

type cacheReader struct {
	data    []byte
	invalid bool
}

func (r *cacheReader) digest() cacheDigest {
	if len(r.data) < sha256.Size {
		r.invalid = true
		return cacheDigest{}
	}
	key := cacheDigest(r.data)
	r.data = r.data[sha256.Size:]
	return key
}

func (r *cacheReader) number() uint64 {
	n, used := binary.Uvarint(r.data)
	if used <= 0 {
		r.invalid = true
		return 0
	}
	r.data = r.data[used:]
	return n
}

// Every entry needs at least one byte. Bound the count before converting to int.
func (r *cacheReader) count() int {
	n := r.number()
	if n > uint64(len(r.data)) {
		r.invalid = true
		return 0
	}
	return int(n)
}

func (r *cacheReader) text() string {
	n := r.count()
	s := string(r.data[:n])
	r.data = r.data[n:]
	return s
}
