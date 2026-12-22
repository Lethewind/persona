package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the suggestion tool (inbox_suggest; inbox_draft is its older name for a reply) ----

// suggestReported is one externally visible step the processing conversation says it or an Agent took. The hub records
// the statement without treating it as execution the program observed.
type suggestReported struct {
	Text string `json:"text"`
	By   string `json:"by"`
}

type suggestIn struct {
	Kind      string                           `json:"kind"`
	Text      string                           `json:"text"`
	Note      string                           `json:"note"`
	Handback  bool                             `json:"handback"`
	Outcome   string                           `json:"outcome"`
	Recap     string                           `json:"recap"`
	Title     string                           `json:"title"`
	Summary   string                           `json:"summary"`
	Machine   string                           `json:"machine"`
	Session   string                           `json:"session"`
	Cwd       string                           `json:"cwd"`
	Tier      string                           `json:"tier"`
	Model     string                           `json:"model"`
	Readonly  bool                             `json:"readonly"`
	Due       string                           `json:"due"`
	Related   []string                         `json:"related"`
	Links     []InboxSuggestionLink            `json:"links,omitempty"`
	Artifacts []InboxSuggestionLink            `json:"artifacts,omitempty"`
	Mentions  []InboxMention                   `json:"mentions"`
	Changes   []DocChange                      `json:"changes"`
	Follow    *suggestFollow                   `json:"follow"`
	Reported  *suggestReported                 `json:"reported"`
	TaskLink  *assistantwire.TwinTaskLinkInput `json:"task_link,omitempty"`
	// Item names the event: needed from a conversation it was handed to (Hand to AI, inbox_handoff.go).
	Item           string `json:"item"`
	ProcessingTurn string `json:"processing_turn"`
}

var errNotProcessing = i18n.ErrEnglish("inbox-errors.not_processing")

// errSuggestion is a suggestion the tool refuses, said so the model can hand in a better one.
type errSuggestion struct{ msg string }

func (e errSuggestion) Error() string { return e.msg }

var errStaleInboxTurn = errSuggestion{"this Inbox processing turn has been superseded or its processing_turn is missing; nothing was written; end this turn"}

var errSuggestFiled = errSuggestion{"this inbox item is already filed, so the suggestion was not submitted and the user cannot see it; end this turn"}
var errReportedFiled = errSuggestion{"this inbox item is already filed, so the reported step was not recorded; end this turn"}
var errTodoFromHandoff = errSuggestion{"a to-do is suggested by the conversation that processes the item, not one it was handed to"}

func (in *suggestIn) check() error {
	repText, repBy := "", ""
	if in.Reported != nil {
		repText, repBy = in.Reported.Text, in.Reported.By
	}
	var validateLink func() error
	if in.TaskLink != nil {
		validateLink = func() error { return taskapp.ValidateTwinTaskLink(in.TaskLink) }
	}
	kind, text, outcome, machine, session, due, tier, model, rText, rBy, err := inboxreconcile.CheckSuggestCore(
		in.Kind, in.Text, in.Outcome, in.Machine, in.Session, in.Item, in.Due, in.Recap, in.Tier, in.Model,
		in.Handback, in.Readonly, in.Follow != nil, in.TaskLink != nil, len(in.Changes) > 0, len(in.Mentions) > 0,
		in.Reported != nil, repText, repBy, validateLink, draftPlaceholder,
	)
	if err != nil {
		return errSuggestion{err.Error()}
	}
	in.Kind, in.Text, in.Outcome, in.Machine, in.Session, in.Due, in.Tier, in.Model = kind, text, outcome, machine, session, due, tier, model
	if in.Reported != nil {
		in.Reported.Text, in.Reported.By = rText, rBy
	}
	if len(in.Mentions) > 0 {
		normalized, err := outboundtext.NormalizeReplyMentions(in.Text, in.Mentions)
		if err != nil {
			return errSuggestion{err.Error()}
		}
		in.Mentions = normalized
	}
	return nil
}

// suggest keeps the suggestion of the conversation sessionID on its event: the item's id, or a change the item does
// not offer (nothing kept then); errNotProcessing when no event's conversation runs there.
func (s *Service) suggest(ctx context.Context, sessionID string, in suggestIn) (string, *DocChange, error) {
	id, refused, _, _, err := s.suggestFrom(ctx, sessionID, in)
	return id, refused, err
}

// suggestFrom is suggest, also naming the conversation the event was handed to when the suggestion came from one
// (in.Item; nil for the event's processing conversation). titleIgnored says a source-named item kept its own title.
func (s *Service) suggestFrom(ctx context.Context, sessionID string, in suggestIn) (string, *DocChange, *SessionRef, bool, error) {
	id, refused, from, titleIgnored, _, _, err := s.suggestFromWithLink(ctx, sessionID, in)
	return id, refused, from, titleIgnored, err
}

