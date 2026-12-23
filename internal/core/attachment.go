package gent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/google/uuid"
)

// AttachmentRef identifies one immutable upload. Use Id as the object key. Equal bytes can
// have different IDs. Reuse a trusted reference to share an upload across authorized runs.
type AttachmentRef struct {
	// Id is the opaque UUID that Gent assigned when it stored this file.
	Id string `json:"id"`
	// SHA256 is the lowercase hexadecimal digest of the file, independent of its ID.
	SHA256 string `json:"sha256"`
	// MIMEType describes the contents of this file.
	MIMEType string `json:"mimeType"`
	// SizeBytes is the exact length of the original file.
	SizeBytes int `json:"sizeBytes" gent:"int64"`

	// Only released run-scoped v4 receipts need their original storage namespace.
	legacyRun string
}

func (*AttachmentRef) isContentPart() {}

// AttachmentStore owns immutable files. Put must consume the source and make the complete
// file available by ref.Id before returning success. An exact retry must succeed. Never
// replace a different object. Open returns a fresh stream that the caller must close.
// The application authorizes each use and retains the file while any task or run needs it.
type AttachmentStore interface {
	Put(ctx context.Context, ref *AttachmentRef, src io.Reader) error
	Open(ctx context.Context, ref *AttachmentRef) (io.ReadCloser, error)
}

func fileDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (ref *AttachmentRef) validate() error {
	if ref.legacyRun == "" {
		id, err := uuid.Parse(ref.Id)
		if err != nil || id.Version() != 4 || id.Variant() != uuid.RFC4122 || id.String() != ref.Id {
			return fmt.Errorf("gent: invalid attachment UUID %q", ref.Id)
		}
	} else if ref.Id != ref.SHA256 {
		return fmt.Errorf("gent: invalid historical attachment ID %q", ref.Id)
	}
	if !validContentID(ref.SHA256) {
		return fmt.Errorf("gent: invalid attachment SHA-256 %q", ref.SHA256)
	}
	if ref.SizeBytes < 0 || ref.SizeBytes == math.MaxInt {
		return fmt.Errorf("gent: invalid attachment size %d", ref.SizeBytes)
	}
	return checkFileType(ref.MIMEType)
}

// Check cancellation between reads. A caller with a blocking source must also arrange to
// interrupt that source. Gent never closes a caller-owned upload.
type attachmentReader struct {
	ctx context.Context
	src io.Reader
}

func (r attachmentReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(buf)
}

// StoreAttachment stores the whole file from offset zero. The source must stay stable until
// this call returns. Hash first so Put receives complete metadata without buffering a second
// copy. Check the second pass too, including stores that accidentally return success early.
func StoreAttachment(ctx context.Context, store AttachmentStore, src io.ReadSeeker,
	mimeType string,
) (*AttachmentRef, error) {
	if store == nil {
		return nil, errors.New("gent: storing a file requires an AttachmentStore")
	}
	if err := rewindAttachment(ctx, src); err != nil {
		return nil, err
	}
	reader := attachmentReader{ctx, src}
	hash := sha256.New()
	size, err := io.Copy(hash, reader)
	if err != nil {
		return nil, fmt.Errorf("gent: hash attachment: %w", err)
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if err := rewindAttachment(ctx, src); err != nil {
		return nil, err
	}
	hash.Reset()
	ref, err := putAttachment(ctx, store, io.TeeReader(reader, hash), mimeType, int(size), digest)
	if err != nil {
		return nil, err
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return nil, fmt.Errorf("gent: attachment %q changed or was not fully read during Put", ref.Id)
	}
	return ref, nil
}

func rewindAttachment(ctx context.Context, src io.Seeker) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	offset, err := src.Seek(0, io.SeekStart)
	if err != nil {
		return fmt.Errorf("gent: rewind attachment: %w", err)
	}
	if offset != 0 {
		return fmt.Errorf("gent: rewind attachment returned offset %d, expected 0", offset)
	}
	return nil
}

func putAttachment(ctx context.Context, store AttachmentStore, src io.Reader,
	mime string, size int, digest string,
) (*AttachmentRef, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return nil, fmt.Errorf("gent: generate attachment ID: %w", err)
	}
	ref := &AttachmentRef{Id: id.String(), MIMEType: mime, SHA256: digest, SizeBytes: size}
	if err := ref.validate(); err != nil {
		return nil, err
	}
	if err := store.Put(ctx, ref, src); err != nil {
		return nil, fmt.Errorf("gent: store attachment %q: %w", ref.Id, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return ref, nil
}

func (ref *AttachmentRef) read(ctx context.Context, store AttachmentStore, expand bool) (
	[]byte, error,
) {
	if store == nil {
		return nil, errors.New("gent: reading a file requires Config.AttachmentStore")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	src, err := store.Open(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("gent: open attachment %q: %w", ref.Id, err)
	}
	// Read one extra byte to detect a longer object. Do not allocate from the saved length.
	reader := io.LimitReader(attachmentReader{ctx, src}, int64(ref.SizeBytes)+1)
	// At admission a worker only needs to verify that a pre-uploaded file is usable.
	// Stream that check so the worker never holds every file in the queued task.
	hash := sha256.New()
	var data []byte
	size := 0
	if expand {
		data, err = io.ReadAll(io.TeeReader(reader, hash))
		size = len(data)
	} else {
		var n int64
		n, err = io.Copy(hash, reader)
		size = int(n)
	}
	if err := errors.Join(err, src.Close(), ctx.Err()); err != nil {
		return nil, fmt.Errorf("gent: read attachment %q: %w", ref.Id, err)
	}
	if size != ref.SizeBytes {
		return nil, fmt.Errorf("gent: attachment %q size mismatch: read %d bytes, expected %d",
			ref.Id, size, ref.SizeBytes)
	}
	if hex.EncodeToString(hash.Sum(nil)) != ref.SHA256 {
		return nil, fmt.Errorf("gent: attachment %q SHA-256 mismatch", ref.Id)
	}
	return data, nil
}

// Store each inline occurrence separately. Native evidence may repeat these bytes, but
// matching it to an upload must never merge two uploads.
func (p *attachmentPass) put(file BinaryContent) (*AttachmentRef, error) {
	if p.store == nil {
		if p.verified == nil {
			return nil, errors.New("gent: preparing file bytes requires an AttachmentStore")
		}
		return nil, errors.New("gent: file bytes require Config.AttachmentStore")
	}
	ref, err := putAttachment(p.ctx, p.store, bytes.NewReader(file.Data), file.MIMEType,
		len(file.Data), fileDigest(file.Data))
	if err != nil {
		return nil, err
	}
	p.remember(ref)
	if p.verified != nil {
		p.verified.add(ref)
	}
	return ref, nil
}
