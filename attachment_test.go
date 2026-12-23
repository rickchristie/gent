package gent_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStoreAttachmentAcrossRuns(t *testing.T) {
	ctx, files := t.Context(), genttest.NewAttachmentStore()
	pdf := genttest.SamplePDF()
	src := bytes.NewReader(pdf)
	_, err := src.Seek(4, io.SeekStart)
	require.NoError(t, err)
	first, err := gent.StoreAttachment(ctx, files, src, "application/pdf")
	require.NoError(t, err)
	next, err := gent.StoreAttachment(ctx, files, src, "application/pdf")
	require.NoError(t, err)
	require.NotEqual(t, first.Id, next.Id)
	for _, ref := range []*gent.AttachmentRef{first, next} {
		assert.Equal(t, tt.FileRef(t, ref.Id, "application/pdf", pdf), ref)
		raw, err := json.Marshal(ref)
		require.NoError(t, err)
		assert.JSONEq(t, fmt.Sprintf(
			`{"id":%q,"sha256":%q,"mimeType":"application/pdf","sizeBytes":%d}`,
			ref.Id, ref.SHA256, len(pdf)), string(raw))
	}
	assert.Equal(t, []gent.AttachmentRef{*first, *next}, files.Writes())
	assert.Empty(t, files.Reads())
	run := func(parts ...gent.ContentPart) *genttest.RecordedRun {
		t.Helper()
		r := genttest.Record(t, genttest.Scenario{Files: files, Task: gent.NewTask(parts...)})
		require.NoError(t, r.Err)
		assert.Same(t, files, r.Files)
		return r
	}
	a := run(gent.TextPart("Read."), first)
	b := run(gent.TextPart("Summarize."), first)
	other := run(gent.TextPart(first.Id), next)
	assert.NotEqual(t, a.RunId, b.RunId)
	reads := files.Reads()
	for _, r := range []*genttest.RecordedRun{a, b} {
		assert.Equal(t, []*gent.AttachmentRef{first}, r.Attachments(t))
		view := r.RunView(t)
		assert.True(t, view.HasAttachment(first.Id))
		assert.False(t, view.HasAttachment(next.Id))
		display := r.RunViewDisplayJSON(t)
		assert.True(t, json.Valid(display))
	}
	assert.False(t, other.RunView(t).HasAttachment(first.Id))
	assert.True(t, other.RunView(t).HasAttachment(next.Id))
	assert.Equal(t, reads, files.Reads())
	assert.Equal(t, []gent.AttachmentRef{*first, *next}, files.Writes())
}

