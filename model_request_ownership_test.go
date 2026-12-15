package gent_test

import (
	"context"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
)

func TestManagedRequestsReadStoredFilesAfterHooks(t *testing.T) {
	type input struct{ hooks *gent.Hooks }
	type expected struct {
		shared bool
		bytes  []byte
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"no hooks", input{}, expected{false, []byte{1, 2, 3}}},
		{"empty hooks", input{&gent.Hooks{}}, expected{false, []byte{1, 2, 3}}},
		{"tool hook only", input{&gent.Hooks{BeforeToolCall: func(context.Context,
			*gent.BeforeToolCallEvent) error {
			return nil
		}}},
			expected{false, []byte{1, 2, 3}}},
		{"mutable request hook", input{&gent.Hooks{BeforeModelCall: func(_ context.Context,
			event *gent.BeforeModelCallEvent) error {
			ref := event.Request.Messages[0].Parts[0].(*gent.AttachmentRef)
			assert.Equal(t, tt.FileRef(ref.RunId, "application/pdf", []byte{1, 2, 3}), ref)
			event.Request.Messages[0].Parts[0] = gent.PDFPart([]byte{9, 2, 3})
			return nil
		}}},
			expected{false, []byte{9, 2, 3}}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			data := []byte{1, 2, 3}
			var actual expected
			model := checkpointModel(func(_ context.Context, request *gent.ModelCallRequest) (
				gent.Stream, error,
			) {
				received := request.Messages[0].Parts[0].(gent.BinaryContent).Data
				actual = expected{shared: &received[0] == &data[0], bytes: received}
				return gent.NewCompletedStream(&gent.ModelCallResponse{}, nil), nil
			})
			execCtx := tt.NewContext(t, &gent.Config{Runtime: tt.Runtime(model),
				Hooks: test.input.hooks, AttachmentStore: tt.Files()})
			request := gent.NewModelCallRequest([]*gent.ModelMessage{
				{Role: gent.ChatMessageTypeHuman, Parts: []gent.ContentPart{gent.PDFPart(data)}},
			})
			stream, err := execCtx.GenerateModelStream(gent.DefaultModelId, gent.ModelCall{}, request)
			if !assert.NoError(t, err) {
				return
			}
			_, err = stream.Response()
			stream.Close()
			assert.NoError(t, err)
			assert.Equal(t, test.expected, actual)
			assert.Equal(t, []byte{1, 2, 3}, data)
		})
	}
}
