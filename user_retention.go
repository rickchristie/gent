package gent

import core "github.com/rickchristie/gent/internal/core"

// RetentionPolicy sets a content-byte allowance and an optional whole-message selector.
// Zero MaxBytes selects 32 KiB. An empty Marker selects the default omission notice.
// Standard summarization applies it to earlier user prompts. Custom strategies choose
// the selection they pass to CompactionSession.Retain.
//
// The default takes the newest contiguous suffix of complete groups. A cutoff can fall
// between messages in one task, never inside a message. Cutting "Do not book" down to
// "book" could reverse a user instruction. Reserve space for one notice if this or an earlier
// pass omitted content. The notice can be the only item that fits.
//
// Count UTF-8 bytes for text, the URL itself for remote images and the original file length
// for attachments. Reading metadata is sufficient. Sharing stored bodies does not change the
// charge for each occurrence. This allowance cannot predict provider tokens or media costs.
type RetentionPolicy = core.RetentionPolicy

// RetentionStrategy selects a source-ordered subset. Gent checks the result and adds the notice.
type RetentionStrategy = core.RetentionStrategy

// RetentionInput is a read-only selection with its allowance and prior omission state.
type RetentionInput = core.RetentionInput
