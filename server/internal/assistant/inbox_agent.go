package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// The inbox's AI twin (docs/assistant/inbox.md): model 1 triages every new item (inbox_triage.go), every "Needs you" item
// (and what an inbox policy hands it, inbox_policies.go) goes to an agent, model 2 links it to one of the user's
// tasks (linkTaskFor), and the agent (model 3, a headless Claude Code in the assistant's
// directory, with its tools: a named handling conversation, archived from the default lists) looks into it and drafts the reply
// (inbox_draft). The draft waits in the inbox; nothing is sent until the user taps "Send" (POST /api/v1/inbox/{id}/reply).

// InboxAgentConfig is manager.json's inbox.agent (the hub hands it over in InboxConfig).
type InboxAgentConfig = assistantwire.InboxAgentConfig

func agentConcurrency(c InboxAgentConfig) int { return c.EffectiveConcurrency() }

// inboxOrdinaryRunning is the processing-conversation count that looking state already represents. A deferred row is
// deliberately invisible here until the unified wake scheduler admits it. The caller holds inbox.mu.
func inboxOrdinaryRunning(it *InboxItem) bool {
	a, h := it.Agent, it.Handling
	if a == nil || a.SessionID == "" || a.DeferredAt != nil {
		return false
	}
	return h == nil && a.State == AgentRunning || h != nil && h.State == HandlingLooking
}

// inboxConversationRunning also counts an admitted programmatic turn whose handling state does not ordinarily show
// it, principally a source reply delivered while the item's current Agent keeps HandlingAgent. The caller holds mu.
func inboxConversationRunning(it *InboxItem) bool {
	return inboxOrdinaryRunning(it) || it.Agent != nil && it.Agent.SessionID != "" && it.Agent.WakeSlot
}

func agentTimeout(c InboxAgentConfig) time.Duration {
	return inboxreconcile.AgentTimeout(c.TimeoutMinutes)
}

func agentMaxAge(c InboxAgentConfig) time.Duration { return inboxreconcile.AgentMaxAge(c.MaxAgeHours) }

const (
	AgentSkipped = "skipped" // model 2 kept it for the user
	AgentQueued  = "queued"
	AgentRunning = "running"
	AgentDrafted = "drafted"
	AgentFailed  = "failed"
)

// inboxAgentStartWait bounds one assistant.send: the node builds the conversation before it answers, which can take
// a while on a waking machine, so a timeout leaves the result unknown (the session may exist on the node).
var inboxAgentStartWait = 110 * time.Second

// inboxAgentStartMaxAttempts bounds starts whose result was unknown: the first try plus two retries.
const inboxAgentStartMaxAttempts = 3

// inboxAgentStartBackoff is the wait before the second and third starts, indexed by attempts already made minus one.
// The waits are covered by the hub's inbox rounds (it starts queued agents on every round, a couple of minutes).
var inboxAgentStartBackoff = []time.Duration{time.Minute, 5 * time.Minute}

// errNoInboxMachine is the definite "no computer can run the inbox agent" refusal before any node call.
var errNoInboxMachine = errors.New("no machine for the inbox agent")

// errInboxStartAuthorization means the final fence stopped a start before any outward session was created.
var errInboxStartAuthorization = errors.New("inbox agent start authorization changed")

type inboxAutoAgentNotify struct {
	TriggerVersion int    `json:"trigger_version"`
	MachineID      string `json:"machine_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	AgentStopped   bool   `json:"agent_stopped,omitempty"`
	AgentFailed    bool   `json:"agent_failed,omitempty"`
}

// InboxAgent is the AI twin's work on one item.
type InboxAgent struct {
	State     string `json:"state"`
	Task      string `json:"task,omitempty"`   // model 2's instruction to the agent
	Reason    string `json:"reason,omitempty"` // model 2's why, short
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"` // the handling conversation, opened from the item's chain
	Draft     string `json:"draft,omitempty"`
	Note      string `json:"note,omitempty"` // what the agent found, for the user to check the draft against
	// Changes are the status moves the agent proposes with its draft (document items); "Send" makes them.
	Changes []DocChange `json:"changes,omitempty"`
	Error   string      `json:"error,omitempty"`
	Of      string      `json:"of,omitempty"` // the item's Last the work answers
	// InterruptedByDisable marks unfinished work released only because the twin was switched off. It survives reload and
	// gets one escalation when re-enabled; a genuine processing failure leaves it false (#11219).
	InterruptedByDisable bool `json:"interrupted_by_disable,omitempty"`
	// TodoID: the user's task the item is about (model 2's task_id, docs/assistant/unified-entry.md): the draft tells its
	// progress, and the task's conversation gets a card for it.
	TodoID        string     `json:"todo_id,omitempty"`
	TaskMatchOf   string     `json:"task_match_of,omitempty"`
	TaskMatchHigh bool       `json:"task_match_high,omitempty"`
	StartedAt     *time.Time `json:"started_at,omitempty"`
	DraftedAt     *time.Time `json:"drafted_at,omitempty"`
	// Attempts is how many starts were made; RetryAfter keeps a queued agent whose last start's result was unknown
	// out of the next rounds until the backoff passed.
	Attempts   int        `json:"attempts,omitempty"`
	RetryAfter *time.Time `json:"retry_after,omitempty"`

	// The processing conversation's bookkeeping (inbox_handle.go), persisted, not listed: what waits to be told it
	// (sent with the next delivery, or carried by the first message of a new one), whether that asks it to work
	// (Wake: a turn starts), the item's Last when Persona sent a confirmed reply (a "replied" from the source then is
	// Persona's own message, not the user's), and the conversations found gone.
	Pending          []inboxNote `json:"pending,omitempty"`
	Wake             bool        `json:"wake,omitempty"`
	SentOf           string      `json:"sent_of,omitempty"`
	Lost             []string    `json:"lost,omitempty"`
	RecoveryAttempts int         `json:"recovery_attempts,omitempty"`
	// SpawnedTodoIDs records tracked to-dos created by agent_start from this item's processing conversation
	// so exclusive prep to-dos can be settled once the owner replies or archives the item; persisted, not listed.
	SpawnedTodoIDs []string `json:"spawned_todo_ids,omitempty"`
	// ProcessingTurn identifies the latest prompt issued to this processing conversation; ToneCard, its first message's card (#28985).
	ProcessingTurn string            `json:"processing_turn,omitempty"`
	ToneCard       proto.ToneCardRef `json:"tone_card,omitzero"`
	// DeferredAt is when this item's oldest held programmatic wake joined the eligibility queue. WakeSlot reserves
	// the processing conversation's admitted slot while HandlingAgent (or another non-looking state) hides it from
	// the ordinary running count. Both are persisted internal bookkeeping and are stripped from listed items.
	DeferredAt *time.Time `json:"deferred_at,omitempty"`
	WakeSlot   bool       `json:"wake_slot,omitempty"`
	// Back is the handling state a waking note interrupted (waiting, done…): a turn that only updates the recap
	// goes back to it.
	Back string `json:"back,omitempty"`
	// AutoAgentNotify, AutoStartOf, and DebounceUntil track auto-started Agent runs and group debounce (persisted, not listed).
	AutoAgentNotify *inboxAutoAgentNotify `json:"auto_agent_notify,omitempty"`
	AutoStartOf     string                `json:"auto_start_of,omitempty"`
	DebounceUntil   time.Time             `json:"debounce_until,omitzero"`
	// savingRetry keeps workers off an explicit retry until its row is committed.
	savingRetry bool
	// told counts the notes queued into Pending (in memory only): a message made of Pending carried those queued up
	// to its count, and the ones queued since are the newest. Pending is bounded, so its length cannot tell how
	// many came since.
	told int
	// signaled is the item's message count when an inbox signal to the linked task's supervisor last counted it
	// (in memory only, supervise_inbox.go): the next one counts the messages since that count.
	signaled int
	// signaledOf is the newest message considered for a supervisor signal in this process. URL routing also runs
	// while the twin is off, so Of (what its handling conversation took) is independent of this cursor.
	signaledOf string
	// deliveryFails / deliveryAfter throttle repeated transient note delivery failures in memory only.
	deliveryFails int
	deliveryAfter time.Time
}

