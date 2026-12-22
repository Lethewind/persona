package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentwait"
	"github.com/nwverse/persona/server/internal/assistant/dbpools"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	defaultWriterLeaseTTL            = 15 * time.Second
	defaultWriterLeaseRetry          = 250 * time.Millisecond
	writerLeaseWriteReclaimTimeout   = 250 * time.Millisecond
	defaultWriterLeaseReleaseTimeout = 3 * time.Second
	defaultShutdownDrainTimeout      = 5 * time.Second
	handoverMaxMapEntries            = 1024
	handoverDefaultMaxAge            = 24 * time.Hour
)

type managerWriterLeaseStore = dbpools.WriterLeaseStore

// settingRevisionCAS is the row-revision compare-and-set interface exposed by *db.DB and repositorystore.Store.
type settingRevisionCAS interface {
	SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error)
	CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error)
}

func writerLeaseHolderID(managerID string) string {
	return fmt.Sprintf("%s-%s", cmp.Or(managerID, "assistant"), randomHex(8))
}
func acquireManagerWriterLease(ctx context.Context, store managerWriterLeaseStore, holder string, ttl, retry time.Duration, logf func(string, ...any)) (*db.ManagerWriterLease, error) {
	lease, err := dbpools.AcquireWriterLease(db.Control(ctx), store.AcquireManagerWriterLease, holder, cmp.Or(ttl, defaultWriterLeaseTTL), cmp.Or(retry, defaultWriterLeaseRetry), logf)
	if err == nil {
		store.SetWriterLease(lease)
	}
	return lease, err
}
func startWriterLeaseRenewal(ctx context.Context, store managerWriterLeaseStore, lease *db.ManagerWriterLease, ttl time.Duration, onLost func(), logf func(string, ...any)) (func(), *dbpools.WriterLeaseFence) {
	return dbpools.RenewWriterLease(ctx, store.RenewManagerWriterLease, store.ReclaimManagerWriterLease, lease, cmp.Or(ttl, defaultWriterLeaseTTL), onLost, logf)
}
func releaseManagerWriterLease(store managerWriterLeaseStore, lease *db.ManagerWriterLease, logf func(string, ...any)) {
	dbpools.ReleaseWriterLease(store, lease, defaultWriterLeaseReleaseTimeout, logf)
}
func (s *Service) setWriterLeaseLostHandler(fn func()) { s.writerLease.SetOnLost(fn) }
func (s *Service) boundWriterLease() *db.ManagerWriterLease {
	if store, ok := s.store().(managerWriterLeaseStore); ok {
		return store.WriterLease()
	}
	return nil
}
func sameWriterLease(a, b *db.ManagerWriterLease) bool {
	return a != nil && b != nil && a.Holder == b.Holder && a.Token == b.Token && a.Epoch == b.Epoch
}
func (s *Service) observeStoreWriteErr(err error) {
	if !errors.Is(err, db.ErrWriterLeaseLost) || s.writerLease.InPlannedHandover() {
		return
	}
	if store, ok := s.store().(managerWriterLeaseStore); ok {
		dbpools.ObserveWriteLeaseErrPaused(s.runCtx(), store, store.WriterLease(), defaultWriterLeaseTTL, writerLeaseWriteReclaimTimeout,
			s.writerLease.RenewPaused(), s.writerLease.BeginReclaim, s.writerLease.EndReclaim, s.writerLease.LostOnce, s.writerLease.OnLost(), s.logf)
	}
}
func (s *Service) shutdownDrainBudget() time.Duration {
	return cmp.Or(s.shutdownDrain, defaultShutdownDrainTimeout)
}
func (s *Service) drainInflight(timeout time.Duration) bool {
	return drainServiceWork(s, timeout, true)
}
func drainServiceWork(s *Service, timeout time.Duration, stopping bool) bool {
	if stopping {
		s.stopping.Store(true)
	}
	b := &s.relays
	b.mu.Lock()
	for id, t := range b.holds {
		if t != nil {
			t.Stop()
		}
		delete(b.holds, id)
	}
	b.mu.Unlock()
	s.fleet.mu.Lock()
	for _, p := range s.fleet.interactions {
		p.stopReminderLocked() // keeps p.remindAt intact for card_reminders snapshot
	}
	s.fleet.mu.Unlock()
	s.supervise.mu.Lock()
	if stopping {
		s.supervise.stopped = true
	}
	if s.supervise.timer != nil {
		s.supervise.timer.Stop()
		s.supervise.timer, s.supervise.timerAt = nil, time.Time{}
	}
	s.supervise.mu.Unlock()
	timeout = cmp.Or(timeout, defaultShutdownDrainTimeout)
	stage1 := []func(){
		s.schedule().WaitInflight, s.relays.inflight.Wait, s.supervise.sentinelWg.Wait,
		func() { s.parkWatchSweep.Lock(); s.parkWatchSweep.Unlock() }, s.agentWaitWg.Wait, s.notifs.deliveryWG.Wait,
		s.tasks.turns.judging.Wait, s.tasks.turns.recover.Wait, s.tasks.outcomeRuns.Wait,
	}
	var stage2 []func()
	if stopping {
		stage1 = append(stage1, s.stopSuperviseTimers, s.approvals.Sends.Stop, func() { waitTaskTimers(s) })
		stage2 = []func(){s.waitInboxTaskTerminal}
	}
	if writerlease.DrainOrdered(timeout, stage1, stage2) {
		return true
	}
	s.logf("drain: timed out after %s waiting for in-flight work (%d scheduled task(s), %d relay handler(s) still running)",
		timeout, s.schedule().InflightCount(), s.relays.inflightCount.Load())
	return false
}
func resumeServiceAfterHandover(s *Service) {
	armRestoredCardReminders(s)
	s.rescheduleSupervision()
}
func newServiceHandoverController(store dbpools.HandoverLeaseStore, handoverStore writerlease.HandoverStore, sess *dbpools.WriterLeaseSession, bh *BusHub, svc *Service, devs Devices, holder string, logf func(string, ...any)) *dbpools.HandoverController {
	drainDevs := func(ctx context.Context) bool {
		if d, ok := devs.(interface{ DrainQueues(context.Context) bool }); ok {
			return d.DrainQueues(ctx)
		}
		return true
	}
	bcastDevs := func(ctx context.Context, msg assistantwire.ManagerHandover) int {
		if d, ok := devs.(interface {
			BroadcastHandover(context.Context, assistantwire.ManagerHandover) int
		}); ok {
			return d.BroadcastHandover(ctx, msg)
		}
		return 0
	}
	coord := dbpools.NewHandoverCoordinator(store, sess, &svc.writerLease, holder, defaultWriterLeaseTTL).
		WithLogf(logf).
		WithPoolProbe(func(ctx context.Context) error {
			_, err := handoverStore.Setting(ctx, db.ManagerWriterLeaseKey, &struct{}{})
			return err
		}).
		WithActiveAudioStreams(func() int { return svc.dictationSocket().ActiveSessions() + svc.calls.ActiveCount(time.Now()) }).
		WithHubNotifier(bh.SendManagerHandover).WithNodesNotifier(bcastDevs).
		WithDrainers(
			func(ctx context.Context) bool {
				return dbpools.WaitAtomicZero(ctx, &bh.answering) && dbpools.WaitAtomicZero(ctx, &svc.nodeAnswering)
			},
			func(ctx context.Context) bool { return dbpools.WaitAtomicZero(ctx, &bh.pending) },
			drainDevs,
			func(d time.Duration) bool { return drainServiceWork(svc, d, false) },
		).
		WithSnapshotHooks(
			func(ctx context.Context, succ, tb string) (int64, error) {
				return CaptureHandoverSnapshotWithTokens(ctx, svc, succ, tb)
			},
			func(ctx context.Context, gen int64) error {
				return HandoverRegistry(svc).MarkRolledBack(ctx, handoverStore, gen)
			},
		).
		WithResumeAfterAbort(func(context.Context) { resumeServiceAfterHandover(svc) })
	return dbpools.NewHandoverController(coord)
}

