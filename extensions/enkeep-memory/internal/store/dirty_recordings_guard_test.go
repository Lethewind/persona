package store

import (
	"encoding/json"
	"fmt"
	"maps"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDirtyRecordingsClearGuardedAgainstConcurrentMarks(t *testing.T) {
	for _, split := range []bool{false, true} {
		name := "single_file"
		if split {
			name = "split_layout"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := Open(dir)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			st.S.DirtyRecordings = map[string]string{
				"rec-stale":            "kb.changed:metadata",
				"rec-concurrent-same":  "kb.changed:metadata",
				"rec-concurrent-state": "kb.changed:v1",
				"rec-stage3-redirty":   "kb.changed:v1",
			}
			if err := st.Save(); err != nil {
				t.Fatalf("initial Save: %v", err)
			}
			if split {
				if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
					t.Fatalf("MigrateToSplit: %v", err)
				}
			}

			st.Lock()
			snap := st.SnapshotDirtyRecordingsLocked()
			st.Unlock()

			// Concurrent durable mark arrives for rec-concurrent-same with the exact same reason string.
			if err := st.MarkRecordingsDirtyDurable(map[string]string{
				"rec-concurrent-same": "kb.changed:metadata",
			}); err != nil {
				t.Fatalf("MarkRecordingsDirtyDurable: %v", err)
			}

			// Concurrent direct state mutation updates rec-concurrent-state to a newer reason.
			st.Lock()
			st.S.DirtyRecordings["rec-concurrent-state"] = "kb.changed:v2"

			// Stage 2 clears rec-stage3-redirty while no concurrent mark has arrived for it yet.
			clearedStage2, preservedStage2 := st.ClearDirtyRecordingsLocked([]string{"rec-stage3-redirty"}, snap)
			if len(clearedStage2) != 1 || clearedStage2[0] != "rec-stage3-redirty" || len(preservedStage2) != 0 {
				st.Unlock()
				t.Fatalf("stage2 clear = (%v, %v), want ([rec-stage3-redirty], [])", clearedStage2, preservedStage2)
			}
			st.Unlock()

			// Later during Stage 3, rec-stage3-redirty receives a fresh kb.changed durable mark.
			if err := st.MarkRecordingsDirtyDurable(map[string]string{
				"rec-stage3-redirty": "kb.changed:v2",
			}); err != nil {
				t.Fatalf("MarkRecordingsDirtyDurable stage3: %v", err)
			}

			// Stage 5 clears non-admitted recordings and preserves late concurrent durable marks.
			st.Lock()
			cleared, preserved := st.ClearDirtyRecordingsLocked([]string{
				"rec-stale",
				"rec-concurrent-same",
				"rec-concurrent-state",
			}, snap)
			st.PreserveConcurrentDirtyRecordingsLocked(snap)
			err = st.Save()
			st.Unlock()
			if err != nil {
				t.Fatalf("commit Save: %v", err)
			}

			if len(cleared) != 1 || cleared[0] != "rec-stale" {
				t.Fatalf("cleared = %v, want [rec-stale]", cleared)
			}
			if len(preserved) != 2 {
				t.Fatalf("preserved = %v, want 2 concurrent entries", preserved)
			}
			if _, still := st.S.DirtyRecordings["rec-stale"]; still {
				t.Fatalf("rec-stale should be cleared in memory: %+v", st.S.DirtyRecordings)
			}
			for _, id := range []string{"rec-concurrent-same", "rec-concurrent-state", "rec-stage3-redirty"} {
				if st.S.DirtyRecordings[id] == "" {
					t.Fatalf("%s lost from in-memory DirtyRecordings: %+v", id, st.S.DirtyRecordings)
				}
			}

			side := st.DirtyRecordingsSidecar()
			if _, still := side["rec-stale"]; still {
				t.Fatalf("rec-stale leaked in sidecar: %+v", side)
			}
			for _, id := range []string{"rec-concurrent-same", "rec-concurrent-state", "rec-stage3-redirty"} {
				if side[id] == "" {
					t.Fatalf("%s lost from dirty-recordings sidecar: %+v", id, side)
				}
			}

			// Reload from disk to verify persistence across restart.
			reloaded, err := Open(dir)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			if _, still := reloaded.S.DirtyRecordings["rec-stale"]; still {
				t.Fatalf("rec-stale persisted after reload: %+v", reloaded.S.DirtyRecordings)
			}
			for _, id := range []string{"rec-concurrent-same", "rec-concurrent-state", "rec-stage3-redirty"} {
				if reloaded.S.DirtyRecordings[id] == "" {
					t.Fatalf("%s missing after reload: %+v", id, reloaded.S.DirtyRecordings)
				}
			}
		})
	}
}