// queueNote adds a note to Pending, keeping 20 places for ordinary notes plus one for a recent retry instruction.
func (a *InboxAgent) queueNote(n inboxNote) {
	a.Pending = inboxreconcile.QueueNote(a.Pending, n, func(n inboxNote) bool { return n.Retry })
	a.told++
}

// keepToldSince drops the notes a message made at count told carried: only those queued since stay.
func (a *InboxAgent) keepToldSince(told int) {
	a.Pending = a.Pending[len(a.Pending)-min(max(a.told-told, 0), len(a.Pending)):]
}

// keepToldOthers removes delivered non-deferred notes in order while preserving all deferred notes,
// concurrent duplicate arrivals, and queues whose length changed (e.g. deferred drops or head trims).
func (a *InboxAgent) keepToldOthers(delivered []inboxNote) {
	a.Pending = taskapp.KeepUndeliveredNotes(a.Pending, delivered, func(n inboxNote) bool { return n.Deferred })
}

// lost: conversation sid was found gone.
func (a *InboxAgent) lost(sid string) bool { return slices.Contains(a.Lost, sid) }

// startDue says a queued agent waits for no backoff or active group debounce.
func (a *InboxAgent) startDue(now time.Time) bool {
	return (a.RetryAfter == nil || !a.RetryAfter.After(now)) && (a.DebounceUntil.IsZero() || !a.DebounceUntil.After(now))
}

func (a *InboxAgent) hasRetryNote() bool {
	return slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return n.Retry })
}

func (a *InboxAgent) hasReadyPending() bool {
	return slices.ContainsFunc(a.Pending, func(n inboxNote) bool { return !n.Deferred })
}

// detachLost detaches a dead/deleted/unsendable processing session and optionally requeues bounded recovery.
// Returns true when an immediate recovery pass should start right away. Under b.mu.
func (b *inboxBook) detachLost(it *InboxItem, sid string, requeue bool, now time.Time) (retryNow bool) {
	a := it.Agent
	if a == nil {
		return false
	}
	a.Lost = inboxreconcile.AppendLostSession(a.Lost, sid)
	a.MachineID, a.SessionID, a.WakeSlot = "", "", false
	a.deliveryFails, a.deliveryAfter = 0, time.Time{}
	if it.Handling != nil {
		it.Handling.MachineID, it.Handling.SessionID = "", ""
	}
	if !requeue {
		a.Pending = nil
		return false
	}
	next, retryAt, allowed := inboxreconcile.SessionRecoveryDecision(a.RecoveryAttempts, now)
	if !allowed {
		a.State, a.Attempts, a.RetryAfter = AgentFailed, 0, nil
		b.failHandling(it, i18n.T(b.userLang(), "assistant-inbox_agent.start_gave_up"), now)
		return false
	}
	a.RecoveryAttempts = next
	a.State, a.Attempts, a.RetryAfter, a.Wake = AgentQueued, 0, retryAt, true
	return retryAt == nil
}

// handInbox is one pass of the AI twin's work (docs/assistant/inbox.md"AI twin"): look again at waiting matters whose
// time came, settle conversations that finished, hung or were lost, escalate every newly triaged Needs you item to the
// manager (one processing conversation per event), deliver what waits for the events' conversations (new messages, the
// user's answers), and start conversations for the queued ones. One pass at a time, in the background. A pass asked for
// while one runs is not dropped: the goroutine running passes runs another after it (every caller is an event, and
// nothing else would come back for what it queued).
func (s *Service) handInbox(ctx context.Context) {
	b := &s.inbox
	b.handAgain.Store(true)
	if !b.handing.TryLock() {
		return // the running passes' goroutine finds the mark
	}
	ctx = context.WithoutCancel(ctx) // like triageInbox: the pass outlives the caller
	go func() {
		for {
			for b.handAgain.Swap(false) {
				s.handPass(ctx)
			}
			b.handing.Unlock()
			// A call that came after the last check found the lock still held: its mark is set, and it is run here
			// unless a call since took the lock (and runs it).
			if !b.handAgain.Load() || !b.handing.TryLock() {
				return
			}
		}
	}()
}

// inboxTwinChangedCall applies a committed switch without waiting for a source collection or a full handling pass.
func (s *Service) inboxTwinChangedCall(ctx context.Context, change assistantwire.InboxTwinChanged) (assistantwire.InboxAck, error) {
	b := &s.inbox
	b.cfgMu.Lock()
	inboxautoagent.ApplyTwinChanged(&b.cfg.Agent, change)
	cfg := b.cfg.Agent
	b.cfgAt = time.Time{}
	b.cfgMu.Unlock()
	if err := s.inboxReady(ctx); err != nil {
		return assistantwire.InboxAck{}, err
	}
	if !change.Enabled {
		b.debounceWake.Stop()
		b.autoStartWake.Stop()
		s.releaseInboxAgents(ctx)
	}
	if change.GroupDebounceSeconds != nil || change.DMDebounceSeconds != nil || change.ActiveChatCooldownSeconds != nil {
		clearInboxDebouncesForCfg(ctx, s, cfg, time.Now())
	}
	reconcileInboxAutoStarts(ctx, s)
	s.handInbox(ctx)
	return assistantwire.InboxAck{}, nil
}

// handPass is one pass of handInbox, with b.handing held.
func (s *Service) handPass(ctx context.Context) {
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		s.logf("inbox: fresh settings before model and delivery passes: %v", err)
		return
	}
	cfg := fullCfg.Agent
	policy := compileReplyPolicy(fullCfg.ReplyPolicy)
	s.quarantineInboxVisibility(ctx, fullCfg.Visibility)
	if legacyReplyPolicyConfig(fullCfg.ReplyPolicy) {
		// The legacy pass classifies every actionable row before passHook. The compiled schema keeps upstream's narrower
		// queue pass below; running both would classify a failed snapshot twice before the queue gate can release it.
		s.classifyInboxReplyPolicies(ctx, fullCfg.ReplyPolicy)
	}
	b := &s.inbox
	s.forwardInboxToTodos(ctx)
	s.linkInboxTaskURLs(ctx)
	s.checkInboxFollowUps(ctx, cfg, time.Now())
	if !cfg.Enabled {
		s.releaseInboxAgents(ctx)
		return
	}
	if f := b.passHook; f != nil {
		f()
	}
	now := time.Now()
	s.sweepInboxAgents(ctx, cfg, now)
	clearInboxDebouncesForCfg(ctx, s, cfg, now)
	checkInboxAutoAgents(ctx, s, now, false)
	s.gateReplyPolicyQueue(ctx, policy, now.Add(-agentMaxAge(cfg)))
	escalated := b.escalateWithPolicyAndDebounce(now.Add(-agentMaxAge(cfg)), now, policy, fullCfg.ReplyPolicy, cfg)
	// The legacy queue gate runs in startInboxAgents below because escalateWithPolicy consumes compiled snapshots. Keep
	// rows that gate will hold or release away from task judging and supervision first; their writes still persist and
	// startInboxAgents still performs the same pending wait or release. Compiled rows were admitted by policy above.
	taskWrites := escalated
	if legacyReplyPolicyConfig(fullCfg.ReplyPolicy) {
		taskWrites = make([]*inboxWrite, 0, len(escalated))
		for _, w := range escalated {
			if replyPolicyQueuePending(w.it, fullCfg.ReplyPolicy) || replyPolicyQueueBlocked(w.it, fullCfg.ReplyPolicy) {
				continue
			}
			taskWrites = append(taskWrites, w)
		}
	}
	linked := map[*InboxItem]bool{}
	if tasks := s.activeTasks(ctx); len(tasks) > 0 { // which of the user's tasks a new one is about
		for _, w := range taskWrites {
			b.mu.Lock()
			a, todo := w.it.Agent, ""
			fresh := a != nil && (a.SessionID == "" && a.TodoID == "" || a.TaskMatchOf != "" && a.TaskMatchOf != w.it.Last)
			if a != nil {
				todo = a.TodoID
			}
			b.mu.Unlock()
			// A link to a task that was closed, with no one task carrying it on (superviseInbox would have moved it
			// there), is no link: the judge picks again among the open ones.
			if !fresh && todo != "" {
				t, ok := s.todoNow(todo)
				fresh = !ok || !taskOpen(t)
			}
			if fresh && s.linkTaskFor(ctx, w.it, tasks, w) {
				linked[w.it] = true
			}
		}
	}
	// A failed row gives the event back its old state: the next pass escalates it again.
	s.saveWrites(ctx, escalated, "its escalation")
	if len(escalated) > 0 {
		syncInboxDebounceWake(s, cfg, time.Now())
	}
	if len(linked) > 0 {
		s.forwardInboxToTodos(ctx) // newly judged input uses the same destination and receipt as an exact link
	}
	items := make([]*InboxItem, 0, len(taskWrites))
	for _, w := range taskWrites {
		items = append(items, w.it)
	}
	s.superviseInbox(ctx, items, linked) // a supervised task's supervisor hears of its new messages (supervise_inbox.go)
	s.deliverPending(ctx)
	s.startInboxAgents(ctx, cfg)
	syncInboxDebounceWake(s, cfg, time.Now())
}

