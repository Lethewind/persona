package assistant

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// #18675: a supervised coding task can end a mid-task turn with the runtime's whole-reply "No response requested."
// sentinel (a known stand-in emitted after an interrupted tool call or an OOM cascade) while its done_when criteria
// are still unmet. Without this recovery the deterministic judgment classifies the turn as not-done and the generic
// unsure path raises sigUnjudged, after which the task sits idle until a human sends a follow-up.
//
// The recovery is deliberately narrow and model-free:
//   - the sentinel is classified in taskDoneWithoutModel (done.go) via transcript.ReplyPlaceholder, and only when the
//     feature switch is on (so turning it off restores the legacy model-judged sigUnjudged path);
//   - a durable per-task episode budget (settings KV, no migration) allows at most sentinelRecoveryMaxNudgesDefault
//     automatic resume nudges;
//   - the supervision watch loads the budget document once per tick and only touches tasks that have an episode, so
//     the hot 30s path issues no per-task settings read;
//   - each nudge is sent through the supervised-task native send path (sendToTask, which resumes a stopped agent);
//   - when the budget is exhausted by another sentinel/abnormal stop, the existing user-level sigInterrupted signal
//     tells the owner with a sanitized cause (no new signal kind, so the shared routing/digest contracts are untouched).
//
// All read-modify-write of the shared budget document is serialized by superviseBook.sentinelMu and reloaded inside the
// critical section, so the judgment goroutine and the watch loop cannot lose another task's episode via a blind
// full-document overwrite. The episode is reset when the task reaches review/done/closed or a newer non-sentinel turn
// supersedes the armed one.

const sentinelRecoveryKey = "assistant.sentinel_recovery"

const (
	sentinelRecoveryMaxNudgesDefault = 2
	// sentinelRecoveryGapDefault is the minimum spacing between automatic nudges. Tests override the package var.
	sentinelRecoveryGapDefault = 60 * time.Second
	// sentinelNotReadyMostDefault bounds consecutive sweeps where the armed target cannot be read or has not
	// settled (machine offline / session-list failure / a busy sibling). At the 30s supervise tick this is about
	// two minutes; the bound mirrors placeholderSendFailMost so an unreachable worker still wakes the owner once
	// instead of waiting silently through the whole outage (#19627 ARK R8 P2, inline 4813565442).
	sentinelNotReadyMostDefault = 4
	// sentinelRecoveryPromptMarker tags the hub's automatic resume instruction so logs and tests can identify it.
	sentinelRecoveryPromptMarker = "[sentinel-recovery]"
)

// sentinelRecoveryGap is the mutable spacing used by the planner (overridable in tests).
var sentinelRecoveryGap = sentinelRecoveryGapDefault

// sentinelNotReadyMost is the mutable consecutive-not-ready sweep bound (overridable in tests).
var sentinelNotReadyMost = sentinelNotReadyMostDefault

// sentinelEpisode is one recovery episode for a task, keyed by task id in the settings document.
type sentinelEpisode struct {
	// EpisodeKey identifies the originating sentinel stretch; a new episode starts after a reset.
	EpisodeKey string `json:"episode_key"`
	// WorkKey is the judged turn's work timestamp (the sig key).
	WorkKey string `json:"work_key,omitempty"`
	// Attempts is the number of resume nudges already sent (0..max).
	Attempts int `json:"attempts"`
	// Pending is set when a sentinel classification awaits the next watch tick to send a nudge.
	Pending bool `json:"pending,omitempty"`
	// Escalated is set once the exhaustion signal has been emitted durably.
	Escalated bool `json:"escalated,omitempty"`
	// LastAt is when the last nudge was sent.
	LastAt time.Time `json:"last_at,omitempty"`
	// LastMsgID is the stable client message id of the last nudge (idempotency/debug).
	LastMsgID string `json:"last_msg_id,omitempty"`
	// NotReady is the number of consecutive planner sweeps on which the armed target could not be read or had not
	// settled (offline machine, session-list error, busy/unsettled agents). Unlike Attempts it advances without a
	// delivery; reaching sentinelNotReadyMost converges to the same one-time sigInterrupted escalation so an
	// unreachable worker does not strand the task silently after the ordinary stop signal was suppressed
	// (#19627 ARK R8 P2). Any sweep that reaches the nudge dispatch path resets it to zero.
	NotReady int `json:"not_ready,omitempty"`
	// ReopenedAt is the task's ReopenedAt generation captured when the episode was armed (RFC3339Nano, "" when
	// nil). If the task is closed and later reopened, ReopenedAt changes and the stale episode is discarded instead
	// of nudging the reopened stretch without a new sentinel (#19627 review round 3 P2).
	ReopenedAt string `json:"reopened_at,omitempty"`
}

