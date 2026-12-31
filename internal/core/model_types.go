package gent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"
)

// ModelMessage is the provider-neutral request message. Continuation contains the exact ordered
// provider items for an assistant turn. An adapter must preserve them or reject the request.
type ModelMessage struct {
	// ContextKey identifies a text-only application message in Task.Messages. The main and
	// summary models can see the key and version. Never put secrets in a key.
	ContextKey   string `json:"contextKey,omitempty"`
	Role         ChatMessageType
	Parts        []ContentPart
	Continuation *ProviderContinuation
}

// WithContextKey marks one human-role message as refreshable application context.
// Use a stable, nonblank key once per task. Changes append a complete version.
func (m *ModelMessage) WithContextKey(key string) *ModelMessage {
	if key == "" {
		panic("gent: empty context key")
	}
	m.ContextKey = key
	return m
}

type ProviderContinuation struct {
	Provider string
	Items    []json.RawMessage
	// FileItems describes native items with external file bodies. ReadItems reconstructs just
	// this response. Items keeps each original index and uses a nil slot for a referenced item.
	FileItems map[int]*NativeFileItem `json:"fileItems,omitempty"`
}

type ChatMessageType string

const (
	// ChatMessageTypeSystem identifies system instructions outside compacted conversation input.
	ChatMessageTypeSystem ChatMessageType = "system"
	// ChatMessageTypeHuman identifies a user-role message; saved origin determines user authorship.
	ChatMessageTypeHuman ChatMessageType = "human"
	// ChatMessageTypeAI identifies an assistant response or continuation.
	ChatMessageTypeAI ChatMessageType = "ai"
	// ChatMessageTypeTool identifies prepared tool results supplied to the model.
	ChatMessageTypeTool ChatMessageType = "tool"
)

// ContentPart is implemented by the supported text, media, and native call values.
type ContentPart interface{ isContentPart() }

type TextContent struct{ Text string }

func (TextContent) isContentPart()   {}
func (p TextContent) String() string { return p.Text }

type ImageURLContent struct {
	URL    string
	Detail string
}

func (ImageURLContent) isContentPart()   {}
func (p ImageURLContent) String() string { return p.URL }

type BinaryContent struct {
	MIMEType string
	Data     []byte
}

func (BinaryContent) isContentPart() {}
func (p BinaryContent) String() string {
	return "data:" + p.MIMEType + ";base64," + base64.StdEncoding.EncodeToString(p.Data)
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ModelToolCallRequest struct {
	ID           string        `json:"id"`
	Type         string        `json:"type"`
	FunctionCall *FunctionCall `json:"function,omitempty"`
}

func (ModelToolCallRequest) isContentPart() {}

type ToolDefinition struct {
	Type     string              `json:"type"`
	Function *FunctionDefinition `json:"function,omitempty"`
}

type FunctionDefinition struct {
	Name         string         `json:"name"`
	Description  string         `json:"description"`
	Parameters   any            `json:"parameters,omitempty"`
	OutputSchema map[string]any `json:"output_schema,omitempty"`
	Strict       bool           `json:"strict,omitempty"`
}

type ToolChoice struct {
	Type     string             `json:"type"`
	Function *FunctionReference `json:"function,omitempty"`
}
type FunctionReference struct {
	Name string `json:"name"`
}

type CacheControl struct {
	Type     string
	Duration time.Duration
}
type CachedContent struct {
	ContentPart
	CacheControl *CacheControl
}

func (CachedContent) isContentPart() {}

func TextParts(role ChatMessageType, texts ...string) *ModelMessage {
	message := &ModelMessage{Role: role, Parts: []ContentPart{}}
	for _, text := range texts {
		message.Parts = append(message.Parts, TextContent{Text: text})
	}
	return message
}

// ImageURLPart retains a remote reference. The caller owns URL expiry and content changes,
// including changes between requests or after recovery. Use BytesPart to preserve content.
// Adapters send the URL when supported, otherwise load the image for that request. A load
// failure becomes safe steering text; Gent does not repeat the source tool.
func ImageURLPart(url string) ContentPart { return ImageURLContent{URL: url} }
func BinaryPart(mime string, data []byte) BinaryContent {
	return BinaryContent{MIMEType: mime, Data: data}
}

// CallOptions describes provider controls independently of an SDK. Unsupported settings must
// produce an adapter error; silently dropping a setting can change execution behavior.
// Temperature and TopP are optional. A pointer preserves an explicit zero.
// Use MaxTokens to limit generation. A single response can request several tools.
type CallOptions struct {
	SteeringMessages       SteeringMessages
	Model                  string
	MaxTokens              int
	Temperature            *float64
	StopWords              []string
	TopK                   int
	TopP                   *float64
	Seed                   int
	RepetitionPenalty      float64
	FrequencyPenalty       float64
	PresencePenalty        float64
	JSONMode               bool
	Tools                  []*ToolDefinition
	ToolChoice             any
	Metadata               map[string]any
	ResponseMIMEType       string
	ResponseSchema         map[string]any
	ResponseModalities     []string
	ImageMaxWidth          int
	ImageMaxHeight         int
	ImageMaxFileSizeBytes  int
	ImageMIMETypes         []string
	StreamingFunc          func(context.Context, []byte) error         `json:"-"`
	StreamingReasoningFunc func(context.Context, []byte, []byte) error `json:"-"`
	// Only historical evidence carries these immutable fields for receipt verification.
	original *retiredCallOptions `gent:"runtime"`
	// Only the selected adapter can opt in during PrepareRequest. Never save this callback
	// or expose the borrowed history to a mutable Hook.
	summary *summaryInput `gent:"runtime"`
}

type CallOption func(*CallOptions)

func WithModel(model string) CallOption {
	return func(o *CallOptions) { o.Model = model }
}
func WithMaxTokens(n int) CallOption {
	return func(o *CallOptions) { o.MaxTokens = n }
}
func WithTemperature(n float64) CallOption {
	return func(o *CallOptions) { o.Temperature = &n }
}
func WithTopP(n float64) CallOption {
	return func(o *CallOptions) { o.TopP = &n }
}
func WithTools(tools []*ToolDefinition) CallOption {
	return func(o *CallOptions) { o.Tools = tools }
}
func WithOptions(options *CallOptions) CallOption {
	return func(o *CallOptions) { *o = *options }
}

// WithStreamingFunc receives answer or unlabelled text. Read Stream.Chunks for all channels,
// including provider-labelled commentary, without mixing them into the answer callback.
func WithStreamingFunc(f func(context.Context, []byte) error) CallOption {
	return func(o *CallOptions) { o.StreamingFunc = f }
}
func WithStreamingReasoningFunc(f func(context.Context, []byte, []byte) error) CallOption {
	return func(o *CallOptions) { o.StreamingReasoningFunc = f }
}

// ThinkingMode passes an open provider-native mode name. It is not a closed Gent enum.
type ThinkingMode string
type ThinkingConfig struct {
	Mode               ThinkingMode
	BudgetTokens       int
	ReturnThinking     bool
	StreamThinking     bool
	InterleaveThinking bool
}

func WithStreamThinking(enabled bool) CallOption {
	return func(o *CallOptions) {
		if o.Metadata == nil {
			o.Metadata = map[string]any{}
		}
		config, ok := o.Metadata["thinking_config"].(*ThinkingConfig)
		if !ok {
			config = &ThinkingConfig{Mode: "auto"}
			o.Metadata["thinking_config"] = config
		}
		config.StreamThinking = enabled
	}
}
