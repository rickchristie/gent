package genttest_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type incompatibleNotes struct {
	noteMemory
	version int
	err     error
}

func (m *incompatibleNotes) CheckpointVersion() int { return m.version }

func (m *incompatibleNotes) SaveCheckpointState() (*gent.EncodedValue, error) {
	return nil, m.err
}

func (m *incompatibleNotes) RestoreCheckpointState(value *gent.EncodedValue) error {
	clear(value.Data)
	return m.err
}

func TestLoopDataRegistration(t *testing.T) {
	type input struct{ factories []func() gent.LoopData }
	type expected struct{ reason string }
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"nil factory", input{[]func() gent.LoopData{nil}}, expected{"gent: missing LoopData factory"}},
		{"nil data", input{[]func() gent.LoopData{func() gent.LoopData { return (*noteMemory)(nil) }}},
			expected{"gent: nil LoopData *genttest_test.noteMemory"}},
		{"invalid version",
			input{[]func() gent.LoopData{func() gent.LoopData { return &incompatibleNotes{} }}},
			expected{`gent: invalid LoopData type "test.notes" version 0`}},
		{"duplicate", input{[]func() gent.LoopData{newNotes, newNotes}},
			expected{`gent: duplicate LoopData type "test.notes" version 3`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := gent.NewCodecRegistry()
			var err error
			for _, factory := range tc.in.factories {
				err = gent.LoopDataCodec(factory).RegisterCodecs(c)
				if err != nil {
					break
				}
			}
			assert.EqualError(t, err, tc.want.reason)
		})
	}
}

func TestLoopDataAdmissionFailures(t *testing.T) {
	cause := errors.New("cannot load notes")
	type input struct {
		factory func() gent.LoopData
		edit    func(*gent.SavedCheckpointState)
	}
	type expected struct {
		reason string
		cause  error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"missing binding", input{},
			expected{`gent: no LoopData factory for "test.notes" version 3`, nil}},
		{"wrong type", input{newNotes, func(s *gent.SavedCheckpointState) { s.Type = "other" }},
			expected{`gent: no LoopData factory for "other" version 3`, nil}},
		{"wrong version", input{newNotes, func(s *gent.SavedCheckpointState) { s.Version++ }},
			expected{`gent: no LoopData factory for "test.notes" version 4`, nil}},
		{"malformed", input{newNotes, func(s *gent.SavedCheckpointState) { s.Value.Data = nil }},
			expected{"gent: invalid initial LoopData", nil}},
		{"bad inner codec", input{newNotes, func(s *gent.SavedCheckpointState) { s.Value.Version++ }},
			expected{
				`gent: restore initial LoopData "test.notes" version 3: wrong note encoding notes.json v8`,
				nil}},
		{"restore error", input{factory: func() gent.LoopData {
			return &incompatibleNotes{version: 3, err: cause}
		}}, expected{`gent: restore initial LoopData "test.notes" version 3: cannot load notes`, cause}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := queuedNotes(t, privateNotes{Notes: []string{"secret"}})
			if tc.in.edit != nil {
				tc.in.edit(task.InitialLoopData)
			}
			c := gent.NewCodecRegistry()
			if tc.in.factory != nil {
				require.NoError(t, gent.LoopDataCodec(tc.in.factory).RegisterCodecs(c))
			}
			if tc.in.factory == nil {
				prepared, err := c.PrepareTask(t.Context(), task, nil)
				assert.Nil(t, prepared)
				assert.EqualError(t, err, tc.want.reason)
			}
			store := &testStore{codecs: c}
			h := genttest.NewHarness(t, genttest.Script{genttest.Answer{Text: "Unexpected."}})
			runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()),
				&gent.Config{Codecs: c, Runtime: h.Runtime(), Recorder: store})
			before := string(task.InitialLoopData.Value.Data)
			result, err := runner.Recorded().Run(t.Context(), "invalid", task)
			assert.Nil(t, result)
			assert.EqualError(t, err, tc.want.reason)
			if tc.want.cause != nil {
				assert.ErrorIs(t, err, tc.want.cause)
			}
			assert.Equal(t, before, string(task.InitialLoopData.Value.Data))
			assert.Empty(t, store.rows)
			h.AssertModelCalls(t, gent.DefaultModelId, 0)
		})
	}
}

