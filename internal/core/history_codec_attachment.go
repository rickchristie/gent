package gent

import "reflect"

// Released v4 runs used a run-scoped digest as the object key. Keep that representation
// only for references read from those documents. Receipts include the field names, their
// declarations and the original run ID. A single archive can also contain newer uploads.
type legacyAttachmentRef struct {
	RunId     string
	Id        string
	MIMEType  string
	SizeBytes int `gent:"int64"`
}

var legacyAttachmentShape = newCodecShape(reflect.TypeFor[legacyAttachmentRef]())

func (old legacyAttachmentRef) current() AttachmentRef {
	return AttachmentRef{Id: old.Id, SHA256: old.Id, MIMEType: old.MIMEType,
		SizeBytes: old.SizeBytes, legacyRun: old.RunId}
}

func (ref AttachmentRef) historical() legacyAttachmentRef {
	return legacyAttachmentRef{ref.legacyRun, ref.Id, ref.MIMEType, ref.SizeBytes}
}