// HandoverRegistry returns s's Class-C handover snapshot registry, lazily registering all 8 participants.
func HandoverRegistry(s *Service) *writerlease.HandoverRegistry {
	reg := s.writerLease.Handover()
	reg.InitOnce(func() { registerHandoverParticipants(s, reg) })
	return reg
}

// CaptureHandoverSnapshot captures all 8 Class-C participants and writes the SHA-256 verified envelope to assistant.handover.
func CaptureHandoverSnapshot(ctx context.Context, s *Service) (int64, error) {
	return CaptureHandoverSnapshotWithTokens(ctx, s, "", "")
}

// CaptureHandoverSnapshotWithTokens captures all 8 Class-C participants along with one-time handover tokens.
func CaptureHandoverSnapshotWithTokens(ctx context.Context, s *Service, successorToken, takebackToken string) (int64, error) {
	st := s.store()
	if st == nil {
		return 0, nil
	}
	var epoch int64
	if l := s.boundWriterLease(); l != nil {
		epoch = l.Epoch
	}
	return HandoverRegistry(s).CaptureAndSaveWithTokens(ctx, st, epoch, s.build, successorToken, takebackToken, s.logf)
}

// RestoreHandoverSnapshot verifies and restores the latest valid generation from assistant.handover into s.
func RestoreHandoverSnapshot(ctx context.Context, s *Service) (int64, error) {
	st := s.store()
	if st == nil {
		return 0, nil
	}
	return HandoverRegistry(s).RestoreLatest(ctx, st, s.logf)
}

