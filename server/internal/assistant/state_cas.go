package assistant

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/relay"
	"github.com/nwverse/persona/server/internal/assistant/deployverify/deploymentwake"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/reconcile/relayrows"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/db"
)

const maxSettingCASAttempts = 16

func marshalCanonicalJSON(v any) []byte { return reconcile.MarshalCanonicalJSON(v) }
func settingJSONEqual(a, b any) bool    { return reconcile.SettingJSONEqual(a, b) }
func cloneViaJSON[T any](v T) T         { return reconcile.CloneViaJSON(v) }
func cloneRelayState(in relayState) relayState {
	out := relayrows.CloneState(in)
	normalizeRelayStateMaps(&out)
	return out
}

func normalizeRelayStateMaps(rs *relayState) {
	writerlease.EnsureMap(&rs.Queue)
	writerlease.EnsureMap(&rs.Hops)
	writerlease.EnsureMap(&rs.Spawned)
	writerlease.EnsureMap(&rs.LegacyBackground)
	writerlease.EnsureMap(&rs.SupervisePending)
}

func mergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	return reconcile.MergeMapDelta(base, target, fresh, relayrows.CloneState[V], func(a, b V) bool { return settingJSONEqual(a, b) })
}
func relayQueueTier(m relayMsg) int { return relaypriority.QueueTier(m.Tool, m.Priority) }
func isRelayHeadPinned(m relayMsg) bool {
	return !m.TriedAt.IsZero() || !m.DoubtedAt.IsZero() || m.Withdrawn
}

// mergeRelayQueueSlice replays per-message additions, updates, and removals from (base -> target) onto fresh.
// targetHeadDraining preserves the selected in-flight head even before its first attempt timestamp is persisted.
func mergeRelayQueueSlice(conv string, base, target, fresh []relayMsg, targetHeadDraining, prioritized bool) []relayMsg {
	keyOf := func(m relayMsg) string {
		if id := relayMsgID(conv, m); id != "" {
			return id
		}
		return string(marshalCanonicalJSON(m))
	}
	return supervisequeue.MergeQueueSlice(base, target, fresh, keyOf, sameRelayValue, sameRelayHeadContent, isRelayHeadPinned, targetHeadDraining, relayQueueTier, prioritized)
}
func mergeRelayQueueMapDelta(base, target, fresh map[string][]relayMsg, draining map[string]bool, prioritized bool) map[string][]relayMsg {
	return supervisequeue.MergeQueueMapDelta(base, target, fresh, relayrows.CloneState[[]relayMsg], func(a, b []relayMsg) bool { return settingJSONEqual(a, b) }, func(id string, a, b, c []relayMsg) []relayMsg {
		return mergeRelayQueueSlice(id, a, b, c, draining[id], prioritized)
	})
}
func mergeFanoutDelta(base, target, fresh map[string]map[string]time.Time) map[string]map[string]time.Time {
	return reconcile.MergeFanoutDelta(base, target, fresh, func(a, b time.Time) bool { return a.Equal(b) })
}

// mergeRelayStateDelta replays only the per-key mutations from (base -> target) onto fresh and preserves active drain heads.
func mergeRelayStateDelta(base, target, fresh relayState, draining map[string]bool) relayState {
	normalizeRelayStateMaps(&fresh)
	out := relayState{
		DeploymentFailures:  mergeMapDelta(base.DeploymentFailures, target.DeploymentFailures, fresh.DeploymentFailures),
		CardWakes:           mergeMapDelta(base.CardWakes, target.CardWakes, fresh.CardWakes),
		Queue:               mergeRelayQueueMapDelta(base.Queue, target.Queue, fresh.Queue, draining, true),
		Hops:                mergeMapDelta(base.Hops, target.Hops, fresh.Hops),
		SupervisePending:    mergeMapDelta(base.SupervisePending, target.SupervisePending, fresh.SupervisePending),
		LegacyBackground:    mergeMapDelta(base.LegacyBackground, target.LegacyBackground, fresh.LegacyBackground),
		Spawned:             mergeMapDelta(base.Spawned, target.Spawned, fresh.Spawned),
		Spoke:               mergeMapDelta(base.Spoke, target.Spoke, fresh.Spoke),
		Later:               mergeRelayQueueMapDelta(base.Later, target.Later, fresh.Later, nil, false),
		LaterSends:          mergeMapDelta(base.LaterSends, target.LaterSends, fresh.LaterSends),
		Handed:              mergeMapDelta(base.Handed, target.Handed, fresh.Handed),
		Fanout:              mergeFanoutDelta(base.Fanout, target.Fanout, fresh.Fanout),
		KeptNotes:           relayrows.MergeSliceDelta(base.KeptNotes, target.KeptNotes, fresh.KeptNotes),
		SetupNotified:       mergeMapDelta(base.SetupNotified, target.SetupNotified, fresh.SetupNotified),
		ConsumedConclusions: mergeMapDelta(base.ConsumedConclusions, target.ConsumedConclusions, fresh.ConsumedConclusions),
	}
	out.SupervisePending = supervisequeue.MergePending(base.SupervisePending, target.SupervisePending, fresh.SupervisePending, out.SupervisePending,
		func(g superviseSignal) (string, []string, bool) {
			return g.Key, g.PendingPredecessors, g.Kind == sigAllStopped
		}, removeStopAncestors, sameStopOwner, func(old, local, current superviseSignal) superviseSignal {
			local = trimStopLineage(local, old.PendingPredecessors)
			if local.Key == current.Key {
				if local.To == old.To || current.To != old.To && current.To != "" {
					local.To, local.Recipient = current.To, current.Recipient
					local.hold = current.hold.Later(local.hold)
				}
				local.Generation = maxTime(local.Generation, current.Generation)
			}
			return local.over(current).mergeWait(current)
		})
	normalizeRelayStateMaps(&out)
	return out
}

