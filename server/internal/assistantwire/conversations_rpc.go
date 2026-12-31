package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Extension-facing reads of the assistant's conversations (#1288, docs/extensions/extensions.md "Assistant
// conversations"): the hub checks the extension's assistant.read grant and forwards these as they are; the manager,
// which owns the conversations, answers them. Read-only.
const (
	// MethodAssistantConversations lists the assistant's own-space conversations active in a time range.
	MethodAssistantConversations = "assistant.conversations"
	// MethodAssistantMessages pages one conversation's words, the user's and the assistant's.
	MethodAssistantMessages = "assistant.messages"
	// MethodAssistantSessionPlaces resolves a bounded batch of known session ids to their public logical roots and
	// authoritative place coordinates.
	MethodAssistantSessionPlaces = "assistant.session_places"
)

// AssistantSessionPlacesMost bounds one assistant.session_places request's raw ids. Empty ids are ignored and
// duplicates collapse, but the request still may not carry more entries than this.
const AssistantSessionPlacesMost = 200

var (
	AssistantConversationsMethod = buswire.Method[AssistantConversationsParams, AssistantConversationsResult]{Name: MethodAssistantConversations}
	AssistantMessagesMethod      = buswire.Method[AssistantMessagesParams, AssistantMessagesResult]{Name: MethodAssistantMessages}
	AssistantSessionPlacesMethod = buswire.Method[AssistantSessionPlacesParams, AssistantSessionPlacesResult]{Name: MethodAssistantSessionPlaces}
)

// AssistantConversationsParams is assistant.conversations' params.
type AssistantConversationsParams struct {
	Since           string `json:"since"`                      // RFC 3339, required: last active at or after it
	Until           string `json:"until,omitempty"`            // RFC 3339: started before it (when known); none is now
	IncludeArchived bool   `json:"include_archived,omitempty"` // archived conversations too
	Limit           int    `json:"limit,omitempty"`            // default 50, at most 200
	Offset          int    `json:"offset,omitempty"`           // default 0
}

// AssistantConversation is one conversation as an extension sees it.
type AssistantConversation struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Main     bool   `json:"main,omitempty"` // the main conversation
	Archived bool   `json:"archived,omitempty"`
	// Space is the non-main space slug; empty for main and direction-leader conversations.
	Space string `json:"space,omitempty"`
	// SpaceDomain is the Hub-resolved memory domain of Space ("work", "life", "health", or "general"):
	// explicit space/kind domain when set, "health" for built-in health, and "work" for other named spaces;
	// empty for main/direction-leader rows or on older hubs.
	SpaceDomain string `json:"space_domain,omitempty"`
	// Project is the bound KB project slug of a direction leader.
	Project string `json:"project,omitempty"`
	Origin  string `json:"origin"` // user | channel | inbox | task | spawned | lark_agent | extension
	// Started is when it began, when the manager knows (conversations from before titles were kept have none).
	Started *time.Time `json:"started,omitempty"`
	Updated time.Time  `json:"updated"` // its last activity
}

// AssistantConversationsResult is assistant.conversations' result: newest first.
type AssistantConversationsResult struct {
	Items      []AssistantConversation `json:"items"`
	Total      int                     `json:"total"`
	NextOffset *int                    `json:"next_offset,omitempty"`
}

// AssistantSessionPlacesParams is assistant.session_places' params. Ids are bare conversation or task-session ids,
// not source references. The raw list is at most AssistantSessionPlacesMost; empty ids are ignored and duplicates
// collapse.
type AssistantSessionPlacesParams struct {
	IDs []wireids.SessionID `json:"ids"`
}

// AssistantSessionPlace is one requested id's resolution. ID is the first requested occurrence; LogicalID is the
// public logical root (equal to ID for an ordinary session). Found is false for an unknown id or an unresolvable
// logical mapping, and the coordinate fields are then omitted. Main and direction-leader rows have no Space; a leader
// carries Project.
type AssistantSessionPlace struct {
	ID          wireids.SessionID `json:"id"`
	LogicalID   wireids.SessionID `json:"logical_id"`
	Found       bool              `json:"found"`
	Main        bool              `json:"main,omitempty"`
	Space       string            `json:"space,omitempty"`
	SpaceDomain string            `json:"space_domain,omitempty"`
	Project     string            `json:"project,omitempty"`
}

// AssistantSessionPlacesResult is assistant.session_places' result: one item per distinct non-empty requested id, in
// first-seen request order.
type AssistantSessionPlacesResult struct {
	Items []AssistantSessionPlace `json:"items"`
}

// AssistantMessagesParams is assistant.messages' params.
type AssistantMessagesParams struct {
	ID       string `json:"id"`                  // the conversation (assistant.conversations' id)
	Since    string `json:"since,omitempty"`     // RFC 3339: messages at or after it
	Until    string `json:"until,omitempty"`     // RFC 3339: messages before it
	AfterSeq *int   `json:"after_seq,omitempty"` // continue after this seq (the last page's next_seq)
	Limit    int    `json:"limit,omitempty"`     // default 200, at most 500
}

