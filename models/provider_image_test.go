package models

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/rickchristie/gent/agents/react"
	"github.com/rickchristie/gent/internal/tt"
	"github.com/rickchristie/gent/output"
	"github.com/stretchr/testify/assert"
)

// Grok sent this complete edit tag in an assistant message alongside a native JPEG.
const xaiLiveImageEditTag = `<grok type="imagine_image_to_image" ` +
	`prompt="Add a single green leaf beside the orange watering can, resting near the can on or ` +
	`beside the blue stool. Keep the orange watering can, blue stool, and two white stones ` +
	`exactly as they are. Same illustration style, same composition." ` +
	`image_id="43101d78-a9e5-435e-8b4e-0d05a4053848_call-` +
	`e63b5a91-5c9b-414b-8c91-cb2d72899576-0" />`

func imageFixture(t *testing.T, width int, fill color.RGBA) gent.BinaryContent {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, 1))
	for x := range width {
		img.Set(x, 0, fill)
	}
	var buffer bytes.Buffer
	if !assert.NoError(t, jpeg.Encode(&buffer, img, nil)) {
		t.FailNow()
	}
	return gent.BinaryContent{MIMEType: "image/jpeg", Data: buffer.Bytes()}
}

func imageResponse(provider string, images []gent.BinaryContent, reference, extraText bool) string {
	var parts []any
	if extraText {
		switch provider {
		case "openai", "xai":
			parts = append(parts, map[string]any{"type": "message", "role": "assistant",
				"content": []any{map[string]any{"type": "output_text", "text": "Here are the images."}}})
		case "gemini", "vertexai":
			parts = append(parts, map[string]any{"text": "Here are the images."})
		}
	}
	for index, part := range images {
		encoded := base64.StdEncoding.EncodeToString(part.Data)
		uri := "data:" + part.MIMEType + ";base64," + encoded
		if reference {
			uri = []string{"https://images.test/one", "https://images.test/two"}[index]
		}
		switch provider {
		case "openai", "xai":
			parts = append(parts, map[string]any{"type": "image_generation_call", "status": "completed",
				"output_format": "jpeg", "result": encoded})
		case "gemini", "vertexai":
			part := map[string]any{"inlineData": map[string]any{"mimeType": part.MIMEType, "data": encoded}}
			if reference {
				part = map[string]any{"fileData": map[string]any{"mimeType": "image/jpeg", "fileUri": uri}}
			}
			parts = append(parts, part)
		case "openrouter":
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{
				"url": uri}})
		}
	}
	if provider == "xai" {
		// The first response has a caption and must fail. The edited images must pass and
		// remain available after restoration even when Grok sends an edit tag with them.
		markup := xaiLiveImageEditTag
		if extraText {
			markup = `<grok type="render_image" image_id="image-1" />
<grok:function_call name="imagine_text_to_image">
<parameter name="prompt">Draw two stones.</parameter>
</grok:function_call>`
		}
		parts = append(parts, map[string]any{"type": "message", "role": "assistant", "content": []any{
			map[string]any{"type": "output_text", "text": markup}}})
	}
	var value any
	switch provider {
	case "openai", "xai":
		value = map[string]any{"type": "response.completed", "response": map[string]any{
			"status": "completed", "output": parts}}
	case "gemini", "vertexai":
		value = map[string]any{"candidates": []any{map[string]any{"finishReason": "STOP",
			"content": map[string]any{"role": "model", "parts": parts}}}}
	case "openrouter":
		message := map[string]any{"role": "assistant", "images": parts}
		if extraText {
			message["content"] = "Here are the images."
		}
		value = map[string]any{"choices": []any{map[string]any{"message": message,
			"finish_reason": "stop"}}}
	}
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	if provider == "openai" || provider == "xai" {
		return "data: " + string(data) + `

`
	}
	return string(data)
}

