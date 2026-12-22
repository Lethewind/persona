package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

const (
	suggestionSending = "sending"
	suggestionFailed  = "failed"
	suggestionUnknown = "unknown"
	suggestionSent    = "sent"
)

// InboxSuggestionAttempt retains a confirmed reply's result independently of the current suggestion. The first
// client ID and payload are authoritative for that version; listed copies omit those internal send bindings.
type InboxSuggestionAttempt struct {
	Version               int              `json:"version"`
	Status                string           `json:"status"`
	Retryable             bool             `json:"retryable"`
	Code                  string           `json:"code,omitempty"`
	Text                  string           `json:"text"`
	Mentions              []InboxMention   `json:"mentions,omitempty"`
	MentionsSet           bool             `json:"mentions_set,omitempty"`
	At                    time.Time        `json:"at"` // latest reservation or outcome, not the replacement suggestion's time
	Conversation          *SessionRef      `json:"conversation,omitempty"`
	RetryAfter            int              `json:"retry_after,omitempty"`
	ClientID              string           `json:"client_id,omitempty"`
	Proposal              *InboxSuggestion `json:"proposal,omitempty"`
	Target                string           `json:"target,omitempty"`
	Category              string           `json:"category,omitempty"`
	Route                 string           `json:"route,omitempty"`
	ContentVersion        string           `json:"content_version,omitempty"`
	PolicyRevision        string           `json:"policy_revision,omitempty"`
	Reviewed              bool             `json:"reviewed,omitempty"`
	active                bool
	approvedPayloadHash   string
	approvedTransportHash string
	draftPayloadHash      string
	unresolvedEntityCount int
	frozenSendText        string
	frozenAuditText       string
	frozenWireMentions    []connectorwire.OutboundMention
	frozenRendererVersion string
	hasFrozenTransport    bool
}

func listedSuggestionAttempts(attempts []*InboxSuggestionAttempt) []*InboxSuggestionAttempt {
	if len(attempts) == 0 {
		return nil
	}
	out := make([]*InboxSuggestionAttempt, 0, len(attempts))
	for _, a := range attempts {
		if a == nil {
			continue
		}
		c := *a
		c.Mentions = slices.Clone(a.Mentions)
		c.MentionsSet = false
		c.ClientID, c.Target, c.Proposal, c.active = "", "", nil, false
		c.approvedPayloadHash, c.approvedTransportHash, c.draftPayloadHash, c.unresolvedEntityCount = "", "", "", 0
		c.frozenSendText, c.frozenAuditText, c.frozenWireMentions, c.frozenRendererVersion, c.hasFrozenTransport = "", "", nil, "", false
		c.Category, c.Route, c.ContentVersion, c.PolicyRevision = "", "", "", ""
		c.Reviewed = false
		if c.Status == suggestionSending && !a.active {
			c.Status, c.Retryable = suggestionUnknown, false
		}
		if c.Conversation != nil {
			ref := *c.Conversation
			c.Conversation = &ref
		}
		out = append(out, &c)
	}
	return out
}

func suggestionAttempt(it *InboxItem, version int) *InboxSuggestionAttempt {
	for _, a := range it.SuggestionAttempts {
		if a != nil && a.Version == version {
			return a
		}
	}
	return nil
}

// Resolved display history uses the item's chain bound. An unresolved operation keeps at least one proof even
// after its card is replaced; otherwise cycling through other suggestions could permit the same uncertain send.
func keepSuggestionAttempt(it *InboxItem, a *InboxSuggestionAttempt) {
	it.SuggestionAttempts = inboxreconcile.KeepBoundedAttempts(it.SuggestionAttempts, a, chainMax,
		func(v *InboxSuggestionAttempt) bool { return v == nil },
		func(v *InboxSuggestionAttempt) bool {
			return v.active || (it.Suggestion != nil && v.Version == it.Suggestion.Version)
		},
		func(v *InboxSuggestionAttempt) bool {
			return v.Status == suggestionUnknown || v.Status == suggestionSending
		},
		sameReplyOperation)
}

func actualReply(a *InboxSuggestionAttempt) *InboxSuggestion {
	if a == nil || a.Proposal == nil {
		return nil
	}
	actual := *a.Proposal
	actual.Text = a.Text
	if a.MentionsSet || len(a.Mentions) > 0 {
		actual.Mentions = slices.Clone(a.Mentions)
	} else {
		actual.Mentions = activeReplyMentions(a.Text, a.Proposal.Mentions)
	}
	return &actual
}

func sameReplyOperation(a, b *InboxSuggestionAttempt) bool {
	return a != nil && b != nil && a.ClientID != "" && a.ClientID == b.ClientID && a.Target == b.Target && sameReplySuggestion(actualReply(a), actualReply(b))
}

func uncertainReplyOperation(it *InboxItem, g *InboxSuggestion, text string, ignoreDraftingProvenance bool) *InboxSuggestionAttempt {
	if g == nil {
		return nil
	}
	actual := *g
	actual.Text = text
	actual.Mentions = activeReplyMentions(text, g.Mentions)
	target := suggestionReplyTarget(it)
	for _, a := range it.SuggestionAttempts {
		if a != nil && (a.Status == suggestionUnknown || a.Status == suggestionSending) && a.Target == target && sameReplySuggestionMode(actualReply(a), &actual, ignoreDraftingProvenance) {
			return a
		}
	}
	return nil
}

// A newer card is not a new delivery intent for the exact same still-uncertain action. Project that operation's
// receipt onto its version, keeping its send identity and outcome time without inventing another active sender.
func inheritReplyUncertainty(it *InboxItem, g *InboxSuggestion, text string) *InboxSuggestionAttempt {
	proof := uncertainReplyOperation(it, g, text, false)
	if proof == nil {
		return nil
	}
	a := suggestionAttempt(it, g.Version)
	if a == nil {
		a = &InboxSuggestionAttempt{Version: g.Version, Text: text, Mentions: activeReplyMentions(text, g.Mentions), MentionsSet: true, ClientID: proof.ClientID, Proposal: copySuggestion(g), Conversation: g.Conversation, Target: proof.Target}
		keepSuggestionAttempt(it, a)
	}
	a.Status, a.Retryable, a.Code, a.At, a.active = suggestionUnknown, false, assistantwire.CodeAssistantInDoubt, proof.At, false
	a.RetryAfter = 0
	hideReplyDraft(it)
	return a
}

func hideReplyDraft(it *InboxItem) {
	if it.Agent != nil {
		it.Agent.Draft, it.Agent.Note, it.Agent.Changes = "", "", nil
		if it.Agent.State == AgentDrafted {
			it.Agent.State = AgentSkipped
		}
	}
}

