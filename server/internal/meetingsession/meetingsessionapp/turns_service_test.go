package meetingsessionapp_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsession"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
)

var appBase = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T, store *fakeStore, clock *fakeClock) *meetingsessionapp.Service {
	t.Helper()
	opts := []meetingsessionapp.Option{}
	if clock != nil {
		opts = append(opts, meetingsessionapp.WithClock(clock))
	}
	return meetingsessionapp.NewService(store, opts...)
}

func TestServiceTurnLifecycleAndRecovery(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	clock := newFakeClock(appBase)
	s := newTestService(t, store, clock)

	sentAt, err := s.TurnSent(ctx, "m1", "s1", "rec-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if !sentAt.Equal(appBase) {
		t.Fatalf("TurnSent returned %v, want %v", sentAt, appBase)
	}

	// Awaiting start: not yet a "now" turn but still running for tool refusal.
	if s.TurnNow("m1", "s1") {
		t.Error("TurnNow must be false before the turn is seen started")
	}
	if running, err := s.TurnRunning(ctx, "m1", "s1"); err != nil || !running {
		t.Fatalf("TurnRunning awaiting = %v, %v; want true, nil", running, err)
	}

	if !s.TurnStarted("m1", "s1", false) {
		t.Fatal("TurnStarted must report the begin")
	}
	if !s.TurnNow("m1", "s1") {
		t.Error("TurnNow must be true after start")
	}
	if running, _ := s.TurnRunning(ctx, "m1", "s1"); !running {
		t.Error("TurnRunning must be true after start")
	}

	if !s.TurnEnded("m1", "s1") {
		t.Fatal("TurnEnded must end the started turn")
	}
	if running, _ := s.TurnRunning(ctx, "m1", "s1"); running {
		t.Error("TurnRunning must be false after end")
	}
	// Repeated end is idempotent and still reports true.
	if !s.TurnEnded("m1", "s1") {
		t.Error("repeat TurnEnded must stay true")
	}

	// Recovery: a brand-new service over the same store reads the persisted started/ended state.
	recovered := newTestService(t, store, clock)
	if !recovered.TurnNow("m1", "s1") {
		t.Error("recovered service lost the started turn")
	}
	if running, _ := recovered.TurnRunning(ctx, "m1", "s1"); running {
		t.Error("recovered service must remember the end")
	}
}

func TestServiceTurnExpiryBoundaries(t *testing.T) {
	ctx := context.Background()

	t.Run("start window strict", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		s := newTestService(t, store, clock)
		if _, err := s.TurnSent(ctx, "m", "s", "r", false); err != nil {
			t.Fatal(err)
		}
		clock.Advance(10 * time.Minute) // exactly the window: survives
		if running, _ := s.TurnRunning(ctx, "m", "s"); !running {
			t.Fatal("turn exactly 10m old must survive the start window")
		}
		clock.Advance(time.Nanosecond) // one ns over: dropped
		if running, _ := s.TurnRunning(ctx, "m", "s"); running {
			t.Fatal("turn 10m+1ns awaiting must be swept away")
		}
	})

	t.Run("run max closes and persists an end", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		s := newTestService(t, store, clock)
		if _, err := s.TurnSent(ctx, "m", "s", "r", false); err != nil {
			t.Fatal(err)
		}
		s.TurnStarted("m", "s", false)

		clock.Advance(3 * time.Hour) // exactly max: still open
		if running, _ := s.TurnRunning(ctx, "m", "s"); !running {
			t.Fatal("turn exactly 3h open must survive")
		}
		clock.Advance(time.Nanosecond) // over: sweep records an end at now
		if running, _ := s.TurnRunning(ctx, "m", "s"); running {
			t.Fatal("turn over 3h must be closed by the sweep")
		}

		// The sweep closes the mark in memory; as in the legacy book the end is persisted with the next change.
		if _, err := s.TurnSent(ctx, "m", "next", "r", false); err != nil {
			t.Fatal(err)
		}
		var persisted map[string]map[string]any
		if err := json.Unmarshal(store.raw(meetingsessionapp.TurnsKey), &persisted); err != nil {
			t.Fatal(err)
		}
		row := persisted["m/s"]
		if row == nil || row["ended_at"] == nil {
			t.Fatalf("run-max close must ride along with the next save: %v", persisted)
		}
		if row["started"] != true {
			t.Fatalf("run-max close must keep started=true: %v", row)
		}
	})
}

