// Package genttest builds integration fixtures with Gent's real Runner, storage and replay.
// Use Record to create database rows and FromStoredBatches to check rows saved by the
// application. Use CallTool for one application tool and NewHarness for workers.
// Models run locally. Give application tools test clients for their external dependencies.
package genttest

import (
	"errors"

	"github.com/rickchristie/gent"
)

// Script supplies an ordered sequence for a model or one synthetic Record fixture.
// Configure steps and their nested values before sharing the script with workers.
type Script []Step

// Step is one response or fixture operation. Runtime accepts Answer, Refusal, ToolCall and
// ModelError. Record also supplies synthetic history, events, stops and loop failures.
type Step interface{ scriptStep() Step }

// Answer supplies a local text candidate. Use the format expected by
// the processor, such as a JSON document. Add a correction after a rejected candidate.
// Call supplies provider and model metadata. The application loop owns operation IDs.
type Answer struct {
	Text  string
	Call  gent.ModelCall
	Usage gent.GenerationInfo
}

// Refusal returns an explicit provider refusal and finishes the turn with its saved reason.
type Refusal struct {
	Code  string
	Text  string
	Call  gent.ModelCall
	Usage gent.GenerationInfo
}

// ToolCall requests one native tool. Arguments is a JSON object; empty selects {}.
// Only Record accepts Result and Err. CallTool and a Harness use the application ToolChain.
type ToolCall struct {
	Name      string
	Arguments string
	Result    []gent.ContentPart
	Err       error
}

// ModelError returns a provider failure. The application loop controls fallback or retry.
type ModelError struct{ Err error }

func (s ModelError) scriptStep() Step { return s }

// HistoryMessage appends a selected history entry. Metadata is stored on the entry.
type HistoryMessage struct {
	Role     gent.ChatMessageType
	Parts    []gent.ContentPart
	Metadata map[string]any
}

// CommonEvent publishes application data through the normal recording path.
type CommonEvent struct {
	Name, Description string
	Data              any
}

// Stop requests a recoverable pause. Continue starts with the following step.
type Stop struct{}

// Failure returns Err from Loop.Next. The last accepted step remains recoverable.
// Use a corrected script at the same position to test worker replacement.
type Failure struct{ Err error }

func (s Answer) scriptStep() Step         { return s }
func (s Refusal) scriptStep() Step        { return s }
func (s ToolCall) scriptStep() Step       { return s }
func (s HistoryMessage) scriptStep() Step { return s }
func (s CommonEvent) scriptStep() Step    { return s }
func (s Stop) scriptStep() Step           { return s }
func (s Failure) scriptStep() Step        { return s }

var errScriptEnd = errors.New("genttest: script ended before the turn finished")