// Settle only display receipts for this exact send. They may belong to a newer card, whose suggestion/handling
// effects remain independently fenced. Local rejection of an older version before sending is still known-none
// for a current equivalent card: it may retry the frozen action and ID rather than remain permanently uncertain.
func (b *inboxBook) settleReplyAliases(it *InboxItem, a *InboxSuggestionAttempt) {
	for _, related := range it.SuggestionAttempts {
		if related == nil || related == a || related.active || !sameReplyOperation(a, related) {
			continue
		}
		related.Status, related.Retryable, related.Code, related.RetryAfter, related.At = a.Status, a.Retryable, a.Code, a.RetryAfter, a.At
		if a.Status == suggestionFailed && a.Code == "suggestion_stale" && b.currentReplyAttempt(it, related) {
			related.Code, related.Retryable = assistantwire.CodeInboxSendFailed, true
		}
	}
}

func copySuggestion(g *InboxSuggestion) *InboxSuggestion {
	if g == nil {
		return nil
	}
	raw, _ := json.Marshal(g)
	var out InboxSuggestion
	_ = json.Unmarshal(raw, &out)
	return &out
}

func sameReplySuggestion(a, b *InboxSuggestion) bool {
	return sameReplySuggestionMode(a, b, false)
}

func sameReplySuggestionMode(a, b *InboxSuggestion, ignoreDraftingProvenance bool) bool {
	if a == nil || b == nil || a.Kind != SuggestReply || b.Kind != SuggestReply || a.Handback || b.Handback {
		return false
	}
	x, y := *a, *b
	// Notes only explain the card; due dates, directories and machines do not execute on a reply. Changing one
	// cannot turn the same actual uncertain send into a new version with another send identity.
	x.Note, y.Note, x.Due, y.Due, x.Cwd, y.Cwd, x.MachineID, y.MachineID = "", "", "", "", "", "", "", ""
	if ignoreDraftingProvenance {
		// Only an on-demand draft may project an earlier uncertain physical send onto its own card. Ordinary new
		// suggestions keep Conversation and Owner as distinct explicit intents and must never inherit that outcome.
		x.Conversation, y.Conversation, x.Owner, y.Owner = nil, nil, nil, nil
	}
	// Classification snapshots authorize a card; they do not identify the physical reply. A policy revision must not
	// turn the same recipient, text and send ID into a new operation after an uncertain outcome.
	x.ReplyCategory, y.ReplyCategory, x.ReplyMode, y.ReplyMode = "", "", "", ""
	x.ReplyClassifiedOf, y.ReplyClassifiedOf, x.ReplyPolicyRev, y.ReplyPolicyRev = "", "", "", ""
	x.ReplyReviewed, y.ReplyReviewed = false, false
	x.ReplyInstruction, y.ReplyInstruction = "", ""
	x.ReplyPublicationFailed, y.ReplyPublicationFailed = false, false
	x.OnDemand, y.OnDemand = false, false
	x.ReplyPublicationPending, y.ReplyPublicationPending = false, false
	if !slices.Equal(x.Changes, y.Changes) || !slices.Equal(x.Mentions, y.Mentions) {
		return false
	}
	x.Changes, y.Changes = nil, nil
	x.Mentions, y.Mentions = nil, nil
	x.Links, y.Links = nil, nil
	x.ReplyPolicy, y.ReplyPolicy = nil, nil
	x.LintReport, y.LintReport, x.TelemetryLintReport, y.TelemetryLintReport, x.ComposeAnnotated, y.ComposeAnnotated = nil, nil, nil, nil, false, false
	x.Version, y.Version, x.At, y.At, x.ToneCard, x.DraftSeq, y.DraftSeq, x.DraftSeqKnown, y.DraftSeqKnown = 0, 0, time.Time{}, time.Time{}, y.ToneCard, 0, 0, false, false // the card and watermark are no part of the reply
	return reflect.DeepEqual(x, y)
}

// Metadata rollback must not replace an unchanged active reservation with a decoded pointer: the in-flight
// sender still holds that pointer, and the process-local active bit is deliberately absent from stored JSON.
func restoreSuggestionAttempts(previous, current []*InboxSuggestionAttempt) []*InboxSuggestionAttempt {
	return inboxreconcile.RestoreMatchingEntries(previous, current, func(v *InboxSuggestionAttempt) bool { return v == nil },
		func(old, live *InboxSuggestionAttempt) bool {
			x, y := *old, *live
			x.active, y.active, x.approvedPayloadHash, y.approvedPayloadHash = false, false, "", ""
			x.approvedTransportHash, y.approvedTransportHash, x.draftPayloadHash, y.draftPayloadHash = "", "", "", ""
			x.unresolvedEntityCount, y.unresolvedEntityCount, x.hasFrozenTransport, y.hasFrozenTransport = 0, 0, false, false
			x.frozenSendText, y.frozenSendText, x.frozenAuditText, y.frozenAuditText = "", "", "", ""
			x.frozenWireMentions, y.frozenWireMentions, x.frozenRendererVersion, y.frozenRendererVersion = nil, nil, "", ""
			return reflect.DeepEqual(x, y)
		})
}

func sameReplyAuthorization(a, b *InboxSuggestion) bool {
	return a != nil && b != nil && a.ReplyCategory == b.ReplyCategory && a.ReplyMode == b.ReplyMode &&
		a.ReplyClassifiedOf == b.ReplyClassifiedOf && a.ReplyPolicyRev == b.ReplyPolicyRev && a.ReplyReviewed == b.ReplyReviewed &&
		a.ReplyInstruction == b.ReplyInstruction && a.ReplyPublicationFailed == b.ReplyPublicationFailed &&
		a.OnDemand == b.OnDemand && a.ReplyPublicationPending == b.ReplyPublicationPending &&
		sameReplyPolicyBinding(a.ReplyPolicy, b.ReplyPolicy)
}

func sameReplyCard(a, b *InboxSuggestion) bool {
	return sameReplySuggestion(a, b) && sameReplyAuthorization(a, b)
}

func samePendingReply(it *InboxItem, proposed *InboxSuggestion) bool {
	current := currentSuggestion(it)
	if current != nil {
		if a := suggestionAttempt(it, current.Version); a != nil && a.Proposal != nil {
			actual := *a.Proposal
			actual.Text = a.Text
			if !sameReplySuggestion(&actual, proposed) {
				return false
			}
			// An uncertain physical operation keeps its card and send identity even across reclassification. A known-none
			// failed attempt, like a card never attempted, may be replaced by a freshly authorized snapshot.
			if a.Status == suggestionUnknown || a.Status == suggestionSending {
				return true
			}
			return sameReplyAuthorization(&actual, proposed)
		}
	}
	return sameReplyCard(current, proposed)
}