// releaseInboxAgents returns unfinished twin work to the user even while promotion and starts are disabled.
func (s *Service) releaseInboxAgents(ctx context.Context) {
	b := &s.inbox
	b.mu.Lock()
	var changed []*inboxWrite
	now := time.Now()
	for _, it := range b.items {
		if w := b.releaseInboxAgent(it, HandlingFailed, i18n.T(b.userLang(), "assistant-inbox_agent.disabled"), now, true); w != nil {
			changed = append(changed, w)
		}
	}
	b.mu.Unlock()
	s.saveWrites(ctx, changed, "the disabled AI twin's work")
}

// releaseInboxAgent drops queued work and releases an unfinished item. Completed suggestions and confirmed
// actions waiting for a reply stay available. HandlingDone restores the item's tier; HandlingFailed returns it to
// Needs you. byDisable is true only for the twin's off transition, and is what distinguishes that interruption from a
// genuine failure for the next enabled pass. The caller holds b.mu and persists the returned write.
func (b *inboxBook) releaseInboxAgent(it *InboxItem, state, reason string, now time.Time, byDisable bool) *inboxWrite {
	active, pending := inboxAgentReleaseState(it)
	if !active && !pending {
		return nil
	}
	w := beginWrite(it)
	if active {
		if state == HandlingFailed {
			b.failHandling(it, reason, now)
		} else {
			b.setHandling(it, state, "", now)
			b.chainAdd(it, InboxChainEntry{Kind: ChainConcluded, At: now.UTC(), Text: reason})
		}
	}
	if a := it.Agent; a != nil {
		for _, n := range a.Pending {
			if n.Name == prompts.NoteTaskEvent && n.TaskID != "" {
				clearTaskEventKey(it, n.TaskID)
			}
		}
		a.InterruptedByDisable = byDisable && active
		a.Pending, a.Wake, a.Back, a.RetryAfter, a.DebounceUntil = nil, false, "", nil, time.Time{}
		a.DeferredAt, a.WakeSlot = nil, false
		a.AutoAgentNotify = nil
		a.deliveryFails, a.deliveryAfter, a.RecoveryAttempts = 0, time.Time{}, 0
	}
	b.settle(w)
	return w
}

// inboxAgentReleaseState identifies unfinished handling and queued work while the caller holds the inbox lock.
func inboxAgentReleaseState(it *InboxItem) (active, pending bool) {
	a, h := it.Agent, it.Handling
	active = it.open() && (h != nil && (h.State == HandlingLooking || h.State == HandlingAgent) ||
		h == nil && a != nil && (a.State == AgentQueued || a.State == AgentRunning))
	pending = a != nil && (len(a.Pending) > 0 || a.Wake || a.Back != "" || a.RetryAfter != nil || !a.DebounceUntil.IsZero() || a.DeferredAt != nil || a.WakeSlot)
	return active, pending
}