type relayCheckpoint func(relayState, *int64) (bool, error)

// commitRelayLocked persists candidate to assistant.relay using row-revision CAS when the store supports it.
// Caller must hold s.relays.mu and ensure s.relays.loaded is true.
func (s *Service) commitRelayLocked(ctx context.Context, candidate relayState, checkpoint ...relayCheckpoint) (relayState, error) {
	ls, base, target := s.relayLaterStore(), s.relays.persisted, cloneRelayState(candidate)
	if ls != nil {
		base.Later, base.LaterSends, target.Later, target.LaterSends = nil, nil, nil, nil
	}
	return s.commitRelayWithLocked(ctx, candidate.Later, candidate.LaterSends, target, func(fresh relayState) relayState {
		return mergeRelayStateDelta(base, target, fresh, s.relays.sending.All())
	}, checkpoint...)
}

func (s *Service) commitRelayWithLocked(ctx context.Context, savedLater map[string][]relayMsg, savedLaterSends map[string]relayLaterSend, initial relayState, onConflict func(relayState) relayState, checkpoint ...relayCheckpoint) (relayState, error) {
	b, st, ls := &s.relays, s.store(), s.relayLaterStore()
	if st == nil {
		if ls != nil {
			initial.Later, initial.LaterSends = savedLater, savedLaterSends
		}
		b.st = initial
		return initial, nil
	}
	if len(checkpoint) > 0 && !b.rows.Engaged() {
		saved, err := checkpoint[0](initial, &b.rev)
		if err != nil {
			return relayState{}, err
		}
		if !saved {
			return relayState{}, relayrows.ErrConflict
		}
		b.persisted = initial
		return initial, nil
	}
	finish := func(cur relayState) relayState {
		b.persisted = cloneRelayState(cur)
		b.rows.SyncInFlight(&b.persisted)
		if ls != nil {
			cur.Later, cur.LaterSends = savedLater, savedLaterSends
		}
		b.st = cur
		return cur
	}
	cas, ok := st.(reconcile.SettingCASStore)
	if b.rows.Engaged() {
		cas, ok = &b.rows, true
	}
	if !ok {
		if err := st.PutSetting(ctx, relayKey, initial); err != nil {
			s.observeStoreWriteErr(err)
			return relayState{}, err
		}
		s.supervise.checkpointRev++
		return finish(initial), nil
	}
	saved, newRev, err := reconcile.RunSettingCAS(ctx, cas, relayKey, maxSettingCASAttempts, b.rev, initial, s.observeStoreWriteErr, func(fresh relayState) (relayState, error) {
		normalizeRelayStateMaps(&fresh)
		fresh = relayrows.KeepInFlight(&b.rows, fresh, b.st, b.mergeDelta)
		if ls != nil {
			if len(fresh.Later) > 0 || len(fresh.LaterSends) > 0 {
				var err error
				if savedLater, savedLaterSends, err = importLegacyRelayLater(ctx, s, ls, fresh.Later, fresh.LaterSends, savedLater, savedLaterSends); err != nil {
					return relayState{}, err
				}
			}
			fresh.Later, fresh.LaterSends = nil, nil
		}
		next := onConflict(fresh)
		if ls != nil {
			next.Later, next.LaterSends = nil, nil
		}
		return next, nil
	}, relayrows.ErrConflict)
	if err != nil {
		return relayState{}, err
	}
	b.rev = newRev
	return finish(saved), nil
}

