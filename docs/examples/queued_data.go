package examples

import (
	"context"

	"github.com/rickchristie/gent"
)

func progressCodecs() (*gent.CodecRegistry, error) {
	// docs:start queued-data-factory
	codecs := gent.NewCodecRegistry()
	if err := codecs.RegisterType("example:progress-value", 1, Progress{}); err != nil {
		return nil, err
	}
	provider := gent.LoopDataCodec(func() gent.LoopData {
		return &LoopData{codecs: codecs}
	})
	if err := provider.RegisterCodecs(codecs); err != nil {
		return nil, err
	}
	// docs:end queued-data-factory
	return codecs, nil
}

// docs:start queued-data-submit
func queueCheck(ctx context.Context, codecs *gent.CodecRegistry) ([]byte, error) {
	task := gent.NewTask(gent.TextPart("Check the next file."))
	initial := &LoopData{Progress: Progress{Files: 10}, codecs: codecs}
	if err := task.SetInitialLoopData(initial); err != nil {
		return nil, err
	}
	prepared, err := codecs.PrepareTask(ctx, task, nil)
	if err != nil {
		return nil, err
	}
	return codecs.Marshal(prepared)
}

// docs:end queued-data-submit

// docs:start queued-data-tool
func markChecked(_ context.Context, data gent.LoopData, _ struct{}) (
	*gent.ToolExecutionResponse, error,
) {
	progress := data.(*LoopData)
	progress.Files++
	progress.TurnFiles++
	return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Instructions: "Recorded."}, nil
}

// docs:end queued-data-tool

// docs:start queued-data-read
func readProgress(codecs *gent.CodecRegistry, document []byte) (Progress, error) {
	outcome, err := codecs.OpenOutcome(document)
	if err != nil {
		return Progress{}, err
	}
	data := &LoopData{codecs: codecs}
	if err := outcome.RestoreLoopData(data); err != nil {
		return Progress{}, err
	}
	return data.Progress, nil
}

// docs:end queued-data-read