func (s *Service) suggestFromWithLink(ctx context.Context, sessionID string, in suggestIn) (string, *DocChange, *SessionRef, bool, bool, *assistantwire.TwinTaskLinkResult, error) {
	suggested := time.Now()
	if err := in.check(); err != nil {
		return "", nil, nil, false, false, nil, err
	}
	var follow *InboxFollow
	var loc *time.Location
	if in.Follow != nil {
		var err error
		if follow, err = parseSuggestFollow(in.Follow, time.Now()); err != nil {
			return "", nil, nil, false, false, nil, err
		}
	}
	if in.Follow != nil || in.Kind == SuggestAgent {
		loc = s.location(ctx)
	}
	if s.inboxReady(ctx) != nil {
		return "", nil, nil, false, false, nil, errInboxUnavailable
	}
	b := &s.inbox
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		// Every publication observes the current source-privacy boundary; actionable cards also need the current reply policy.
		return "", nil, nil, false, false, nil, errReplyPolicyDenied
	}
	replyPolicy := cfg.ReplyPolicy
	visibility := cfg.Visibility
	var policy replyPolicySpec
	policyAuthorization := in.Kind == SuggestReply || in.Kind == SuggestAgent
	if policyAuthorization {
		policy = compileReplyPolicy(replyPolicy)
	}
	owner := s.hello(ctx).Owner
	composeMode := outboundComposeMode(s, ctx)
	var draftSeq int64
	var draftSeqKnown bool
	if in.Kind == SuggestReply {
		var seqErr error
		draftSeq, seqErr = s.approvalDurable().CurrentGlobalSeq(ctx)
		draftSeqKnown = seqErr == nil
	}
	b.mu.Lock()
	var it *InboxItem
	var from *SessionRef
	item := strings.TrimSpace(in.Item)
	lookup := func() (*InboxItem, *SessionRef, bool, error) {
		if item != "" {
			if got := b.items[item]; got != nil && (got.ExternalReview != nil || strings.HasPrefix(in.ProcessingTurn, "external:")) {
				if err := got.authorizeExternalReview(ctx, sessionID, in, time.Now()); err != nil {
					return nil, nil, false, err
				}
				return got, &SessionRef{MachineID: got.ExternalReview.MachineID, SessionID: sessionID}, false, nil
			}
			got, ref, err := b.handedItem(item, sessionID)
			// While the item's own agent is still starting (SessionID not yet recorded), both a lookup error and a
			// hand-off match are provisional: once Agent.SessionID is populated, handedItem gives the item's own
			// processing conversation precedence over any recorded hand-off to the same session.
			return got, ref, sessionID != "" && (((err != nil || ref != nil) && b.itemAgentStarting(item)) || (err != nil && b.draftAgentStarting.Active(item))), err
		}
		got := b.itemOfAgent(sessionID)
		if got == nil {
			return nil, nil, sessionID != "" && b.agentStarting(), errNotProcessing
		}
		return got, nil, false, nil
	}
	var waitMore bool
	it, from, waitMore, err = lookup()
	// A conversation that answers before its start returned (an agent runtime already running starts a turn at
	// once): its item learns the conversation's id a moment later.
	waitedForAssociation := false
	for wait := time.Now().Add(inboxDraftWait); waitMore && time.Now().Before(wait); {
		waitedForAssociation = true
		hook := b.waitHook
		b.mu.Unlock()
		if hook != nil {
			hook()
		} else {
			time.Sleep(100 * time.Millisecond)
		}
		b.mu.Lock()
		it, from, waitMore, err = lookup()
	}
	if waitedForAssociation && err == nil {
		// The first fresh read can predate a 15-second association wait. Reread after the wait, without holding the
		// inbox lock across the RPC, then re-resolve the item before authorizing publication.
		itemID, waitingFrom := it.ID, from
		b.mu.Unlock()
		cfg, freshErr := s.inboxConfigFresh(ctx)
		b.mu.Lock()
		if freshErr != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errReplyPolicyDenied
		}
		associated, associatedFrom, _, associationErr := lookup()
		sameFrom := waitingFrom == nil && associatedFrom == nil ||
			waitingFrom != nil && associatedFrom != nil && *waitingFrom == *associatedFrom
		if associationErr != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, associationErr
		}
		if associated == nil || associated != it || associated.ID != itemID || b.items[itemID] != associated || !sameFrom {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errNotProcessing
		}
		it, from = associated, associatedFrom
		replyPolicy, visibility, policy = cfg.ReplyPolicy, cfg.Visibility, replyPolicySpec{}
		if policyAuthorization {
			policy = compileReplyPolicy(replyPolicy)
		}
	}
	if err != nil {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, err
	}
	review, generation := it.ExternalReview, it.ExternalReviewGen
	if review != nil && item == "" {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errSuggestion{"use the item and processing_turn from the Inbox review"}
	}
	if from != nil && review == nil && in.Kind == SuggestTodo {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errTodoFromHandoff
	}
	if from != nil && in.TaskLink != nil {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errSuggestion{"task_link is only allowed in the item's own Inbox processing conversation"}
	}
	if from == nil && in.ProcessingTurn != it.Agent.ProcessingTurn {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errStaleInboxTurn
	}
	if inboxVisibilityWithMembersExcludedLocked(b, it, visibility) {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errCannotReply
	}
	stalePendingNew := func() bool {
		return from == nil && it.Agent != nil && inboxreconcile.ShouldRejectSuggestForPendingNewMessages(
			in.Kind, in.Outcome, replyPolicyItemApplies(replyPolicy, it) || policy.appliesToItem(it),
			slices.ContainsFunc(it.Agent.Pending, func(n inboxNote) bool { return n.Name == prompts.NoteNewMessages }))
	}
	if stalePendingNew() {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errStaleInboxTurn
	}
	if from == nil && (in.Kind != "" || in.Follow != nil || in.TaskLink != nil) && !it.open() {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errSuggestFiled
	}
	if in.TaskLink != nil && !inboxTaskLinkEligible(it) {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errSuggestion{"this inbox item is not eligible for task links"}
	}
	if err := inboxautoagent.CheckAgentTierAdmission(it.ResponseTier, in.Kind, in.Text, in.Session, in.Cwd,
		in.Handback, from != nil, it.ReplyInstruction != nil || chainReplyInstruction(it.Chain) != nil); err != nil {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errSuggestion{err.Error()}
	}
	if in.Reported != nil && !it.open() {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errReportedFiled
	}
	if in.TaskLink != nil {
		itemID := it.ID
		b.mu.Unlock()
		if !s.inboxOriginAllowsTaskLink(ctx, sessionID, itemID) {
			return "", nil, nil, false, false, nil, errSuggestion{"task_link is only allowed in the item's own OriginInbox conversation"}
		}
		b.mu.Lock()
		if b.items[itemID] != it || it.Agent == nil || it.Agent.SessionID != sessionID {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errNotProcessing
		}
		if in.ProcessingTurn != it.Agent.ProcessingTurn || stalePendingNew() {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errStaleInboxTurn
		}
		if !it.open() {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errSuggestFiled
		}
		if !inboxTaskLinkEligible(it) {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errSuggestion{"this inbox item is not eligible for task links"}
		}
	}
	var inboxComposed outboundcomposeadapt.FrozenPublishResult
	inboxComposeApplied := false
	if composeMode == outboundcompose.ModeEnforce && in.Kind == SuggestReply && !in.Handback && len(in.Changes) == 0 && it.open() {
		legacySeq := 0
		if legacySuggestion(it) != nil {
			legacySeq = 1
		}
		composeSnap := s.snapshotInboxShadowLocked(it, owner, from, max(it.SuggestSeq, legacySeq)+1, in.Text, "").WithMentions(in.Mentions)
		if composeSnap.Valid() {
			itemID, waitingFrom := it.ID, from
			preSuggestSeq, preLast, preContext := it.SuggestSeq, it.Last, it.Context
			b.mu.Unlock()
			if res, ran := s.enforceComposeInboxReply(ctx, composeSnap); ran {
				inboxComposed = res
				if res.Composed() && strings.TrimSpace(res.FinalText()) != "" && res.FinalText() != in.Text {
					if norm, ok := outboundvoice.ApplyComposedInboxMentions(res.FinalText(), in.Mentions); ok {
						in.Text, inboxComposeApplied = res.FinalText(), true
						if len(in.Mentions) > 0 {
							in.Mentions = norm
						}
					}
				}
			}
			freshCfg, freshErr := s.inboxConfigFresh(ctx)
			b.mu.Lock()
			if freshErr != nil {
				b.mu.Unlock()
				return "", nil, nil, false, false, nil, errReplyPolicyDenied
			}
			associated, associatedFrom, _, associationErr := lookup()
			sameFrom := waitingFrom == nil && associatedFrom == nil || waitingFrom != nil && associatedFrom != nil && *waitingFrom == *associatedFrom
			if associationErr != nil || associated == nil || associated != it || associated.ID != itemID || b.items[itemID] != associated || !sameFrom {
				b.mu.Unlock()
				return "", nil, nil, false, false, nil, cmp.Or(associationErr, errNotProcessing)
			}
			it, from = associated, associatedFrom
			if from == nil && (it.Agent == nil || in.ProcessingTurn != it.Agent.ProcessingTurn) || stalePendingNew() ||
				it.SuggestSeq != preSuggestSeq || it.Last != preLast || it.Context != preContext {
				b.mu.Unlock()
				return "", nil, nil, false, false, nil, errStaleInboxTurn
			}
			if !it.open() {
				b.mu.Unlock()
				return "", nil, nil, false, false, nil, errSuggestFiled
			}
			if in.TaskLink != nil && !inboxTaskLinkEligible(it) {
				b.mu.Unlock()
				return "", nil, nil, false, false, nil, errSuggestion{"this inbox item is not eligible for task links"}
			}
			if err := inboxautoagent.CheckAgentTierAdmission(it.ResponseTier, in.Kind, in.Text, in.Session, in.Cwd,
				in.Handback, from != nil, it.ReplyInstruction != nil || chainReplyInstruction(it.Chain) != nil); err != nil {
				b.mu.Unlock()
				return "", nil, nil, false, false, nil, errSuggestion{err.Error()}
			}
			if inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility) {
				b.mu.Unlock()
				return "", nil, nil, false, false, nil, errCannotReply
			}
			cfg, replyPolicy, visibility = freshCfg, freshCfg.ReplyPolicy, freshCfg.Visibility
			policy = compileReplyPolicy(replyPolicy)
		}
	}
	instructionID := ""
	if (in.Kind == SuggestReply || in.Kind == SuggestAgent) && legacyReplyPolicyConfig(replyPolicy) && replyPolicyItemApplies(replyPolicy, it) {
		if instruction, needsClassification := replyInstructionForSuggestion(it, in.Text, replyPolicy); instruction != nil {
			instructionID = instruction.ID
			if needsClassification {
				// An unconsumed owner instruction is part of the generated replacement's authority. Intervening reported
				// progress does not consume it; classify with the original conversation, then revalidate the whole item.
				before := itemState(it)
				itemID, conversation := it.ID, it.Context
				instructionText, policy := instruction.Detail, replyPolicy
				b.mu.Unlock()
				category, classifyErr := s.classifyReplyPolicyInput(ctx, policy, prompts.InboxReplyPolicyInput{
					Text: in.Text, Original: conversation + "\n\nOwner draft instruction:\n" + instructionText, Edit: true,
				})
				freshCfg, freshErr := s.inboxConfigFresh(ctx)
				b.mu.Lock()
				if freshErr != nil {
					b.mu.Unlock()
					return itemID, nil, nil, false, false, nil, errReplyPolicyDenied
				}
				if b.items[itemID] != it || !bytes.Equal(before, itemState(it)) {
					b.mu.Unlock()
					return itemID, nil, nil, false, false, nil, errStaleInboxTurn
				}
				if inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility) {
					b.mu.Unlock()
					return itemID, nil, nil, false, false, nil, errCannotReply
				}
				cfg, visibility = freshCfg, freshCfg.Visibility
				if !reflect.DeepEqual(policy, freshCfg.ReplyPolicy) {
					b.mu.Unlock()
					return itemID, nil, nil, false, false, nil, errReplyPolicyDenied
				}
				replyPolicy = freshCfg.ReplyPolicy
				if classifyErr != nil || replyRoute(category, policy) != ReplyRouteOwnerDraft {
					b.mu.Unlock()
					return itemID, nil, nil, false, false, nil, errReplyPolicyDenied
				}
			}
		}
	}
	if legacyReplyPolicyConfig(replyPolicy) {
		if err := replyPolicySuggestionGate(it, in.Kind, replyPolicy); err != nil {
			b.mu.Unlock()
			return it.ID, nil, nil, false, false, nil, err
		}
	}
	for _, ch := range in.Changes {
		if it.Doc == nil || !docOffers(*it.Doc, ch) {
			b.mu.Unlock()
			return it.ID, &ch, nil, false, false, nil, nil
		}
	}
	var policySnap *InboxReplyPolicySnapshot
	if policy.appliesToItem(it) && (in.Kind == SuggestReply || in.Kind == SuggestAgent) && it.open() {
		instruction, needsInstructionReview := replyInstructionForSuggestion(it, in.Text, policy)
		if instruction != nil {
			instructionID = instruction.ID
		}
		// Every policy-applicable reply, Agent instruction, and handback needs a snapshot bound to its exact text.
		// An active rewrite adds its instruction to the classifier input; it never substitutes for that snapshot.
		itemData := snapshotItemForReplyPolicyLocked(it)
		classifierItem := itemData
		if needsInstructionReview {
			classifierItem = replyPolicyItemWithInstruction(classifierItem, instruction)
		}
		existingSnap := cloneReplyPolicySnapshot(it.ReplyPolicy)
		b.mu.Unlock()
		snap, gateErr := s.gateReplyPolicySuggestion(ctx, policy, classifierItem, existingSnap, in.Text)
		freshCfg, freshErr := s.inboxConfigFresh(ctx)
		b.mu.Lock()
		if freshErr != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errReplyPolicyBlocked
		}
		livePolicy := compileReplyPolicy(freshCfg.ReplyPolicy)
		if gateErr != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, replyPolicySuggestionErr(snap, gateErr)
		}
		if b.items[itemData.id] != it || !it.open() {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errSuggestFiled
		}
		if from == nil && (it.Agent == nil || in.ProcessingTurn != it.Agent.ProcessingTurn) {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errStaleInboxTurn
		}
		if inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility) {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errCannotReply
		}
		cfg, visibility = freshCfg, freshCfg.Visibility
		if !livePolicy.appliesToItem(it) || livePolicy.revision != policy.revision || replyPolicyContentVersion(it) != itemData.contentVersion ||
			livePolicy.allowsOwnerDraft(snap, itemData.contentVersion) != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, replyPolicySuggestionErr(snap, errReplyPolicyStaleSnapshot)
		}
		policySnap = snap
	}
	reacquire := func(itemID string, checkTurn bool) (*InboxItem, error) {
		cur := b.items[itemID]
		if cur == nil || checkTurn && (cur.Agent == nil || cur.Agent.SessionID != sessionID) {
			return nil, errNotProcessing
		}
		if checkTurn && in.ProcessingTurn != cur.Agent.ProcessingTurn {
			return nil, errStaleInboxTurn
		}
		if !cur.open() {
			return nil, errSuggestFiled
		}
		return cur, nil
	}
	var agentTarget inboxreconcile.ChainAgentTarget
	agentTargetTitle, resolvedTier, cwdFallback := "", in.Tier, false
	if in.Kind == SuggestAgent && in.Session != "" {
		itemID, chainAgents := it.ID, collectInboxChainAgents(it)
		b.mu.Unlock()
		var err error
		agentTarget, agentTargetTitle, err = validateReusableInboxAgent(ctx, s, sessionID, chainAgents, in.Machine, in.Session)
		if err != nil {
			return "", nil, nil, false, false, nil, err
		}
		b.mu.Lock()
		if it, err = reacquire(itemID, from == nil); err != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, err
		}
		if !inboxItemLinksAgent(it, agentTarget.MachineID(), agentTarget.SessionID()) {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errSuggestion{"the linked Agent is no longer on this inbox item: omit session to start a new Agent"}
		}
	} else if in.Kind == SuggestAgent && (in.Tier != "" || strings.TrimSpace(in.Cwd) != "" || in.Readonly) {
		itemID := it.ID
		b.mu.Unlock()
		var err error
		in.Cwd, cwdFallback, resolvedTier, err = inboxreconcile.ResolveNewInboxAgentSuggestion(in.Cwd, in.Tier, in.Readonly,
			func() (string, bool, error) {
				return guardInboxAgentCwd(ctx, s, sessionID, in.Machine, in.Cwd, "", true)
			},
			func() (string, error) {
				callerSpace := ""
				if sessionID != "" && s.settings(ctx).Main != sessionID {
					callerSpace, _ = s.selfSpace(ctx, sessionID)
				}
				return s.models().PreflightInboxAgent(ctx, in.Machine, in.Tier, in.Model, in.Readonly, callerSpace, s.callerDirection(ctx, sessionID))
			})
		if err != nil {
			return "", nil, nil, false, false, nil, errSuggestion{err.Error()}
		}
		b.mu.Lock()
		if it, err = reacquire(itemID, from == nil); err != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, err
		}
	}
	var handoffTarget inboxHandoffTarget
	prospectiveTodoID := ""
	if in.Kind == SuggestHandoff {
		itemID, currentTodoID := it.ID, ""
		if it.Agent != nil {
			currentTodoID = it.Agent.TodoID
		}
		prospectiveTodoID = taskapp.ProspectiveTodoID(currentTodoID, in.TaskLink)
		b.mu.Unlock()
		var err error
		handoffTarget, err = s.validateHandoffTarget(ctx, prospectiveTodoID, sessionID, in.Machine, in.Session)
		if err != nil {
			return "", nil, nil, false, false, nil, err
		}
		b.mu.Lock()
		if it, err = reacquire(itemID, true); err != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, err
		}
		if handoffTarget.Role == handoffRoleTask && taskapp.ProspectiveTodoID(it.Agent.TodoID, in.TaskLink) != prospectiveTodoID {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, errSuggestion{"the item's linked task changed while validating the handoff target: choose an eligible target or fall back to reply/agent"}
		}
	}
	if follow != nil && follow.TargetKind == assistantwire.FollowTargetTask {
		itemID, currentTodoID := it.ID, ""
		if it.Agent != nil {
			currentTodoID = it.Agent.TodoID
		}
		b.mu.Unlock()
		if err := s.validateFollowTaskTarget(ctx, itemID, currentTodoID, string(follow.TaskID), in.TaskLink); err != nil {
			return "", nil, nil, false, false, nil, err
		}
		b.mu.Lock()
		var err error
		if it, err = reacquire(itemID, from == nil); err != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, err
		}
	}
	var linkRes *assistantwire.TwinTaskLinkResult
	if in.TaskLink != nil {
		itemID := it.ID
		b.mu.Unlock()
		res, linkErr := taskapp.ApplyTwinTaskLink(ctx, s, assistantwire.ExternalInboxItemID(itemID), *in.TaskLink)
		if linkErr != nil {
			return itemID, nil, nil, false, false, nil, errSuggestion{linkErr.Error()}
		}
		linkRes = &res
		if follow != nil && follow.TargetKind == assistantwire.FollowTargetTask {
			if t, ok := s.todoNow(string(follow.TaskID)); !ok || t.DoneAt != nil || t.Cancelled() {
				return itemID, nil, nil, false, false, linkRes, errSuggestion{fmt.Sprintf("follow.task_id %q became terminal before follow could be saved", follow.TaskID)}
			}
		}
		hasWrite := inboxreconcile.SuggestHasWrite(in.Kind, in.Follow != nil, in.Reported != nil, in.Recap, in.Title, in.Summary, len(in.Related))
		b.mu.Lock()
		it = b.items[itemID]
		if it == nil || it.Agent == nil || it.Agent.SessionID != sessionID {
			b.mu.Unlock()
			if hasWrite {
				return itemID, nil, nil, false, false, linkRes, errNotProcessing
			}
			return itemID, nil, nil, false, false, linkRes, nil
		}
		if in.ProcessingTurn != it.Agent.ProcessingTurn {
			b.mu.Unlock()
			if !hasWrite {
				return itemID, nil, nil, false, false, linkRes, nil
			}
			return itemID, nil, nil, false, false, linkRes, errStaleInboxTurn
		}
		if (in.Kind != "" || in.Follow != nil || in.Reported != nil) && !it.open() {
			b.mu.Unlock()
			return itemID, nil, nil, false, false, linkRes, errSuggestFiled
		}
		if in.Kind == SuggestHandoff && handoffTarget.Role == handoffRoleTask && it.Agent.TodoID != prospectiveTodoID {
			b.mu.Unlock()
			return itemID, nil, nil, false, false, linkRes, errSuggestion{"the item's linked task changed while validating the handoff target: choose an eligible target or fall back to reply/agent"}
		}
		if !hasWrite {
			b.mu.Unlock()
			return itemID, nil, nil, false, false, linkRes, nil
		}
	}
	if stalePendingNew() {
		b.mu.Unlock()
		return it.ID, nil, nil, false, false, linkRes, errStaleInboxTurn
	}
	now := time.Now().UTC()
	if it.ExternalReview != review || from != nil && (b.items[item] != it || !it.open() || b.filing[it.ID] != nil || it.ExternalReviewGen != generation) {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errStaleInboxTurn
	}
	if review == nil && it.externallyRouted() && (it.Urgent || it.ownerOK()) && in.Kind == SuggestConclusion {
		b.mu.Unlock()
		return "", nil, nil, false, false, nil, errSuggestion{"leave the item open for the owner's follow-up"}
	}
	if review != nil {
		if err := it.authorizeExternalReview(ctx, sessionID, in, now); err != nil {
			b.mu.Unlock()
			return "", nil, nil, false, false, nil, err
		}
	}
	w := beginWrite(it)
	if r := in.Reported; r != nil {
		if !inboxreconcile.IsDuplicateReported(it.Chain, func(e InboxChainEntry) (bool, string) { return e.Kind == ChainReported, e.Detail }, r.Text) {
			b.chainAdd(it, InboxChainEntry{Kind: ChainReported, At: now,
				Text:   i18n.T(b.userLang(), "assistant-inbox_chain.reported", i18n.Args{"text": r.Text}),
				Detail: r.Text, Via: r.By})
		}
	}
	if r := strings.TrimSpace(in.Recap); r != "" {
		it.Recap = clip(r, recapMax)
	}
	titleIgnored := false
	if title := strings.TrimSpace(in.Title); title != "" {
		if suggestWritesTitle(it) {
			it.Title, it.TitleBy = clip(oneLine(title), 40), TitleByAssistant
		} else {
			titleIgnored = true
		}
	}
	if summary := strings.TrimSpace(in.Summary); summary != "" {
		it.Summary, it.TitleBy = clip(oneLine(summary), 80), TitleByAssistant
	}
	for _, id := range in.Related {
		relate(it, b.items[strings.TrimSpace(id)])
	}
	var card *MessageCard
	var handed *handoffCard
	stop, autoStartNow, autoStartFuture, autoNotifyReady, autoNotifyTrigger := false, false, false, false, 0
	if from == nil && in.Kind == "" && in.Follow == nil && it.open() && it.Handling != nil && it.Handling.State == HandlingLooking &&
		(in.TaskLink == nil || strings.TrimSpace(in.Recap) != "" || in.Reported != nil) {
		// No kind or follow: this turn offers nothing new to confirm, so the event goes back to where it was.
		back := inboxreconcile.ResolveRecapOnlyBackState(it.Agent.Back, it.Suggestion != nil, HandlingLooking, HandlingFailed, HandlingDone)
		it.Agent.Wake = false
		if back == HandlingWaiting {
			agentStopped := len(it.Chain) > 0 && it.Chain[len(it.Chain)-1].Kind == ChainAgentStopped
			b.resumeInboxWaiting(it, now)
			if agentStopped {
				// The stop turn's recap consumed its restoration point; later turns must not restore it again.
				it.Agent.Back = ""
			}
		} else {
			b.setHandling(it, back, "", now)
		}
	}
	var timing *inboxreconcile.Timing
	var shadowSnap outboundcomposeadapt.InboxShadowSnapshot
	if in.Kind != "" && it.open() {
		if from != nil {
			for i := range it.Handoffs {
				if it.Handoffs[i].MachineID == from.MachineID && it.Handoffs[i].SessionID == from.SessionID {
					it.Handoffs[i].PendingSuggestion = false
				}
			}
		}
		if legacySuggestion(it) != nil {
			it.SuggestSeq = max(it.SuggestSeq, 1)
		}
		resolvedLinks := inboxcontext.ResolveSuggestionLinks(in.Links, in.Artifacts, in.Text, in.Note)
		if in.Kind == SuggestReply && !in.Handback {
			ownerInstr := inboxItemOwnerInstruction(it, from)
			if dg, hText, hNote, hLinks, cov, reason, n := cardpolicy.EvaluateInboxReplyGrounding(b.userLang(), it.Connector, it.Title, it.Preview, it.Context, in.Text, ownerInstr, nil); dg {
				s.logf("inbox: grounding_downgrade item=%s coverage=%s reason=%s ungrounded=%d", it.ID, cov, reason, n)
				in.Handback, in.Text, in.Note, in.Mentions, resolvedLinks = true, hText, hNote, nil, hLinks
			}
		}
		gDraftSeq, gDraftSeqKnown := draftSeq, draftSeqKnown
		if in.Kind == SuggestReply && from == nil && it.Agent != nil && it.Agent.turnDraftSeqKnown &&
			(it.Agent.turnDraftSeqFor == "" || it.Agent.turnDraftSeqFor == it.Agent.ProcessingTurn) {
			gDraftSeq, gDraftSeqKnown = it.Agent.turnDraftSeq, true
		}
		g := &InboxSuggestion{Version: it.SuggestSeq + 1, Kind: in.Kind, Text: in.Text, Note: clip(strings.TrimSpace(in.Note), 600),
			Handback: in.Handback, Due: in.Due, Mentions: slices.Clone(in.Mentions), Changes: in.Changes, Links: resolvedLinks, At: now, Cwd: strings.TrimSpace(in.Cwd), Conversation: from,
			ReplyPolicy: cloneReplyPolicySnapshot(policySnap), ReplyInstruction: instructionID, DraftSeq: gDraftSeq, DraftSeqKnown: gDraftSeqKnown}
		if policySnap != nil {
			it.ReplyPolicy = cloneReplyPolicySnapshot(policySnap)
		}
		if from != nil { // the card a reply is written with: the suggesting conversation's prompt's, the twin's first message's
			owner := *from
			g.Owner, g.ToneCard = &owner, s.tonecards().Spoken(owner.SessionID)
		} else if it.Agent != nil {
			g.Owner, g.ToneCard = &SessionRef{MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}, s.tonecards().SpokenOr(it.Agent.SessionID, it.Agent.ToneCard)
		}
		g.SourceOf = suggestionReplyTarget(it)
		if review != nil && in.Kind != SuggestReply && in.Kind != SuggestAgent {
			// The reviewer is provenance, never a reply target for a task.
			g.Conversation, g.SourceOf = nil, review.EventKey
		}
		snapshotReplyPolicy(g, it, replyPolicy)
		if in.Kind == SuggestReply && !in.Handback {
			g.MailTarget = mailTargetOf(it.Mail)
			g.LintReport, g.TelemetryLintReport = outboundvoice.LintInboxReplyReports(outboundVoiceGateMode(s, ctx), g.Text, it.Context, "")
			if composeMode == outboundcompose.ModeEnforce && inboxComposed.PendingActionID() != "" {
				missingDec, dialectRes := inboxComposed.EffectiveAnnotations(inboxComposeApplied)
				g.LintReport, g.Note = outboundvoice.AttachComposeInboxAnnotations(b.userLang(), g.LintReport, g.Note, inboxComposeApplied, g.Text, inboxComposed.BaselineText(), missingDec, dialectRes)
				g.ComposeAnnotated = inboxComposeApplied || missingDec || dialectRes
			}
		}
		if in.Kind == SuggestAgent {
			if agentTarget.SessionID() != "" {
				g.MachineID, g.SessionID, g.TargetTitle, g.Cwd = agentTarget.MachineID(), agentTarget.SessionID(), agentTargetTitle, ""
			} else {
				if m, ok := s.machineByName(ctx, in.Machine); ok {
					g.MachineID = m.ID
				}
				g.Tier, g.Model, g.Readonly = resolvedTier, in.Model, in.Readonly
			}
			lastAuto := ""
			if it.Agent != nil {
				lastAuto = it.Agent.AutoStartOf
			}
			if b.policyTwin(it) != TwinNever {
				g.AutoStartAt, g.AutoStartPaused = inboxautoagent.PlanScheduleForTier(
					cfg.Agent, b.policyAutoAgent(it), it.ResponseTier, in.Kind, in.Handback, from != nil, it.open(), it.Last, lastAuto, now, loc)
			}
		}
		if in.Kind == SuggestHandoff {
			g.MachineID, g.SessionID, g.TargetTitle = handoffTarget.MachineID, handoffTarget.SessionID, handoffTarget.Title
		}
		if samePendingReply(it, g) {
			if it.Suggestion != nil && len(it.Suggestion.Links) == 0 && len(g.Links) > 0 && suggestionAttempt(it, it.Suggestion.Version) == nil {
				it.Suggestion.Links = g.Links
			}
			// The reply and its authority/target are unchanged. Keep its card/version and any failed or uncertain
			// attempt, while still saving this call's independently supplied recap/title/relationship updates.
			goto suggestionKept
		}
		if it.Follow != nil && inboxreconcile.ShouldClearFollowOnSuggest(from == nil, in.Kind, in.Outcome, in.Handback, it.Follow.TargetKind) {
			it.Follow = nil
		}
		it.SuggestSeq++
		timing = it.timing.ForWrite(it.Last, in.ProcessingTurn, it.SuggestSeq, from == nil)
		it.Suggestion = g
		if in.Kind == SuggestReply && !in.Handback && composeMode == outboundcompose.ModeShadow {
			shadowSnap = s.snapshotInboxShadowLocked(it, owner, from, g.Version, g.Text, "")
		}
		autoStartNow = g.AutoStartAt != nil && !g.AutoStartAt.After(now)
		autoStartFuture = g.AutoStartAt != nil && g.AutoStartAt.After(now)
		if from == nil && it.Agent != nil && it.Agent.AutoAgentNotify != nil && it.Agent.AutoAgentNotify.AgentStopped {
			if inboxautoagent.ShouldNotifyOnSuggestion(in.Kind, in.Outcome, in.Handback) {
				autoNotifyReady, autoNotifyTrigger = true, it.Agent.AutoAgentNotify.TriggerVersion
			} else {
				it.Agent.AutoAgentNotify = nil
			}
		}
		inheritReplyUncertainty(it, g, g.Text)
		var link *InboxChainLink
		if from == nil {
			it.Agent.Wake, it.Agent.Back = false, ""
			b.setHandling(it, HandlingDone, "", now)
			link = &InboxChainLink{Type: LinkSession, MachineID: it.Agent.MachineID, SessionID: it.Agent.SessionID}
		} else {
			clearDraft(it)
			link = &InboxChainLink{Type: LinkSession, MachineID: from.MachineID, SessionID: from.SessionID}
		}
		l := b.userLang()
		if in.Kind == SuggestConclusion {
			b.chainAdd(it, InboxChainEntry{Kind: ChainConcluded, At: now, Text: i18n.T(l, "assistant-inbox_chain.concluded"), Detail: in.Text})
			if in.Outcome == "done" && !(review != nil && in.Handback) {
				it.Suggestion = nil
				b.file(it, now, doneByManager)
				if from != nil {
					stop = b.closeHandling(it, "read", now) // a processing conversation still on it stops
				} else {
					clearClosedAgent(it.Agent)
				}
			} else {
				it.Tier = TierFYI
			}
		} else {
			chainText := inboxreconcile.SuggestionChainText(l, in.Kind, in.Handback, handoffTarget.Main, handoffTarget.Title, g.SessionID, g.TargetTitle)
			b.chainAdd(it, InboxChainEntry{Kind: ChainHandling, At: now, Text: chainText, Detail: clip(in.Text, 600), Link: link})
		}
		if in.Kind == SuggestReply && from == nil {
			card = messageCardOf(it)
		}
		if review == nil {
			handed = handoffCardOf(it, g, in.Outcome)
		}
	}
