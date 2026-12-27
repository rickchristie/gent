package gent

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"testing"
)

// Keep the application save method cheap so the benchmark measures Gent's share of the work.
// The same JSON is returned on every call. The recorder still serializes every accepted batch.
type checkpointMemory struct{ body json.RawMessage }

func (*checkpointMemory) ResetTurn()             {}
func (*checkpointMemory) CheckpointType() string { return "test.memory" }
func (*checkpointMemory) CheckpointVersion() int { return 1 }
func (m *checkpointMemory) SaveCheckpointState() (*EncodedValue, error) {
	return &EncodedValue{Type: m.CheckpointType(), Version: 1, Data: m.body}, nil
}

func (m *checkpointMemory) RestoreCheckpointState(value *EncodedValue) error {
	m.body = bytes.Clone(value.Data)
	return nil
}

func checkpointPayload(n int) json.RawMessage {
	rng := rand.New(rand.NewPCG(19, 47))
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	body := make([]byte, n)
	body[0], body[n-1] = '"', '"'
	for i := 1; i < n-1; i++ {
		body[i] = letters[rng.IntN(len(letters))]
	}
	return body
}

func recordCheckpoints(
	b *testing.B, codecs *CodecRegistry, body json.RawMessage,
) (string, [][]byte) {
	b.Helper()
	recorder := &runStateRecorder{codecs: codecs}
	loop := &turnTestLoop{next: func(execCtx *ExecutionContext) (*AgentLoopResult, error) {
		for range 97 {
			if err := execCtx.CommitCheckpoint(PhaseDecisionReady); err != nil {
				return nil, err
			}
		}
		return acceptTurnText(execCtx, "Done")
	}}
	runner := NewRunner[string](loop, &Config{
		Codecs: codecs, Recorder: recorder,
		NewLoopData: func() LoopData { return &checkpointMemory{body} },
	})
	execCtx, err := runner.NewExecutionContext(b.Context(), "memory")
	if err != nil {
		b.Fatal(err)
	}
	defer execCtx.Release()
	if _, _, err = runner.NewTurn(execCtx, NewTask(TextPart("Test"))); err != nil {
		b.Fatal(err)
	}
	return execCtx.RunId(), recorder.batches
}

// Measure the complete archive separately from one standalone recovery or inspection document.
func BenchmarkCheckpointMemory(b *testing.B) {
	for _, policy := range []CodecCompression{CodecCompressionNone, CodecCompressionSnappy} {
		codecs := NewCodecRegistry(WithCodecCompression(policy))
		for _, sample := range []struct {
			name string
			body json.RawMessage
		}{
			{"small", json.RawMessage(`{}`)},
			{"repeated", append(append([]byte{'"'}, bytes.Repeat([]byte("a"), 10238)...), '"')},
			{"mixed", checkpointPayload(10240)},
		} {
			b.Run(string(policy)+"/"+sample.name, func(b *testing.B) {
				id, batches := recordCheckpoints(b, codecs, sample.body)
				var size int
				for _, document := range batches {
					size += len(document)
				}
				replay := func(b *testing.B) *RunView {
					view := NewRunView(id)
					for _, document := range batches {
						var batch SaveBatch
						if err := codecs.Unmarshal(document, &batch); err != nil {
							b.Fatal(err)
						}
						applied, err := view.Apply(&batch, codecs)
						if err != nil || applied.Status != ApplyApplied {
							b.Fatal(applied, err)
						}
					}
					return view
				}
				view := replay(b)
				snapshot, err := codecs.MarshalRunState(view.replay)
				if err != nil {
					b.Fatal(err)
				}
				archive, err := codecs.Marshal(view)
				if err != nil {
					b.Fatal(err)
				}
				b.Run("save", func(b *testing.B) {
					for b.Loop() {
						recordCheckpoints(b, codecs, sample.body)
					}
					b.ReportMetric(float64(len(batches)), "batches/op")
					b.ReportMetric(float64(size), "stored-B/op")
					b.ReportMetric(float64(len(snapshot)), "snapshot-B/op")
					b.ReportMetric(float64(len(archive)), "view-B/op")
				})
				b.Run("replay", func(b *testing.B) {
					for b.Loop() {
						replay(b)
					}
				})
			})
		}
	}
}