func TestServiceTurnStoppedRestartFallback(t *testing.T) {
	ctx := context.Background()

	t.Run("terminal status after send ends", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		s := newTestService(t, store, clock)
		_, _ = s.TurnSent(ctx, "m", "s", "r", false)
		s.TurnStarted("m", "s", false)

		ended := s.TurnStopped("m", "s", meetingsession.StopStatusDone(), appBase.Add(2*time.Minute), false)
		if !ended {
			t.Fatal("a done row after send must end the turn")
		}
		if running, _ := s.TurnRunning(ctx, "m", "s"); running {
			t.Error("turn must be closed after TurnStopped")
		}
	})

	t.Run("row before send only ends after restart", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		s := newTestService(t, store, clock)
		_, _ = s.TurnSent(ctx, "m", "s", "r", false)
		s.TurnStarted("m", "s", false)

		oldRow := appBase.Add(-time.Hour)
		if s.TurnStopped("m", "s", meetingsession.StopStatusIdle(), oldRow, false) {
			t.Error("live observation with row time before send must not end")
		}
		if !s.TurnStopped("m", "s", meetingsession.StopStatusIdle(), oldRow, true) {
			t.Error("restarted observation must end regardless of row time")
		}
	})

	t.Run("non terminal status ignored", func(t *testing.T) {
		store, _ := newFakeStore(), newFakeClock(appBase)
		s := newTestService(t, store, nil)
		_, _ = s.TurnSent(ctx, "m", "s", "r", false)
		s.TurnStarted("m", "s", false)
		if s.TurnStopped("m", "s", meetingsession.StopStatusOther(), appBase.Add(time.Minute), false) {
			t.Error("other status must not end the turn")
		}
	})
}

func TestServiceUserSpokeAndPrompt(t *testing.T) {
	ctx := context.Background()
	store, clock := newFakeStore(), newFakeClock(appBase)
	s := newTestService(t, store, clock)
	_, _ = s.TurnSent(ctx, "m", "agent-s", "r", false)
	s.TurnStarted("m", "agent-s", false)

	// A persona turn is never cleared by a prompt.
	_, _ = s.TurnSent(ctx, "m", "persona-s", "r", true)
	s.TurnStarted("m", "persona-s", false)
	s.TurnPrompt("m", "persona-s", appBase.Add(time.Minute), true)
	if !s.TurnNow("m", "persona-s") {
		t.Error("persona turn must survive UserPromptSubmit")
	}

	// An agent prompt spooled after send clears.
	s.TurnPrompt("m", "agent-s", appBase.Add(time.Minute), true)
	if s.TurnNow("m", "agent-s") {
		t.Error("agent prompt after send must clear the open turn")
	}

	// UserSpoke drops another open agent mark.
	_, _ = s.TurnSent(ctx, "m", "agent2", "r", false)
	s.TurnStarted("m", "agent2", false)
	s.TurnUserSpoke("m", "agent2")
	if s.TurnNow("m", "agent2") {
		t.Error("UserSpoke must drop the open mark")
	}

	// An ended mark survives UserSpoke.
	_, _ = s.TurnSent(ctx, "m", "ended", "r", false)
	s.TurnStarted("m", "ended", false)
	s.TurnEnded("m", "ended")
	s.TurnUserSpoke("m", "ended")
	if !s.TurnNow("m", "ended") {
		t.Error("ended mark must survive UserSpoke for post-turn hooks")
	}
}

