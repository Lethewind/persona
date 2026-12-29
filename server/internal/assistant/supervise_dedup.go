package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
)

const superviseDedupKey = "assistant.supervision_dedup"
const superviseDedupWindow = 30 * time.Minute

type superviseFingerprint struct {
	Hash      string    `json:"hash"`
	At        time.Time `json:"at"`
	Key       string    `json:"key,omitempty"` // the stretch reserved by this fingerprint; empty before #5732
	Permanent bool      `json:"permanent,omitempty"`
	// Task-bound history survives until close, except routine notices with an active digest window.
	Todo    string `json:"todo,omitempty"`
	Routine bool   `json:"routine,omitempty"`
	// Stagnation is scoped to a task phase even with routine deduplication enabled.
	Stale bool `json:"stale,omitempty"`
}

func digestFingerprint(e prompts.SuperviseEntry, g superviseSignal) (string, string) {
	if j := g.BgJob; j != nil {
		return supervisequeue.JobFingerprint(string(j.JobID), g.Kind, g.To, g.Key, j.IncidentSeq, j.Reminder)
	}
	if g.supervisorFollowUp() {
		// Each worker's assignment is new custody, even when its question has exactly the same wording.
		return supervisequeue.SourceFingerprint(g.Key, g.Todo, g.Machine, g.Session, g.Kind, "supervisor-follow-up")
	}
	if g.Kind == sigReport && (g.GenerationKey != "" || g.DeliveryAssociationPR != "" || strings.HasPrefix(g.Key, "missing-delivery-pr:")) {
		// Isolated reports and retractable sources need their own acknowledgment even for identical wording.
		return supervisequeue.SourceFingerprint(g.Key, g.id())
	}
	if g.TaskResultID != "" {
		return supervisequeue.SourceFingerprint(g.Key, g.Todo, g.Kind, g.TaskResultID)
	}
	if g.Kind == sigIdle && g.Handoff {
		return supervisequeue.HandoffFingerprint(g.Todo, g.Kind, g.Key)
	}
	if g.todoV2Wake() || g.Kind == sigForegroundStalled {
		// Keep the latest episode in each slot. Rendered wording can change on retries.
		return supervisequeue.EpisodeFingerprint(g.id(), g.Key)
	}
	if g.Kind == sigStaleTodo || g.Kind == sigAcceptanceRecheck || g.Kind == sigAdmissionWait || g.Kind == sigTodoReady || g.Kind == sigParentCloseout || g.Kind == sigCoveredByDone || g.Kind == sigOutageRecovery || g.Kind == sigTopicFollowup || g.Kind == sigOrphaned && g.WorkerSet != "" {
		// One durable wake per to-do and source episode, independent of restarts, sweeps or rendered wording.
		return supervisequeue.SourceFingerprint(g.Key, g.Todo, g.Kind)
	}
	if g.Kind == sigParkedSummary {
		key, _ := json.Marshal([]string{g.Todo, g.Kind, g.To})
		day, _, _ := strings.Cut(g.Key, "|")
		return string(key), day // replacement parks and wording cannot produce a second summary that day
	}
	if g.Kind == sigParkContactDue || g.Kind == sigParkPRReviewDue || g.Kind == sigPRConflict || g.Kind == sigDraftPR || g.Kind == sigPREvent || g.Kind == sigPRMerged || g.Kind == sigNeedsUserExternalInfo ||
		g.Kind == sigInbox && g.Inbox != nil && g.Inbox.ToAgent == "unhandled" || g.inboxForwardFailed() {
		// Keep every task/PR/head and needs_user external-info signal independently across sweeps and restarts.
		return supervisequeue.EventFingerprint(g.Todo, g.Kind, g.Key)
	}
	if g.externalPRReview() {
		return supervisequeue.ReviewFingerprint(g.Todo, g.Kind, g.Key, g.Recipient)
	}
	includeKey := keyIsNews(g.Kind) || g.ParkWake || (g.Kind == sigOrphaned && strings.HasPrefix(g.Key, nodeRecoveryKeyPrefix))
	keyOnly := g.matterWake() || g.Kind == sigLoopNoop || g.Kind == sigStuckEscalated
	return supervisequeue.AgentFingerprint(e, g.Todo, g.Machine, g.Session, g.Kind, g.Report, g.To, g.Recipient,
		g.Detail, g.Key, g.stalledShell, includeKey, keyOnly)
}

func keyIsNews(kind string) bool { return supervisequeue.IsKeyNewsKind(kind) }

