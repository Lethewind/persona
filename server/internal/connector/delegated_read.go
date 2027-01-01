package connector

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// The call marker is process-local and cannot be supplied as a tool argument.
type delegatedReadKey struct{}
type delegatedRead struct {
	name, source string
	chat         bool
	allowed      []string
	verify       func(context.Context, string, string) bool
}

func WithDelegatedRead(ctx context.Context, name, source string, chat bool, allowed []string, verify func(context.Context, string, string) bool) context.Context {
	return context.WithValue(WithoutOwnerCaller(ctx), delegatedReadKey{}, delegatedRead{name, source, chat, allowed, verify})
}

func DelegatedReadOf(ctx context.Context, name string) (source string, chat bool, allowed []string, ok bool) {
	d, ok := ctx.Value(delegatedReadKey{}).(delegatedRead)
	return d.source, d.chat, d.allowed, ok && name == d.name
}

// VerifyDelegation rechecks custody with the actual dispatch identity. No
// marker or a marker for a different call confers any authority.
func VerifyDelegation(ctx context.Context, machine, session, name string) bool {
	d, ok := ctx.Value(delegatedReadKey{}).(delegatedRead)
	return ok && d.name == name && d.verify != nil && d.verify(ctx, machine, session)
}

func ChatProvider(c Connector) bool {
	m := c.Manifest()
	if m.Has(CapChats) || m.Has(CapInboxVisibility) {
		return true
	}
	// Some older messaging providers expose chat tools without declaring a
	// chat capability. They cannot turn an opaque fetch into a non-chat read.
	return anyTool(c, func(t proto.Tool) bool {
		return strings.HasSuffix(t.Name, "_messages") || strings.HasSuffix(t.Name, "_chats")
	})
}

// DelegableRead is checked again against the exact connector used by PrepareCall.
// A provider that also declares this name as an action cannot delegate it.
func DelegableRead(c Connector, name string) bool {
	if c == nil || WriteVerb(name) != "" || !c.Manifest().Listed(name) || WorkspaceOperation(name) != "" || !strings.HasPrefix(name, c.ID()+"_") {
		return false
	}
	if actions, ok := As[Actions](c); ok && has(actions.Actions(), name) {
		return false
	}
	t, ok := As[ReadTools](c)
	return ok && has(t.Tools(), name)
}