// startInboxAgents starts a processing conversation for the queued events that have none (newest first, while fewer
// than the configured number are looking): one the event's id finds (a start the manager restarted during) is taken
// back instead; one that comes after a lost conversation carries the recap and the chain.
func (s *Service) startInboxAgents(ctx context.Context, cfg InboxAgentConfig, only ...inboxMove) {
	b := &s.inbox
	linked := map[string]*prompts.InboxTask{} // read before the inbox lock (todos and sessions)
	for _, t := range s.activeTasks(ctx) {
		linked[t.ID] = &t
	}
	hello := s.hello(ctx)
	owner, language := inboxPromptOwner(hello), answerLanguage(hello.Locale)
	loc := s.location(ctx) // the chain's times, read in the user's zone (the hub runs in UTC)
	now := time.Now().UTC()
	byEvent := s.conversationsByEvent(ctx)
	fullCfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		// Queue admission is an authorization boundary too: an unknown current policy leaves work queued for the next pass.
		s.logf("inbox: fresh settings before queue admission: %v", err)
		return
	}
	if !fullCfg.Agent.Enabled {
		return
	}
	replyPolicy := fullCfg.ReplyPolicy
	policy := compileReplyPolicy(replyPolicy)
	// Tests and internal callers may start a queue pass without a preceding handPass. Apply the same fresh visibility
	// configuration as reply-policy admission, so a newly listed stored chat cannot start or keep an AI session.
	s.quarantineInboxVisibility(ctx, fullCfg.Visibility)
	clearInboxDebouncesForCfg(ctx, s, fullCfg.Agent, now, only...)
	b.mu.Lock()
	running := 0
	var queued []*InboxItem
	var released []*inboxWrite
	for _, it := range b.items {
		if it.Agent == nil {
			continue
		}
		if inboxVisibilityWithMembersExcludedLocked(b, it, fullCfg.Visibility) {
			if w := b.releaseInboxAgent(it, HandlingDone, i18n.T(b.userLang(), "assistant-inbox_agent.never"), now, false); w != nil {
				released = append(released, w)
			}
			continue
		}
		unstartedLooking := inboxreconcile.IsUnstartedLooking(it.open(), it.Handling != nil && it.Handling.State == HandlingLooking,
			it.Agent.SessionID, it.Agent.Of, it.Last, it.Agent.StartedAt != nil, it.Agent.Wake, it.Agent.hasReadyPending(), it.Agent.savingRetry)
		queuedStart := it.Agent.State == AgentQueued && it.Agent.SessionID == "" && it.open() && !it.Agent.savingRetry
		if (queuedStart || unstartedLooking) && (len(only) == 0 || slices.Contains(only, inboxMove{it.ID, it.Last})) {
			compiledPending := unstartedLooking && replyPolicyCompiledPendingLocked(it, policy)
			unstartedIneligible := unstartedLooking && !inboxreconcile.ReopenLookingEligible(it.Source, it.Kind,
				it.Agent.SessionID, it.Context, it.externallyRouted(), it.VisibilityExcluded, it.Agent.Of, it.Last)
			if key := inboxreconcile.QueuePolicyReleaseKey(b.policyTwin(it) == TwinNever, replyPolicyQueueBlocked(it, replyPolicy),
				replyPolicyQueuePending(it, replyPolicy), compiledPending, replyPolicyAllowsQueueLocked(it, policy), unstartedIneligible); key != "" {
				if w := b.releaseInboxAgent(it, HandlingDone, i18n.T(b.userLang(), key), now, false); w != nil {
					released = append(released, w)
				}
				continue
			}
			if queuedStart && !replyPolicyQueuePending(it, replyPolicy) && it.Agent.startDue(now) {
				queued = append(queued, it)
				continue
			}
		}
		if inboxConversationRunning(it) {
			running++
		}
	}
	b.sortQueued(queued)
	type job struct {
		it          *InboxItem
		todoID      string
		chat        string
		chatKey     string
		styleTarget ownerstyle.Target
		chainAgents []inboxreconcile.ChainAgentTarget
		richSnap    inboxcontext.ItemSnapshot
		prompt      func(*prompts.KBContext, *prompts.InboxAgentRichContext, bool, []prompts.InboxHandoffTarget, []prompts.InboxLinkedAgent, ownerstyle.Guidance, []prompts.InboxSuggestedTask, bool, string) string
		carried     int // the agent's told count when the first message was made: it carries the notes queued up to it
		prevSugSeq  int
		// Reservation fields let a per-start policy veto return this item to queued without consuming an outward start.
		turn, previousTurn, previousState string
		contentVersion                    string
		previousStarted, previousRetry    *time.Time
		previousAttempts                  int
	}
	var jobs []job
	var adopted []*inboxWrite
	larkDefault := max(b.larkAccount, 1)
	for _, it := range queued {
		if ref, ok := byEvent[it.ID]; ok && !it.Agent.lost(ref.SessionID) { // the event's conversation is there: go on in it
			w := beginWrite(it)
			it.Agent.MachineID, it.Agent.SessionID, it.Agent.Wake, it.Agent.StartedAt = ref.MachineID, ref.SessionID, true, &now
			it.Agent.deliveryFails, it.Agent.deliveryAfter = 0, time.Time{}
			b.setHandling(it, HandlingLooking, "", now)
			b.settle(w)
			adopted = append(adopted, w)
			continue
		}
		if len(jobs) >= max(agentConcurrency(cfg)-running, 0) {
			continue
		}
		if it.Agent.DeferredAt != nil {
			// A missing conversation recovered with held work reaches its first message only after this capacity check.
			// Admit now so that message includes every note and the replay establishes the same restoration state.
			b.admitInboxSourceWake(it, now)
		}
		previousState, previousStarted, previousAttempts := it.Agent.State, it.Agent.StartedAt, it.Agent.Attempts
		previousRetry, previousTurn := it.Agent.RetryAfter, it.Agent.ProcessingTurn
		it.Agent.State, it.Agent.StartedAt, it.Agent.Attempts, it.Agent.RetryAfter, it.Agent.DebounceUntil = AgentRunning, &now, it.Agent.Attempts+1, nil, time.Time{}
		delete(b.listMemo.kept, it.ID) // saved once the start returns: listed as running meanwhile (inbox_list_memo.go)
		turn := rand.Text()
		it.Agent.ProcessingTurn = turn
		jobs = append(jobs, job{it: it, turn: turn, previousTurn: previousTurn, previousState: previousState,
			previousStarted: previousStarted, previousRetry: previousRetry, previousAttempts: previousAttempts})
	}
	b.mu.Unlock()
	// A failed release stays queued for the next pass, but never starts under the rule.
	s.saveWrites(ctx, released, "the AI twin policy's queued work")
	// An adoption whose row failed is undone (no conversation again): its notes wait, and the next pass adopts it.
	s.saveWrites(ctx, adopted, "the adoption of its conversation")
	for _, w := range adopted {
		s.deliverNotes(ctx, w.it) // nothing goes for an undone one (no conversation)
	}
	restoreReservation := func(j job) {
		restored := false
		b.mu.Lock()
		if a := j.it.Agent; b.items[j.it.ID] == j.it && a != nil && a.State == AgentRunning && a.SessionID == "" && a.ProcessingTurn == j.turn {
			// Restore only the reservation fields. Notes, content, handling and other device state that arrived meanwhile
			// are concurrent work and must not be rolled back with a start that never happened.
			a.State, a.StartedAt, a.Attempts = j.previousState, j.previousStarted, j.previousAttempts
			a.RetryAfter, a.ProcessingTurn = j.previousRetry, j.previousTurn
			restored = true
		}
		b.mu.Unlock()
		if restored {
			if failed := s.saveInbox(ctx, []*InboxItem{j.it}); failed[j.it.ID] {
				s.logf("inbox: agent for %s: restoring its unstarted queue reservation could not be saved", j.it.ID)
			}
		}
	}
	for _, j := range jobs {
		jobCfg, configErr := s.inboxConfigFresh(ctx)
		if configErr != nil {
			// Each outward start is its own authorization boundary. With no fresh policy there is no start and no
			// consumed attempt; the next pass can admit the still-queued item.
			s.logf("inbox: fresh settings before starting %s: %v", j.it.ID, configErr)
			restoreReservation(j)
			continue
		}
		// Only the legacy empty profile receives automatic KB context. source_only and every unknown profile fail closed.
		allowKBContext := jobCfg.Agent.ReadProfile == ""
		ready, pending, visibilityExcluded := false, false, false
		var releaseWrite *inboxWrite
		b.mu.Lock()
		a := j.it.Agent
		current := b.items[j.it.ID] == j.it && j.it.open() && a != nil && a.State == AgentRunning && a.SessionID == "" && a.ProcessingTurn == j.turn
		if current {
			switch {
			case inboxVisibilityWithMembersExcludedLocked(b, j.it, jobCfg.Visibility):
				visibilityExcluded = true
			case b.policyTwin(j.it) == TwinNever || replyPolicyQueueBlocked(j.it, jobCfg.ReplyPolicy):
				// An earlier start in this same batch may have changed a later item's category or policy. Release its
				// reservation without Start instead of sending the stale prompt to a new conversation.
				releaseWrite = b.releaseInboxAgent(j.it, HandlingDone, i18n.T(b.userLang(), "assistant-inbox_agent.never"), time.Now().UTC(), false)
			case !replyPolicyAllowsQueueLocked(j.it, compileReplyPolicy(jobCfg.ReplyPolicy)):
				releaseWrite = b.releaseInboxAgent(j.it, HandlingDone, i18n.T(b.userLang(), "assistant-inbox_agent.reply_policy_blocked"), time.Now().UTC(), false)
			case replyPolicyQueuePending(j.it, jobCfg.ReplyPolicy):
				pending = true
			default:
				// Rebuild from live state immediately before the outward call, including the carried-note cursor and
				// policy scope captured in the prompt.
				promptAgent := b.inboxAgentForIn(j.it, owner, linked[a.TodoID], larkDefault, loc, language)
				promptAgent.ResponseTier = string(j.it.ResponseTier)
				promptAgent.ReplyPolicy = replyPolicyItemApplies(jobCfg.ReplyPolicy, j.it)
				promptAgent.AutoStartAgent, promptAgent.AutoStartDelayMinutes, promptAgent.AutoStartDelaySeconds = inboxautoagent.PromptAutoStartDelayForTier(jobCfg.Agent, b.policyAutoAgent(j.it), j.it.ResponseTier, now, loc)
				j.chatKey = inboxChatCooldownKey(j.it)
				if allowKBContext {
					promptAgent.KnowledgeDir = s.knowledge.Dir()
					promptAgent.RecentChatMatters = inboxautoagent.SelectRecentChatMatters(b.items, j.it.ID, j.chatKey, now,
						inboxautoagent.EffectiveSessionReuseWindow(jobCfg.Agent), inboxautoagent.MaxRecentChatMatters, loc,
						func(o *InboxItem) (string, string, string, string, string, string, time.Time, bool) {
							if o == nil || o.open() || o.DoneAt == nil || o.MergedInto != "" || inboxVisibilityWithMembersExcludedLocked(b, o, jobCfg.Visibility) {
								return "", "", "", "", "", "", time.Time{}, false
							}
							return o.ID, inboxChatCooldownKey(o), o.Title, o.Summary, o.Recap, o.DoneBy, *o.DoneAt, true
						})
				}
				turn := j.turn
				j.todoID, j.prevSugSeq = a.TodoID, j.it.SuggestSeq
				j.chainAgents = collectInboxChainAgents(j.it)
				j.chat = b.kbChatOf(j.it)
				j.styleTarget = b.ownerStyleTargetLocked(j.it)
				j.styleTarget.TargetLang = outboundvoice.InferTargetLang(j.it.Context, j.it.Summary, j.it.Title, a.Task)
				if allowKBContext {
					j.richSnap = b.richContextSnapshotLocked(j.it, j.chat)
				}
				j.carried = a.told
				j.contentVersion = replyPolicyContentVersion(j.it)
				j.prompt = func(kbc *prompts.KBContext, richCtx *prompts.InboxAgentRichContext, allowKBContext bool, targets []prompts.InboxHandoffTarget, agents []prompts.InboxLinkedAgent, style ownerstyle.Guidance, suggested []prompts.InboxSuggestedTask, reused bool, prevTitle string) string {
					if allowKBContext {
						promptAgent.KnowledgeDir = s.knowledge.Dir()
						if len(style.Samples) > 0 {
							promptAgent.OwnerStyleSamples = style.Samples
							promptAgent.OwnerStyleTag = ownerstyle.NewTag(style.Samples, style.Profile)
						}
						if style.Profile != "" {
							promptAgent.OwnerStyleProfile = style.Profile
							promptAgent.OwnerStyleProfileTag = ownerstyle.NewProfileTag(promptAgent.OwnerStyleTag, style.Samples, style.Profile)
						}
						promptAgent.RichContext = richCtx
					}
					promptAgent.KB, promptAgent.ToneCard = kbc, style.Card
					promptAgent.HandoffTargets = targets
					promptAgent.LinkedAgents = agents
					promptAgent.SuggestedTasks = suggested
					promptAgent.ReusedFromChat, promptAgent.PreviousTitle = reused, prevTitle
					return inboxProcessingPrompt(turn, prompts.RenderInboxAgent(promptAgent))
				}
				ready = true
			}
		}
		b.mu.Unlock()
		if releaseWrite != nil {
			s.saveWrites(ctx, []*inboxWrite{releaseWrite}, "the AI twin policy's rechecked queued work")
		}
		if visibilityExcluded {
			s.quarantineInboxVisibility(ctx, jobCfg.Visibility)
		}
		if pending {
			restoreReservation(j)
		}
		if !ready || visibilityExcluded {
			continue
		}
		var kbc *prompts.KBContext
		var richCtx *prompts.InboxAgentRichContext
		var style ownerstyle.Guidance
		if allowKBContext {
			if j.chat != "" {
				kbc = s.knowledge.ChatContext(ctx, j.chat)
			}
			if !j.styleTarget.Empty() {
				style = s.ownerstyle().GuidanceWithVisibility(ctx, j.styleTarget, jobCfg.Visibility)
			}
			richCtx = inboxAgentRichContext(ctx, s, j.richSnap, inboxcontext.NewAgentSends(s.ownerstyle().AgentSentTexts(ctx, j.styleTarget, j.richSnap.HistorySince(now), now)), kbc, owner, language, loc, now)
		}
		targets := s.inboxPromptHandoffTargets(ctx, j.todoID)
		var linkedAgents []prompts.InboxLinkedAgent
		for _, ca := range j.chainAgents {
			if !inboxSessionDeleted(ctx, s, ca.MachineID(), ca.SessionID()) {
				linkedAgents = append(linkedAgents, prompts.InboxLinkedAgent{Machine: ca.MachineID(), Session: ca.SessionID(), Title: ca.Title()})
			}
		}
		suggested := s.inboxSuggestedTasks(ctx, j.it.ID, j.todoID, linked)
		cctx, cancel := context.WithTimeout(ctx, inboxAgentStartWait)
		promptCfg := cfg
		promptCfg.ReadProfile = jobCfg.Agent.ReadProfile // the profile that actually governed this rebuilt prompt
		machineID, sessionID, reused, authChanged := tryReuseInboxChatSession(cctx, s, promptCfg, jobCfg, j.it, j.chatKey, j.contentVersion, j.turn, j.prevSugSeq, now,
			func(prevTitle string) string {
				return j.prompt(kbc, richCtx, allowKBContext, targets, linkedAgents, style, suggested, true, prevTitle)
			})
		var err error
		if authChanged {
			err = errInboxStartAuthorization
		} else if !reused {
			machineID, sessionID, err = s.startInboxAgentAuthorized(cctx, promptCfg, j.it, j.prompt(kbc, richCtx, allowKBContext, targets, linkedAgents, style, suggested, false, ""), j.contentVersion, j.turn)
		}
		cancel()
		if errors.Is(err, errInboxStartAuthorization) {
			// No outward session was created. Return the reservation to queued without consuming its attempt budget.
			restoreReservation(j)
			continue
		}
		b.mu.Lock()
		a = j.it.Agent
		// A note that asks for work while the start was on its way queued the event again (tell, no conversation yet):
		// the conversation that started is that work, and the note goes into it (#5366).
		woken := a != nil && a.State == AgentQueued && a.Wake && a.SessionID == "" && err == nil
		tellNow, lateClosed := false, false
		if a != nil && (a.State == AgentRunning || woken) && (a.SessionID == "" || (reused && a.SessionID == sessionID)) {
			if err != nil {
				// The item may have been replied to or filed while the start was in flight: it never queues again.
				s.requeueAgentStart(ctx, a, err, time.Now().UTC(), j.it.open())
				if a.State == AgentFailed {
					b.failHandling(j.it, a.Error, time.Now())
				}
				s.logf("inbox: agent for %s: %v", j.it.ID, err)
			} else {
				a.State, a.MachineID, a.SessionID, a.ToneCard = AgentRunning, machineID, sessionID, style.Tone // its first message's card
				s.tonecards().Spoke(sessionID, style.Tone)
				a.deliveryFails, a.deliveryAfter = 0, time.Time{}
				// The first message carried the notes pending when it was made; those told since still go.
				a.keepToldSince(j.carried)
				tellNow = a.hasReadyPending()
				if !tellNow {
					a.Wake = false
				}
				a.Lost = inboxreconcile.TrimLostSessions(a.Lost)
				b.noteHandling(j.it, machineID, sessionID, reused)
				if !reused || j.it.SuggestSeq == j.prevSugSeq {
					b.setHandling(j.it, HandlingLooking, "", time.Now())
				}
			}
		} else if err == nil && !j.it.open() && sessionID != "" {
			lateClosed = true
		}
		b.mu.Unlock()
		if lateClosed {
			go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{
				inboxautoagent.NewHardBrakeTarget(j.it.ID, "self_replied", machineID, sessionID, "", ""),
			})
			continue
		}
		// No rollback here: the start had its effect on a machine (a live conversation, or a refused start counted in
		// the attempts). Undone, the next pass would start a second conversation with a fresh attempt budget, and the
		// live one's suggestion would find no event. The row catches up at the item's next save.
		if failed := s.saveInbox(ctx, []*InboxItem{j.it}); failed[j.it.ID] {
			s.logf("inbox: agent for %s: its start could not be saved; the live state stays until the next save", j.it.ID)
		}
		if tellNow {
			s.deliverNotes(ctx, j.it)
		}
	}
	if len(jobs) > 0 {
		s.publish(ctx) // the hub knows the agents' conversations (no finished push for them)
	}
	if len(only) == 0 {
		syncInboxDebounceWake(s, fullCfg.Agent, time.Now())
	}
}

