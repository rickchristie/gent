package main

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttachmentDownloadIsScopedToTheSelectedRun(t *testing.T) {
	app, _ := testApplication(t, 0)
	first := executeAction(t, app, &actionRequest{Action: actionTurn, Prompt: "Find John Smith."})
	second := executeAction(t, app, &actionRequest{Action: actionTurn, Prompt: "Find Jane Smith."})
	body := []byte{0, 2, 128, 255}
	ref := &gent.AttachmentRef{RunId: first.RunId, Id: "same-key", MIMEType: "image/png",
		SizeBytes: int64(len(body))}
	ctx := context.Background()
	for range 2 {
		require.NoError(t, app.store.Put(ctx, ref, bytes.NewReader(body)))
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
		{input{first.RunId, ref.Id}, expected{http.StatusOK, string(body)}},
		{input{second.RunId, ref.Id}, expected{http.StatusNotFound, missingFile}},
		{input{first.RunId, "missing"}, expected{http.StatusNotFound, missingFile}},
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