// A reply's recipient and source position must not change while a confirmation is saved or sent. This does not
// depend on title/triage/read state, which may change without changing what the reply answers.
func suggestionReplyTarget(it *InboxItem) string {
	thread, replyTo, threadKind, canReply := migratedThread(it), "", "", false
	if it.Lark != nil {
		replyTo, threadKind = it.Lark.ReplyTo, it.Lark.ThreadKind
	}
	if it.Connector != nil {
		thread, replyTo, canReply = it.Connector.Thread, it.Connector.ReplyTo, it.Connector.CanReply
	}
	var doc *DocReply
	var docURL, docLink, docType string
	if it.Doc != nil {
		docURL, docLink, docType = it.Doc.URL, it.Doc.Link, it.Doc.Type
		if it.Doc.Reply != nil {
			r := *it.Doc.Reply
			r.Label = ""
			doc = &r
		}
	}
	if it.Moment != nil {
		replyTo = it.Moment.ReplyTo
	}
	return inboxreconcile.ComputeReplyTargetHash(it.Source, it.Account, it.Kind, it.Last, thread, replyTo, threadKind, canReply, mailTargetOf(it.Mail), doc, docURL, docLink, docType)
}

func replySuggestionTargetChanged(it *InboxItem, g *InboxSuggestion) bool {
	return g.Kind == SuggestReply && g.SourceOf != "" && g.SourceOf != suggestionReplyTarget(it)
}

// failedAttemptErr is the error a confirmation answers with for a reply attempt that failed with code and cannot be
// tried again (retryAfter: the seconds a rate limit asked for, 0 for none).
func failedAttemptErr(code string, retryAfter int) error {
	switch code {
	case "mail_reply_target_changed":
		return errMailReplyTargetChanged
	case "suggestion_stale":
		return errSuggestionStale
	case assistantwire.CodeInboxReplyPolicyBlocked:
		return errReplyPolicyBlocked
	case assistantwire.CodeInboxCannotReply:
		return errCannotReply
	}
	var data json.RawMessage
	if retryAfter > 0 {
		data, _ = json.Marshal(map[string]int{"retry_after": retryAfter})
	}
	return &rpc.Error{Code: code, Message: i18n.T("", "inbox-errors.send_failed"), Data: data}
}

func replyTargetConflict(it *InboxItem, g *InboxSuggestion) error {
	if it.Mail != nil || g.MailTarget != nil {
		return errMailReplyTargetChanged
	}
	return errReplyTargetChanged
}

func (b *inboxBook) currentReplyAttempt(it *InboxItem, a *InboxSuggestionAttempt) bool {
	return b.replyAttemptConflict(it, a) == nil
}

// replyAttemptConflict checks proposal identity before its target so a replacement still reports a stale version.
func (b *inboxBook) replyAttemptConflict(it *InboxItem, a *InboxSuggestionAttempt) error {
	if a.Proposal != nil && a.Proposal.Conversation == nil && a.Proposal.Owner != nil &&
		(it.Agent == nil || it.Agent.MachineID != a.Proposal.Owner.MachineID || it.Agent.SessionID != a.Proposal.Owner.SessionID) {
		return errSuggestionStale
	}
	if b.items[it.ID] != it || !it.open() || suggestionAttempt(it, a.Version) != a ||
		it.Suggestion == nil || it.Suggestion.Version != a.Version || !sameReplySuggestion(it.Suggestion, a.Proposal) {
		return errSuggestionStale
	}
	if suggestionReplyTarget(it) == a.Target {
		return nil
	}
	if it.Mail == nil && it.Suggestion.MailTarget == nil {
		return errReplyTargetChanged
	}
	return errSuggestionStale
}

func unknownSuggestionReply() error {
	return &rpc.Error{Code: assistantwire.CodeAssistantInDoubt, Message: i18n.T("", "rpc-errors.in_doubt")}
}

func unrecordedSuggestionReply() error {
	return &rpc.Error{Code: assistantwire.CodeInboxSendUnrecorded, Message: i18n.T("", "inbox-errors.send_unrecorded")}
}

// persistReplyReservation must actually include this item and reservation in a successful store write. A nil
// failure map alone is not proof: saveInbox may skip an unloaded, forgotten or replaced item, or have no store.
func (s *Service) persistReplyReservation(ctx context.Context, it *InboxItem, a *InboxSuggestionAttempt) bool {
	if s.inboxDB() == nil || !s.inbox.loaded.Load() {
		return false
	}
	committed := false
	s.saveInboxPrepared(ctx, []*InboxItem{it}, nil, func(failed map[string]bool) {
		committed = !failed[it.ID] && s.inbox.items[it.ID] == it && suggestionAttempt(it, a.Version) == a && a.active && a.Status == suggestionSending
	})
	return committed
}

// suggestionReplyOnly marks a confirmed reply's shared send path: the attempt-fenced completion below, rather
// than the direct /reply helper, commits its local effects. This marker is internal, never supplied by a client.
type suggestionReplyOnly struct{}

// suggestionReplyPolicyBeforeSend carries the exact authorization under which this durable attempt was reserved.
// It is internal context only: the per-item send mutex may wait while the live manager configuration changes.
type suggestionReplyPolicyBeforeSend struct{}

func cloneReplyPolicyForSend(cfg *assistantwire.InboxReplyPolicyConfig) *assistantwire.InboxReplyPolicyConfig {
	return outboundvoice.CloneReplyPolicyConfig(cfg)
}

func inboxAttemptPayloadSummary(a *InboxSuggestionAttempt, selectedSender proto.SenderKey) (string, string, int) {
	var mailKey string
	var changes []DocChange
	if a.Proposal != nil {
		if a.Proposal.MailTarget != nil {
			mailKey = outboundvoice.FormatMailTargetKey(a.Proposal.MailTarget.UID, a.Proposal.MailTarget.Version)
		}
		changes = a.Proposal.Changes
	}
	var mentions []connectorwire.OutboundMention
	if mailKey == "" {
		mentions = inboxMentionsForPrepare(a.Text, a.Mentions)
	}
	prep := outboundvoice.PrepareInboxReplyEnvelope(a.Target, mailKey, string(selectedSender), a.Text, mentions, changes)
	return prep.DraftPayloadHash(), prep.DraftPayloadHash(), prep.UnresolvedEntityCount()
}