func (s *Service) relayWriteCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(s.runCtx()), relayWriteTimeout)
}
func (b *relayBook) mergeDelta(base, target, cur relayState) relayState {
	return mergeRelayStateDelta(base, target, cur, b.sending.All())
}
func (s *Service) flushRelayLocked(ctx context.Context, checkpoint *superviseSignal, ids ...string) error {
	b := &s.relays
	if checkpoint != nil {
		g := *checkpoint
		g.retrySave = time.Time{} // a successful write consumes this process's save timer
		apply := func(rs *relayState) bool {
			normalizeRelayStateMaps(rs)
			p := s.superviseOutbox(rs).Record().Entries()
			old := p[g.id()]
			if !supervisequeue.MayReplaceStop(g.Key, old.Key, old.PendingPredecessors, slices.Contains(g.PendingPredecessors, old.Key)) {
				return false
			}
			p[g.id()] = g.mergeWait(old)
			return true
		}
		ok, _, err := relayrows.CommitOrFallback(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, g.To, true, true, apply, b.mergeDelta,
			func(ctx context.Context) (bool, error) {
				snapshot := cloneRelayState(b.st)
				if !apply(&snapshot) {
					return false, nil
				}
				_, err := s.commitRelayLocked(ctx, snapshot, func(candidate relayState, rev *int64) (bool, error) {
					return supervisequeue.Checkpoint(ctx, &b.mu, s.store(), relayKey, candidate, rev, &s.supervise.checkpointRev, &b.loaded, s.saveRelayBestEffortLocked)
				})
				return err == nil && apply(&b.st), err
			}, s.observeStoreWriteErr)
		if err == nil && !ok {
			return relayrows.ErrConflict
		}
		return err
	}
	err := b.rows.Unlocked(ctx, &b.mu, &b.st, &b.persisted, &b.loaded, ids...)
	if err != nil && !errors.Is(err, relayrows.ErrNotReady) {
		s.observeStoreWriteErr(err)
		s.logf("save conversation relay rows: %v", err)
	}
	return err
}
func (s *Service) saveRelayRowsLocked(ids ...string) {
	bound := s.boundWriterLease()
	ctx, cancel := s.relayWriteCtx()
	defer cancel()
	switch err := s.flushRelayLocked(ctx, nil, ids...); {
	case errors.Is(err, relayrows.ErrNotReady):
		s.saveRelayBestEffortLocked()
	case err != nil:
		s.scheduleRelayRetryLocked(bound, err)
	}
}

// relayStock stores the state for a message that tool of from puts into the queue (relay.Stock), with the wakes counted
// in sendFanout. bound is the writer lease the write runs under, read under the lock: one bound while the caller waited
// for the lock must not keep a failed write from being tried again.
type relayStock struct {
	relayReceiver
	from, tool string
	bound      *db.ManagerWriterLease
}

func (r *relayStock) QueueIn(st *relayState) []relayMsg           { return st.Queue[r.to] }
func (r *relayStock) SetQueueIn(st *relayState, queue []relayMsg) { relay.Put(&st.Queue, r.to, queue) }

