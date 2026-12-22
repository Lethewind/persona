package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/prompts"
)

const superviseDedupKey = "assistant.supervision_dedup"
const superviseDedupWindow = 30 * time.Minute

type superviseFingerprint struct {
	Hash      string    `json:"hash"`
	At        time.Time `json:"at"`
	Key       string    `json:"key,omitempty"` // the stretch reserved by this fingerprint; empty before #5732
	Permanent bool      `json:"permanent,omitempty"`
	// Todo bounds inactivity, daily summaries, and durable source fingerprints by the task's lifetime.
	// Other non-permanent kinds retain the short semantic-deduplication window.
	Todo string `json:"todo,omitempty"`
	// Routine marks a Notice reserved while the configurable digest was on. Its Todo no longer makes the fingerprint
	// permanent: the configured elapsed window decides when the same unchanged reminder may be told again. Older rows
	// omit it and keep their task-lifetime behavior, preserving the default-off upgrade path.
	Routine bool `json:"routine,omitempty"`
	// Stale keeps an unplanned-stagnation fingerprint for the to-do's current phase even when the configurable
	// digest policy would otherwise expire routine Notice fingerprints. A changed phase key changes Hash, and the
	// Todo binding still lets closed-task pruning remove it.
	Stale bool `json:"stale,omitempty"`
}

