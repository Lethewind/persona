package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/custody"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext/history"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The processing conversation (docs/assistant/inbox.md): each Needs you event binds one conversation by event id.
// Later notes go to that conversation instead of starting over; a gone or cross-engine session is replaced with recap and chain.

// inboxNote is something waiting to be told an event's conversation (prompts/inbox/handling/<Name>.md).
type inboxNote struct {
	Name        string               `json:"name"`
	Text        string               `json:"text,omitempty"`
	Edited      bool                 `json:"edited,omitempty"`
	AutoStarted bool                 `json:"auto_started,omitempty"`
	Failed      bool                 `json:"failed,omitempty"`
	Context     string               `json:"context,omitempty"`
	Machine     string               `json:"machine,omitempty"`
	Session     string               `json:"session,omitempty"`
	Continued   bool                 `json:"continued,omitempty"`
	Who         string               `json:"who,omitempty"`
	Next        string               `json:"next,omitempty"`
	TaskID      assistantwire.TaskID `json:"task_id,omitempty"`
	Checks      int                  `json:"checks,omitempty"`
	// Deferred holds this programmatic wake out of every direct delivery path until the unified scheduler admits it.
	// Pending is persisted but never listed, so this is durable internal bookkeeping rather than client wire state.
	Deferred bool `json:"deferred,omitempty"`
	Retry    bool `json:"retry,omitempty"` // held while the retry waits for its linked Agent
}

func renderNote(n inboxNote, owner string) string { return renderNoteIn(n, owner, "") }

func renderNoteIn(n inboxNote, owner, language string) string {
	return prompts.RenderInboxHandlingNote(n.Name, prompts.InboxHandlingNote{Language: language, Owner: owner, Text: n.Text, Edited: n.Edited, AutoStarted: n.AutoStarted, Failed: n.Failed,
		Context: n.Context, Machine: n.Machine, Session: n.Session, Continued: n.Continued, Who: n.Who, Next: n.Next, TaskID: string(n.TaskID), Checks: n.Checks})
}

// chainLine is a chain entry as the conversation reads it, its time in loc (the user's zone).
func chainLine(e InboxChainEntry, loc *time.Location) string {
	return inboxreconcile.FormatChainLine(e.At, e.Text, e.Detail, loc)
}

// tell queues a note for the event's conversation; wake: it asks the conversation to work (a turn starts). With no
// conversation, a waking note queues one (startInboxAgents carries the notes in its first message). Under b.mu.
func (b *inboxBook) tell(it *InboxItem, n inboxNote, wake bool, now time.Time) {
	a := it.Agent
	if a == nil {
		return
	}
	a.queueNote(n)
	if !wake {
		return
	}
	b.wakeInboxConversation(it, now)
}

// wakeInboxConversation applies tell's wake bookkeeping without adding another note. A wake also consumes an
// off-transition interruption: this turn, rather than another escalation for the same Last, owns the recovery. Under b.mu.
func (b *inboxBook) wakeInboxConversation(it *InboxItem, now time.Time) {
	a := it.Agent
	a.Wake = true
	a.InterruptedByDisable = false
	if h := it.Handling; h != nil && h.State != HandlingLooking {
		a.Back = h.State
	}
	t := now.UTC()
	a.StartedAt = &t
	a.DebounceUntil = time.Time{}
	if a.SessionID == "" {
		a.State, a.Attempts, a.RetryAfter, a.Error = AgentQueued, 0, nil, ""
	}
}

// queueInboxWake records a capped source notification immediately. An item already occupying a processing slot reuses
// it; otherwise the note is held at the item's original first-deferred time until admitInboxSourceWake. Under b.mu.
func (b *inboxBook) queueInboxWake(it *InboxItem, n inboxNote, reuseSlot bool, now time.Time) {
	a := it.Agent
	if a == nil {
		return
	}
	n.Deferred = true
	a.queueNote(n)
	if reuseSlot || inboxConversationRunning(it) {
		b.admitInboxSourceWake(it, now)
		return
	}
	if a.DeferredAt == nil {
		t := now.UTC()
		a.DeferredAt = &t
	}
}

func clearTurnRetry(a *InboxAgent, forceBackoff bool) {
	a.TurnRetries = 0
	a.Pending, a.deliveryFails, a.deliveryAfter = inboxreconcile.ClearSupersededContinue(a.Pending, func(n inboxNote) bool { return n.Name == prompts.NoteContinue }, a.deliveryFails, a.deliveryAfter, forceBackoff)
}

// admitInboxSourceWake releases every held note on one item in its original order and applies the same handling and
// restoration transitions as the former immediate paths. The caller has already reserved a slot, or the item is
// reusing its own active slot. Under b.mu.
func (b *inboxBook) admitInboxSourceWake(it *InboxItem, now time.Time) {
	a := it.Agent
	if a == nil {
		return
	}
	clearTurnRetry(a, false)
	inboxreconcile.ReplayDeferredNotes(a.Pending,
		func(n *inboxNote) bool { return n.Deferred },
		func(n *inboxNote) { n.Deferred = false },
		func(n inboxNote, _ *bool) {
			handlingState := ""
			if it.Handling != nil {
				handlingState = it.Handling.State
			}
			matchesTask := it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask && it.Follow.TaskID == n.TaskID
			inboxreconcile.AdmitDeferredNoteTransition(n.Name, handlingState, a.Back, HandlingLooking, HandlingWaiting, HandlingAgent, HandlingDone,
				it.Handling != nil, it.Suggestion != nil, inboxCurrentAgentStopNote(it, n), matchesTask, taskapp.IsTaskProgressToken(n.Text),
				func() { b.wakeInboxConversation(it, now) },
				func(st string) { b.setHandling(it, st, "", now) },
				func(bk string) { a.Back = bk },
				func(fn func()) { started := a.StartedAt; fn(); a.StartedAt = started },
				func() { stampTaskEventWake(it, n.TaskID, now) },
				func() { it.Follow.CheckAt, it.Follow.Due = nil, false })
		})
	a.DeferredAt = nil
	a.WakeSlot = a.Wake && !inboxOrdinaryRunning(it)
}

// flushInboxWakes is the uncapped user/new-counterpart-message path: replay every held source transition in order,
// then let the caller's own waking note establish the combined turn's restoration point. No programmatic reservation
// survives this uncapped path. Under b.mu.
func (b *inboxBook) flushInboxWakes(it *InboxItem, now time.Time) {
	a := it.Agent
	if a == nil {
		return
	}
	b.admitInboxSourceWake(it, now)
	a.DeferredAt, a.WakeSlot = nil, false
}

// inboxCurrentAgentStopNote reports whether a stop belongs to the latest Agent link, rather than an older Agent whose
// result is informational only. Under b.mu.
func inboxCurrentAgentStopNote(it *InboxItem, n inboxNote) bool {
	latest := inboxLatestAgentLink(it)
	return latest != nil && latest.MachineID == n.Machine && latest.SessionID == n.Session
}