// Use imported conversation content, including a tool reply, because background jobs can
// queue the complete conversation before a worker has its own run ID.
func TestPrepareTaskBeforeQueue(t *testing.T) {
	ctx, files := t.Context(), genttest.NewAttachmentStore()
	codecs := gent.NewCodecRegistry()
	pdf := genttest.SamplePDF()
	upload, err := gent.StoreAttachment(ctx, files, bytes.NewReader(pdf), "application/pdf")
	require.NoError(t, err)
	file := &gent.BinaryContent{MIMEType: "application/pdf", Data: pdf}
	record, err := gent.NewToolCallRecordBuilder("lookup-1", "attempt-1", "lookup").
		Execution(&gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{file}}).
		ModelReply("read", "lookup", file).Build()
	require.NoError(t, err)
	raw := json.RawMessage(fmt.Sprintf(`{ "source" : "%s" }`,
		base64.StdEncoding.EncodeToString(pdf)))
	native := &gent.ProviderContinuation{Provider: "fixture", Items: []json.RawMessage{raw}}
	task := &gent.Task{Instructions: []*gent.ModelMessage{{
		Role:  gent.ChatMessageTypeSystem,
		Parts: []gent.ContentPart{&gent.CachedContent{ContentPart: file}},
	}}, Messages: []*gent.ModelMessage{
		{Role: gent.ChatMessageTypeAI, Continuation: native, Parts: []gent.ContentPart{
			&gent.AssistantContent{MessageId: "report", Content: []gent.ContentPart{
				gent.CachedContent{ContentPart: file}}},
			gent.ModelToolCallRequest{ID: "read", FunctionCall: &gent.FunctionCall{Name: "lookup"}},
		}},
		{Role: gent.ChatMessageTypeTool, Parts: []gent.ContentPart{record.Response()}},
		{Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{
			gent.TextPart("Check."), gent.ImageURLPart("https://example.org/file.png"),
			upload, gent.PDFPart(pdf), gent.PDFPart(pdf), gent.BytesPart("image/png", []byte("pic")),
		}},
	}}
	before, err := codecs.Marshal(task)
	require.NoError(t, err)
	require.NoError(t, gent.ValidateTask(task))
	prepared, err := codecs.PrepareTask(ctx, task, files)
	require.NoError(t, err)
	writes := files.Writes()
	require.Len(t, writes, 7)
	seen := make(map[string]bool)
	for i, ref := range writes {
		assert.False(t, seen[ref.Id])
		seen[ref.Id] = true
		mime, data := "application/pdf", pdf
		if i == 6 {
			mime, data = "image/png", []byte("pic")
		}
		assert.Equal(t, tt.FileRef(t, ref.Id, mime, data), &ref)
	}
	assert.Equal(t, &gent.CachedContent{ContentPart: &writes[1]}, prepared.Instructions[0].Parts[0])
	assistant := prepared.Messages[0]
	assert.Equal(t, []gent.ContentPart{
		&gent.AssistantContent{MessageId: "report", Content: []gent.ContentPart{
			gent.CachedContent{ContentPart: &writes[2]}}}, task.Messages[0].Parts[1],
	}, assistant.Parts)
	assert.Equal(t, []*gent.AttachmentRef{&writes[2]}, assistant.Continuation.FileItems[0].Files)
	reply, err := record.Response().WithParts(&writes[3])
	require.NoError(t, err)
	assert.Equal(t, &gent.ModelMessage{Role: gent.ChatMessageTypeTool,
		Parts: []gent.ContentPart{reply}}, prepared.Messages[1])
	assert.Equal(t, []gent.ContentPart{gent.TextPart("Check."),
		gent.ImageURLPart("https://example.org/file.png"), upload, &writes[4], &writes[5],
		&writes[6]}, prepared.Messages[2].Parts)

	queued, err := codecs.Marshal(prepared)
	require.NoError(t, err)
	var loaded gent.Task
	require.NoError(t, codecs.Unmarshal(queued, &loaded))
	require.Equal(t, prepared, &loaded)
	again, err := codecs.PrepareTask(ctx, &loaded, files)
	require.NoError(t, err)
	require.Equal(t, prepared, again)
	withoutStore, err := codecs.PrepareTask(ctx, again, nil)
	require.NoError(t, err)
	assert.Equal(t, prepared, withoutStore)
	assert.Empty(t, files.Reads())
	assert.Equal(t, writes, files.Writes())
	items, err := assistant.Continuation.ReadItems(ctx, files)
	require.NoError(t, err)
	assert.Equal(t, native.Items, items)
	assert.Equal(t, []string{writes[2].Id}, files.Reads())

	prepared.Messages[2].Parts[2].(*gent.AttachmentRef).Id = "edit"
	prepared.Instructions[0].Parts[0].(*gent.CachedContent).ContentPart = gent.TextPart("edit")
	assistant.Continuation.FileItems[0].Fragments[0][0] = '!'
	after, err := codecs.Marshal(task)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Equal(t, &loaded, again)
	assert.Equal(t, withoutStore, again)
}

func TestPrepareTaskValidatesBeforeWriting(t *testing.T) {
	type input struct{ change func(*gent.AttachmentRef) }
	type expected struct{ detail string }
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	id := "2d2c6a40-5d27-49d2-8632-ce3e93e499c5"
	upper := strings.Repeat("A", 64)
	for _, tc := range []testCase{
		{"bad UUID", input{func(r *gent.AttachmentRef) { r.Id = "file" }},
			expected{`invalid attachment UUID "file"`}},
		{"digest in ID", input{func(r *gent.AttachmentRef) { r.Id = r.SHA256 }},
			expected{fmt.Sprintf("invalid attachment UUID %q", strings.Repeat("a", 64))}},
		{"uppercase", input{func(r *gent.AttachmentRef) { r.SHA256 = upper }},
			expected{fmt.Sprintf("invalid attachment SHA-256 %q", upper)}},
		{"short digest", input{func(r *gent.AttachmentRef) { r.SHA256 = "aa" }},
			expected{`invalid attachment SHA-256 "aa"`}},
		{"negative", input{func(r *gent.AttachmentRef) { r.SizeBytes = -1 }},
			expected{"invalid attachment size -1"}},
		{"overflow", input{func(r *gent.AttachmentRef) { r.SizeBytes = math.MaxInt }},
			expected{fmt.Sprintf("invalid attachment size %d", math.MaxInt)}},
		{"conflicting descriptor", input{func(r *gent.AttachmentRef) { r.SizeBytes++ }},
			expected{fmt.Sprintf("conflicting metadata for attachment %q", id)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := genttest.NewAttachmentStore()
			ref := &gent.AttachmentRef{Id: id, SHA256: strings.Repeat("a", 64), SizeBytes: 7}
			other := *ref
			tc.input.change(&other)
			task := gent.NewTask(gent.PDFPart([]byte("first")), ref,
				&gent.CachedContent{ContentPart: &other})
			want := "Messages[0]: gent: " + tc.expected.detail
			assert.EqualError(t, gent.ValidateTask(task), want)
			prepared, err := gent.NewCodecRegistry().PrepareTask(t.Context(), task, files)
			assert.Nil(t, prepared)
			assert.EqualError(t, err, want)
			assert.Empty(t, files.Writes())
			assert.Empty(t, files.Reads())
		})
	}
}

