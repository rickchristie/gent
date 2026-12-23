package gent

import (
	"fmt"
	"unicode/utf8"
)

// Check the complete task before the first upload. This includes references inside
// cached parts, tool replies, assistant groups and already split native items.
func validateTaskFiles(task *Task) error {
	var references map[string]fileCheck
	check := func(ref *AttachmentRef) error {
		if err := ref.validate(); err != nil {
			return err
		}
		if references == nil {
			references = make(map[string]fileCheck)
		}
		key := fileCheck{ref.SizeBytes, ref.SHA256}
		if previous, ok := references[ref.Id]; ok && key != previous {
			return fmt.Errorf("gent: conflicting metadata for attachment %q", ref.Id)
		}
		references[ref.Id] = key
		return nil
	}
	validate := func(msg *ModelMessage) error {
		var err error
		visitContent(msg.Parts, func(part ContentPart) {
			if err != nil {
				return
			}
			switch v := part.(type) {
			case *AttachmentRef:
				err = check(v)
			case BinaryContent:
				err = checkFileType(v.MIMEType)
			case *BinaryContent:
				err = checkFileType(v.MIMEType)
			}
		})
		if err != nil || msg.Continuation == nil {
			return err
		}
		return msg.Continuation.checkFiles(check)
	}
	for i, msg := range task.Instructions {
		if err := validate(msg); err != nil {
			return fmt.Errorf("Instructions[%d]: %w", i, err)
		}
	}
	for i, msg := range task.Messages {
		if err := validate(msg); err != nil {
			return fmt.Errorf("Messages[%d]: %w", i, err)
		}
	}
	return nil
}

func checkFileType(mime string) error {
	if !utf8.ValidString(mime) {
		return fmt.Errorf("gent: invalid UTF-8 in attachment MIME type")
	}
	return nil
}
