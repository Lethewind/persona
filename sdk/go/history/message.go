package history

import "time"

// Handle is a raw hint as a connector gives it, in memory only: hashed before it is written.
type Handle struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// ReactionUserID is the source's identifier for a person who placed an emoji reaction.
type ReactionUserID string

// ReactionOperator is one person who placed an emoji reaction on a message.
type ReactionOperator struct {
	UserID   ReactionUserID `json:"user_id,omitempty"`
	UserName string         `json:"user_name,omitempty"`
	At       time.Time      `json:"at,omitzero"`
}

// SourceReaction summarizes one emoji reaction type on a source message.
type SourceReaction struct {
	Key       string             `json:"key"`
	Label     string             `json:"label,omitempty"`
	Count     int                `json:"count,omitempty"`
	Mine      bool               `json:"mine,omitempty"`
	Operators []ReactionOperator `json:"operators,omitempty"`
}

// SourceMessage is one message as a source returns it. ID is stable within its
// source and chat; Engine.Ingest keeps the first durable version of each ID.
// Position is an opaque pagination token, not an identity. Missing IDs retain
// legacy append behavior and cannot provide replay protection.
type SourceMessage struct {
	ID         string `json:"id"`
	Position   string `json:"position,omitempty"`
	SenderID   string `json:"sender_id,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	// SenderType is the sender's class as the source reports it: "user" for a person, "bot" for a
	// bot/app account and "agent" for an AI agent; "" when the source does not report the class (older
	// connectors and search-anchor hits). The selection's mentions rule can ignore bot/agent senders
	// (kb.MessageRule.IgnoreBotSenders); an empty value is treated as a human sender (fail open), so a
	// source that has not adopted the field can never cause a real person's mention to be dropped.
	SenderType SourceSenderType `json:"sender_type,omitempty"`
	// AuthorType is the verified author class reported by the archive source (for example GitHub):
	// "human", "bot", "app", or "agent_on_behalf". Empty means unknown; readers must never default empty to human.
	// "human" identifies a human account, not necessarily the owner (in shared threads, issues, or PRs it may be
	// another person). Connectors may report "human", "bot", or "app" from structured source facts; "agent_on_behalf"
	// is reserved for the platform's own sent-as-user ledger.
	AuthorType SourceAuthorType `json:"author_type,omitempty"`
	Mine       bool             `json:"mine,omitempty"`
	// Mentioned: the owner is mentioned by name in it. The connector decides (an @-mention of the owner, or a match
	// of the owner's display names), on archive.changes batches and history pages alike; the selection's mentions
	// rule keeps such messages and history import reads around them. An @all alone is MentionedAll, not this.
	Mentioned bool `json:"mentioned,omitempty"`
	// MentionedAll: it mentions everyone in the chat (an @all / @everyone). The selection's mentions rule counts it
	// only when its include_all is on, so the hub decides, not the connector.
	MentionedAll bool      `json:"mentioned_all,omitempty"`
	Type         string    `json:"type,omitempty"` // TEXT, POST, IMAGE, FILE, CARD, SYSTEM…
	Text         string    `json:"text,omitempty"`
	At           time.Time `json:"at,omitzero"`
	Media        []string  `json:"media,omitempty"` // source paths of images / files, for Download
	// SenderHandles are hints of who the sender is (their address, number, login: handles.go), raw and in memory
	// only: the person keeps them hashed.
	SenderHandles []Handle `json:"sender_handles,omitempty"`
	// Reactions are the current emoji reactions on this message when the source reports them.
	Reactions []SourceReaction `json:"reactions,omitempty"`
	// ReactionsUpdated signals that this re-emitted message carries updated emoji reactions for an already-archived
	// ID so the knowledge base can refresh its reaction continuation line in place without duplicating the message.
	ReactionsUpdated bool `json:"reactions_updated,omitempty"`
}

// SourceSenderType is a SourceMessage's sender class as the source reports it (SenderType); "" when it does not.
// A class this side does not know keeps its raw string.
type SourceSenderType string

const (
	SourceSenderUser  SourceSenderType = "user"  // a person
	SourceSenderBot   SourceSenderType = "bot"   // a bot or app account
	SourceSenderAgent SourceSenderType = "agent" // an AI agent
)

// SourceAuthorType is the verified author class of an archived record (for example GitHub comments and reviews):
// "human", "bot", "app", or "agent_on_behalf". Empty means unknown; readers must never default empty to human.
type SourceAuthorType string

const (
	SourceAuthorHuman         SourceAuthorType = "human"
	SourceAuthorBot           SourceAuthorType = "bot"
	SourceAuthorApp           SourceAuthorType = "app"
	SourceAuthorAgentOnBehalf SourceAuthorType = "agent_on_behalf"
)
