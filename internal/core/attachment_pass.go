package gent

import (
	"context"
	"fmt"
)

// One operation can open the same ID once. Native JSON includes file bodies with no ID.
// Keep a separate index of their occurrences for projection, never for storage lookup.
type attachmentPass struct {
	ctx      context.Context
	store    AttachmentStore
	expand   bool
	verified *runFileIndex
	read     map[string]openedFile
	previews map[string][]ContentPart
	local    map[string][]*AttachmentRef
	known    map[string][]*AttachmentRef
	lengths  map[int]bool
	next     map[string]int
}

type openedFile struct {
	digest string
	data   []byte
}

func (execCtx *ExecutionContext) attachments(expand bool) *attachmentPass {
	return &attachmentPass{ctx: execCtx.Context(), store: execCtx.config.AttachmentStore,
		expand:   expand,
		verified: &execCtx.run.files}
}

func (p *attachmentPass) remember(ref *AttachmentRef) {
	if p.known == nil {
		p.known = make(map[string][]*AttachmentRef)
		p.lengths = make(map[int]bool)
	}
	// A Hook can edit the descriptor it receives. Freeze the metadata used for matching.
	saved := *ref
	p.known[ref.SHA256] = append(p.known[ref.SHA256], &saved)
	p.lengths[ref.SizeBytes] = true
}

// A repeated native body can be the rendering of two separate uploads. Match each
// occurrence in order. A single reference can also occur more than once in the evidence.
func (p *attachmentPass) nativeMatch(data []byte) *AttachmentRef {
	digest := fileDigest(data)
	refs := p.local[digest]
	if len(refs) == 0 {
		refs = p.known[digest]
	}
	if len(refs) == 0 {
		return nil
	}
	if len(refs) == 1 {
		return refs[0]
	}
	if p.next == nil {
		p.next = make(map[string]int)
	}
	i := p.next[digest]
	p.next[digest] = (i + 1) % len(refs)
	return refs[i]
}

func (p *attachmentPass) open(ref *AttachmentRef) ([]byte, error) {
	if err := ref.validate(); err != nil {
		return nil, err
	}
	if saved, ok := p.read[ref.Id]; ok {
		if len(saved.data) != ref.SizeBytes || saved.digest != ref.SHA256 {
			return nil, fmt.Errorf("gent: conflicting metadata for attachment %q", ref.Id)
		}
		return saved.data, nil
	}
	data, err := ref.read(p.ctx, p.store, p.expand)
	if err != nil {
		return nil, err
	}
	if p.expand {
		if p.read == nil {
			p.read = make(map[string]openedFile)
		}
		p.read[ref.Id] = openedFile{ref.SHA256, data}
	}
	p.remember(ref)
	if p.verified != nil {
		p.verified.add(ref)
	}
	return data, nil
}