func keptUntilChange(g superviseSignal) bool {
	return supervisequeue.IsKeptUntilChange(g.Kind, g.Report, g.Key)
}

type supervisionDelivery int

const (
	digestDelivery supervisionDelivery = iota
	leaderDelivery
	leaderResumeDelivery
)

// Reserve before dispatch under dedupMu. Roll back if both delivery and admission fail.
func (s *Service) reserveSupervision(ctx context.Context, entries []prompts.SuperviseEntry, signals []superviseSignal, now time.Time, dir ...*supervisequeue.DirectionReserveTarget[superviseSignal]) ([]prompts.SuperviseEntry, []superviseSignal, func(), error) {
	return s.reserveSupervisionDelivery(ctx, entries, signals, now, digestDelivery, dir...)
}

// Only the exact job incident or reminder is covered by a queued copy.
func queuedSignalKey(g superviseSignal) [3]string {
	if g.Kind == sigAllStopped {
		return [3]string{g.Recipient, g.id(), g.Key}
	}
	key := g.Key
	if j := g.BgJob; j != nil {
		key = fmt.Sprintf("%s#%d#%d", key, j.IncidentSeq, j.Reminder)
	}
	return [3]string{g.To, g.id(), key}
}

// Offline reservations stay local until confirmation. The node attempt has its own durable evidence.
func (s *Service) reserveSupervisionDelivery(ctx context.Context, entries []prompts.SuperviseEntry, signals []superviseSignal, now time.Time, delivery supervisionDelivery, dir ...*supervisequeue.DirectionReserveTarget[superviseSignal]) ([]prompts.SuperviseEntry, []superviseSignal, func(), error) {
	return s.reserveBatch(ctx, entries, signals, now, delivery, nil, dir...)
}

