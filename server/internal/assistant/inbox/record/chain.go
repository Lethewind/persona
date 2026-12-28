package record

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	StatusNoise       = "noise" // "Folded"
	ChainReceived     = "received"
	ChainTriaged      = "triaged"
	ChainSelfReplied  = "self_replied"
	ChainConcluded    = "concluded"
	ChainDone         = "done"          // filed (by the user, read elsewhere, the manager): not in the contract's table, drawn generically
	ChainAgentStopped = "agent_stopped" // an Agent started for it stopped, with its last words
	ChainMerged       = "merged"        // rows merged by hand, or split again
	LinkTodo          = "todo"          // a done entry linked to the to-do or task the row became
	ViaAssistant      = "assistant"     // the manager or its processing conversation
	LinkSource        = "source"
	HandlingLooking   = "looking" // the manager is on it ("In progress", "AI is looking")
	HandlingAgent     = "agent"   // a sub-session it started is working
	HandlingWaiting   = "waiting" // a confirmed action went out: waiting for the other side
	HandlingDone      = "done"    // it finished this round (a suggestion out, or a conclusion)
	// HandlingOwner is the only manager of phase 1.
	HandlingOwner = "manager"
	SuggestReply  = "reply" // one message to send
)

// InboxChainEntry is one key call on an event.
type InboxChainEntry struct {
	ID string    `json:"id"`
	At time.Time `json:"at"`
	// TurnAt is the node's session activity time (the transcript's last activity), written only on agent_stopped.
	// At stays hub-side and nondecreasing for display; the once-per-stop check compares only TurnAt with the node's time.
	TurnAt   *time.Time                        `json:"turn_at,omitempty"`
	Kind     string                            `json:"kind"`
	Text     string                            `json:"text"`
	Edited   bool                              `json:"edited,omitempty"`
	Detail   string                            `json:"detail,omitempty"`
	Count    int                               `json:"count,omitempty"`
	Sender   string                            `json:"sender,omitempty"`
	Messages []assistantwire.InboxChainMessage `json:"messages,omitempty"`
	Link     *InboxChainLink                   `json:"link,omitempty"`
	Via      string                            `json:"via,omitempty"`
	// By is how a done entry filed the item, as a value rather than words: a done_by, or "muted" (filed by a mute,
	// whose done_by is read). The state key tells done_muted from done_read by it.
	By string `json:"by,omitempty"`
}