// kbChatOf is the knowledge base's chat of an item: Feishu, mail, subscription archive, or connector chat.
func (b *inboxBook) kbChatOf(it *InboxItem) string {
	switch {
	case it.Lark != nil:
		return kb.ChatID("lark", it.Lark.FeedID)
	case it.Mail != nil:
		return kb.ChatID("mail", it.Mail.AccountID+"-"+strings.ToLower(it.Mail.From.Email))
	case it.Connector != nil:
		b.srcMu.RLock()
		defer b.srcMu.RUnlock()
		via, isSub := b.vias[it.Source]
		return inboxview.ConnectorKBChat(it.Source, it.Connector.Thread, it.Connector.Tags, via.chats[it.Connector.Thread], isSub)
	}
	return ""
}

// startInboxAgent starts a headless conversation like the assistant's (same directory, so the same tools) on the
// inbox agent's model (model settings > inbox.agent). Untitled skips ordinary auto-naming; the item's subject
// names it below. Its origin keeps it archived in the session snapshot; the Inbox item opens its transcript.
func (s *Service) startInboxAgent(ctx context.Context, cfg InboxAgentConfig, it *InboxItem, prompt string) (machineID, sessionID string, err error) {
	b := &s.inbox
	b.mu.Lock()
	contentVersion := replyPolicyContentVersion(it)
	turn := ""
	if it.Agent != nil {
		turn = it.Agent.ProcessingTurn
	}
	b.mu.Unlock()
	return s.startInboxAgentAuthorized(ctx, cfg, it, prompt, contentVersion, turn)
}

func inboxStartAuthorizedLocked(b *inboxBook, it *InboxItem, cfg InboxAgentConfig, freshCfg assistantwire.InboxConfig, policy replyPolicySpec, contentVersion, turn string) (authorized, visDenied bool) {
	a := it.Agent
	visDenied = inboxVisibilityWithMembersExcludedLocked(b, it, freshCfg.Visibility)
	authorized = b.items[it.ID] == it && it.open() && a != nil && a.State == AgentRunning && a.SessionID == "" &&
		a.ProcessingTurn == turn && replyPolicyContentVersion(it) == contentVersion && b.policyTwin(it) != TwinNever &&
		!visDenied && cfg.ReadProfile == freshCfg.Agent.ReadProfile &&
		!replyPolicyQueueBlocked(it, freshCfg.ReplyPolicy) && !replyPolicyQueuePending(it, freshCfg.ReplyPolicy) &&
		replyPolicyAllowsQueueLocked(it, policy)
	return authorized, visDenied
}