type sentinelRecoveryDoc map[string]sentinelEpisode

// sentinelRecoveryMaxNudges is the package-level cap used by tests and the settings accessor.
var sentinelRecoveryMaxNudges = sentinelRecoveryMaxNudgesDefault

// sentinelRecoveryEnabled reports whether the bounded recovery is on. The setting is unset means on (like the
// transient retry switch); an explicit false disables the deterministic classification and the planner, restoring the
// historical model-judged sigUnjudged behavior.
func (s *Service) sentinelRecoveryEnabled(ctx context.Context) bool {
	cfg := s.settings(ctx)
	return cfg.SentinelRecovery == nil || *cfg.SentinelRecovery
}

func sentinelRecoveryCap(cfg Settings) int {
	if cfg.SentinelRecoveryMaxNudges != nil {
		n := *cfg.SentinelRecoveryMaxNudges
		if n < 1 {
			return 1
		}
		if n > 3 {
			return 3
		}
		return n
	}
	return sentinelRecoveryMaxNudges
}

// loadSentinelRecovery reads the budget document. A missing/unreadable document is an empty map (recovery is best
// effort; a read failure must not block supervision).
func (s *Service) loadSentinelRecovery(ctx context.Context) sentinelRecoveryDoc {
	if st := s.store(); st != nil {
		doc := sentinelRecoveryDoc{}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := st.Setting(cctx, sentinelRecoveryKey, &doc); err != nil {
			s.logf("sentinel recovery: load budget: %v", err)
		}
		if doc == nil {
			doc = sentinelRecoveryDoc{}
		}
		return doc
	}
	// Storeless build (no settings store, e.g. a memory-only hub): keep the budget in process memory, the same
	// fallback failedBatches and the stalls-handled ledger use. The map is published through an atomic pointer and
	// treated as immutable after publication: this read copies it without sentinelMu, so a sweep read cannot race an
	// off-loop nudge worker's settlement write under -race (#19627 ARK R10 P2, inline 4813936924). RMW still goes
	// through mutateSentinelDoc's sentinelMu; the mutator edits the freshly loaded copy and save publishes it.
	// Without this fallback, noteSentinelTurn would mark the turn owned (suppressing the legacy stop signal) while
	// every save was a no-op and the planner never saw the episode — a silent stall worse than the legacy signal
	// (#19627 ARK R9 P2, inline 4813780357).
	b := &s.supervise
	if p := b.sentinelMem.Load(); p != nil {
		doc := make(sentinelRecoveryDoc, len(*p))
		for id, ep := range *p {
			doc[id] = ep
		}
		return doc
	}
	return sentinelRecoveryDoc{}
}

// saveSentinelRecovery writes the whole document. Callers that need read-modify-write atomicity use
// mutateSentinelDoc instead.
func (s *Service) saveSentinelRecovery(ctx context.Context, doc sentinelRecoveryDoc) {
	if st := s.store(); st != nil {
		s.tasks.turns.judging.LogErr(s.tasks.turns.judging.DetachPut(ctx, 5*time.Second, st, sentinelRecoveryKey, doc), s.logf, "sentinel recovery: save budget: %v")
		return
	}
	// Storeless fallback: publish the document through the atomic pointer. Production writes reach here only
	// through mutateSentinelDoc (sentinelMu held); the published map is never mutated in place (load copies it),
	// so concurrent lock-free reads are safe. Direct test saves are single-goroutine.
	docCopy := doc
	s.supervise.sentinelMem.Store(&docCopy)
}