func TestServiceReadFailureIsConservative(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("settings unavailable")

	// Turn book unreadable: TurnRunning returns the error so the tool caller refuses; the bool reads default false.
	store := newFakeStore()
	store.failReads(meetingsessionapp.TurnsKey, boom)
	s := newTestService(t, store, newFakeClock(appBase))

	if running, err := s.TurnRunning(ctx, "m", "s"); err == nil || running {
		t.Fatalf("TurnRunning on read failure = %v, %v; want false, error", running, err)
	}
	if s.TurnNow("m", "s") {
		t.Error("TurnNow must default false on read failure")
	}
	if s.TurnStarted("m", "s", false) {
		t.Error("TurnStarted must default false on read failure")
	}
	if s.TurnEnded("m", "s") {
		t.Error("TurnEnded must default false on read failure")
	}
	if s.TurnStopped("m", "s", meetingsession.StopStatusDone(), appBase, false) {
		t.Error("TurnStopped must default false on read failure")
	}
	// These must not panic and must not allow anything.
	s.TurnUserSpoke("m", "s")
	s.TurnPrompt("m", "s", appBase, true)
	if running, err := s.TurnAgentRunning(ctx, "m"); err == nil || running {
		t.Fatalf("TurnAgentRunning on failure = %v, %v; want false, error", running, err)
	}

	// Just-me book unreadable: conservatively present (the turn may be private).
	jmStore := newFakeStore()
	jmStore.failReads(meetingsessionapp.JustMeKey, boom)
	jm := newTestService(t, jmStore, newFakeClock(appBase))
	if !jm.JustMeNow("m", "s") {
		t.Error("JustMeNow must default true when the book cannot be read")
	}
	if undo := jm.JustMeMark("m", "s"); undo == nil {
		t.Error("JustMeMark must return a safe no-op undo on read failure")
	} else {
		undo() // must not panic
	}
	jm.JustMeStarted("m", "s", false, false)
	jm.JustMeEnded("m", "s", false)

	// Guest book unreadable: no room assumed and callers receive the error.
	gStore := newFakeStore()
	gStore.failReads(meetingsessionapp.GuestsKey, boom)
	g := newTestService(t, gStore, newFakeClock(appBase))
	if g.IsRoom("room") {
		t.Error("IsRoom must default false on read failure")
	}
	if _, found, err := g.RoomOf(ctx, "m", "room"); err == nil || found {
		t.Errorf("RoomOf on failure = found %v, err %v; want false, error", found, err)
	}
	if _, found, err := g.GuestOf(ctx, "m", "room"); err == nil || found {
		t.Errorf("GuestOf on failure = found %v, err %v; want false, error", found, err)
	}
	if err := g.PutGuest(ctx, "room", meetingsessionwire.GuestRecord{MachineID: "m"}); err == nil {
		t.Error("PutGuest must surface the read failure")
	}
}

func TestServiceReadsForensicLegacyTurnMap(t *testing.T) {
	store := newFakeStore()
	store.seed(meetingsessionapp.TurnsKey, `{
		"m1/s1": {"machine_id":"m1","session_id":"s1","recording":"rec-old",
			"sent_at":"2026-12-18T11:50:00Z","started":true,"ended_at":"2026-12-18T12:00:00Z"}
	}`)
	s := newTestService(t, store, newFakeClock(appBase))
	if !s.TurnNow("m1", "s1") {
		t.Error("forensic legacy started row must be read as a now turn")
	}
	if running, err := s.TurnRunning(context.Background(), "m1", "s1"); err != nil || running {
		t.Fatalf("forensic ended row running = %v, %v; want false nil", running, err)
	}
}

