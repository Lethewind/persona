// Package aside is the assistant's side chats (docs/assistant/assistant.md "Side chats"): POST
// /api/v1/assistant/conversations/{id}/aside, which opens a read-only side chat beside an assistant conversation (a
// copy of it on its node, or a new conversation told its record) and sends the owner's question as its first message,
// and POST /api/v1/assistant/conversations/{id}/aside/promote, which turns an idle side question into an ordinary
// conversation. It moved out of the root package as one component (docs/server/architecture.md "The assistant root
// package"): it reaches the rest of the assistant only through its Host, and the root reaches it only through its
// exported names. The side chats' authority (the source a side acts for, its tools and its supervision) and the origin
// book stay in the root's aside_policy.go and origins.go.
//
//persona:layer application
package aside

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Host is what the side chats take from the rest of the assistant: the platform's base (its node calls, its session
// rows, its Logf) and its routes, and what the root keeps: the conversations' origins, the side chats' authority,
// what a conversation is, where it runs and a conversation's start (docs/server/architecture.md "The assistant root
// package"). The root's aside_policy.go implements it.
type Host interface {
	platform.Base
	platform.Routes

	// AppLang is the language an app's request came in (lang, from its body), else the owner's.
	AppLang(ctx context.Context, lang string) i18n.Lang
	// AsideParent is the conversation side chat id was opened from (its origin_ref), when id is one: aside says it
	// is one, known that the origins could be read, recorded that the origin book has id.
	AsideParent(ctx context.Context, machine, id string) (parent string, aside, known, recorded bool)
	// DirectionMachine is the computer hosting conversation id, read with the owner's settings at each call.
	DirectionMachine(ctx context.Context, id string) string
	// GuestOrVisitor says whether machine's conversation id is a guest's, or in a private-chat visitor's tree (their
	// conversation, one it opened, a side chat of one) or one whose tree cannot be told; an error when the guests
	// cannot be read.
	GuestOrVisitor(ctx context.Context, machine, id string) (bool, error)
	// IsBackground says whether conversation id is the one kept as the background supervisor.
	IsBackground(ctx context.Context, id string) bool
	// IsRoom says whether session is a meeting's room on any machine.
	IsRoom(session string) bool
	// OriginSet records a new conversation's origin, its ref and its opener (ext, "" for none) in the origin book.
	OriginSet(ctx context.Context, machine, id, origin, ref, ext string)
	// OriginOf is conversation id's noted origin, "" for none; ok is false when the origins could not be read.
	OriginOf(ctx context.Context, id string) (origin string, ok bool)
	// PromoteAsideOrigin makes side chat id an ordinary conversation of the owner's in the origin book, saved before
	// it returns; an error leaves it a side chat.
	PromoteAsideOrigin(ctx context.Context, machine, id string) error
	// NodeAnnounced says whether machine's node announced side chats (nodeproto.AssistantAside).
	NodeAnnounced(machine string) bool
	// Start opens a new assistant conversation, as an app's start does.
	Start(ctx context.Context, p assistantwire.StartParams) (proto.Session, error)
}

// Component is the side chats. Its only state is the tests' stand-in for the nodes' announcement (hooks.go).
type Component struct {
	host           Host
	asideAnnounced func(string) bool
}

// New is the side chats on h.
func New(h Host) *Component { return &Component{host: h} }