func inboxDispatchPayloadHash(it *InboxItem, selectedSender proto.SenderKey, text string, mentions []InboxMention, changes []DocChange) string {
	var mailKey string
	if mt := mailTargetOf(it.Mail); mt != nil {
		mailKey = outboundvoice.FormatMailTargetKey(mt.UID, mt.Version)
	}
	var hashMentions []connectorwire.OutboundMention
	if mailKey == "" {
		hashMentions = inboxMentionsForPrepare(text, mentions)
	}
	return outboundvoice.ComputeInboxReplyPayloadHash(suggestionReplyTarget(it), mailKey, string(selectedSender), text, hashMentions, changes)
}

func suggestionSendOnly(ctx context.Context) bool {
	_, only := ctx.Value(suggestionReplyOnly{}).(*InboxSuggestionAttempt)
	return only
}

func (b *inboxBook) recheckConfirmReplyLocked(it *InboxItem, expectedID string, expectedVersion int, expectedTarget, text string, forbidChanges bool) (*InboxSuggestion, *InboxSuggestionAttempt, InboxItem, bool, error) {
	if b.items[expectedID] != it {
		return nil, nil, InboxItem{}, false, errNoInboxItem
	}
	if !it.open() {
		return nil, nil, InboxItem{}, false, errInboxItemDone
	}
	g := currentSuggestion(it)
	if g == nil || g.Version != expectedVersion || g.Kind != SuggestReply || g.Handback || (forbidChanges && len(g.Changes) > 0) {
		return nil, nil, it.listed(), false, errSuggestionStale
	}
	a := suggestionAttempt(it, expectedVersion)
	if a != nil {
		if a.Status == suggestionSending || a.Status == suggestionUnknown {
			return g, a, it.listed(), false, unknownSuggestionReply()
		}
		if a.Status == suggestionSent || text != a.Text {
			return g, a, it.listed(), false, errSuggestionStale
		}
		if a.Status != suggestionFailed || !a.Retryable {
			return g, a, it.listed(), false, failedAttemptErr(a.Code, a.RetryAfter)
		}
	}
	if suggestionReplyTarget(it) != expectedTarget {
		return g, a, it.listed(), true, replyTargetConflict(it, g)
	}
	return g, a, InboxItem{}, false, nil
}

