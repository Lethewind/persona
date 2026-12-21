package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/reconcile"
)

const maxSettingCASAttempts = 16

var errRelayCASConflict = errors.New("conversation relay update kept conflicting")

func marshalCanonicalJSON(v any) []byte { return reconcile.MarshalCanonicalJSON(v) }
func settingJSONEqual(a, b any) bool    { return reconcile.SettingJSONEqual(a, b) }
func cloneViaJSON[T any](v T) T         { return reconcile.CloneViaJSON(v) }
func cloneRelayState(in relayState) relayState {
	out := cloneViaJSON(in)
	normalizeRelayStateMaps(&out)
	return out
}

func normalizeRelayStateMaps(rs *relayState) {
	if rs.Queue == nil {
		rs.Queue = map[string][]relayMsg{}
	}
	if rs.Hops == nil {
		rs.Hops = map[string]relayHop{}
	}
	if rs.Spawned == nil {
		rs.Spawned = map[string]spawnedConv{}
	}
	if rs.LegacyBackground == nil {
		rs.LegacyBackground = map[string]bool{}
	}
	if rs.SupervisePending == nil {
		rs.SupervisePending = map[string]superviseSignal{}
	}
}

func mergeMapDelta[V any](base, target, fresh map[string]V) map[string]V {
	return reconcile.MergeMapDelta(base, target, fresh, cloneViaJSON[V], func(a, b V) bool { return settingJSONEqual(a, b) })
}
func mergeRelayQueueSlice(conv string, base, target, fresh []relayMsg) []relayMsg {
	return reconcile.MergeRelayQueueSlice(base, target, fresh, cloneViaJSON[[]relayMsg], func(m relayMsg) string {
		if id := relayMsgID(conv, m); id != "" {
			return id
		}
		return string(marshalCanonicalJSON(m))
	}, func(a, b []relayMsg) bool { return settingJSONEqual(a, b) }, func(a, b relayMsg) bool { return settingJSONEqual(a, b) }, sameRelayHeadContent)
}
func mergeRelayQueueMapDelta(base, target, fresh map[string][]relayMsg) map[string][]relayMsg {
	return reconcile.MergeRelayQueueMapDelta(base, target, fresh, cloneViaJSON[[]relayMsg], func(a, b []relayMsg) bool { return settingJSONEqual(a, b) }, mergeRelayQueueSlice)
}
func mergeFanoutDelta(base, target, fresh map[string]map[string]time.Time) map[string]map[string]time.Time {
	return reconcile.MergeFanoutDelta(base, target, fresh, func(a, b time.Time) bool { return settingJSONEqual(a, b) })
}

// mergeRelayStateDelta replays only the per-key mutations from (base -> target) onto fresh.
func mergeRelayStateDelta(base, target, fresh relayState) relayState {
	normalizeRelayStateMaps(&fresh)
	out := relayState{
		DeploymentFailures:  mergeMapDelta(base.DeploymentFailures, target.DeploymentFailures, fresh.DeploymentFailures),
		CardWakes:           mergeMapDelta(base.CardWakes, target.CardWakes, fresh.CardWakes),
		Queue:               mergeRelayQueueMapDelta(base.Queue, target.Queue, fresh.Queue),
		Hops:                mergeMapDelta(base.Hops, target.Hops, fresh.Hops),
		SupervisePending:    mergeMapDelta(base.SupervisePending, target.SupervisePending, fresh.SupervisePending),
		LegacyBackground:    mergeMapDelta(base.LegacyBackground, target.LegacyBackground, fresh.LegacyBackground),
		Spawned:             mergeMapDelta(base.Spawned, target.Spawned, fresh.Spawned),
		Spoke:               mergeMapDelta(base.Spoke, target.Spoke, fresh.Spoke),
		Later:               mergeRelayQueueMapDelta(base.Later, target.Later, fresh.Later),
		LaterSends:          mergeMapDelta(base.LaterSends, target.LaterSends, fresh.LaterSends),
		Handed:              mergeMapDelta(base.Handed, target.Handed, fresh.Handed),
		Fanout:              mergeFanoutDelta(base.Fanout, target.Fanout, fresh.Fanout),
		SetupNotified:       mergeMapDelta(base.SetupNotified, target.SetupNotified, fresh.SetupNotified),
		ConsumedConclusions: mergeMapDelta(base.ConsumedConclusions, target.ConsumedConclusions, fresh.ConsumedConclusions),
	}
	normalizeRelayStateMaps(&out)
	return out
}