suggestionKept:
	if in.Follow != nil && it.open() {
		if from == nil && in.Kind == "" && it.Suggestion != nil &&
			inboxreconcile.ShouldClearSuggestionOnFollow(it.Suggestion.Kind, it.Suggestion.Handback) {
			it.Suggestion = nil
		}
		if g := legacySuggestion(it); g != nil {
			it.SuggestSeq = max(it.SuggestSeq, 1)
			it.Suggestion = g
		}
		keepAgent := from == nil && it.Handling != nil && it.Handling.State == HandlingAgent
		b.waitForOtherSide(it, follow, ViaAssistant, now, loc, true)
		if keepAgent {
			// The follow is this turn's outcome, but the current Agent still owns the matter until it stops.
			it.Agent.Back = HandlingWaiting
			b.setHandling(it, HandlingAgent, "", now)
		}
	}
	if from == nil && it.Agent != nil {
		it.Agent.RecoveryAttempts, it.Agent.TurnRetries = 0, 0
	}
	if review != nil {
		b.finishExternalReview(it, in)
		b.noteTriaged(it)
	}
	id := it.ID
	version := it.SuggestSeq
	b.settle(w)
	b.mu.Unlock()
	// An undone suggestion gets no card, and the conversation hears it failed: the inbox must not promise what a
	// restart would lose. Undone, the event is back where the turn found it, so handing it in again works. One that
	// something else moved meanwhile stays (that move's save writes the row) and goes on as kept.
	receipt := timing.Writing(version, suggested)
	s.saveInboxRows(ctx, []*InboxItem{it}, nil, nil, s.undoWrites([]*inboxWrite{w}, "its suggestion"), nil, false, receipt, w)
	receipt.Report(w.undone, s.logf)
	if w.undone {
		return id, nil, from, titleIgnored, cwdFallback, linkRes, errInboxNotPersisted
	}
	if shadowSnap.Valid() {
		s.shadowComposeInboxReply(ctx, shadowSnap)
	}
	if sent, err := s.autoSendSuggestion(ctx, id, version); sent || err != nil {
		return id, nil, from, titleIgnored, cwdFallback, linkRes, err
	}
	if autoNotifyReady {
		notifyAutoAgentReady(ctx, s, id, version, autoNotifyTrigger)
	}
	if autoStartNow {
		go checkInboxAutoAgents(context.WithoutCancel(ctx), s, time.Now())
	} else if autoStartFuture {
		syncInboxAutoStartWake(s, cfg.Agent, time.Now())
	}
	if card != nil {
		s.messageCard(ctx, id, *card)
	}
	if handed != nil {
		s.postHandoffCard(ctx, *from, id, *handed)
	}
	if stop {
		s.tellSoon(ctx, it)
	}
	return id, nil, from, titleIgnored, cwdFallback, linkRes, nil
}