func (s *Service) reserveBatch(ctx context.Context, entries []prompts.SuperviseEntry, signals []superviseSignal, now time.Time, delivery supervisionDelivery, eligible *[]superviseSignal, dir ...*supervisequeue.DirectionReserveTarget[superviseSignal]) ([]prompts.SuperviseEntry, []superviseSignal, func(), error) {
	b := &s.supervise
	history, next, err := supervisequeue.LoadHistory(ctx, s.store(), &s.tasks.turns.judging, superviseDedupKey, &b.dedup)
	if err != nil {
		return nil, signals, nil, err
	}
	previous := b.dedup
	cfg := s.settings(ctx)
	policy := supervisionDigestPolicyOf(cfg)
	window := superviseDedupWindow
	if policy.Enabled {
		window = policy.DedupWindow
	}
	dirWindow := supervisequeue.EffectiveDirectionDenoiseWindow(policy.Enabled, policy.DedupWindow)
	supervisequeue.PruneHistory(next, now, window, dirWindow, policy.Enabled, func(f superviseFingerprint) (time.Time, bool) {
		return f.At, f.Permanent || f.Stale || f.Todo != "" && (!f.Routine || !policy.Enabled)
	})
	var out []prompts.SuperviseEntry
	var kept []superviseSignal
	var outKeys []string
	// The pending row distinguishes a reservation from a confirmed delivery.
	var pending map[string]superviseSignal
	var open supervisequeue.OpenReceipts
	queued, onWay := make(map[[3]string]bool), []superviseSignal{}
	batchTurn := map[string]superviseFingerprint{}
	if !s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, entries map[string]superviseSignal) {
		pending = maps.Clone(entries)
		open = supervisequeue.OpenLeaders(s.legacyBackgroundTold().Record().Entries(), leaderEvent)
		for msg, batch := range queuedSupervision(queues) {
			for _, g := range batch {
				if isStop(g) && !open.Current(g.Todo, g.Generation, msg.TriedAt, msg.DoubtedAt, msg.At, next[supervisequeue.AssignmentSlot(g.Todo)].At) {
					continue
				}
				if g.Key != "" && !msg.Withdrawn {
					queued[queuedSignalKey(g)] = true
					onWay = append(onWay, g)
				}
			}
		}
	}) {
		return nil, signals, nil, errors.New("load supervision outbox")
	}
	var blocked []superviseSignal
	upgraded := supervisequeue.PruneReleased(next, open, readFingerprint)
	var resumingIDs [][2]string
	resuming := delivery == leaderResumeDelivery
	for i, entry := range entries {
		if g := &signals[i]; isStop(*g) {
			owner := stopOwnership(pending[g.id()])
			g.reservedFrom = &owner
		}
		if g := signals[i]; !isStop(g) {
			since := next[supervisequeue.AssignmentSlot(g.Todo)].At
			signals[i].retryEpoch = since
			if open.HoldsMember(g.Todo, g.id(), g.Key, since) {
				blocked = append(blocked, g)
				continue
			}
			if supervisequeue.MemberDelivered(next, g.Todo, g.id(), g.Key, g.At, since, readFingerprint) {
				slot, hash := digestFingerprint(entry, g)
				if seen := next[slot]; seen.Key == g.Key && seen.Hash == hash {
					seen.Key = ""
					next[slot], upgraded = seen, true
				}
				continue
			}
		}
		if hasTodoDelivery(signals[i]) && !isStop(signals[i]) {
			out, kept, outKeys = append(out, entry), append(kept, signals[i]), append(outKeys, "")
			continue
		}
		if g := signals[i]; g.Kind == sigAllStopped && open.Blocks(g.Todo, g.Key, g.Recipient, next[supervisequeue.AssignmentSlot(g.Todo)].At) {
			blocked = append(blocked, g)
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
		scoped, handled := s.turnSignalScoped(ctx, signals[i]) // of its agent: what was told of another one is no sibling of it (#49047)
		if g := signals[i]; g.Rewound.IsZero() && (handled || scoped.SiblingSaidIn(g.Kind, func(key string) (string, time.Time) { return previous[key].Hash, previous[key].At })) {
			continue
		}
		current, undelivered := pending[signals[i].id()]
		short := "rewound|" + signals[i].own()
		if !signals[i].Rewound.IsZero() { // the message that left the fingerprint is gone: this one leaves its key, as it has no words
			next[short] = superviseFingerprint{Hash: signals[i].Key, At: now.UTC(), Todo: signals[i].Todo}
			out, kept, outKeys = append(out, entry), append(kept, signals[i]), append(outKeys, "")
			continue
		}
		again := signals[i].Key != "" && next[short].Hash == signals[i].Key && !current.Untold // after that window, still without the words
		if again && window > 0 && now.Sub(next[short].At) < window {
			continue
		}
		key, hash := digestFingerprint(entry, signals[i])
		seen, ok := next[key]
		if g := signals[i]; g.Kind == sigAllStopped {
			known, currentOwner, migrated := supervisequeue.StopKnown(next, g.Todo, g.Key, key, hash, g.Recipient, undelivered, current.Untold, readFingerprint)
			upgraded = upgraded || migrated
			if known {
				continue
			}
			ok = ok && currentOwner
		}
		if ok && isTurnScopedReport(signals[i]) {
			if directiveAt := scoped.Cutoff(); !directiveAt.IsZero() && signalTurnTime(signals[i]).After(directiveAt) && !seen.At.After(directiveAt) {
				ok = false
			}
		}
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
		bound := seen.Stale || seen.Todo != "" && (!seen.Routine || !policy.Enabled)
		if ok && seen.Hash == hash && !current.Untold && supervisequeue.Duplicate(signals[i].Key, current.Key, seen.Key, current.PendingPredecessors, undelivered, seen.Permanent, bound, policy.Enabled, now, seen.At, window) {
			if !seen.Permanent || seen.Key != "" {
				s.logf("supervise: signal deduplicated without delivery: todo=%s kind=%s key=%s seen_at=%s reserved_key=%q", signals[i].Todo, signals[i].Kind, signals[i].Key, seen.At.UTC().Format(time.RFC3339Nano), seen.Key)
			}
			continue
		}
		other := signals[i]
		other.Key += "'"
		otherKey, _ := digestFingerprint(entry, other)
		news := ok && seen.Hash != hash || !ok && otherKey != key // a kind that remembers each key apart was never told of this one
		onItsWay := func(q superviseSignal) bool { return !q.Rewound.IsZero() && q.sameAgent(signals[i]) }
		if again || !news && (current.Untold || slices.ContainsFunc(onWay, onItsWay)) { // the words are, or may be, those of the message that is gone
			entry, signals[i].Detail, signals[i].Rewound = entry.AfterRewind(), "", now.UTC() // also where it is written anew: in the queue, or put back
			next[short] = superviseFingerprint{Hash: signals[i].Key, At: now.UTC(), Todo: signals[i].Todo}
		} else if current.Untold { // news: nothing about it was rewound, also when it is put back or this manager ends
			signals[i].Untold = false
			s.updateSupervisePending(func(pending map[string]superviseSignal) {
				if cur := pending[signals[i].id()]; cur.Key == signals[i].Key {
					cur.Untold = false
					pending[cur.id()] = cur
				}
			})
		}
		id := [2]string{key, hash}
		if _, ok := b.resuming[id]; ok && delivery != digestDelivery {
			continue
		}
		if resuming {
			if slices.Contains(resumingIDs, id) {
				continue
			}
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
		if signals[i].Kind == sigAllStopped {
			latest := maxTime(next[supervisequeue.ReceiptSlot(signals[i].Todo, signals[i].Recipient)].At, b.lastStopReservation)
			fingerprint.At = supervisequeue.NextReservation(now, maxTime(seen.At, next[supervisequeue.AssignmentSlot(signals[i].Todo)].At), latest)
			b.lastStopReservation = fingerprint.At
			signals[i].Generation = fingerprint.At
		}
		next[key] = fingerprint
		if g, turnKey := signals[i], scoped.SiblingKey(); turnKey != "" {
			prevInBatch, exists := batchTurn[turnKey]
			turnKind, turnAt := scoped.BatchMark(g.Kind, now, prevInBatch.Hash, prevInBatch.At, exists)
			fp := superviseFingerprint{Hash: turnKind, At: turnAt, Todo: g.Todo}
			batchTurn[turnKey], next[turnKey] = fp, fp
		}
		out, kept, outKeys = append(out, entry), append(kept, signals[i]), append(outKeys, key)
	}
	if len(dir) > 0 && dir[0] != nil && delivery == digestDelivery && len(out) > 0 && cfg.SupervisionDirectionDenoise != nil && *cfg.SupervisionDirectionDenoise &&
		supervisequeue.ResolveDirectionScope(dir[0].To(), cfg.Main, cfg.BackgroundSupervisor, dir[0].To(), true, s.supervisionRoleOf(ctx, dir[0].To()).IsLeader()) != "" {
		out, kept, _ = supervisequeue.ApplyDirectionDenoiseFor(dir[0], out, kept, outKeys, now, dirWindow, previous, next,
			func(f superviseFingerprint) string { return f.Hash }, func(f superviseFingerprint) string { return f.Key }, func(f superviseFingerprint) time.Time { return f.At },
			func(hash, token string, at time.Time) superviseFingerprint {
				return superviseFingerprint{Hash: hash, At: at, Key: token}
			},
			func(e prompts.SuperviseEntry, g superviseSignal) supervisequeue.DirectionNotice {
				t, ok := s.todoNow(g.Todo)
				return supervisequeue.DescribeDirectionNotice(supervisequeue.ResolveDirectionScope(dir[0].To(), cfg.Main, cfg.BackgroundSupervisor, t.DirectionID, ok, true), g.Todo, g.Kind, g.Report, supervisequeue.DirectionEntryContent(e, g.Detail), supervisequeue.DirectionSignalImmediate(g.Key, g.immediate(), g.digestAtOnce(), g.P0, g.Handoff, g.ParkWake, hasTodoDelivery(g), g.TaskResultID != "", g.BgJob != nil, g.supervisorFollowUp(), g.reportedBlock(), g.DeliveryAssociationPR != "", g.stalledShell != "", ok && supervisequeue.IsDirectionHighPriority(t.Priority)), g.At, g.Key)
			}, supervisequeue.AnnotateDirectionEntry)
	}
	if len(blocked) > 0 {
		if eligible != nil {
			*eligible = supervisequeue.Excluding(*eligible, blocked, signalIdentity)
		}
		s.restoreDigest(blocked, time.Time{}, time.Time{})
	}
	if resuming {
		return out, kept, supervisequeue.ClaimResume(&b.resuming, resumingIDs), nil
	}
	if len(out) == 0 && !upgraded {
		return nil, nil, func() {}, nil
	}
	rollback, err := history.Reserve(ctx, next, s.logf)
	if err != nil {
		return nil, signals, nil, err
	}
	return out, kept, rollback, nil
}

type dedupChange struct {
	confirmed bool // delivery has happened even if the store rejects the ACK
	cached    bool // a routine pruning pass can reuse this manager's history
}

// Under dedupMu, retain confirmed sends locally even if the save fails.
func (s *Service) updateDedupLocked(ctx context.Context, operation dedupChange, change func(map[string]superviseFingerprint)) error {
	return supervisequeue.ChangeHistory(ctx, s.store(), &s.tasks.turns.judging, superviseDedupKey, &s.supervise.dedup, operation.cached, operation.confirmed, change)
}

func (s *Service) ackSupervisionDedupLocked(ctx context.Context, signals []superviseSignal, rendered ...map[[2]string]string) {
	if len(signals) == 0 {
		return
	}
	err := s.updateDedupLocked(ctx, dedupChange{confirmed: true}, func(next map[string]superviseFingerprint) {
		supervisequeue.AckDirectionSignals(next, signals, func(g superviseSignal) string { return supervisequeue.DirectionReservationToken(g.Todo, g.Key) }, func(f superviseFingerprint) string { return f.Key }, func(f superviseFingerprint) superviseFingerprint { f.Key = ""; return f }, func(f superviseFingerprint) time.Time { return f.At })
		for _, g := range signals {
			if hasTodoDelivery(g) {
				continue
			}
			stable := g.Kind == sigAllStopped || g.Kind == sigStaleTodo || g.matterWake() || g.BgJob != nil || g.Kind == sigAcceptanceRecheck || g.Kind == sigReport && strings.HasPrefix(g.Key, "missing-delivery-pr:") || g.TaskResultID != "" || g.Kind == sigAdmissionWait || g.Kind == sigAgentSendReplies || g.Kind == sigPRConflict || g.Kind == sigDraftPR || g.Kind == sigPRMerged || g.Kind == sigNeedsUserExternalInfo || g.Kind == sigOutageRecovery || g.Kind == sigTopicFollowup ||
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
			if g.Kind == sigAllStopped {
				supervisequeue.Confirm(next, leaderEvent(g), g.leaderReceipt, readFingerprint, stampStop)
				continue
			}
			if seen, ok := next[key]; ok && seen.Key != "" && seen.Key == g.Key {
				seen.Key = ""
				next[key] = seen
			}
		}
	})
	s.tasks.turns.judging.LogErr(err, s.logf, "supervise: could not persist delivery acknowledgment: %v")
}

// Retire only the unsent stretch under dedupMu.
func (s *Service) settleStaleStops(moot []superviseSignal) []superviseSignal {
	return slices.DeleteFunc(moot, func(g superviseSignal) bool {
		if g.Kind != sigAllStopped {
			return false
		}
		s.ackSupervisePending([]superviseSignal{g})
		b := &s.supervise
		b.mu.Lock()
		defer b.mu.Unlock()
		b.forgetToldLocked(g)
		return true
	})
}

// Only an untried withdrawal can release a queued reservation.
func (s *Service) forgetSupervision(ctx context.Context, signals []superviseSignal, web string) error {
	_, err := s.releaseSupervision(ctx, signals, web)
	return err
}

func (s *Service) releaseSupervision(ctx context.Context, signals []superviseSignal, web string) ([]superviseSignal, error) {
	var owned []superviseSignal
	err := s.updateDedupLocked(ctx, dedupChange{}, func(next map[string]superviseFingerprint) {
		for _, g := range signals {
			var entry prompts.SuperviseEntry
			if g.Kind != sigAllStopped && !g.externalPRReview() && !(g.Kind == sigIdle && g.Handoff) {
				lookup := g
				if lookup.Kind == sigReview {
					lookup.Recipient = ""
				}
				var ok bool
				if entry, ok = s.digestEntry(ctx, lookup, web); !ok {
					owned = append(owned, g)
					continue
				}
			}
			slot, _ := digestFingerprint(entry, g)
			seen := next[slot]
			if g.Kind == sigAllStopped && !g.ownsStop(seen) {
				continue
			}
			if seen.Key == g.Key {
				delete(next, slot)
			}
			owned = append(owned, g)
		}
	})
	return owned, err
}

// An obsolete idle no longer renders. Match its stored slot and generation before releasing it.
func (s *Service) forgetWithdrawnStops(ctx context.Context, stops []superviseSignal, rest ...superviseSignal) error {
	return s.updateDedupLocked(ctx, dedupChange{}, func(next map[string]superviseFingerprint) {
		for _, g := range rest {
			supervisequeue.ForgetTurnSiblings(next, g.Todo)
		}
		for i, g := range slices.Concat(stops, rest) {
			if g.Kind == sigAllStopped {
				key, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
				if seen := next[key]; supervisequeue.OwnsReservation(g.Key, hash, g.Generation, seen.Key, seen.Hash, seen.At) {
					delete(next, key)
					s.supervise.mu.Lock()
					s.supervise.forgetToldLocked(g)
					s.supervise.mu.Unlock()
				}
				continue
			}
			if i < len(stops) && g.Kind != sigIdle || g.Handoff || g.supervisorFollowUp() || g.BgJob != nil || g.TaskResultID != "" {
				continue // kinds whose fingerprint is not the agent's slot
			}
			maps.DeleteFunc(next, func(key string, seen superviseFingerprint) bool {
				return supervisequeue.MatchIdleSlot(key, seen.Key, g.Key, g.Todo, g.Machine, g.Session, g.Kind, g.Report, g.To)
			})
		}
	})
}

// Prune task-bound receipts when the task closes, independently of elapsed time.
func (s *Service) pruneAllStoppedDedup(ctx context.Context) {
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	err := s.updateDedupLocked(ctx, dedupChange{cached: true}, func(next map[string]superviseFingerprint) {
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		if !s.todos.loaded {
			return
		}
		maps.DeleteFunc(next, func(key string, seen superviseFingerprint) bool {
			todo := supervisequeue.BoundTask(seen.Todo, key, seen.Permanent, sigParkedSummary)
			task := s.todos.todos[todo]
			return todo != "" && (task == nil || task.DoneAt != nil)
		})
	})
	s.tasks.turns.judging.LogErr(err, s.logf, "supervise: cannot prune inactivity fingerprints: %v")
}

// Reopening a task allows a new readiness transition.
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
	err := s.updateDedupLocked(ctx, dedupChange{}, func(next map[string]superviseFingerprint) {
		key, _ := digestFingerprint(prompts.SuperviseEntry{}, superviseSignal{Todo: todoID, Kind: kind})
		delete(next, key)
	})
	s.tasks.turns.judging.LogErr(err, s.logf, "supervise: cannot clear %s deduplication entry for %s: %v", kind, todoID)
}