func TestRunRecordingByKindSerializationAndProjection(t *testing.T) {
	// Empty RecordingByKind and RecordingKinds must be omitted from JSON (backward compatibility).
	emptyRun := &Run{ID: "daily-2026-09-01-1", Kind: "daily", Period: "2026-09-01", Counts: map[string]int{"passed": 1}}
	b, err := json.Marshal(emptyRun)
	if err != nil {
		t.Fatalf("marshal emptyRun: %v", err)
	}
	if strings.Contains(string(b), "recording_by_kind") {
		t.Fatalf("expected recording_by_kind to be omitted when empty, got %s", string(b))
	}
	emptyFunnel := Funnel{Chats: map[string]int{"rule->include": 1}, Tokens: map[string]int{"include": 100}, Admitted: 1, Sources: map[string]int{"chats": 1}}
	fb, err := json.Marshal(emptyFunnel)
	if err != nil {
		t.Fatalf("marshal emptyFunnel: %v", err)
	}
	if strings.Contains(string(fb), "recording_kinds") {
		t.Fatalf("expected recording_kinds to be omitted when empty, got %s", string(fb))
	}

	// Populated RecordingByKind survives deep cloning, ProjectState, and split-layout round-trip.
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	run := &Run{
		ID:      "daily-2026-09-02-1",
		Kind:    "daily",
		Period:  "2026-09-02",
		Started: "2026-09-02T00:00:00Z",
		Counts:  map[string]int{"passed": 3, "rejected": 4},
		RecordingByKind: map[string]*RecordingKindStats{
			"day": {
				Scanned:      1,
				Admitted:     1,
				Digested:     1,
				Passed:       2,
				Rejected:     1,
				RejectByCode: map[string]int{"IMPACT_OBJECT": 1},
			},
			"meeting": {
				Scanned:      2,
				Admitted:     2,
				Digested:     2,
				Passed:       1,
				Rejected:     3,
				RejectByCode: map[string]int{"NOT_ABOUT_OWNER": 3},
			},
		},
	}
	st.S.Runs = append(st.S.Runs, run)
	st.S.Funnel["2026-09-02"] = Funnel{
		Chats:          map[string]int{"D1_meeting->include": 3},
		Tokens:         map[string]int{"include": 300},
		Admitted:       3,
		Sources:        map[string]int{"recordings": 3},
		RecordingKinds: map[string]int{"day": 1, "meeting": 2},
	}

	proj := st.S.ReadProjection(time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC))
	proj.Runs[0].RecordingByKind["meeting"].RejectByCode["NOT_ABOUT_OWNER"] = 99
	proj.Funnel["2026-09-02"].RecordingKinds["meeting"] = 99
	if st.S.Runs[0].RecordingByKind["meeting"].RejectByCode["NOT_ABOUT_OWNER"] != 3 {
		t.Fatalf("ReadProjection shared RecordingByKind map with live state")
	}
	if st.S.Funnel["2026-09-02"].RecordingKinds["meeting"] != 2 {
		t.Fatalf("ReadProjection shared Funnel.RecordingKinds map with live state")
	}

	if err := st.Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	reloaded, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen split store: %v", err)
	}
	if len(reloaded.S.Runs) != 1 {
		t.Fatalf("reloaded runs = %d, want 1", len(reloaded.S.Runs))
	}
	gotDay := reloaded.S.Runs[0].RecordingByKind["day"]
	gotMeeting := reloaded.S.Runs[0].RecordingByKind["meeting"]
	if gotDay == nil || gotDay.Passed != 2 || gotDay.RejectByCode["IMPACT_OBJECT"] != 1 || gotDay.RejectByCode["NOT_ABOUT_OWNER"] != 0 {
		t.Fatalf("reloaded day stats mismatch: %+v", gotDay)
	}
	if gotMeeting == nil || gotMeeting.Scanned != 2 || gotMeeting.RejectByCode["NOT_ABOUT_OWNER"] != 3 {
		t.Fatalf("reloaded meeting stats mismatch: %+v", gotMeeting)
	}
	if got := reloaded.S.Funnel["2026-09-02"].RecordingKinds; got["day"] != 1 || got["meeting"] != 2 {
		t.Fatalf("reloaded funnel RecordingKinds mismatch: %+v", got)
	}
}