func (s *Service) inboxOriginAllowsTaskLink(ctx context.Context, sessionID, itemID string) bool {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[sessionID]
	return o != nil && o.Origin == OriginInbox && (o.Ref == "" || o.Ref == itemID)
}

// suggestWritesTitle is whether the processing conversation may name a chat event. Grouped events keep their
// connector block too, so Group / Lark identify the chat; connector threads and source-titled items keep their title.
func suggestWritesTitle(it *InboxItem) bool {
	return (it.Group != nil || it.Lark != nil) && it.Mail == nil && it.Doc == nil && it.Moment == nil
}

// inboxDraft keeps the reply drafted in conversation sessionID (inbox_draft, the older name): suggest with kind reply.
func (s *Service) inboxDraft(ctx context.Context, sessionID, text, note string, proposed []DocChange, processingTurn string) (string, *DocChange, error) {
	id, refused, err := s.suggest(ctx, sessionID, suggestIn{Kind: SuggestReply, Text: text, Note: note, Changes: proposed, ProcessingTurn: processingTurn})
	var se errSuggestion
	if err != nil && !errors.Is(err, errInboxNotPersisted) && !errors.Is(err, errSuggestFiled) && !errors.Is(err, errStaleInboxTurn) && !errors.As(err, &se) {
		return "", nil, nil
	}
	return id, refused, err
}

