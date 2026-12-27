package examples

import (
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/executor"
	"github.com/rickchristie/gent/genttest"
	"github.com/rickchristie/gent/output"
	"github.com/rickchristie/gent/toolchain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestQueuedLoopData(t *testing.T) {
	writer, err := progressCodecs()
	require.NoError(t, err)
	document, err := queueCheck(t.Context(), writer)
	require.NoError(t, err)
	codecs, err := progressCodecs()
	require.NoError(t, err)
	store := NewMemoryStore()
	h := genttest.NewHarness(t, genttest.Script{
		genttest.ToolCall{Name: "mark_checked"}, genttest.Answer{Text: "Done."},
	})
	var task gent.Task
	require.NoError(t, codecs.Unmarshal(document, &task))
	chain := toolchain.New()
	chain.RegisterTool(gent.DefineTool("mark_checked", markChecked).MustBuild())
	cfg := &gent.Config{Runtime: h.Runtime(), Codecs: codecs, ToolChain: chain,
		Recorder: &BatchRecorder{Codecs: codecs, Store: store}}
	runner := executor.NewRunner(react.NewLoop(gent.DefaultModelId, output.NewTextOutput()), cfg)
	result, err := runner.Recorded().Run(t.Context(), "check", &task)
	require.NoError(t, err)
	assert.Equal(t, gent.ExecutionFinished, result.Status)
	saved := store.Read(h.Calls()[0].RunId)
	reader, err := progressCodecs()
	require.NoError(t, err)
	progress, err := readProgress(reader, saved.Outcome.Document)
	require.NoError(t, err)
	assert.Equal(t, Progress{Files: 11, TurnFiles: 1}, progress)
}