// confirmSuggestionReplyLocked starts with inbox.mu held and returns without it. Known-none retryable failures
// retain one current action; uncertain sends remain visible but cannot be reissued with a new caller UUID.
func (s *Service) confirmSuggestionReplyLocked(ctx context.Context, it *InboxItem, g *InboxSuggestion, in suggestionReq,
	policyInput any, policy replyPolicySpec, preVeto *InboxReplyPolicySnapshot, preVetoErr error) (InboxItem, error) {
	b := &s.inbox
	var replyPolicy *assistantwire.InboxReplyPolicyConfig
	switch value := policyInput.(type) {
	case *assistantwire.InboxReplyPolicyConfig:
		replyPolicy = value
	case assistantwire.InboxReplyPolicyConfig:
		replyPolicy = &value
	}
	if g.ReplyPublicationFailed || g.ReplyPublicationPending {
		out := it.listed()
		b.mu.Unlock()
		return out, errInboxNotPersisted
	}
	// Let the dedicated target check below report a changed recipient after unresolved durable outcomes take precedence.
	targetChanged := replySuggestionTargetChanged(it, g)
	if !targetChanged {
		if err := replyPolicySendGate(it, g, replyPolicy); err != nil {
			out := it.listed()
			b.mu.Unlock()
			return out, err
		}
	}
	a := suggestionAttempt(it, g.Version)
	if in.Changes != nil {
		selected := slices.Clone(*in.Changes)
		if a != nil {
			var frozen []DocChange
			if a.Proposal != nil {
				frozen = a.Proposal.Changes
			}
			if !slices.Equal(selected, frozen) {
				// The first confirmation's explicit selection is part of the physical action. A retry cannot add back a
				// deselected move (or drop one that may already have executed) under the same durable attempt.
				out := it.listed()
				b.mu.Unlock()
				return out, errSuggestionStale
			}
		} else {
			// Freeze what the old client actually selected into both the current card and its first attempt. In particular,
			// an omitted /reply changes array is an explicit empty selection, not permission to execute the stored moves.
			g.Changes = selected
		}
	}
	if a != nil && (a.Status == suggestionSending || a.Status == suggestionUnknown) {
		out := it.listed()
		b.mu.Unlock()
		return out, unknownSuggestionReply()
	}
	if targetChanged {
		targetErr := replyTargetConflict(it, g)
		out := it.listed()
		// A retained sent receipt takes precedence over the target of its old draft.
		if targetErr == errReplyTargetChanged && a != nil && a.Status == suggestionSent {
			b.mu.Unlock()
			return out, errSuggestionStale
		}
		b.mu.Unlock()
		if a != nil {
			return s.finishSuggestionReply(ctx, it, a, targetErr)
		}
		return out, targetErr
	}
	if it.Suggestion == nil {
		it.Suggestion = copySuggestion(g)
		it.SuggestSeq = max(it.SuggestSeq, g.Version)
		g = it.Suggestion
	}
	if a == nil {
		// A pre-upgrade suggestion has no private action binding yet. Freeze the trusted current author/source
		// at its first confirmation so it cannot later evade historical guards merely by gaining those fields.
		if g.Owner == nil {
			if g.Conversation != nil {
				owner := *g.Conversation
				g.Owner = &owner
			} else if it.Agent != nil {
				g.Owner = &SessionRef{MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
			}
		}
		if g.SourceOf == "" {
			g.SourceOf = suggestionReplyTarget(it)
		}
	}
	text := g.Text
	if a != nil {
		text = a.Text
	}
	if in.Text != nil {
		proposed := strings.TrimSpace(*in.Text)
		if proposed != "" || in.Changes != nil {
			text = proposed
			if a != nil && text != a.Text {
				out := it.listed()
				b.mu.Unlock()
				return out, errSuggestionStale
			}
		}
	}
	if inherited := inheritReplyUncertainty(it, g, text); inherited != nil {
		b.touched(it.ID)
		b.mu.Unlock()
		// The older proof was already persisted before its send. If this projection cannot be saved, loading
		// and checking that proof still refuses a fresh-ID retry; no new outward action occurs here.
		s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
		b.mu.Lock()
		out := InboxItem{}
		if live := b.items[it.ID]; live != nil {
			out = live.listed()
		}
		b.mu.Unlock()
		return out, unknownSuggestionReply()
	}
	if a != nil {
		if !b.currentReplyAttempt(it, a) {
			out := it.listed()
			b.mu.Unlock()
			return out, errSuggestionStale
		}
		if a.Status != suggestionFailed || !a.Retryable {
			out := it.listed()
			status, code, retryAfter := a.Status, a.Code, a.RetryAfter
			b.mu.Unlock()
			if status == suggestionSent {
				return out, errSuggestionStale
			}
			if status == suggestionFailed {
				return out, failedAttemptErr(code, retryAfter)
			}
			return out, unknownSuggestionReply()
		}
	}
	var policySnap *InboxReplyPolicySnapshot
	if policy.appliesToItem(it) {
		// Gate 3a: verify the suggestion's reply-policy snapshot is present, fresh for the live content version
		// and policy revision, and still resolves to owner_draft.
		if err := verifyReplyPolicySuggestionLocked(it, g, a, policy); err != nil {
			var snap *InboxReplyPolicySnapshot
			if g.ReplyPolicy != nil {
				snap = cloneReplyPolicySnapshot(g.ReplyPolicy)
			}
			return s.rejectReplyPolicySendLocked(ctx, it, g, a, in.ClientID, text, snap, replyPolicyContentVersion(it), policy.revision)
		}
		// Gate 3b: final-text veto. Classify the actual text to be sent (original or edited) outside the lock.
		itemData := snapshotItemForReplyPolicyLocked(it)
		expectedVersion := g.Version
		expectedTarget := suggestionReplyTarget(it)
		b.mu.Unlock()
		finalSnap := preVeto
		vetoErr := preVetoErr
		if finalSnap == nil && vetoErr == nil {
			finalSnap, vetoErr = s.gateReplyPolicySend(ctx, policy, itemData, text)
		}
		freshCfg, freshErr := s.inboxConfigFresh(ctx)
		livePolicy := compileReplyPolicy(freshCfg.ReplyPolicy)
		b.mu.Lock()
		if b.items[itemData.id] != it {
			b.mu.Unlock()
			return InboxItem{}, errNoInboxItem
		}
		if !it.open() {
			b.mu.Unlock()
			return InboxItem{}, errInboxItemDone
		}
		if inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility) {
			out := it.listed()
			b.mu.Unlock()
			return out, errCannotReply
		}
		var out InboxItem
		var targetChanged bool
		var recheckErr error
		if g, a, out, targetChanged, recheckErr = b.recheckConfirmReplyLocked(it, itemData.id, expectedVersion, expectedTarget, text, false); recheckErr != nil {
			b.mu.Unlock()
			if targetChanged && a != nil {
				return s.finishSuggestionReply(ctx, it, a, recheckErr)
			}
			return out, recheckErr
		}
		rev := policy.revision
		if livePolicy.enabled {
			rev = livePolicy.revision
		}
		if freshErr != nil {
			return s.failReplyPolicyConfigReadLocked(ctx, it, g, a, in.ClientID, text, finalSnap, replyPolicyContentVersion(it), rev)
		}
		if vetoErr != nil || !livePolicy.enabled || livePolicy.revision != policy.revision ||
			replyPolicyContentVersion(it) != itemData.contentVersion ||
			verifyReplyPolicySuggestionLocked(it, g, a, livePolicy) != nil ||
			livePolicy.allowsOwnerDraft(finalSnap, itemData.contentVersion) != nil {
			return s.rejectReplyPolicySendLocked(ctx, it, g, a, in.ClientID, text, finalSnap, replyPolicyContentVersion(it), rev)
		}
		policySnap = finalSnap
	}
	var (
		resolvedSender        *assistantwire.InboxOutboundOption
		resolvedSpec          inboxOutboundSpec
		resolvedTransportHash string
		resolvedSendText      string
		resolvedAuditText     string
		resolvedWireMentions  []connectorwire.OutboundMention
		selectedAlreadySaved  bool
	)
	if in.SelectedSender != "" {
		if len(g.Changes) > 0 || it.Mail != nil || g.MailTarget != nil {
			out := it.listed()
			b.mu.Unlock()
			return out, errInboxInvalidSender
		}
		spec, eligible := extractInboxOutboundSpec(it)
		if !eligible {
			out := it.listed()
			b.mu.Unlock()
			return out, errInboxInvalidSender
		}
		expectedID := it.ID
		expectedVersion := g.Version
		expectedTarget := suggestionReplyTarget(it)
		activeMentions := activeReplyMentions(text, g.Mentions)
		if a != nil && (a.MentionsSet || len(a.Mentions) > 0) {
			activeMentions = slices.Clone(a.Mentions)
		}
		candClientID := ""
		if a != nil {
			candClientID = a.ClientID
		} else {
			candClientID = strings.ToLower(strings.TrimSpace(in.ClientID))
			if !validClientID(candClientID) {
				candClientID = namedClientID(fmt.Sprintf("suggestion\n%s\n%d", it.ID, g.Version))
			}
		}
		candSendID := replySendID(it.ID, text, candClientID, nil, activeMentions...)
		b.mu.Unlock()
		prevState, stateErr := s.userDirectSendState(ctx, candSendID)
		if stateErr != nil {
			b.mu.Lock()
			var out InboxItem
			if live := b.items[expectedID]; live != nil {
				out = live.listed()
			}
			b.mu.Unlock()
			return out, unrecordedSuggestionReply()
		}
		if prevState != "" && prevState != db.SendStateDelivered {
			b.mu.Lock()
			var out InboxItem
			if live := b.items[expectedID]; live != nil {
				out = live.listed()
			}
			b.mu.Unlock()
			return out, unknownSuggestionReply()
		}
		var chosen assistantwire.InboxOutboundOption
		var chosenSendText, chosenAuditText string
		var chosenWireMentions []connectorwire.OutboundMention
		if prevState == db.SendStateDelivered {
			selectedAlreadySaved = true
		} else {
			var resolveErr error
			chosen, resolveErr = s.resolveSelectedInboxSender(ctx, spec, text, activeMentions, in.SelectedSender)
			if resolveErr != nil {
				b.mu.Lock()
				var out InboxItem
				if live := b.items[expectedID]; live != nil {
					out = live.listed()
				}
				b.mu.Unlock()
				return out, resolveErr
			}
			var payloadErr error
			chosenSendText, chosenAuditText, chosenWireMentions, payloadErr = prepareInboxOutboundPayload(text, activeMentions, chosen.Connector)
			if payloadErr != nil {
				b.mu.Lock()
				var out InboxItem
				if live := b.items[expectedID]; live != nil {
					out = live.listed()
				}
				b.mu.Unlock()
				return out, errInboxInvalidSender
			}
		}
		b.mu.Lock()
		var out InboxItem
		var targetChanged bool
		var recheckErr error
		if g, a, out, targetChanged, recheckErr = b.recheckConfirmReplyLocked(it, expectedID, expectedVersion, expectedTarget, text, true); recheckErr != nil {
			if targetChanged && (it.Mail != nil || g.MailTarget != nil) {
				recheckErr = errSuggestionStale
			}
			b.mu.Unlock()
			return out, recheckErr
		}
		if liveSpec, liveOK := extractInboxOutboundSpec(it); !liveOK || liveSpec != spec {
			out := it.listed()
			b.mu.Unlock()
			return out, errSuggestionStale
		}
		if inherited := inheritReplyUncertainty(it, g, text); inherited != nil {
			b.touched(it.ID)
			b.mu.Unlock()
			s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
			b.mu.Lock()
			out := InboxItem{}
			if live := b.items[it.ID]; live != nil {
				out = live.listed()
			}
			b.mu.Unlock()
			return out, unknownSuggestionReply()
		}
		if !selectedAlreadySaved {
			resolvedSender = &chosen
			resolvedSpec = spec
			dispatchTarget := cmp.Or(chosen.DispatchTarget, spec.target)
			sendReplyTo := spec.replyTo
			if chosen.Connector != spec.channel {
				sendReplyTo = ""
			}
			resolvedSendText, resolvedAuditText, resolvedWireMentions = chosenSendText, chosenAuditText, slices.Clone(chosenWireMentions)
			resolvedTransportHash = outboundvoice.ComputeInboxTransportPayloadHash(chosen.Connector, chosen.OptionKey, spec.channel, dispatchTarget, chosen.ResolvedTarget, sendReplyTo, spec.replyInThread, chosenSendText, chosenWireMentions, visiblewrite.RendererVersionV1)
		}
	}
	if it.Mail == nil && g.MailTarget == nil && len(g.Changes) == 0 && !selectedAlreadySaved {
		userEdited := text != g.Text || g.ReplyInstruction != "" || it.ReplyInstruction != nil || (a != nil && a.Text != "" && a.Text != g.Text)
		if !userEdited && replaceableReplyDraft(it, g) {
			if tk := inboxItemTargetKey(it); tk.Valid() {
				expectedID, expectedVersion, expectedTarget := it.ID, g.Version, suggestionReplyTarget(it)
				draftSeq, draftSeqKnown := g.DraftSeq, g.DraftSeqKnown
				b.mu.Unlock()
				facts, peers := s.approvalDurable().QueryConfirmSendFacts(ctx, tk, draftSeq)
				b.mu.Lock()
				var out InboxItem
				var targetChanged bool
				var recheckErr error
				if g, a, out, targetChanged, recheckErr = b.recheckConfirmReplyLocked(it, expectedID, expectedVersion, expectedTarget, text, resolvedSender != nil); recheckErr != nil {
					b.mu.Unlock()
					if targetChanged && a != nil {
						return s.finishSuggestionReply(ctx, it, a, recheckErr)
					}
					return out, recheckErr
				}
				if resolvedSender != nil {
					if liveSpec, liveOK := extractInboxOutboundSpec(it); !liveOK || liveSpec != resolvedSpec {
						out := it.listed()
						b.mu.Unlock()
						return out, errSuggestionStale
					}
				}
				if inherited := inheritReplyUncertainty(it, g, text); inherited != nil {
					b.touched(it.ID)
					b.mu.Unlock()
					s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
					b.mu.Lock()
					var out InboxItem
					if live := b.items[it.ID]; live != nil {
						out = live.listed()
					}
					b.mu.Unlock()
					return out, unknownSuggestionReply()
				}
				if g.DraftSeq != draftSeq || g.DraftSeqKnown != draftSeqKnown {
					out := it.listed()
					b.mu.Unlock()
					return out, errSuggestionStale
				}
				recheckedUserEdited := text != g.Text || g.ReplyInstruction != "" || it.ReplyInstruction != nil || (a != nil && a.Text != "" && a.Text != g.Text)
				if len(facts) > 0 && !recheckedUserEdited && it.Mail == nil && g.MailTarget == nil && len(g.Changes) == 0 && replaceableReplyDraft(it, g) {
					if liveTK := inboxItemTargetKey(it); liveTK.Valid() && liveTK.ChatOnly() == tk.ChatOnly() {
						msgIDs := inboxItemMessageIDs(it)
						uniqueDM := liveTK.Kind() == connectorwire.TargetKindUserP2P && b.countOpenItemsMatchingPeersLocked(liveTK.Connector(), liveTK.AccountScope(), peers) == 1
						for _, fact := range facts {
							if ownSend(it, "") && fact.InboxItemID() == it.ID {
								continue
							}
							fv := supervisepure.NewSendFactView(fact.Delivered(), fact.Identity(), true, fact.TargetKind(), fact.SettledSeq(), fact.At(), fact.ReplyTo(), fact.InboxItemID(), fact.SuggestionVersion(), false)
							dec := inboxreconcile.EvaluateSendFactSettlement(fv, it.ID, it.open(), liveTK.Kind(), true, g.Kind, g.Version, replaceableReplyDraft(it, g), recheckedUserEdited, g.DraftSeq, g.DraftSeqKnown, g.At, it.Handling != nil && it.Handling.State == HandlingAgent, inboxItemWaitingOnOwner(it), it.UpdatedAt, it.ArrivedAt, it.Last, uniqueDM, msgIDs)
							if dec.ClearDraft() {
								w := beginWrite(it)
								b.applySendFactSettlementLocked(it, dec, time.Now().UTC())
								b.settle(w)
								b.mu.Unlock()
								s.saveWrites(context.WithoutCancel(ctx), []*inboxWrite{w}, "send fact confirm settlement")
								b.mu.Lock()
								var out InboxItem
								if live := b.items[expectedID]; live != nil {
									out = live.listed()
								}
								b.mu.Unlock()
								return out, errSuggestionStale
							}
						}
					}
				}
			}
		}
	}
	if a == nil {
		id := strings.ToLower(strings.TrimSpace(in.ClientID))
		if !validClientID(id) {
			id = namedClientID(fmt.Sprintf("suggestion\n%s\n%d", it.ID, g.Version))
		}
		a = &InboxSuggestionAttempt{Version: g.Version, Text: text, Mentions: activeReplyMentions(text, g.Mentions), MentionsSet: true, ClientID: id, Proposal: copySuggestion(g),
			Conversation: g.Conversation, Target: suggestionReplyTarget(it)}
		keepSuggestionAttempt(it, a)
	}
	if policySnap != nil {
		a.Category = policySnap.Category
		a.Route = policySnap.Route
		a.ContentVersion = policySnap.ContentVersion
		a.PolicyRevision = policySnap.PolicyRevision
		a.Reviewed = policySnap.Reviewed
	}
	mail := it.Mail != nil
	selKey := in.SelectedSender
	if selKey == "" {
		if existing := inboxSelectedSenderFromCtx(ctx); existing != nil {
			selKey = existing.key
		}
	}
	a.approvedPayloadHash, a.draftPayloadHash, a.unresolvedEntityCount = inboxAttemptPayloadSummary(a, selKey)
	a.approvedTransportHash = resolvedTransportHash
	if resolvedSender != nil {
		a.frozenSendText, a.frozenAuditText, a.frozenWireMentions, a.frozenRendererVersion, a.hasFrozenTransport = resolvedSendText, resolvedAuditText, resolvedWireMentions, visiblewrite.RendererVersionV1, true
	} else {
		a.frozenSendText, a.frozenAuditText, a.frozenWireMentions, a.frozenRendererVersion, a.hasFrozenTransport = "", "", nil, "", false
	}
	a.Status, a.Retryable, a.Code, a.RetryAfter, a.At, a.active = suggestionSending, false, "", 0, time.Now().UTC(), true
	hideReplyDraft(it)
	b.touched(it.ID)
	b.mu.Unlock()
	if !s.persistReplyReservation(ctx, it, a) {
		b.mu.Lock()
		a.Status, a.Retryable, a.Code, a.At, a.active = suggestionFailed, true, assistantwire.CodeInboxSendUnrecorded, time.Now().UTC(), false
		b.settleReplyAliases(it, a)
		if live := b.items[it.ID]; live != it {
			out := InboxItem{}
			if live != nil {
				out = live.listed()
			}
			b.mu.Unlock()
			if live == nil {
				return out, errNoInboxItem
			}
			return out, errSuggestionStale
		}
		out := it.listed()
		b.mu.Unlock()
		s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
		return out, unrecordedSuggestionReply()
	}
	// The save may have waited behind another write. Recheck the reservation, both reply-policy schemas and visibility
	// against one fresh configuration before any outward action; neither display-cache policy nor a pre-save snapshot is sufficient.
	freshCfg, configErr := s.inboxConfigFresh(ctx)
	if configErr != nil {
		return s.finishSuggestionReply(ctx, it, a, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "inbox configuration unavailable"})
	}
	livePolicy := compileReplyPolicy(freshCfg.ReplyPolicy)
	b.mu.Lock()
	conflict := b.replyAttemptConflict(it, a)
	current := conflict == nil && replyPolicySendGate(it, g, freshCfg.ReplyPolicy) == nil &&
		!inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility)
	policyErr := verifyReplyPolicySendAttemptLocked(it, a, livePolicy)
	b.mu.Unlock()
	if !current {
		if conflict == nil {
			conflict = errSuggestionStale
		}
		return s.finishSuggestionReply(ctx, it, a, conflict)
	}
	if policyErr != nil {
		return s.finishSuggestionReply(ctx, it, a, errReplyPolicyBlocked)
	}
	sendCtx := context.WithValue(ctx, suggestionReplyOnly{}, a)
	sendCtx = context.WithValue(sendCtx, suggestionReplyPolicyBeforeSend{}, cloneReplyPolicyForSend(freshCfg.ReplyPolicy))
	if resolvedSender != nil || selectedAlreadySaved {
		surface := inboxSurfaceSuggestion
		if a.Conversation != nil {
			surface = inboxSurfaceHandoff
		} else if existing := inboxSelectedSenderFromCtx(ctx); existing != nil && existing.surface != "" {
			surface = existing.surface
		}
		if resolvedSender != nil {
			sendCtx = withResolvedInboxSender(sendCtx, in.SelectedSender, surface, resolvedSpec, *resolvedSender)
		} else {
			sendCtx = withInboxSelectedSender(sendCtx, in.SelectedSender, surface)
		}
	}
	var err error
	if target := a.Proposal.MailTarget; target != nil {
		_, err = s.replyInboxCheckedDo(sendCtx, it.ID, a.Text, a.ClientID, false, false, &target.UID, &target.Version, a.Proposal.Changes...)
	} else if mail {
		err = errMailReplyTargetChanged
	} else {
		_, err = s.replyInboxDoMentions(sendCtx, it.ID, a.Text, a.ClientID, false, false, a.Mentions, a.Proposal.Changes...)
	}
	return s.finishSuggestionReply(ctx, it, a, err)
}

