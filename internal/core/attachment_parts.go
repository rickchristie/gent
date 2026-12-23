package gent

import (
	"fmt"
	"slices"
)

// Keep the original slice and its order when a projection has no files. Allocate a new spine
// only at the first replacement. This is used for both storage and model dispatch.
func projectItems[T any](items []T, project func(T) (T, bool, error)) ([]T, bool, error) {
	result := items
	changed := false
	for i, item := range items {
		value, replace, err := project(item)
		if err != nil {
			return nil, false, fmt.Errorf("item %d: %w", i, err)
		}
		if replace {
			if !changed {
				result = slices.Clone(items)
				changed = true
			}
			result[i] = value
		}
	}
	return result, changed, nil
}

func (p *attachmentPass) parts(parts []ContentPart) ([]ContentPart, bool, error) {
	return projectItems(parts, p.part)
}

func (p *attachmentPass) part(part ContentPart) (ContentPart, bool, error) {
	// Hooks and providers can supply a new part after original task validation.
	if nilContentPart(part) {
		return nil, false, fmt.Errorf("gent: content part is nil")
	}
	switch v := part.(type) {
	case BinaryContent:
		if !p.expand {
			if len(p.retainedInline) != 0 && p.retainedInline[fileDigest(v.Data)] {
				return v, false, nil
			}
			ref, err := p.put(v)
			return ref, true, err
		}
	case *BinaryContent:
		if !p.expand {
			if len(p.retainedInline) != 0 && p.retainedInline[fileDigest(v.Data)] {
				return v, false, nil
			}
			ref, err := p.put(*v)
			return ref, true, err
		}
	case *AttachmentRef:
		if !p.expand {
			if err := p.check(v); err != nil {
				return nil, false, err
			}
			// Hooks, custom loops, and tools can introduce a reference directly. Verify it
			// before publication unless its bytes were secured earlier in this run.
			if p.verified != nil && !p.verified.has(v) {
				_, err := p.open(v)
				return v, false, err
			}
			p.remember(v)
			return v, false, nil
		}
		data, err := p.open(v)
		return BinaryContent{MIMEType: v.MIMEType, Data: data}, true, err
	case CachedContent:
		content, changed, err := p.part(v.ContentPart)
		v.ContentPart = content
		return v, changed, err
	case *CachedContent:
		content, changed, err := p.part(v.ContentPart)
		if changed {
			copy := *v
			copy.ContentPart = content
			return &copy, true, err
		}
		return v, false, err
	case *AssistantContent:
		parts, matched := deliveryParts(p.previews[v.MessageId], v.Content)
		content, changed, err := p.parts(parts)
		if changed || matched {
			copy := *v
			copy.Content = content
			return &copy, true, err
		}
		return v, false, err
	case *ModelToolCallResponse:
		content, changed, err := p.parts(v.Parts())
		if changed {
			copy := *v
			copy.data.Parts = content
			return &copy, true, err
		}
		return v, false, err
	}
	return part, false, nil
}

func (p *attachmentPass) messageParts(msg *ModelMessage) (*ModelMessage, bool, error) {
	if msg == nil {
		return nil, false, fmt.Errorf("gent: model message is nil")
	}
	parts, changed, err := p.parts(msg.Parts)
	if err != nil || !changed {
		return msg, false, err
	}
	copy := *msg
	copy.Parts = parts
	return &copy, true, nil
}

func (p *attachmentPass) messageNative(msg *ModelMessage) (*ModelMessage, bool, error) {
	native, replaced, err := p.native(msg.Continuation, msg.Parts, nil)
	if err != nil || !replaced {
		return msg, false, err
	}
	copy := *msg
	copy.Continuation = native
	return &copy, true, nil
}

func (p *attachmentPass) request(request *ModelCallRequest) (*ModelCallRequest, error) {
	messages, changed, err := projectItems(request.Messages, p.messageParts)
	if err != nil {
		return nil, err
	}
	messages, replaced, err := projectItems(messages, p.messageNative)
	if err != nil || !changed && !replaced {
		return request, err
	}
	copy := *request
	copy.Messages = messages
	return &copy, nil
}