// inboxDeferredAgentStop reports a settled current-Agent result whose notification is still held for capacity. Only
// current stops enter the deferred queue; an older Agent's stop is informational and is queued by tell instead.
// Under b.mu.
func inboxDeferredAgentStop(it *InboxItem) bool {
	return it.Agent != nil && slices.ContainsFunc(it.Agent.Pending, func(n inboxNote) bool {
		return n.Deferred && n.Name == prompts.NoteAgentStopped && inboxCurrentAgentStopNote(it, n)
	})
}

// dropInboxWakes discards held work when handling fails or closes; informational notes already eligible for delivery
// keep their existing behavior. Under b.mu.
func (b *inboxBook) dropInboxWakes(it *InboxItem) {
	a := it.Agent
	if a == nil {
		return
	}
	a.Pending = inboxreconcile.DropNotes(a.Pending,
		func(n inboxNote) bool { return !n.Deferred && !n.Retry && n.Name != prompts.NoteContinue },
		func(n inboxNote) {
			if n.Name == prompts.NoteTaskEvent && n.TaskID != "" {
				clearTaskEventKey(it, n.TaskID)
			}
		})
	a.DeferredAt, a.WakeSlot = nil, false
}

// setHandling moves the event's processing state, and mirrors it on Agent for the apps from before (an Agent's
// running, drafted with the reply, failed). Under b.mu.
func (b *inboxBook) setHandling(it *InboxItem, state, errText string, now time.Time) {
	h := it.Handling
	if h == nil {
		h = &InboxHandling{Owner: HandlingOwner}
		it.Handling = h
	}
	if h.State != state || h.Since == nil {
		t := now.UTC()
		h.Since = &t
	}
	h.State, h.Error = state, errText
	a := it.Agent
	if a == nil {
		return
	}
	a.InterruptedByDisable = false // a newer handling state supersedes the off-transition interruption
	if state != HandlingAgent {
		a.WakeSlot = false
	}
	h.MachineID, h.SessionID = a.MachineID, a.SessionID
	if g := it.Suggestion; g != nil && g.Kind == SuggestReply && !g.Handback && suggestionAttempt(it, g.Version) == nil &&
		(state != HandlingLooking || a.State != AgentQueued) { // a pending reply must leave a start queued until it has a session
		at := g.At
		a.State, a.Draft, a.Note, a.Changes, a.Error, a.DraftedAt = AgentDrafted, g.Text, g.Note, g.Changes, "", &at
		return
	}
	a.Draft, a.Note, a.Changes = "", "", nil
	a.State, a.Error = inboxreconcile.MirrorAgentState(state, a.State, errText, HandlingLooking, HandlingAgent, HandlingFailed, AgentQueued, AgentRunning, AgentFailed, AgentSkipped)
}