func (s *Service) toolInboxSuggest(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var in suggestIn
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	_, refused, from, titleIgnored, cwdFallback, linkRes, err := s.suggestFromWithLink(ctx, self, in)
	if err != nil {
		return "", err
	}
	if refused != nil {
		return "", fmt.Errorf("change %+v is not one the item lists (ref, field and one of its values)", *refused)
	}
	return inboxreconcile.AppendCwdFallbackNotice(taskapp.FormatInboxSuggestReply(linkRes, in.Kind != "", in.Follow != nil,
		strings.TrimSpace(in.Recap) != "", in.Reported != nil, from != nil, titleIgnored), cwdFallback), nil
}

// legacySuggestion is an AI twin draft stored before suggestions, as a reply suggestion (version 1); nil for none.
func legacySuggestion(it *InboxItem) *InboxSuggestion {
	a := it.Agent
	if it.Suggestion != nil || it.Handling != nil || a == nil || a.State != AgentDrafted || strings.TrimSpace(a.Draft) == "" {
		return nil
	}
	at := it.UpdatedAt.UTC()
	if a.DraftedAt != nil {
		at = a.DraftedAt.UTC()
	}
	return &InboxSuggestion{Version: 1, Kind: SuggestReply, Text: a.Draft, Note: a.Note, Changes: a.Changes, At: at}
}

