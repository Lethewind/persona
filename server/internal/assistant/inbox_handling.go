package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// InboxMention binds an exact @name in a reply suggestion or reply attempt to a verified external user ID.
type InboxMention = connector.InboxMention

// InboxSuggestionLink is one structured external artifact link shown on a suggestion card.
type InboxSuggestionLink = assistantwire.InboxSuggestionLink

// The processing conversation bound to an event (InboxItem.Handling) and the manager's suggestion on it
// (InboxItem.Suggestion), docs/assistant/inbox.md "Events and handling chain".

// Handling states.
const (
	HandlingLooking = "looking" // the manager is on it ("In progress", "AI is looking")
	HandlingAgent   = "agent"   // a sub-session it started is working
	HandlingWaiting = "waiting" // a confirmed action went out: waiting for the other side
	HandlingDone    = "done"    // it finished this round (a suggestion out, or a conclusion)
	HandlingFailed  = "failed"  // failed or timed out: back to "Needs you" without a suggestion
)

// HandlingOwner is the only manager of phase 1.
const HandlingOwner = "manager"

// InboxHandling is the wire shape kept in assistantwire.
type InboxHandling = assistantwire.InboxHandling

// Suggestion kinds.
const (
	SuggestReply      = "reply"      // one message to send
	SuggestAgent      = "agent"      // an instruction for a new Agent
	SuggestHandoff    = "handoff"    // hand off to an existing conversation (main, leader, or linked task) (#13562)
	SuggestConclusion = "conclusion" // done: just read it
	SuggestTodo       = "todo"       // a to-do to add: Text its title, Due when (#6480)
)

// InboxSuggestion is the manager's one current suggestion on an event; Version bumps with every new one and a
// confirmation must name it.
type InboxSuggestion struct {
	Version  int    `json:"version"`
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	Note     string `json:"note,omitempty"`
	Handback bool   `json:"handback"`
	// Due is when a to-do suggestion is due: a day (2006-01-02, all day) or a moment (RFC 3339); "" none.
	Due       string `json:"due,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	// SessionID and TargetTitle name the existing conversation a handoff suggestion targets (#13562),
	// or the existing ChainAgent session an agent suggestion proposes continuing.
	// Conversation remains the author conversation that submitted a write-back suggestion.
	SessionID   string `json:"session_id,omitempty"`
	TargetTitle string `json:"target_title,omitempty"`
	// Tier, Model, and Readonly are optional launch routing metadata for a new kind="agent" suggestion.
	Tier     string                `json:"tier,omitempty"`
	Model    string                `json:"model,omitempty"`
	Readonly bool                  `json:"readonly,omitempty"`
	Mentions []InboxMention        `json:"mentions,omitempty"`
	Changes  []DocChange           `json:"changes,omitempty"`
	Links    []InboxSuggestionLink `json:"links,omitempty"`
	At       time.Time             `json:"at"`
	// AutoStartAt is when the server will automatically start a kind="agent" suggestion if the owner does not act first.
	AutoStartAt *time.Time `json:"auto_start_at,omitempty"`
	// AutoStartPaused explains why auto-start did not schedule ("work_hours" or "manual").
	AutoStartPaused string `json:"auto_start_paused,omitempty"`
	// TargetStale is set on the listed copy when this non-mail reply answers an earlier source position or destination.
	TargetStale bool `json:"target_stale,omitempty"`
	// Cwd is where an agent suggestion's Agent starts (the tool's cwd; "" home): kept, not listed.
	Cwd string `json:"cwd,omitempty"`
	// MailTarget is the message a reply suggestion answered when it was created: kept, not listed. Reading that mail
	// can leave an older unread one as the item's newest; confirmation must not silently answer that different one (#5471).
	MailTarget *inboxMailTarget `json:"mail_target,omitempty"`
	// Conversation is the conversation the event was handed to that handed this suggestion in (Hand to AI, inbox_handoff.go);
	// nil for the event's processing conversation. What the user does with it is told there, not to the processing one.
	Conversation *SessionRef `json:"conversation,omitempty"`
	// Owner and SourceOf bind an unsent reply to its author and source snapshot; persisted, not listed.
	Owner    *SessionRef `json:"owner,omitempty"`
	SourceOf string      `json:"source_of,omitempty"`
	// Reply policy fields are copied from the item by the server, never supplied by the drafting model.
	ReplyCategory     string `json:"reply_category,omitempty"`
	ReplyMode         string `json:"reply_mode,omitempty"`
	ReplyClassifiedOf string `json:"reply_classified_of,omitempty"`
	ReplyPolicyRev    string `json:"reply_policy_rev,omitempty"`
	ReplyReviewed     bool   `json:"reply_reviewed,omitempty"`
	// ReplyInstruction is the owner rewrite instruction whose generated replacement was already classified. It is
	// internal authorization provenance, not part of the physical send identity and not listed to clients.
	ReplyInstruction string `json:"reply_instruction,omitempty"`
	// ReplyPublicationFailed keeps a draft whose only publication write failed from becoming an owner-authored direct
	// reply after the store recovers. It is an internal fail-closed marker, never listed to clients.
	ReplyPublicationFailed bool `json:"reply_publication_failed,omitempty"`
	// OnDemand identifies model text returned by /draft. ReplyPublicationPending remains true in the first persisted
	// row and is cleared only by a separate successful commit, so a restart in the publication gap fails closed.
	OnDemand                 bool   `json:"on_demand,omitempty"`
	PublishedByExtension     string `json:"published_by_extension,omitempty"`
	PublishedByExtensionName string `json:"published_by_extension_name,omitempty"`
	ReplyPublicationPending  bool   `json:"reply_publication_pending,omitempty"`
	// ReplyPolicy binds an accepted reply suggestion to the compiled upstream policy snapshot; persisted, not listed.
	ReplyPolicy *InboxReplyPolicySnapshot `json:"reply_policy,omitempty"`
	// LintReport holds deterministic outbound voice-gate diagnostics for reply suggestions when non-empty.
	LintReport          *proto.VoiceLintReport `json:"lint_report,omitempty"`
	TelemetryLintReport *proto.VoiceLintReport `json:"telemetry_lint_report,omitempty"` // raw diagnostics; persisted, never listed
	ComposeAnnotated    bool                   `json:"compose_annotated,omitempty"`     // UI compose hints on LintReport; persisted, never listed
	ToneCard            proto.ToneCardRef      `json:"tone_card,omitzero"`              // the card its text was written with (#28985); persisted, never listed
	DraftSeq            int64                  `json:"draft_seq,omitempty"`             // send-fact sequence watermark at draft creation; persisted, never listed
	DraftSeqKnown       bool                   `json:"draft_seq_known,omitempty"`       // distinguishes captured zero watermark on empty DB from legacy unknown draft; persisted, never listed
	// InboxSuggestionOffers are the card's buttons (actions, inbox_offers.go, #19151): listed only, written by listed().
	assistantwire.InboxSuggestionOffers
}

// InboxHandoff is the wire shape kept in assistantwire.
type InboxHandoff = assistantwire.InboxHandoff
