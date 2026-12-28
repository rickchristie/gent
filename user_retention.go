package gent

import core "github.com/rickchristie/gent/internal/core"

// RetentionPolicy sets a content-byte allowance and an optional whole-message selector.
// Zero MaxBytes selects 32 KiB. An empty Marker selects the default omission notice.
// Standard summarization applies it to earlier user prompts. Custom strategies choose
// the selection they pass to CompactionSession.Retain.
type RetentionPolicy = core.RetentionPolicy

// RetentionStrategy selects a source-ordered subset. Gent checks the result and adds the notice.
type RetentionStrategy = core.RetentionStrategy

// RetentionInput is a read-only selection with its allowance and prior omission state.
type RetentionInput = core.RetentionInput