// startInboxAgentAuthorized receives the exact authorization tuple captured under the same lock as the prompt. Device
// and KB preparation may block; the final fence must compare the live row with that tuple, never with a newer snapshot
// captured after the wait.
func (s *Service) startInboxAgentAuthorized(ctx context.Context, cfg InboxAgentConfig, it *InboxItem, prompt, contentVersion, turn string) (machineID, sessionID string, err error) {
	machine := s.settings(ctx).MachineID
	if _, ok := s.device(ctx, cfg.Machine); ok && cfg.Machine != "" {
		machine = cfg.Machine
	}
	if _, ok := s.device(ctx, machine); !ok || machine == "" {
		return "", "", errNoInboxMachine
	}
	freshCfg, configErr := s.inboxConfigFresh(ctx)
	if configErr != nil || !freshCfg.Agent.Enabled {
		return "", "", errInboxStartAuthorization
	}
	policy := compileReplyPolicy(freshCfg.ReplyPolicy)
	b := &s.inbox
	b.mu.Lock()
	authorized, visibilityDenied := inboxStartAuthorizedLocked(b, it, cfg, freshCfg, policy, contentVersion, turn)
	b.mu.Unlock()
	if visibilityDenied {
		s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
	}
	if !authorized {
		return "", "", errInboxStartAuthorization
	}
	sess, err := s.Start(ctx, StartParams{Text: prompt, Purpose: models.PurposeAgent, MachineID: machine, Untitled: true, Origin: OriginInbox,
		OriginRef: it.ID})
	if err != nil {
		return "", "", err
	}
	// "MMDD | Inbox | the item's title" from the start, not its prompt's first line (#3264).
	s.titleFixed(sess.MachineID, sess.SessionID, time.Now(), titleInbox, it.Title)
	return sess.MachineID, sess.SessionID, nil
}

func tryReuseInboxChatSession(
	ctx context.Context, s *Service, cfg InboxAgentConfig, jobCfg assistantwire.InboxConfig,
	it *InboxItem, chatKey, contentVersion, turn string, prevSugSeq int, now time.Time,
	buildPrompt func(prevTitle string) string,
) (string, string, bool, bool) {
	window := inboxautoagent.EffectiveSessionReuseWindow(jobCfg.Agent)
	if window <= 0 || jobCfg.Agent.ReadProfile != "" || chatKey == "" {
		return "", "", false, false
	}
	targetMachine := s.settings(ctx).MachineID
	if _, ok := s.device(ctx, cfg.Machine); ok && cfg.Machine != "" {
		targetMachine = cfg.Machine
	}
	b := &s.inbox
	var freshCfg assistantwire.InboxConfig
	var prevItem *InboxItem
	return inboxautoagent.RunChatSessionReuse(window, true, it.ID, now, &b.sessionReuses,
		func() (inboxautoagent.ReusableChatSession, bool) {
			b.mu.Lock()
			defer b.mu.Unlock()
			cand, ok := inboxautoagent.SelectReusableChatSession(b.items, it.ID, chatKey, targetMachine, now, window,
				inboxautoagent.MaxSameChatSessionReuses, s.sameMachine, func(sid string) bool { return it.Agent != nil && it.Agent.lost(sid) },
				&b.sessionReuses, &b.hardBrakes, func(o *InboxItem) (string, string, string, string, string, time.Time, bool, bool) {
					if o == nil || o.MergedInto != "" || o.Agent == nil {
						return "", "", "", "", "", time.Time{}, o != nil && o.open(), false
					}
					var doneAt time.Time
					if o.DoneAt != nil {
						doneAt = *o.DoneAt
					}
					elig := !o.open() && o.DoneAt != nil && o.Agent.SessionID != "" && o.Agent.State != AgentFailed &&
						(o.Handling == nil || o.Handling.State != HandlingFailed) && b.policyTwin(o) != TwinNever &&
						!inboxVisibilityWithMembersExcludedLocked(b, o, jobCfg.Visibility)
					return o.ID, inboxChatCooldownKey(o), o.Title, o.Agent.MachineID, o.Agent.SessionID, doneAt, o.open(), elig
				})
			if !ok || !b.sessionReuses.TryReserve(cand.MachineID(), cand.SessionID(), it.ID) {
				return inboxautoagent.ReusableChatSession{}, false
			}
			return cand, true
		},
		func(m, sid string) bool {
			sess, found, reachable := s.inboxAgentSession(ctx, m, sid)
			v, originKnown, originIsInbox := s.settings(ctx), false, false
			s.origins.mu.Lock()
			if s.originsLocked(ctx) {
				if o := s.origins.m[sid]; o != nil {
					originKnown, originIsInbox = true, o.Origin == OriginInbox
				}
			}
			s.origins.mu.Unlock()
			unsendable := inboxreconcile.SessionUnsendable(sess) || inboxSessionDeleted(ctx, s, m, sid) || slices.Contains(v.Leaders, sid)
			return inboxautoagent.IsHealthyReusableTwinSession(sess, found, reachable, unsendable, OriginInbox, v.Main, v.BackgroundSupervisor, s.queuedFor(sid), originKnown, originIsInbox)
		},
		func() (bool, bool, bool) {
			var err error
			freshCfg, err = s.inboxConfigFresh(ctx)
			return err == nil, err == nil && freshCfg.Agent.Enabled, err == nil && freshCfg.Agent.ReadProfile == "" && cfg.ReadProfile == freshCfg.Agent.ReadProfile
		},
		func(prevID string) (func(), bool) {
			v, _ := b.telling.LoadOrStore(prevID, &sync.Mutex{})
			mu := v.(*sync.Mutex)
			if !mu.TryLock() {
				return nil, false
			}
			return mu.Unlock, true
		},
		func(cand inboxautoagent.ReusableChatSession) (bool, bool) {
			policy := compileReplyPolicy(freshCfg.ReplyPolicy)
			b.mu.Lock()
			authorized, visDenied := inboxStartAuthorizedLocked(b, it, cfg, freshCfg, policy, contentVersion, turn)
			if !authorized {
				b.mu.Unlock()
				if visDenied {
					s.quarantineInboxVisibility(ctx, freshCfg.Visibility)
				}
				return false, true
			}
			prev := b.items[cand.SourceItemID()]
			if prev == nil || prev.open() || prev.DoneAt == nil || prev.MergedInto != "" || prev.Agent == nil || prev.Agent.SessionID != cand.SessionID() ||
				inboxVisibilityWithMembersExcludedLocked(b, prev, freshCfg.Visibility) || b.hardBrakes.IsSessionBraking(cand.MachineID(), cand.SessionID()) ||
				inboxautoagent.SessionSharedByOtherOpen(b.items, "", func(o *InboxItem) bool {
					return o != nil && o.open() && o.Agent != nil && o.Agent.SessionID == cand.SessionID()
				}) {
				b.mu.Unlock()
				return false, false
			}
			prev.Agent.MachineID, prev.Agent.SessionID, prev.Agent.ProcessingTurn, prev.Agent.Pending, prev.Agent.Wake = "", "", "", nil, false
			it.Agent.MachineID, it.Agent.SessionID = cand.MachineID(), cand.SessionID()
			delete(b.listMemo.kept, prev.ID)
			delete(b.listMemo.kept, it.ID)
			b.hardBrakes.Unsuppress(cand.MachineID(), cand.SessionID())
			prevItem = prev
			b.mu.Unlock()
			return true, false
		},
		func(m, sid string) { s.originSet(ctx, m, sid, OriginInbox, it.ID, "") },
		func(string) {
			if prevItem != nil {
				s.saveInbox(ctx, []*InboxItem{prevItem})
			}
		},
		func(m, sid, prevTitle string) error { return s.sendToSession(ctx, m, sid, buildPrompt(prevTitle)) },
		func(_, sid string) bool {
			b.mu.Lock()
			defer b.mu.Unlock()
			if it.SuggestSeq != prevSugSeq || !it.open() {
				return true
			}
			if it.Agent != nil && it.Agent.SessionID == sid && it.Agent.ProcessingTurn == turn {
				it.Agent.MachineID, it.Agent.SessionID = "", ""
				it.Agent.Lost = append(it.Agent.Lost, sid)
				delete(b.listMemo.kept, it.ID)
			}
			return false
		},
		func(m, sid string) { s.titleFixed(m, sid, time.Now(), titleInbox, it.Title) },
	)
}

