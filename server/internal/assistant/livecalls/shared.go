package livecalls

// What the calls going on now use of the root package's small helpers, here so they do not reach back for them. Each
// is a copy of the root's (named after it), which keeps its own.

// roleFull is the role header's value for a device that may do everything (the root's handler.go). Ending a call
// takes exactly this role, not the empty one a request without the header has (requestrole.Full allows both).
const roleFull = "full"

// roleExtension is the role header's value for an extension's token (the root's handler.go); ExtensionHeader says
// which extension.
const roleExtension = "extension"