// mutateSentinelDoc serializes a read-modify-write of the shared budget document across the judgment goroutine and the
// supervision watch loop. The mutator receives a freshly loaded document and returns whether it changed; the write is
// the blind PutSetting fallback (the process-local mutex makes in-process RMW atomic, matching the
// supervision_stalls_handled precedent).
func (s *Service) mutateSentinelDoc(ctx context.Context, mutate func(doc sentinelRecoveryDoc) bool) {
	b := &s.supervise
	b.sentinelMu.Lock()
	defer b.sentinelMu.Unlock()
	doc := s.loadSentinelRecovery(ctx)
	if !mutate(doc) {
		return
	}
	s.saveSentinelRecovery(ctx, doc)
}

// noteSentinelTurn is called from superviseJudged when the gated deterministic classifier flagged a sentinel final
// reply. It records/advances the episode budget but performs no RPC under the judgment lock: the watch planner sends
// nudges. Returns true when the caller should suppress the generic stop signal (the recovery owns this turn).
func (s *Service) noteSentinelTurn(ctx context.Context, t Todo, work time.Time) bool {
	if !s.sentinelRecoveryEnabled(ctx) || t.DoneAt != nil || t.Supervision == nil {
		return false
	}
	state := t.Supervision.state(t)
	// reviewClosing (timeout_closing) is a held/authoritative state exactly like reviewTimedOut: closeStalledTask
	// has just stopped the terminal agent with stop_cause=timeout, and autoDoneSkip treats both as held from the
	// judge. An armed episode must not auto-resume that deliberately stopped agent (#19627 ARK R11 P2).
	if state == reviewPending || state == reviewNeedsUser || state == reviewParked || state == reviewUserCheck || state == reviewTimedOut || state == reviewClosing {
		return false
	}
	workKey := work.UTC().Format(time.RFC3339Nano)
	reopenedGen := ""
	if t.ReopenedAt != nil {
		reopenedGen = t.ReopenedAt.UTC().Format(time.RFC3339Nano)
	}
	owned := false
	s.mutateSentinelDoc(ctx, func(doc sentinelRecoveryDoc) bool {
		id := t.ID
		ep := doc[id]
		// A sentinel on a new stretch after the previous episode was escalated starts a fresh episode.
		if ep.Escalated && ep.EpisodeKey != workKey {
			ep = sentinelEpisode{}
		}
		if ep.EpisodeKey == "" {
			ep.EpisodeKey = workKey
		}
		ep.WorkKey = workKey
		ep.ReopenedAt = reopenedGen
		ep.Pending = true
		doc[id] = ep
		owned = true
		return true
	})
	return owned
}

// clearSentinelRecovery drops the episode for a task once it reaches a terminal/review state or closes.
func (s *Service) clearSentinelRecovery(ctx context.Context, todoID string) {
	s.mutateSentinelDoc(ctx, func(doc sentinelRecoveryDoc) bool {
		if _, ok := doc[todoID]; !ok {
			return false
		}
		delete(doc, todoID)
		return true
	})
}

// pruneSentinelRecovery removes episodes for tasks that are no longer open (completed, cancelled or deleted). The
// supervision watch skips finished tasks before the per-task planner runs, so without this sweep-level prune the
// shared settings document would accumulate one object per task that ever hit the sentinel for the hub's lifetime
// (#19627 review round 4 P2). It follows the same openIDs convention as pruneHandledStalls.
func (s *Service) pruneSentinelRecovery(ctx context.Context, openIDs map[string]bool) {
	if openIDs == nil {
		return
	}
	s.mutateSentinelDoc(ctx, func(doc sentinelRecoveryDoc) bool {
		changed := false
		for id := range doc {
			if !openIDs[id] {
				delete(doc, id)
				changed = true
			}
		}
		return changed
	})
}

// maybeSentinelRecovery is the test/direct entry: it loads the document itself and delegates to the doc-driven planner.
// The production watch loads the document once per tick and calls maybeSentinelRecoveryDoc.
func (s *Service) maybeSentinelRecovery(ctx context.Context, t Todo, agents []proto.Session, lists machineSessions, now time.Time) {
	s.maybeSentinelRecoveryDoc(ctx, t, agents, lists, now, s.loadSentinelRecovery(ctx))
}

