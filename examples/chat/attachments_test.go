package main

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttachmentDownloadIsScopedToTheSelectedRun(t *testing.T) {
	app, _ := testApplication(t, 0)
	ctx := t.Context()
	writer := &memoryRecorder{store: app.store}
	runner := executor.NewRunner(displayLoop{}, &gent.Config{
		Codecs: app.store.codecs, Recorder: writer, AttachmentStore: app.store,
	})
	execCtx, err := runner.NewExecutionContext(ctx, "report")
	require.NoError(t, err)
	defer execCtx.Release()
	writer.claim(execCtx.RunId())
	body := []byte{0, 2, 128, 255}
	_, result, err := runner.NewTurn(execCtx, gent.NewTask(gent.PNGPart(body)))
	require.NoError(t, err)
	require.Equal(t, gent.ExecutionPaused, result.Status)
	task, err := execCtx.Task()
	require.NoError(t, err)
	ref := task.Messages[0].Parts[0].(*gent.AttachmentRef)

	// The other run has the same bytes in storage and the ID in its prompt. Neither
	// establishes an accepted file reference.
	second := executeAction(t, app, &actionRequest{Action: actionTurn, Prompt: ref.Id})
	other := *ref
	other.RunId = second.RunId
	for range 2 {
		require.NoError(t, app.store.Put(ctx, ref, bytes.NewReader(body)))
		require.NoError(t, app.store.Put(ctx, &other, bytes.NewReader(body)))
	}
	type input struct{ run, id string }
	type expected struct {
		status int
		body   string
	}
	type testCase struct {
		input    input
		expected expected
	}
	const missingFile = `404 page not found
`
	for _, test := range []testCase{
		{input{ref.RunId, ref.Id}, expected{http.StatusOK, string(body)}},
		{input{second.RunId, ref.Id}, expected{http.StatusNotFound, missingFile}},
		{input{ref.RunId, "missing"}, expected{http.StatusNotFound, missingFile}},
		{input{"missing", ref.Id}, expected{http.StatusNotFound, `{"detail":"Conversation not found."}`}},
	} {
		query := url.Values{"runId": {test.input.run}, "id": {test.input.id}}
		req := httptest.NewRequest(http.MethodGet, "/api/attachment?"+query.Encode(), nil)
		response := httptest.NewRecorder()
		app.routes().ServeHTTP(response, req)
		assert.Equal(t, test.expected, expected{response.Code, response.Body.String()})
		if response.Code == http.StatusOK {
			assert.Equal(t, "attachment", response.Header().Get("Content-Disposition"))
			assert.Equal(t, "nosniff", response.Header().Get("X-Content-Type-Options"))
		}
	}
	app.store.clear()
	reader, err := app.store.Open(ctx, ref)
	assert.Nil(t, reader)
	assert.ErrorIs(t, err, fs.ErrNotExist)
}