func digestFingerprint(e prompts.SuperviseEntry, g superviseSignal) (string, string) {
	if j := g.BgJob; j != nil {
		key, _ := json.Marshal([]string{"bgjob", string(j.JobID), g.Kind, g.To})
		payload, _ := json.Marshal([]any{g.Key, j.IncidentSeq, j.Reminder})
		hash := sha256.Sum256(payload)
		return string(key), hex.EncodeToString(hash[:])
	}
	if g.supervisorFollowUp() {
		// Each worker's assignment is new custody, even when its question has exactly the same wording.
		key, _ := json.Marshal([]string{g.Todo, g.Machine, g.Session, g.Kind, "supervisor-follow-up"})
		sum := sha256.Sum256([]byte(g.Key))
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.Kind == sigReport && (g.DeliveryAssociationPR != "" || strings.HasPrefix(g.Key, "missing-delivery-pr:")) {
		// A retractable source must not share an acknowledgment slot with an unrelated report or Agent wording.
		key, _ := json.Marshal([]string{g.id()})
		sum := sha256.Sum256([]byte(g.Key))
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.TaskResultID != "" {
		key, _ := json.Marshal([]string{g.Todo, g.Kind, g.TaskResultID})
		sum := sha256.Sum256([]byte(g.Key))
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.Kind == sigIdle && g.Handoff {
		// Each handoff wake carries its own event identity independent of the worker's
		// last transcript or rendered entry, so ordinary idle turns cannot suppress it
		// and ackSupervisionDedupLocked resolves the exact same key without re-rendering.
		key, _ := json.Marshal([]string{g.Todo, g.Kind, "handoff", g.Key})
		sum := sha256.Sum256(key)
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.Kind == sigStaleTodo {
		// Keep the current stagnation phase in one stable slot without sharing the long durable-wake condition that
		// other supervision changes also edit.
		key, _ := json.Marshal([]string{g.Todo, g.Kind})
		sum := sha256.Sum256([]byte(g.Key))
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.todoV2Wake() || g.Kind == sigForegroundStalled {
		// Keep the latest episode in each slot. Rendered wording can change on retries.
		key, _ := json.Marshal(g.id())
		sum := sha256.Sum256([]byte(g.Key))
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.Kind == sigAcceptanceRecheck || g.Kind == sigAdmissionWait || g.Kind == sigTodoReady || g.Kind == sigParentCloseout || g.Kind == sigCoveredByDone || g.Kind == sigOutageRecovery || g.Kind == sigTopicFollowup || g.Kind == sigOrphaned && g.WorkerSet != "" {
		// One durable wake per to-do and source episode, independent of restarts, sweeps or rendered wording.
		key, _ := json.Marshal([]string{g.Todo, g.Kind})
		sum := sha256.Sum256([]byte(g.Key))
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.Kind == sigParkedSummary {
		key, _ := json.Marshal([]string{g.Todo, g.Kind, g.To})
		day, _, _ := strings.Cut(g.Key, "|")
		return string(key), day // replacement parks and wording cannot produce a second summary that day
	}
	if g.Kind == sigParkContactDue || g.Kind == sigParkPRReviewDue || g.Kind == sigPRConflict || g.Kind == sigDraftPR || g.Kind == sigPREvent || g.Kind == sigPRMerged || g.Kind == sigNeedsUserExternalInfo {
		// Keep every task/PR/head and needs_user external-info signal independently across sweeps and restarts.
		key, _ := json.Marshal([]string{g.Todo, g.Kind, g.Key})
		sum := sha256.Sum256(key)
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.inboxForwardFailed() {
		// An unhandled source is not new when its recipient or last reply changes.
		key, _ := json.Marshal([]string{g.Todo, g.Kind, g.Key})
		sum := sha256.Sum256(key)
		return string(key), hex.EncodeToString(sum[:])
	}
	if g.externalPRReview() {
		// Keep the latest source wake per task, independent of its Agent's answer or a manager restart.
		// Scope by Recipient only on explicit supervision handovers so pre-upgrade receipts stored under
		// [todo, kind, "external_pr"] continue to deduplicate ordinary watches for the same supervisor.
		parts := []string{g.Todo, g.Kind, "external_pr"}
		if g.Recipient != "" {
			parts = append(parts, g.Recipient)
		}
		key, _ := json.Marshal(parts)
		sum := sha256.Sum256([]byte(g.Key))
		return string(key), hex.EncodeToString(sum[:])
	}
	// State timestamps and elapsed minutes deliberately do not participate: a new
	// turn or a periodic sweep is not new information when the last summary is unchanged.
	parts := []string{g.Todo, g.Machine, e.Machine, g.Session, e.AgentID, g.Kind, g.Report}
	if g.Kind == sigAllStopped {
		parts = []string{g.Todo, g.Kind} // one latest group key per task and destination, not per member
	}
	if g.Kind == sigReview && g.Recipient != "" {
		// A transferred review is new to the receiving supervisor. Keep the original owner's receipt intact.
		parts = append(parts, g.Recipient)
	} else if g.To != "" { // a card's rung (ask_route.go): each conversation hears of it; the others' keys stay as they were
		parts = append(parts, g.To)
	}
	key, _ := json.Marshal(parts)
	text := e.Last
	if text == "" {
		text = g.Detail
	}
	fields := []any{strings.Join(strings.Fields(text), " "), strings.Join(strings.Fields(e.Ask), " "), e.Said, e.Evidence, e.Step, e.Steps}
	if g.Kind == sigDecide {
		fields = append(fields, strings.Join(strings.Fields(e.Recommend), " "))
	}
	if len(e.Asks) > 0 { // the cards it lists are what is new about it
		fields = append(fields, e.Asks)
	}
	if keyIsNews(g.Kind) || g.ParkWake || (g.Kind == sigOrphaned && strings.HasPrefix(g.Key, nodeRecoveryKeyPrefix)) {
		fields = append(fields, g.Key)
	}
	if g.matterWake() || g.Kind == sigAllStopped || g.Kind == sigLoopNoop || g.Kind == sigStuckEscalated {
		fields = []any{g.Key} // reworded triage on the same stopped turn is not a new period of inactivity
	}
	if g.Kind == sigIdle && g.stalledShell != "" {
		fields = []any{"stalled-shell", g.stalledShell, e.Round}
	}
	payload, _ := json.Marshal(fields)
	sum := sha256.Sum256(payload)
	return string(key), hex.EncodeToString(sum[:])
}

// keyIsNews: a signal of kind whose key names one event that is not in its agent's words, so a new key is news
// whatever the agent said last: each park's time, each decision that ended a park, each new Inbox message, each
// answer the owner gives a decision's round, each recheck or undecidable review of a decision, each start attempt's
// failure or start (#6027). The other kinds' keys move with every turn or sweep, which is not news while the agent's
// words stay the same.
func keyIsNews(kind string) bool {
	switch kind {
	case sigAsk, sigAcceptanceRecheck, sigLoopNoop, sigParkedDue, sigParkDecided, sigInbox, sigOwnerCannot, sigRecheck, sigUndecidable, sigDeliveryHold, sigFailed, sigStarted, sigAllStopped, sigDecisionReply, sigHandoffResult, sigAgentSendReplies, sigEstimateDue, sigOverdue, sigTimedOut, sigCardlessWait, sigReviewNudge, sigTodoReady, sigPRMerged, sigParentCloseout, sigCoveredByDone, sigNeedsUserExternalInfo, sigOutageRecovery, sigRecovered, sigOwnerWords, sigBgJobAlert, sigBgJobEscalated, sigBgJobCompleted,
		sigStuck, sigStuckEscalated, // each stuck stretch and its escalation is news (stuck_watch.go)
		sigLeaderDown, // each launcher-down stretch (its key names the failed turn/reset) is news (#33594)
		sigCheck:      // a check's run, or the owner's answer to its decision: an Agent that only runs tools says the same all along
		return true
	}
	return false
}

// keptUntilChange: a routine signal whose fingerprint (the agent's last words, its cards, its report, its step) is the
// whole of what the supervisor needs to know about it. The same fingerprint is not told again while the task is open
// (#11614): before, it woke the supervisor again every superviseDedupWindow although nothing had changed. A new turn
// with other words, a new card or a new report changes the fingerprint and is told as before. Signals that wait on a
// decision keep the short window or their own news key (keyIsNews).
func keptUntilChange(g superviseSignal) bool {
	switch g.Kind {
	case sigReport:
		return strings.HasPrefix(g.Key, "missing-delivery-pr:") || g.Report != upReportQuestion && g.Report != upReportBlocked
	case sigIdle, sigUnjudged, sigStalled, sigForegroundStalled, sigNoProgress, sigLoopNoop, sigReview, sigOrphaned, sigInterrupted, sigOverdue, sigTimedOut:
		return true
	}
	return false
}

type supervisionDelivery int

const (
	digestDelivery supervisionDelivery = iota
	leaderDelivery
	leaderResumeDelivery
)

// reserveSupervision checkpoints deduplication before dispatch. A failed dispatch
// and queue admission releases the reservation. dedupMu is held by sendDigest.
func (s *Service) reserveSupervision(ctx context.Context, entries []prompts.SuperviseEntry, signals []superviseSignal, now time.Time) ([]prompts.SuperviseEntry, []superviseSignal, func(), error) {
	return s.reserveSupervisionDelivery(ctx, entries, signals, now, digestDelivery)
}

// A newer incident or reminder replaces the queued job in the same slot.
// Only the exact wake is already owned by the queue.
func queuedSignalKey(g superviseSignal) [3]string {
	key := g.Key
	if j := g.BgJob; j != nil {
		key = fmt.Sprintf("%s#%d#%d", key, j.IncidentSeq, j.Reminder)
	}
	return [3]string{g.To, g.id(), key}
}

// Offline resumes take minutes. Keep their reservations in memory until the send
// is confirmed so recovery never mistakes an in-flight resume for delivery.
func (s *Service) reserveSupervisionDelivery(ctx context.Context, entries []prompts.SuperviseEntry, signals []superviseSignal, now time.Time, delivery supervisionDelivery) ([]prompts.SuperviseEntry, []superviseSignal, func(), error) {
	b := &s.supervise
	history := b.dedup
	var rev int64
	if st := s.store(); st != nil {
		var err error
		if rev, _, err = roundbind.ReadWhole(ctx, st, superviseDedupKey, &history); err != nil {
			return nil, signals, nil, err
		}
	}
	if history == nil {
		history = map[string]superviseFingerprint{}
	}
	previous := maps.Clone(history)
	next := maps.Clone(history)
	policy := s.supervisionDigestPolicy(ctx)
	window := superviseDedupWindow
	if policy.Enabled {
		window = policy.DedupWindow
	}
	for key, seen := range next {
		if seen.Permanent || seen.Stale || seen.Todo != "" && (!seen.Routine || !policy.Enabled) {
			continue
		}
		if policy.Enabled && window == 0 || window > 0 && now.Sub(seen.At) >= window {
			delete(next, key)
		}
	}
	var out []prompts.SuperviseEntry
	var kept []superviseSignal
	// Read the outbox once for the whole batch. Only real delivery or queue admission acknowledges a stretch. An exact
	// outbox member under the fingerprint's Key may have crashed after reservation. A different Key retries only while
	// that fingerprint's stretch is still one of its unacknowledged predecessors; a real predecessor ACK removes it.
	r := &s.relays
	r.mu.Lock()
	if !s.relayLocked(ctx) {
		r.mu.Unlock()
		return nil, signals, nil, errors.New("load supervision outbox")
	}
	pending := maps.Clone(r.st.SupervisePending)
	queued := make(map[[3]string]bool)
	for _, messages := range r.st.Queue {
		for _, msg := range messages {
			if msg.Tool != superviseTool || msg.Withdrawn {
				continue
			}
			batch, _ := decodeDigestSignals(msg.Signals)
			for _, g := range batch {
				if g.Key != "" {
					queued[queuedSignalKey(g)] = true
				}
			}
		}
	}
	r.mu.Unlock()
	var resumingIDs [][2]string
	resuming := delivery == leaderResumeDelivery
	for i, entry := range entries {
		if hasTodoDelivery(signals[i]) {
			out, kept = append(out, entry), append(kept, signals[i])
			continue
		}
		if g := signals[i]; queued[queuedSignalKey(g)] {
			continue // durable relay admission already owns this signal
		}
		if owned, err := s.outboxOwnsReviewWake(ctx, signals[i]); err != nil {
			return nil, signals, nil, err
		} else if owned {
			continue
		}
		key, hash := digestFingerprint(entry, signals[i])
		current, undelivered := pending[signals[i].id()]
		seen, ok := next[key]
		if !ok && signals[i].Kind == sigReport && strings.HasPrefix(signals[i].Key, "missing-delivery-pr:") {
			legacy := signals[i]
			legacy.Key = "" // the old generic fingerprint did not include a report key
			legacyKey, legacyHash := digestFingerprint(entry, legacy)
			if old, found := next[legacyKey]; found && old.Key == "" && old.Hash == legacyHash {
				seen, ok = old, true // honor a proven pre-upgrade ACK, never an unconfirmed reservation
				seen.Hash = hash
			}
		}
		if !ok && signals[i].externalPRReview() && signals[i].Recipient == "" && signals[i].To != "" {
			alt := signals[i]
			alt.Recipient = alt.To
			altKey, _ := digestFingerprint(entry, alt)
			seen, ok = next[altKey]
		}
		if ok && seen.Hash == hash && (seen.Permanent || seen.Stale || seen.Todo != "" && (!seen.Routine || !policy.Enabled) || (!policy.Enabled || window > 0) && now.Sub(seen.At) < window) {
			if seen.Permanent && seen.Key == "" {
				continue // a delivered PR head is told once for good; a reserved Key still owes a delivery
			}
			retry := undelivered && current.Key == signals[i].Key &&
				(seen.Key == signals[i].Key || slices.Contains(current.PendingPredecessors, seen.Key))
			if !retry {
				// The same rendered stretch was told (or its reservation is older than the window) and this key
				// does not name an undelivered successor. Log it: a silent drop here made a park-watch review
				// look lost for ten minutes (#26188). Park-wake reviews include their round Key in the hash, so
				// a genuinely new review round never reaches this branch.
				s.logf("supervise: signal deduplicated without delivery: todo=%s kind=%s key=%s seen_at=%s reserved_key=%q",
					signals[i].Todo, signals[i].Kind, signals[i].Key, seen.At.UTC().Format(time.RFC3339Nano), seen.Key)
				continue
			}
		}
		id := [2]string{key, hash}
		if _, ok := b.resuming[id]; ok && delivery != digestDelivery {
			continue
		}
		if resuming {
			if b.resuming == nil {
				b.resuming = make(map[[2]string]struct{})
			}
			b.resuming[id] = struct{}{}
			resumingIDs = append(resumingIDs, id)
		}
		fingerprint := superviseFingerprint{Hash: hash, At: now.UTC(), Key: signals[i].Key, Permanent: signals[i].matterWake() || signals[i].Kind == sigBgJobCompleted || signals[i].Kind == sigAcceptanceRecheck || signals[i].Kind == sigAdmissionWait || signals[i].Kind == sigParkContactDue || signals[i].Kind == sigParkPRReviewDue || signals[i].Kind == sigPRConflict ||
			signals[i].Kind == sigDraftPR || signals[i].Kind == sigParkedSummary || signals[i].Kind == sigPREvent || signals[i].Kind == sigPRMerged || signals[i].Kind == sigNeedsUserExternalInfo,
			Routine: policy.Enabled && signals[i].stalledShell == "" && !signals[i].digestAtOnce(),
			Stale:   signals[i].Kind == sigStaleTodo}
		if signals[i].Kind == sigParkContactDue || signals[i].Kind == sigParkPRReviewDue || signals[i].Kind == sigAllStopped || signals[i].Kind == sigParkedSummary || signals[i].Kind == sigPREvent || signals[i].Kind == sigPRMerged || signals[i].Kind == sigNeedsUserExternalInfo || signals[i].Kind == sigRecovered || keptUntilChange(signals[i]) || signals[i].Kind == sigStaleTodo {
			fingerprint.Todo = signals[i].Todo
		}
		if g := signals[i]; g.Kind == sigAcceptanceRecheck || g.Kind == sigAdmissionWait || g.Kind == sigTodoReady || g.Kind == sigParentCloseout || g.Kind == sigCoveredByDone || g.Kind == sigOutageRecovery || g.Kind == sigTopicFollowup ||
			g.todoV2Wake() || g.externalPRReview() || g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.inboxForwardFailed() {
			fingerprint.Todo = g.Todo
		}
		next[key] = fingerprint
		out, kept = append(out, entry), append(kept, signals[i])
	}
	if resuming {
		return out, kept, func() {
			for _, id := range resumingIDs {
				delete(b.resuming, id)
			}
		}, nil
	}
	if len(out) == 0 {
		return nil, nil, func() {}, nil
	}
	st := s.store()
	if st != nil {
		if err := s.tasks.turns.judging.WriteWhole(ctx, st, superviseDedupKey, &rev, next); err != nil {
			return nil, signals, nil, err
		}
	}
	b.dedup = next
	reservedRev := rev
	return out, kept, func() {
		b.dedup = previous
		if err := s.tasks.turns.judging.RollbackWhole(5*time.Second, st, superviseDedupKey, reservedRev, previous); err != nil && !errors.Is(err, roundbind.ErrStale) && !s.tasks.turns.judging.StoppedErr(err) {
			s.logf("supervise: could not release deduplication reservation: %v", err)
		}
	}, nil
}

// ackSupervisionDedupLocked confirms current plan/transfer assignments and stable per-source events.
// An empty Key distinguishes a confirmed delivery or durable queue admission from a crash after reservation. Re-emitting the same event after restart must not turn a
// delivered fingerprint into a reservation retry. Use the fingerprints actually rendered: digestEntry mutates
// start-remedy observation times and must never be called again after delivery. dedupMu is held by sendDigest.
func (s *Service) ackSupervisionDedupLocked(ctx context.Context, signals []superviseSignal, rendered ...map[[2]string]string) {
	b := &s.supervise
	history := b.dedup
	st := s.store()
	if st != nil {
		if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil {
			s.logf("supervise: could not read deduplication history for delivery acknowledgment: %v", err)
			return
		}
	}
	next := maps.Clone(history)
	changed := ackStaleSupervisionDedup(next, signals, rendered)
	for _, g := range signals {
		if hasTodoDelivery(g) {
			continue
		}
		stable := g.matterWake() || g.BgJob != nil || g.Kind == sigAcceptanceRecheck || g.Kind == sigReport && strings.HasPrefix(g.Key, "missing-delivery-pr:") || g.TaskResultID != "" || g.Kind == sigAdmissionWait || g.Kind == sigAgentSendReplies || g.Kind == sigPRConflict || g.Kind == sigDraftPR || g.Kind == sigPRMerged || g.Kind == sigNeedsUserExternalInfo || g.Kind == sigOutageRecovery || g.Kind == sigTopicFollowup ||
			g.Kind == sigTodoReady || g.todoV2Wake() || g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.inboxForwardFailed() || g.Kind == sigIdle && g.Handoff
		if !stable {
			// Unmarked legacy deliveries retain their established acknowledgment path.
			t, ok := s.todoNow(g.Todo)
			if !ok || !t.Supervision.assigned() {
				continue
			}
		}
		key := ""
		if len(rendered) > 0 {
			key = rendered[0][[2]string{g.id(), g.Key}]
		}
		if key == "" {
			if !stable {
				continue
			}
			key, _ = digestFingerprint(prompts.SuperviseEntry{}, g)
		}
		if seen, ok := next[key]; ok && seen.Key != "" && seen.Key == g.Key {
			seen.Key = ""
			next[key] = seen
			changed = true
		}
	}
	if !changed {
		return
	}
	// The message already went out. Keep the in-memory ACK even when its durable copy fails; a later restart may
	// retry the head, which is safer than rolling back an actual delivery and losing the obligation instead.
	s.tasks.turns.judging.LogErr(s.tasks.turns.judging.Put(ctx, st, superviseDedupKey, next), s.logf, "supervise: could not persist delivery acknowledgment: %v")
	b.dedup = next
}

func ackStaleSupervisionDedup(next map[string]superviseFingerprint, signals []superviseSignal, rendered []map[[2]string]string) bool {
	changed := false
	for _, g := range signals {
		if g.Kind != sigStaleTodo {
			continue
		}
		key, _ := digestFingerprint(prompts.SuperviseEntry{}, g)
		if len(rendered) > 0 {
			key = rendered[0][[2]string{g.id(), g.Key}]
		}
		if key == "" {
			key, _ = digestFingerprint(prompts.SuperviseEntry{}, g)
		}
		if seen, ok := next[key]; ok && seen.Key != "" && seen.Key == g.Key {
			seen.Key = ""
			next[key] = seen
			changed = true
		}
	}
	return changed
}

// forgetSupervision releases only fingerprints still reserved by these exact signal keys. A newer signal can inherit
// the same semantic fingerprint while an older message waits, and that newer reservation must survive. dedupMu is held.
func (s *Service) forgetSupervision(ctx context.Context, signals []superviseSignal, web string) error {
	b := &s.supervise
	history := b.dedup
	st := s.store()
	if st != nil {
		if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil {
			s.logf("supervise: could not read the deduplication history: %v", err)
			return err
		}
	}
	next := maps.Clone(history)
	for _, g := range signals {
		if g.Kind == sigAllStopped || g.externalPRReview() || (g.Kind == sigIdle && g.Handoff) {
			key, _ := digestFingerprint(prompts.SuperviseEntry{}, g)
			if seen, ok := next[key]; ok && seen.Key == g.Key {
				delete(next, key)
			}
			continue
		}
		lookup := g
		if lookup.Kind == sigReview {
			lookup.Recipient = ""
		}
		if e, ok := s.digestEntry(ctx, lookup, web); ok {
			key, _ := digestFingerprint(e, g)
			if seen, ok := next[key]; ok && seen.Key == g.Key {
				delete(next, key)
			}
		}
	}
	if len(next) == len(history) {
		return nil
	}
	if err := s.tasks.turns.judging.LogErr(s.tasks.turns.judging.Put(ctx, st, superviseDedupKey, next), s.logf, "supervise: could not release deduplication entries: %v"); err != nil {
		return err
	}
	b.dedup = next
	return nil
}

// Task-bound fingerprints are bounded by open tasks, not elapsed time. Load once
// after restart; reservations keep the same cache current under dedupMu.
func (s *Service) pruneAllStoppedDedup(ctx context.Context) {
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	if b.dedup == nil {
		history := map[string]superviseFingerprint{}
		if st := s.store(); st != nil {
			if _, err := st.Setting(ctx, superviseDedupKey, &history); err != nil {
				s.logf("supervise: cannot load inactivity fingerprints: %v", err)
				return
			}
		}
		b.dedup = history
	}
	var remove []string
	s.todos.mu.RLock()
	for key, seen := range b.dedup {
		todo := seen.Todo
		if todo == "" && seen.Permanent {
			// Older daily summaries omitted Todo; only their exact key shape supplies the missing binding.
			var parts []string
			if json.Unmarshal([]byte(key), &parts) == nil && len(parts) == 3 && parts[1] == sigParkedSummary {
				todo = parts[0]
			}
		}
		if task := s.todos.todos[todo]; todo != "" && s.todos.loaded && (task == nil || task.DoneAt != nil) {
			remove = append(remove, key)
		}
	}
	s.todos.mu.RUnlock()
	if len(remove) == 0 {
		return
	}
	next := maps.Clone(b.dedup)
	for _, key := range remove {
		delete(next, key)
	}
	if s.tasks.turns.judging.LogErr(s.tasks.turns.judging.Put(ctx, s.store(), superviseDedupKey, next), s.logf, "supervise: cannot prune inactivity fingerprints: %v") != nil {
		return
	}
	b.dedup = next
}

// clearTodoReadyDedup removes the task-bound sigTodoReady deduplication entry for todoID when that to-do is reopened,
// so a subsequent readiness transition after reopen is not suppressed by the earlier wake.
func (s *Service) clearTodoReadyDedup(ctx context.Context, todoID string) {
	s.clearTaskBoundSignalDedup(ctx, todoID, sigTodoReady)
}

// clearParentCloseoutDedup removes the task-bound sigParentCloseout deduplication entry for todoID when reopened.
func (s *Service) clearParentCloseoutDedup(ctx context.Context, todoID string) {
	s.clearTaskBoundSignalDedup(ctx, todoID, sigParentCloseout)
}

func (s *Service) clearTaskBoundSignalDedup(ctx context.Context, todoID, kind string) {
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	history := b.dedup
	if st := s.store(); st != nil {
		loaded := map[string]superviseFingerprint{}
		if _, err := st.Setting(ctx, superviseDedupKey, &loaded); err != nil {
			s.logf("supervise: cannot load deduplication history for %s reset (%s): %v", kind, todoID, err)
			return
		}
		history = loaded
	}
	if len(history) == 0 {
		return
	}
	key, _ := digestFingerprint(prompts.SuperviseEntry{}, superviseSignal{Todo: todoID, Kind: kind})
	if _, ok := history[key]; !ok {
		return
	}
	next := maps.Clone(history)
	delete(next, key)
	if s.tasks.turns.judging.LogErr(s.tasks.turns.judging.Put(ctx, s.store(), superviseDedupKey, next), s.logf, "supervise: cannot clear %s deduplication entry for %s: %v", kind, todoID) != nil {
		return
	}
	b.dedup = next
}

// retractSuperviseSignal removes a superseded generation. An empty key looks for a stale pending wake under the
// same id, such as one restored after a restart or still waiting in durable SupervisePending before restore runs.
// A completion of the expanded batch can already be pending there.
func (s *Service) retractSuperviseSignal(g superviseSignal) {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	id := g.id()
	cur, pending := b.pending[id]
	if g.Key == "" {
		if pending {
			if _, valid := s.agentSendReplyStillValid(cur, false); valid {
				return
			}
			g.Key = cur.Key
		} else {
			if old, removed, ok := s.retractStaleSupervisePending(id); !ok {
				s.logf("supervise: could not retract superseded %s signal", g.Kind)
			} else if removed {
				b.forgetToldLocked(old)
			}
			return
		}
	}
	if pending && cur.Key == g.Key {
		delete(b.pending, id)
		clearEmptyBatchBucketLocked(b, cur.batchTo)
	}
	b.forgetToldLocked(g)
	if !s.updateSupervisePending(func(pending map[string]superviseSignal) {
		ackSupervisePendingLocked(pending, []superviseSignal{g})
	}) {
		s.logf("supervise: could not retract superseded %s signal", g.Kind)
	}
}

func (s *Service) retractStaleSupervisePending(id string) (superviseSignal, bool, bool) {
	r := &s.relays
	r.mu.Lock()
	defer r.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return superviseSignal{}, false, false
	}
	cur, ok := r.st.SupervisePending[id]
	if _, valid := s.agentSendReplyStillValid(cur, false); !ok || valid {
		return superviseSignal{}, false, true
	}
	previous := maps.Clone(r.st.SupervisePending)
	next := maps.Clone(previous)
	ackSupervisePendingLocked(next, []superviseSignal{cur})
	if len(next) == 0 {
		next = nil
	}
	r.st.SupervisePending = next
	if err := s.saveRelayLocked(); err != nil {
		r.st.SupervisePending = previous
		return superviseSignal{}, false, false
	}
	return cur, true, true
}

// restoreDeferred is restoreDigest for signals that cannot go at now, each held (supervisequeue.Hold) for its backoff
// or until busyTo's turn ends. It reports whether a hold is worth a log line (Hold.Notable).
func (s *Service) restoreDeferred(signals []superviseSignal, now, prev time.Time, busyTo string) (notable bool) {
	signals = slices.Clone(signals)
	for i := range signals {
		g := &signals[i]
		if g.deadlineWake() {
			g.hold, g.NotBefore = g.hold.DeferDeadline(now, g.NotBefore, busyTo)
		} else {
			g.hold = g.hold.Defer(now, time.Time{}, busyTo)
		}
		notable = notable || signals[i].hold.Notable()
	}
	s.restoreDigest(signals, now, prev)
	return notable
}

func (s *Service) restoreDigest(signals []superviseSignal, at, prev time.Time) {
	mode := s.supervisionMode(context.Background())
	if mode == supervisionModeOff {
		return // withdrawn, not retried: they would otherwise come back once the switch is on again
	}
	if mode == supervisionModeOutcomes {
		// Only what outcomes sends is retried; the routine rest was withdrawn when the mode changed.
		signals = slices.DeleteFunc(slices.Clone(signals), func(g superviseSignal) bool { return !supervisionSignalAllowed(mode, g) })
		if len(signals) == 0 {
			b := &s.supervise
			b.mu.Lock()
			if b.last.Equal(at) {
				b.last = prev // nothing went out, and nothing is left to retry
			}
			b.mu.Unlock()
			return
		}
	}
	b := &s.supervise
	b.mu.Lock()
	b.init()
	defer b.mu.Unlock()
	if b.last.Equal(at) {
		b.last = prev
	}
	for _, g := range signals {
		b.forgetToldLocked(g) // put back untold: neither the key last told nor one a digest still holds (#17838)
		if _, valid := s.agentSendReplyStillValid(g, false); !valid {
			continue
		}
		cur, newer := b.pending[g.id()]
		if !newer {
			b.pending[g.id()] = g
		} else if g.Kind == sigInbox && cur.Key != g.Key {
			b.pending[g.id()] = joinInbox(g, cur) // the newer item, with the messages of both
		} else if g.Kind == sigOutageRecovery {
			b.pending[g.id()] = joinOutageRecovery(g, cur)
		}
		if p := b.pending[g.id()]; newer && p.Key == g.Key {
			if p.deadlineWake() && g.NotBefore.After(p.NotBefore) {
				p.NotBefore = g.NotBefore
			}
			p.hold = p.hold.Later(g.hold) // the same stretch raised meanwhile keeps the longer hold
			b.pending[g.id()] = p
		}
	}
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		for _, g := range signals {
			if cur, ok := b.pending[g.id()]; ok {
				pending[g.id()] = cur
			}
		}
	})
	s.retryDigestLocked(s.superviseTimings().urgent)
}

// Leader delivery records the same source fingerprints as the conversation digest.
func (s *Service) ackLeaderSourceDedup(ctx context.Context, signals []superviseSignal) {
	var sources []superviseSignal
	for _, g := range signals {
		if g.Kind == sigAdmissionWait || g.Kind == sigTopicFollowup {
			sources = append(sources, g)
		}
	}
	if len(sources) > 0 {
		s.ackSupervisionDedupLocked(ctx, sources)
	}
}
