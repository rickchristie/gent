package toolchain

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/stretchr/testify/assert"
)

func TestProgramAutomaticResultsAndForwarding(t *testing.T) {
	type input struct{ forward bool }
	type expected struct {
		byteCount int
		omissions int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"omitted", input{}, expected{0, 1}},
		{"forwarded", input{true}, expected{1, 0}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			tool := gent.DefineTool("receipt", func(context.Context, gent.LoopData, struct{}) (
				*gent.ToolExecutionResponse, error,
			) {
				parts, err := gent.NewParts().Data(map[string]any{"id": "O1"}).PDF([]byte("%PDF-saved")).Build()
				if err != nil {
					return nil, err
				}
				return &gent.ToolExecutionResponse{Status: gent.ToolExecuted, Parts: parts,
					Instructions: "Check the receipt."}, nil
			}).MustBuild()
			wrapper := NewJsToolChainWrapper(New().RegisterTool(tool))
			code := `const reply=tool.call({tool:"receipt",args:{}});`
			if test.input.forward {
				code += `reply.parts[1].data[0] = 0;
tool.forward(reply.parts.filter(p=>p.kind==="bytes"));`
			}
			files := tt.Files()
			config := &gent.Config{AttachmentStore: files}
			runToolScenario(t, wrapper, config, func(execCtx *gent.ExecutionContext) {
				records, err := executeTestCode(wrapper, execCtx, code)
				if !assert.NoError(t, err) {
					return
				}
				outer := records[0]
				writes := files.Writes()
				if !assert.Len(t, writes, 1) {
					return
				}
				ref := tt.FileRef(t, writes[0].Id, "application/pdf", []byte("%PDF-saved"))
				bytes, omissions := 0, 0
				var data []any
				for _, part := range outer.Response().Parts() {
					switch value := part.(type) {
					case *gent.AttachmentRef:
						bytes++
						assert.Equal(t, ref, value)
					case gent.DataContent:
						data = append(data, value.Value())
					case gent.TextContent:
						if value.Text == gent.DefaultSteeringMessages().PTCBytesOmitted+
							" MIME type: application/pdf." {
							omissions++
						}
					}
				}
				assert.Equal(t, test.expected, expected{bytes, omissions})
				assert.Equal(t, []any{map[string]any{"id": "O1"}}, data)
				innerCount := 0
				for _, event := range toolEvents(t, execCtx) {
					after, ok := event.Payload.(*gent.AfterToolCallEvent)
					if !ok || after.ToolName != "receipt" {
						continue
					}
					innerCount++
					record := after.Output.(*gent.ToolCallRecord)
					assert.Equal(t, ref, record.Response().Parts()[1])
					assert.Equal(t, gent.TextPart("Check the receipt."), record.Response().Parts()[2])
				}
				assert.Equal(t, 1, innerCount)
				assert.Equal(t, gent.TextPart("<output>\nCode executed successfully.\n</output>"),
					outer.Response().Parts()[len(outer.Response().Parts())-1])
			})
		})
	}
}

func TestProgramErrorGuidanceIsAutomatic(t *testing.T) {
	config := &gent.Config{SteeringMessages: &gent.SteeringMessages{ToolError: "SAFE ERROR"}}
	chain := New().RegisterTool(gent.DefineTool("fail", func(
		context.Context, gent.LoopData, struct{},
	) (
		*gent.ToolExecutionResponse, error,
	) {
		return &gent.ToolExecutionResponse{Status: gent.ToolExecuted,
			Parts: []gent.ContentPart{gent.TextPart("PRIVATE RETURN")}}, errors.New("PRIVATE ERROR")
	}).MustBuild())
	wrapper := NewJsToolChainWrapper(chain)
	runToolScenario(t, wrapper, config, func(execCtx *gent.ExecutionContext) {
		records, err := executeTestCode(wrapper, execCtx,
			`const r=tool.call({tool:"fail",args:{}});console.log(r.kind,r.executionStatus);`)
		assert.NoError(t, err)
		parts := records[0].Response().Parts()
		assert.Equal(t, []gent.ContentPart{gent.TextPart("SAFE ERROR"),
			gent.TextPart("<output>\ncall_error undefined\n</output>")}, parts[1:])
		assert.Equal(t, 1, execCtx.Stats().GetCounter(gent.SCToolCallsErrorTotal))
	})
}

func TestProgramPrevalidationAndRuntimeCorrection(t *testing.T) {
	type input struct {
		code          string
		prevalidation bool
	}
	type expected struct {
		calls  int
		status gent.ToolStatus
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"literal", input{`tool.call({tool:"read",args:{id:3}});`, true},
			expected{0, gent.ToolInvalidArguments}},
		{"dynamic", input{`const value=3;tool.call({tool:"read",args:{id:value}});`, false},
			expected{0, gent.ToolExecuted}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			tool := gent.DefineTool("read", func(context.Context, gent.LoopData, validationInput) (
				*gent.ToolExecutionResponse, error,
			) {
				calls++
				return capturedToolResponse("read", nil)
			}).MustBuild()
			wrapper := NewJsToolChainWrapper(New().RegisterTool(tool))
			if test.input.prevalidation {
				wrapper.WithCodeOutputWrapper(func(string) string {
					t.Error("prevalidation must bypass the script output wrapper")
					return ""
				})
			}
			runToolScenario(t, wrapper, &gent.Config{}, func(execCtx *gent.ExecutionContext) {
				records, err := executeTestCode(wrapper, execCtx, test.input.code)
				assert.NoError(t, err)
				assert.Equal(t, test.expected, expected{calls, records[0].Execution().Status})
				// Both paths use the same complete schema correction core.
				var correction string
				if test.input.prevalidation {
					correction = records[0].Execution().Instructions
				} else {
					for _, event := range toolEvents(t, execCtx) {
						if after, ok := event.Payload.(*gent.AfterToolCallEvent); ok && after.ToolName == "read" {
							correction = after.Output.(*gent.ToolCallRecord).Execution().Instructions
						}
					}
					expectedSchema := `{
  "additionalProperties": false,
  "properties": {
    "id": {
      "type": "string"
    }
  },
  "required": [
    "id"
  ],
  "type": "object"
}`
					assert.Equal(t, "Invalid arguments for tool \"read\".\nargs.id: expected string.\n"+
						"Expected input schema:\n"+expectedSchema, correction)
				}
				assert.NotEmpty(t, correction)
			})
		})
	}
}

func TestProgramTimeoutAndSuccessfulReset(t *testing.T) {
	wrapper := NewJsToolChainWrapper(New()).WithCodeTimeout(time.Millisecond)
	runToolScenario(t, wrapper, &gent.Config{}, func(execCtx *gent.ExecutionContext) {
		records, err := executeTestCode(wrapper, execCtx, `while(true){}`)
		assert.NoError(t, err)
		assert.Equal(t, gent.ToolExecuted, records[0].Execution().Status)
		assert.Equal(t, 1, execCtx.Stats().GetCounter(gent.SCCodeExecutionsError))
		assert.Equal(t, float64(1), execCtx.Stats().GetGauge(gent.SGCodeExecutionsErrorConsecutive))
		wrapper.WithCodeTimeout(time.Second)
		records, err = executeTestCode(wrapper, execCtx, `console.log("done");`)
		assert.NoError(t, err)
		assert.Equal(t, "<output>\ndone\n</output>", recordText(records[0]))
		assert.Equal(t, float64(0), execCtx.Stats().GetGauge(gent.SGCodeExecutionsErrorConsecutive))
	})
}