func definiteStartError(err error) bool {
	return inboxreconcile.DefiniteStartError(err, errNoInboxMachine, ErrNoDevice, models.ErrInboxLauncherIncompatible)
}

// requeueAgentStart settles an agent whose start answered without a conversation. A definite refusal fails it at
// once; an unknown result queues it again with backoff until the attempts are spent, then fails it. canRetry is
// false for an item settled (replied or filed) while the start was in flight: it must not come back queued. Either
// way the item keeps a localized plain sentence, never the error's own words. The caller holds the inbox lock.
func (s *Service) requeueAgentStart(ctx context.Context, a *InboxAgent, err error, now time.Time, canRetry bool) {
	a.MachineID, a.SessionID, a.StartedAt, a.Error = "", "", nil, ""
	retryAt, errKey := inboxreconcile.StartFailureDecision(err, a.Attempts, inboxAgentStartMaxAttempts,
		inboxAgentStartBackoff, now, canRetry, models.ErrInboxLauncherIncompatible, errNoInboxMachine, ErrNoDevice)
	if retryAt != nil {
		a.State, a.RetryAfter = AgentQueued, retryAt
		return
	}
	a.State, a.RetryAfter, a.Error = AgentFailed, nil, i18n.T(s.lang(ctx), errKey)
}

// sweepInboxAgents settles the events' conversations: one looking that ended its turn without a suggestion (after its
// first minute) or ran past the timeout fails, so does one whose sub-session ran past four timeouts. A turn woken from
// waiting instead returns to waiting with its next check time. A start the manager did not live to record goes back to
// the queue (the event's id finds its conversation).
func (s *Service) sweepInboxAgents(ctx context.Context, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	b.mu.Lock()
	var running []*InboxItem
	var changed []*inboxWrite
	var failNotifies map[*inboxWrite]assistantwire.Notification
	for _, it := range b.items {
		a, h := it.Agent, it.Handling
		switch {
		case a == nil || a.savingRetry || (!a.DebounceUntil.IsZero() && now.Before(a.DebounceUntil)):
		case a.DeferredAt != nil && (h == nil || h.State != HandlingAgent || inboxDeferredAgentStop(it)):
			// A held wake has not started a processing turn. Replied-while-Agent keeps its current Agent's supervision
			// only until that Agent's settled stop is itself deferred; a known-settled stop must never time out as running.
		case a.SessionID != "" && (a.State == AgentRunning || h != nil && (h.State == HandlingLooking || h.State == HandlingAgent)):
			running = append(running, it)
		case h != nil && h.State == HandlingAgent && a.hasRetryNote():
			running = append(running, it) // a retry can wait for its linked Agent before it has a processing conversation
		case a.State != AgentRunning || a.SessionID != "":
		case a.StartedAt == nil || now.Sub(*a.StartedAt) > inboxAgentStartWait+time.Minute:
			w := beginWrite(it)
			a.State, a.StartedAt = AgentQueued, nil
			b.settle(w)
			changed = append(changed, w)
		}
	}
	b.mu.Unlock()
	for _, it := range running {
		b.mu.Lock()
		if it.Agent == nil || it.Agent.savingRetry || !it.open() {
			b.mu.Unlock()
			continue
		}
		a := *it.Agent
		retrying, hasReadyPending := a.hasRetryNote(), a.hasReadyPending()
		state := HandlingLooking
		if it.Handling != nil {
			state = it.Handling.State
		}
		var link *InboxChainLink
		if state == HandlingAgent {
			link = inboxLatestAgentLink(it)
		}
		b.mu.Unlock()
		reason, returnToWaiting, detachGone, checkNoDraft := "", false, false, false
		switch {
		case state == HandlingAgent:
			if link != nil {
				sess, found, reachable := s.inboxAgentSession(ctx, link.MachineID, link.SessionID)
				if reachable && found {
					if !s.recordInboxAgentStops(ctx, sess) { // also repairs a stop report lost in a restart
						continue // known unsettled work (or an undone stop): wait for the next pass, never time it out now
					}
					b.mu.Lock()
					stillAgent := it.Agent != nil && it.Agent.SessionID == a.SessionID && it.Handling != nil && it.Handling.State == HandlingAgent &&
						!inboxDeferredAgentStop(it)
					b.mu.Unlock()
					if !stillAgent {
						continue // the stop returned the item to its processing conversation or is held for capacity
					}
				} else if retrying && reachable {
					b.mu.Lock()
					if it.open() && it.Agent != nil && sameTime(it.Agent.StartedAt, a.StartedAt) &&
						it.Handling != nil && it.Handling.State == HandlingAgent && it.Agent.hasRetryNote() {
						w := beginWrite(it)
						b.wakeInboxRetry(it, now)
						b.settle(w)
						changed = append(changed, w)
					}
					b.mu.Unlock()
					continue
				}
			}
			// Only a session known to be unsettled waits past this bound. A link evicted by the chain cap, a session the
			// node definitively says is gone, or an unreachable node keeps the old four-timeout fallback instead of hanging.
			if a.StartedAt != nil && now.Sub(*a.StartedAt) > 4*agentTimeout(cfg) {
				reason = i18n.T(s.lang(ctx), "assistant-inbox_agent.timeout")
			}
		case state != HandlingLooking:
		case a.StartedAt != nil && now.Sub(*a.StartedAt) > agentTimeout(cfg):
			reason = i18n.T(s.lang(ctx), "assistant-inbox_agent.timeout")
			returnToWaiting = a.Back == HandlingWaiting
		case a.StartedAt != nil && now.Sub(*a.StartedAt) > time.Minute:
			sess, found, reachable := s.inboxAgentSession(ctx, a.MachineID, a.SessionID)
			switch inboxreconcile.EvaluateLookingSweep(a.Wake, hasReadyPending, sess, found, reachable) {
			case inboxreconcile.SweepSessionGone():
				detachGone = true
			case inboxreconcile.SweepNoDraft():
				reason = i18n.T(s.lang(ctx), "assistant-inbox_agent.no_draft")
				returnToWaiting = a.Back == HandlingWaiting
				checkNoDraft = true
			}
		}
		if reason == "" && !detachGone {
			continue
		}
		b.mu.Lock()
		// A wake queued during the session read can keep the same session and handling state; only settle the turn we read.
		if b.items[it.ID] == it && it.open() && it.Agent != nil && !it.Agent.savingRetry &&
			it.Agent.MachineID == a.MachineID && it.Agent.SessionID == a.SessionID &&
			(it.Handling == nil || it.Handling.State == state) &&
			a.Back == it.Agent.Back && sameTime(a.StartedAt, it.Agent.StartedAt) && !inboxDeferredAgentStop(it) &&
			(!checkNoDraft || (!it.Agent.Wake && !it.Agent.hasReadyPending())) {
			w := beginWrite(it)
			if detachGone {
				b.detachLost(it, a.SessionID, true, now)
			} else if it.Suggestion != nil { // new messages left its suggestion standing: it still holds
				b.setHandling(it, HandlingDone, "", now)
			} else if returnToWaiting && it.Agent.Back == HandlingWaiting {
				b.resumeInboxWaiting(it, now)
			} else {
				if it.Agent.AutoAgentNotify != nil {
					if failNotifies == nil {
						failNotifies = map[*inboxWrite]assistantwire.Notification{}
					}
					failNotifies[w] = inboxautoagent.BuildFailedNotification(b.userLang(), it.ID, it.Title, reason,
						cmp.Or(it.Agent.MachineID, it.Agent.AutoAgentNotify.MachineID),
						cmp.Or(it.Agent.SessionID, it.Agent.AutoAgentNotify.SessionID),
						it.Agent.AutoAgentNotify.TriggerVersion)
					it.Agent.AutoAgentNotify = nil
				}
				b.failHandling(it, reason, now)
			}
			b.settle(w)
			changed = append(changed, w)
		}
		b.mu.Unlock()
	}
	// Undone, a settled conversation is still running in memory: the next sweep settles it again.
	s.saveWrites(ctx, changed, "its settled conversation")
	for w, n := range failNotifies {
		if !w.undone {
			sendInboxAutoAgentNotification(ctx, s, n)
		}
	}
}

