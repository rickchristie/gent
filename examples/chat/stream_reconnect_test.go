package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPStreamReconnect(t *testing.T) {
	// Fill the real browser queue before the HTTP reader can drain it. The hub closes that
	// subscription, but the worker can still finish and save the answer while we reconnect.
	const runId = "investigation"
	hub := newEventHub()
	queue, unsubscribe := hub.subscribe(runId)
	defer unsubscribe()
	preview := &browserFrame{Kind: frameEvent, Delivery: gent.SubscriberLive,
		Event: &displayEvent{RunId: runId, Items: []displayItem{
			{Kind: itemAssistant, Type: gent.AssistantContentCommentary, Text: "Checking."},
		}}}
	for i := 0; i <= cap(queue); i++ {
		preview.Event.EventSequenceNumber = i + 1
		require.NoError(t, hub.publish(runId, preview))
	}
	encode := func(state *browserState) []byte {
		data, err := json.Marshal(&browserFrame{Kind: frameReset, State: state})
		require.NoError(t, err)
		return data
	}
	type response [][]byte
	first := response{encode(&browserState{RunId: runId, Active: true})}
	for range cap(queue) {
		first = append(first, <-queue)
	}
	select {
	case _, open := <-queue:
		require.False(t, open)
	default:
		t.Fatal("full subscriber queue stayed open")
	}
	saved := response{encode(&browserState{RunId: runId, Events: []*displayEvent{
		{RunId: runId, Items: []displayItem{
			{Kind: itemTool, Label: "lookup"},
			{Kind: itemAssistant, Type: gent.AssistantContentFinalAnswer, Text: "Done."},
		}},
	}})}
	type input struct{ connections []response }
	type expected struct {
		evidence *streamEvidence
		err      string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	for _, test := range []testCase{
		{"recover after a burst", input{[]response{first, saved}}, expected{&streamEvidence{
			live:     map[gent.AssistantContentType]bool{gent.AssistantContentCommentary: true},
			accepted: map[gent.AssistantContentType]bool{gent.AssistantContentFinalAnswer: true},
			tools:    map[string]bool{"lookup": true},
		}, ""}},
		{"missing initial state", input{[]response{nil}},
			expected{err: "event stream ended before initial state"}},
		{"run removed during reconnect", input{[]response{first}},
			expected{err: "stream HTTP status 404"}},
		{"different run", input{[]response{first, {encode(&browserState{RunId: "other"})}}},
			expected{err: `unexpected stream run "other"`}},
		{"idle before initial state", input{[]response{{[]byte(`{"kind":"idle"}`)}}},
			expected{err: `expected initial state, got "idle"`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			pages := make(chan response, len(test.input.connections))
			for _, data := range test.input.connections {
				pages <- data
			}
			close(pages)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, ok := <-pages
				if !ok || r.URL.Query().Get("runId") != runId {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for _, frame := range data {
					if _, err := fmt.Fprintf(w, `data: %s

`, frame); err != nil {
						t.Errorf("write SSE frame: %v", err)
						return
					}
				}
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got, err := readHTTPStream(ctx, server.Client(), server.URL+"/api/events?runId="+runId)
			if test.expected.err != "" {
				assert.EqualError(t, err, test.expected.err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, test.expected.evidence, got)
		})
	}
}