// ConfirmHandoverSnapshot marks generation gen confirmed in assistant.handover so it is not replayed on later crashes.
func ConfirmHandoverSnapshot(ctx context.Context, s *Service, gen int64) error {
	st := s.store()
	if st == nil || gen <= 0 {
		return nil
	}
	return HandoverRegistry(s).ConfirmGeneration(ctx, st, gen)
}

type handoverAgentTarget = agentwait.ReplyWakeHandoverTarget
type handoverAgentBatch = agentwait.ReplyWakeHandoverBatch
type handoverAgentWaits = agentwait.ReplyWakeHandover
type handoverCardReminder struct {
	Reminded bool
	RemindAt time.Time
}
type handoverStallRef struct{ Todo, Tag, Key, Machine, Session string }
type handoverHold struct {
	At                time.Time
	Machine, Relay    string
	Released, Visible bool
	Stalled           []handoverStallRef
}
type handoverPendingMeta struct {
	To, Urgency string
	Until       time.Time
}
type handoverFailSeen struct {
	At time.Time
	To string
}
type handoverWakeRec struct {
	Key string
	At  time.Time
	Seq uint64
}
type handoverSuperviseMem struct {
	Batch, Told, TodoTold map[string]time.Time
	Sent, Asks            map[string]string
	Interval              time.Duration
	Last, Outage          time.Time
	EndedHolds            map[string]handoverHold
	PendingMeta           map[string]handoverPendingMeta
	FailSeen              map[string]handoverFailSeen
	Wakes                 map[string]handoverWakeRec
}
type handoverOwnerTurn struct {
	Msg                      string
	At                       time.Time
	Working, SinceInput, Agy bool
}
type handoverRelayMem struct {
	Sent, A2A                          map[string][]time.Time
	Doubted, Failed, Woke, Quoted, Rnd map[string]time.Time
	MsgFail                            map[string]map[string]time.Time
	MsgBack                            map[string]map[string]time.Duration
	Gone, Perm                         map[string]int
	Wait                               map[string]bool
	Owner                              map[string]handoverOwnerTurn
	Announced                          []string
}
type handoverChannelPush struct {
	Answered, Notified map[string]time.Time
	StopSigs, Turns    []byte
}

