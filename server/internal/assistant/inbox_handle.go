package assistant

import (
	"context"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/links"
	"github.com/nwverse/persona/server/internal/assistant/task/links/linksadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The processing conversation (docs/assistant/inbox.md"AI twin", phase 1): with the AI twin on, every Needs you event goes to the
// manager, one conversation per event, bound to it by the event's id. What comes later — new messages, the user's
// confirmation, rejection or words, the event being closed — is sent into that same conversation (sendToSession)
// instead of starting over; a conversation found gone is replaced by a new one that carries the recap and the chain.
// The conversation hands in one suggestion at a time (inbox_suggest); what others would see runs only once the user
// confirms (POST /api/v1/inbox/{id}/suggestion), and then by the program, exactly as shown.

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

func renderNote(n inboxNote, owner string) string {
	return renderNoteIn(n, owner, "")
}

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

// admitInboxSourceWake releases every held note on one item in its original order and applies the same handling and
// restoration transitions as the former immediate paths. The caller has already reserved a slot, or the item is
// reusing its own active slot. Under b.mu.
func (b *inboxBook) admitInboxSourceWake(it *InboxItem, now time.Time) {
	a := it.Agent
	if a == nil {
		return
	}
	progressChecked := false
	for i := range a.Pending {
		if !a.Pending[i].Deferred {
			continue
		}
		n := a.Pending[i]
		switch n.Name {
		case prompts.NoteAgentStopped:
			// Only a current Agent's stop is a capped wake. Older stops remain non-waking informational notes.
			if inboxCurrentAgentStopNote(it, n) {
				if it.Handling != nil {
					switch it.Handling.State {
					case HandlingAgent:
						if a.Back == HandlingAgent {
							a.Back = ""
						}
						b.setHandling(it, HandlingLooking, "", now)
					case HandlingWaiting:
						a.Back = HandlingWaiting
						b.setHandling(it, HandlingLooking, "", now)
					}
				}
				b.wakeInboxConversation(it, now)
			}
		case prompts.NoteSelfReplied:
			if it.Handling != nil && it.Handling.State == HandlingAgent {
				// The current Agent keeps its state and timeout clock. Back remembers a pre-existing wait exactly as
				// the existing immediate path did; WakeSlot below accounts for this otherwise invisible processing turn.
				restoreWaiting := a.Back == HandlingWaiting
				startedAt := a.StartedAt
				b.wakeInboxConversation(it, now)
				if restoreWaiting {
					a.Back = HandlingWaiting
				}
				a.StartedAt = startedAt
			} else {
				// The immediate path records a reply outside Agent work as waiting before waking. Reproduce that transition
				// here even when an earlier held stop or read already moved this replay through looking.
				b.setHandling(it, HandlingWaiting, "", now)
				b.wakeInboxConversation(it, now)
				b.setHandling(it, HandlingLooking, "", now)
			}
		case prompts.NoteSelfRead:
			b.wakeInboxConversation(it, now)
			b.setHandling(it, HandlingLooking, "", now)
		case prompts.NoteTaskEvent:
			b.wakeInboxConversation(it, now)
			if it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask && it.Follow.TaskID == n.TaskID {
				if taskapp.IsTaskProgressToken(n.Text) {
					if !progressChecked {
						progressChecked = true
						it.Follow.Checks++
					}
				} else {
					it.Follow.CheckAt, it.Follow.Due = nil, false
					a.Back = HandlingDone
				}
			}
			b.setHandling(it, HandlingLooking, "", now)
		default:
			b.wakeInboxConversation(it, now)
		}
		a.Pending[i].Deferred = false
	}
	a.DeferredAt = nil
	// HandlingAgent does not belong in the ordinary processing-conversation count. Keep an explicit reservation
	// until a turn outcome changes handling and setHandling releases it.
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
		func(n inboxNote) bool { return !n.Deferred && !n.Retry },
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
	switch state {
	case HandlingLooking, HandlingAgent:
		if a.State != AgentQueued {
			a.State = AgentRunning
		}
		a.Error = ""
	case HandlingFailed:
		a.State, a.Error = AgentFailed, errText
	default:
		a.State, a.Error = AgentSkipped, ""
	}
}

// failHandling: the conversation failed or timed out: back to Needs you without a suggestion, the chain says why.
// Under b.mu.
func (b *inboxBook) failHandling(it *InboxItem, reason string, now time.Time) {
	it.Suggestion = nil
	if it.Agent != nil {
		it.Agent.Wake = false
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
	a := it.Agent
	if a == nil || it.Handling == nil {
		return false
	}
	active := it.handled() && !(it.Suggestion != nil && it.Suggestion.Kind == SuggestConclusion && it.Handling.State == HandlingDone)
	it.Suggestion = nil
	a.Wake, a.Pending, a.Lost, a.RecoveryAttempts = false, nil, nil, 0
	a.DeferredAt, a.WakeSlot = nil, false
	a.AutoAgentNotify, a.DebounceUntil = nil, time.Time{}
	a.deliveryFails, a.deliveryAfter = 0, time.Time{}
	b.setHandling(it, HandlingDone, "", now)
	if !active || a.SessionID == "" {
		return false
	}
	a.queueNote(inboxNote{Name: prompts.NoteClosed, Text: why})
	return true
}

// ownSend: the source says the newest message of the item is the user's, and it is a reply Persona sent (nothing came
// in since): not a separate reply the user made in the source. SentOf still proves this after a due check or another
// wake has temporarily moved handling out of waiting. Under b.mu.
func ownSend(it *InboxItem, last string) bool {
	a := it.Agent
	return a != nil && it.Handling != nil && a.SentOf != "" && a.SentOf == it.Last && (last == "" || last == it.Last)
}

// escalate hands the manager its work, under b.mu: a newly triaged Needs you event (recent) gets a processing
// conversation (queued); new content of an event that has one — being handled, or triaged Needs you again — is sent into
// that conversation. It returns the items it moved, settled (inbox_rollback.go).
func (b *inboxBook) escalate(since, now time.Time) []*inboxWrite {
	return b.escalateWithPolicy(since, now, replyPolicySpec{})
}

func (b *inboxBook) escalateWithPolicy(since, now time.Time, policy replyPolicySpec, only ...inboxMove) []*inboxWrite {
	return b.escalateWithPolicyAndDebounce(since, now, policy, InboxAgentConfig{}, only...)
}

func (b *inboxBook) escalateWithPolicyAndDebounce(since, now time.Time, policy replyPolicySpec, cfg InboxAgentConfig, only ...inboxMove) []*inboxWrite {
	b.mu.Lock()
	defer b.mu.Unlock()
	var changed []*inboxWrite
	for _, it := range b.items {
		if len(only) > 0 && !slices.Contains(only, inboxMove{it.ID, it.Last}) {
			continue
		}
		a := it.Agent
		if it.Source == "larkcli" && it.Kind == "bot_handoff" {
			continue // the owner's request belongs to the main conversation, never a second processing agent
		}
		if it.VisibilityExcluded || !it.open() || it.externallyRouted() || it.Context == "" ||
			a != nil && (a.Of == it.Last && !a.InterruptedByDisable || a.savingRetry) {
			continue
		}
		twin := b.policyTwin(it) // the user's policy (inbox_policies.go): first takes what is not Needs you too
		if !it.handlesNewMessages() &&
			(!it.tiered() || twin == TwinNever || !it.handled() && it.Tier != TierAction && twin != TwinFirst) {
			continue
		}
		if !replyPolicyAllowsQueueLocked(it, policy) {
			continue
		}
		if (a == nil || a.Of == "" && a.StartedAt == nil && a.SessionID == "") && !it.UpdatedAt.After(since) {
			continue
		}
		w := beginWrite(it)
		if it.Follow != nil {
			it.Follow.Checks, it.Follow.Due = 0, false
		}
		if a == nil {
			a = &InboxAgent{State: AgentQueued}
			it.Agent = a
		}
		a.Of, a.Task, a.Reason = it.Last, it.Summary, it.Reason
		b.flushInboxWakes(it, now)
		note := inboxNote{Name: prompts.NoteNewMessages, Context: it.Context}
		hasUserPending := slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages })
		deadline, coalesced := time.Time{}, false
		a.Pending, deadline, coalesced = inboxautoagent.PlanGroupMessageNote(a.Pending, note,
			func(n inboxNote) bool { return !n.Deferred && n.Name == prompts.NoteNewMessages },
			hasUserPending, len(only) > 0, it.Kind, it.Lark != nil, it.Lark != nil && it.Lark.IsGroup,
			it.Group != nil, it.Mail != nil, it.Doc != nil, it.Moment != nil, it.UpdatedAt, it.ArrivedAt, now, cfg)
		if coalesced {
			a.told++
			b.wakeInboxConversation(it, now)
		} else {
			b.tell(it, note, true, now)
		}
		a.DebounceUntil = deadline
		b.setHandling(it, HandlingLooking, "", now)
		b.settle(w)
		changed = append(changed, w)
	}
	return changed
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
	cands := make([]candidate, 0, len(b.m))
	for sid, o := range b.m {
		if o.Origin == OriginInbox && o.Ref != "" {
			cands = append(cands, candidate{ref: o.Ref, machine: o.MachineID, sid: sid, at: o.At})
		}
	}
	b.mu.Unlock()
	deletedRows, delErr := s.deletedConversationsSnapshot(ctx)
	deletedIDs := inboxreconcile.MapKeySet(deletedRows, func(r deletedConversation) string { return r.ID })
	out, at := map[string]SessionRef{}, map[string]time.Time{}
	for _, c := range cands {
		if delErr == nil && len(deletedRows) > 0 && inboxOriginDeleted(s, deletedRows, deletedIDs, c.machine, c.sid) {
			continue
		}
		if at[c.ref].IsZero() || c.at.After(at[c.ref]) {
			out[c.ref], at[c.ref] = SessionRef{MachineID: c.machine, SessionID: c.sid}, c.at
		}
	}
	return out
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
	clearInboxDebouncesAt(ctx, s, now, inboxautoagent.EffectiveGroupDebounce(cfg) <= 0)
	b.mu.Lock()
	var todo []*InboxItem
	for _, it := range b.items {
		if a := it.Agent; !it.VisibilityExcluded && a != nil && a.SessionID != "" && a.hasReadyPending() &&
			inboxreconcile.DeliveryReady(now, a.deliveryAfter) &&
			(inboxautoagent.DebounceReady(a.DebounceUntil, now, cfg) || slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages })) {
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

// inboxProcessingPrompt adds the write precondition and provenance to each new processing prompt.
func inboxProcessingPrompt(turn, text string) string {
	if turn != "" {
		text += "\n\n[Persona Inbox processing turn: include processing_turn: \"" + turn +
			"\" in inbox_suggest or inbox_draft calls for this prompt. If superseded, end this turn.]"
	}
	return prompts.MessageSourceText(text, inboxProcessingSource())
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
	enabled := fullCfg.Agent.Enabled
	replyPolicy := fullCfg.ReplyPolicy
	policy := compileReplyPolicy(fullCfg.ReplyPolicy)
	owner, language := inboxPromptOwner(hello), answerLanguage(hello.Locale)
	debounceCleared := false
	defer func() {
		if debounceCleared {
			s.saveInbox(ctx, []*InboxItem{it})
		}
	}()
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
	if a != nil && inboxautoagent.DebounceExpired(a.DebounceUntil, nowCheck, fullCfg.Agent) {
		a.DebounceUntil, debounceCleared = time.Time{}, true
	}
	if a == nil || a.SessionID == "" || len(a.Pending) == 0 || a.savingRetry ||
		!inboxreconcile.DeliveryReady(nowCheck, a.deliveryAfter) ||
		it.Handling != nil && it.Handling.State == HandlingAgent && a.hasRetryNote() {
		b.mu.Unlock()
		return
	}
	machine, sid, wake := a.MachineID, a.SessionID, a.Wake
	notes := inboxreconcile.FilterReadyNotes(a.Pending, func(n inboxNote) bool { return n.Deferred })
	if len(notes) == 0 || (!inboxautoagent.DebounceReady(a.DebounceUntil, nowCheck, fullCfg.Agent) &&
		!slices.ContainsFunc(notes, func(n inboxNote) bool { return n.Name != prompts.NoteNewMessages })) {
		b.mu.Unlock()
		return
	}
	if replyPolicyItemApplies(replyPolicy, it) && (replyPolicyQueueBlocked(it, replyPolicy) || replyPolicyQueuePending(it, replyPolicy)) ||
		!replyPolicyAllowsQueueLocked(it, policy) {
		// Work-bearing turns require the same current owner-draft authorization as a new queue start. A terminal closed
		// notice performs no work and remains deliverable so the existing processing session can shut down cleanly.
		terminalOnly := !it.open() && !slices.ContainsFunc(notes, func(n inboxNote) bool { return n.Name != prompts.NoteClosed })
		if !terminalOnly {
			b.mu.Unlock()
			return
		}
	}
	turn := ""
	if it.open() {
		turn = rand.Text()
		a.ProcessingTurn = turn
	}
	b.mu.Unlock()
	// A failed quarantine write can roll an item back to its former pending notes and session ids. Reauthorize the
	// current item, including merged members, immediately before those notes can enter an AI conversation.
	allowed, visibilityErr := s.inboxVisibilityModelAllowed(ctx, it)
	if visibilityErr != nil || !allowed {
		return
	}
	texts := make([]string, len(notes))
	for i, n := range notes {
		texts[i] = renderNoteIn(n, owner, language)
	}
	err := s.sendToSession(ctx, machine, sid, inboxProcessingPrompt(turn, strings.Join(texts, "\n\n---\n\n")))
	gone := false
	if err != nil {
		gone = inboxreconcile.SessionSendGone(err) || inboxSessionDeleted(ctx, s, machine, sid)
		if !gone && inboxreconcile.ShouldProbeSessionAfterSendError(err) {
			sess, found, reachable := s.inboxAgentSession(ctx, machine, sid)
			gone = reachable && (!found || inboxreconcile.SessionUnsendable(sess))
		}
		s.logf("inbox: tell the conversation of %s: %v (gone: %v)", it.ID, err, gone)
	}
	now := time.Now()
	retryNow := false
	b.mu.Lock()
	if it.Agent == a && a.SessionID == sid {
		switch {
		case err == nil:
			a.deliveryFails, a.deliveryAfter, a.RecoveryAttempts, a.DebounceUntil = 0, time.Time{}, 0, time.Time{}
			a.keepToldOthers(notes) // notes queued while it was sent, including held ones, go next time
			if wake {
				a.Wake = false
				if it.Handling == nil || it.Handling.State != HandlingAgent {
					t := now.UTC()
					a.StartedAt = &t
				}
			}
		case gone:
			requeue := it.open() && (wake || a.Wake || a.DeferredAt != nil || (it.Handling != nil && it.Handling.State == HandlingLooking))
			retryNow = b.detachLost(it, sid, requeue, now)
		default:
			a.deliveryFails++
			a.deliveryAfter = now.Add(inboxreconcile.DeliveryBackoff(a.deliveryFails))
		}
	}
	b.mu.Unlock()
	if err == nil || gone {
		debounceCleared = false
		s.saveInbox(ctx, []*InboxItem{it})
	}
	if gone && retryNow {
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
		b.mu.Unlock()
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
	chainSessions := map[string]bool{}
	for _, e := range it.Chain {
		if e.Kind == ChainAgent && e.Link != nil && e.Link.SessionID != "" {
			chainSessions[e.Link.SessionID] = true
		}
	}
	sharedTodos := map[string]bool{}
	sharedSessions := map[string]bool{}
	openItems := map[string]bool{}
	for _, other := range b.items {
		if other == nil || other.ID == itemID || !other.open() {
			continue
		}
		openItems[other.ID] = true
		if other.Agent != nil {
			if other.Agent.TodoID != "" {
				sharedTodos[other.Agent.TodoID] = true
			}
			for _, id := range other.Agent.SpawnedTodoIDs {
				sharedTodos[id] = true
			}
		}
		if other.TodoForward != nil && other.TodoForward.TodoID != "" {
			sharedTodos[other.TodoForward.TodoID] = true
		}
		if other.Follow != nil && other.Follow.TaskID != "" {
			sharedTodos[string(other.Follow.TaskID)] = true
		}
		for _, e := range other.Chain {
			if e.Kind == ChainAgent && e.Link != nil && e.Link.SessionID != "" {
				sharedSessions[e.Link.SessionID] = true
			}
		}
	}
	lang := b.userLang()
	b.mu.Unlock()

	// Historical fallback for pre-upgrade items: open todos originated by procSession whose agent is on it.Chain.
	if procSession != "" && len(chainSessions) > 0 {
		for _, t := range s.todosOf(ctx, "*") {
			if t.DoneAt != nil || t.Cancelled() || t.Origin != procSession {
				continue
			}
			if slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return chainSessions[a.SessionID] }) {
				candidates = inboxcontext.AppendSpawnedTodoID(candidates, t.ID)
			}
		}
	}
	if len(candidates) == 0 {
		return
	}

	reason := i18n.T(lang, reasonKey)
	done := true
	for _, todoID := range candidates {
		t, ok := s.todoNow(todoID)
		if !ok {
			continue
		}
		isOpen := t.DoneAt == nil && !t.Cancelled()
		fromOrigin := t.Origin != "" && inboxOriginMatchesItem(ctx, s, t.Origin, itemID, procSession)
		standalone := inboxTodoStandalone(t)
		activeAgent := inboxTodoHasActiveAgent(ctx, s, t)
		unmergedPR := inboxTodoHasUnmergedPR(ctx, s, t)
		shared := sharedTodos[todoID] || slices.ContainsFunc(t.Agents, func(a TodoAgent) bool { return sharedSessions[a.SessionID] })
		if !shared {
			linkedItems, err := taskapp.ConfirmedInboxItemsForTask(ctx, s.store(), todoID, t.InboxItem)
			if err != nil {
				shared = true // fail closed when shared-link state cannot be read
			} else if slices.ContainsFunc(linkedItems, func(otherID string) bool { return otherID != itemID && openItems[otherID] }) {
				shared = true
			}
		}
		dec := inboxcontext.EvaluateSettle(inboxcontext.NewSettleCandidate(
			todoID, itemID, trigger, isOpen, fromOrigin, true, standalone, activeAgent, unmergedPR, shared,
		))
		if !dec.Settle() {
			continue
		}
		out, err := s.editTodoChecked(ctx, todoID, db.TodoEdit{Done: &done, DoneReason: &reason}, false, todoBlockerBindings{}, func(cur Todo) error {
			if cur.DoneAt != nil || cur.Cancelled() || !inboxTodoStandalone(cur) {
				return errors.New("inbox settle precondition changed")
			}
			return nil
		})
		if err != nil {
			s.logf("inbox: auto-settle spawned todo %s for %s: %v", todoID, itemID, err)
			continue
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
	}
}

func inboxTodoStandalone(t Todo) bool {
	return t.PlanID == "" && t.PartOf == "" && len(t.After) == 0 && t.Kind == "" &&
		t.ItemType != "personal" && t.InboxItem == "" && t.Responsible == nil &&
		t.WaitingKind == "" && t.WaitingOn == "" && t.SplitFrom == "" && t.MergedInto == ""
}

func inboxOriginMatchesItem(ctx context.Context, s *Service, originSession, itemID, procSession string) bool {
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[originSession]
	if o == nil || o.Origin != OriginInbox {
		return false
	}
	return o.Ref == itemID || (o.Ref == "" && procSession != "" && originSession == procSession)
}

func inboxTodoHasActiveAgent(ctx context.Context, s *Service, t Todo) bool {
	if s.todoHasActiveAgent(ctx, t) {
		return true
	}
	for _, a := range t.Agents {
		if a.ReleasedAt != nil || a.DismissedAt != nil || a.StartError != "" {
			continue
		}
		if s.queuedFor(a.SessionID) > 0 {
			return true
		}
		if _, c, err := s.findAgent(ctx, a.MachineID, a.SessionID); err != nil {
			if errors.Is(err, errAgentStateUnknown) {
				return true
			}
		} else if backgroundRunning(c) {
			return true
		}
	}
	return false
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
	observed := make([]inboxcontext.PRStateInput, 0, 1+len(t.OtherPRs))
	if t.PRStatus != nil {
		observed = append(observed, inboxcontext.NewPRStateInput(t.PRStatus.URL, t.PRStatus.State))
	}
	for _, pr := range t.OtherPRs {
		observed = append(observed, inboxcontext.NewPRStateInput(pr.URL, pr.State))
	}
	return inboxcontext.HasUnmergedPR(
		t.Delivery != nil && t.Delivery.waitsForOwner(),
		delivery, merged, append([]string{t.PRURL}, t.PRs...), observed, normalizePRKey,
	)
}

// richContextSnapshotLocked captures an immutable InboxItem snapshot under b.mu for first-turn AI twin enrichment.
func (b *inboxBook) richContextSnapshotLocked(it *InboxItem, chatID string) inboxcontext.ItemSnapshot {
	var larkSender, mailFrom, replyTo, linkedTodo string
	var tags []connector.Tag
	if it.Lark != nil {
		larkSender = it.Lark.SenderID
	}
	if it.Mail != nil {
		mailFrom = it.Mail.From.Email
	}
	if it.Connector != nil {
		replyTo = it.Connector.ReplyTo
		tags = it.Connector.Tags
	}
	if it.Agent != nil {
		linkedTodo = it.Agent.TodoID
	}
	personID := inboxcontext.ResolvePersonID(it.Source, larkSender, mailFrom, tags)
	return inboxcontext.NewItemSnapshot(
		it.ID, it.Source, it.Kind, it.Title, it.Sender, it.Preview, it.Context,
		chatID, personID, replyTo, linkedTodo, it.UpdatedAt,
	)
}

func inboxAgentRichContext(
	ctx context.Context,
	s *Service,
	snap inboxcontext.ItemSnapshot, sent inboxcontext.AgentSends,
	kbc *prompts.KBContext,
	owner, language string,
	loc *time.Location,
	now time.Time,
) *prompts.InboxAgentRichContext {
	e, _ := s.knowledge.Get(ctx)
	rawTodos := s.todosOf(ctx, "*")
	tasks := make([]inboxcontext.TaskInput, 0, len(rawTodos))
	for _, t := range rawTodos {
		if t.Cancelled() {
			continue
		}
		var doneAt time.Time
		if t.DoneAt != nil {
			doneAt = *t.DoneAt
		}
		tasks = append(tasks, inboxcontext.NewTaskInput(
			t.ID, t.Title, "", t.Notes, t.Project,
			t.DoneAt == nil, t.ItemType == "personal", t.isConcern(), doneAt, t.UpdatedAt,
		))
	}
	return inboxcontext.BuildRichContext(e, snap, kbc, tasks, owner, language, loc, now, false, sent)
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
	id, conf, _, err := s.judgeInboxAssociation(ctx, it, tasks, routing)
	if err != nil {
		if paused, _ := modelPaused(err); ctx.Err() == nil && !paused {
			s.logf("inbox: link %s to a task: %v", it.ID, err)
		}
		return false
	}
	if id == "" {
		return false
	}
	b.mu.Lock()
	stale := b.items[it.ID] != it || !it.open() || it.Last != version || it.Agent == nil ||
		it.Agent.TodoID != priorTodo || it.externallyRouted() || !inboxTaskLinkEligible(it)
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
	if b.items[it.ID] != it || !it.open() || it.Last != version || it.Agent == nil ||
		it.Agent.TodoID != priorTodo || it.externallyRouted() || !inboxTaskLinkEligible(it) {
		return false
	}
	delete(b.listMemo.kept, it.ID)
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
	id, _, _, err := s.judgeInboxAssociation(ctx, it, tasks, false)
	return id, err
}

func (s *Service) judgeInboxAssociation(ctx context.Context, it *InboxItem, tasks []prompts.InboxTask, routing bool) (string, string, bool, error) {
	b := &s.inbox
	b.mu.Lock()
	if !inboxTaskLinkEligible(it) {
		b.mu.Unlock()
		return "", "", false, nil
	}
	sc := inboxScopeOf(it)
	pr := inboxItemPR(it)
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
	eventText := foldSpace(strings.Join([]string{it.Title, it.Preview, it.Context}, "\n"))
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
	err := s.inboxModelJSON(cctx, purposeJudge, system, input, 0, &out)
	cancel()
	if err != nil {
		return "", "", false, err
	}
	for _, t := range tasks { // only a task it was shown, with a line copied from it
		if t.ID == strings.TrimSpace(out.TaskID) {
			if !judgeEvidence(t, out.Evidence) {
				s.logf("inbox: %s: the judge named task %s without evidence from it (%q): not linked", it.ID, t.ID, clip(oneLine(out.Evidence), 80))
				return "", "", false, nil
			}
			if pr != "" && !s.inboxTaskDeliversPR(ctx, t.ID, pr) {
				return "", "", false, nil
			}
			eventQuote := foldSpace(out.EventEvidence)
			high := routing && out.Confidence == "high" && len([]rune(eventQuote)) >= judgeEvidenceMin &&
				strings.Contains(eventText, eventQuote)
			return t.ID, out.Confidence, high, nil
		}
	}
	return "", "", false, nil
}
