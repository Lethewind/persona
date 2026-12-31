package extension

import (
	"slices"

	"github.com/nwverse/persona/sdk/go/wire"
)

// conversationKindScopes is the grant that lets an extension know which conversation of a kind is shown.
var conversationKindScopes = map[wire.UIConversationKind]string{
	wire.UIConversationKindAssistant: ScopeAssistantRead,
	wire.UIConversationKindAgent:     ScopeAgentsRead,
}

// ConversationKinds are the kinds of conversation u may be opened from and told about under the hub scopes granted.
func (u UIItem) ConversationKinds(granted []string) []wire.UIConversationKind {
	var out []wire.UIConversationKind
	for _, kind := range wire.UIConversationKinds {
		if u.Conversation && SidePanel(u.Placement) && slices.Contains(granted, conversationKindScopes[kind]) {
			out = append(out, kind)
		}
	}
	return out
}

// Beside is the conversation u is told about under the hub scopes granted when an app says it is shown beside c: nil
// for a kind u may not read, one the wire does not know, or an Agent session without its computer.
func (u UIItem) Beside(c *wire.UIConversation, granted []string) *wire.UIConversation {
	if c == nil || !slices.Contains(u.ConversationKinds(granted), c.Kind) ||
		c.Kind == wire.UIConversationKindAgent && c.MachineID == "" || wire.Validate("UIConversation", c) != nil {
		return nil
	}
	return c
}