// failHandling: the conversation failed or timed out: back to Needs you without a suggestion, the chain says why.
// Under b.mu.
func (b *inboxBook) failHandling(it *InboxItem, reason string, now time.Time) {
	it.Suggestion = nil
	if it.Agent != nil {
		it.Agent.Wake, it.Agent.TurnRetries = false, 0
		it.Agent.InterruptedByDisable = false // a later genuine failure supersedes an off-transition interruption
	}
	b.dropInboxWakes(it)
	b.setHandling(it, HandlingFailed, reason, now)
	b.chainAdd(it, InboxChainEntry{Kind: ChainFailed, At: now.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain.failed"), Detail: reason})
}

// closeHandling: the event is over (the user filed it, replied elsewhere…): its suggestion goes, and a conversation
// still on it (or with a suggestion out) is told to stop; why is how (prompts/inbox/handling/closed.md). It says
// whether there is something to tell. Under b.mu.
func (b *inboxBook) closeHandling(it *InboxItem, why string, now time.Time) bool {
	if it.Suggestion != nil && it.Suggestion.AutoStartAt != nil {
		it.Suggestion.AutoStartAt = nil
	}
	a := it.Agent
	if a == nil {
		return false
	}
	active := it.Handling != nil && it.handled() && !(it.Suggestion != nil && it.Suggestion.Kind == SuggestConclusion && it.Handling.State == HandlingDone)
	if b.items[it.ID] == it {
		if b.closing.Decision(it) == nil && !it.open() {
			// Reconstruct only the pre-close fields used for admission.
			prev := InboxItem{Agent: a, Handling: it.Handling}
			b.closing.Begin(it, inboxConversationRunning(&prev))
		}
		var am, as, lm, ls string
		if a.AutoAgentNotify != nil {
			am, as = a.AutoAgentNotify.MachineID, a.AutoAgentNotify.SessionID
		}
		if latest := inboxLatestAgentLink(it); latest != nil {
			lm, ls = latest.MachineID, latest.SessionID
		}
		if t, ok := inboxautoagent.ExtractCloseHardBrakeTarget(it.ID, why, a.MachineID, a.SessionID,
			a.AutoAgentNotify != nil, a.AutoAgentNotify != nil && a.AutoAgentNotify.AgentStopped,
			am, as, it.Handling != nil && it.Handling.State == HandlingAgent, lm, ls); ok {
			b.closing.Stage(it, t)
		}
	}
	if it.Handling == nil {
		it.retireTurn(false)
		return false
	}
	it.Suggestion = nil
	clearClosedAgent(a)
	b.setHandling(it, HandlingDone, "", now)
	if !active || a.SessionID == "" {
		return false
	}
	a.queueNote(inboxNote{Name: prompts.NoteClosed, Text: why})
	return true
}

func clearClosedAgent(a *InboxAgent) {
	if a == nil {
		return
	}
	a.Wake, a.Back, a.Pending, a.RecoveryAttempts, a.TurnRetries = false, "", nil, 0, 0
	a.RetryAfter, a.Attempts, a.InterruptedByDisable = nil, 0, false
	if a.State == AgentRunning || a.State == AgentQueued {
		a.State = AgentSkipped
	}
	a.StartedAt, a.DeferredAt, a.WakeSlot, a.AutoAgentNotify = nil, nil, false, nil
	a.DebounceUntil, a.deliveryFails, a.deliveryAfter = time.Time{}, 0, time.Time{}
}

// detachTurn isolates every mutable record touched by closure from a rollback snapshot.
func (it *InboxItem) detachTurn() {
	it.Handling = inboxreconcile.CopyRecord(it.Handling)
	it.Suggestion = inboxreconcile.CopyRecord(it.Suggestion)
	it.Agent = inboxreconcile.CopyRecord(it.Agent)
	if a := it.Agent; a != nil {
		a.Pending = slices.Clone(a.Pending)
	}
}

// retireTurn preserves history, drafts, send receipts and the session for a future
// real wake. Reopening must not authorize a delayed result from the old prompt.
func (it *InboxItem) retireTurn(reopening bool) {
	if it.Suggestion != nil {
		it.Suggestion.AutoStartAt = nil
	}
	a := it.Agent
	if a == nil {
		return
	}
	notes, _ := inboxreconcile.FilterClosedPendingNotes(a.Pending, func(n inboxNote) bool { return n.Name == prompts.NoteClosed })
	clearClosedAgent(a)
	if reopening {
		a.Of, a.ProcessingTurn = it.Last, rand.Text()
	} else {
		a.Pending = notes
	}
	if h := it.Handling; h != nil && (h.State == HandlingLooking || h.State == HandlingAgent) {
		h.State = HandlingDone
	}
}

func inboxChatCooldownKey(it *InboxItem) string {
	if it == nil {
		return ""
	}
	lark := cmp.Or(it.Lark, &InboxLark{})
	return inboxautoagent.ChatCooldownKey(it.Source, it.Kind, lark.AccountID, lark.FeedID,
		cmp.Or(it.Group, &InboxGroup{}).Thread, cmp.Or(it.Connector, &InboxConnector{}).Thread,
		it.Lark != nil, it.Lark != nil && it.Lark.IsGroup, it.Group != nil, it.Mail != nil, it.Doc != nil, it.Moment != nil)
}
func inboxItemCooldownRemaining(b *inboxBook, it *InboxItem, cfg InboxAgentConfig, now time.Time) time.Duration {
	return b.activeChats.Remaining(inboxChatCooldownKey(it), inboxautoagent.EffectiveActiveChatCooldown(cfg), now)
}
func inboxItemDebounceEnabled(b *inboxBook, it *InboxItem, cfg InboxAgentConfig, now time.Time) bool {
	return it != nil && inboxautoagent.ChatDebounceDuration(it.Kind, it.Lark != nil, it.Lark != nil && it.Lark.IsGroup,
		it.Group != nil, it.Mail != nil, it.Doc != nil, it.Moment != nil, inboxItemCooldownRemaining(b, it, cfg, now), cfg) > 0
}
func (b *inboxBook) noteOwnerChatActive(it *InboxItem, at, now time.Time) {
	b.activeChats.Record(inboxChatCooldownKey(it), at, now)
}

// ownSend: the source says the newest message of the item is the user's, and it is a reply Persona sent (nothing came
// in since): not a separate reply the user made in the source. SentOf still proves this after a due check or another
// wake has temporarily moved handling out of waiting. Under b.mu.
func ownSend(it *InboxItem, last string) bool {
	a := it.Agent
	return a != nil && it.Handling != nil && a.SentOf != "" && a.SentOf == it.Last && (last == "" || it.holdsLast(last))
}

// escalate hands the manager its work, under b.mu: a newly triaged Needs you event (recent) gets a processing
// conversation (queued); new content of an event that has one — being handled, or triaged Needs you again — is sent into
// that conversation. It returns the items it moved, settled (inbox_rollback.go).
func (b *inboxBook) escalate(since, now time.Time) []*inboxWrite {
	return b.escalateWithPolicy(since, now, replyPolicySpec{})
}

func (b *inboxBook) escalateWithPolicy(since, now time.Time, policy replyPolicySpec, only ...inboxMove) []*inboxWrite {
	changed, _ := b.escalateWithPolicyAndDebounce(since, now, policy, nil, InboxAgentConfig{}, only...)
	return changed
}

func (b *inboxBook) escalateWithPolicyAndDebounce(since, now time.Time, policy replyPolicySpec, rawPolicy *assistantwire.InboxReplyPolicyConfig, cfg InboxAgentConfig, only ...inboxMove) (changed, taskWrites []*inboxWrite) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if len(only) > 0 && !slices.Contains(only, inboxMove{it.ID, it.Last}) {
			continue
		}
		a := it.Agent
		if it.VisibilityExcluded || !it.open() || it.externallyRouted() || it.Context == "" ||
			a != nil && (a.Of == it.Last && !a.InterruptedByDisable || a.savingRetry) {
			continue
		}
		twin := b.policyTwin(it)
		var agentOf, agentSID string
		var agentStarted, agentWake, agentReady bool
		if a != nil {
			agentOf, agentSID, agentStarted, agentWake, agentReady = a.Of, a.SessionID, a.StartedAt != nil, a.Wake, a.hasReadyPending()
		}
		if inboxreconcile.EscalationSkipped(it.Source, it.Kind, it.Last, a != nil, agentOf, agentSID,
			false, agentStarted, agentWake, agentReady, it.Handling != nil && it.Handling.State == HandlingLooking,
			twin == TwinNever, twin == TwinFirst, replyPolicyQueueBlocked(it, rawPolicy), replyPolicyQueuePending(it, rawPolicy), replyPolicyAllowsQueueLocked(it, policy),
			it.handlesNewMessages(), it.tiered(), it.handled(), it.Tier == TierAction, inboxautoagent.ShouldAutoEscalate(it.ResponseTier, twin, it.handlesNewMessages(), len(only) > 0),
			it.UpdatedAt.After(since)) {
			continue
		}
		w := beginWrite(it)
		resetInboxFollowChecks(it)
		if a == nil {
			a = &InboxAgent{State: AgentQueued}
			it.Agent = a
		}
		a.Of, a.Task, a.Reason, a.TurnRetries = it.Last, it.Summary, it.Reason, 0
		b.flushInboxWakes(it, now)
		note := inboxNote{Name: prompts.NoteNewMessages, Context: it.Context}
		hasUserPending := slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages })
		deadline, coalesced := time.Time{}, false
		a.Pending, deadline, coalesced = inboxautoagent.PlanChatMessageNote(a.Pending, note,
			func(n inboxNote) bool { return !n.Deferred && n.Name == prompts.NoteNewMessages },
			hasUserPending, len(only) > 0, it.Kind, it.Lark != nil, it.Lark != nil && it.Lark.IsGroup,
			it.Group != nil, it.Mail != nil, it.Doc != nil, it.Moment != nil,
			inboxItemCooldownRemaining(b, it, cfg, now), it.UpdatedAt, it.ArrivedAt, now, cfg)
		if coalesced {
			a.told++
			b.wakeInboxConversation(it, now)
		} else {
			b.tell(it, note, true, now)
		}
		a.DebounceUntil = deadline
		it.timing.Queue(it.Last, !deadline.IsZero())
		b.setHandling(it, HandlingLooking, "", now)
		b.settle(w)
		changed = append(changed, w)
	}
	taskWrites = changed
	if legacyReplyPolicyConfig(rawPolicy) {
		taskWrites = inboxreconcile.FilterReadyNotes(changed, func(w *inboxWrite) bool {
			return replyPolicyQueuePending(w.it, rawPolicy) || replyPolicyQueueBlocked(w.it, rawPolicy)
		})
	}
	return changed, taskWrites
}

// conversationsByEvent are the processing conversations by the event they were started for (their origin's ref),
// the newest live (non-deleted) one of each.
func (s *Service) conversationsByEvent(ctx context.Context) map[string]SessionRef {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return nil
	}
	type candidate struct {
		ref, machine, sid string
		at                time.Time
	}
	cands := inboxreconcile.CollectMapEntries(b.m, func(sid string, o *convOrigin) (candidate, bool) {
		return candidate{ref: o.Ref, machine: o.MachineID, sid: sid, at: o.At}, o.Origin == OriginInbox && o.Ref != ""
	})
	b.mu.Unlock()
	deletedRows, delErr := s.deletedConversationsSnapshot(ctx)
	deletedIDs := inboxreconcile.MapKeySet(deletedRows, func(r deletedConversation) string { return r.ID })
	return inboxreconcile.SelectNewestLiveOrigins(cands,
		func(c candidate) string { return c.ref },
		func(c candidate) time.Time { return c.at },
		func(c candidate) bool {
			return delErr == nil && len(deletedRows) > 0 && inboxOriginDeleted(s, deletedRows, deletedIDs, c.machine, c.sid)
		},
		func(c candidate) SessionRef { return SessionRef{MachineID: c.machine, SessionID: c.sid} },
	)
}

