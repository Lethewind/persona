package autopull

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type memSettingStore struct {
	mu      sync.Mutex
	vals    map[string][]byte
	readErr map[string]error
}

func newMemSettingStore() *memSettingStore {
	return &memSettingStore{vals: map[string][]byte{}, readErr: map[string]error{}}
}

func (m *memSettingStore) setReadErr(key string, err error) {
	m.mu.Lock()
	if err == nil {
		delete(m.readErr, key)
	} else {
		m.readErr[key] = err
	}
	m.mu.Unlock()
}

func (m *memSettingStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	err := m.readErr[key]
	raw, ok := m.vals[key]
	m.mu.Unlock()
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memSettingStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.vals[key] = raw
	m.mu.Unlock()
	return nil
}

func TestBookLoadFailureFailsClosedAndNeverOverwritesStore(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	st := newMemSettingStore()
	otherWake := base.Add(-2 * time.Hour)
	lead1Wake := base.Add(-1 * time.Hour)
	if err := st.PutSetting(ctx, ReplenishStateKey, replenishPersisted{
		Directions: map[string]replenishDirState{
			"lead1":      {LastWakeAt: lead1Wake, TodoIDs: []string{"t_old_1"}},
			"lead_other": {LastWakeAt: otherWake, TodoIDs: []string{"t_other_1"}, DeletedEvents: []time.Time{base.Add(-90 * time.Minute)}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var b Book
	st.setReadErr(ReplenishStateKey, errors.New("simulated db outage"))
	if b.EnsureReplenishLoaded(ctx, st, nil) {
		t.Fatal("EnsureReplenishLoaded must return false on store read failure")
	}
	// Recording events while unloaded must NOT overwrite Postgres state.
	b.RecordReplenishTodoCreated(ctx, st, nil, "lead1", "t_mem")
	b.RecordReplenishTodoDeleted(ctx, st, nil, NewDeletedTodoEvent("t_mem", ReplenishMarker, "lead1", "", "", false, false, nil, nil, time.Time{}, time.Time{}, time.Time{}), base)
	b.SaveReplenishState(ctx, st, nil)

	st.setReadErr(ReplenishStateKey, nil)
	var persisted replenishPersisted
	found, err := st.Setting(ctx, ReplenishStateKey, &persisted)
	if err != nil || !found {
		t.Fatalf("read durable state: found=%v err=%v", found, err)
	}
	if !persisted.Directions["lead_other"].LastWakeAt.Equal(otherWake) || !persisted.Directions["lead1"].LastWakeAt.Equal(lead1Wake) {
		t.Fatalf("unloaded save corrupted persisted state: %+v", persisted.Directions)
	}

	// Once store recovers, load merges in-memory and durable entries cleanly.
	if !b.EnsureReplenishLoaded(ctx, st, nil) {
		t.Fatal("EnsureReplenishLoaded must succeed after store recovery")
	}
	snap := b.replenishDirSnapshot("lead1")
	if !snap.LastWakeAt.Equal(lead1Wake) || len(snap.TodoIDs) != 2 || len(snap.DeletedEvents) != 1 {
		t.Fatalf("merged lead1 state mismatch: %+v", snap)
	}
	otherSnap := b.replenishDirSnapshot("lead_other")
	if !otherSnap.LastWakeAt.Equal(otherWake) {
		t.Fatalf("lead_other state lost on merge: %+v", otherSnap)
	}
}

func TestBookEvictionPruningPanicAndConcurrentRace(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	st := newMemSettingStore()

	var b Book
	b.SetNow(func() time.Time { return base })
	for i := 0; i < MaxBookEntries+5; i++ {
		ts := base.Add(time.Duration(i) * time.Second)
		id := fmt.Sprintf("dir_%03d", i)
		b.RecordWake(id, ts)
		b.RecordSweep(ts, assistantwire.SelfCheckAutopullNoReadyTodos, map[string]assistantwire.SelfCheckAutopullOutcome{id: assistantwire.SelfCheckAutopullNoReadyTodos})
		b.RecordReplenishWake(ctx, st, nil, id, ts)
	}
	wakes := b.LastWakeCopy()
	if len(wakes) != MaxBookEntries {
		t.Fatalf("lastWake len = %d, want %d", len(wakes), MaxBookEntries)
	}
	if _, ok := wakes["dir_000"]; ok {
		t.Fatal("oldest dir_000 should be evicted")
	}
	if _, ok := wakes[fmt.Sprintf("dir_%03d", MaxBookEntries+4)]; !ok {
		t.Fatal("newest dir should be retained")
	}

	// Prune inactive directions down to just the newest one.
	keepID := fmt.Sprintf("dir_%03d", MaxBookEntries+4)
	b.PruneCooldowns(ctx, st, nil, map[string]bool{keepID: true}, base.Add(time.Hour))
	snap := b.StatusSnapshot()
	if len(snap.lastWake) != 1 || len(snap.lastDirOutcome) != 1 {
		t.Fatalf("expected pruned maps to hold 1 active direction, got wake=%d dir=%d", len(snap.lastWake), len(snap.lastDirOutcome))
	}

	// Panicking clock inside BeginTick releases running flag.
	b.SetNow(func() time.Time { panic("boom") })
	func() {
		defer func() { _ = recover() }()
		_, _, _, _, _ = b.BeginTick()
	}()
	if b.Running() {
		t.Fatal("running flag must be cleared after panicking clock")
	}
	b.SetNow(func() time.Time { return base })

	// Concurrent reader/writer hammer under -race.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				switch idx % 3 {
				case 0:
					b.RecordWake(keepID, base)
					_ = b.StatusSnapshot()
				case 1:
					tid := fmt.Sprintf("t_%d_%d", idx, j)
					b.RecordReplenishTodoCreated(ctx, st, nil, keepID, tid)
					b.RecordReplenishTodoDeleted(ctx, st, nil, NewDeletedTodoEvent(tid, ReplenishMarker, keepID, "", "", false, false, nil, nil, time.Time{}, time.Time{}, time.Time{}), base)
				case 2:
					b.MarkQuietTurn("server", keepID, base)
					b.OnTurnWorking("server", keepID, false)
					b.OnTurnEndSeen("server", keepID, false)
					b.ClearStaleTurns("server", keepID)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestBookTurnMarkLifecycleNoLeak(t *testing.T) {
	night := time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)
	var b Book
	b.SetNow(func() time.Time { return night })

	// 1) Wake -> Working -> Done (!background): replenish clears immediately; quiet stays during doneDelay,
	//    then clears immediately if a new unrelated turn starts.
	b.MarkQuietTurn("server", "lead1", night)
	b.MarkReplenishTurn("server", "lead1", night)
	b.OnTurnWorking("server", "lead1", false)
	if !b.QuietTurnActive("server", "lead1") || !b.ReplenishTurnActive("server", "lead1") {
		t.Fatal("first Working edge must preserve both marks")
	}
	b.OnTurnEndSeen("server", "lead1", false)
	if b.ReplenishTurnActive("server", "lead1") {
		t.Fatal("OnTurnEndSeen (!background) must clear replenishTurns immediately")
	}
	if !b.QuietTurnActive("server", "lead1") {
		t.Fatal("quietTurns should remain active during doneDelay until settle or new turn")
	}
	b.OnTurnWorking("server", "lead1", false)
	if b.QuietTurnActive("server", "lead1") {
		t.Fatal("new non-autopull turn during doneDelay must clear stale quietTurns")
	}

	// 2) ClearStaleTurns (finishStale): clears ended mark, never clobbers freshly started autopull turn.
	b.MarkQuietTurn("server", "lead1", night)
	b.OnTurnEndSeen("server", "lead1", false)
	b.ClearStaleTurns("server", "lead1")
	if b.QuietTurnActive("server", "lead1") {
		t.Fatal("ClearStaleTurns must drop ended mark")
	}
	b.MarkQuietTurn("server", "lead1", night.Add(time.Minute))
	b.ClearStaleTurns("server", "lead1")
	if !b.QuietTurnActive("server", "lead1") {
		t.Fatal("ClearStaleTurns must not clobber a newly started non-ended mark")
	}

	// 3) Background-held turn: HoldQuietTurn / OnTurnEndSeen(background=true) survives WokeByTask continuation.
	b.MarkQuietTurn("server", "lead1", night)
	b.MarkReplenishTurn("server", "lead1", night)
	b.OnTurnWorking("server", "lead1", false)
	b.OnTurnEndSeen("server", "lead1", true)
	b.HoldQuietTurn("server", "lead1")
	b.OnTurnWorking("server", "lead1", true)
	if !b.QuietTurnActive("server", "lead1") || !b.ReplenishTurnActive("server", "lead1") {
		t.Fatal("WokeByTask continuation of background-held turn must preserve both marks")
	}
	b.OnTurnEndSeen("server", "lead1", false)
	if b.ReplenishTurnActive("server", "lead1") {
		t.Fatal("final non-background turn end must clear replenishTurns")
	}
	if !b.ConsumeQuietTurn("server", "lead1") || b.QuietTurnActive("server", "lead1") {
		t.Fatal("ConsumeQuietTurn must return true once and clear mark")
	}

	// 4) PruneGoneTurns drops marks for sessions missing from machine list without touching other machines.
	b.MarkQuietTurn("server", "lead1", night)
	b.MarkReplenishTurn("server", "lead1", night)
	b.MarkQuietTurn("other", "lead2", night)
	b.PruneGoneTurns("server", []proto.Session{{SessionID: "main1"}})
	if b.QuietTurnActive("server", "lead1") || b.ReplenishTurnActive("server", "lead1") {
		t.Fatal("PruneGoneTurns must prune unlisted session on server")
	}
	if !b.QuietTurnActive("other", "lead2") {
		t.Fatal("PruneGoneTurns must not touch other machines")
	}
}

func TestBookDeletedTodoPreservesOriginalCancelTime(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	cancelAt := base.Add(1 * time.Hour)
	deleteAt := base.Add(12 * time.Hour)
	st := newMemSettingStore()
	var b Book
	b.RecordReplenishTodoDeleted(ctx, st, nil, NewDeletedTodoEvent("t_old_cancel", ReplenishMarker, "lead1", "", "", false, true, &cancelAt, &cancelAt, time.Time{}, time.Time{}, time.Time{}), deleteAt)
	evs := b.ReplenishDeletedEvents("lead1")
	if len(evs) != 1 || !evs[0].Equal(cancelAt) {
		t.Fatalf("expected original cancel time %v, got %+v", cancelAt, evs)
	}
}

// The first sweep this process recorded stays the first, whatever is swept later; before any sweep there is none.
func TestBookKeepsTheFirstSweepTime(t *testing.T) {
	base := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	var b Book
	if at := b.StatusSnapshot().FirstSweepAt(); !at.IsZero() {
		t.Fatalf("first sweep before any sweep = %v", at)
	}
	b.RecordSweep(base, assistantwire.SelfCheckAutopullNoReadyTodos, nil)
	b.RecordGlobalSweep(base.Add(30*time.Minute), []string{"lead1"}, assistantwire.SelfCheckAutopullLeaderBusy)
	snap := b.StatusSnapshot()
	if !snap.FirstSweepAt().Equal(base) || !snap.LastSweepAt().Equal(base.Add(30*time.Minute)) {
		t.Fatalf("first sweep %v, last sweep %v, want %v and half an hour later", snap.FirstSweepAt(), snap.LastSweepAt(), base)
	}
}

func TestBookReplenishDirSnapshotConcurrentNoRace(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	var b Book
	// Seed initial tracked IDs and deleted events so the slices are non-empty before racing.
	for i := 0; i < 4; i++ {
		b.RecordReplenishTodoCreated(ctx, nil, nil, "lead1", fmt.Sprintf("todo_%d", i))
		ts := base.Add(time.Duration(1000-i) * time.Second)
		b.RecordReplenishTodoDeleted(ctx, nil, nil, NewDeletedTodoEvent(fmt.Sprintf("del_seed_%d", i), ReplenishMarker, "lead1", "", "", false, true, &ts, &ts, time.Time{}, time.Time{}, time.Time{}), base)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			// Descending timestamps force slices.SortFunc to mutate existing elements in place.
			ts := base.Add(time.Duration(500-i) * time.Second)
			b.RecordReplenishTodoDeleted(ctx, nil, nil, NewDeletedTodoEvent(fmt.Sprintf("del_%d", i), ReplenishMarker, "lead1", "", "", false, true, &ts, &ts, time.Time{}, time.Time{}, time.Time{}), base)
			b.RecordReplenishTodoCreated(ctx, nil, nil, "lead1", fmt.Sprintf("todo_new_%d", i))
		}
	}()

	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 400; i++ {
			_ = b.ReplenishDeletedEvents("lead1")
			_ = b.ReplenishTrackedTodoIDs("lead1")
		}
	}()

	close(start)
	wg.Wait()
}

func TestBookRecordSweepWithQuotaDefensiveCopyAndReset(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	reset := base.Add(time.Hour)
	var b Book

	in := &assistantwire.SelfCheckAutopullQuotaLimitDetail{
		Launcher: "relay",
		Model:    "provider/deprecated-model",
		ResetAt:  reset,
	}
	b.RecordSweepWithQuota(base, assistantwire.SelfCheckAutopullQuotaLimit, map[string]assistantwire.SelfCheckAutopullOutcome{
		"dir1": assistantwire.SelfCheckAutopullQuotaLimit,
	}, in)
	// Mutating caller input must not mutate stored detail.
	in.Model = "mutated"

	snap := b.StatusSnapshot()
	got := snap.LastQuotaLimitDetail()
	if got == nil || got.Launcher != "relay" || got.Model != "provider/deprecated-model" || !got.ResetAt.Equal(reset) {
		t.Fatalf("unexpected stored quota detail: %+v", got)
	}
	// Mutating snapshot copy must not mutate stored detail.
	got.Launcher = "other"
	if again := b.StatusSnapshot().LastQuotaLimitDetail(); again == nil || again.Launcher != "relay" {
		t.Fatalf("snapshot detail leaked internal pointer: %+v", again)
	}

	// Non-quota sweep clears detail to nil.
	b.RecordSweepWithQuota(base.Add(time.Minute), assistantwire.SelfCheckAutopullWoken, map[string]assistantwire.SelfCheckAutopullOutcome{
		"dir1": assistantwire.SelfCheckAutopullWoken,
	}, in)
	if cleared := b.StatusSnapshot().LastQuotaLimitDetail(); cleared != nil {
		t.Fatalf("expected nil quota detail after woken sweep, got %+v", cleared)
	}

	// Plain RecordSweep also clears detail.
	b.RecordSweepWithQuota(base.Add(2*time.Minute), assistantwire.SelfCheckAutopullQuotaLimit, nil, in)
	b.RecordSweep(base.Add(3*time.Minute), assistantwire.SelfCheckAutopullNoReadyTodos, nil)
	if cleared := b.StatusSnapshot().LastQuotaLimitDetail(); cleared != nil {
		t.Fatalf("expected nil quota detail after RecordSweep, got %+v", cleared)
	}
}

func TestBookMachinelessTurnMarksMatchOnCanonicalReadAndConsume(t *testing.T) {
	night := time.Date(2026, 12, 4, 23, 30, 0, 0, time.UTC)
	var b Book
	b.SetNow(func() time.Time { return night })

	b.MarkQuietTurn("", "lead1", night)
	b.MarkReplenishTurn("", "lead1", night)

	if !b.QuietTurnActive("server", "lead1") {
		t.Fatal("QuietTurnActive(server, lead1) missed machineless mark")
	}
	if !b.ReplenishTurnActive("server", "lead1") {
		t.Fatal("ReplenishTurnActive(server, lead1) missed machineless mark")
	}
	if !b.ConsumeQuietTurn("server", "lead1") {
		t.Fatal("ConsumeQuietTurn(server, lead1) dropped machineless mark while returning false")
	}
	if b.ConsumeQuietTurn("server", "lead1") || b.QuietTurnActive("", "lead1") {
		t.Fatal("ConsumeQuietTurn must clear machineless mark after consuming it")
	}

	// An expired machine-specific mark must not mask a fresher machineless mark.
	b.MarkQuietTurn("server", "lead2", night.Add(-2*TurnHoldMax))
	b.MarkQuietTurn("", "lead2", night)
	if !b.QuietTurnActive("server", "lead2") {
		t.Fatal("QuietTurnActive(server, lead2) masked fresh machineless mark behind expired machine mark")
	}
	if !b.ConsumeQuietTurn("server", "lead2") {
		t.Fatal("ConsumeQuietTurn(server, lead2) masked fresh machineless mark behind expired machine mark")
	}
}

func TestBookRecoveryLoadFlushesMergedPreLoadReplenishState(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)
	st := newMemSettingStore()
	oldWake := base.Add(-2 * time.Hour)
	if err := st.PutSetting(ctx, ReplenishStateKey, replenishPersisted{
		Directions: map[string]replenishDirState{
			"lead1": {LastWakeAt: oldWake, TodoIDs: []string{"t_old_1"}},
		},
	}); err != nil {
		t.Fatal(err)
	}

	var b Book
	st.setReadErr(ReplenishStateKey, errors.New("simulated db outage"))
	b.RecordReplenishTodoCreated(ctx, st, nil, "lead1", "t_mem")
	b.RecordReplenishWake(ctx, st, nil, "lead2", base)

	st.setReadErr(ReplenishStateKey, nil)
	if !b.EnsureReplenishLoaded(ctx, st, nil) {
		t.Fatal("EnsureReplenishLoaded must succeed after store recovery")
	}

	var persisted replenishPersisted
	found, err := st.Setting(ctx, ReplenishStateKey, &persisted)
	if err != nil || !found {
		t.Fatalf("read persisted replenish state after recovery load: found=%v err=%v", found, err)
	}
	if got := persisted.Directions["lead1"].TodoIDs; len(got) != 2 || got[0] != "t_old_1" || got[1] != "t_mem" {
		t.Fatalf("persisted lead1 todo_ids = %v, want [t_old_1 t_mem]", got)
	}
	if got := persisted.Directions["lead2"].LastWakeAt; !got.Equal(base) {
		t.Fatalf("persisted lead2 last_wake_at = %v, want %v", got, base)
	}
}
