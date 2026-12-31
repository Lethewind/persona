// Package orcawire holds the typed JSON wire shapes the Orca terminal-host bridge and the node exchange across the
// seam: the runtime.sessions row and its capabilities, and the refusal data a host local attaches. The application
// package orcahost keeps the protocol behavior; these records are the contract both sides decode.
//
//persona:layer contract
package orcawire

import (
	"bytes"
	"fmt"
	"time"
)

// OrcaSessionID is a Persona session id on the wire.
type OrcaSessionID string

// SessionID preserves the Orca wire API name.
type SessionID = OrcaSessionID

// SpaceID is a worktree/space id on the wire.
type SpaceID string

// BotID is the opaque identifier Orca gives one of its bots on the wire.
type BotID string

// BotRef marks a session row belonging to an Orca bot: its id, its display name, and whether it is the bot's open Home Chat.
type BotRef struct {
	ID   BotID  `json:"id"`
	Name string `json:"name"`
	Home bool   `json:"home"`
	// Untitled: the row's title is a word Orca shows for a chat it has no name for.
	Untitled bool `json:"untitled,omitempty"`
	// Named: somebody gave the chat the title of its row, as the book has it (BookEntry.Named); for the bridge alone.
	Named bool `json:"-"`
}

// CapOffer says whether a session row withdraws one of the capabilities the Orca bridge declared in runtime.hello.
// It is a closed two-state wire enum: the zero value (CapOfferInherit) omits the JSON field so the runtime's declared
// capability stands, and CapNotOffered writes an explicit JSON false so the node takes that action away from this row.
type CapOffer uint8

const (
	CapOfferInherit CapOffer = iota
	CapNotOffered
)

// Valid reports whether c is a defined CapOffer state.
func (c CapOffer) Valid() bool {
	return c == CapOfferInherit || c == CapNotOffered
}

// String returns the human-readable name of c.
func (c CapOffer) String() string {
	switch c {
	case CapOfferInherit:
		return "inherit"
	case CapNotOffered:
		return "not_offered"
	default:
		return fmt.Sprintf("CapOffer(%d)", c)
	}
}

// MarshalJSON writes false for CapNotOffered and null for CapOfferInherit (struct fields with omitzero omit the zero
// value on the wire). Undefined values fail closed instead of emitting an unexpected boolean.
func (c CapOffer) MarshalJSON() ([]byte, error) {
	switch c {
	case CapOfferInherit:
		return []byte("null"), nil
	case CapNotOffered:
		return []byte("false"), nil
	default:
		return nil, fmt.Errorf("orcawire: invalid CapOffer %d", c)
	}
}

// UnmarshalJSON decodes JSON null as CapOfferInherit and JSON false as CapNotOffered.
func (c *CapOffer) UnmarshalJSON(data []byte) error {
	switch string(bytes.TrimSpace(data)) {
	case "null":
		*c = CapOfferInherit
		return nil
	case "false":
		*c = CapNotOffered
		return nil
	default:
		return fmt.Errorf("orcawire: invalid CapOffer JSON %s", string(data))
	}
}

// SessionCaps are a session row's capabilities object. Open chats carry only rewind (and, for another provider,
// permission_modes); a chat closed in Orca or on an Orca without queue actions withdraws them with CapNotOffered,
// which writes an explicit JSON false while CapOfferInherit leaves the field absent on the wire.
type SessionCaps struct {
	Model           CapOffer `json:"model,omitzero"`
	Modes           CapOffer `json:"modes,omitzero"`
	PermissionModes []string `json:"permission_modes,omitempty"`
	QueueEdit       CapOffer `json:"queue_edit,omitzero"`
	QueueSendNow    CapOffer `json:"queue_send_now,omitzero"`
	Rewind          bool     `json:"rewind"`
	RewindCode      bool     `json:"rewind_code,omitempty"` // a rewind can put the files back too
}

// SessionRow is one runtime.sessions row the bridge pushes. Its JSON tags and presence match the historical untyped
// map row exactly; the node decodes it into proto.Session plus its own extras.
type SessionRow struct {
	Agent               string       `json:"agent"`
	AgentLabel          string       `json:"agent_label,omitempty"`
	Asks                string       `json:"asks,omitempty"`
	AsksRead            bool         `json:"asks_read,omitempty"`
	Bot                 *BotRef      `json:"bot,omitempty"`
	BypassAvailable     bool         `json:"bypass_available,omitempty"`
	Capabilities        *SessionCaps `json:"capabilities,omitempty"`
	CodexThread         string       `json:"codex_thread,omitempty"`
	ContextTokens       int32        `json:"context_tokens,omitempty"`
	ContextWindow       int32        `json:"context_window,omitempty"`
	Cwd                 string       `json:"cwd"`
	Effort              string       `json:"effort,omitempty"`
	Efforts             []string     `json:"efforts,omitempty"`
	Launcher            string       `json:"launcher,omitempty"`
	LastText            string       `json:"last_text,omitempty"`
	Model               string       `json:"model,omitempty"`
	ParentSpaceID       SpaceID      `json:"parent_space_id,omitempty"`
	PermissionMode      string       `json:"permission_mode,omitempty"`
	Queued              []string     `json:"queued,omitempty"`
	QuietEnd            bool         `json:"quiet_end,omitempty"`
	Rev                 int64        `json:"rev"`
	RuntimeReadTurn     string       `json:"runtime_read_turn,omitempty"`
	RuntimeMarkedUnread bool         `json:"runtime_marked_unread,omitempty"`
	RuntimeReadAt       time.Time    `json:"runtime_read_at,omitzero"`
	SaidAt              time.Time    `json:"said_at,omitzero"`
	SessionID           SessionID    `json:"session_id"`
	SpaceID             SpaceID      `json:"space_id"`
	SpaceName           string       `json:"space_name"`
	StartedByPersona    bool         `json:"started_by_persona,omitempty"`
	Status              string       `json:"status"`
	Title               string       `json:"title"`
	Transcript          string       `json:"transcript,omitempty"`
	UpdatedAt           time.Time    `json:"updated_at"`
}

