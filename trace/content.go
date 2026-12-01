package trace

import (
	"math"

	"github.com/rickchristie/gent"
)

// Display limits never cut encoded media into invalid files. Omit an oversized part from the
// bounded preview and mark it truncated; accepted run history still retains the complete part.
func limitContent(parts []gent.ContentPart, remaining int) ([]gent.ContentPart, bool) {
	if remaining < 0 {
		return gent.CloneContentParts(parts), false
	}
	var result []gent.ContentPart
	truncated := false
	for _, part := range parts {
		switch part := part.(type) {
		case *gent.AssistantContent:
			content, cut := limitContent(part.Content, remaining)
			truncated = truncated || cut
			if len(content) > 0 {
				result = append(result, &gent.AssistantContent{Type: part.Type,
					MessageId: part.MessageId, Content: content})
				remaining -= contentSize(content)
			}

		case gent.TextContent:
			text, cut := appendLimitedUTF8("", part.Text, remaining)
			if text != "" {
				result = append(result, gent.TextContent{Text: text})
			}
			truncated = truncated || cut
			remaining -= len(text)
		case *gent.TextContent:
			text, cut := appendLimitedUTF8("", part.Text, remaining)
			if text != "" {
				result = append(result, &gent.TextContent{Text: text})
			}
			truncated = truncated || cut
			remaining -= len(text)
		default:
			size := contentSize([]gent.ContentPart{part})
			if size > remaining {
				truncated = true
				continue
			}
			result = append(result, gent.CloneContentParts([]gent.ContentPart{part})...)
			remaining -= size
		}
	}
	return result, truncated
}

func contentSize(parts []gent.ContentPart) int {
	var size int
	for _, part := range parts {
		var cost int64
		switch part := part.(type) {
		case *gent.AssistantContent:
			cost = int64(contentSize(part.Content))
		case gent.CachedContent:
			cost = int64(contentSize([]gent.ContentPart{part.ContentPart}))
		case *gent.CachedContent:
			cost = int64(contentSize([]gent.ContentPart{part.ContentPart}))
		case gent.DataContent:
			cost = int64(len(part.String()))
		case *gent.DataContent:
			cost = int64(len(part.String()))

		case gent.TextContent:
			cost = int64(len(part.Text))
		case *gent.TextContent:
			cost = int64(len(part.Text))
		case gent.BinaryContent:
			cost = int64(len(part.Data))
		case *gent.BinaryContent:
			cost = int64(len(part.Data))
		// Charge the original size for media, including when replay supplies a reference.
		case *gent.AttachmentRef:
			cost = part.SizeBytes
		case gent.ImageURLContent:
			cost = int64(len(part.URL))
		case *gent.ImageURLContent:
			cost = int64(len(part.URL))
		}
		if cost > int64(math.MaxInt-size) {
			return math.MaxInt
		}
		size += int(cost)
	}
	return size
}