func (p *attachmentPass) task(input *Task) (*Task, error) {
	p.retainedInline = nil
	task := *input
	var err error
	task.Instructions, _, err = projectItems(input.Instructions, p.messageParts)
	if err != nil {
		return nil, fmt.Errorf("Instructions: %w", err)
	}
	task.Messages, _, err = projectItems(input.Messages, p.messageParts)
	if err != nil {
		return nil, fmt.Errorf("Messages: %w", err)
	}
	// A native item can precede the part that supplies its file. Secure all explicit
	// file parts before splitting native evidence, including files in a different message.
	task.Instructions, _, err = projectItems(task.Instructions, p.messageNative)
	if err != nil {
		return nil, fmt.Errorf("Instructions: %w", err)
	}
	task.Messages, _, err = projectItems(task.Messages, p.messageNative)
	if err != nil {
		return nil, fmt.Errorf("Messages: %w", err)
	}
	return &task, nil
}

func (p *attachmentPass) refusal(input *ModelRefusal) (*ModelRefusal, bool, error) {
	if input == nil {
		return nil, false, nil
	}
	parts, changed, err := p.parts(input.Content)
	if err != nil || !changed {
		return input, false, err
	}
	copy := *input
	copy.Content = parts
	return &copy, true, nil
}

func (p *attachmentPass) response(response *ModelCallResponse) (*ModelCallResponse, error) {
	choices, changed, err := projectItems(response.Choices, func(choice *ContentChoice) (
		*ContentChoice, bool, error,
	) {
		if choice == nil {
			return nil, false, nil
		}
		parts, changed, err := p.parts(choice.Parts)
		if err != nil {
			return nil, false, err
		}
		refusal, replaced, err := p.refusal(choice.Completion.Refusal)
		if err != nil || !changed && !replaced {
			return choice, false, err
		}
		copy := *choice
		copy.Parts, copy.Completion.Refusal = parts, refusal
		return &copy, true, nil
	})
	if err != nil {
		return nil, err
	}
	choices, replaced, err := projectItems(choices, func(choice *ContentChoice) (
		*ContentChoice, bool, error,
	) {
		if choice == nil || choice.Continuation == nil {
			return choice, false, nil
		}
		native, changed, err := p.native(choice.Continuation, choice.Parts, choice.Completion.Refusal)
		if err != nil || !changed {
			return choice, false, err
		}
		copy := *choice
		copy.Continuation = native
		return &copy, true, nil
	})
	if err != nil || !changed && !replaced {
		return response, err
	}
	copy := *response
	copy.Choices = choices
	return &copy, nil
}

// OutputParts supplies file bytes to the selected output processor. Inspectors and Hooks never
// call this path. Limit it to the candidate selected for processing.
func OutputParts(execCtx *ExecutionContext, parts []ContentPart) ([]ContentPart, error) {
	result, _, err := execCtx.attachments(true).parts(parts)
	return result, err
}

// A native item can use a file from a later message or entry in the same update. Collect all
// explicit parts before projecting any native item. Both passes preserve order and metadata.
func (p *attachmentPass) history(entries []*HistoryEntry) ([]*HistoryEntry, error) {
	entries, err := projectHistoryMessages(entries, p.historyParts)
	if err != nil {
		return nil, err
	}
	return projectHistoryMessages(entries, p.historyNative)
}

func projectHistoryMessages(entries []*HistoryEntry,
	project func(*MessageContent) (*MessageContent, bool, error),
) ([]*HistoryEntry, error) {
	entries, _, err := projectItems(entries, func(entry *HistoryEntry) (*HistoryEntry, bool, error) {
		messages, changed, err := projectItems(entry.Messages, project)
		if err != nil || !changed {
			return entry, false, err
		}
		copy := *entry
		copy.Messages = messages
		return &copy, true, nil
	})
	return entries, err
}

func (p *attachmentPass) historyParts(m *MessageContent) (*MessageContent, bool, error) {
	if m == nil {
		return m, false, nil
	}
	parts, changed, err := p.parts(m.Parts)
	if err != nil || !changed {
		return m, false, err
	}
	copy := *m
	copy.Parts = parts
	return &copy, true, nil
}

func (p *attachmentPass) historyNative(m *MessageContent) (*MessageContent, bool, error) {
	if m == nil {
		return m, false, nil
	}
	native, changed, err := p.native(m.Continuation, m.Parts, nil)
	if err != nil || !changed {
		return m, false, err
	}
	copy := *m
	copy.Continuation = native
	return &copy, true, nil
}
