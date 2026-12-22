package driver

import (
	"sync"
	"testing"
	"time"

	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"
)

// TestRound2SnapshotScalarsRace is the P2-8 regression: projectSessions must
// copy mode/model/effort under d.mu instead of reading the live scalars after
// releasing it. Run under -race.
func TestRound2SnapshotScalarsRace(t *testing.T) {
	d, _ := newHandlerTestDriver(t)
	sid := "round2-snapshot-race"
	st := d.stateFor(sid)
	st.book = newSeqBook()
	d.mu.Lock()
	st.AppThread = "thread-round2-race"
	st.CWD = "/work"
	st.Mode = "plan"
	st.Model = "m-1"
	st.Effort = "high"
	st.owned = true
	d.mu.Unlock()

	stop := make(chan struct{})
	var writers, readers sync.WaitGroup

	// Writers mirror handleModes/startTurn: they mutate the scalars under
	// d.mu concurrently with projection.
	for w := 0; w < 4; w++ {
		writers.Add(1)
		go func(w int) {
			defer writers.Done()
			i := 0
			for {
				select {
				case <-stop:
					return
				default:
				}
				d.mu.Lock()
				st.Mode = []string{"plan", "auto", "default", "bypassPermissions"}[(i+w)%4]
				st.Model = "model-" + string(rune('a'+(i%5)))
				st.Effort = []string{"low", "medium", "high"}[i%3]
				st.book.adoptCount(int64(i + 1))
				d.mu.Unlock()
				i++
			}
		}(w)
	}

	// Readers exercise both the disk-overlay and live-only projection paths.
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for i := 0; i < 300; i++ {
				rows := d.projectSessions(nil)
				if rows == nil {
					t.Error("projectSessions returned nil rows")
					return
				}
			}
		}()
	}
	readers.Add(1)
	go func() {
		defer readers.Done()
		for i := 0; i < 300; i++ {
			if _, err := d.snapshotRows(); err != nil {
				t.Errorf("snapshotRows: %v", err)
				return
			}
		}
	}()

	readers.Wait()
	close(stop)
	writers.Wait()
}

func TestProjectSessionsPrefersNodeAliasStateOverDiscoveredCanonicalState(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	const (
		canonical = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		nodeID    = "node-alias-1"
	)
	writeHandlerRollout(t, home, canonical, []string{metaLine(canonical), msgLine("user", "hi")}, time.Time{})
	d.identity.Bind(nodeID, canonical, true, ownedAdopted)

	// Reproduces live state after tailDisk discovers the canonical rollout
	// (leaving an unowned state with empty scalars) and session.start later
	// resumes it under a Persona node alias with explicit model/effort/mode.
	discovered := d.stateFor(canonical)
	resumed := d.stateFor(nodeID)
	d.mu.Lock()
	discovered.AppThread = canonical
	resumed.AppThread = canonical
	resumed.Model = "gpt-5"
	resumed.Effort = "high"
	resumed.Mode = "plan"
	resumed.owned = true
	d.mu.Unlock()

	sessions, err := d.store.Scan()
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}

	// Run repeatedly so Go map iteration order cannot mask random overwrites.
	for i := 0; i < 64; i++ {
		rows := d.projectSessions(sessions)
		if len(rows) != 1 {
			t.Fatalf("iter %d: len(rows) = %d, want 1 (%+v)", i, len(rows), rows)
		}
		got := rows[0]
		if got.SessionID != nodeID {
			t.Fatalf("iter %d: SessionID = %q, want %q", i, got.SessionID, nodeID)
		}
		if got.Model != "gpt-5" || got.Effort != runtimesdk.DriverEffortHigh || got.PermissionMode != runtimesdk.DriverPermissionMode("plan") {
			t.Fatalf("iter %d: live overlay lost due to canonical state overwrite: model=%q effort=%q mode=%q", i, got.Model, got.Effort, got.PermissionMode)
		}
		if !got.StartedByPersona {
			t.Fatalf("iter %d: StartedByPersona = false, want true", i)
		}
	}
}

func TestProjectSessionsDeduplicatesCanonicalStateWithoutAppThread(t *testing.T) {
	d, home := newHandlerTestDriver(t)
	const (
		canonical = "11111111-2222-4333-8444-555555555555"
		nodeID    = "node-alias-2"
	)
	writeHandlerRollout(t, home, canonical, []string{metaLine(canonical), msgLine("user", "hi")}, time.Time{})
	d.identity.Bind(nodeID, canonical, true, ownedAdopted)

	// A state keyed by canonical without AppThread populated must not emit a
	// second phantom live-only "working" row alongside the aliased disk row.
	_ = d.stateFor(canonical)

	sessions, err := d.store.Scan()
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	rows := d.projectSessions(sessions)
	if len(rows) != 1 {
		t.Fatalf("len(rows) = %d, want 1 (duplicate phantom row emitted: %+v)", len(rows), rows)
	}
	if rows[0].SessionID != nodeID {
		t.Fatalf("SessionID = %q, want %q", rows[0].SessionID, nodeID)
	}
}
