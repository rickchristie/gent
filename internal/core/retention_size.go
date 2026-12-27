package gent

import (
	"fmt"
	"math"
	"unicode/utf8"
)

func contentBytes(parts []ContentPart) (int, error) {
	total := 0
	for _, p := range parts {
		size, err := retentionPartBytes(p)
		if err != nil {
			return 0, err
		}
		if size > math.MaxInt-total {
			return 0, fmt.Errorf("gent: retained content size overflow")
		}
		total += size
	}
	return total, nil
}

func retentionPartBytes(part ContentPart) (int, error) {
	switch part := part.(type) {
	case TextContent:
		if !utf8.ValidString(part.Text) {
			return 0, fmt.Errorf("gent: user text is not valid UTF-8")
		}
		return len(part.Text), nil
	case *TextContent:
		return retentionPartBytes(*part)
	case BinaryContent:
		return len(part.Data), nil
	case *BinaryContent:
		return len(part.Data), nil
	case *AttachmentRef:
		if part.SizeBytes < 0 {
			return 0, fmt.Errorf("gent: invalid user attachment size %d", part.SizeBytes)
		}
		return part.SizeBytes, nil
	case ImageURLContent:
		return len(part.URL), nil
	case *ImageURLContent:
		return len(part.URL), nil
	case DataContent:
		return len(part.String()), nil
	case *DataContent:
		return len(part.String()), nil
	case CachedContent:
		return retentionPartBytes(part.ContentPart)
	case *CachedContent:
		return retentionPartBytes(part.ContentPart)
	case *AssistantContent:
		return contentBytes(part.Content)
	case *ModelToolCallResponse:
		return contentBytes(part.Parts())
	case *ModelToolCallRequest:
		return retentionPartBytes(*part)
	case ModelToolCallRequest:
		size := len(part.ID) + len(part.Type)
		if part.FunctionCall != nil {
			size += len(part.FunctionCall.Name) + len(part.FunctionCall.Arguments)
		}
		return size, nil
	default:
		return 0, fmt.Errorf("gent: unsupported retention part %T", part)
	}
}
