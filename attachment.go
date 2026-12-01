package gent

import core "github.com/rickchristie/gent/internal/core"

// AttachmentRef identifies one immutable file for display, execution, or an explicit read.
type AttachmentRef = core.AttachmentRef

// AttachmentStore saves run files before Gent accepts their references. Implement Put and Open
// once and supply the store in Config. The same store serves restored workers and file previews.
type AttachmentStore = core.AttachmentStore