// commitRelayLocked persists candidate to assistant.relay using row-revision CAS when the store supports it.
// Caller must hold s.relays.mu and ensure s.relays.loaded is true.
func (s *Service) commitRelayLocked(ctx context.Context, candidate relayState) (relayState, error) {
	ls, base, target := s.relayLaterStore(), s.relays.persisted, cloneRelayState(candidate)
	if ls != nil {
		base.Later, base.LaterSends, target.Later, target.LaterSends = nil, nil, nil, nil
	}
	return s.commitRelayWithLocked(ctx, candidate.Later, candidate.LaterSends, target, func(fresh relayState) relayState {
		return mergeRelayStateDelta(base, target, fresh)
	})
}

// commitRelayUpdateLocked applies mutate directly to the latest relayState under row-revision CAS,
// re-running mutate on each fresh snapshot after a revision conflict so coalescing never drops wakes,
// clobbers TriedAt/DeliveryQueued, or reuses a sent once_id. Caller must hold s.relays.mu and b.loaded.
func (s *Service) commitRelayUpdateLocked(ctx context.Context, mutate func(*relayState)) (relayState, error) {
	b, ls := &s.relays, s.relayLaterStore()
	base, preTarget := b.persisted, cloneRelayState(b.st)
	if ls != nil {
		base.Later, base.LaterSends, preTarget.Later, preTarget.LaterSends = nil, nil, nil, nil
	}
	hasLocalDelta := !settingJSONEqual(base, preTarget)
	apply := func(src relayState) relayState { out := cloneRelayState(src); mutate(&out); return out }
	return s.commitRelayWithLocked(ctx, b.st.Later, b.st.LaterSends, apply(preTarget), func(fresh relayState) relayState {
		if hasLocalDelta {
			fresh = mergeRelayStateDelta(base, preTarget, fresh)
		}
		return apply(fresh)
	})
}

func (s *Service) commitRelayWithLocked(ctx context.Context, savedLater map[string][]relayMsg, savedLaterSends map[string]relayLaterSend, initial relayState, onConflict func(relayState) relayState) (relayState, error) {
	b, st, ls := &s.relays, s.store(), s.relayLaterStore()
	if st == nil {
		if ls != nil {
			initial.Later, initial.LaterSends = savedLater, savedLaterSends
		}
		b.st = initial
		return initial, nil
	}
	finish := func(cur relayState) relayState {
		b.persisted = cloneRelayState(cur)
		if ls != nil {
			cur.Later, cur.LaterSends = savedLater, savedLaterSends
		}
		b.st = cur
		return cur
	}
	cas, ok := st.(reconcile.SettingCASStore)
	if !ok {
		if err := st.PutSetting(ctx, relayKey, initial); err != nil {
			s.observeStoreWriteErr(err)
			return relayState{}, err
		}
		return finish(initial), nil
	}
	saved, newRev, err := reconcile.RunSettingCAS(ctx, cas, relayKey, maxSettingCASAttempts, b.rev, initial, s.observeStoreWriteErr, func(fresh relayState) (relayState, error) {
		normalizeRelayStateMaps(&fresh)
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
	}, errRelayCASConflict)
	if err != nil {
		return relayState{}, err
	}
	b.rev = newRev
	return finish(saved), nil
}