// InboxChainLink is where tapping an entry goes.
type InboxChainLink struct {
	Type      string `json:"type"`
	Position  string `json:"position,omitempty"`
	UID       uint32 `json:"uid,omitempty"`
	URL       string `json:"url,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	ID        string `json:"id,omitempty"`
}

// InboxRelated is another item related to this one across atoms (another chat, another source): listed so the apps
// jump to it; each goes its own way.
type InboxRelated struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Source string `json:"source"`
}

// SynthesizedChain is what an item from before chains shows: received and triaged, from its fields.
func SynthesizedChain(l i18n.Lang, it *InboxItem) []InboxChainEntry {
	if it.Count == 0 && it.Last == "" {
		return nil
	}
	recv := InboxChainEntry{ID: "c1", At: it.StartedAt.UTC(), Kind: ChainReceived, Count: max(it.Count, 1), Sender: it.Sender,
		Link: FirstLink(it), Via: it.Source}
	recv.Text = ReceivedText(l, it, recv.Count, recv.Sender)
	out := []InboxChainEntry{recv}
	if it.Tier != "" {
		at := it.UpdatedAt.UTC()
		if at.Before(recv.At) {
			at = recv.At
		}
		t := TriagedEntry(l, it)
		t.ID, t.At = "c2", at
		out = append(out, t)
	}
	return out
}

// Entries predating Via can still carry a mail UID or a chat position.
func (it *InboxItem) ReceivedMail(e *InboxChainEntry) bool {
	if e.Via != "" {
		return e.Via == "mail"
	}
	if l := e.Link; l != nil && l.Type == LinkSource && (l.UID != 0 || l.Position != "" || l.URL != "") {
		return l.UID != 0
	}
	return it.Mail != nil || it.Source == "mail"
}

// ListedChain is the chain as listed: an item from before chains gets its synthesized entries (loadInbox gives
// them in the user's language; one made since always has a received entry). A conclusion has no link (it expands
// inline): one stored with the conversation's link before is listed without it.
func ListedChain(it *InboxItem) []InboxChainEntry {
	if len(it.Chain) == 0 {
		return SynthesizedChain(i18n.Default, it)
	}
	return inboxcontext.CloneSanitizedChain(it.Chain, func(e *InboxChainEntry) {
		e.TurnAt = nil // node-side dedup bookkeeping, never sent to the apps
		if e.Kind == ChainReceived && it.ReceivedMail(e) {
			e.Messages = inboxview.CleanMailMessages(e.Messages)
		}
		if e.Kind == ChainConcluded {
			e.Link = nil
		}
	})
}

func TriagedEntry(l i18n.Lang, it *InboxItem) InboxChainEntry {
	text, detail := inboxcontext.TriagedEntryCopy(l, inboxautoagent.TriagedChainKey(it.Tier, it.Urgent, it.ResponseTier), it.Tier, it.Reason)
	return InboxChainEntry{Kind: ChainTriaged, Text: text, Detail: detail, Via: ViaAssistant}
}

func ReceivedText(l i18n.Lang, it *InboxItem, count int, sender string) string {
	return inboxcontext.ReceivedText(l, it.Mail != nil, count, sender)
}

// FirstLink is where the item's first message is in its source.
func FirstLink(it *InboxItem) *InboxChainLink {
	switch {
	case it.Lark != nil && it.Lark.StartPosition != "":
		return &InboxChainLink{Type: LinkSource, Position: it.Lark.StartPosition}
	case it.Mail != nil && len(it.Mail.UIDs) > 0:
		return &InboxChainLink{Type: LinkSource, UID: it.Mail.UIDs[0]}
	}
	return SourceLink(it)
}

// SourceLink is the item's own source page, at its URL when it has one.
func SourceLink(it *InboxItem) *InboxChainLink {
	var connURL, docURL string
	if it.Connector != nil {
		connURL = it.Connector.URL
	}
	if it.Doc != nil {
		docURL = it.Doc.URL
	}
	return &InboxChainLink{Type: LinkSource, URL: inboxcontext.SourceLinkURL(connURL, docURL)}
}

// HasChainEventAt checks which event produced a recorded timestamp.
func (it *InboxItem) HasChainEventAt(kind string, at time.Time) bool {
	return slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == kind && e.At.Equal(at)
	})
}

// Section is the section of an open item ("" for a done one): a suggestion to act on, a failure, or something urgent
// the manager is still preparing is "Needs you"; the manager or its agent working, or a confirmed action waiting for the
// other side, is "In progress"; else the tier's.
func (it *InboxItem) Section() string {
	var sugKind, handState string
	if it.Suggestion != nil {
		sugKind = it.Suggestion.Kind
	}
	if it.Handling != nil {
		handState = it.Handling.State
	}
	// Ordinary reply waits keep their section. A supervisor follow-up must
	// leave an urgent request visible even without a processing conversation.
	urgent := it.Urgent && (handState != HandlingWaiting || it.HasExternalReviewHistory())
	return inboxcontext.ItemStatus(it.Open(), it.Tier, it.Suggestion != nil, sugKind, it.Handling != nil, handState, urgent)
}

// Handled protects active work and pending decisions when filing or applying rules.
func (it *InboxItem) Handled() bool { return it.Suggestion != nil || it.HandlingActive() }

func (it *InboxItem) HandlingActive() bool {
	h := it.Handling
	return h != nil && (h.State == HandlingLooking || h.State == HandlingAgent || h.State == HandlingWaiting)
}

// HandlesNewMessages requires a processing owner. A pending suggestion alone can only wait for the user.
func (it *InboxItem) HandlesNewMessages() bool {
	a := it.Agent
	if a != nil && a.SessionID == "" && a.State == AgentDrafted && it.Handling != nil && it.Handling.State == HandlingLooking {
		return false // an older reply mirror took over the queue before it had a session
	}
	return it.HandlingActive() || a != nil && a.SessionID != "" &&
		(it.Suggestion != nil || it.Handling == nil && (a.State == AgentRunning || a.State == AgentDrafted))
}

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
	Tier     string                              `json:"tier,omitempty"`
	Model    string                              `json:"model,omitempty"`
	Readonly bool                                `json:"readonly,omitempty"`
	Mentions []connectorwire.InboxMention        `json:"mentions,omitempty"`
	Changes  []assistantwire.DocChange           `json:"changes,omitempty"`
	Links    []assistantwire.InboxSuggestionLink `json:"links,omitempty"`
	At       time.Time                           `json:"at"`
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
	MailTarget *InboxMailTarget `json:"mail_target,omitempty"`
	// Conversation is the conversation the event was handed to that handed this suggestion in (Hand to AI, inbox_handoff.go);
	// nil for the event's processing conversation. What the user does with it is told there, not to the processing one.
	Conversation *assistantwire.SessionRef `json:"conversation,omitempty"`
	// Owner and SourceOf bind an unsent reply to its author and source snapshot; persisted, not listed.
	Owner    *assistantwire.SessionRef `json:"owner,omitempty"`
	SourceOf string                    `json:"source_of,omitempty"`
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
	// Stored only. A pre-change reader uses the publisher fields to identify
	// explicit publication and to compare uncertain sends across drafts.
	onDemandExtension, onDemandExtensionName string
	// InboxSuggestionOffers are the card's buttons (actions, inbox_offers.go, #19151): listed only, written by Listed.
	assistantwire.InboxSuggestionOffers
}

// SetDraftAttribution keeps model drafts distinct from explicit extension publications.
func (g *InboxSuggestion) SetDraftAttribution(publish bool, extID, extName string) {
	if publish && extID != "" {
		g.OnDemand = false
		g.PublishedByExtension, g.PublishedByExtensionName = extID, extName
		g.onDemandExtension, g.onDemandExtensionName = "", ""
		return
	}
	g.OnDemand = true
	g.PublishedByExtension, g.PublishedByExtensionName = "", ""
	g.onDemandExtension, g.onDemandExtensionName = extID, extName
}

func (it *InboxItem) CurrentHandoffs() []assistantwire.InboxHandoff {
	return inboxreconcile.CurrentHandoffs(it.Handoffs, it.ExternalReviewGen > 0, it.ExternalReviewGen)
}

// An external task offer can set ExternalAsked without starting a review.
func (it *InboxItem) HasExternalReviewHistory() bool {
	return it.ExternallyRouted() && it.ExternalAsked != ""
}
