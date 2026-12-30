package kbwire

import (
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// SourceChat is a chat as a source lists it, newest activity first. The flags are what the owner set at the source;
// the knowledge base's selection (docs/assistant/knowledge.md "What sources report for the selection") matches its rules
// on them and on the kind, and a source that does not report one never matches that rule.
type SourceChat struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind: the selection's kind rules match dm, group, bot, official and system; a source may report others (mail,
	// issue, pr…), which match no kind rule.
	Kind string `json:"kind"`
	// Bot: the other side is a bot, an app or an AI agent (a dm with a bot, or a group that is only bots), whatever
	// Kind says. It is the daily-batch counterpart of connectorwire.HistoryChat.Bot so daily ingestion and the
	// history import judge bot chats by the same rule; a source that does not report it leaves it false and a dm
	// with a bot is judged as a person dm unless the source reports kind "bot".
	Bot bool `json:"bot,omitempty"`
	// Topic: a topic (thread-first) group.
	Topic bool `json:"topic,omitempty"`
	// Muted: the owner muted it (a source's automatic muting of large groups included).
	Muted bool `json:"muted,omitempty"`
	// Collapsed: the owner folded it away (a chat box, folded groups).
	Collapsed bool `json:"collapsed,omitempty"`
	// Done: the owner marked it done.
	Done      bool      `json:"done,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	// State is where the conversation stands at the source, as the source records it: ChatOpen, ChatMerged (a pull
	// request merged) or ChatClosed; "" when the source has no such state or does not report it. It is a fact, not
	// the owner's Done flag, and the selection does not read it. StateAt is when it got there (zero: unknown).
	State     string    `json:"state,omitempty"`
	StateAt   time.Time `json:"state_at,omitzero"`
	SourceURL string    `json:"source_url,omitempty"` // stable source pointer, when the connector supplies one
}

// A conversation's State at its source.
const (
	ChatOpen   = "open"
	ChatMerged = "merged"
	ChatClosed = "closed"
)

// ChatEnded reports whether state is one a conversation ends in: merged or closed.
func ChatEnded(state string) bool { return state == ChatMerged || state == ChatClosed }

type SourceMessage = history.SourceMessage
type SourceSenderType = history.SourceSenderType
type SourceAuthorType = history.SourceAuthorType

const SourceSenderUser = history.SourceSenderUser
const SourceSenderBot = history.SourceSenderBot
const SourceSenderAgent = history.SourceSenderAgent

const SourceAuthorHuman = history.SourceAuthorHuman
const SourceAuthorBot = history.SourceAuthorBot
const SourceAuthorApp = history.SourceAuthorApp
const SourceAuthorAgentOnBehalf = history.SourceAuthorAgentOnBehalf