// rejectReplyPolicySendLocked records a non-retryable, known-none policy veto on the suggestion attempt with
// zero sender calls. Called with b.mu held; returns without it.
func (s *Service) rejectReplyPolicySendLocked(ctx context.Context, it *InboxItem, g *InboxSuggestion, a *InboxSuggestionAttempt,
	clientID, text string, snap *InboxReplyPolicySnapshot, contentVersion, policyRevision string) (InboxItem, error) {
	out := s.recordReplyPolicySendFailureLocked(ctx, it, g, a, clientID, text, snap, contentVersion, policyRevision,
		assistantwire.CodeInboxReplyPolicyBlocked, false, "assistant-inbox.reply_policy_blocked")
	return out, errReplyPolicyBlocked
}

// failReplyPolicyConfigReadLocked records a retryable known-none failure when authorization could not be refreshed.
// No reservation or sender call exists yet, so this is distinct from a definitive policy veto.
func (s *Service) failReplyPolicyConfigReadLocked(ctx context.Context, it *InboxItem, g *InboxSuggestion, a *InboxSuggestionAttempt,
	clientID, text string, snap *InboxReplyPolicySnapshot, contentVersion, policyRevision string) (InboxItem, error) {
	out := s.recordReplyPolicySendFailureLocked(ctx, it, g, a, clientID, text, snap, contentVersion, policyRevision,
		assistantwire.CodeInboxSendFailed, true, "assistant-inbox_chain.failed_send")
	return out, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
}

