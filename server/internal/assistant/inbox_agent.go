package assistant

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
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

func inboxSlot(it *InboxItem, ordinaryOnly bool) bool {
	if it == nil || it.Agent == nil {
		return false
	}
	a, h := it.Agent, it.Handling
	return inboxreconcile.OccupiesSlot(it.open(), a.SessionID, a.DeferredAt != nil,
		h == nil && a.State == AgentRunning || h != nil && h.State == HandlingLooking, !ordinaryOnly && a.WakeSlot)
}

func inboxOrdinaryRunning(it *InboxItem) bool     { return inboxSlot(it, true) }
func inboxConversationRunning(it *InboxItem) bool { return inboxSlot(it, false) }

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
	TurnRetries      int         `json:"turn_retries,omitempty"`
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
	// turnDraftSeq* snapshots the pre-LLM send-fact sequence watermark when an agent turn starts (in memory only).
	turnDraftSeq      int64
	turnDraftSeqKnown bool
	turnDraftSeqFor   string
}

// queueNote adds a note to Pending, keeping 20 places for ordinary notes plus one for a recent retry instruction.
func (a *InboxAgent) queueNote(n inboxNote) {
	a.Pending = inboxreconcile.QueueNote(a.Pending, n, func(n inboxNote) bool { return n.Retry })
	a.told++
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

// detachLost detaches a dead/deleted/unsendable or cross-engine processing session and optionally requeues recovery.
// Returns true when an immediate recovery pass should start right away. Under b.mu.
func (b *inboxBook) detachLost(it *InboxItem, sid string, requeue, crossEngine bool, now time.Time) (retryNow bool) {
	a := it.Agent
	if a == nil {
		return false
	}
	a.Lost = inboxreconcile.AppendLostSession(a.Lost, sid)
	a.MachineID, a.SessionID, a.WakeSlot = "", "", false
	a.deliveryFails, a.deliveryAfter, a.TurnRetries = 0, time.Time{}, 0
	if it.Handling != nil {
		it.Handling.MachineID, it.Handling.SessionID = "", ""
	}
	b.listMemo.forget(it.ID)
	if !requeue {
		a.Pending = nil
		return false
	}
	if crossEngine {
		a.State, a.Attempts, a.RetryAfter, a.Wake, a.DebounceUntil = AgentQueued, 0, nil, true, time.Time{}
		return true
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

// handInbox coalesces starts, pending deliveries and due checks. A release that
// races the end of a pass must still schedule the next one.
func (s *Service) handInbox(ctx context.Context) {
	b := &s.inbox
	inboxreconcile.RequestPass(ctx, &b.handAgain, &b.handing, s.handPass)
}

// inboxTwinChangedCall applies a committed switch without waiting for a source collection or a full handling pass.
func (s *Service) inboxTwinChangedCall(ctx context.Context, change assistantwire.InboxTwinChanged) (assistantwire.InboxAck, error) {
	b := &s.inbox
	b.cfgMu.Lock()
	inboxautoagent.ApplyTwinChanged(&b.cfg.Agent, change)
	cfg := b.cfg.Agent
	b.cfgAt, b.cfgEpoch = time.Time{}, b.cfgEpoch+1
	b.cfgMu.Unlock()
	if err := s.inboxReady(ctx); err != nil {
		return assistantwire.InboxAck{}, err
	}
	if !change.Enabled {
		b.debounceWake.Stop()
		b.autoStartWake.Stop()
		b.deliveryWake.Stop()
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
	// The legacy queue gate runs in startInboxAgents below; filter escalated rows under b.mu while escalating so held/blocked
	// items stay out of task judging and supervision without racing concurrent inbox writes.
	escalated, taskWrites := b.escalateWithPolicyAndDebounce(now.Add(-agentMaxAge(cfg)), now, policy, fullCfg.ReplyPolicy, cfg)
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
	s.superviseInbox(ctx, itemsOf(taskWrites), linked) // a supervised task's supervisor hears of its new messages (supervise_inbox.go)
	s.deliverPending(ctx)
	s.startInboxAgents(ctx, cfg)
	nowEnd := time.Now()
	syncInboxDebounceWake(s, cfg, nowEnd)
	syncInboxDeliveryWake(s, cfg, nowEnd)
}

// releaseInboxAgents returns unfinished twin work to the user even while promotion and starts are disabled.
func (s *Service) releaseInboxAgents(ctx context.Context) {
	b := &s.inbox
	b.deliveryWake.Stop()
	b.mu.Lock()
	now := time.Now()
	changed := inboxreconcile.CollectMapEntries(b.items, func(_ string, it *InboxItem) (*inboxWrite, bool) {
		w := b.releaseInboxAgent(it, HandlingFailed, i18n.T(b.userLang(), "assistant-inbox_agent.disabled"), now, true)
		return w, w != nil
	})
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
		a.deliveryFails, a.deliveryAfter, a.RecoveryAttempts, a.TurnRetries = 0, time.Time{}, 0, 0
	}
	b.settle(w)
	return w
}

// inboxAgentReleaseState identifies unfinished handling and queued work while the caller holds the inbox lock.
func inboxAgentReleaseState(it *InboxItem) (active, pending bool) {
	a, h := it.Agent, it.Handling
	active = it.open() && it.ExternalReview == nil && (h != nil && (h.State == HandlingLooking || h.State == HandlingAgent) ||
		h == nil && a != nil && (a.State == AgentQueued || a.State == AgentRunning))
	pending = a != nil && (len(a.Pending) > 0 || a.Wake || a.Back != "" || a.RetryAfter != nil || !a.DebounceUntil.IsZero() || a.DeferredAt != nil || a.WakeSlot)
	return active, pending
}

// startInboxAgents starts a processing conversation for the queued events that have none (newest first, while fewer
// than the configured number are looking): one the event's id finds (a start the manager restarted during) is taken
// back instead; one that comes after a lost conversation carries the recap and the chain.
func (s *Service) startInboxAgents(ctx context.Context, cfg InboxAgentConfig, only ...inboxMove) {
	b := &s.inbox
	linked := inboxreconcile.IndexSlicePtrs(s.activeTasks(ctx), func(t prompts.InboxTask) string { return t.ID }) // read before the inbox lock (todos and sessions)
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
	running := b.inboxRunning()
	var queued []*InboxItem
	var released []*inboxWrite
	for _, it := range b.items {
		if it == nil || it.Agent == nil {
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
	}
	b.sortQueued(queued)
	type job struct {
		it          *InboxItem
		agent       *InboxAgent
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
		it.timing.Released(it.Last)
		it.Agent.State, it.Agent.StartedAt, it.Agent.Attempts, it.Agent.RetryAfter, it.Agent.DebounceUntil = AgentRunning, &now, it.Agent.Attempts+1, nil, time.Time{}
		b.listMemo.forget(it.ID) // saved once the start returns: listed as running meanwhile (inbox_list_memo.go)
		turn := rand.Text()
		it.Agent.ProcessingTurn = turn
		jobs = append(jobs, job{it: it, agent: it.Agent, turn: turn, previousTurn: previousTurn, previousState: previousState,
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
		b.lockAfterClosure(j.it)
		if a := j.it.Agent; b.items[j.it.ID] == j.it && j.it.open() && a == j.agent && a.State == AgentRunning && a.SessionID == "" && a.ProcessingTurn == j.turn {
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
		turnDraftSeq, turnDraftSeqErr := s.approvalDurable().CurrentGlobalSeq(ctx)
		var timing *inboxreconcile.Timing
		ready, pending, visibilityExcluded := false, false, false
		var releaseWrite *inboxWrite
		b.lockAfterClosure(j.it)
		a := j.it.Agent
		current := b.items[j.it.ID] == j.it && j.it.open() && a == j.agent && a.State == AgentRunning && a.SessionID == "" && a.ProcessingTurn == j.turn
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
				timing = j.it.timing.Begin(j.it.Last, j.it.ArrivedOf, j.it.ArrivedAt, j.turn, j.it.SuggestSeq)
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
				a.turnDraftSeq, a.turnDraftSeqKnown, a.turnDraftSeqFor = turnDraftSeq, turnDraftSeqErr == nil, turn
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
				j.prompt = inboxreconcile.ProcessingPrompt(turn, promptAgent, inboxProcessingSource())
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
			richCtx = inboxAgentRichContext(ctx, s, j.styleTarget.ItemID, j.richSnap, inboxcontext.NewAgentSendsWithPolicy(s.ownerstyle().ConversationSends(ctx, j.styleTarget, j.richSnap.HistorySince(now), j.richSnap.DraftHistoryUntil(now))), kbc, owner, language, loc, now)
		}
		targets := s.inboxPromptHandoffTargets(ctx, j.todoID)
		linkedAgents := inboxreconcile.CollectMapped(j.chainAgents, func(ca inboxreconcile.ChainAgentTarget) (prompts.InboxLinkedAgent, bool) {
			return prompts.InboxLinkedAgent{Machine: ca.MachineID(), Session: ca.SessionID(), Title: ca.Title()}, !inboxSessionDeleted(ctx, s, ca.MachineID(), ca.SessionID())
		})
		suggested := s.inboxSuggestedTasks(ctx, j.it.ID, j.todoID, linked)
		if ctx.Err() != nil {
			restoreReservation(j)
			continue
		}
		cctx, cancel := context.WithTimeout(timing.Dispatch(ctx), inboxAgentStartWait)
		promptCfg := cfg
		promptCfg.ReadProfile = jobCfg.Agent.ReadProfile // the profile that actually governed this rebuilt prompt
		machineID, sessionID, reused, authChanged := tryReuseInboxChatSession(cctx, s, promptCfg, jobCfg, j.it, j.chatKey, j.contentVersion, j.turn, j.prevSugSeq, now,
			func(prevTitle string) string {
				return j.prompt(kbc, richCtx, allowKBContext, targets, linkedAgents, style, suggested, true, prevTitle)
			})
		var err error
		if authChanged {
			err = errInboxStartAuthorization
		} else if !reused && cctx.Err() != nil {
			err = cctx.Err()
		} else if !reused {
			machineID, sessionID, err = s.startInboxAgentAuthorized(cctx, promptCfg, j.it, j.prompt(kbc, richCtx, allowKBContext, targets, linkedAgents, style, suggested, false, ""), j.contentVersion, j.turn)
		}
		b.timings.Sent(cctx, timing, machineID, sessionID, reused, err)
		cancel()
		if errors.Is(err, errInboxStartAuthorization) {
			// No outward session was created. Return the reservation to queued without consuming its attempt budget.
			restoreReservation(j)
			continue
		}
		b.lockAfterClosure(j.it)
		a = j.it.Agent
		// A note that asks for work while the start was on its way queued the event again (tell, no conversation yet):
		// the conversation that started is that work, and the note goes into it (#5366).
		woken := a != nil && a.State == AgentQueued && a.Wake && a.SessionID == ""
		tellNow, lateClosed := false, false
		current = b.items[j.it.ID] == j.it && a == j.agent && a.ProcessingTurn == j.turn
		if current && j.it.open() && (a.State == AgentRunning || woken) && (a.SessionID == "" || (reused && a.SessionID == sessionID)) {
			if err != nil {
				// A note queued during the call must not reset an unknown start's backoff.
				a.Attempts = max(a.Attempts, j.previousAttempts+1)
				s.requeueAgentStart(ctx, a, err, time.Now().UTC(), j.it.open())
				if a.State == AgentFailed {
					b.failHandling(j.it, a.Error, time.Now())
				}
				s.logf("inbox: agent for %s: %v", j.it.ID, err)
			} else {
				a.State, a.MachineID, a.SessionID, a.ToneCard = AgentRunning, machineID, sessionID, style.Tone // its first message's card
				s.tonecards().Spoke(sessionID, style.Tone)
				a.deliveryFails, a.deliveryAfter, a.TurnRetries = 0, time.Time{}, 0
				// The first message carried the notes pending when it was made; those told since still go.
				a.Pending = inboxreconcile.KeepToldSince(a.Pending, a.told, j.carried)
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
		} else if !j.it.open() && b.items[j.it.ID] == j.it {
			lateClosed = err == nil && sessionID != "" && !reused
			if current && a.SessionID == "" && a.State == AgentRunning && a.told == j.carried && j.it.SuggestSeq == j.prevSugSeq {
				j.it.retireTurn(false)
			}
		} else {
			b.mu.Unlock()
			continue
		}
		b.mu.Unlock()
		// No rollback here: the start had its effect on a machine (a live conversation, or a refused start counted in
		// the attempts). Undone, the next pass would start a second conversation with a fresh attempt budget, and the
		// live one's suggestion would find no event. The row catches up at the item's next save.
		if failed := s.saveInbox(ctx, []*InboxItem{j.it}); failed[j.it.ID] {
			s.logf("inbox: agent for %s: its start could not be saved; the live state stays until the next save", j.it.ID)
		}
		if lateClosed {
			go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{inboxautoagent.NewHardBrakeTarget(j.it.ID, "closed", machineID, sessionID, "", "")})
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

func (b *inboxBook) lockAfterClosure(it *InboxItem) {
	b.mu.Lock()
	// A failed filing or merge still owns the conversation. Wait without the book lock.
	for b.items[it.ID] == it {
		done := b.closing.Decision(it)
		if done == nil {
			break
		}
		b.mu.Unlock()
		<-done
		b.mu.Lock()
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
	turn := cmp.Or(it.Agent, &InboxAgent{}).ProcessingTurn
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
	startCtx, attempt := s.models().BeginInboxStart(ctx, machine)
	sess, err := s.Start(startCtx, StartParams{Text: prompt, Purpose: models.PurposeAgent, MachineID: machine, Untitled: true, Origin: OriginInbox, OriginRef: it.ID})
	if err != nil {
		s.models().FinishInboxStartFailure(context.WithoutCancel(ctx), machine, it.ID+":"+turn, attempt, definiteStartError(err), err, time.Now().UTC())
		return machine, "", err
	}
	// "MMDD | Inbox | the item's title" from the start, not its prompt's first line (#3264).
	b.mu.Lock()
	title := it.Title
	b.mu.Unlock()
	s.titleFixed(sess.MachineID, sess.SessionID, time.Now(), titleInbox, title)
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
					elig := !o.open() && b.closing.Decision(o) == nil && o.DoneAt != nil && o.Agent.SessionID != "" && o.Agent.State != AgentFailed &&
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
			if s.originsLocked(ctx) && s.origins.m[sid] != nil {
				originKnown, originIsInbox = true, s.origins.m[sid].Origin == OriginInbox
			}
			s.origins.mu.Unlock()
			if unsendable := inboxreconcile.SessionUnsendable(sess) || inboxSessionDeleted(ctx, s, m, sid) || slices.Contains(v.Leaders, sid); !inboxautoagent.IsHealthyReusableTwinSession(sess, found, reachable, unsendable, OriginInbox, v.Main, v.BackgroundSupervisor, s.queuedFor(sid), originKnown, originIsInbox) {
				return false
			}
			compat, err := s.models().InboxSessionEngineCompatible(ctx, m, sess)
			return err == nil && compat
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
			prev.Agent.MachineID, prev.Agent.SessionID, prev.Agent.ProcessingTurn, prev.Agent.Pending, prev.Agent.Wake, prev.Agent.TurnRetries = "", "", "", nil, false, 0
			it.Agent.MachineID, it.Agent.SessionID, it.Agent.TurnRetries = cand.MachineID(), cand.SessionID(), 0
			b.listMemo.forget(prev.ID)
			b.listMemo.forget(it.ID)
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
		func(m, sid, prevTitle string) error {
			cross, err := sendInboxSession(ctx, s, m, sid, buildPrompt(prevTitle), true)
			if cross {
				return errInboxCrossEngine
			}
			return err
		},
		func(_, sid string) bool {
			b.mu.Lock()
			defer b.mu.Unlock()
			if it.SuggestSeq != prevSugSeq || !it.open() {
				return true
			}
			if it.Agent != nil && it.Agent.SessionID == sid && it.Agent.ProcessingTurn == turn {
				it.Agent.MachineID, it.Agent.SessionID = "", ""
				it.Agent.Lost = append(it.Agent.Lost, sid)
				b.listMemo.forget(it.ID)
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
		if it == nil || !it.open() || it.Agent == nil {
			continue
		}
		a, h := it.Agent, it.Handling
		if a.savingRetry || now.Before(a.DebounceUntil) {
			continue
		}
		inspect, requeue := inboxreconcile.ClassifyTurn(a.DeferredAt != nil, h != nil && h.State == HandlingAgent,
			a.DeferredAt != nil && inboxDeferredAgentStop(it), a.SessionID != "", a.State == AgentRunning,
			h != nil && h.State == HandlingLooking, h != nil && h.State == HandlingAgent && a.hasRetryNote(), a.StartedAt, now.Add(-inboxAgentStartWait-time.Minute))
		if inspect {
			running = append(running, it)
		}
		if requeue {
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
		reason, returnToWaiting, detachGone, retryTurn, checkIdle := "", false, false, false, false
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
					if it.open() && it.Agent != nil && it.Agent.ProcessingTurn == a.ProcessingTurn && sameTime(it.Agent.StartedAt, a.StartedAt) &&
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
			action := inboxreconcile.EvaluateLookingSweep(a.Wake, hasReadyPending, sess, found, reachable)
			if action == inboxreconcile.SweepSessionGone() {
				detachGone = true
			} else if key := inboxreconcile.SweepFailureReasonKey(action, sess); key != "" {
				if action == inboxreconcile.SweepRetryTurn() || action == inboxreconcile.SweepTurnFailed() {
					s.models().RecordInboxSessionUpstreamFailure(ctx, a.MachineID, sess, now)
				}
				reason, returnToWaiting, retryTurn, checkIdle = i18n.T(s.lang(ctx), key), a.Back == HandlingWaiting, action == inboxreconcile.SweepRetryTurn(), true
			}
		}
		if reason == "" && !detachGone {
			continue
		}
		b.mu.Lock()
		// A wake queued during the session read can keep the same session and handling state; only settle the turn we read.
		if b.items[it.ID] == it && it.open() && it.Agent != nil && !it.Agent.savingRetry &&
			it.Agent.MachineID == a.MachineID && it.Agent.SessionID == a.SessionID && it.Agent.ProcessingTurn == a.ProcessingTurn &&
			(it.Handling == nil || it.Handling.State == state) &&
			a.Back == it.Agent.Back && sameTime(a.StartedAt, it.Agent.StartedAt) && !inboxDeferredAgentStop(it) &&
			(!checkIdle || (!it.Agent.Wake && !it.Agent.hasReadyPending())) {
			w := beginWrite(it)
			if detachGone {
				b.detachLost(it, a.SessionID, true, false, now)
			} else if next, retryAt, ok := inboxreconcile.TurnRetryDecision(it.Agent.TurnRetries, now); retryTurn && ok {
				it.Agent.TurnRetries, it.Agent.deliveryFails, it.Agent.deliveryAfter = next, 0, time.Time{}
				b.tell(it, inboxNote{Name: prompts.NoteContinue}, true, now)
				if retryAt != nil {
					it.Agent.deliveryAfter = *retryAt
				}
			} else if it.Suggestion != nil { // new messages left its suggestion standing: it still holds
				it.Agent.TurnRetries = 0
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
		a.Chain = inboxreconcile.CollectMapped(it.Chain, func(e InboxChainEntry) (string, bool) { return chainLine(e, loc), true })
	}
	a.Notes = inboxreconcile.CollectFiltered(it.Agent.Pending,
		func(n inboxNote) bool { return !n.Deferred && n.Name != prompts.NoteNewMessages },
		func(n inboxNote) string { return renderNoteIn(n, owner, language) })
	b.agentSourceRefLocked(it, larkDefault).ApplyToInboxAgent(&a)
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
	return inboxreconcile.AnyInMap(b.items, func(it *InboxItem) bool {
		return it != nil && it.open() && it.Agent != nil && it.Agent.State == AgentRunning && it.Agent.SessionID == ""
	})
}

// itemAgentStarting: item id's own agent is being started and does not know its conversation yet. Callers hold b.mu.
func (b *inboxBook) itemAgentStarting(id string) bool {
	it := b.items[id]
	return it != nil && it.open() && it.Agent != nil && it.Agent.State == AgentRunning && it.Agent.SessionID == ""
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
			return inboxreconcile.SuggestedInboxTask(t.ID, t.Title, t.DoneAt != nil), true
		}
		return prompts.InboxTask{}, false
	})
}

func (s *Service) inboxRetryRoutes() {
	s.handle("POST /api/v1/inbox/{id}/retry", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) && r.Header.Get(RoleHeader) != roleExtension {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		if !inboxItemUp(s, w, r) {
			return
		}
		it, status, code, err := s.retryInboxHandling(r.Context(), r.PathValue("id"))
		if status == http.StatusConflict {
			body := apierr.LocalizedBody(status, code, err, i18n.OfWriter(w))
			body["item"] = it
			apierr.WriteBody(w, status, body)
		} else if err != nil {
			apierr.Write(w, status, err)
		} else {
			apierr.WriteJSON(w, it)
		}
	})
}

// retryInboxHandling takes an open failed item once and saves its recovery before scheduling any work.
func (s *Service) retryInboxHandling(ctx context.Context, id string) (InboxItem, int, string, error) {
	inboxCfg := s.inboxConfig(ctx)
	cfg := inboxCfg.Agent
	policy := compileReplyPolicy(inboxCfg.ReplyPolicy)
	b := &s.inbox
	b.mu.Lock()
	it := b.items[id]
	if it == nil {
		b.mu.Unlock()
		return InboxItem{}, http.StatusNotFound, "", errNoInboxItem
	}
	failed := it.Handling != nil && it.Handling.State == HandlingFailed ||
		it.Handling == nil && it.Agent != nil && it.Agent.State == AgentFailed
	if !it.open() || !failed || currentSuggestion(it) != nil || (it.Agent != nil && it.Agent.savingRetry) {
		out := it.listed()
		b.mu.Unlock()
		return out, http.StatusConflict, "inbox_retry_stale", i18n.ErrEnglish("inbox-errors.retry_stale")
	}
	if !cfg.Enabled || b.policyTwin(it) == TwinNever {
		key := "assistant-inbox_agent.disabled"
		if cfg.Enabled {
			key = "assistant-inbox_agent.never"
		}
		out := it.listed()
		b.mu.Unlock()
		return out, http.StatusConflict, "inbox_retry_disabled", i18n.ErrEnglish(key)
	}
	if policy.enabled && !replyPolicyAllowsQueueLocked(it, policy) {
		out := it.listed()
		b.mu.Unlock()
		return out, http.StatusConflict, assistantwire.CodeInboxReplyPolicyBlocked, errReplyPolicyBlocked
	}

	w := beginWrite(it)
	now := time.Now().UTC()
	a := &InboxAgent{Task: it.Summary, Reason: it.Reason}
	if it.Agent != nil {
		*a = *it.Agent
		a.Pending = slices.Clone(a.Pending)
		// The explicit retry schedules delivery of every retained note, including held source notices.
		for i := range a.Pending {
			a.Pending[i].Deferred = false
		}
	}
	reason := a.Error
	if h := it.Handling; h != nil {
		reason = h.Error
		if a.SessionID == "" {
			a.MachineID, a.SessionID = h.MachineID, h.SessionID
		}
	}
	// The superseded turn cannot write suggestions or finish an in-flight delivery against the new attempt.
	a.ProcessingTurn = rand.Text()
	a.Back, a.Wake, a.DeferredAt, a.WakeSlot = "", false, nil, false
	a.Attempts, a.RetryAfter, a.DebounceUntil, a.StartedAt, a.DraftedAt, a.RecoveryAttempts, a.TurnRetries = 0, nil, time.Time{}, &now, nil, 0, 0
	a.Lost = inboxreconcile.TrimLostSessions(a.Lost)
	a.deliveryFails, a.deliveryAfter, a.savingRetry = 0, time.Time{}, true
	it.Agent = a
	// Of advances when escalation queues source messages. The pending notes above already carry those messages.
	if a.SessionID != "" && a.Of != it.Last && it.Context != "" {
		b.tell(it, inboxNote{Name: prompts.NoteNewMessages, Context: it.Context}, false, now)
	}
	a.Of = it.Last
	resetInboxFollowChecks(it)
	b.chainAdd(it, InboxChainEntry{Kind: ChainInstructed, At: now, Via: ViaUser,
		Text: i18n.T(b.userLang(), "assistant-inbox_chain.retry_requested"), Detail: reason})
	b.tell(it, inboxNote{Name: prompts.NoteInstructed, Retry: true,
		Text: i18n.T(b.userLang(), "assistant-inbox_agent.retry_instruction", i18n.Args{"reason": reason})}, false, now)
	if inboxLatestAgentLink(it) != nil {
		// Sweep checks the linked Agent first. Its stop report will release the held retry note.
		a.State = AgentRunning
		b.setHandling(it, HandlingAgent, "", now)
	} else {
		b.wakeInboxRetry(it, now)
	}
	b.settle(w)
	b.mu.Unlock()

	failedWrites := s.saveWrites(ctx, []*inboxWrite{w}, "its handling retry")
	b.mu.Lock()
	a.savingRetry = false
	out := it.listed()
	b.mu.Unlock()
	if failedWrites[id] {
		return InboxItem{}, http.StatusServiceUnavailable, "", errInboxNotPersisted
	}
	s.handInbox(ctx)
	return out, http.StatusOK, "", nil
}

// wakeInboxRetry resumes processing after the linked Agent stopped or was found missing. The caller holds inbox.mu.
func (b *inboxBook) wakeInboxRetry(it *InboxItem, now time.Time) {
	b.wakeInboxConversation(it, now)
	it.Agent.Back = ""
	b.setHandling(it, HandlingLooking, "", now)
}

// An Agent linked by an item's agent chain entry reports each settled stop back to that item. The chain entry's At
// keeps the display order; its TurnAt is the node's activity time, the only clock the once-per-stop check compares.
// That makes the check survive a manager restart without mixing the hub's and the node's clocks.

// inboxAgentTurnSettled is called after a turn stayed still. Look up the session again: more input or background work
// may have arrived during the settle window. Failed turns count as stopped, as they do in spawnedTurnSettled.
func (s *Service) inboxAgentTurnSettled(ctx context.Context, machine, sid string) {
	if s.inboxReady(ctx) != nil || !s.inboxHasAgentLink(machine, sid) {
		return
	}
	sess, ok := s.decoratedSession(machine, sid)
	if !ok {
		sess, ok = s.session(ctx, machine, sid)
	}
	if !ok {
		return
	}
	sess.MachineID = machine
	s.recordInboxAgentStops(ctx, sess)
}

// inboxHasAgentLink: an open item links this session as an Agent. The item lookup comes before the node call so every
// unrelated turn does not cost one. Callers have checked inboxReady.
func (s *Service) inboxHasAgentLink(machine, sid string) bool {
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.open() && inboxItemLinksAgent(it, machine, sid) {
			return true
		}
	}
	return false
}

// inboxAgentStopState is the same settled check as spawnedTurnSettled, plus the node's own queued input and any wait
// for the user (blocked, needs_you or a pending interaction). A failure is a stop even with queued or background work.
func (s *Service) inboxAgentStopState(sess proto.Session) (settled, failed bool, detail string) {
	turnError, _ := latestTurnError(sess)
	return inboxreconcile.AgentStopState(sess, turnError, s.queuedFor(sess.SessionID), backgroundRunning(sess))
}

// recordInboxAgentStops records sess's current stop once on every open item that links it. Each item has its own
// marker and notification: two matters may deliberately share an Agent. A save that is undone does not wake anyone.
// False means it stopped being settled, or a write was undone; sweep must wait for the next pass rather than turn an
// unrecorded stop into a timeout. Task supervision notices are independent and never replace the Inbox wake.
func (s *Service) recordInboxAgentStops(ctx context.Context, sess proto.Session) bool {
	settled, failed, detail := s.inboxAgentStopState(sess)
	if !settled {
		return false
	}
	if key := inboxreconcile.SessionUpstreamFailureReasonKey(sess); failed && key != "" {
		detail = i18n.T(s.lang(ctx), key)
	}
	agentCfg := s.inboxConfig(ctx).Agent
	b := &s.inbox
	now := time.Now().UTC()
	var writes []*inboxWrite
	fresh := map[*InboxItem]bool{}
	deliver := map[*inboxWrite]bool{}
	var autoNotifies map[*inboxWrite]assistantwire.Notification
	b.mu.Lock()
	for _, it := range b.items {
		linked, duplicate := inboxAgentStopDuplicate(it, sess)
		a := it.Agent
		if !it.open() || !linked || a != nil && a.savingRetry {
			continue
		}
		latest := inboxLatestAgentLink(it)
		current := latest != nil && latest.MachineID == sess.MachineID && latest.SessionID == sess.SessionID
		retry := agentCfg.Enabled && current && a != nil && a.hasRetryNote() && it.Handling != nil && it.Handling.State == HandlingAgent
		if duplicate && !retry {
			continue
		}
		w := beginWrite(it)
		reuseSlot := inboxConversationRunning(it)
		if !duplicate {
			turnAt := sess.UpdatedAt.UTC()
			key := "assistant-inbox_chain.agent_stopped"
			if failed {
				key += "_failed"
			}
			b.chainAdd(it, InboxChainEntry{Kind: ChainAgentStopped, At: inboxAgentStopDisplayTime(it, sess, now), TurnAt: &turnAt,
				Text: i18n.T(b.userLang(), key), Detail: detail, Via: ViaAgent,
				Link: &InboxChainLink{Type: LinkSession, MachineID: sess.MachineID, SessionID: sess.SessionID}})
		}
		note := inboxNote{Name: prompts.NoteAgentStopped, Text: detail, Failed: failed,
			Machine: sess.MachineID, Session: sess.SessionID}
		if retry {
			b.tell(it, note, false, now)
			b.wakeInboxRetry(it, now)
			deliver[w] = true
		} else if agentCfg.Enabled && a != nil && a.SessionID != "" && !(current && it.Handling != nil && it.Handling.State == HandlingFailed) {
			if current {
				// A stopped current Agent is never a state to restore; an earlier waiting restoration point stays intact.
				// HandlingAgent or waiting remains visible until admission, so a held stop consumes no looking slot.
				if a.Back == HandlingAgent {
					a.Back = ""
				}
				b.queueInboxWake(it, note, reuseSlot, now)
				fresh[it] = a.DeferredAt != nil
			} else {
				// An older Agent's result is informational only and neither flushes a held wake nor reserves capacity.
				b.tell(it, note, false, now)
			}
			deliver[w] = true
		}
		if a != nil && a.AutoAgentNotify != nil && inboxautoagent.MatchesStoppedAgent(a.AutoAgentNotify.MachineID, a.AutoAgentNotify.SessionID, sess.MachineID, sess.SessionID, current) {
			if failed {
				if autoNotifies == nil {
					autoNotifies = map[*inboxWrite]assistantwire.Notification{}
				}
				autoNotifies[w] = inboxautoagent.BuildFailedNotification(b.userLang(), it.ID, it.Title, detail,
					cmp.Or(a.MachineID, sess.MachineID), cmp.Or(a.SessionID, sess.SessionID), a.AutoAgentNotify.TriggerVersion)
				a.AutoAgentNotify = nil
			} else if deliver[w] {
				a.AutoAgentNotify.AgentStopped, a.AutoAgentNotify.AgentFailed = true, false
			} else {
				if autoNotifies == nil {
					autoNotifies = map[*inboxWrite]assistantwire.Notification{}
				}
				autoNotifies[w] = inboxautoagent.BuildReadyNotification(b.userLang(), it.ID, it.Title, detail, "",
					cmp.Or(a.MachineID, sess.MachineID), cmp.Or(a.SessionID, sess.SessionID), a.AutoAgentNotify.TriggerVersion)
				a.AutoAgentNotify = nil
			}
		}
		writes = append(writes, w)
	}
	b.admitFreshInboxWakes(agentCfg, now, fresh)
	for _, w := range writes {
		b.settle(w)
	}
	b.mu.Unlock()

	s.saveWrites(ctx, writes, "an Agent's stop")
	saved := true
	for _, w := range writes {
		if w.undone {
			saved = false
			continue
		}
		if deliver[w] {
			s.tellSoon(ctx, w.it)
		}
		if n, ok := autoNotifies[w]; ok {
			sendInboxAutoAgentNotification(ctx, s, n)
		}
	}
	return saved
}

// inboxItemLinksAgent: an agent entry, not merely a handling or agent_stopped entry, links machine/session.
func inboxItemLinksAgent(it *InboxItem, machine, sid string) bool {
	return slices.ContainsFunc(it.Chain, func(e InboxChainEntry) bool { return e.Kind == ChainAgent && inboxChainSession(e, machine, sid) })
}

// inboxAgentStopDuplicate reads the item's persisted stop marker. A newer agent link for the same session starts a new
// assignment. Otherwise the stop is new only when the node's activity time moved past the last recorded TurnAt.
func inboxAgentStopDuplicate(it *InboxItem, sess proto.Session) (linked, duplicate bool) {
	return inboxreconcile.AgentStopDuplicate(it.Chain,
		func(e InboxChainEntry) bool { return inboxChainSession(e, sess.MachineID, sess.SessionID) },
		func(e InboxChainEntry) (*time.Time, bool) { return e.TurnAt, e.Kind == ChainAgent },
		func(e InboxChainEntry) (*time.Time, bool) { return e.TurnAt, e.Kind == ChainAgentStopped },
		sess.UpdatedAt)
}

func inboxChainSession(e InboxChainEntry, machine, sid string) bool {
	return e.Link != nil && e.Link.Type == LinkSession && e.Link.MachineID == machine && e.Link.SessionID == sid
}

// inboxAgentStopDisplayTime keeps chain timestamps nondecreasing, including across a slow node's clock. This is only
// display bookkeeping; deduplication never compares sess.UpdatedAt with this hub-side time.
func inboxAgentStopDisplayTime(it *InboxItem, sess proto.Session, now time.Time) time.Time {
	var last time.Time
	if n := len(it.Chain); n > 0 {
		last = it.Chain[n-1].At
	}
	return inboxreconcile.AgentStopDisplayTime(sess.UpdatedAt, last, now)
}

// inboxSessionDeleted reports whether (machine, sid) is recorded deleted in Persona's deletion ledger.
func inboxSessionDeleted(ctx context.Context, s *Service, machine, sid string) bool {
	if sid == "" {
		return false
	}
	if machine == "" {
		if st, ok := s.store().(durableConversationDeletions); ok {
			deleted, err := st.ConversationDeletedID(ctx, sid)
			return err == nil && deleted
		}
		rows, err := s.deletedConversationsSnapshot(ctx)
		return err == nil && inboxreconcile.MapKeySet(rows, func(r deletedConversation) string { return r.ID })[sid]
	}
	_, deleted, err := s.deletedConversation(ctx, machine, sid)
	return err == nil && deleted
}

// inboxAgentSession separates an unreachable/unlisted node or unconfirmed cache miss from a reachable
// node authoritatively confirming the session is gone or deleted.
func (s *Service) inboxAgentSession(ctx context.Context, machine, sid string) (sess proto.Session, found, reachable bool) {
	if inboxSessionDeleted(ctx, s, machine, sid) {
		return proto.Session{}, false, true
	}
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, machine, DeviceSessionGet, map[string]any{"session_id": sid}, &res); err != nil {
		return proto.Session{}, false, inboxreconcile.SessionSendGone(err)
	}
	if !res.OK {
		if s.logicalHistory().PhysicalDevices() == nil {
			return proto.Session{}, false, true
		}
		if !s.currentConnectionListed(machine) {
			return proto.Session{}, false, false
		}
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		infoErr := s.call(cctx, machine, "session.info", map[string]any{"session_id": sid}, nil)
		cancel()
		return proto.Session{}, false, inboxreconcile.SessionInfoConfirmedMissing(infoErr)
	}
	if res.Session.IsDeleted() {
		return proto.Session{}, false, true
	}
	res.Session.MachineID = machine
	return res.Session, true, true
}

// inboxLatestAgentLink is the sub-session HandlingAgent currently waits on.
func inboxLatestAgentLink(it *InboxItem) *InboxChainLink {
	e, ok := inboxreconcile.LatestMatching(it.Chain, func(e InboxChainEntry) bool {
		return e.Kind == ChainAgent && e.Link != nil && e.Link.Type == LinkSession && e.Link.MachineID != "" && e.Link.SessionID != ""
	})
	if !ok {
		return nil
	}
	link := *e.Link
	return &link
}
