package gent

// The original v5 wire declarations remain registered for historical projections.
// New selections refer to complete messages and never create truncated text.
// UserMessageRetentionEntry identifies the original user message and its current projection.
// Truncated remains true after any earlier shortening. Do not reload omitted text from the archive.
// Message contains only user content. The compactor adds the separate notice for delivery.
type UserMessageRetentionEntry struct {
	EntryId      EntryId
	MessageIndex int
	Message      *ModelMessage
	Truncated    bool
}

// UserMessageRetentionInput is borrowed read-only. Messages are ordered from oldest to newest
// and contain saved user-authored input, not generated guidance that happens to have a human role.
// MaxBytes measures content bytes, not tokens or encoded message size. Marker is the complete
// effective omission notice; EarlierContentOmitted carries omission across previous compactions.
type UserMessageRetentionInput struct {
	Messages              []*UserMessageRetentionEntry
	MaxBytes              int
	Marker                string
	EarlierContentOmitted bool
}

// UserMessageRetentionResult preserves source order and identity. RetainedBytes includes one
// complete Marker when EarlierContentOmitted is true, even though Messages contains only user
// content. Returning fewer messages or none is valid. Going over MaxBytes is a strategy error.
type UserMessageRetentionResult struct {
	Messages              []*UserMessageRetentionEntry
	RetainedBytes         int
	EarlierContentOmitted bool
}