// RefusalData is the structured data attached to a host Local.Refusal. The node's refusal constructor stamps the
// delivery state; the bridge passes nil for the terminal/worktree refusals it owns.
type RefusalData struct {
	Delivered string `json:"delivered,omitempty"`
}

// BookEntry is one structured chat the Orca bridge listed, persisted in the node's private chat book and projected
// into a closed SessionRow once Orca no longer lists it.
type BookEntry struct {
	Orca     string `json:"orca"`
	Persona  string `json:"persona"`
	Agent    string `json:"agent"`
	Provider string `json:"provider,omitempty"`
	Cwd      string `json:"cwd,omitempty"`
	Space    string `json:"space,omitempty"`
	// SpaceName is what the chat's workspace is called; "" in an entry an earlier node wrote.
	SpaceName string `json:"space_name,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Parent    string `json:"parent,omitempty"`
	// Title is the chat's own title in Orca. What the chat is listed as follows from it and the next three
	// (orcahost.ChatTitle): Bot is the bot whose chat it is, Home whether it is that bot's open Home Chat, and Named the
	// name somebody last gave the chat, as far as Persona was told.
	Title string `json:"title,omitempty"`
	BotID BotID  `json:"bot_id,omitempty"`
	Bot   string `json:"bot,omitempty"`
	Home  bool   `json:"home,omitempty"`
	Named string `json:"named,omitempty"`
	// Untitled: Title is only what Orca showed for a chat of a bot's that it had no name for (BotRef.Untitled).
	Untitled bool `json:"untitled,omitempty"`
	// Nobodys: the chat was seen to be no bot's (orcahost.nobodysOf). Without it an entry that names no bot says nothing: the bots may
	// not have been read when it was written, or the node that wrote it did not note them.
	Nobodys bool `json:"nobodys,omitempty"`
	// OwnershipChecked distinguishes a fresh observation from a refresh without the bot lists.
	OwnershipChecked bool `json:"-"`
	// Updated is the chat's last change (epoch ms), Seen when the bridge last saw it open in Orca.
	Updated int64 `json:"updated,omitempty"`
	Seen    int64 `json:"seen"`
}

// BotQuestion is what the Orca bridge keeps of a bot's open question over a restart of the node, next to its chat book:
// how often it was put on the phone before (each time is another card, and the hub refuses the id of one that has
// ended), whether it is settled, why the bot did not get the last answer, and an answer not known to have arrived.
type BotQuestion struct {
	Key     string     `json:"key"` // the item and its question's event
	Bot     string     `json:"bot"`
	Attempt int        `json:"attempt,omitempty"`
	Card    string     `json:"card,omitempty"`    // the id of the card it has on the phone, the same when it is asked for again
	Session string     `json:"session,omitempty"` // the Persona session that card is on
	Done    bool       `json:"done,omitempty"`
	Reached bool       `json:"reached,omitempty"` // settled as the bot has the owner's answer, not handed back or expired
	Failed  string     `json:"failed,omitempty"`
	Answer  *BotAnswer `json:"answer,omitempty"`
}

// BotAnswer is the owner's answer to a bot's question on its way to the bot.
type BotAnswer struct {
	// Card is the id of the card it answers, which the ids Orca knows it by are made from.
	Card string `json:"card"`
	// Lang is the item's language, for what the owner is told when it did not arrive.
	Lang string `json:"lang,omitempty"`
	// Chat is the Orca session Words go to as the owner's message, the same one each time; "" while no chat was chosen
	// (Orca may have taken it as the owner's comment).
	Chat  string `json:"chat,omitempty"`
	Words string `json:"words,omitempty"`
	// Tries is how often it was sent without Orca saying whether it took it.
	Tries int `json:"tries,omitempty"`
}

// EngineMissingData is the rpc.Error.Data of an engine_missing refusal: the engine id, the machine-facing reason and
// Orca's own detail.
type EngineMissingData struct {
	Engine    string `json:"engine"`
	Reason    string `json:"reason"`
	Detail    string `json:"detail,omitempty"`
	Delivered string `json:"delivered,omitempty"`
}

// TerminalChangedData is the rpc.Error.Data of an agent_busy refusal whose terminal changed or is in use.
type TerminalChangedData struct {
	Reason    string `json:"reason"`
	Delivered string `json:"delivered"`
}

// TaskSpaceCloseResult is the result of retiring a task's Orca terminals: whether at least one stopped terminal was
// closed. Its JSON is the historical {"closed": bool} map.
type TaskSpaceCloseResult struct {
	Closed bool `json:"closed"`
}
