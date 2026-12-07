package main

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
)

type inspectionKind string

const (
	// inspectionView reads the complete accepted archive without running an agent.
	inspectionView inspectionKind = "view"
	// inspectionState reads compact execution state as an encoded RunStateSnapshot.
	inspectionState inspectionKind = "state"
)

type inspection struct {
	Kind       inspectionKind `json:"kind"`
	RunId      string         `json:"runId"`
	Head       uint64         `json:"head"`
	BatchCount int            `json:"batchCount"`
	// Encoded preserves exact codec bytes. Reformatting JSON can change an integrity digest or
	// lose precision in a JavaScript number. The browser parses a separate view for inspection.
	Encoded string `json:"encoded,omitempty"`
	// Decoded is diagnostic JSON of the recovered value, not a replacement recovery format.
	Decoded      string `json:"decoded"`
	EncodedBytes int    `json:"encodedBytes"`
	DecodedBytes int    `json:"decodedBytes"`
}

func (app *application) handleInspect(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	kind, path := inspectionKind(query.Get("kind")), replayPath(query.Get("path"))
	if kind != inspectionView && kind != inspectionState {
		writeJSON(w, 400, map[string]string{"detail": "Select view or state for inspection."})
		return
	}
	if path != replayBatches && path != replayCapture {
		writeJSON(w, 400, map[string]string{"detail": "Select batches or capture for replay."})
		return
	}
	runId := query.Get("runId")
	data, exists := app.store.read(runId)
	if !exists {
		writeJSON(w, 404, map[string]string{"detail": "Conversation not found."})
		return
	}
	if data.head == 0 {
		writeJSON(w, 409, map[string]string{"detail": "No accepted savepoint is available yet."})
		return
	}
	// This fixed read owns immutable byte references. Inspection cannot see provisional worker
	// state or call models, tools, output processing, or custom LoopData restore callbacks.
	format := query.Get("format")
	if format != "" && (kind != inspectionView || (format != "display" && format != "archive")) {
		writeJSON(w, 400, map[string]string{"detail": "Select display or archive for a RunView."})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if format == "archive" {
		// A later turn can finish while the operator reads the display. Export precisely its
		// original prefix, even if the latest RunView has advanced.
		count, err := strconv.Atoi(query.Get("batches"))
		if err != nil || count < 1 || count > len(data.batches) {
			writeJSON(w, 400, map[string]string{"detail": "Invalid archive batch count."})
			return
		}
		data.batches = data.batches[:count]
		app.exportView(w, runId, data)
		return
	}
	result, err := app.inspectData(runId, data, kind, path, format == "display")
	if err != nil {
		log.Printf("inspect %s for run %s: %v", kind, runId, err)
		writeJSON(w, 500, map[string]string{
			"detail": "Cannot inspect saved data. Check server logs.",
		})
		return
	}
	writeJSON(w, 200, result)
}

func (app *application) inspectData(runId string, data *storedBytes,
	kind inspectionKind, path replayPath, displayOnly bool,
) (*inspection, error) {
	var decoded []byte
	var encoded []byte
	var err error
	if kind == inspectionState {
		state, loadErr := app.store.load(runId, data, path)
		if loadErr != nil {
			return nil, loadErr
		}
		encoded, err = app.store.codecs.MarshalRunState(state)
		if err == nil {
			decoded, err = json.Marshal(state)
		}
	} else {
		view, loadErr := app.store.archive(runId, data)
		if loadErr != nil {
			return nil, loadErr
		}
		decoded, err = app.store.codecs.MarshalRunViewDisplay(view)
		if err == nil && !displayOnly {
			// The optional download can exceed the store's byte limit even when every saved
			// batch was valid. Keep the inspection available and report the export failure.
			var exportErr error
			encoded, exportErr = app.store.codecs.Marshal(view)
			if exportErr != nil {
				log.Printf("export RunView for run %s: %v", runId, exportErr)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return &inspection{Kind: kind, RunId: runId, Head: data.head, BatchCount: len(data.batches),
		Encoded: string(encoded), Decoded: string(decoded),
		EncodedBytes: len(encoded), DecodedBytes: len(decoded)}, nil
}

func (app *application) exportView(w http.ResponseWriter, runId string, data *storedBytes) {
	view, err := app.store.archive(runId, data)
	var wire []byte
	if err == nil {
		wire, err = app.store.codecs.Marshal(view)
	}
	if err != nil {
		log.Printf("export RunView for run %s: %v", runId, err)
		writeJSON(w, 500, map[string]string{"detail": "Cannot export this archive. Check server logs."})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(wire); err != nil {
		log.Printf("send archive for run %s: %v", runId, err)
	}
}