// maybeSentinelRecoveryDoc is the watch-driven planner for one task using the sweep's preloaded budget document. It
// either sends the next bounded resume nudge or, at the cap, emits the one-time interrupted escalation.
func (s *Service) maybeSentinelRecoveryDoc(ctx context.Context, t Todo, agents []proto.Session, lists machineSessions, now time.Time, doc sentinelRecoveryDoc) {
	if ctx.Err() != nil || t.DoneAt != nil || t.Supervision == nil {
		return
	}
	if !s.sentinelRecoveryEnabled(ctx) {
		return
	}
	state := t.Supervision.state(t)
	// reviewClosing is the timeout-closing state where closeStalledTask deliberately stopped the agent with
	// StopTimeout; hold/clear the armed episode here exactly like reviewTimedOut so the sentinel path cannot
	// restart that agent (#19627 ARK R11 P2, inline 4814060758).
	if state == reviewPending || state == reviewNeedsUser || state == reviewParked || state == reviewUserCheck || state == reviewTimedOut || state == reviewClosing {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	if t.Supervision.State == reviewAccepted || t.Supervision.State == reviewCancelled {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	// Shutdown drain has begun: do not dispatch new deliveries or touch the WaitGroup after drainInflight starts
	// waiting on sentinelWg, which could panic "Add called concurrently with Wait" (#19627 ARK R11 P3).
	if s.stopping.Load() {
		return
	}
	ep, ok := doc[t.ID]
	if !ok || (!ep.Pending && !ep.Escalated) {
		return
	}
	// Generation guard (#19627 r3 P2): if the task was closed after the episode was armed and then reopened, its
	// ReopenedAt advances; the old episode belongs to the closed stretch and must not nudge the new one.
	currentReopened := ""
	if t.ReopenedAt != nil {
		currentReopened = t.ReopenedAt.UTC().Format(time.RFC3339Nano)
	}
	if ep.ReopenedAt != currentReopened {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	cap := sentinelRecoveryCap(s.settings(ctx))

	// Budget exhausted: emit the user-level interrupted escalation once.
	if ep.Attempts >= cap {
		s.escalateSentinelRecovery(ctx, t, agents, now, ep, sentinelEscalationDetail(ep.Attempts))
		return
	}

	if !ep.Pending {
		return
	}
	// Spacing between nudges (tests set the package gap to 0).
	if !ep.LastAt.IsZero() && now.Sub(ep.LastAt) < sentinelRecoveryGap {
		return
	}
	// Re-validate the originating turn is still the latest stretch: if the armed nudge was delayed and the owner or
	// another mechanism already resumed the agent into newer non-sentinel work, the stale prompt must not be sent.
	if s.sentinelTurnSuperseded(ctx, t.ID, ep.WorkKey) {
		s.clearSentinelRecovery(ctx, t.ID)
		return
	}
	// Require EVERY active agent of the task to be settled (not working / not waiting on the owner / no queued or
	// pending interaction) and reachable. With multiple agents, sending via sendToTask would let pickTaskAgent rank a
	// busy needs_you/working session above an idle one and inject the automatic nudge into an active turn, spending the
	// budget on the wrong session (#19627 review round 2). When all are settled we target the originating/idle session
	// explicitly below.
	target, ready := sentinelReadyTarget(t, agents, lists)
	if !ready {
		// While a previous sweep's nudge delivery is still in flight (a stopped-agent resume can take minutes plus
		// compaction), do not advance the outage bound: the node's session list may be failing across the ~2-minute
		// bound window while that healthy-but-slow resume is still running, and firing the one-time escalation then
		// would wake the owner for a false outage (#19627 ARK R9 P2, inline 4813780363). The in-flight worker's
		// settlement advances Attempts and clears/re-arms the episode; the not-ready streak resumes counting after
		// the delivery settles if the target is still unreadable.
		if s.sentinelNudgeInFlight(t.ID) {
			return
		}
		// Only the unreadable/unreachable class advances the outage bound: a machine whose session list errors or
		// reports no live sessions cannot be nudged at all, and the generic watchdogs also hold on it, so without this
		// count Attempts never grows and the cap escalation is unreachable for the OOM/outage case this feature targets
		// (#19627 ARK R8 P2, inline 4813565442; mirrors placeholderSendFailMost). A reachable but busy/unsettled worker
		// (working / needs-you / queued / starting) is a deliberate wait for an active turn and stays on the existing
		// path; counting those would false-escalate while the agent is legitimately working.
		if sentinelWorkerUnreadable(t, agents, lists) {
			s.noteSentinelNotReady(ctx, t, agents, now, ep)
		}
		return
	}
	// A readable, settled target ends any unreachable streak: clear the consecutive count so a later outage starts
	// a fresh bound.
	if ep.NotReady != 0 {
		s.mutateSentinelDoc(ctx, func(d sentinelRecoveryDoc) bool {
			cur, ok := d[t.ID]
			if !ok || cur.EpisodeKey != ep.EpisodeKey || cur.NotReady == 0 {
				return false
			}
			cur.NotReady = 0
			d[t.ID] = cur
			return true
		})
	}
	if s.reporterStopped(ctx, t.Origin) {
		return
	}

	prompt := prompts.RenderSentinelRecovery(prompts.SentinelRecovery{
		Marker:  sentinelRecoveryPromptMarker,
		Attempt: ep.Attempts + 1,
		Cap:     cap,
	})
	msgID := sentinelRecoveryMsgID(t.ID, ep.EpisodeKey, ep.Attempts+1)
	// The RPC delivery is dispatched to a worker: the stopped-agent resume path can block for minutes plus compaction
	// (resumeAndSend allows 5m, or 15m with compaction, and rebuilds its own context), and even the direct send can
	// wait up to its timeout. Running either inline on this single superviseLoop goroutine would stall every other
	// supervised task's signals, digest and relay sweeps while one restart is slow (#19627 ARK R6 P2, inline
	// 4812289758). The durable episode stays Pending until the worker records the outcome; the in-flight set keeps a
	// later sweep from dispatching a duplicate for the same task.
	s.dispatchSentinelNudge(ctx, t, sentinelNudgeDelivery{
		todoID:     t.ID,
		episodeKey: ep.EpisodeKey,
		attempt:    ep.Attempts + 1,
		cap:        cap,
		target:     target,
		prompt:     prompt,
		msgID:      msgID,
		stopped:    stoppedAgent(target),
	})
}

// escalateSentinelRecovery emits the one-time user-level sigInterrupted escalation for an exhausted or
// unprogressable episode and persists the durable Escalated flag. It is the single escalation seam shared by the
// nudge-attempt cap and the consecutive-not-ready bound; the signal key is the episode key so turn-signal dedupe
// and the existing exactly-once tests apply to both paths.
func (s *Service) escalateSentinelRecovery(ctx context.Context, t Todo, agents []proto.Session, now time.Time, ep sentinelEpisode, detail string) {
	if ep.Escalated {
		return
	}
	if s.reporterStopped(ctx, t.Origin) {
		return
	}
	s.signal(superviseSignal{
		Todo:    t.ID,
		Kind:    sigInterrupted,
		Key:     "sentinel-recovery-exhausted@" + ep.EpisodeKey,
		Detail:  detail,
		Machine: firstAgentMachine(agents),
		Session: firstAgentSession(agents),
		At:      now,
	})
	s.mutateSentinelDoc(ctx, func(d sentinelRecoveryDoc) bool {
		cur := d[t.ID]
		cur.Escalated = true
		cur.Pending = false
		d[t.ID] = cur
		return true
	})
}

// noteSentinelNotReady accounts one planner sweep on which the armed target could not be read or had not settled.
// The count is durable and consecutive (a later ready sweep resets it); at sentinelNotReadyMost it converges to the
// same one-time escalation as the attempt cap so an offline/unsettled worker — the OOM/outage case the feature
// targets — cannot leave the task silently waiting after its ordinary stop signal was suppressed (#19627 ARK R8 P2).
func (s *Service) noteSentinelNotReady(ctx context.Context, t Todo, agents []proto.Session, now time.Time, ep sentinelEpisode) {
	if ep.Escalated || s.reporterStopped(ctx, t.Origin) {
		return
	}
	count := ep.NotReady + 1
	if count < sentinelNotReadyMost {
		s.mutateSentinelDoc(ctx, func(d sentinelRecoveryDoc) bool {
			cur, ok := d[t.ID]
			if !ok || cur.EpisodeKey != ep.EpisodeKey {
				return false
			}
			cur.NotReady = count
			d[t.ID] = cur
			return true
		})
		return
	}
	// At the bound, persist the final consecutive count before the shared escalation seam marks the episode
	// escalated (its read-modify-write preserves the field), so the durable episode records how many sweeps the
	// worker was unreadable for.
	s.mutateSentinelDoc(ctx, func(d sentinelRecoveryDoc) bool {
		cur, ok := d[t.ID]
		if !ok || cur.EpisodeKey != ep.EpisodeKey {
			return false
		}
		cur.NotReady = count
		d[t.ID] = cur
		return true
	})
	s.escalateSentinelRecovery(ctx, t, agents, now, ep, sentinelNotReadyEscalationDetail(count))
}

// sentinelNudgeDelivery is one armed nudge's immutable dispatch descriptor, built on the sweep goroutine after all
// synchronous gates (cap, spacing, supersession, target readiness, reporter stop) pass.
type sentinelNudgeDelivery struct {
	todoID     string
	episodeKey string
	attempt    int
	cap        int
	target     proto.Session
	prompt     string
	msgID      string
	stopped    bool
}

// sentinelNudgeInFlight reports whether a nudge delivery worker for the task is currently running. The planner uses
// it to hold the not-ready outage bound while a slow stopped-agent resume is still in flight (#19627 ARK R9 P2).
func (s *Service) sentinelNudgeInFlight(todoID string) bool {
	b := &s.supervise
	b.sentinelInflightMu.Lock()
	defer b.sentinelInflightMu.Unlock()
	_, busy := b.sentinelInflight[todoID]
	return busy
}

// dispatchSentinelNudge starts one nudge delivery off the supervision loop unless a delivery for the same task is
// already in flight. The in-flight set is process-local: a hub restart loses it, and the durable Pending episode
// re-arms the nudge on the next sweep (the attempt count is only advanced when a delivery settles).
func (s *Service) dispatchSentinelNudge(sweepCtx context.Context, t Todo, d sentinelNudgeDelivery) {
	b := &s.supervise
	b.sentinelInflightMu.Lock()
	if b.sentinelInflight == nil {
		b.sentinelInflight = map[string]struct{}{}
	}
	if _, busy := b.sentinelInflight[t.ID]; busy {
		s.logf("sentinel recovery: task %s nudge %d already in flight; skip duplicate sweep dispatch", t.ID, d.attempt)
		b.sentinelInflightMu.Unlock()
		return
	}
	// Shutdown drain has set stopping and is about to wait on sentinelWg (writer_lease.go). The Add must happen
	// under the same lock the drain fences on before Wait; a dispatch that observes stopping here must not Add,
	// otherwise Add can race Wait's zero counter and panic ("Add called concurrently with Wait") during shutdown
	// (#19627 ARK R11 P3, inline 4814060761; same guard as relay_drain.go).
	if s.stopping.Load() {
		b.sentinelInflightMu.Unlock()
		return
	}
	b.sentinelInflight[t.ID] = struct{}{}
	b.sentinelWg.Add(1)
	b.sentinelInflightMu.Unlock()
	go func() {
		defer b.sentinelWg.Done()
		defer func() {
			b.sentinelInflightMu.Lock()
			delete(b.sentinelInflight, t.ID)
			b.sentinelInflightMu.Unlock()
		}()
		nctx, cancel := s.tasks.turns.judging.Ctx(context.WithoutCancel(sweepCtx))
		defer cancel()
		s.deliverSentinelNudge(nctx, t, d)
	}()
}

// deliverSentinelNudge performs the nudge RPC and records the outcome in the durable episode budget. It runs on a
// worker goroutine; all budget read-modify-write still goes through the serialized mutateSentinelDoc seam.
func (s *Service) deliverSentinelNudge(ctx context.Context, t Todo, d sentinelNudgeDelivery) {
	// settle records the outcome only while the budget episode is still the exact stretch this delivery was
	// dispatched for. While the RPC was out (a stopped resume can take minutes), a later sweep may have cleared the
	// episode (task reached review/closed, reopen generation changed) or a newer sentinel stretch may have replaced
	// it; writing the outcome onto the reloaded doc would resurrect a cleared episode or mis-account the new one
	// (#19627 ARK R6 offload race). The in-flight marker is released by the caller's defer regardless.
	settle := func(delivered bool) {
		s.mutateSentinelDoc(ctx, func(doc sentinelRecoveryDoc) bool {
			cur, ok := doc[t.ID]
			if !ok || cur.EpisodeKey != d.episodeKey {
				s.logf("sentinel recovery: task %s nudge %d settled after episode %q was cleared/replaced; skip accounting", t.ID, d.attempt, d.episodeKey)
				return false
			}
			cur.Attempts++
			cur.LastAt = time.Now().UTC()
			if delivered {
				cur.Pending = false
				cur.LastMsgID = d.msgID
			} else {
				// A refused/failed delivery keeps the episode armed (Pending stays true): clearing Pending here would
				// park it in the Pending=false/Escalated=false state the sweep entry guard drops before the cap branch,
				// making the one-time escalation unreachable and stranding the task with its ordinary stop signal
				// already suppressed (#19627 self-review r5; reproduced by a two-sweep probe). LastAt applies the
				// spacing to the retry; at the cap the next fresh-doc sweep emits the escalation before the spacing gate.
				cur.Pending = true
			}
			doc[t.ID] = cur
			return true
		})
	}
	if d.stopped {
		// Defense in depth for the timeout-closing state (reviewClosing is already held by the planner): a target
		// whose terminal stop cause is supervision timeout was deliberately stopped by closeStalledTask, and
		// resumeAllowed would otherwise permit StopTimeout (SupervisorMayResume). Refuse the resume exactly like
		// resumeStoppedPlaceholderTarget does, account the attempt as a refusal so the episode converges to
		// escalation instead of restarting the timeout-stopped agent (#19627 ARK R11 P2, inline 4814060758).
		if d.target.Capabilities != nil && d.target.Capabilities.StopCause == proto.StopTimeout {
			s.logf("sentinel recovery: task %s resume nudge %d refused: target stopped on supervision timeout", t.ID, d.attempt)
			settle(false)
			return
		}
		// The sentinel often follows an OOM/self-exit/restart that leaves the terminal agent in the read-only stopped
		// state (agent_stopped refuses a plain session.send). Route such a target through the guarded supervisor resume
		// path (resumeAllowed + session.start + send), the same path a rework uses; if supervisor resume is not allowed
		// the error is recorded and the episode stays armed for the cap/escalation path rather than spinning on a dead
		// send. resumeAndSend derives its own 5m (15m with compaction) timeout from the detached context.
		if _, err := s.resumeStoppedTaskAgent(ctx, t, d.target, d.prompt, d.msgID); err != nil {
			s.logf("sentinel recovery: task %s resume nudge %d refused/failed: %v", t.ID, d.attempt, err)
			settle(false)
			return
		}
	} else {
		// Send directly to the settled target session (machine+sid) with a stable id, rather than sendToTask's
		// pickTaskAgent ranking, so the nudge never lands on a busy sibling. This is the same DeviceSessionSend path
		// the supervised recovery uses elsewhere (sendWorkText / recoveryDelivery.send).
		sendCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
		params := map[string]any{
			"session_id":    d.target.SessionID,
			"text":          d.prompt,
			"client_msg_id": d.msgID,
		}
		if err := s.call(sendCtx, d.target.MachineID, DeviceSessionSend, params, nil); err != nil {
			s.logf("sentinel recovery: task %s nudge %d failed: %v", t.ID, d.attempt, err)
			// Count a persistent direct-send failure against the budget exactly like the stopped-resume branch:
			// otherwise Attempts stays 0, Pending stays true and the planner retries every sweep forever while the
			// cap/escalation is unreachable after superviseJudged suppressed the ordinary stop signal (#19627 ARK R5 P2,
			// inline 4812064610 — e.g. a read-only/agent_stopped session that stoppedAgent does not classify).
			settle(false)
			return
		}
	}
	settle(true)
	s.logf("sentinel recovery: task %s sent resume nudge %d/%d to %s/%s", t.ID, d.attempt, d.cap, d.target.MachineID, d.target.SessionID)
}

// sentinelTurnSuperseded reports whether the episode's originating work turn is no longer the task's latest judged
// turn and that newer turn produced a non-sentinel outcome. The turn ledger is absent in storeless unit harnesses, in
// which case there is no evidence of supersession and the nudge proceeds.
func (s *Service) sentinelTurnSuperseded(ctx context.Context, todoID, workKey string) bool {
	if workKey == "" {
		return false
	}
	turn, ok := s.turnOf(ctx, todoID)
	if !ok || turn.Work.IsZero() {
		return false
	}
	if turn.Work.UTC().Format(time.RFC3339Nano) == workKey {
		return false
	}
	// A newer turn exists. If it was judged and its check is not the sentinel classification, the armed nudge is stale.
	if turn.Judged != nil && !turn.Judged.Check.sentinelTurn {
		return true
	}
	// A newer turn that is still running or unjudged is not yet a completed replacement; keep the nudge armed.
	return false
}

// sentinelReadyTarget returns the session the resume nudge should target and whether every active agent of the task
// is settled and reachable. The target is the most recently updated settled agent (the one that produced the sentinel
// turn in the single-agent case); with multiple agents, if ANY session is working / needs-you / has queued or pending
// work, the planner waits rather than injecting into an active turn or letting pickTaskAgent rank the busy session.
func sentinelReadyTarget(t Todo, agents []proto.Session, lists machineSessions) (proto.Session, bool) {
	if len(agents) == 0 || !cardlessAgentsReachable(t, lists) {
		return proto.Session{}, false
	}
	var target proto.Session
	var haveTarget bool
	for _, c := range agents {
		if c.State == proto.StateWorking || strings.EqualFold(strings.TrimSpace(c.Status), proto.StatusWorking) ||
			c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || len(c.Queued) > 0 || c.Starting {
			return proto.Session{}, false
		}
		if !haveTarget || c.UpdatedAt.After(target.UpdatedAt) {
			target, haveTarget = c, true
		}
	}
	if !haveTarget {
		return proto.Session{}, false
	}
	return target, true
}

func firstAgentMachine(agents []proto.Session) string {
	for _, c := range agents {
		if c.MachineID != "" {
			return c.MachineID
		}
	}
	return ""
}

// sentinelWorkerUnreadable classifies a not-ready target as an unreachable worker rather than a busy/unsettled but
// reachable one. It is true when the task has no live agent sessions at all, or the machine session-list read failed
// (machine offline / hub-to-node read error, surfaced as machineList.err by the watch). A reachable list whose
// sessions are merely working/needs-you/queued/starting returns false and stays on the active-turn wait path.
func sentinelWorkerUnreadable(t Todo, agents []proto.Session, lists machineSessions) bool {
	if !cardlessAgentsReachable(t, lists) {
		return true
	}
	for _, c := range agents {
		if c.MachineID != "" {
			return false
		}
	}
	return len(agents) == 0
}

// sentinelNotReadyEscalationDetail is the owner-facing cause for the unreachable-worker bound. It carries only the
// fixed sentinel name and the consecutive-sweep count, never host paths or errors.
func sentinelNotReadyEscalationDetail(sweeps int) string {
	return "The agent's turn ended with the runtime sentinel \"No response requested.\" (often after an interrupted tool " +
		"call or a node OOM cascade), but the task's worker could not be read or reached for " + strconv.Itoa(sweeps) +
		" consecutive supervision sweeps; the automatic resume could not be dispatched, so the task needs an owner check " +
		"of the node or its connection."
}

func firstAgentSession(agents []proto.Session) string {
	for _, c := range agents {
		if c.SessionID != "" {
			return c.SessionID
		}
	}
	return ""
}

func sentinelRecoveryMsgID(todoID, episodeKey string, attempt int) string {
	return "sentinel-recovery:" + todoID + ":" + episodeKey + ":" + strconv.Itoa(attempt)
}

// sentinelEscalationDetail is the sanitized owner-facing cause. It contains only the fixed sentinel name and the
// attempt count — never transcript tails, paths or errors. Repository-facing supervision detail is English (the
// existing Chinese verdict words are legacy prompt data); this string is rendered through the supervision signal line.
func sentinelEscalationDetail(attempts int) string {
	return "The agent's turn ended with the runtime sentinel \"No response requested.\" (often after an interrupted tool " +
		"call or a node OOM cascade); " + strconv.Itoa(attempts) + " automatic resume nudge(s) did not produce completed " +
		"work, so the task needs an owner check of the task or node state."
}