// An empty key targets a stale pending wake, including a row awaiting restoration. Preserve newer completions.
func (s *Service) retractSuperviseSignal(g superviseSignal) bool {
	b := &s.supervise
	b.mu.Lock()
	defer b.mu.Unlock()
	id := g.id()
	cur, pending := b.pending[id]
	if g.Key == "" {
		if pending {
			if _, valid := s.agentSendReplyStillValid(cur, false); valid {
				return true
			}
			g.Key = cur.Key
		} else {
			old, removed, ok := s.retractStaleSupervisePending(id)
			if !ok {
				s.logf("supervise: could not retract superseded %s signal", g.Kind)
			} else if removed {
				b.forgetToldLocked(old)
			}
			return ok
		}
	}
	if pending && cur.Key == g.Key {
		delete(b.pending, id)
		clearEmptyBatchBucketLocked(b, cur.batchTo)
	}
	b.forgetToldLocked(g)
	saved := s.updateSupervisePending(func(pending map[string]superviseSignal) {
		ackSupervisePendingLocked(pending, []superviseSignal{g})
	})
	if !saved {
		s.logf("supervise: could not retract superseded %s signal", g.Kind)
	}
	return saved
}

func (s *Service) retractStaleSupervisePending(id string) (stale superviseSignal, removed, ok bool) {
	err := s.superviseOutbox().Register(context.Background(), func(pending map[string]superviseSignal) bool {
		cur, waits := pending[id]
		if _, valid := s.agentSendReplyStillValid(cur, false); !waits || valid {
			return false
		}
		stale, removed = cur, true
		ackSupervisePendingLocked(pending, []superviseSignal{cur})
		return true
	})
	if err != nil {
		return superviseSignal{}, false, false
	}
	return stale, removed, true
}

