package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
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
	suggestionFailed = "failed"

	suggestionSent = "sent"
)

// Resolved display history uses the item's chain bound. An unresolved operation keeps at least one proof even
// after its card is replaced; otherwise cycling through other suggestions could permit the same uncertain send.
func keepSuggestionAttempt(it *InboxItem, a *InboxSuggestionAttempt) {
	it.SuggestionAttempts = inboxreconcile.KeepBoundedAttempts(it.SuggestionAttempts, a, chainMax,
		func(v *InboxSuggestionAttempt) bool { return v == nil },
		func(v *InboxSuggestionAttempt) bool {
			return v.Sending() || (it.Suggestion != nil && v.Version == it.Suggestion.Version)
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
	target := record.SuggestionReplyTarget(it)
	for _, a := range it.SuggestionAttempts {
		if a != nil && (a.Status == suggestionUnknown || a.Status == suggestionSending) && a.Target == target && record.SameReplySuggestion(actualReply(a), &actual, ignoreDraftingProvenance) {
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
	a := record.SuggestionAttempt(it, g.Version)
	if a == nil {
		a = &InboxSuggestionAttempt{Version: g.Version, Text: text, Mentions: activeReplyMentions(text, g.Mentions), MentionsSet: true, ClientID: proof.ClientID, Proposal: copySuggestion(g), Conversation: g.Conversation, Target: proof.Target}
		keepSuggestionAttempt(it, a)
	}
	a.Status, a.Retryable, a.Code, a.At, a.RetryAfter = suggestionUnknown, false, assistantwire.CodeAssistantInDoubt, proof.At, 0
	a.SenderEnded()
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
		if related == nil || related == a || related.Sending() || !sameReplyOperation(a, related) {
			continue
		}
		related.Status, related.Retryable, related.Code, related.RetryAfter, related.At = a.Status, a.Retryable, a.Code, a.RetryAfter, a.At
		if a.Status == suggestionFailed && a.Code == "suggestion_stale" && b.currentReplyAttempt(it, related) {
			related.Code, related.Retryable = assistantwire.CodeInboxSendFailed, true
		}
	}
}

func copySuggestion(g *InboxSuggestion) *InboxSuggestion { return record.CopySuggestion(g) }

func sameReplySuggestion(a, b *InboxSuggestion) bool { return record.SameReplySuggestion(a, b, false) }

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
	current := record.CurrentSuggestion(it)
	if current != nil {
		if a := record.SuggestionAttempt(it, current.Version); a != nil && a.Proposal != nil {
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
	if b.Held().Items()[it.ID] != it || !it.Open() || record.SuggestionAttempt(it, a.Version) != a ||
		it.Suggestion == nil || it.Suggestion.Version != a.Version || !sameReplySuggestion(it.Suggestion, a.Proposal) {
		return errSuggestionStale
	}
	if record.SuggestionReplyTarget(it) == a.Target {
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
	if s.inboxDB() == nil || !s.inbox.Loaded() {
		return false
	}
	committed := false
	s.inbox.SavePrepared(ctx, []*InboxItem{it}, nil, func(failed map[string]bool) {
		committed = !failed[it.ID] && s.inbox.Held().Items()[it.ID] == it && record.SuggestionAttempt(it, a.Version) == a && a.Sending() && a.Status == suggestionSending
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
	if mt := record.MailTargetOf(it.Mail); mt != nil {
		mailKey = outboundvoice.FormatMailTargetKey(mt.UID, mt.Version)
	}
	var hashMentions []connectorwire.OutboundMention
	if mailKey == "" {
		hashMentions = inboxMentionsForPrepare(text, mentions)
	}
	return outboundvoice.ComputeInboxReplyPayloadHash(record.SuggestionReplyTarget(it), mailKey, string(selectedSender), text, hashMentions, changes)
}

func suggestionSendOnly(ctx context.Context) bool {
	_, only := ctx.Value(suggestionReplyOnly{}).(*InboxSuggestionAttempt)
	return only
}

func (b *inboxBook) recheckConfirmReplyLocked(it *InboxItem, expectedID string, expectedVersion int, expectedTarget, text string, forbidChanges bool) (*InboxSuggestion, *InboxSuggestionAttempt, InboxItem, bool, error) {
	if b.Held().Items()[expectedID] != it {
		return nil, nil, InboxItem{}, false, ledger.ErrNoItem
	}
	if !it.Open() {
		return nil, nil, InboxItem{}, false, errInboxItemDone
	}
	g := record.CurrentSuggestion(it)
	if g == nil || g.Version != expectedVersion || g.Kind != SuggestReply || g.Handback || (forbidChanges && len(g.Changes) > 0) {
		return nil, nil, it.Listed(), false, errSuggestionStale
	}
	a := record.SuggestionAttempt(it, expectedVersion)
	if a != nil {
		if a.Status == suggestionSending || a.Status == suggestionUnknown {
			return g, a, it.Listed(), false, unknownSuggestionReply()
		}
		if a.Status == suggestionSent || text != a.Text {
			return g, a, it.Listed(), false, errSuggestionStale
		}
		if a.Status != suggestionFailed || !a.Retryable {
			return g, a, it.Listed(), false, failedAttemptErr(a.Code, a.RetryAfter)
		}
	}
	if record.SuggestionReplyTarget(it) != expectedTarget {
		return g, a, it.Listed(), true, replyTargetConflict(it, g)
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
		out := it.Listed()
		b.Release()
		return out, errInboxNotPersisted
	}
	// Let the dedicated target check below report a changed recipient after unresolved durable outcomes take precedence.
	targetChanged := record.ReplySuggestionTargetChanged(it, g)
	if !targetChanged {
		if err := replyPolicySendGate(it, g, replyPolicy); err != nil {
			out := it.Listed()
			b.Release()
			return out, err
		}
	}
	a := record.SuggestionAttempt(it, g.Version)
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
				out := it.Listed()
				b.Release()
				return out, errSuggestionStale
			}
		} else {
			// Freeze what the old client actually selected into both the current card and its first attempt. In particular,
			// an omitted /reply changes array is an explicit empty selection, not permission to execute the stored moves.
			g.Changes = selected
		}
	}
	if a != nil && (a.Status == suggestionSending || a.Status == suggestionUnknown) {
		out := it.Listed()
		b.Release()
		return out, unknownSuggestionReply()
	}
	if targetChanged {
		targetErr := replyTargetConflict(it, g)
		out := it.Listed()
		// A retained sent receipt takes precedence over the target of its old draft.
		if targetErr == errReplyTargetChanged && a != nil && a.Status == suggestionSent {
			b.Release()
			return out, errSuggestionStale
		}
		b.Release()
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
			g.SourceOf = record.SuggestionReplyTarget(it)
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
				out := it.Listed()
				b.Release()
				return out, errSuggestionStale
			}
		}
	}
	if inherited := inheritReplyUncertainty(it, g, text); inherited != nil {
		b.Touched(it.ID)
		b.Release()
		// The older proof was already persisted before its send. If this projection cannot be saved, loading
		// and checking that proof still refuses a fresh-ID retry; no new outward action occurs here.
		s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
		out, _ := b.SnapshotItemListed(it.ID)
		return out, unknownSuggestionReply()
	}
	if a != nil {
		if !b.currentReplyAttempt(it, a) {
			out := it.Listed()
			b.Release()
			return out, errSuggestionStale
		}
		if a.Status != suggestionFailed || !a.Retryable {
			out := it.Listed()
			status, code, retryAfter := a.Status, a.Code, a.RetryAfter
			b.Release()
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
			return s.rejectReplyPolicySendLocked(ctx, it, g, a, in.ClientID, text, snap, record.ReplyPolicyContentVersion(it), policy.revision)
		}
		// Gate 3b: final-text veto. Classify the actual text to be sent (original or edited) outside the lock.
		itemData := snapshotItemForReplyPolicyLocked(it)
		expectedVersion := g.Version
		expectedTarget := record.SuggestionReplyTarget(it)
		b.Release()
		finalSnap := preVeto
		vetoErr := preVetoErr
		if finalSnap == nil && vetoErr == nil {
			finalSnap, vetoErr = s.gateReplyPolicySend(ctx, policy, itemData, text)
		}
		freshCfg, freshErr := s.inboxConfigFresh(ctx)
		livePolicy := compileReplyPolicy(freshCfg.ReplyPolicy)
		b.Hold()
		if b.Held().Items()[itemData.id] != it {
			b.Release()
			return InboxItem{}, ledger.ErrNoItem
		}
		if !it.Open() {
			b.Release()
			return InboxItem{}, errInboxItemDone
		}
		if inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility) {
			out := it.Listed()
			b.Release()
			return out, errCannotReply
		}
		var out InboxItem
		var targetChanged bool
		var recheckErr error
		if g, a, out, targetChanged, recheckErr = b.recheckConfirmReplyLocked(it, itemData.id, expectedVersion, expectedTarget, text, false); recheckErr != nil {
			b.Release()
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
			return s.failReplyPolicyConfigReadLocked(ctx, it, g, a, in.ClientID, text, finalSnap, record.ReplyPolicyContentVersion(it), rev)
		}
		if vetoErr != nil || !livePolicy.enabled || livePolicy.revision != policy.revision ||
			record.ReplyPolicyContentVersion(it) != itemData.contentVersion ||
			verifyReplyPolicySuggestionLocked(it, g, a, livePolicy) != nil ||
			livePolicy.allowsOwnerDraft(finalSnap, itemData.contentVersion) != nil {
			return s.rejectReplyPolicySendLocked(ctx, it, g, a, in.ClientID, text, finalSnap, record.ReplyPolicyContentVersion(it), rev)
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
			out := it.Listed()
			b.Release()
			return out, errInboxInvalidSender
		}
		spec, eligible := extractInboxOutboundSpec(it)
		if !eligible {
			out := it.Listed()
			b.Release()
			return out, errInboxInvalidSender
		}
		expectedID := it.ID
		expectedVersion := g.Version
		expectedTarget := record.SuggestionReplyTarget(it)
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
		b.Release()
		prevState, stateErr := s.userDirectSendState(ctx, candSendID)
		if stateErr != nil {
			out, _ := b.SnapshotItemListed(expectedID)
			return out, unrecordedSuggestionReply()
		}
		if prevState != "" && prevState != db.SendStateDelivered {
			out, _ := b.SnapshotItemListed(expectedID)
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
				out, _ := b.SnapshotItemListed(expectedID)
				return out, resolveErr
			}
			var payloadErr error
			chosenSendText, chosenAuditText, chosenWireMentions, payloadErr = prepareInboxOutboundPayload(text, activeMentions, chosen.Connector)
			if payloadErr != nil {
				out, _ := b.SnapshotItemListed(expectedID)
				return out, errInboxInvalidSender
			}
		}
		b.Hold()
		var out InboxItem
		var targetChanged bool
		var recheckErr error
		if g, a, out, targetChanged, recheckErr = b.recheckConfirmReplyLocked(it, expectedID, expectedVersion, expectedTarget, text, true); recheckErr != nil {
			if targetChanged && (it.Mail != nil || g.MailTarget != nil) {
				recheckErr = errSuggestionStale
			}
			b.Release()
			return out, recheckErr
		}
		if liveSpec, liveOK := extractInboxOutboundSpec(it); !liveOK || liveSpec != spec {
			out := it.Listed()
			b.Release()
			return out, errSuggestionStale
		}
		if inherited := inheritReplyUncertainty(it, g, text); inherited != nil {
			b.Touched(it.ID)
			b.Release()
			s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
			b.Hold()
			out := InboxItem{}
			if live := b.Held().Items()[it.ID]; live != nil {
				out = live.Listed()
			}
			b.Release()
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
				expectedID, expectedVersion, expectedTarget := it.ID, g.Version, record.SuggestionReplyTarget(it)
				draftSeq, draftSeqKnown := g.DraftSeq, g.DraftSeqKnown
				b.Release()
				facts, peers := s.approvalDurable().QueryConfirmSendFacts(ctx, tk, draftSeq)
				b.Hold()
				var out InboxItem
				var targetChanged bool
				var recheckErr error
				if g, a, out, targetChanged, recheckErr = b.recheckConfirmReplyLocked(it, expectedID, expectedVersion, expectedTarget, text, resolvedSender != nil); recheckErr != nil {
					b.Release()
					if targetChanged && a != nil {
						return s.finishSuggestionReply(ctx, it, a, recheckErr)
					}
					return out, recheckErr
				}
				if resolvedSender != nil {
					if liveSpec, liveOK := extractInboxOutboundSpec(it); !liveOK || liveSpec != resolvedSpec {
						out := it.Listed()
						b.Release()
						return out, errSuggestionStale
					}
				}
				if inherited := inheritReplyUncertainty(it, g, text); inherited != nil {
					b.Touched(it.ID)
					b.Release()
					s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
					out, _ := b.SnapshotItemListed(it.ID)
					return out, unknownSuggestionReply()
				}
				if g.DraftSeq != draftSeq || g.DraftSeqKnown != draftSeqKnown {
					out := it.Listed()
					b.Release()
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
							dec := inboxreconcile.EvaluateSendFactSettlement(fv, it.ID, it.Open(), liveTK.Kind(), true, g.Kind, g.Version, replaceableReplyDraft(it, g), recheckedUserEdited, g.DraftSeq, g.DraftSeqKnown, g.At, it.Handling != nil && it.Handling.State == HandlingAgent, inboxItemWaitingOnOwner(it), it.UpdatedAt, it.ArrivedAt, it.Last, uniqueDM, msgIDs)
							if dec.ClearDraft() {
								w := ledger.BeginWrite(it)
								b.applySendFactSettlementLocked(it, dec, time.Now().UTC())
								b.Settle(w)
								b.Release()
								s.saveWrites(context.WithoutCancel(ctx), []*ledger.Write{w}, "send fact confirm settlement")
								out, _ := b.SnapshotItemListed(expectedID)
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
			Conversation: g.Conversation, Target: record.SuggestionReplyTarget(it)}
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
	approvedHash, draftHash, unresolved := inboxAttemptPayloadSummary(a, selKey)
	a.BindApproval(approvedHash, resolvedTransportHash, draftHash, unresolved)
	if resolvedSender != nil {
		a.FreezeTransport(resolvedSendText, resolvedAuditText, resolvedWireMentions, visiblewrite.RendererVersionV1)
	} else {
		a.ThawTransport()
	}
	a.Status, a.Retryable, a.Code, a.RetryAfter, a.At = suggestionSending, false, "", 0, time.Now().UTC()
	a.SenderStarted()
	hideReplyDraft(it)
	b.Touched(it.ID)
	b.Release()
	if !s.persistReplyReservation(ctx, it, a) {
		b.Hold()
		a.Status, a.Retryable, a.Code, a.At = suggestionFailed, true, assistantwire.CodeInboxSendUnrecorded, time.Now().UTC()
		a.SenderEnded()
		b.settleReplyAliases(it, a)
		if live := b.Held().Items()[it.ID]; live != it {
			out := InboxItem{}
			if live != nil {
				out = live.Listed()
			}
			b.Release()
			if live == nil {
				return out, ledger.ErrNoItem
			}
			return out, errSuggestionStale
		}
		out := it.Listed()
		b.Release()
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
	b.Hold()
	conflict := b.replyAttemptConflict(it, a)
	current := conflict == nil && replyPolicySendGate(it, g, freshCfg.ReplyPolicy) == nil &&
		!inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility)
	policyErr := verifyReplyPolicySendAttemptLocked(it, a, livePolicy)
	b.Release()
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
			Target:       record.SuggestionReplyTarget(it),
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
	a.Status, a.Retryable, a.Code, a.RetryAfter, a.At = suggestionFailed, retryable, code, 0, now
	a.SenderEnded()
	hideReplyDraft(it)
	b.settleReplyAliases(it, a)
	reason := i18n.T(b.UserLang(), reasonKey)
	if a.Conversation == nil {
		if it.Agent != nil {
			it.Agent.Wake = false
		}
		b.dropInboxWakes(it)
		it.SetHandling(HandlingFailed, reason, now)
	}
	b.ChainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.failed"), Detail: reason})
	b.Touched(it.ID)
	out := it.Listed()
	b.Release()
	s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
	return out
}

func (s *Service) finishSuggestionReply(ctx context.Context, it *InboxItem, a *InboxSuggestionAttempt, err error) (InboxItem, error) {
	b := &s.inbox
	now := time.Now().UTC()
	loc := s.location(ctx)
	b.Hold()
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
	a.At, a.Retryable, a.Code, a.RetryAfter = now, false, "", 0
	a.SenderEnded()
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
				reason := i18n.T(b.UserLang(), "assistant-inbox_chain.failed_send")
				it.SetHandling(HandlingFailed, reason, now)
				b.ChainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.failed"), Detail: reason})
			} else {
				b.ChainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now, Text: i18n.T(b.UserLang(), "assistant-inbox_chain.failed"), Detail: i18n.T(b.UserLang(), "assistant-inbox_chain.failed_send")})
			}
		} else {
			resetInboxFollowChecks(it)
			it.Suggestion = nil
			it.ReplyInstruction = nil
			b.ChainAdd(it, confirmedEntry(b.UserLang(), a.Text, a.Text != a.Proposal.Text, now))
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
				it.Done(now, "replied")
				tellProcessing = b.CloseHandling(it, "replied", now)
				note = &inboxNote{Name: prompts.NoteSent, Text: a.Text, Edited: a.Text != a.Proposal.Text}
			}
		}
	}
	committedMark, _ := b.TouchIfCurrent(it)
	out := InboxItem{}
	if live := b.Held().Items()[it.ID]; live != nil {
		out = live.Listed()
	}
	b.Release()
	// A completed send is never rolled back if this write fails. Its persisted reservation still carries the
	// original identity and becomes unknown after reload, rather than permitting a second fresh-ID send.
	s.saveInbox(context.WithoutCancel(ctx), []*InboxItem{it})
	b.Hold()
	still := b.SameMark(it, committedMark)
	if live := b.Held().Items()[it.ID]; live != nil {
		out = live.Listed()
	}
	b.Release()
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