func registerHandoverParticipants(s *Service, reg *writerlease.HandoverRegistry) {
	const lim = handoverMaxMapEntries
	reg.Register(writerlease.NewParticipant("schedule_mem", s.schedule().HandoverSnapshot, s.schedule().HandoverRestore))
	inboxSnap, inboxRestore := inboxTaskTermHandover(s)
	reg.Register(writerlease.NewParticipant("inbox_task_events", inboxSnap, inboxRestore))
	reg.Register(writerlease.NewParticipant("notif_followups", s.notifs.followups.HandoverSnapshot, s.notifs.followups.HandoverRestore))
	reg.Register(writerlease.NewParticipant("agent_send_waits", func(context.Context) (int, []byte, error) {
		now, w := time.Now(), &s.tasks.agentSendWaits
		w.mu.Lock()
		w.prune(now)
		handledRaw, herr := w.handled.HandoverSnapshot(now, agentSendWaitTTL, lim)
		batches := make(map[string]handoverAgentBatch, len(w.batches))
		for k, b := range w.batches {
			ts := make(map[string]handoverAgentTarget, len(b.targets))
			for r, t := range b.targets {
				ts[writerlease.PackTuple(r.MachineID, r.SessionID)] = agentwait.NewReplyWakeHandoverTarget(t.sentAt.UTC(), t.baselineUpdatedAt.UTC(), t.settledAt.UTC(), t.inputID, t.label, t.outcome, t.baselineRev, t.sawWorking, t.settled, t.wakeKey)
			}
			policy, bk := b.replyWake.Policy(), writerlease.PackTuple(k.Supervisor, k.TodoID)
			next := agentwait.NewReplyWakeHandoverBatch(ts, b.lastSentAt.UTC(), b.epoch, b.wakeKey, k.ReplyWake, policy.Interval(), b.replyWake.Deadline().UTC())
			if k.ReplyWake == agentwait.ReplyWakeImmediate {
				batches[bk] = next.WithPolicyBatches(batches[bk].PolicyBatches())
			} else {
				batches[bk] = batches[bk].WithPolicyBatch(next)
			}
		}
		w.mu.Unlock()
		if herr != nil {
			return 1, nil, herr
		}
		raw, err := writerlease.MarshalHandoverJSON(agentwait.NewReplyWakeHandover(writerlease.CapMap(batches, lim), handledRaw))
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var d handoverAgentWaits
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
			return err
		}
		now, w := time.Now(), &s.tasks.agentSendWaits
		w.mu.Lock()
		defer w.mu.Unlock()
		if err := w.handled.HandoverRestore(d.Handled(), now, agentSendWaitTTL); err != nil {
			return err
		}
		for bk, b := range d.Batches() {
			p, ok := writerlease.UnpackTuple(bk, 2)
			if !ok {
				p, ok = writerlease.UnpackTuple(bk, 3)
			}
			if !ok {
				continue
			}
			legacyMode, legacyKnown := agentwait.ReplyWakeImmediate, true
			if len(p) == 3 {
				legacyMode, legacyKnown = agentwait.ParseReplyWakeMode(p[2])
				if !legacyKnown {
					continue
				}
			}
			for _, current := range b.AllBatches() {
				key := agentSendWaitKey{Supervisor: p[0], TodoID: p[1], ReplyWake: current.ReplyWake()}
				if len(p) == 3 {
					key.ReplyWake = legacyMode
				}
				policy := agentwait.NewReplyWakePolicy(key.ReplyWake, current.ReplyWakeInterval())
				nb := &agentSendWaitBatch{targets: map[SessionRef]*agentSendWaitTarget{}, lastSentAt: current.LastAt(), epoch: current.Epoch(), wakeKey: current.WakeKey(),
					replyWake: agentwait.RestoreReplyWakeWindow(policy, current.ReplyWakeDue())}
				for tk, t := range current.Targets() {
					if tp, ok := writerlease.UnpackTuple(tk, 2); ok {
						nb.targets[SessionRef{MachineID: tp[0], SessionID: tp[1]}] = &agentSendWaitTarget{t.SentAt(), t.Input(), t.BaseRev(), t.BaseUpd(), t.Label(), t.Saw(), t.Set(), t.SetAt(), t.Outcome(), t.WakeKey()}
					}
				}
				w.handled.ObserveWakeKey(current.WakeKey())
				writerlease.SetMapEntry(&w.batches, key, nb)
			}
		}
		w.prune(now)
		return nil
	}))
	reg.Register(writerlease.NewParticipant("card_reminders", func(context.Context) (int, []byte, error) {
		now, out := time.Now(), map[string]handoverCardReminder{}
		reg.ForEachDeferredCardReminder(now, func(c string, rem bool, at time.Time) { out[c] = handoverCardReminder{rem, at.UTC()} })
		s.fleet.mu.Lock()
		for id, p := range s.fleet.interactions {
			if p != nil && !p.claimed && !p.graceEnded && (p.reminded || !p.remindAt.IsZero()) {
				out[id] = handoverCardReminder{p.reminded, p.remindAt.UTC()}
			}
		}
		s.fleet.mu.Unlock()
		raw, err := writerlease.MarshalHandoverJSON(writerlease.CapMap(out, lim))
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var in map[string]handoverCardReminder
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &in); err != nil {
			return err
		}
		now := time.Now()
		// Never start reminder timers inside Restore (Stage-A probation has zero side effects).
		for card, r := range in {
			s.fleet.mu.Lock()
			p, applied := s.fleet.interactions[card], false
			if p != nil && !p.claimed && !p.graceEnded && r.Reminded {
				p.reminded, p.remindAt, applied = true, time.Time{}, true
				p.stopReminderLocked()
			}
			s.fleet.mu.Unlock()
			if !applied {
				reg.StoreCardReminder(card, r.Reminded, r.RemindAt, now)
			}
		}
		return nil
	}))
	reg.Register(writerlease.NewParticipant("supervise_mem", func(context.Context) (int, []byte, error) {
		now, cut, b := time.Now(), time.Now().Add(-handoverDefaultMaxAge), &s.supervise
		pendingMeta := map[string]handoverPendingMeta{}
		reg.ForEachDeferredSuperviseMeta(now, func(k, to string, until time.Time, urg string) {
			pendingMeta[k] = handoverPendingMeta{to, urg, until.UTC()}
		})
		b.mu.Lock()
		d := handoverSuperviseMem{
			Batch: writerlease.PruneTimeMap(b.batch, cut, lim), Told: writerlease.PruneTimeMap(b.told, cut, lim), TodoTold: writerlease.PruneTimeMap(b.todoTold, cut, lim),
			Sent: writerlease.CapMap(b.sent, lim), Asks: writerlease.CapMap(b.asks, lim),
			Interval: b.batchInterval, Last: b.last.UTC(), Outage: b.lastOutageSince.UTC(),
			EndedHolds: map[string]handoverHold{}, PendingMeta: pendingMeta, FailSeen: map[string]handoverFailSeen{}, Wakes: map[string]handoverWakeRec{},
		}
		for k, h := range b.endedUncertainHolds {
			if h.active(now) {
				hh := handoverHold{h.At.UTC(), h.Machine, h.RelayID, h.PushReleased, h.Visible, make([]handoverStallRef, 0, len(h.Stalled))}
				for _, sr := range h.Stalled {
					hh.Stalled = append(hh.Stalled, handoverStallRef{sr.Todo, sr.Kind, sr.Key, sr.Machine, sr.Session})
				}
				d.EndedHolds[k] = hh
			}
		}
		for k, g := range b.pending {
			if g.batchTo != "" || !g.batchUntil.IsZero() || g.digestUrgency != "" {
				d.PendingMeta[k] = handoverPendingMeta{g.batchTo, g.digestUrgency, g.batchUntil.UTC()}
			}
		}
		for k, fs := range b.failSeen {
			if !fs.at.Before(cut) {
				d.FailSeen[k] = handoverFailSeen{fs.at.UTC(), fs.to}
			}
		}
		for k, iw := range b.investigationWakes {
			if !iw.at.Before(cut) {
				d.Wakes[k] = handoverWakeRec{iw.key, iw.at.UTC(), iw.seq}
			}
		}
		b.mu.Unlock()
		d.EndedHolds, d.PendingMeta = writerlease.CapMap(d.EndedHolds, lim), writerlease.CapMap(d.PendingMeta, lim)
		d.FailSeen, d.Wakes = writerlease.CapMap(d.FailSeen, lim), writerlease.CapMap(d.Wakes, lim)
		raw, err := writerlease.MarshalHandoverJSON(d)
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var d handoverSuperviseMem
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
			return err
		}
		now, cut, b, defMeta := time.Now(), time.Now().Add(-handoverDefaultMaxAge), &s.supervise, map[string]handoverPendingMeta{}
		b.mu.Lock()
		b.init()
		if d.Interval > 0 {
			b.batchInterval = d.Interval
		}
		if d.Last.After(b.last) {
			b.last = d.Last
		}
		if d.Outage.After(b.lastOutageSince) {
			b.lastOutageSince = d.Outage
		}
		writerlease.CopyMapInto(&b.batch, writerlease.PruneTimeMap(d.Batch, cut, lim))
		writerlease.CopyMapInto(&b.told, writerlease.PruneTimeMap(d.Told, cut, lim))
		writerlease.CopyMapInto(&b.todoTold, writerlease.PruneTimeMap(d.TodoTold, cut, lim))
		writerlease.CopyMapInto(&b.sent, d.Sent)
		w := &s.tasks.agentSendWaits
		w.mu.Lock()
		w.handled.ObserveWakeKeys(d.Sent)
		w.mu.Unlock()
		writerlease.CopyMapInto(&b.asks, d.Asks)
		for k, hh := range d.EndedHolds {
			h := supervisionHold{At: hh.At, Machine: hh.Machine, RelayID: hh.Relay, PushReleased: hh.Released, Visible: hh.Visible}
			for _, sr := range hh.Stalled {
				h.Stalled = append(h.Stalled, supervisionStallRef{sr.Todo, sr.Tag, sr.Key, sr.Machine, sr.Session})
			}
			if h.active(now) {
				writerlease.SetMapEntry(&b.endedUncertainHolds, k, h)
			}
		}
		for k, m := range d.PendingMeta {
			if g, ok := b.pending[k]; ok {
				g.batchTo, g.batchUntil, g.digestUrgency = m.To, m.Until, m.Urgency
				b.pending[k] = g
			} else {
				defMeta[k] = m
			}
		}
		for k, fs := range d.FailSeen {
			if !fs.At.Before(cut) {
				b.failSeen[k] = failSeen{fs.At, fs.To}
			}
		}
		for k, iw := range d.Wakes {
			if !iw.At.Before(cut) {
				writerlease.SetMapEntry(&b.investigationWakes, k, investigationWakeRecord{iw.Key, iw.At, iw.Seq})
			}
		}
		b.mu.Unlock()
		for k, m := range defMeta {
			reg.StoreSuperviseMeta(k, m.To, m.Until, m.Urgency, now)
		}
		return nil
	}))
	reg.Register(writerlease.NewParticipant("relay_mem", func(context.Context) (int, []byte, error) {
		cut, b := time.Now().Add(-handoverDefaultMaxAge), &s.relays
		b.mu.Lock()
		d := handoverRelayMem{
			Sent: writerlease.PackPairTimes(b.sent, cut, lim, 64), A2A: writerlease.PackPairTimes(b.a2aSent, cut, lim, 64),
			Doubted: writerlease.PruneTimeMap(b.doubted, cut, lim), Failed: writerlease.PruneTimeMap(b.failedAt, cut, lim),
			Woke: writerlease.PruneTimeMap(b.woke, cut, lim), Quoted: writerlease.PruneTimeMap(b.quoted, cut, lim), Rnd: writerlease.PruneTimeMap(b.roundsFrom, cut, lim),
			Gone: writerlease.CapMap(b.placeholderGone, lim), Perm: writerlease.CapMap(b.permanentFails, lim), Wait: writerlease.CapMap(b.placeholderWait, lim),
			MsgFail: writerlease.PruneNestedTimeMap(b.msgFailedAt, cut, 64, lim), MsgBack: writerlease.CapNestedMap(b.msgBackoff, 64, lim), Owner: map[string]handoverOwnerTurn{},
		}
		for k, ot := range b.ownerTurns {
			if !ot.at.Before(cut) {
				d.Owner[k] = handoverOwnerTurn{ot.clientMsgID, ot.at.UTC(), ot.working, ot.workingSinceInput, ot.agyStatusUnknown}
			}
		}
		if len(b.ownerNoticeAnnounced) > 0 {
			keys := slices.Sorted(maps.Keys(b.ownerNoticeAnnounced))
			d.Announced = keys[:min(len(keys), lim)]
		}
		b.mu.Unlock()
		d.Owner = writerlease.CapMap(d.Owner, lim)
		raw, err := writerlease.MarshalHandoverJSON(d)
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var d handoverRelayMem
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
			return err
		}
		cut, b := time.Now().Add(-handoverDefaultMaxAge), &s.relays
		b.mu.Lock()
		defer b.mu.Unlock()
		writerlease.UnpackPairTimes(&b.sent, d.Sent, cut)
		writerlease.UnpackPairTimes(&b.a2aSent, d.A2A, cut)
		writerlease.CopyMapInto(&b.doubted, writerlease.PruneTimeMap(d.Doubted, cut, lim))
		writerlease.CopyMapInto(&b.failedAt, writerlease.PruneTimeMap(d.Failed, cut, lim))
		writerlease.CopyMapInto(&b.woke, writerlease.PruneTimeMap(d.Woke, cut, lim))
		writerlease.CopyMapInto(&b.quoted, writerlease.PruneTimeMap(d.Quoted, cut, lim))
		writerlease.CopyMapInto(&b.roundsFrom, writerlease.PruneTimeMap(d.Rnd, cut, lim))
		writerlease.CopyMapInto(&b.placeholderGone, d.Gone)
		writerlease.CopyMapInto(&b.permanentFails, d.Perm)
		writerlease.CopyMapInto(&b.placeholderWait, d.Wait)
		writerlease.UnpackNestedTimeMap(&b.msgFailedAt, d.MsgFail, cut, 64)
		writerlease.CloneNestedMap(&b.msgBackoff, d.MsgBack)
		for k, ot := range d.Owner {
			if !ot.At.Before(cut) {
				writerlease.SetMapEntry(&b.ownerTurns, k, ownerTurn{ot.Msg, ot.At, ot.Working, ot.SinceInput, ot.Agy})
			}
		}
		for _, k := range d.Announced {
			writerlease.SetMapEntry(&b.ownerNoticeAnnounced, k, struct{}{})
		}
		return nil
	}))
	reg.Register(writerlease.NewParticipant("channel_and_push_mem", func(context.Context) (int, []byte, error) {
		now, cut := time.Now(), time.Now().Add(-handoverDefaultMaxAge)
		keep := func(at time.Time) bool { return !at.Before(cut) }
		s.chans.mu.Lock()
		ans, not := writerlease.PackMap2(s.chans.answered, keep, lim), writerlease.PackMap3(s.chans.notified, keep, lim)
		s.chans.mu.Unlock()
		sigsRaw, err := s.fleet.stopSigs.HandoverSnapshot()
		if err != nil {
			return 1, nil, err
		}
		s.fleet.mu.Lock()
		turns := s.fleet.turns
		s.fleet.mu.Unlock()
		var turnsRaw []byte
		if turns != nil {
			if turnsRaw, err = turns.HandoverSnapshot(now); err != nil {
				return 1, nil, err
			}
		}
		raw, err := writerlease.MarshalHandoverJSON(handoverChannelPush{ans, not, sigsRaw, turnsRaw})
		return 1, raw, err
	}, func(_ context.Context, ver int, raw []byte) error {
		var d handoverChannelPush
		if err := writerlease.UnmarshalHandoverJSON(ver, 1, raw, &d); err != nil {
			return err
		}
		now, cut := time.Now(), time.Now().Add(-handoverDefaultMaxAge)
		keep := func(at time.Time) bool { return !at.Before(cut) }
		s.chans.mu.Lock()
		writerlease.UnpackMap2(&s.chans.answered, d.Answered, keep)
		writerlease.UnpackMap3(&s.chans.notified, d.Notified, keep)
		s.chans.mu.Unlock()
		if err := s.fleet.stopSigs.HandoverRestore(d.StopSigs); err != nil {
			return err
		}
		if len(d.Turns) > 0 {
			return s.turnsBook().HandoverRestore(d.Turns, now)
		}
		return nil
	}))
}