// Put back each signal until backoff or turn end. Report whether a hold merits a log entry.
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
		signals = slices.DeleteFunc(slices.Clone(signals), func(g superviseSignal) bool { return !supervisionSignalAllowed(mode, g) })
	}
	b := &s.supervise
	b.mu.Lock()
	b.init()
	defer b.mu.Unlock()
	if b.last.Equal(at) {
		b.last = prev
	}
	now, delay := time.Now(), s.superviseTimings().urgent
	var urgent bool
	for _, g := range signals {
		if sent := b.sent[g.id()]; sent != "" && sent != g.Key && b.taken[g.id()] != g.Key {
			continue
		}
		b.forgetToldLocked(g)
		if _, valid := s.agentSendReplyStillValid(g, false); !valid {
			continue
		}
		var timed bool
		g.hold, timed = g.hold.Resume(now, delay)
		if g.Kind == sigAllStopped && !timed && !g.hold.Pending(now) {
			g.hold, timed = g.hold.Retry(now, delay), true
		}
		if cur, newer := b.pending[g.id()]; newer {
			cur = cur.over(g)
			switch {
			case g.Kind == sigReport && cur.Key != g.Key:
				cur = joinReports(g, cur)
			case g.Kind == sigInbox && cur.Key != g.Key:
				cur = joinInbox(g, cur)
			case g.Kind == sigOutageRecovery:
				cur = joinOutageRecovery(g, cur)
			case g.Kind == sigAllStopped && cur.Key != g.Key:
				continue // a newer observation won while the digest owned this key
			case cur.Key == g.Key:
				if cur.deadlineWake() && g.NotBefore.After(cur.NotBefore) {
					cur.NotBefore = g.NotBefore
				}
				cur = cur.mergeWait(g)
			}
			g = cur
		}
		urgent = urgent || !timed
		s.checkpointDigestLocked(g, now)
	}
	if urgent {
		s.retryDigestLocked(delay)
	} else {
		s.scheduleDigestLocked(now)
	}
}