func TestProvidersImageCorrectionAndOfflineRestore(t *testing.T) {
	type input struct {
		provider  string
		reference bool
	}
	type expected struct {
		requests, downloads, validations int
		localRejected                    int
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	cases := []testCase{
		{"OpenAI", input{"openai", false}, expected{2, 0, 1, 1}},
		{"xAI", input{"xai", false}, expected{2, 0, 1, 1}},
		{"Gemini inline", input{"gemini", false}, expected{2, 0, 1, 1}},
		{"Gemini reference", input{"gemini", true}, expected{2, 4, 1, 1}},
		{"Vertex inline", input{"vertexai", false}, expected{2, 0, 1, 1}},
		{"Vertex reference", input{"vertexai", true}, expected{2, 4, 1, 1}},
		{"OpenRouter inline", input{"openrouter", false}, expected{2, 0, 1, 1}},
		{"OpenRouter reference", input{"openrouter", true}, expected{2, 4, 1, 1}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			images := []gent.BinaryContent{imageFixture(t, 1, color.RGBA{R: 255, A: 255}),
				imageFixture(t, 2, color.RGBA{B: 255, A: 255})}
			var requests, downloads, validations int
			var bodies []map[string]any
			client := &http.Client{Transport: responseTransport(func(request *http.Request) (
				*http.Response, error,
			) {
				if request.URL.Host == "images.test" {
					downloads++
					assert.Empty(t, request.Header.Get("Authorization"))
					assert.Empty(t, request.Header.Get("X-Goog-Api-Key"))
					part := images[0]
					if request.URL.Path == "/two" {
						part = images[1]
					}
					return &http.Response{StatusCode: 200,
						Header: http.Header{"Content-Type": {part.MIMEType}},
						Body:   io.NopCloser(bytes.NewReader(part.Data))}, nil
				}
				if request.Method == http.MethodGet {
					return fixtureHTTP(routerFixture, "application/json"), nil
				}
				requests++
				if requests > 2 {
					return nil, errors.New("unexpected image retry")
				}
				var body map[string]any
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					return nil, err
				}
				bodies = append(bodies, body)
				mime := "application/json"
				if test.input.provider == "openai" || test.input.provider == "xai" {
					mime = "text/event-stream"
				}
				return fixtureHTTP(imageResponse(test.input.provider, images, test.input.reference,
					requests == 1), mime), nil
			})}
			newOutput := func() *output.ImageOutput {
				return output.NewImageOutput().SetAllowedMIMETypes("image/jpeg").SetMaxWidth(2).SetMaxHeight(1).
					SetMaxFileSizeBytes(max(len(images[0].Data), len(images[1].Data))).
					SetCustomValidator("image-rules/v1", func(_ *gent.ExecutionContext,
						value []gent.BinaryContent,
					) (*gent.OutputValidationResult, error) {
						validations++
						assert.Equal(t, images, value)
						return &gent.OutputValidationResult{Accepted: true}, nil
					})
			}
			runner, execCtx := newModelExecution(t, context.Background(),
				react.NewLoop(gent.DefaultModelId, newOutput()),
				&gent.Config{Runtime: tt.Runtime(fixtureModel(test.input.provider, client))})
			value, result, err := runner.NewTurn(execCtx,
				gent.NewTask(gent.TextPart("Return only two JPEG images.")))
			if !assert.NoError(t, err) {
				return
			}
			var delivery []gent.ContentPart
			for i, file := range images {
				id := result.Output[i].(*gent.AttachmentRef).Id
				delivery = append(delivery, tt.FileRef(t, id, file.MIMEType, file.Data))
			}
			assert.Equal(t, images, value)
			assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished, TurnId: execCtx.TurnId(),
				TerminationReason: gent.TerminationSuccess,
				Output:            delivery}, result)
			assert.Equal(t, test.expected, expected{requests, downloads, validations,
				execCtx.Stats().GetCounter(gent.SCOutputLocalRejectedTotal)})
			assertImageRequest(t, test.input.provider, bodies[0])
			saved := execCtx.Config().Recorder.(*modelTestStore).saved
			// Both the model endpoint and the image URL are unavailable after the terminal save.
			client = &http.Client{Transport: responseTransport(func(*http.Request) (*http.Response, error) {
				t.Error("terminal restore made an HTTP request")
				return nil, errors.New("reference expired")
			})}
			for range 2 {
				runner, restoredCtx := restoreModelExecution(t, context.Background(),
					react.NewLoop(gent.DefaultModelId, newOutput()),
					&gent.Config{
						Runtime:         tt.Runtime(fixtureModel(test.input.provider, client)),
						AttachmentStore: execCtx.Config().AttachmentStore}, saved)
				restored, metadata, err := runner.GetLastTurnResult(restoredCtx)
				assert.NoError(t, err)
				assert.Equal(t, images, restored)
				assert.Equal(t, &gent.ExecutionResult{Status: gent.ExecutionFinished, TurnId: execCtx.TurnId(),
					TerminationReason: gent.TerminationSuccess,
					Output:            delivery}, metadata)

			}
			assert.Equal(t, 1, validations, "restore must not run custom validation")
		})
	}
}

func assertImageRequest(t *testing.T, provider string, body map[string]any) {
	t.Helper()
	switch provider {
	case "openai", "xai":
		image := map[string]any{"type": "image_generation"}
		var choice any = "required"
		if provider == "openai" {
			image["output_format"] = "jpeg"
			choice = map[string]any{"type": "image_generation"}
		}
		assert.Equal(t, []any{image}, body["tools"])
		assert.Equal(t, choice, body["tool_choice"])
	case "vertexai":
		config := body["generationConfig"].(map[string]any)
		assert.Equal(t, []any{"IMAGE"}, config["responseModalities"])
		assert.Equal(t, map[string]any{"imageOutputOptions": map[string]any{"mimeType": "image/jpeg"}},
			config["imageConfig"])
		assert.Nil(t, config["responseFormat"])
	case "gemini":
		config := body["generationConfig"].(map[string]any)
		assert.Equal(t, []any{"IMAGE"}, config["responseModalities"])
		assert.Equal(t, map[string]any{"image": map[string]any{"delivery": "INLINE",
			"mimeType": "IMAGE_JPEG"}}, config["responseFormat"])
	case "openrouter":
		assert.Equal(t, []any{"image"}, body["modalities"])
	}
}