func TestDirtyRecordingsPass2ClearsPreviouslyPreservedWithoutCrossIDInterference(t *testing.T) {
	for _, split := range []bool{false, true} {
		name := "single_file"
		if split {
			name = "split_layout"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := Open(dir)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			st.S.DirtyRecordings = map[string]string{
				"rec-a": "kb.changed:v1",
			}
			if err := st.Save(); err != nil {
				t.Fatalf("initial Save: %v", err)
			}
			if split {
				if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
					t.Fatalf("MigrateToSplit: %v", err)
				}
			}

			// Pass 1: concurrent durable mark arrives for rec-a; pass preserves it and commits.
			st.Lock()
			snap1 := st.SnapshotDirtyRecordingsLocked()
			st.Unlock()

			if err := st.MarkRecordingsDirtyDurable(map[string]string{
				"rec-a": "kb.changed:v2",
			}); err != nil {
				t.Fatalf("pass 1 MarkRecordingsDirtyDurable: %v", err)
			}

			st.Lock()
			cleared1, preserved1 := st.ClearDirtyRecordingsLocked([]string{"rec-a"}, snap1)
			st.PreserveConcurrentDirtyRecordingsLocked(snap1)
			err = st.Save()
			st.Unlock()
			if err != nil {
				t.Fatalf("pass 1 Save: %v", err)
			}
			if len(cleared1) != 0 || len(preserved1) != 1 || preserved1[0] != "rec-a" {
				t.Fatalf("pass 1 clear = (%v, %v), want ([], [rec-a])", cleared1, preserved1)
			}

			// Aborted pass in between: ClearDirtyRecordingsLocked inside an aborted txn must
			// restore rec-a cleanly via ReloadFromDiskLocked without leaving stale recExtra.
			st.Lock()
			st.BeginTxn()
			snapAbort := st.SnapshotDirtyRecordingsLocked()
			_, _ = st.ClearDirtyRecordingsLocked([]string{"rec-a"}, snapAbort)
			st.AbortTxn()
			if err := st.ReloadFromDiskLocked(); err != nil {
				st.Unlock()
				t.Fatalf("ReloadFromDiskLocked: %v", err)
			}
			if st.S.DirtyRecordings["rec-a"] != "kb.changed:v2" {
				st.Unlock()
				t.Fatalf("after reload rec-a = %q, want kb.changed:v2", st.S.DirtyRecordings["rec-a"])
			}

			// Pass 2: clear rec-a while unrelated rec-other (and empty-reason rec-empty-reason)
			// trigger MarkRecordingsDirtyDurable. Global recSeq bump must NOT block rec-a clear.
			snap2 := st.SnapshotDirtyRecordingsLocked()
			st.Unlock()

			if err := st.MarkRecordingsDirtyDurable(map[string]string{
				"rec-other":        "kb.changed:other",
				"rec-empty-reason": "",
			}); err != nil {
				t.Fatalf("pass 2 MarkRecordingsDirtyDurable: %v", err)
			}

			st.Lock()
			cleared2, preserved2 := st.ClearDirtyRecordingsLocked([]string{"rec-a"}, snap2)
			st.PreserveConcurrentDirtyRecordingsLocked(snap2)
			err = st.Save()
			st.Unlock()
			if err != nil {
				t.Fatalf("pass 2 Save: %v", err)
			}
			if len(cleared2) != 1 || cleared2[0] != "rec-a" || len(preserved2) != 0 {
				t.Fatalf("pass 2 clear = (%v, %v), want ([rec-a], [])", cleared2, preserved2)
			}

			if _, still := st.S.DirtyRecordings["rec-a"]; still {
				t.Fatalf("rec-a leaked in memory DirtyRecordings: %+v", st.S.DirtyRecordings)
			}
			if st.S.DirtyRecordings["rec-other"] != "kb.changed:other" {
				t.Fatalf("rec-other missing in memory DirtyRecordings: %+v", st.S.DirtyRecordings)
			}
			if st.S.DirtyRecordings["rec-empty-reason"] != "changed" {
				t.Fatalf("rec-empty-reason = %q, want normalized \"changed\"", st.S.DirtyRecordings["rec-empty-reason"])
			}

			side := st.DirtyRecordingsSidecar()
			if _, still := side["rec-a"]; still {
				t.Fatalf("rec-a leaked in dirty-recordings sidecar: %+v", side)
			}
			if side["rec-other"] != "kb.changed:other" || side["rec-empty-reason"] != "changed" {
				t.Fatalf("sidecar missing concurrent entries: %+v", side)
			}

			reloaded, err := Open(dir)
			if err != nil {
				t.Fatalf("reopen after pass 2: %v", err)
			}
			if _, still := reloaded.S.DirtyRecordings["rec-a"]; still {
				t.Fatalf("rec-a resurrected after reopen: %+v", reloaded.S.DirtyRecordings)
			}
			if reloaded.S.DirtyRecordings["rec-other"] != "kb.changed:other" || reloaded.S.DirtyRecordings["rec-empty-reason"] != "changed" {
				t.Fatalf("reopened state missing concurrent entries: %+v", reloaded.S.DirtyRecordings)
			}
		})
	}
}