// currentSuggestion is the item's suggestion as listed (an old draft's too).
func currentSuggestion(it *InboxItem) *InboxSuggestion {
	if it.Suggestion != nil {
		return it.Suggestion
	}
	return legacySuggestion(it)
}

func collectInboxChainAgents(it *InboxItem) []inboxreconcile.ChainAgentTarget {
	return inboxreconcile.CollectChainAgents(it.Chain, func(e InboxChainEntry) (string, string, string, bool) {
		if e.Kind != ChainAgent || e.Link == nil || e.Link.Type != LinkSession {
			return "", "", "", false
		}
		return e.Link.MachineID, e.Link.SessionID, e.Text, true
	})
}

func validateReusableInboxAgent(ctx context.Context, s *Service, selfSid string, chainAgents []inboxreconcile.ChainAgentTarget, rawMachine, rawSession string) (inboxreconcile.ChainAgentTarget, string, error) {
	target, title, err := inboxreconcile.ResolveReusableAgentTarget(chainAgents, rawMachine, rawSession, selfSid,
		func(raw string) string { m, _ := s.deviceByMachine(s.devices(ctx), raw); return m.ID },
		s.sameMachine,
		func(m, sid string) bool { return inboxSessionDeleted(ctx, s, m, sid) },
		func(m, sid string) (proto.Session, bool, bool) { return s.inboxAgentSession(ctx, m, sid) },
		stoppedAgent, ownTitle)
	if err != nil {
		return inboxreconcile.ChainAgentTarget{}, "", errSuggestion{err.Error()}
	}
	return target, title, nil
}