// A failed checkpoint blocks only its own key until its write retry.
func (s *Service) checkpointDigestLocked(g superviseSignal, now time.Time) bool {
	b := &s.supervise
	if current := b.pending[g.id()]; g.Kind == sigAllStopped && current.Key == g.Key {
		g.PendingPredecessors = current.PendingPredecessors
	}
	g.retrySave = time.Time{}
	saved := (b.pendingLoaded || g.Kind != sigAllStopped) && s.updateSupervisePending(func(pending map[string]superviseSignal) {
		cur := pending[g.id()]
		if g.Kind == sigAllStopped && cur.Key != "" {
			if !supervisequeue.MayReplaceStop(g.Key, cur.Key, cur.PendingPredecessors, slices.Contains(g.PendingPredecessors, cur.Key)) {
				g = cur
				return
			}
			cur.hold = cur.hold.Take(now)
			g = g.mergeWait(cur)
		}
		pending[g.id()] = g
	})
	if isStop(g) {
		if saved {
			g = s.savedStop(g)
		} else {
			g.retrySave = time.Now().Add(s.superviseTimings().urgent)
		}
	}
	b.pending[g.id()] = g
	return saved
}

func (s *Service) ackLeaderSourceDedup(ctx context.Context, signals []superviseSignal) {
	var sources []superviseSignal
	for _, g := range signals {
		if g.Kind == sigAdmissionWait || g.Kind == sigTopicFollowup || g.Kind == sigAllStopped {
			g.leaderReceipt = isStop(g)
			sources = append(sources, g)
		}
	}
	s.ackSupervisionDedupLocked(ctx, sources)
}