type uploadSource struct {
	*bytes.Reader
	seeks    int
	failSeek int
	failRead bool
	changed  bool
	closed   bool
}

func (s *uploadSource) Seek(offset int64, whence int) (int64, error) {
	s.seeks++
	if s.seeks == s.failSeek {
		return 0, io.ErrUnexpectedEOF
	}
	if s.changed && s.seeks == 2 {
		s.Reader.Reset([]byte("two"))
	}
	return s.Reader.Seek(offset, whence)
}

func (s *uploadSource) Close() error { s.closed = true; return nil }

func (s *uploadSource) Read(p []byte) (int, error) {
	if s.failRead {
		return 0, io.ErrUnexpectedEOF
	}
	return s.Reader.Read(p)
}

type uploadStore struct {
	gent.AttachmentStore
	putErr  error
	partial bool
	ref     gent.AttachmentRef
}

func (s *uploadStore) Put(ctx context.Context, ref *gent.AttachmentRef, src io.Reader) error {
	s.ref = *ref
	if s.partial || s.putErr != nil {
		return s.putErr
	}
	return s.AttachmentStore.Put(ctx, ref, src)
}

func TestStoreAttachmentFailures(t *testing.T) {
	type input struct {
		failSeek                           int
		failRead, changed, partial, cancel bool
		cause                              error
	}
	type expected struct {
		cause      error
		reachesPut bool
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	failure := errors.New("store unavailable")
	for _, tc := range []testCase{
		{"canceled", input{cancel: true}, expected{context.Canceled, false}},
		{"initial seek", input{failSeek: 1}, expected{io.ErrUnexpectedEOF, false}},
		{"hash", input{failRead: true}, expected{io.ErrUnexpectedEOF, false}},
		{"rewind", input{failSeek: 2}, expected{io.ErrUnexpectedEOF, false}},
		{"write", input{cause: failure}, expected{failure, true}},
		{"incomplete read", input{partial: true}, expected{nil, true}},
		{"changed file", input{changed: true}, expected{nil, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := tc.input
			src := &uploadSource{Reader: bytes.NewReader([]byte("one")),
				failSeek: in.failSeek, failRead: in.failRead, changed: in.changed}
			files := &uploadStore{AttachmentStore: genttest.NewAttachmentStore(),
				putErr: in.cause, partial: in.partial}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if in.cancel {
				cancel()
			}
			ref, err := gent.StoreAttachment(ctx, files, src, "application/pdf")
			assert.Nil(t, ref)
			if tc.expected.cause != nil {
				assert.ErrorIs(t, err, tc.expected.cause)
			} else {
				assert.EqualError(t, err, fmt.Sprintf(
					"gent: attachment %q changed or was not fully read during Put", files.ref.Id))
			}
			assert.Equal(t, tc.expected.reachesPut, files.ref.Id != "")
			assert.False(t, src.closed)
		})
	}
}

func TestPrepareTaskReturnsNoPartialTask(t *testing.T) {
	ctx, codecs := t.Context(), gent.NewCodecRegistry()
	failure := errors.New("upload failed")
	type input struct {
		task  *gent.Task
		store gent.AttachmentStore
	}
	type expected struct {
		cause  error
		detail string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	task := gent.NewTask(gent.PDFPart([]byte("report")))
	for _, tc := range []testCase{
		{"no store", input{task, nil},
			expected{detail: "Messages: item 0: item 0: gent: preparing file bytes" +
				" requires an AttachmentStore"}},
		{"storage", input{task, &uploadStore{putErr: failure}}, expected{cause: failure}},
		{"task structure", input{gent.NewTask(nil), nil},
			expected{detail: "Messages[0]: content part is nil"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepared, err := codecs.PrepareTask(ctx, tc.input.task, tc.input.store)
			assert.Nil(t, prepared)
			if tc.expected.cause != nil {
				assert.ErrorIs(t, err, tc.expected.cause)
			} else {
				assert.EqualError(t, err, tc.expected.detail)
			}
		})
	}
	assert.Equal(t, gent.NewTask(gent.PDFPart([]byte("report"))), task)
}