func TestServiceNilStoreKeepsInMemoryMarks(t *testing.T) {
	s := meetingsessionapp.NewService(nil, meetingsessionapp.WithClock(newFakeClock(appBase)))
	if _, err := s.TurnSent(context.Background(), "m", "s", "r", false); err != nil {
		t.Fatalf("nil store TurnSent must not error: %v", err)
	}
	s.TurnStarted("m", "s", false)
	if !s.TurnNow("m", "s") {
		t.Error("nil-store service must still track marks in memory")
	}
}

func TestServiceConcurrentAccessIsRaceFree(t *testing.T) {
	store := newFakeStore()
	s := newTestService(t, store, newFakeClock(appBase))
	ctx := context.Background()

	const goroutines = 32
	const iterations = 50
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			session := "s-" + string(rune('a'+g%26)) + "-" + itoa(g)
			for i := 0; i < iterations; i++ {
				_, _ = s.TurnSent(ctx, "m", session, "r", i%2 == 0)
				_ = s.TurnStarted("m", session, i%3 == 0)
				_ = s.TurnNow("m", session)
				_, _ = s.TurnRunning(ctx, "m", session)
				_ = s.TurnEnded("m", session)
				_ = s.TurnStopped("m", session, meetingsession.StopStatusDone(), appBase, i%2 == 0)
				s.TurnPrompt("m", session, appBase.Add(time.Minute), true)
				_ = s.JustMeNow("m", session)
				undo := s.JustMeMark("m", session)
				s.JustMeStarted("m", session, false, false)
				undo()
				_ = s.IsRoom(session)
			}
		}(g)
	}
	wg.Wait()
}