func guardInboxAgentCwd(ctx context.Context, s *Service, sessionID, machine, rawCwd, fallbackCwd string, allowReject bool) (string, bool, error) {
	if strings.TrimSpace(rawCwd) == "" {
		return "", false, nil
	}
	target, hasTarget := s.machineByName(ctx, cmp.Or(machine, s.settings(ctx).MachineID))
	callerSpace, _ := s.selfSpace(ctx, sessionID)
	cat := workdirCatalog(target, s.tracks(ctx))
	judge := func(p string) (bool, bool) {
		v := cat.JudgeWorkdir(identity.NodePath(p))
		return v == spaceprofile.WorkdirVerdictRejectAssistant(), v.Rejected() && v != spaceprofile.WorkdirVerdictRejectAssistant()
	}
	spaceAt := identity.SpaceAt
	if hasTarget {
		spaceAt = func(p string) string { return s.spaceSlugAt(ctx, target, p) }
	}
	return inboxreconcile.GuardInboxAgentCwd(rawCwd, target.Home, target.HomeReal, callerSpace, fallbackCwd, allowReject, judge, identity.IsMainAssistantDir, spaceAt)
}

func activeReplyMentions(text string, mentions []InboxMention) []InboxMention {
	return outboundtext.ActiveReplyMentions(text, mentions)
}

func inboxItemOwnerInstruction(it *InboxItem, from *SessionRef) string {
	instr, fm, fs := "", "", ""
	if it.ReplyInstruction != nil {
		instr = it.ReplyInstruction.Detail
	}
	if from != nil {
		fm, fs = from.MachineID, from.SessionID
	}
	return inboxreconcile.OwnerReplyInstruction(it.Chain, instr, fm, fs, func(e InboxChainEntry) (string, string, string, string, string, string) {
		if e.Link != nil {
			return e.Kind, e.Via, e.Detail, e.Link.Type, e.Link.MachineID, e.Link.SessionID
		}
		return e.Kind, e.Via, e.Detail, "", "", ""
	})
}

func (s *Service) observeInboxTiming(machine, session string, items []proto.Item) {
	s.inbox.timings.Observe(machine, session, items, s.logf)
}
