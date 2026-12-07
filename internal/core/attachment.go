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
)

// AttachmentRef identifies immutable bytes in one run. Id is opaque. Use (RunId, Id) as the
// storage key. MIMEType describes this occurrence. Inspection reads only these four fields.
type AttachmentRef struct {
	RunId     string `json:"runId"`
	Id        string `json:"id"`
	MIMEType  string `json:"mimeType"`
	SizeBytes int64  `json:"sizeBytes"`
}

func (*AttachmentRef) isContentPart() {}

// AttachmentStore owns immutable files for as long as the application retains their run.
// Put must make the complete object available before it returns success. An exact retry must
// succeed. Open reads one object. Its caller closes the stream and handles read and close errors.
type AttachmentStore interface {
	Put(ctx context.Context, ref *AttachmentRef, src io.Reader) error
	Open(ctx context.Context, ref *AttachmentRef) (io.ReadCloser, error)
}

func fileID(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (ref *AttachmentRef) validate(runId string) error {
	if ref.RunId == "" || ref.RunId != runId {
		return fmt.Errorf("gent: attachment belongs to run %q, expected %q", ref.RunId, runId)
	}
	if !validContentID(ref.Id) {
		return fmt.Errorf("gent: invalid attachment ID %q", ref.Id)
	}
	if ref.SizeBytes < 0 || ref.SizeBytes == math.MaxInt64 {
		return fmt.Errorf("gent: invalid attachment size %d", ref.SizeBytes)
	}
	return nil
}

func (ref *AttachmentRef) read(ctx context.Context, store AttachmentStore) ([]byte, error) {
	if err := ref.validate(ref.RunId); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errors.New("gent: reading a file requires Config.AttachmentStore")
	}
	src, err := store.Open(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("gent: open attachment %q in run %q: %w", ref.Id, ref.RunId, err)
	}
	// Read one extra byte to detect a longer object. Do not allocate from the saved length.
	data, readErr := io.ReadAll(io.LimitReader(src, ref.SizeBytes+1))
	if err := errors.Join(readErr, src.Close()); err != nil {
		return nil, fmt.Errorf("gent: read attachment %q: %w", ref.Id, err)
	}
	if int64(len(data)) != ref.SizeBytes || fileID(data) != ref.Id {
		return nil, fmt.Errorf("gent: attachment %q failed its size or digest check", ref.Id)
	}
	return data, nil
}

// A pass lasts one operation. It can share identical input bytes within one request without
// retaining file bodies or a growing list of file identities on the worker.
type attachmentPass struct {
	ctx            context.Context
	store          AttachmentStore
	runId          string
	expand         bool
	verified       *runFileIndex
	retainedInline map[string]bool
	written        map[string]bool
	read           map[string][]byte
	known          map[string]*AttachmentRef
	lengths        map[int64]bool
}

func (p *attachmentPass) remember(ref *AttachmentRef) {
	if p.known == nil {
		p.known = make(map[string]*AttachmentRef)
		p.lengths = make(map[int64]bool)
	}
	// A Hook can edit the descriptor it receives. Keep a value with the sizes that this
	// operation actually verified so a later comparison cannot read back a Hook mutation.
	if previous := p.known[ref.Id]; previous == nil || *previous != *ref {
		saved := *ref
		p.known[ref.Id] = &saved
	}
	p.lengths[ref.SizeBytes] = true
}

func (execCtx *ExecutionContext) attachments(expand bool) *attachmentPass {
	return &attachmentPass{ctx: execCtx.Context(), store: execCtx.config.AttachmentStore,
		runId: execCtx.RunId(), expand: expand, retainedInline: execCtx.run.retainedInline,
		verified: &execCtx.run.files}
}

func (p *attachmentPass) put(file BinaryContent) (*AttachmentRef, error) {
	if p.store == nil {
		return nil, errors.New("gent: file bytes require Config.AttachmentStore")
	}
	ref := &AttachmentRef{RunId: p.runId, Id: fileID(file.Data),
		MIMEType: file.MIMEType, SizeBytes: int64(len(file.Data))}
	if p.written[ref.Id] {
		return ref, nil
	}
	if err := p.store.Put(p.ctx, ref, bytes.NewReader(file.Data)); err != nil {
		return nil, fmt.Errorf("gent: store attachment %q in run %q: %w", ref.Id, p.runId, err)
	}
	if p.written == nil {
		p.written = make(map[string]bool)
	}
	p.written[ref.Id] = true
	p.remember(ref)
	p.verified.add(ref)
	return ref, nil
}

func (p *attachmentPass) open(ref *AttachmentRef) ([]byte, error) {
	if err := ref.validate(p.runId); err != nil {
		return nil, err
	}
	if data, ok := p.read[ref.Id]; ok {
		if int64(len(data)) != ref.SizeBytes {
			return nil, fmt.Errorf("gent: conflicting sizes for attachment %q", ref.Id)
		}
		return data, nil
	}
	data, err := ref.read(p.ctx, p.store)
	if err != nil {
		return nil, err
	}
	if p.read == nil {
		p.read = make(map[string][]byte)
	}
	p.read[ref.Id] = data
	p.remember(ref)
	if p.verified != nil {
		p.verified.add(ref)
	}
	return data, nil
}
