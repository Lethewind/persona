// Package inboxvisibility is the Inbox's chat visibility boundary on the model's tool calls (docs/assistant/inbox.md,
// inbox.visibility): which source a chat tool reads, the veto before an Inbox conversation's call that would read an
// excluded chat or one the boundary cannot verify, and the filter after a global search or chat list, which keeps only
// the rows the boundary can show and fails closed on the rest. It moved out of the root package as one component
// (docs/server/architecture.md "The assistant root package"): it reaches the rest of the assistant only through its
// Host, and the root reaches it only through its exported names. The boundary's side that reads and writes the Inbox's
// book under its lock (an item's exclusion with its merged members, the quarantine, the check before a model reads an
// item, and the owner style's inbox checks) stays in the root with the Inbox (inbox_visibility.go).
//
//persona:layer application
package inboxvisibility

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host is what the visibility boundary takes from the rest of the assistant: the platform's base, and what it asks of
// the other parts, each the root Service's member it names, narrowed to the values the boundary reads
// (docs/server/architecture.md "The assistant root package"). The root's inbox_visibility.go implements it.
type Host interface {
	platform.Base

	// InboxConfigFresh is Service.inboxConfigFresh: the Inbox's configuration read now, not the display cache's, since
	// the boundary authorizes a read with it (2 uses).
	InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error)
	// IsInboxModelCall is Service.isInboxModelCall: whether the call comes from a conversation the Inbox started
	// (2 uses).
	IsInboxModelCall(ctx context.Context, machine string, session string, originHint string) bool
	// ToolPreflight says whether the provider of tool name declares the boundary's own group-type preflight (the
	// extension manager's InboxVisibilityPreflight); false when the manager cannot say (2 uses).
	ToolPreflight(name string) bool
	// ToolSource resolves the source a tool reads, whether that source keeps the hub's chat/thread argument
	// boundary, and whether the manager resolves it (its InboxVisibilitySource).
	ToolSource(name string) (source string, visibilityArgs bool, ok bool)
}

// Component is the visibility boundary on a Host. It holds no state of its own: the boundary is the Inbox's
// configuration, read fresh at each call.
type Component struct {
	host Host
}

// New is the visibility boundary on h.
func New(h Host) *Component { return &Component{host: h} }
