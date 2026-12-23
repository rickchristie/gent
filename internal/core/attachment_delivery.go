package gent

// A provider can emit the same assistant message as a stream preview and as a completed
// choice. Keep only its ordered descriptors. Never share uploads across message IDs or
// match a new upload to a previous one just because the bytes are equal.
func (p *attachmentPass) preview(parts []ContentPart) {
	for _, part := range parts {
		group, ok := part.(*AssistantContent)
		if !ok || group.MessageId == "" {
			continue
		}
		var refs []ContentPart
		for i, item := range group.Content {
			ref, ok := item.(*AttachmentRef)
			if !ok {
				continue
			}
			if refs == nil {
				refs = make([]ContentPart, len(group.Content))
			}
			saved := *ref
			refs[i] = &saved
		}
		if refs != nil {
			if p.previews == nil {
				p.previews = make(map[string][]ContentPart)
			}
			p.previews[group.MessageId] = append(p.previews[group.MessageId], refs...)
		}
	}
}

// An output processor can return the selected file bytes for delivery. Preserve the
// reference at that source position if the processor left the file unchanged. A new
// file, a transformed file, or an explicit replacement reference keeps its own identity.
func deliveryParts(source, delivery []ContentPart) ([]ContentPart, bool) {
	if len(source) == 0 || len(source) != len(delivery) {
		return delivery, false
	}
	result := delivery
	copied := false
	for i, part := range source {
		ref, ok := part.(*AttachmentRef)
		if !ok {
			continue
		}
		var file BinaryContent
		switch value := delivery[i].(type) {
		case BinaryContent:
			file = value
		case *BinaryContent:
			if value == nil {
				continue
			}
			file = *value
		default:
			continue
		}
		if file.MIMEType != ref.MIMEType || len(file.Data) != ref.SizeBytes ||
			fileDigest(file.Data) != ref.SHA256 {
			continue
		}
		if !copied {
			result = append([]ContentPart(nil), delivery...)
			copied = true
		}
		saved := *ref
		result[i] = &saved
	}
	return result, copied
}