func TestLoopDataOutcomeErrors(t *testing.T) {
	cause := errors.New("private failure")
	task := queuedNotes(t, privateNotes{Notes: []string{"keep"}})
	failed := &incompatibleNotes{version: 3, err: cause}
	require.ErrorIs(t, task.SetInitialLoopData(failed), cause)
	c := noteRegistry(t)
	run := genttest.Record(t, genttest.Scenario{Task: task, Codecs: c})
	require.NoError(t, run.Err)
	opened, err := c.OpenOutcome(run.StoredOutcome(t).Document)
	require.NoError(t, err)
	// A bare SavedOutcome still opens. It has no independent copy of the root component.
	bare, err := c.Marshal(run.RunState(t).CurrentTurnOutcome())
	require.NoError(t, err)
	legacy, err := c.OpenOutcome(bare)
	require.NoError(t, err)
	type input struct {
		out *gent.Outcome
		dst gent.LoopData
	}
	type expected struct {
		reason string
		cause  error
	}
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"absent", input{legacy, newNotes()}, expected{"gent: saved outcome has no LoopData", nil}},
		{"nil", input{opened, nil}, expected{"gent: missing LoopData", nil}},
		{"type", input{opened, gent.NewBasicLoopData()}, expected{
			`gent: outcome LoopData is "test.notes" version 3, destination is ` +
				`"gent:basic_loop_data" version 1`, nil}},
		{"version", input{opened, &incompatibleNotes{version: 4}}, expected{
			`gent: outcome LoopData is "test.notes" version 3, destination is "test.notes" version 4`, nil}},
		{"restore", input{opened, failed}, expected{
			`gent: restore outcome LoopData "test.notes" version 3: private failure`, cause}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.in.out.RestoreLoopData(tc.in.dst)
			assert.EqualError(t, err, tc.want.reason)
			if tc.want.cause != nil {
				assert.ErrorIs(t, err, tc.want.cause)
			}
			text, err := tc.in.out.Text()
			require.NoError(t, err)
			assert.Equal(t, "OK", text)
		})
	}
	data := new(noteMemory)
	require.NoError(t, opened.RestoreLoopData(data))
	assert.Equal(t, privateNotes{Notes: []string{"keep"}}, data.privateNotes)
}

func TestLoopDataMissingRestoreBinding(t *testing.T) {
	task := queuedNotes(t, privateNotes{})
	run := genttest.Record(t, genttest.Scenario{Task: task, Codecs: noteRegistry(t)})
	require.NoError(t, run.Err)
	loop := react.NewLoop(gent.DefaultModelId, output.NewTextOutput())
	runner := executor.NewRunner(loop, &gent.Config{})
	result, err := runner.Restore(t.Context(), run.RunState(t))
	require.NoError(t, err)
	assert.Equal(t, &gent.RestoreResult{Status: gent.RestoreIncompatible,
		Detail: `gent: missing or incompatible LoopData "test.notes" version 3`}, result)
}

func TestLoopDataVersionBoundary(t *testing.T) {
	data := &gent.SavedCheckpointState{Type: "test.notes", Version: 3,
		Value: gent.EncodedValue{Type: "notes.json", Version: 7, Data: []byte(`{}`)}}
	type input struct {
		plain, withData any
		field           string
	}
	type expected struct{ v1, v2 int }
	type testCase struct {
		name string
		in   input
		want expected
	}
	for _, tc := range []testCase{
		{"Task", input{gent.Task{}, gent.Task{InitialLoopData: data}, "InitialLoopData"}, expected{1, 2}},
		{"SavedOutcome", input{gent.SavedOutcome{}, gent.SavedOutcome{LoopData: data}, "LoopData"},
			expected{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			codecs := gent.NewCodecRegistry()
			original, err := codecs.Encode(tc.in.plain)
			require.NoError(t, err)
			assert.Equal(t, tc.want.v1, original.Version)
			current, err := codecs.Encode(tc.in.withData)
			require.NoError(t, err)
			assert.Equal(t, tc.want.v2, current.Version)
			assert.Equal(t, original.Type, current.Type)
			restored, err := codecs.Decode(current)
			require.NoError(t, err)
			assert.Equal(t, tc.in.withData, restored)
			original.Version, current.Version = tc.want.v2, tc.want.v1
			for _, invalid := range []gent.EncodedValue{original, current} {
				value, err := codecs.Decode(invalid)
				assert.Nil(t, value)
				assert.EqualError(t, err, fmt.Sprintf("gent: invalid %s for %s version %d",
					tc.in.field, invalid.Type, invalid.Version))
			}
		})
	}
}
