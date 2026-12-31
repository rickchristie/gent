package models

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"image/color"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/rickchristie/gent"
	"github.com/stretchr/testify/assert"
)

func TestResponsesImageAnswerParts(t *testing.T) {
	type input struct {
		provider   string
		modalities []string
		items      []any
	}
	type expected struct {
		parts  []gent.ContentPart
		source *gent.ContentSource
		err    error
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	img := imageFixture(t, 2, color.RGBA{B: 255, A: 255})
	imageItem := map[string]any{"type": "image_generation_call", "id": "unsaved-image",
		"status": "completed", "output_format": "jpeg",
		"result": base64.StdEncoding.EncodeToString(img.Data)}
	message := func(text string) any {
		return map[string]any{"type": "message", "role": "assistant", "content": []any{
			map[string]any{"type": "output_text", "text": text}}}
	}
	source := func(ids ...string) *gent.ContentSource { return &gent.ContentSource{MessageIds: ids} }
	imageOnly := []string{"image"}
	const ref = `<grok type="image" image_id="68cd18bb-40fc-43ca-8dc9-01dfe69979c7" />`
	const second = `<grok type="image" image_id="5e432785_call-b2f34d5b-07db-4029-983f-0" />`
	const generate = `<grok type="imagine_text_to_image" prompt="A blue square" aspect_ratio="1:1" />`
	// Grok returned this generation tag before a display reference and a completed JPEG.
	const liveGenerateTag = `<grok-imagine_text_to_image prompt="Original square illustration ` +
		`of a bright orange metal watering can sitting upright on a simple blue wooden stool. ` +
		`Two smooth white stones rest on the ground beside the stool. ` +
		`Clean flat illustration style, soft even lighting, plain light ` +
		`background, no text, no watermark." aspect_ratio="1:1" />`
	const render = `<grok type="render_image" image_id="picture-1" />`
	const namedEdit = `<grok-imagine_image_to_image image_id="picture-1" prompt="Add a leaf" />`
	const function = `<grok:function_call name="imagine_text_to_image">
<parameter name="prompt">An orange can &amp; two stones</parameter>
<parameter name="aspect_ratio">1:1</parameter>
</grok:function_call>`
	const unknown = `<grok type="text" prompt="A blue square" />`
	const nested = `<grok type="image" image_id="one">Here is the image.</grok>`
	const invalid = `<grok type="image" image_id="" />`
	const caption = "Here is the image."

	// These are the complete assistant texts from a live image-only response. The native image
	// items below have small fixture bytes. Keep the original markup in the continuation.
	var live struct {
		Generate, GenerateAndEdit, CallOnly          string
		PlainCall, PlainCallAndDisplay, EditFunction string
	}
	sample, err := os.ReadFile("testdata/xai-image-tool-calls.json")
	if !assert.NoError(t, err) || !assert.NoError(t, json.Unmarshal(sample, &live)) {
		return
	}
	const display = `<image id="29761b55-a6e7-40ae-908a-76bb4d869ede" />`
	const editCall = `<grok:tool_call>
imagine_image_to_image(prompt=Paint it blue (sky blue), then green, image_id=one)
</grok:tool_call>`
	const editFunction = `<grok:function_call name="imagine_image_to_image">
<parameter name="image_id">source</parameter>
<parameter name="prompt">Add a leaf.</parameter>
<parameter name="aspect_ratio">1:1</parameter>
</grok:function_call>`
	cases := []testCase{
		{"empty text before image", input{"openai", nil, []any{message(""), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"empty text after image", input{"openai", nil, []any{imageItem, message("")}},
			expected{[]gent.ContentPart{img}, source("output:0"), nil}},
		{"text before image", input{"openai", nil, []any{message(caption), imageItem}}, expected{
			[]gent.ContentPart{gent.TextPart(caption), img}, source("output:0", "output:1"), nil}},
		{"text after image", input{"openai", nil, []any{imageItem, message(caption)}}, expected{
			[]gent.ContentPart{img, gent.TextPart(caption)}, source("output:0", "output:1"), nil}},
		{"whitespace remains content", input{"openai", nil, []any{imageItem, message(" ")}}, expected{
			[]gent.ContentPart{img, gent.TextPart(" ")}, source("output:0", "output:1"), nil}},
		{"xAI live tool call and display", input{"xai", imageOnly,
			[]any{message(live.Generate), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI live generation and edit", input{"xai", imageOnly,
			[]any{imageItem, imageItem, message(live.GenerateAndEdit)}},
			expected{[]gent.ContentPart{img, img}, source("output:0", "output:1"), nil}},
		{"xAI live tool call without a display tag", input{"xai", imageOnly,
			[]any{message(live.CallOnly), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI live unprefixed tool call", input{"xai", imageOnly,
			[]any{message(live.PlainCall), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI live unprefixed tool call and display", input{"xai", imageOnly,
			[]any{message(live.PlainCallAndDisplay), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI unprefixed edit after image", input{"xai", imageOnly, []any{imageItem,
			message(strings.ReplaceAll(editCall, "grok:", ""))}},
			expected{[]gent.ContentPart{img}, source("output:0"), nil}},
		{"unprefixed call without image", input{"xai", imageOnly, []any{message(live.PlainCall)}},
			expected{[]gent.ContentPart{gent.TextPart(live.PlainCall)}, source("output:0"), nil}},
		{"mixed output keeps unprefixed call", input{"xai", []string{"image", "text"},
			[]any{message(live.PlainCall), imageItem}}, expected{[]gent.ContentPart{
			gent.TextPart(live.PlainCall), img}, source("output:0", "output:1"), nil}},
		{"OpenAI keeps unprefixed call", input{"openai", imageOnly,
			[]any{imageItem, message(live.PlainCall)}}, expected{[]gent.ContentPart{img,
			gent.TextPart(live.PlainCall)}, source("output:0", "output:1"), nil}},
		{"xAI display tag", input{"xai", imageOnly, []any{imageItem, message(display)}},
			expected{[]gent.ContentPart{img}, source("output:0"), nil}},
		{"xAI edit with commas and parentheses", input{"xai", imageOnly,
			[]any{message(editCall), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"tool call without native image", input{"xai", imageOnly, []any{message(live.Generate)}},
			expected{[]gent.ContentPart{gent.TextPart(live.Generate)}, source("output:0"), nil}},
		{"mixed output keeps tool call", input{"xai", []string{"image", "text"},
			[]any{imageItem, message(live.Generate)}}, expected{[]gent.ContentPart{img,
			gent.TextPart(live.Generate)}, source("output:0", "output:1"), nil}},
		{"OpenAI keeps Grok tool call", input{"openai", imageOnly,
			[]any{message(live.Generate), imageItem}}, expected{[]gent.ContentPart{
			gent.TextPart(live.Generate), img}, source("output:0", "output:1"), nil}},
		{"xAI reference after image", input{"xai", imageOnly, []any{imageItem, message(ref)}},
			expected{[]gent.ContentPart{img}, source("output:0"), nil}},
		{"xAI references before image", input{"xai", imageOnly, []any{message(ref + second), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI generation markup", input{"xai", imageOnly, []any{message(generate), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI live generation and display reference", input{"xai", imageOnly,
			[]any{message(liveGenerateTag + ref), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI two named generation tags with two images", input{"xai", imageOnly,
			[]any{message(liveGenerateTag + liveGenerateTag), imageItem, imageItem}},
			expected{[]gent.ContentPart{img, img}, source("output:1", "output:2"), nil}},
		{"xAI named generation without a completed image", input{"xai", imageOnly,
			[]any{message(liveGenerateTag)}},
			expected{[]gent.ContentPart{gent.TextPart(liveGenerateTag)}, source("output:0"), nil}},
		{"mixed output keeps named generation", input{"xai", []string{"image", "text"},
			[]any{message(liveGenerateTag), imageItem}},
			expected{[]gent.ContentPart{gent.TextPart(liveGenerateTag), img},
				source("output:0", "output:1"), nil}},
		{"OpenAI keeps named generation", input{"openai", imageOnly,
			[]any{message(liveGenerateTag), imageItem}},
			expected{[]gent.ContentPart{gent.TextPart(liveGenerateTag), img},
				source("output:0", "output:1"), nil}},
		{"xAI live edit before image", input{"xai", imageOnly,
			[]any{message(xaiLiveImageEditTag), imageItem}}, expected{[]gent.ContentPart{img},
			source("output:1"), nil}},
		{"xAI named edit after image", input{"xai", imageOnly,
			[]any{imageItem, message(namedEdit)}},
			expected{[]gent.ContentPart{img}, source("output:0"), nil}},
		{"xAI live edit without image", input{"xai", imageOnly, []any{message(xaiLiveImageEditTag)}},
			expected{[]gent.ContentPart{gent.TextPart(xaiLiveImageEditTag)}, source("output:0"), nil}},
		{"xAI live edit with mixed output", input{"xai", []string{"image", "text"},
			[]any{imageItem, message(xaiLiveImageEditTag)}}, expected{[]gent.ContentPart{img,
			gent.TextPart(xaiLiveImageEditTag)}, source("output:0", "output:1"), nil}},
		{"xAI function before image", input{"xai", imageOnly, []any{message(function), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI live edit function before image", input{"xai", imageOnly,
			[]any{message(live.EditFunction), imageItem}},
			expected{[]gent.ContentPart{img}, source("output:1"), nil}},
		{"xAI edit function with source first", input{"xai", imageOnly,
			[]any{imageItem, message(editFunction)}},
			expected{[]gent.ContentPart{img}, source("output:0"), nil}},
		{"xAI edit function without image", input{"xai", imageOnly,
			[]any{message(live.EditFunction)}},
			expected{[]gent.ContentPart{gent.TextPart(live.EditFunction)}, source("output:0"), nil}},
		{"xAI mixed output keeps edit function", input{"xai", []string{"image", "text"},
			[]any{message(live.EditFunction), imageItem}}, expected{
			[]gent.ContentPart{gent.TextPart(live.EditFunction), img},
			source("output:0", "output:1"), nil}},
		{"OpenAI keeps edit function", input{"openai", imageOnly,
			[]any{message(editFunction), imageItem}}, expected{
			[]gent.ContentPart{gent.TextPart(editFunction), img}, source("output:0", "output:1"), nil}},
		{"xAI render and image function after image", input{"xai", imageOnly,
			[]any{imageItem, message(render + function)}}, expected{[]gent.ContentPart{img},
			source("output:0"), nil}},
		{"xAI render keeps earlier caption", input{"xai", imageOnly,
			[]any{message(caption), imageItem, message(render)}}, expected{
			[]gent.ContentPart{gent.TextPart(caption), img}, source("output:0", "output:1"), nil}},
		{"xAI image function without native image", input{"xai", imageOnly, []any{message(function)}},
			expected{[]gent.ContentPart{gent.TextPart(function)}, source("output:0"), nil}},
		{"xAI mixed output includes image function", input{"xai", []string{"image", "text"},
			[]any{imageItem, message(function)}}, expected{[]gent.ContentPart{img, gent.TextPart(function)},
			source("output:0", "output:1"), nil}},
		{"xAI generation and display markup", input{"xai", imageOnly,
			[]any{imageItem, message(generate + ref)}}, expected{[]gent.ContentPart{img},
			source("output:0"), nil}},
		{"xAI reference without image", input{"xai", imageOnly, []any{message(ref)}},
			expected{[]gent.ContentPart{gent.TextPart(ref)}, source("output:0"), nil}},
		{"xAI reference preserves earlier caption", input{"xai", imageOnly,
			[]any{message(caption), imageItem, message(ref)}}, expected{
			[]gent.ContentPart{gent.TextPart(caption), img}, source("output:0", "output:1"), nil}},
		{"xAI caption with reference", input{"xai", imageOnly, []any{imageItem, message(ref + caption)}},
			expected{[]gent.ContentPart{img, gent.TextPart(ref + caption)}, source("output:0", "output:1"),
				nil}},
		{"xAI invalid reference", input{"xai", imageOnly, []any{imageItem, message(invalid)}},
			expected{[]gent.ContentPart{img, gent.TextPart(invalid)}, source("output:0", "output:1"), nil}},
		{"xAI unrelated markup", input{"xai", imageOnly, []any{imageItem, message(unknown)}},
			expected{[]gent.ContentPart{img, gent.TextPart(unknown)}, source("output:0", "output:1"), nil}},
		{"xAI nested caption", input{"xai", imageOnly, []any{imageItem, message(nested)}},
			expected{[]gent.ContentPart{img, gent.TextPart(nested)}, source("output:0", "output:1"), nil}},
		{"xAI mixed output", input{"xai", []string{"image", "text"}, []any{imageItem, message(ref)}},
			expected{[]gent.ContentPart{img, gent.TextPart(ref)}, source("output:0", "output:1"), nil}},
		{"OpenAI literal reference", input{"openai", imageOnly, []any{imageItem, message(ref)}},
			expected{[]gent.ContentPart{img, gent.TextPart(ref)}, source("output:0", "output:1"), nil}},
	}
	type literalCase struct{ name, text string }
	for _, literal := range []literalCase{
		{"caption after unprefixed call", live.PlainCallAndDisplay + caption},
		{"unrelated unprefixed call", `<tool_call>lookup(prompt=blue)</tool_call>`},
		{"unprefixed edit without a source", `<tool_call>imagine_image_to_image(prompt=x)</tool_call>`},
		{"incomplete unprefixed call", strings.TrimSuffix(live.PlainCall, "</tool_call>")},
		{"different tool namespace", strings.ReplaceAll(editCall, "grok:", "other:")},
		{"caption after tool call", live.Generate + caption},
		{"caption inside tool call", strings.Replace(live.CallOnly, ")\n", ") Caption.\n", 1)},
		{"unrelated tool call", `<grok:tool_call>lookup(prompt=blue)</grok:tool_call>`},
		{"two invocations in one call",
			`<grok:tool_call>imagine_text_to_image(prompt=blue) lookup(id=1)</grok:tool_call>`},
		{"no tool prompt", `<grok:tool_call>imagine_text_to_image(aspect_ratio=1:1)</grok:tool_call>`},
		{"empty tool prompt", `<grok:tool_call>imagine_text_to_image(prompt=, size=1)</grok:tool_call>`},
		{"edit with no source", `<grok:tool_call>imagine_image_to_image(prompt=blue)</grok:tool_call>`},
		{"nested call content",
			`<grok:tool_call>imagine_text_to_image(prompt=<b>blue</b>)</grok:tool_call>`},
		{"duplicate prompt in tool call",
			`<grok:tool_call>imagine_text_to_image(prompt=blue, prompt=red)</grok:tool_call>`},
		{"empty quoted prompt",
			`<grok:tool_call>imagine_text_to_image(prompt="")</grok:tool_call>`},
		{"caption in display", `<image id="one">A caption.</image>`},
		{"extra display attribute", `<image id="one" alt="A caption." />`},
		{"empty display ID", `<image id="" />`},
		{"caption beside edit", xaiLiveImageEditTag + caption},
		{"caption beside named generation", liveGenerateTag + caption},
		{"named generation without a prompt", `<grok-imagine_text_to_image aspect_ratio="1:1" />`},
		{"named generation with a caption inside",
			`<grok-imagine_text_to_image prompt="draw">A caption</grok-imagine_text_to_image>`},
		{"named generation with conflicting type",
			`<grok-imagine_text_to_image type="caption" prompt="draw" />`},
		{"unknown named image operation", `<grok-imagine_describe_image prompt="describe" />`},
		{"named edit without source image", `<grok-imagine_image_to_image prompt="Add a leaf" />`},
		{"edit without source image", `<grok type="imagine_image_to_image" prompt="Add a leaf" />`},
		{"edit without prompt", `<grok type="imagine_image_to_image" image_id="picture-1" />`},
		{"caption beside function", function + caption},
		{"caption beside edit function", live.EditFunction + caption},
		{"missing edit source", strings.Replace(function, "text_to_image", "image_to_image", 1)},
		{"blank edit source", strings.Replace(editFunction, ">source<", "> <", 1)},
		{"duplicate edit source", strings.Replace(editFunction, "</grok:",
			`<parameter name="image_id">two</parameter></grok:`, 1)},
		{"missing edit prompt", strings.Replace(editFunction,
			`<parameter name="prompt">Add a leaf.</parameter>`, "", 1)},
		{"duplicate edit prompt", strings.Replace(editFunction, "aspect_ratio", "prompt", 1)},
		{"extra edit text", strings.Replace(editFunction, "</grok:", caption+"</grok:", 1)},
		{"nested edit source", strings.Replace(editFunction, ">source<", "><b>source</b><", 1)},
		{"unexpected edit parameter", strings.Replace(editFunction, "</grok:",
			`<parameter name="caption">A leaf.</parameter></grok:`, 1)},
		{"caption inside function", strings.Replace(function, "</grok:", caption+"</grok:", 1)},
		{"unrelated function", strings.Replace(function, "imagine_text_to_image", "lookup", 1)},
		{"missing prompt", strings.Replace(function, `name="prompt"`, `name="size"`, 1)},
		{"empty prompt", strings.Replace(function, "An orange can &amp; two stones", " ", 1)},
		{"duplicate prompt", strings.Replace(function, `name="aspect_ratio"`, `name="prompt"`, 1)},
		{"missing render image ID", `<grok type="render_image" />`},
		{"nested argument", strings.Replace(function, "two stones", "<caption>stones</caption>", 1)},
		{"unrecognized element", strings.ReplaceAll(function, "parameter", "caption")},
		{"incomplete function", strings.TrimSuffix(function, ">")},
	} {
		cases = append(cases, testCase{literal.name, input{"xai", imageOnly,
			[]any{imageItem, message(literal.text)}}, expected{[]gent.ContentPart{img,
			gent.TextPart(literal.text)}, source("output:0", "output:1"), nil}})
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			items := test.input.items
			payload, err := json.Marshal(map[string]any{"status": "completed", "output": items})
			if !assert.NoError(t, err) {
				return
			}
			client := &http.Client{Transport: responseTransport(func(*http.Request) (*http.Response, error) {
				return fixtureHTTP(string(payload), "application/json"), nil
			})}
			request := gent.NewModelCallRequest([]*gent.ModelMessage{
				gent.TextParts(gent.ChatMessageTypeHuman, "Generate an image.")})
			request.Options.ResponseModalities = test.input.modalities
			stream, err := fixtureModel(test.input.provider, client).GenerateContentStream(
				context.Background(), request)
			if !assert.Equal(t, test.expected.err, err) {
				return
			}
			defer stream.Close()
			for range stream.Chunks() {
			}
			response, err := stream.Response()
			if !assert.Equal(t, test.expected.err, err) || !assert.Len(t, response.Choices, 1) {
				return
			}
			choice := response.Choices[0]
			assert.Equal(t, test.expected, expected{choice.CandidateContent(), choice.CandidateSource, err})
			assert.Equal(t, gent.ModelCompletion{Status: gent.ModelStatusAnswer,
				ProviderReason: "completed"}, choice.Completion)
			original, err := json.Marshal(items)
			assert.NoError(t, err)
			saved, err := json.Marshal(choice.Continuation.Items)
			assert.NoError(t, err)
			assert.JSONEq(t, string(original), string(saved))
		})
	}
}

func TestResponsesImageReplay(t *testing.T) {
	type input struct {
		provider, item string
	}
	type expected struct {
		messages string
		requests int
		err      string
	}
	type testCase struct {
		name     string
		input    input
		expected expected
	}
	const raw = `{"type":"image_generation_call","id":"unsaved-image","status":"completed",
"output_format":"jpeg","result":"AQID"}`
	const image = `[{"role":"user","content":[
{"type":"input_text","text":"Image from the previous assistant response:"},
{"type":"input_image","image_url":"data:image/jpeg;base64,AQID"}]}]`
	cases := []testCase{
		{"OpenAI owned bytes", input{"openai", raw}, expected{image, 1, ""}},
		{"xAI native item", input{"xai", raw}, expected{"[" + raw + "]", 1, ""}},
		{"OpenAI default PNG", input{"openai", `{"type":"image_generation_call","result":"AQID"}`},
			expected{`[{"role":"user","content":[
{"type":"input_text","text":"Image from the previous assistant response:"},
{"type":"input_image","image_url":"data:image/png;base64,AQID"}]}]`, 1, ""}},
		{"OpenAI missing bytes", input{"openai", `{"type":"image_generation_call","id":"unsaved"}`},
			expected{requests: 0, err: "saved image generation item has no image bytes"}},
		{"invalid item", input{"openai", `{`},
			expected{requests: 0, err: "invalid saved provider item"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var body map[string]json.RawMessage
			actual := expected{}
			client := &http.Client{Transport: responseTransport(func(request *http.Request) (
				*http.Response, error,
			) {
				actual.requests++
				if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
					return nil, err
				}
				return fixtureHTTP(providerResponse(test.input.provider, 3), "application/json"), nil
			})}
			saved := &gent.ProviderContinuation{Provider: test.input.provider,
				Items: []json.RawMessage{json.RawMessage(test.input.item)}}
			stream, err := fixtureModel(test.input.provider, client).GenerateContentStream(
				context.Background(), gent.NewModelCallRequest([]*gent.ModelMessage{
					{Role: gent.ChatMessageTypeAI, Continuation: saved},
				}))
			if err == nil {
				defer stream.Close()
				for range stream.Chunks() {
				}
				_, err = stream.Response()
			}
			if err != nil {
				actual.err = err.Error()
			}
			if len(body) > 0 {
				assert.JSONEq(t, test.expected.messages, string(body["input"]))
				actual.messages = test.expected.messages
			}
			assert.Equal(t, test.expected, actual)
			assert.Equal(t, test.input.item, string(saved.Items[0]))
		})
	}
}