func inboxOriginDeleted(s *Service, rows map[string]deletedConversation, ids map[string]bool, machine, sid string) bool {
	if machine == "" {
		return ids[sid]
	}
	return slices.ContainsFunc(s.physicalAliases(machine), func(alias string) bool {
		_, ok := lookupRuntimeListID(rows, alias, sid)
		return ok
	})
}

// deliverPending delivers what waits for the events' conversations.
func (s *Service) deliverPending(ctx context.Context) {
	b := &s.inbox
	cfg := s.inboxConfig(ctx).Agent
	now := time.Now()
	clearInboxDebouncesForCfg(ctx, s, cfg, now)
	b.mu.Lock()
	var todo []*InboxItem
	for _, it := range b.items {
		if a := it.Agent; !it.VisibilityExcluded && a != nil && a.SessionID != "" &&
			inboxreconcile.DeliverPendingEligible(it.open(), len(a.Pending), a.hasReadyPending(),
				slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return n.Name != prompts.NoteClosed }),
				slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages }),
				it.handled(), a.Wake, a.WakeSlot, a.DeferredAt != nil, !a.DebounceUntil.IsZero(),
				inboxreconcile.DeliveryReady(now, a.deliveryAfter),
				inboxautoagent.ChatDebounceReady(a.DebounceUntil, now, inboxItemDebounceEnabled(b, it, cfg, now))) {
			todo = append(todo, it)
		}
	}
	b.mu.Unlock()
	for _, it := range todo {
		s.deliverNotes(ctx, it)
	}
}

// inboxProcessingSource tags hub-generated Inbox processing prompts and handling notes so unattended permission
// checks recognize them as non-owner provenance while ProtectUserMessage keeps pasted blocks owner-authored.
func inboxProcessingSource() *proto.MessageSource {
	return &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"}
}

func inboxProcessingPrompt(turn, text string) string {
	return inboxreconcile.FormatProcessingPrompt(turn, text, inboxProcessingSource())
}

var errInboxCrossEngine = errors.New("inbox session engine diverged from configured binding")

// sendInboxSession sends text to an existing inbox session, syncing explicit picks or updated inbox.agent models.
func sendInboxSession(ctx context.Context, s *Service, machine, sid, text string, syncModel bool) (bool, error) {
	params := map[string]any{"session_id": sid, "text": text}
	if syncModel {
		if cross, err := s.models().PrepareInboxSessionSend(ctx, machine, sid, params); err != nil || cross {
			return cross, err
		}
	}
	s.work.mu.Lock()
	s.work.init()
	s.work.sent[[2]string{machine, sid}] = time.Now()
	s.work.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, s.workSendWait(machine, sid))
	defer cancel()
	return false, s.call(cctx, machine, DeviceSessionSend, params, nil)
}