// recordReplyPolicySendFailureLocked persists the common known-none attempt and proposal state for policy and config failures.
func (s *Service) recordReplyPolicySendFailureLocked(ctx context.Context, it *InboxItem, g *InboxSuggestion, a *InboxSuggestionAttempt,
	clientID, text string, snap *InboxReplyPolicySnapshot, contentVersion, policyRevision, code string, retryable bool, reasonKey string) InboxItem {
	b := &s.inbox
	now := time.Now().UTC()
	if a == nil {
		id := strings.ToLower(strings.TrimSpace(clientID))
		if !validClientID(id) {
			id = namedClientID(fmt.Sprintf("suggestion\n%s\n%d", it.ID, g.Version))
		}
		a = &InboxSuggestionAttempt{
			Version:      g.Version,
			Text:         text,
			Mentions:     activeReplyMentions(text, g.Mentions),
			MentionsSet:  true,
			ClientID:     id,
			Proposal:     copySuggestion(g),
			Conversation: g.Conversation,
			Target:       suggestionReplyTarget(it),
		}
		keepSuggestionAttempt(it, a)
	}
	if snap != nil {
		a.Category = snap.Category
		a.Route = snap.Route
	} else {
		a.Category = ""
		a.Route = ""
	}
	a.ContentVersion = contentVersion
	a.PolicyRevision = policyRevision
	a.Reviewed = snap != nil && snap.Reviewed
	a.Status, a.Retryable, a.Code, a.RetryAfter, a.At, a.active = suggestionFailed, retryable, code, 0, now, false
	hideReplyDraft(it)
	b.settleReplyAliases(it, a)
	reason := i18n.T(b.userLang(), reasonKey)
	if a.Conversation == nil {
		if it.Agent != nil {
			it.Agent.Wake = false
		}
		b.dropInboxWakes(it)
		b.setHandling(it, HandlingFailed, reason, now)
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(b.userLang(), "assistant-inbox_chain.failed"), Detail: reason})
	b.touched(it.ID)
	out := it.listed()
	b.mu.Unlock()
	s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
	return out
}

