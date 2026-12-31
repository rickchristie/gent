package models

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
)

// Grok can return image tool calls and display references as assistant text alongside native
// image bytes. Classify the whole message so a caption beside a tag still reaches validation.
func xaiImageMarkupOnly(text string) bool {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "<grok") && !strings.HasPrefix(text, "<image") &&
		!strings.HasPrefix(text, "<tool_call") {
		return false
	}
	decoder := xml.NewDecoder(strings.NewReader(text))
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		if space, ok := token.(xml.CharData); ok && len(bytes.TrimSpace(space)) == 0 {
			continue
		}
		tag, ok := token.(xml.StartElement)
		if !ok {
			return false
		}
		switch tag.Name {
		case xml.Name{Local: "grok"},
			xml.Name{Local: "grok-imagine_text_to_image"},
			xml.Name{Local: "grok-imagine_image_to_image"}:
			if !xaiImageTag(decoder, &tag) {
				return false
			}
		case xml.Name{Space: "grok", Local: "function_call"}:
			// Grok omits the namespace declaration. encoding/xml keeps the prefix in Name.Space.
			if !xaiImageFunction(decoder, &tag) {
				return false
			}
		case xml.Name{Space: "grok", Local: "tool_call"}, xml.Name{Local: "tool_call"}:
			// Grok also omits the prefix. Both forms must contain a complete image call.
			if !xaiImageToolCall(decoder, &tag) {
				return false
			}
		case xml.Name{Local: "image"}:
			if len(tag.Attr) != 1 || tag.Attr[0].Name != (xml.Name{Local: "id"}) ||
				strings.TrimSpace(tag.Attr[0].Value) == "" {
				return false
			}
			next, err := decoder.Token()
			if err != nil || next != tag.End() {
				return false
			}
		default:
			return false
		}
	}
}

// Grok can put an image invocation in the text of a tool_call. Read only the observed
// operations. A prompt can contain commas and parentheses. Preserve any surrounding prose.
func xaiImageToolCall(decoder *xml.Decoder, tag *xml.StartElement) bool {
	token, err := decoder.Token()
	body, ok := token.(xml.CharData)
	if len(tag.Attr) != 0 || err != nil || !ok {
		return false
	}
	// CharData is valid only until the next call to Token.
	name, args, ok := strings.Cut(strings.TrimSpace(string(body)), "(")
	if !ok || (name != "imagine_text_to_image" && name != "imagine_image_to_image") {
		return false
	}
	end, err := decoder.Token()
	if err != nil || end != tag.End() {
		return false
	}
	args, ok = strings.CutSuffix(args, ")")
	if !ok || !balancedImageArguments(args) {
		return false
	}
	var prompt, imageID bool
	var previous string
	for field := range strings.SplitSeq(args, ",") {
		key, value, named := strings.Cut(strings.TrimSpace(field), "=")
		if !named {
			if previous != "prompt" {
				return false
			}
			continue
		}
		switch strings.TrimSpace(value) {
		case "", `""`, "''":
			return false
		}
		previous = strings.TrimSpace(key)
		switch previous {
		case "prompt":
			if prompt {
				return false
			}
			prompt = true
		case "image_id":
			if imageID {
				return false
			}
			imageID = true
		case "aspect_ratio":
		default:
			return false
		}
	}
	return prompt && (name == "imagine_text_to_image" || imageID)
}

// The outer call must end at its final parenthesis. A second invocation or a caption after
// the first one is ordinary assistant text.
func balancedImageArguments(args string) bool {
	depth := 0
	for _, char := range args {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func xaiImageTag(decoder *xml.Decoder, tag *xml.StartElement) bool {
	var image struct {
		Kind    string `xml:"type,attr"`
		ImageID string `xml:"image_id,attr"`
		Prompt  string `xml:"prompt,attr"`
		Body    string `xml:",innerxml"`
	}
	if err := decoder.DecodeElement(&image, tag); err != nil || image.Body != "" {
		return false
	}
	// Grok also sends the operation in the element name. An additional type attribute
	// would make the operation ambiguous, so keep that message as ordinary text.
	if tag.Name.Local != "grok" {
		if image.Kind != "" {
			return false
		}
		image.Kind = strings.TrimPrefix(tag.Name.Local, "grok-")
	}
	switch image.Kind {
	case "image", "render_image":
		return strings.TrimSpace(image.ImageID) != ""
	case "imagine_text_to_image":
		return strings.TrimSpace(image.Prompt) != ""
	case "imagine_image_to_image":
		// An edit names the source image as well as the change to make.
		return strings.TrimSpace(image.ImageID) != "" && strings.TrimSpace(image.Prompt) != ""
	default:
		return false
	}
}

// A Grok image call can encode its prompt and options as named parameters. Text outside the
// parameters, an unrelated function, or a nested element can be part of a literal answer.
func xaiImageFunction(decoder *xml.Decoder, tag *xml.StartElement) bool {
	var call struct {
		Name       string `xml:"name,attr"`
		Text       string `xml:",chardata"`
		Parameters []struct {
			XMLName xml.Name
			Name    string    `xml:"name,attr"`
			Value   string    `xml:",chardata"`
			Child   *struct{} `xml:",any"`
		} `xml:",any"`
	}
	if err := decoder.DecodeElement(&call, tag); err != nil || strings.TrimSpace(call.Text) != "" {
		return false
	}
	edit := call.Name == "imagine_image_to_image"
	if !edit && call.Name != "imagine_text_to_image" {
		return false
	}
	// An edit must identify a single source. Keep incomplete or ambiguous calls as
	// text so image validation sees them, even when a JPEG follows the message.
	var prompts, sources int
	for _, parameter := range call.Parameters {
		if parameter.XMLName != (xml.Name{Local: "parameter"}) || parameter.Child != nil ||
			strings.TrimSpace(parameter.Name) == "" || strings.TrimSpace(parameter.Value) == "" {
			return false
		}
		switch parameter.Name {
		case "prompt":
			prompts++
		case "image_id":
			sources++
		default:
			if edit && parameter.Name != "aspect_ratio" {
				return false
			}
		}
	}
	return prompts == 1 && (!edit || sources == 1)
}