func (s *Service) settlingOutbox(stage func(map[string]bool)) relay.Outbox[relayMsg, superviseSignal] {
	return relay.WithRecord(s.superviseOutbox(), s.legacyBackgroundTold().Record(), stage)
}

func recordStops(book map[string]bool, action string, list []superviseSignal, to string, msg relayMsg, target string) {
	supervisequeue.RecordBatch(book, action, list, leaderEvent, to, relayMsgID(to, msg), target, msg.At, msg.TriedAt, msg.DoubtedAt)
}

func (g superviseSignal) ownsStop(seen superviseFingerprint) bool {
	_, hash := digestFingerprint(prompts.SuperviseEntry{}, g)
	return supervisequeue.OwnsReservation(g.Key, hash, g.Generation, seen.Key, seen.Hash, seen.At)
}

func leaderEvent(g superviseSignal) supervisequeue.StopReceipt {
	if !isStop(g) {
		return supervisequeue.LeaderMember(g.Todo, g.id(), g.Key, g.retryEpoch)
	}
	return supervisequeue.StopEvent(g.Todo, g.Key, g.To, g.Recipient, g.Generation)
}

func signalTask(g superviseSignal) string { return g.Todo }
func isStop(g superviseSignal) bool       { return g.Kind == sigAllStopped }

func (s *Service) retrySupervisionSoon() {
	b := &s.supervise
	b.mu.Lock()
	b.init()
	s.retryDigestLocked(s.superviseTimings().urgent)
	b.mu.Unlock()
}

func queuedStops(queues map[string][]relayMsg) (snapshot supervisequeue.StopSnapshot) {
	for msg, list := range queuedSupervision(queues) {
		for _, g := range list {
			snapshot.Queued(leaderEvent(g), msg.to, msg.Withdrawn, msg.At, msg.TriedAt, msg.DoubtedAt)
		}
	}
	return snapshot
}