// deliverNotes sends what waits for the event's conversation into it. A conversation found gone is dropped: a note
// that asks for work then queues a new one (carrying the recap and the chain); a send that failed otherwise is tried
// again on the next pass.
func (s *Service) deliverNotes(ctx context.Context, it *InboxItem) {
	b := &s.inbox
	v, _ := b.telling.LoadOrStore(it.ID, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	hello := s.hello(ctx)
	// Hello is a blocking hub RPC. Authorize only after it returns; the live session and pending batch are then read
	// under b.mu, so neither a policy activated during preparation nor a replaced session can reuse the old snapshot.
	fullCfg, configErr := s.inboxConfigFresh(ctx)
	if configErr != nil {
		// Pending notes contain the item's full context. An unknown current boundary leaves them queued, never delivered.
		return
	}
	s.quarantineInboxVisibility(ctx, fullCfg.Visibility)
	enabled, replyPolicy := fullCfg.Agent.Enabled, fullCfg.ReplyPolicy
	policy := compileReplyPolicy(fullCfg.ReplyPolicy)
	owner, language := inboxPromptOwner(hello), answerLanguage(hello.Locale)
	stateCleaned := false
	defer func() {
		if stateCleaned {
			s.saveInbox(ctx, []*InboxItem{it})
		}
	}()
	turnDraftSeq, turnDraftSeqErr := s.approvalDurable().CurrentGlobalSeq(ctx)
	b.mu.Lock()
	if cur := b.items[it.ID]; cur != it {
		// Forgotten (drop) while this was on its way: nothing goes, and the lock this may have put back goes again. One
		// of an item kept under the id since is another's, and stays.
		if cur == nil {
			b.telling.CompareAndDelete(it.ID, mu)
		}
		b.mu.Unlock()
		return
	}
	if !enabled {
		w := b.releaseInboxAgent(it, HandlingFailed, i18n.T(b.userLang(), "assistant-inbox_agent.disabled"), time.Now(), true)
		b.mu.Unlock()
		if w != nil {
			s.saveWrites(ctx, []*inboxWrite{w}, "the disabled AI twin's work")
		}
		return
	}
	a, nowCheck := it.Agent, time.Now()
	if b.filing[it.ID] != nil && b.holdsFiling(b.filing[it.ID]) {
		b.mu.Unlock()
		return
	}
	debounceOn := inboxItemDebounceEnabled(b, it, fullCfg.Agent, nowCheck)
	if a != nil && inboxautoagent.ChatDebounceExpired(a.DebounceUntil, nowCheck, debounceOn) {
		it.timing.Released(it.Last)
		a.DebounceUntil, stateCleaned = time.Time{}, true
	}
	if a == nil || a.SessionID == "" || a.savingRetry {
		b.mu.Unlock()
		return
	}
	if !it.open() {
		kept, dropped := inboxreconcile.FilterClosedPendingNotes(a.Pending, func(n inboxNote) bool { return n.Name == prompts.NoteClosed })
		if inboxreconcile.ClosedAgentNeedsCleanup(len(a.Pending), dropped, it.handled(), a.Wake, a.WakeSlot, a.DeferredAt != nil, !a.DebounceUntil.IsZero()) {
			a.Pending, a.Wake, a.DeferredAt, a.WakeSlot, a.DebounceUntil = kept, false, nil, false, time.Time{}
			stateCleaned = true
		}
	}
	if len(a.Pending) == 0 || !inboxreconcile.DeliveryReady(nowCheck, a.deliveryAfter) ||
		it.Handling != nil && it.Handling.State == HandlingAgent && a.hasRetryNote() {
		b.mu.Unlock()
		return
	}
	machine, sid, wake := a.MachineID, a.SessionID, a.Wake && it.open()
	syncModel := it.open() && (wake || a.Wake || it.Handling == nil || it.Handling.State == HandlingLooking)
	notes := inboxreconcile.FilterReadyNotes(a.Pending, func(n inboxNote) bool { return n.Deferred })
	if len(notes) == 0 || (!inboxautoagent.ChatDebounceReady(a.DebounceUntil, nowCheck, debounceOn) &&
		!slices.ContainsFunc(notes, func(n inboxNote) bool { return n.Name != prompts.NoteNewMessages })) {
		b.mu.Unlock()
		return
	}
	if it.open() && (replyPolicyItemApplies(replyPolicy, it) && (replyPolicyQueueBlocked(it, replyPolicy) || replyPolicyQueuePending(it, replyPolicy)) ||
		!replyPolicyAllowsQueueLocked(it, policy)) {
		b.mu.Unlock()
		return
	}
	// Prepare on a copy. A blocked send must leave the current suggestion and its clocks usable.
	last, seq, gen := it.Last, it.SuggestSeq, b.mark[it.ID]
	prior, told, batch := a.ProcessingTurn, a.told, slices.Clone(a.Pending)
	attempt, turn := it.timing.Prepare(it.Last, it.ArrivedOf, it.ArrivedAt, it.open(), seq)
	b.mu.Unlock()
	// Reauthorize the current item and merged members after any quarantine rollback.
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil || !allowed || ctx.Err() != nil {
		return
	}
	texts := inboxcontext.MapStrings(notes, func(n inboxNote) string { return renderNoteIn(n, owner, language) })
	prompt := inboxProcessingPrompt(turn, strings.Join(texts, "\n\n---\n\n"))
	b.mu.Lock()
	if b.items[it.ID] != it || b.mark[it.ID] != gen || it.Last != last || it.SuggestSeq != seq || it.open() != (turn != "") ||
		it.Agent != a || a.MachineID != machine || a.SessionID != sid || a.savingRetry || a.ProcessingTurn != prior ||
		a.told != told || !slices.Equal(a.Pending, batch) || (b.filing[it.ID] != nil && b.holdsFiling(b.filing[it.ID])) ||
		!attempt.Commit(ctx, &it.timing) {
		b.mu.Unlock()
		return
	}
	if turn != "" {
		a.ProcessingTurn = turn
		a.turnDraftSeq, a.turnDraftSeqKnown, a.turnDraftSeqFor = turnDraftSeq, turnDraftSeqErr == nil, turn
	}
	b.mu.Unlock()
	timing := attempt.Sample()
	crossEngine, err := sendInboxSession(timing.Dispatch(ctx), s, machine, sid, prompt, syncModel)
	if !crossEngine {
		b.timings.Sent(ctx, timing, machine, sid, true, err)
	}
	gone := false
	if err != nil {
		gone = inboxreconcile.SessionSendErrorGone(err,
			func() bool { return inboxSessionDeleted(ctx, s, machine, sid) },
			func() (proto.Session, bool, bool) { return s.inboxAgentSession(ctx, machine, sid) })
		s.logf("inbox: tell the conversation of %s: %v (gone: %v)", it.ID, err, gone)
	}
	now := time.Now()
	retryNow, detached := false, false
	b.mu.Lock()
	// A successful delivery can still acknowledge its notes during an optimistic
	// filing. A committed closure, replacement or newer turn owns all other state.
	filing := b.filing[it.ID]
	pending := filing != nil && filing.close && b.holdsFiling(filing) && err == nil && !crossEngine
	current := turn != "" && a.ProcessingTurn == turn && (it.open() || pending)
	if b.items[it.ID] == it && it.Agent == a && a.SessionID == sid && (current || turn == "" && !it.open()) {
		switch {
		case crossEngine:
			if it.open() && (it.Handling == nil || it.Handling.State != HandlingFailed) &&
				(wake || a.Wake || a.DeferredAt != nil || (it.Handling != nil && it.Handling.State == HandlingLooking)) {
				retryNow, detached = b.detachLost(it, sid, true, true, now), true
			}
		case err == nil:
			a.deliveryFails, a.deliveryAfter, a.RecoveryAttempts, a.DebounceUntil = 0, time.Time{}, 0, time.Time{}
			a.keepToldOthers(notes) // notes queued while it was sent, including held ones, go next time
			if wake && a.told == told {
				a.Wake = false
				if it.Handling == nil || it.Handling.State != HandlingAgent {
					t := now.UTC()
					a.StartedAt = &t
				}
			}
		case gone:
			requeue := it.open() && (wake || a.Wake || a.DeferredAt != nil || (it.Handling != nil && it.Handling.State == HandlingLooking))
			retryNow, detached = b.detachLost(it, sid, requeue, false, now), true
		default:
			a.deliveryFails++
			a.deliveryAfter = now.Add(inboxreconcile.DeliveryBackoff(a.deliveryFails))
		}
	}
	b.mu.Unlock()
	if (err == nil && !crossEngine) || detached {
		stateCleaned = false
		s.saveInbox(ctx, []*InboxItem{it})
	}
	if detached && retryNow {
		s.handInbox(ctx)
	}
}

// tellSoon delivers an item's notes in the background (a request answers first).
func (s *Service) tellSoon(ctx context.Context, it *InboxItem) {
	ctx = context.WithoutCancel(ctx)
	go func() {
		s.deliverNotes(ctx, it)
		s.handInbox(ctx) // one without a conversation is started
	}()
}

func executeInboxHardBrakes(ctx context.Context, s *Service, plans []inboxautoagent.HardBrakeTarget) {
	b := &s.inbox
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	reject := func(m, sid string) bool {
		return inboxautoagent.RejectMatchingInteractions(s.pendingInteractions(), m, sid, s.sameMachine, s.resolve)
	}
	inboxautoagent.RunHardBrakes(plans, &b.hardBrakes, func() string { return s.settings(cctx).MachineID }, s.hub != nil, reject,
		func(m, sid string) (proto.Session, bool, bool) { return s.inboxAgentSession(cctx, m, sid) },
		func(m, sid string, sess proto.Session) bool {
			rejected := reject(m, sid)
			res, err := s.custodyRelease(cctx, custodyReleaseRequest{Target: Device{ID: m, Name: m}, Session: sess, Mode: custody.ReleaseStop(), Tool: "inbox_hard_brake", SystemAuto: true})
			if err != nil {
				s.logf("inbox hard brake %s: %v", short(sid), err)
				return rejected
			}
			return res.Active || res.Settled || res.BlockedRejected || rejected
		},
		func(itemID, autoMachine, autoSid string) (bool, bool) {
			b.mu.Lock()
			defer b.mu.Unlock()
			live := b.items[itemID]
			shared := inboxautoagent.SessionSharedByOtherOpen(b.items, itemID, func(o *InboxItem) bool {
				return o != nil && o.ID != itemID && o.open() &&
					(inboxItemLinksAgent(o, autoMachine, autoSid) || (o.Agent != nil && (o.Agent.SessionID == autoSid || (o.Agent.AutoAgentNotify != nil && o.Agent.AutoAgentNotify.SessionID == autoSid))))
			})
			return live != nil && live.open(), shared
		},
		func(itemID, twinSid, autoMachine, autoSid string) bool {
			t, ok := s.taskOf(cctx, s.canonical(autoMachine), autoSid)
			return ok && t.DoneAt == nil && !t.Cancelled() && (!inboxTodoStandalone(t) || (t.Origin != "" && !inboxOriginMatchesItem(cctx, s, t.Origin, itemID, twinSid)))
		},
		func(itemID, why, autoMachine, autoSid string) {
			var toSave *InboxItem
			b.mu.Lock()
			if cur := b.items[itemID]; cur != nil && !cur.open() {
				b.chainAdd(cur, InboxChainEntry{Kind: ChainAgentStopped, At: time.Now().UTC(), Via: ViaAssistant,
					Text: i18n.T(b.userLang(), inboxautoagent.AutoAgentStoppedChainKey(why)), Link: &InboxChainLink{Type: LinkSession, MachineID: autoMachine, SessionID: autoSid}})
				toSave = cur
			}
			b.mu.Unlock()
			if toSave != nil {
				s.saveInbox(cctx, []*InboxItem{toSave})
			}
		},
		func(itemID, trigger string) { settleInboxSpawnedTodos(cctx, s, itemID, trigger) },
		func(_, twinMachine, twinSid string) bool {
			b.mu.Lock()
			defer b.mu.Unlock()
			return inboxautoagent.SessionSharedByOtherOpen(b.items, "", func(o *InboxItem) bool {
				return o != nil && o.open() && o.Agent != nil && o.Agent.SessionID == twinSid &&
					(twinMachine == "" || o.Agent.MachineID == "" || s.sameMachine(o.Agent.MachineID, twinMachine))
			})
		})
}

func inboxClosedSessionInteraction(s *Service, ix proto.Interaction) (proto.Resolution, bool) {
	if ix.SessionID == "" {
		return proto.Resolution{}, false
	}
	b := &s.inbox
	b.mu.Lock()
	it := b.itemOfAgent(ix.SessionID)
	suppressed := (it != nil && !it.open()) || (it == nil && b.hardBrakes.IsSuppressed(ix.MachineID, ix.SessionID, time.Now()))
	if it != nil && it.open() {
		b.hardBrakes.Unsuppress(ix.MachineID, ix.SessionID)
	}
	b.mu.Unlock()
	if !suppressed {
		return proto.Resolution{}, false
	}
	return inboxautoagent.ClosedSessionInteractionResolution(ix.Kind)
}

// inboxAgentStarted records the Agent an event's conversation started (agent_start from it): the chain links that
// sub-session, the event is In progress (Agent is working) until the conversation hands in what it found.
func (s *Service) inboxAgentStarted(ctx context.Context, self, machine, session, prompt string, spawnedTodoID ...string) {
	if self == "" || session == "" || s.inboxReady(ctx) != nil {
		return
	}
	if hs, ok := ctx.Value(handoffStartKey{}).(*handoffStart); ok {
		s.handoffAgentStarted(hs, machine, session, prompt)
		return
	}
	enabled := s.inboxConfig(ctx).Agent.Enabled
	b := &s.inbox
	b.mu.Lock()
	it := b.itemOfAgent(self)
	if it == nil || !it.open() {
		lateAuto, itemID := it != nil && b.autoStarting[it.ID], ""
		if lateAuto {
			itemID = it.ID
		}
		b.mu.Unlock()
		if lateAuto {
			go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{
				inboxautoagent.NewHardBrakeTarget(itemID, "self_replied", "", "", machine, session),
			})
		}
		return
	}
	now := time.Now()
	if len(spawnedTodoID) > 0 && it.Agent != nil {
		it.Agent.SpawnedTodoIDs = inboxcontext.AppendSpawnedTodoID(it.Agent.SpawnedTodoIDs, spawnedTodoID[0])
	}
	b.chainAdd(it, InboxChainEntry{Kind: ChainAgent, At: now.UTC(), Text: i18n.T(b.userLang(), "assistant-inbox_chain.agent",
		i18n.Args{"title": clip(oneLine(inboxautoagent.StripPromptGuardrail(prompt)), 40)}), Link: &InboxChainLink{Type: LinkSession, MachineID: machine, SessionID: session}})
	if enabled && it.Suggestion == nil {
		t := now.UTC()
		it.Agent.StartedAt = &t
		b.setHandling(it, HandlingAgent, "", now)
	}
	b.mu.Unlock()
	s.saveInbox(ctx, []*InboxItem{it})
}

