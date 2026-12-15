// Package genttest builds integration fixtures with Gent's real Runner, storage and replay.
// Use Record for database tests and NewHarness when the application owns worker execution.
// All scripted models and tools run locally.
package genttest

import (
	"errors"

	"github.com/rickchristie/gent"
)

// Script contains the steps of one turn. A new turn starts at the first step.
// Configure steps and their nested values before sharing the script with workers.
type Script []Step

// Step is one scripted loop iteration. Use Answer, Refusal, ToolCall, HistoryMessage,
// CommonEvent, Stop, or Failure. The Runner supplies the actual events and save boundaries.
type Step interface{ scriptStep() Step }

// Answer supplies a local text candidate. With RunnerWithOutput, use the format expected by
// the processor, such as a JSON document. A rejected candidate needs a later correction step.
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
// The local tool returns Result or Err. A configured application ToolChain supplies its own
// handlers instead. A handled tool failure allows the script to continue.
type ToolCall struct {
	Name      string
	Arguments string
	Result    []gent.ContentPart
	Err       error
}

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