func TestDirtyRecordingsConcurrentMultiGoroutineStress(t *testing.T) {
	for _, split := range []bool{false, true} {
		name := "single_file"
		if split {
			name = "split_layout"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			st, err := Open(dir)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			st.S.DirtyRecordings = map[string]string{
				"rec-seed-0": "kb.changed:seed",
				"rec-seed-1": "kb.changed:seed",
			}
			if err := st.Save(); err != nil {
				t.Fatalf("initial Save: %v", err)
			}
			if split {
				if _, err := st.MigrateToSplit(SplitMigrateOptions{}); err != nil {
					t.Fatalf("MigrateToSplit: %v", err)
				}
			}

			var stop atomic.Bool
			var errMu sync.Mutex
			var firstErr error
			recordErr := func(err error) {
				if err == nil {
					return
				}
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}

			var wg sync.WaitGroup
			// 3 concurrent lock-free durable writers hammering MarkRecordingsDirtyDurable.
			for w := 0; w < 3; w++ {
				workerID := w
				wg.Add(1)
				go func() {
					defer wg.Done()
					for seq := 0; !stop.Load(); seq++ {
						id := fmt.Sprintf("rec-w%d-%d", workerID, seq%4)
						if err := st.MarkRecordingsDirtyDurable(map[string]string{
							id: fmt.Sprintf("kb.changed:w%d:%d", workerID, seq),
						}); err != nil {
							recordErr(err)
							return
						}
						if seq%4 == 0 {
							runtime.Gosched()
						}
					}
				}()
			}

			// 1 concurrent locked writer calling SaveDirtyRecordingsLocked.
			wg.Add(1)
			go func() {
				defer wg.Done()
				for seq := 0; !stop.Load(); seq++ {
					id := fmt.Sprintf("rec-locked-%d", seq%3)
					reason := fmt.Sprintf("kb.changed:locked:%d", seq)
					st.Lock()
					if st.S.DirtyRecordings == nil {
						st.S.DirtyRecordings = map[string]string{}
					}
					st.S.DirtyRecordings[id] = reason
					err := st.SaveDirtyRecordingsLocked(map[string]string{id: reason})
					st.Unlock()
					if err != nil {
						recordErr(err)
						return
					}
					runtime.Gosched()
				}
			}()

			// Main loop runs concurrent passes alternating Snapshot / Clear / Preserve / Save,
			// with a cross-goroutine sentinel mark guaranteed to land between Snapshot and Clear.
			const passes = 10
			sentinels := make([]string, 0, passes)
			for iter := 0; iter < passes; iter++ {
				sentinel := fmt.Sprintf("rec-sentinel-%d", iter)
				sentinels = append(sentinels, sentinel)

				st.Lock()
				if st.S.DirtyRecordings == nil {
					st.S.DirtyRecordings = map[string]string{}
				}
				st.S.DirtyRecordings[sentinel] = "kb.changed:pre"
				snap := st.SnapshotDirtyRecordingsLocked()
				candidates := make([]string, 0, len(st.S.DirtyRecordings))
				for id := range st.S.DirtyRecordings {
					candidates = append(candidates, id)
				}
				st.Unlock()

				// Fire sentinel mark from a separate goroutine while main holds no lock.
				doneSentinel := make(chan error, 1)
				go func() {
					doneSentinel <- st.MarkRecordingsDirtyDurable(map[string]string{
						sentinel: "kb.changed:concurrent",
					})
				}()
				runtime.Gosched()
				if err := <-doneSentinel; err != nil {
					stop.Store(true)
					wg.Wait()
					t.Fatalf("iter %d sentinel MarkRecordingsDirtyDurable: %v", iter, err)
				}

				st.Lock()
				_, preserved := st.ClearDirtyRecordingsLocked(candidates, snap)
				st.PreserveConcurrentDirtyRecordingsLocked(snap)
				err := st.Save()
				hasSentinelMem := st.S.DirtyRecordings[sentinel] != ""
				st.Unlock()
				if err != nil {
					stop.Store(true)
					wg.Wait()
					t.Fatalf("iter %d Save: %v", iter, err)
				}
				preservedSentinel := false
				for _, p := range preserved {
					if p == sentinel {
						preservedSentinel = true
						break
					}
				}
				if !preservedSentinel || !hasSentinelMem {
					stop.Store(true)
					wg.Wait()
					t.Fatalf("iter %d lost concurrent sentinel %s (preserved=%v hasMem=%v)", iter, sentinel, preservedSentinel, hasSentinelMem)
				}
			}

			stop.Store(true)
			wg.Wait()
			if firstErr != nil {
				t.Fatalf("concurrent writer error: %v", firstErr)
			}

			// Quiesced reconcile pass: mirror any late durable marks and save so memory,
			// sidecar, and reopened state converge to the exact same map.
			st.Lock()
			snapFinal := st.SnapshotDirtyRecordingsLocked()
			// Mirror any recExtra marks that landed right before writers exited.
			st.recMu.Lock()
			for id, reason := range st.recExtra {
				if strings.TrimSpace(id) != "" && strings.TrimSpace(reason) != "" {
					if st.S.DirtyRecordings == nil {
						st.S.DirtyRecordings = map[string]string{}
					}
					st.S.DirtyRecordings[id] = reason
				}
			}
			st.recMu.Unlock()
			st.PreserveConcurrentDirtyRecordingsLocked(snapFinal)
			if err := st.Save(); err != nil {
				st.Unlock()
				t.Fatalf("reconcile Save: %v", err)
			}
			memAfterReconcile := maps.Clone(st.S.DirtyRecordings)
			st.recMu.Lock()
			extraAfterReconcile := len(st.recExtra)
			st.recMu.Unlock()
			st.Unlock()
			if extraAfterReconcile != 0 {
				t.Fatalf("reconcile Save left %d stale recExtra entries", extraAfterReconcile)
			}

			sideAfterReconcile := st.DirtyRecordingsSidecar()
			if !maps.Equal(memAfterReconcile, sideAfterReconcile) {
				t.Fatalf("memory vs sidecar mismatch after reconcile:\nmem=%+v\nside=%+v", memAfterReconcile, sideAfterReconcile)
			}
			reopened1, err := Open(dir)
			if err != nil {
				t.Fatalf("reopen after reconcile: %v", err)
			}
			if !maps.Equal(memAfterReconcile, reopened1.S.DirtyRecordings) {
				t.Fatalf("memory vs reopened mismatch after reconcile:\nmem=%+v\nreopened=%+v", memAfterReconcile, reopened1.S.DirtyRecordings)
			}
			// Every sentinel marked concurrently must still be present or was only cleared in a later pass.
			lastSentinel := sentinels[len(sentinels)-1]
			if memAfterReconcile[lastSentinel] == "" {
				t.Fatalf("last concurrent sentinel %s missing after reconcile: %+v", lastSentinel, memAfterReconcile)
			}

			// Final drain pass: clear every remaining dirty recording and verify zero ghosts
			// remain in memory, sidecar, or after reopen.
			st.Lock()
			snapDrain := st.SnapshotDirtyRecordingsLocked()
			allIDs := make([]string, 0, len(st.S.DirtyRecordings))
			for id := range st.S.DirtyRecordings {
				allIDs = append(allIDs, id)
			}
			_, preservedDrain := st.ClearDirtyRecordingsLocked(allIDs, snapDrain)
			st.PreserveConcurrentDirtyRecordingsLocked(snapDrain)
			err = st.Save()
			remMem := len(st.S.DirtyRecordings)
			st.recMu.Lock()
			extraAfterDrain := len(st.recExtra)
			st.recMu.Unlock()
			st.Unlock()
			if err != nil {
				t.Fatalf("drain Save: %v", err)
			}
			if len(preservedDrain) != 0 || remMem != 0 || extraAfterDrain != 0 {
				t.Fatalf("drain pass left dirty entries: preserved=%v remMem=%d extra=%d", preservedDrain, remMem, extraAfterDrain)
			}
			if sideDrain := st.DirtyRecordingsSidecar(); len(sideDrain) != 0 {
				t.Fatalf("drain pass left sidecar entries: %+v", sideDrain)
			}
			reopened2, err := Open(dir)
			if err != nil {
				t.Fatalf("reopen after drain: %v", err)
			}
			if len(reopened2.S.DirtyRecordings) != 0 {
				t.Fatalf("drain pass ghost entries resurrected after reopen: %+v", reloadedDirty(reopened2))
			}
		})
	}
}

func reloadedDirty(st *Store) map[string]string {
	if st == nil || st.S == nil {
		return nil
	}
	return st.S.DirtyRecordings
}