// settleInboxSpawnedTodos conservatively settles prep to-dos exclusively spawned by itemID's
// processing conversation after the owner replies or explicitly archives the item.
func settleInboxSpawnedTodos(ctx context.Context, s *Service, itemID, trigger string) {
	reasonKey := inboxcontext.SettleReasonKey(trigger)
	if itemID == "" || reasonKey == "" || s.inboxReady(ctx) != nil {
		return
	}
	b := &s.inbox
	b.mu.Lock()
	it := b.items[itemID]
	if it == nil || it.Agent == nil {
		b.mu.Unlock()
		return
	}
	procSession := it.Agent.SessionID
	candidates := slices.Clone(it.Agent.SpawnedTodoIDs)
	chainSessions := inboxcontext.NonEmptyStringSet(it.Chain, func(e InboxChainEntry) string {
		if e.Kind == ChainAgent && e.Link != nil {
			return e.Link.SessionID
		}
		return ""
	})
	openItems, sharedTodos, sharedSessions := inboxcontext.CollectSettleScope(b.items, itemID, func(o *InboxItem) (string, bool, []string, []string) {
		if o == nil {
			return "", false, nil, nil
		}
		var todos, sessions []string
		if o.Agent != nil {
			todos = append(append(todos, o.Agent.TodoID), o.Agent.SpawnedTodoIDs...)
		}
		if o.TodoForward != nil {
			todos = append(todos, o.TodoForward.TodoID)
		}
		if o.Follow != nil {
			todos = append(todos, string(o.Follow.TaskID))
		}
		for _, e := range o.Chain {
			if e.Kind == ChainAgent && e.Link != nil {
				sessions = append(sessions, e.Link.SessionID)
			}
		}
		return o.ID, o.open(), todos, sessions
	})
	lang := b.userLang()
	b.mu.Unlock()

	todoAgentIDs := func(t Todo) []string {
		return inboxcontext.MapStrings(t.Agents, func(a TodoAgent) string { return a.SessionID })
	}
	candidates = inboxcontext.AppendOriginFallbackTodos(candidates, s.todosOf(ctx, "*"), procSession, chainSessions, func(t Todo) (string, bool, string, []string) {
		return t.ID, t.DoneAt == nil && !t.Cancelled(), t.Origin, todoAgentIDs(t)
	})
	if len(candidates) == 0 {
		return
	}

	reason := i18n.T(lang, reasonKey)
	done := true
	inboxcontext.RunSpawnedTodoSettle(candidates, itemID, trigger, openItems, sharedTodos, sharedSessions, s.todoNow,
		func(t Todo) (bool, bool, bool, bool, bool, []string, string) {
			return t.DoneAt == nil && !t.Cancelled(), t.Origin != "" && inboxOriginMatchesItem(ctx, s, t.Origin, itemID, procSession),
				inboxTodoStandalone(t), inboxTodoHasActiveAgent(ctx, s, t), inboxTodoHasUnmergedPR(ctx, s, t), todoAgentIDs(t), t.InboxItem
		},
		func(todoID, inboxItem string) ([]string, error) {
			return taskapp.ConfirmedInboxItemsForTask(ctx, s.store(), todoID, inboxItem)
		},
		func(todoID string) {
			out, err := s.editTodoChecked(ctx, todoID, db.TodoEdit{Done: &done, DoneReason: &reason}, false, todoBlockerBindings{}, func(cur Todo) error {
				if cur.DoneAt != nil || cur.Cancelled() || !inboxTodoStandalone(cur) {
					return errors.New("inbox settle precondition changed")
				}
				return nil
			})
			if err != nil {
				s.logf("inbox: auto-settle spawned todo %s for %s: %v", todoID, itemID, err)
				return
			}
			if out.Supervision != nil && out.Supervision.State == reviewUserCheck {
				_, _, _ = s.updateSupervision(ctx, todoID, func(v *Supervision) bool {
					if v.State != reviewUserCheck {
						return false
					}
					v.State = reviewAccepted
					return true
				})
			}
			s.askChanged(ctx)
		})
}