// AssistantMessage is one message: the user's words or the assistant's reply.
type AssistantMessage struct {
	Seq  int       `json:"seq"`
	At   time.Time `json:"at"`
	Role string    `json:"role"` // user | assistant
	Text string    `json:"text"`
	// Truncated: the text was cut for pages (a very long message).
	Truncated bool `json:"truncated,omitempty"`
	// Via says how a user message came when the owner did not write it as it stands (#28296): voice, a voice call
	// passed it on and Text is the voice assistant's wording. Spoken are then the owner's own lines the call heard
	// just before, as its transcription has them (a call's later messages repeat its earlier lines).
	Via    AssistantMessageVia `json:"via,omitempty"`
	Spoken []string            `json:"spoken,omitempty"`
	// Pasted names the kinds of text in a user message that look pasted rather than written (#28296); OwnText is the
	// message without them, absent when nothing else is left. Both absent: nothing in it looked pasted.
	Pasted  []AssistantPastedKind `json:"pasted,omitempty"`
	OwnText string                `json:"own_text,omitempty"`
	// Origin is where the message actually came from as recorded by the hub when accepted (human_direct,
	// channel_human, channel_bot, assistant_event, alert, a2a_relay, system_snapshot, cron). Empty means unknown;
	// readers must never default an empty value to human_direct. channel_human marks a human sender on an external
	// channel (in a group chat possibly someone other than the owner) and must not be equated with human_direct.
	Origin AssistantMessageOrigin `json:"origin,omitempty"`
	// SenderKind is who produced the message (human, bot, agent, system). Empty means unknown; readers must never
	// default an empty value to human.
	SenderKind AssistantMessageSenderKind `json:"sender_kind,omitempty"`
}

// AssistantMessageOrigin is where a conversation message actually came from as recorded by the hub at acceptance time.
// Unknown values from a newer build stay as-is; Known is false for them.
type AssistantMessageOrigin string

const (
	AssistantMessageOriginHumanDirect    AssistantMessageOrigin = "human_direct"
	AssistantMessageOriginChannelHuman   AssistantMessageOrigin = "channel_human"
	AssistantMessageOriginChannelBot     AssistantMessageOrigin = "channel_bot"
	AssistantMessageOriginAssistantEvent AssistantMessageOrigin = "assistant_event"
	AssistantMessageOriginAlert          AssistantMessageOrigin = "alert"
	AssistantMessageOriginA2ARelay       AssistantMessageOrigin = "a2a_relay"
	AssistantMessageOriginSystemSnapshot AssistantMessageOrigin = "system_snapshot"
	AssistantMessageOriginCron           AssistantMessageOrigin = "cron"
)

// AssistantMessageOrigins are the known values of AssistantMessageOrigin, in schema order.
var AssistantMessageOrigins = []AssistantMessageOrigin{
	AssistantMessageOriginHumanDirect,
	AssistantMessageOriginChannelHuman,
	AssistantMessageOriginChannelBot,
	AssistantMessageOriginAssistantEvent,
	AssistantMessageOriginAlert,
	AssistantMessageOriginA2ARelay,
	AssistantMessageOriginSystemSnapshot,
	AssistantMessageOriginCron,
}

// Known reports whether this build knows the origin value.
func (o AssistantMessageOrigin) Known() bool {
	for _, x := range AssistantMessageOrigins {
		if o == x {
			return true
		}
	}
	return false
}

// AssistantMessageSenderKind is who produced a conversation message as recorded by the hub.
// Unknown values from a newer build stay as-is; Known is false for them.
type AssistantMessageSenderKind string

const (
	AssistantMessageSenderHuman  AssistantMessageSenderKind = "human"
	AssistantMessageSenderBot    AssistantMessageSenderKind = "bot"
	AssistantMessageSenderAgent  AssistantMessageSenderKind = "agent"
	AssistantMessageSenderSystem AssistantMessageSenderKind = "system"
)

// AssistantMessageSenderKinds are the known values of AssistantMessageSenderKind, in schema order.
var AssistantMessageSenderKinds = []AssistantMessageSenderKind{
	AssistantMessageSenderHuman,
	AssistantMessageSenderBot,
	AssistantMessageSenderAgent,
	AssistantMessageSenderSystem,
}

// Known reports whether this build knows the sender kind value.
func (k AssistantMessageSenderKind) Known() bool {
	for _, x := range AssistantMessageSenderKinds {
		if k == x {
			return true
		}
	}
	return false
}

// AssistantMessageVia is how a user message reached the conversation when the owner did not write it as it stands.
// A value from a newer build that this one does not know stays as it came: Known is false for it.
type AssistantMessageVia string

// AssistantMessageViaVoice: a voice call passed the message on (voice/delegated, voice/agent_message).
const AssistantMessageViaVoice AssistantMessageVia = "voice"

// Known says whether this build knows the value.
func (v AssistantMessageVia) Known() bool { return v == AssistantMessageViaVoice }

// AssistantPastedKind is a kind of text in a user message that looks pasted rather than written by the owner. A value
// from a newer build that this one does not know stays as it came: Known is false for it.
type AssistantPastedKind string

const (
	AssistantPastedCode    AssistantPastedKind = "code"    // a fenced code block
	AssistantPastedQuote   AssistantPastedKind = "quote"   // lines quoted with ">"
	AssistantPastedLog     AssistantPastedKind = "log"     // a run of log, stack-trace or panic lines
	AssistantPastedForward AssistantPastedKind = "forward" // a forwarded message: its header and what follows
)

// AssistantPastedKinds are the kinds in the order a message lists them.
var AssistantPastedKinds = []AssistantPastedKind{AssistantPastedCode, AssistantPastedQuote, AssistantPastedLog,
	AssistantPastedForward}

// Known says whether this build knows the value.
func (k AssistantPastedKind) Known() bool {
	for _, x := range AssistantPastedKinds {
		if k == x {
			return true
		}
	}
	return false
}

// AssistantMessagesResult is assistant.messages' result, in time order. NextSeq is set while there is more to read
// (pass it as after_seq), even when this page has no messages.
type AssistantMessagesResult struct {
	Messages []AssistantMessage `json:"messages"`
	NextSeq  *int               `json:"next_seq,omitempty"`
}

// CodeConversationNotFound: assistant.messages names no conversation of the assistant's own space.
const CodeConversationNotFound = "not_found"