// Probe outside dedupMu and recheck ownership before committing.
func (s *Service) reconcileStops(parent context.Context) bool {
	fenced, unbind := s.writerLease.Bind(parent)
	defer unbind()
	ctx, cancel := context.WithTimeout(fenced, relayWriteTimeout)
	defer cancel()
	b := &s.supervise
	settled, err := supervisequeue.Reconcile(ctx, &b.dedupMu, &b.mu, &b.stopScans, s.legacyBackgroundTold(), queuedStops,
		func(ctx context.Context, attempt supervisequeue.StopReceipt, cursor *[2]int) bool {
			machine, session, isLeader, found := attempt.Probe(ctx, parseLeaderRef, func(to string) string {
				return s.directionMachine(ctx, s.settings(ctx), to)
			}, func(probe context.Context, machine, session, id, match string, at time.Time) bool {
				msg := relayMsg{Tool: superviseTool, From: superviseTool, OnceID: id, TriedAt: at, ScanFrom: cursor[0], ScanThrough: cursor[1]}
				ok, err := s.scanRelayWithin(probe, machine, session, &msg, match)
				cursor[0], cursor[1] = msg.ScanFrom, msg.ScanThrough
				return err == nil && ok
			})
			return found || isLeader && supervisequeue.ReplayLeader(ctx, s.legacyBackgroundTold(), &b.routingMu, attempt, session, leaderEvent, signalTask,
				func(list []superviseSignal) (bool, bool) {
					if !supervisionSignalsAllowed(s.supervisionMode(ctx), list) {
						return false, true
					}
					fresh, ready, retry := s.allStoppedBatch(ctx, list)
					if len(retry) > 0 {
						return false, false
					}
					for _, g := range ready {
						task, exists := s.todoNow(g.Todo)
						if !exists || task.closedForGood() {
							return false, true
						}
						lead, supervised, reachable := s.leaderSupervisor(task)
						if !reachable || lead.MachineID != machine || lead.SessionID != session {
							return false, !supervised || reachable
						}
						if _, valid, retry := s.digestEntryChecked(fresh, g, ""); !valid || retry {
							return false, !retry
						}
					}
					return true, true
				},
				func(params map[string]any, list []superviseSignal, out any) error {
					if list == nil {
						return supervisequeue.RetireLeader(ctx, machine, params, out, s.conversationParamsAvailable, s.callDevice)
					}
					return s.call(supervisionSourceContext(ctx, list), machine, DeviceSessionSendOnce, params, &todoNodeReceipt{})
				}, s.logf)
		}, func(records map[string]bool) supervisequeue.OpenReceipts {
			return supervisequeue.OpenLeaders(records, leaderEvent)
		},
		func(update func(map[string]superviseFingerprint)) error {
			return s.updateDedupLocked(ctx, dedupChange{}, update)
		}, readFingerprint, stampStop,
		func(todo, key string, at time.Time, deferred bool) bool {
			g := superviseSignal{Kind: sigAllStopped, Todo: todo, Key: key}
			if !deferred {
				b.forgetToldLocked(g)
				return true
			}
			return s.superviseOutbox().ReadWithin(ctx, func(_ map[string][]relayMsg, pending map[string]superviseSignal) {
				row := pending[g.id()]
				if ctx.Err() != nil || row.Key != key || !row.Generation.Equal(at) {
					return
				}
				if cur := b.pending[g.id()]; cur.Key != "" && (cur.Key != key || cur.Generation.After(at)) {
					return
				}
				b.init()
				b.forgetToldLocked(row)
				row.queuedCopy = false
				row.hold = row.hold.Retry(time.Now(), s.superviseTimings().urgent)
				b.pending[g.id()] = row
				s.armDigestLocked(row.hold.Due(row.NotBefore))
			})
		})
	if !settled {
		s.tasks.turns.judging.LogErr(err, s.logf, "supervise: retry stop settlement: %v")
		if ctx.Err() == nil {
			go s.retrySupervisionSoon()
		}
	}
	return settled
}

func stampStop(todo, key, hash string, at time.Time) superviseFingerprint {
	return superviseFingerprint{Todo: todo, Key: key, Hash: hash, At: at, Permanent: true}
}

func readFingerprint(f superviseFingerprint) (string, string, time.Time) { return f.Key, f.Hash, f.At }