func inboxTodoStandalone(t Todo) bool {
	return inboxcontext.TodoIsStandalone(t.PlanID, t.PartOf, len(t.After), t.Kind, t.ItemType, t.InboxItem,
		t.Responsible != nil, t.WaitingKind, t.WaitingOn, t.SplitFrom, t.MergedInto)
}

func inboxOriginMatchesItem(ctx context.Context, s *Service, originSession, itemID, procSession string) bool {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[originSession]
	return o != nil && o.Origin == OriginInbox && (o.Ref == itemID || (o.Ref == "" && procSession != "" && originSession == procSession))
}

func inboxTodoHasActiveAgent(ctx context.Context, s *Service, t Todo) bool {
	return s.todoHasActiveAgent(ctx, t) || inboxcontext.HasActiveAgentSession(t.Agents,
		func(a TodoAgent) bool { return a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" },
		func(a TodoAgent) bool {
			if s.queuedFor(a.SessionID) > 0 {
				return true
			}
			_, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
			return errors.Is(err, errAgentStateUnknown) || (err == nil && backgroundRunning(c))
		})
}

func inboxTodoHasUnmergedPR(ctx context.Context, s *Service, t Todo) bool {
	delivery, err := s.todoDeliveryPRs(ctx, t)
	if err != nil {
		return true
	}
	var merged []string
	if len(delivery) > 0 {
		if merged, err = s.todoPrerequisiteMergedPRs(ctx, t); err != nil {
			return true
		}
	}
	var primaryURL, primaryState string
	if t.PRStatus != nil {
		primaryURL, primaryState = t.PRStatus.URL, t.PRStatus.State
	}
	observed := inboxcontext.CollectPRStateInputs(t.PRStatus != nil, primaryURL, primaryState, t.OtherPRs, func(pr TodoPRStatus) (string, string) { return pr.URL, pr.State })
	return inboxcontext.HasUnmergedPR(t.Delivery != nil && t.Delivery.waitsForOwner(), delivery, merged, append([]string{t.PRURL}, t.PRs...), observed, normalizePRKey)
}

// richContextSnapshotLocked captures an immutable InboxItem snapshot under b.mu for first-turn AI twin enrichment.
func (b *inboxBook) richContextSnapshotLocked(it *InboxItem, chatID string) inboxcontext.ItemSnapshot {
	conn := cmp.Or(it.Connector, &InboxConnector{})
	personID := inboxcontext.ResolvePersonID(it.Source, cmp.Or(it.Lark, &InboxLark{}).SenderID,
		cmp.Or(it.Mail, &InboxMail{}).From.Email, conn.Tags)
	return inboxcontext.NewItemSnapshot(
		it.ID, it.Source, it.Kind, it.Title, it.Sender, it.Preview, it.Context,
		chatID, personID, conn.ReplyTo, cmp.Or(it.Agent, &InboxAgent{}).TodoID, it.UpdatedAt,
	)
}

func inboxContextTasks(raw []Todo) ([]inboxcontext.TaskInput, map[string]Todo) {
	byID := make(map[string]Todo, len(raw))
	tasks := inboxcontext.BuildRichTaskInputs(raw, func(t Todo) bool { return t.Cancelled() }, func(t Todo) inboxcontext.TaskInput {
		byID[t.ID] = t
		var doneAt time.Time
		if t.DoneAt != nil {
			doneAt = *t.DoneAt
		}
		return inboxcontext.NewTaskInput(t.ID, t.Title, "", t.Notes, t.Project, t.DoneAt == nil, t.ItemType == "personal", t.isConcern(), doneAt, t.UpdatedAt)
	})
	return tasks, byID
}

func coordinationInputFromView(v approvaldurable.CoordinationView) history.CoordinationInput {
	sends := make([]history.CoordinationSend, 0, len(v.RecentSends()))
	for _, e := range v.RecentSends() {
		sends = append(sends, history.NewCoordinationSend(e.At(), e.Connector(), e.Identity(), e.OriginKind(), e.SamePayloadHash()))
	}
	bindings := make([]history.CoordinationBinding, 0, len(v.Bindings()))
	for _, b := range v.Bindings() {
		bindings = append(bindings, history.NewCoordinationBinding(b.TargetKind(), b.Label()))
	}
	return history.NewCoordinationInput(sends, v.PendingApprovalCount(), v.SamePayloadPending(), v.SamePayloadRecentlySent(), bindings)
}

func (s *Service) inboxCoordinationContext(ctx context.Context, itemID, language string, loc *time.Location, now time.Time) string {
	if itemID == "" {
		return ""
	}
	var tk approvaldurable.TargetKey
	var extPath []assistantwire.ExternalRef
	s.inbox.mu.Lock()
	if it := s.inbox.items[itemID]; it != nil {
		tk, extPath = inboxItemTargetKey(it), slices.Clone(it.ExternalPath)
	}
	s.inbox.mu.Unlock()
	if !tk.Valid() {
		return ""
	}
	cards := s.snapshotPendingMessageSendCards()
	bindings := approvaldurable.BindingsFromPairs(s.externalSources().LookupBindingLabels(ctx, extPath))
	return history.FormatCoordinationContext(coordinationInputFromView(s.approvalDurable().BuildCoordinationView(ctx, tk, "", "", cards, bindings, now)), language, loc)
}

func inboxAgentRichContext(ctx context.Context, s *Service, itemID string, snap inboxcontext.ItemSnapshot, sent inboxcontext.AgentSends, kbc *prompts.KBContext, owner, language string, loc *time.Location, now time.Time) *prompts.InboxAgentRichContext {
	e, _ := s.knowledge.Get(ctx)
	tasks, _ := inboxContextTasks(s.todosOf(ctx, "*"))
	rc := inboxcontext.BuildRichContext(e, snap, kbc, tasks, owner, language, loc, now, false, sent)
	if coord := s.inboxCoordinationContext(ctx, itemID, language, loc, now); coord != "" {
		rc = cmp.Or(rc, &prompts.InboxAgentRichContext{})
		rc.Coordination = coord
	}
	return rc
}

// inboxDraftContext assembles bounded local KB, project, task, same-chat history, and optional owner style context
// for on-demand drafting (POST /api/v1/inbox/{id}/draft).
func inboxDraftContext(ctx context.Context, s *Service, snap inboxcontext.ItemSnapshot, styleTarget ownerstyle.Target, owner, language, instruction string, loc *time.Location, now time.Time, visibilityExcluded, includeOwnerStyle bool) *prompts.InboxDraftContext {
	if visibilityExcluded {
		return nil
	}
	e, _ := s.knowledge.Get(ctx)
	sent := inboxcontext.NewAgentSendsWithPolicy(s.ownerstyle().ConversationSends(ctx, styleTarget, snap.DraftHistorySince(now), snap.DraftHistoryUntil(now)))
	tasks, byID := inboxContextTasks(append(s.todosOf(ctx, "*"), s.todosOf(ctx, "")...))
	var lists machineSessions
	enrich := func(todoID string) (string, string) {
		t, ok := byID[todoID]
		if !ok || t.DoneAt != nil || t.Origin == "" {
			return "", ""
		}
		if lists == nil {
			lists = machineSessions{}
		}
		agents := s.taskAgentsIn(ctx, t, lists)
		st := taskState(t, agents)
		return st, snapshotTask(t, st, agents, now).Last
	}
	dc := inboxcontext.BuildDraftContext(e, snap, tasks, enrich, owner, language, instruction, loc, now, visibilityExcluded, includeOwnerStyle, sent)
	if coord := s.inboxCoordinationContext(ctx, styleTarget.ItemID, language, loc, now); coord != "" {
		dc = cmp.Or(dc, &prompts.InboxDraftContext{})
		dc.Coordination = coord
	}
	return dc
}

// linkTaskFor asks the judge (model 2) which of the user's tasks going on the event is about
// (docs/assistant/unified-entry.md): the conversation is told that task's progress, and its reply suggestion puts a card
// in the task's conversation. Since phase 1 every Needs you event goes to the manager whatever the judge says of
// handling it; a model that fails leaves the event unlinked. w is the item's write not saved yet (nil: none): the link
// joins that write while the item still holds it (a concurrent move keeps the write from being undone over it).
func (s *Service) linkTaskFor(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask, w *inboxWrite) bool {
	b := &s.inbox
	b.mu.Lock()
	if it.Agent == nil || it.externallyRouted() || !inboxTaskLinkEligible(it) {
		b.mu.Unlock()
		return false
	}
	priorTodo, version := it.Agent.TodoID, it.Last
	src, title, rawURL, prov := inboxItemLinkMeta(it)
	b.mu.Unlock()
	if priorTodo != "" {
		if t, ok := s.todoNow(priorTodo); ok && taskOpen(t) {
			return false
		}
	}
	routing := s.inboxTodoForwardOn(ctx)
	id, conf, _, err := s.judgeInboxAssociation(ctx, it, tasks, routing, "link_auto")
	if err != nil {
		if paused, _ := modelPaused(err); ctx.Err() == nil && !paused {
			s.logf("inbox: link %s to a task: %v", it.ID, err)
		}
		return false
	}
	if id == "" {
		return false
	}
	linkStale := func() bool {
		return b.items[it.ID] != it || !it.open() || it.Last != version || it.Agent == nil ||
			it.Agent.TodoID != priorTodo || it.externallyRouted() || !inboxTaskLinkEligible(it)
	}
	b.mu.Lock()
	stale := linkStale()
	b.mu.Unlock()
	if stale {
		return false
	}
	_, blocked, preserved, persistErr := taskapp.PersistGovernedInboxLink(ctx, s.store(), id, it.ID, src, title, rawURL, prov,
		links.SourceKindJudge(), links.AuthorityAutomatic(), linksadapt.ConfidenceFromRaw(conf), time.Now().UTC())
	if persistErr != nil {
		s.logf("inbox: persist judged link %s -> %s: %v", it.ID, id, persistErr)
		return false
	}
	if blocked {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if linkStale() {
		return false
	}
	b.listMemo.forget(it.ID)
	if preserved {
		held := w != nil && b.holds(w)
		it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = id, "", false
		if held {
			b.settle(w)
		}
	}
	// Unconfirmed judge suggestions stay in task_links only and never populate it.Agent.TodoID.
	return true
}

// judgeInboxTask is the task the judge links item it to, among tasks (inbox_task_scope.go).
func (s *Service) judgeInboxTask(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask) (string, error) {
	id, _, _, err := s.judgeInboxAssociation(ctx, it, tasks, false, "link_auto")
	return id, err
}

func (s *Service) judgeInboxAssociation(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask, routing bool, operation string) (string, string, bool, error) {
	b := &s.inbox
	b.mu.Lock()
	if !inboxTaskLinkEligible(it) {
		b.mu.Unlock()
		return "", "", false, nil
	}
	sc := inboxScopeOf(it)
	prs, _ := inboxItemPRs(it)
	b.mu.Unlock()
	if tasks = s.scopeInboxTasks(sc, tasks); len(tasks) == 0 {
		return "", "", false, nil
	}
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil {
		return "", "", false, visibilityErr
	}
	if !allowed {
		return "", "", false, nil
	}
	hello := s.hello(ctx)
	language := answerLanguage(hello.Locale)
	b.mu.Lock()
	input := prompts.RenderInboxJudgeInput(prompts.InboxJudgeInput{Language: language, Summary: it.Summary, Item: b.promptItemIn(it, language), Tasks: tasks})
	eventText := taskapp.FoldSpace(strings.Join([]string{it.Title, it.Preview, it.Context}, "\n"))
	b.mu.Unlock()
	system := prompts.RenderInboxJudge(prompts.InboxJudge{Language: language, Owner: inboxPromptOwner(hello),
		Rules: s.inboxConfig(ctx).AgentRules, Routing: routing})
	var out struct {
		TaskID        string `json:"task_id"`
		Evidence      string `json:"evidence"`
		Confidence    string `json:"confidence"`
		EventEvidence string `json:"event_evidence"`
	}
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	judgeCtx, j := s.models().BeginJudge(models.WithInboxTriageCall(cctx), operation, "first")
	err := j.Model().JSON(judgeCtx, system, input, &out)
	cancel()
	if err != nil {
		j.Finish(err, "unjudged", false)
		return "", "", false, err
	}
	id, conf, high, err := inboxreconcile.MatchJudgedTask(tasks, func(t prompts.InboxTask) string { return t.ID },
		out.TaskID, out.Evidence, out.Confidence, taskapp.FoldSpace(out.EventEvidence), eventText, prs, routing, judgeEvidenceMin,
		taskapp.JudgeEvidence,
		func(taskID, prKey string) bool { return s.inboxTaskDeliversPR(ctx, taskID, prKey) },
		func(string) { s.logf("inbox: judge evidence rejected") })
	j.Finish(err, "judged", strings.TrimSpace(out.TaskID) != "" && (id == "" || routing && conf == "high" && !high))
	return id, conf, high, err
}
