package search

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math"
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

// Write bounded blocks so saving an index does not require a second copy of all vectors.
func writeRecords(ctx context.Context, dst io.Writer, catalog *cachedCatalog, limit int) error {
	out := bufio.NewWriterSize(dst, min(64<<10, 1024+len(catalog.vectors)*2048))
	left := limit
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
	return out.Flush()
}

func decodeCatalog(
	ctx context.Context, data []byte, model cacheDigest, dimensions int, base *cachedCatalog,
) (*cachedCatalog, error) {
	if !bytes.HasPrefix(data, []byte(cacheHeader)) {
		return nil, errCacheDamaged
	}
	r := cacheReader{data: data[len(cacheHeader):]}
	if len(r.data) < 2*sha256.Size+1 {
		return nil, errCacheDamaged
	}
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
			known := catalog.vectors[key] != nil || (base != nil && base.vectors[key] != nil)
			if r.invalid || !known || offset > math.MaxInt+1 {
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