// inboxAgentFor is what the AI twin's first message is made of, but the knowledge base's part.
func (b *inboxBook) inboxAgentFor(it *InboxItem, owner string, linked *prompts.InboxTask, larkDefault int, loc *time.Location) prompts.InboxAgent {
	return b.inboxAgentForIn(it, owner, linked, larkDefault, loc, answerLanguage(string(b.userLang())))
}

func (b *inboxBook) inboxAgentForIn(it *InboxItem, owner string, linked *prompts.InboxTask, larkDefault int, loc *time.Location, language string) prompts.InboxAgent {
	a := prompts.InboxAgent{Language: language, Owner: owner, EventID: it.ID, Title: it.Title, Item: b.promptItemIn(it, language), Task: it.Agent.Task, Reason: it.Agent.Reason,
		Linked: linked}
	a.Resumed = len(it.Agent.Lost) > 0
	if a.Resumed || it.Agent.hasRetryNote() {
		a.Recap = it.Recap
		for _, e := range it.Chain {
			a.Chain = append(a.Chain, chainLine(e, loc))
		}
	}
	for _, n := range it.Agent.Pending {
		if n.Deferred {
			continue
		}
		if n.Name != prompts.NoteNewMessages { // the item above is its content now
			a.Notes = append(a.Notes, renderNoteIn(n, owner, language))
		}
	}
	switch {
	case it.Lark != nil:
		a.Lark = &prompts.InboxAgentLark{FeedID: it.Lark.FeedID}
		if account := larkItemAccount(it); account != larkDefault {
			a.Lark.Account = account
		}
	case it.Doc != nil:
		a.Doc = &prompts.InboxAgentDoc{URL: it.Doc.URL, Rows: len(it.Doc.Rows) > 0}
	case it.Moment != nil:
		a.Moment = &prompts.InboxAgentMoment{PostID: it.Moment.PostID}
	case it.Connector != nil:
		a.Connector = &prompts.InboxAgentConnector{Source: it.Source, URL: it.Connector.URL, ReplyTo: it.Connector.ReplyTo}
		b.srcMu.RLock()
		if v, ok := b.vias[it.Source]; ok { // a subscription's: what it reads (#6222)
			a.Connector.Name, a.Connector.Via, a.Connector.ViaSource = b.names[it.Source], v.connector, v.source
		}
		b.srcMu.RUnlock()
	case it.Mail != nil && len(it.Mail.UIDs) > 0:
		a.Mail = &prompts.InboxAgentMail{Account: it.Mail.AccountID, Mailbox: it.Mail.Mailbox, UID: it.Mail.UIDs[len(it.Mail.UIDs)-1]}
	}
	return a
}

// twinPlace is the tone-card place the AI twin in conversation sessionID writes at (its item's target) when twin, with its
// first message's card; busy while the book is held (TryLock: a send made under b.mu must not wait), known false for an unknown item.
func (s *Service) twinPlace(sessionID string, twin bool) (p assistantwire.TonePlace, first proto.ToneCardRef, known, busy bool) {
	if !twin || !s.inbox.mu.TryLock() {
		return p, first, false, twin
	}
	defer s.inbox.mu.Unlock()
	if it := s.inbox.itemOfAgent(sessionID); it != nil {
		return ownerstyle.TonePlace(s.inbox.ownerStyleTargetLocked(it)), it.Agent.ToneCard, true, false
	}
	return p, first, false, false
}

// itemOfAgent is the item whose agent runs in conversation sessionID. Under b.mu.
func (b *inboxBook) itemOfAgent(sessionID string) *InboxItem {
	it, _ := inboxautoagent.SelectItemByAgentSession(b.items, sessionID, func(o *InboxItem) (string, string, bool, time.Time) {
		if o == nil || o.Agent == nil {
			return "", "", false, time.Time{}
		}
		return o.ID, o.Agent.SessionID, o.open(), o.UpdatedAt
	})
	return it
}

// inboxDraftWait bounds how long a draft waits for its agent's start to record the conversation (agentStarting).
var inboxDraftWait = 15 * time.Second

// agentStarting: an agent is being started and does not know its conversation yet. Callers hold b.mu.
func (b *inboxBook) agentStarting() bool {
	for _, it := range b.items {
		if it.Agent != nil && it.Agent.State == AgentRunning && it.Agent.SessionID == "" {
			return true
		}
	}
	return false
}

// itemAgentStarting: item id's own agent is being started and does not know its conversation yet. Callers hold b.mu.
func (b *inboxBook) itemAgentStarting(id string) bool {
	it := b.items[id]
	return it != nil && it.Agent != nil && it.Agent.State == AgentRunning && it.Agent.SessionID == ""
}

// messageCardOf is the card for an item whose draft is about a task; nil when it is about none. Under b.mu.
func messageCardOf(it *InboxItem) *MessageCard {
	if it.Agent == nil || it.Agent.TodoID == "" || it.Agent.Draft == "" {
		return nil
	}
	return &MessageCard{TodoID: it.Agent.TodoID, Source: it.Source, Account: it.AccountName, Chat: it.Title, Sender: it.Sender,
		Text: clip(strings.TrimSpace(it.Preview), 400), Draft: it.Agent.Draft, MessageVersion: it.Last, Card: proto.ReplyDraftCard()}
}

// inboxSentAt finds completed replies Persona recorded as sent. The filing reason alone also covers replies made in the source.
func (s *Service) inboxSentAt(ctx context.Context, ids []string) map[string]time.Time {
	return s.inboxCardDoneAt(ctx, ids, true)
}

// inboxFiledAt finds each item's own filing time. An unfinished merged member has none, even when it is not open.
func (s *Service) inboxFiledAt(ctx context.Context, ids []string) map[string]time.Time {
	return s.inboxCardDoneAt(ctx, ids, false)
}

// inboxCardDoneAt keeps closed drafts filed for as long as their history is stored, including after memory eviction.
func (s *Service) inboxCardDoneAt(ctx context.Context, ids []string, sentOnly bool) map[string]time.Time {
	b := &s.inbox
	out := make(map[string]time.Time, len(ids))
	if s.inboxReady(ctx) != nil {
		return out
	}
	lookup := func(id string) (*InboxItem, bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		it := b.items[id]
		return it, it != nil
	}
	record := func(it *InboxItem) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if it.DoneAt != nil && (!sentOnly || it.DoneBy == "replied" && it.hasChainEventAt(ChainSent, *it.DoneAt)) {
			out[it.ID] = *it.DoneAt
		}
	}
	if err := inboxreconcile.ResolveCachedOrStored(ids, lookup, record,
		func(missing []string) ([][]byte, error) {
			if st := s.inboxDB(); st != nil {
				return st.DoneInboxItemsByID(ctx, missing)
			}
			return nil, nil
		},
		func(raw []byte) (string, *InboxItem, bool) {
			var it InboxItem
			if json.Unmarshal(raw, &it) != nil || it.ID == "" {
				return "", nil, false
			}
			return it.ID, &it, true
		}); err != nil {
		s.logf("inbox: read card history: %v", err)
	}
	return out
}

// ActiveTasks are the tasks going on, as the inbox's judge and AI twin link messages to them.
func (s *Service) ActiveTasks(ctx context.Context) []prompts.InboxTask { return s.activeTasks(ctx) }

func (s *Service) inboxSuggestedTasks(ctx context.Context, itemID, confirmedTodoID string, linked map[string]*prompts.InboxTask) []prompts.InboxSuggestedTask {
	reader := s.inboxTodoLinkReader()
	if reader == nil || itemID == "" {
		return nil
	}
	rows, err := reader(ctx, []string{itemID})
	if err != nil {
		return nil
	}
	return taskapp.BuildSuggestedInboxTasks(rows, itemID, confirmedTodoID, func(taskID string) (prompts.InboxTask, bool) {
		if t := linked[taskID]; t != nil {
			return *t, true
		}
		if t, ok := s.todoNow(taskID); ok && !t.Cancelled() && !isAskTodo(t.ID) && !t.isConcern() && t.ItemType != db.ItemTypePersonal {
			state := "open"
			if t.DoneAt != nil {
				state = "done"
			}
			return prompts.InboxTask{ID: t.ID, Title: t.Title, State: state}, true
		}
		return prompts.InboxTask{}, false
	})
}