// itoa is a tiny int-to-string helper to avoid importing strconv just for labels.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestServiceTurnsSurviveMachineAbsorption(t *testing.T) {
	ctx := context.Background()

	t.Run("live absorption keeps turn running, agent running, lifecycle and snapshot", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		absorbed := false
		canon := func(m string) string {
			if absorbed && m == "m-old" {
				return "m-new"
			}
			return m
		}
		s := meetingsessionapp.NewService(store,
			meetingsessionapp.WithClock(clock),
			meetingsessionapp.WithCanonicalMachine(canon),
		)

		if _, err := s.TurnSent(ctx, "m-old", "s1", "rec-1", false); err != nil {
			t.Fatal(err)
		}
		unsentAt, err := s.TurnSent(ctx, "m-old", "s-unsent", "rec-2", false)
		if err != nil {
			t.Fatal(err)
		}

		// Machine m-old is absorbed into m-new while turns are active in memory.
		absorbed = true

		// TurnUnsent must undo the absorbed unstarted mark without needing a store reload.
		s.TurnUnsent("m-old", "s-unsent", unsentAt)
		if running, err := s.TurnRunning(ctx, "m-new", "s-unsent"); err != nil || running {
			t.Fatalf("TurnRunning after TurnUnsent = %v, %v; want false, nil", running, err)
		}

		for _, m := range []string{"m-new", "m-old"} {
			if running, err := s.TurnRunning(ctx, m, "s1"); err != nil || !running {
				t.Fatalf("TurnRunning(%q, s1) after absorption = %v, %v; want true, nil", m, running, err)
			}
			if running, err := s.TurnAgentRunning(ctx, m); err != nil || !running {
				t.Fatalf("TurnAgentRunning(%q) after absorption = %v, %v; want true, nil", m, running, err)
			}
		}

		snap, err := s.Snapshot(ctx, "m-new", "s1")
		if err != nil {
			t.Fatal(err)
		}
		if snap.Turn == nil || snap.DomainID != "rec-1" {
			t.Fatalf("Snapshot after absorption lost turn: %+v", snap)
		}

		if !s.TurnStarted("m-new", "s1", false) {
			t.Fatal("TurnStarted on canonical machine after absorption must succeed")
		}
		if !s.TurnNow("m-new", "s1") || !s.TurnNow("m-old", "s1") {
			t.Fatal("TurnNow must be true for both canonical and absorbed machine ids")
		}
		if !s.TurnEnded("m-new", "s1") {
			t.Fatal("TurnEnded on canonical machine after absorption must succeed")
		}
		if running, err := s.TurnRunning(ctx, "m-new", "s1"); err != nil || running {
			t.Fatalf("TurnRunning after TurnEnded = %v, %v; want false, nil", running, err)
		}
		if running, err := s.TurnAgentRunning(ctx, "m-new"); err != nil || running {
			t.Fatalf("TurnAgentRunning after TurnEnded = %v, %v; want false, nil", running, err)
		}
	})

	t.Run("restart loads persisted pre-absorption keys and resolves collisions by newest SentAt", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		store.seed(meetingsessionapp.TurnsKey, `{
			"m-old/s-stop": {"machine_id":"m-old","session_id":"s-stop","recording":"rec-stop","sent_at":"2026-12-18T11:55:00Z","started":true},
			"m-old/s-spoke": {"machine_id":"m-old","session_id":"s-spoke","recording":"rec-spoke","sent_at":"2026-12-18T11:55:00Z","started":true},
			"m-old/s-prompt": {"machine_id":"m-old","session_id":"s-prompt","recording":"rec-prompt","sent_at":"2026-12-18T11:55:00Z","started":true},
			"m-old/s-dup-new": {"machine_id":"m-old","session_id":"s-dup-new","recording":"rec-newer","sent_at":"2026-12-18T11:59:00Z","started":true},
			"m-new/s-dup-new": {"machine_id":"m-new","session_id":"s-dup-new","recording":"rec-older","sent_at":"2026-12-18T11:50:00Z","started":true},
			"m-old/s-dup-old": {"machine_id":"m-old","session_id":"s-dup-old","recording":"rec-older","sent_at":"2026-12-18T11:50:00Z","started":true},
			"m-new/s-dup-old": {"machine_id":"m-new","session_id":"s-dup-old","recording":"rec-newer","sent_at":"2026-12-18T11:59:00Z","started":true}
		}`)
		canon := func(m string) string {
			if m == "m-old" {
				return "m-new"
			}
			return m
		}
		s := meetingsessionapp.NewService(store,
			meetingsessionapp.WithClock(clock),
			meetingsessionapp.WithCanonicalMachine(canon),
		)

		if !s.TurnStopped("m-new", "s-stop", meetingsession.StopStatusDone(), appBase, false) {
			t.Fatal("TurnStopped must find persisted pre-absorption turn")
		}
		if running, _ := s.TurnRunning(ctx, "m-new", "s-stop"); running {
			t.Fatal("TurnStopped must close persisted pre-absorption turn")
		}

		s.TurnUserSpoke("m-new", "s-spoke")
		if s.TurnNow("m-new", "s-spoke") {
			t.Fatal("TurnUserSpoke must clear persisted pre-absorption turn")
		}

		s.TurnPrompt("m-new", "s-prompt", appBase, true)
		if s.TurnNow("m-new", "s-prompt") {
			t.Fatal("TurnPrompt must clear persisted pre-absorption turn")
		}

		snapNew, err := s.Snapshot(ctx, "m-new", "s-dup-new")
		if err != nil {
			t.Fatal(err)
		}
		if snapNew.DomainID != "rec-newer" {
			t.Fatalf("collision must keep newer absorbed record, got domain %q", snapNew.DomainID)
		}
		snapOld, err := s.Snapshot(ctx, "m-new", "s-dup-old")
		if err != nil {
			t.Fatal(err)
		}
		if snapOld.DomainID != "rec-newer" {
			t.Fatalf("collision must keep newer canonical record, got domain %q", snapOld.DomainID)
		}
	})
}