func (r *relayStock) paced(change func(*relayState)) func(*relayState) {
	return func(st *relayState) {
		b := &r.s.relays
		supervisequeue.Left(b.holdsLocked(st), r.to, st.Queue[r.to], b.sentByLocked(r.to), false) // however the earlier ones left
		change(st)
	}
}
func (r *relayStock) whole(change func(*relayState)) func(*relayState) {
	return func(st *relayState) {
		r.paced(change)(st)
		st.Fanout = mergeFanoutDelta(r.s.relays.persisted.Fanout, r.s.sendFanout.Snapshot(r.now), st.Fanout)
	}
}
func (r *relayStock) Keep(change func(*relayState), why error) {
	r.whole(change)(&r.s.relays.st)
	r.retry(why)
}
func (r *relayStock) retry(why error) {
	r.s.observeStoreWriteErr(why)
	r.s.scheduleRelayRetryLocked(r.bound, why)
}
func (r *relayStock) Admit(change func(*relayState), must bool) error {
	s, b, applyWhole := r.s, &r.s.relays, r.whole(change)
	r.bound = s.boundWriterLease()
	ctx, cancel := s.relayWriteCtx()
	defer cancel()
	committed, usedFallback, err := relayrows.RunAdmit(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, r.to, r.tool == superviseTool, must,
		func(rs *relayState) bool {
			r.paced(change)(rs)
			if r.tool == "conversation_send" && r.from == r.to {
				relayrows.SyncSenderFanout(&rs.Fanout, b.persisted.Fanout, r.to, s.sendFanout.SenderWindow(r.to, r.now))
			}
			return true
		}, b.mergeDelta,
		func(fctx context.Context) error {
			ls, base, preTarget := s.relayLaterStore(), b.persisted, b.st
			if ls != nil {
				base.Later, base.LaterSends, preTarget.Later, preTarget.LaterSends = nil, nil, nil, nil
			}
			initial := cloneRelayState(preTarget)
			applyWhole(&initial)
			_, ferr := s.commitRelayWithLocked(fctx, b.st.Later, b.st.LaterSends, initial, func(fresh relayState) relayState {
				if !relayrows.StatesEqual(&base, &preTarget) {
					fresh = mergeRelayStateDelta(base, preTarget, fresh, b.sending.All())
				}
				applyWhole(&fresh)
				return fresh
			})
			if ferr == nil {
				b.retry.Clear()
			}
			return ferr
		},
		func(fb bool, rerr error) {
			if !fb {
				s.observeStoreWriteErr(rerr)
			}
			s.logf("save conversation relay: %v", rerr)
		}, r.retry)
	if committed && !usedFallback && r.tool == "conversation_send" && r.from != "" && r.from != r.to {
		relayrows.SyncSenderFanout(&b.st.Fanout, b.persisted.Fanout, r.from, s.sendFanout.SenderWindow(r.from, r.now))
		s.saveRelayRowsLocked(r.from)
	}
	return err
}
func (r *relayStock) Retire(change func(*relayState) bool, whole func()) (bool, error) {
	s, b := r.s, &r.s.relays
	r.bound = s.boundWriterLease()
	ctx, cancel := s.relayWriteCtx()
	defer cancel()
	return relayrows.RetireOrFallback(ctx, &b.rows, &b.mu, &b.st, &b.persisted, &b.loaded, r.to, r.tool == superviseTool, change,
		func(base, target, cur relayState) relayState { return mergeRelayStateDelta(base, target, cur, nil) }, whole, s.saveRelayLocked,
		func(err error) { s.observeStoreWriteErr(err); s.logf("save conversation relay rows: %v", err) }, r.retry)
}

// admitDeploymentWake queues msg for conversation to if deploymentwake.Admit lets failure key through. The failure table and
// the queue are saved in one write; when it fails both are as before (the relay's other upkeep in that write is not undone).
func (s *Service) admitDeploymentWake(ctx context.Context, cfg Settings, to, key string, msg relayMsg) (bool, error) {
	failures := relayRecord[time.Time]{&s.relays.st, func(st *relayState) *map[string]time.Time { return &st.DeploymentFailures }}
	admitted, err := relay.EnqueueNoted(ctx, relay.NewReceiver(&s.relays.mu, relayReceiver{s: s, to: to, now: msg.At}), failures,
		func(seen map[string]time.Time, _ []relayMsg) (next map[string]time.Time, _ relayMsg, enqueue, ok bool) {
			next, msg.OnceID, ok = deploymentwake.Admit(seen, key, msg.At)
			return next, msg, true, ok
		})
	if admitted {
		s.publish(ctx)
		s.drainIfIdle(ctx, s.directionMachine(ctx, cfg, to), to)
	}
	return admitted, err
}

// An undurable key must not occupy digestMu, dedupMu or the relay read
// lock while its write is outstanding. Recheck both snapshots on return.
func (s *Service) retryCheckpoint(g superviseSignal) {
	defer s.relays.endInflight()
	b, id := &s.supervise, g.id()
	ctx, unbind := s.writerLease.Bind(s.runCtx())
	defer unbind()
	ctx, cancel := context.WithTimeout(ctx, relayWriteTimeout)
	defer cancel()
	ok := false
	s.superviseOutbox().Read(ctx, func(_ map[string][]relayMsg, _ map[string]superviseSignal) {
		ok = s.flushRelayLocked(ctx, &g) == nil
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.saving, id)
	now := time.Now()
	if cur, exists := b.pending[id]; exists && cur.Key == g.Key && cur.Generation.Equal(g.Generation) && cur.retrySave.Equal(g.retrySave) {
		cur.retrySave = time.Time{}
		if !ok {
			cur.retrySave = now.Add(s.superviseTimings().urgent)
		} else {
			cur = s.savedStop(cur)
		}
		b.pending[id] = cur
	}
	s.scheduleDigestLocked(now)
}