func (s *Service) finishSuggestionReply(ctx context.Context, it *InboxItem, a *InboxSuggestionAttempt, err error) (InboxItem, error) {
	b := &s.inbox
	now := time.Now().UTC()
	loc := s.location(ctx)
	b.mu.Lock()
	current := b.currentReplyAttempt(it, a)
	if !current {
		// A newer version can be an exact receipt of this same user-confirmed operation, not foreign work.
		// Its own proposal snapshot, live owner and source must still match before applying success policy.
		for _, related := range it.SuggestionAttempts {
			if related != a && sameReplyOperation(a, related) && b.currentReplyAttempt(it, related) {
				current = true
				break
			}
		}
	}
	a.active, a.At, a.Retryable, a.Code, a.RetryAfter = false, now, false, "", 0
	outcome := inboxsend.FinishOutcome(err, inboxsend.NewOutcomeSentinels(
		errSuggestionStale, errReplyTargetChanged, errMailReplyTargetChanged, errReplyPolicyBlocked,
		errCannotReply, errInboxInvalidSender, errInboxSenderChanged, outboundvoice.ErrApprovedTextMismatch),
		func(code string) (inboxsend.Failure, bool) { f, ok := inboxSendFailures[code]; return f, ok })
	a.Status, a.Code, a.Retryable = outcome.Status(), outcome.Code(), outcome.Retryable()
	// Retry-After is only decoded for a coded RPC failure, exactly as the table branch did.
	if outcome.Status() == inboxsend.AttemptFailed {
		var re *rpc.Error
		if errors.As(err, &re) {
			if _, coded := inboxSendFailures[re.Code]; coded {
				var data struct {
					RetryAfter int `json:"retry_after"`
				}
				if json.Unmarshal(re.Data, &data) == nil && data.RetryAfter > 0 {
					a.RetryAfter = data.RetryAfter
				}
			}
		}
	}
	if outcome.Status() == inboxsend.AttemptUnknown {
		// An in-doubt/unclassified send is reported as the typed assistant_in_doubt error.
		err = unknownSuggestionReply()
	}
	// These records describe the same physical send, not fresh attempts. A known canonical outcome may settle
	// their display receipts, while the normal current-version fence below still protects newer local work.
	b.settleReplyAliases(it, a)
	var note *inboxNote
	tellProcessing := false
	if current {
		if err != nil {
			if a.Conversation == nil {
				if it.Agent != nil {
					it.Agent.Wake = false
				}
				b.dropInboxWakes(it)
				reason := i18n.T(b.userLang(), "assistant-inbox_chain.failed_send")
				b.setHandling(it, HandlingFailed, reason, now)
				b.chainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(b.userLang(), "assistant-inbox_chain.failed"), Detail: reason})
			} else {
				b.chainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(b.userLang(), "assistant-inbox_chain.failed"), Detail: i18n.T(b.userLang(), "assistant-inbox_chain.failed_send")})
			}
		} else {
			resetInboxFollowChecks(it)
			it.Suggestion = nil
			it.ReplyInstruction = nil
			b.chainAdd(it, confirmedEntry(b.userLang(), a.Text, a.Text != a.Proposal.Text, now))
			b.noteSent(it, now)
			if a.Conversation == nil {
				if it.Agent == nil {
					it.Agent = &InboxAgent{State: AgentSkipped}
				}
				it.Agent.SentOf = it.Last
				b.waitForOtherSide(it, defaultInboxFollow(now), ViaUser, now, loc, false)
				b.tell(it, inboxNote{Name: prompts.NoteSent, Text: a.Text, Edited: a.Text != a.Proposal.Text}, false, now)
				tellProcessing = true
			} else {
				it.done(now, "replied")
				tellProcessing = b.closeHandling(it, "replied", now)
				note = &inboxNote{Name: prompts.NoteSent, Text: a.Text, Edited: a.Text != a.Proposal.Text}
			}
		}
	}
	if b.items[it.ID] == it {
		b.touched(it.ID)
	}
	out := InboxItem{}
	if live := b.items[it.ID]; live != nil {
		out = live.listed()
	}
	committedMark := b.mark[it.ID]
	b.mu.Unlock()
	// A completed send is never rolled back if this write fails. Its persisted reservation still carries the
	// original identity and becomes unknown after reload, rather than permitting a second fresh-ID send.
	s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
	b.mu.Lock()
	still := b.items[it.ID] == it && b.mark[it.ID] == committedMark
	if live := b.items[it.ID]; live != nil {
		out = live.listed()
	}
	b.mu.Unlock()
	if current && still && err == nil {
		s.markCardsSent(ctx, it.ID, now, a.Text, true)
		if note != nil {
			s.tellHandoff(ctx, it.ID, clip(oneLine(it.Title), 80), *a.Conversation, *note)
		}
		if tellProcessing {
			s.tellSoon(ctx, it)
		}
		settleInboxSpawnedTodos(ctx, s, it.ID, inboxcontext.TriggerReplied)
	}
	return out, err
}