func TestServiceJustMeSurvivesMachineAbsorption(t *testing.T) {
	ctx := context.Background()

	t.Run("live absorption keeps JustMeNow, lifecycle, snapshot and undo working", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		absorbed := false
		canon := func(m string) string {
			if absorbed && m == "m-old" {
				return "m-new"
			}
			return m
		}
		s := meetingsessionapp.NewService(store,
			meetingsessionapp.WithClock(clock),
			meetingsessionapp.WithCanonicalMachine(canon),
		)

		s.JustMeSent("m-old", "s1")
		undoRemove := s.JustMeMark("m-old", "s-undo")

		// Seed a started mark and overwrite provisionally before absorption to test undo restoration.
		s.JustMeSent("m-old", "s-restore")
		s.JustMeStarted("m-old", "s-restore", false, false)
		clock.Advance(time.Minute)
		undoRestore := s.JustMeMark("m-old", "s-restore")

		absorbed = true

		if !s.JustMeNow("m-new", "s1") || !s.JustMeNow("m-old", "s1") {
			t.Fatal("JustMeNow must stay true after machine absorption for both ids")
		}
		snap, err := s.Snapshot(ctx, "m-new", "s1")
		if err != nil {
			t.Fatal(err)
		}
		if snap.JustMe == nil {
			t.Fatal("Snapshot after absorption lost Just-me mark")
		}

		// Undo after absorption must remove the unstarted provisional mark.
		undoRemove()
		if s.JustMeNow("m-new", "s-undo") || s.JustMeNow("m-old", "s-undo") {
			t.Fatal("JustMeMark undo after absorption must remove unstarted mark")
		}

		// Undo after absorption must restore the previous started mark under the canonical key.
		undoRestore()
		if !s.JustMeNow("m-new", "s-restore") {
			t.Fatal("JustMeMark undo after absorption must restore previous mark")
		}
		var persisted map[string]meetingsessionwire.JustMeRecord
		if err := json.Unmarshal(store.raw(meetingsessionapp.JustMeKey), &persisted); err != nil {
			t.Fatal(err)
		}
		if !persisted["m-new/s-restore"].Started {
			t.Fatalf("restored mark under canonical key must keep Started=true, got %+v", persisted)
		}

		// Lifecycle transitions after absorption must operate on the canonicalized entry.
		s.JustMeStarted("m-new", "s1", false, false)
		s.JustMeEnded("m-new", "s1", false)
		s.JustMeStarted("m-new", "s1", true, false)
		if s.JustMeNow("m-new", "s1") || s.JustMeNow("m-old", "s1") {
			t.Fatal("JustMeStarted new un-woken turn after end must drop absorbed mark")
		}
	})

	t.Run("restart loads persisted pre-absorption Just-me keys and resolves collisions by newest SentAt", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		store.seed(meetingsessionapp.JustMeKey, `{
			"m-old/s-persisted": {"machine_id":"m-old","session_id":"s-persisted","sent_at":"2026-12-18T11:55:00Z","started":true},
			"m-old/s-dup": {"machine_id":"m-old","session_id":"s-dup","sent_at":"2026-12-18T11:59:00Z","started":true},
			"m-new/s-dup": {"machine_id":"m-new","session_id":"s-dup","sent_at":"2026-12-18T11:50:00Z","started":false}
		}`)
		canon := func(m string) string {
			if m == "m-old" {
				return "m-new"
			}
			return m
		}
		s := meetingsessionapp.NewService(store,
			meetingsessionapp.WithClock(clock),
			meetingsessionapp.WithCanonicalMachine(canon),
		)

		if !s.JustMeNow("m-new", "s-persisted") || !s.JustMeNow("m-old", "s-persisted") {
			t.Fatal("persisted pre-absorption Just-me mark must be visible after restart")
		}
		snap, err := s.Snapshot(ctx, "m-new", "s-dup")
		if err != nil {
			t.Fatal(err)
		}
		if snap.JustMe == nil || !snap.JustMe.Started {
			t.Fatalf("collision must keep newer absorbed Just-me mark, got %+v", snap.JustMe)
		}
	})
}
