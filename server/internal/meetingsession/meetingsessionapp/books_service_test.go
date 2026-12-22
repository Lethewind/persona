package meetingsessionapp_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionapp"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
)

func TestJustMeMarkUndoRemovesUnstartedMark(t *testing.T) {
	store, clock := newFakeStore(), newFakeClock(appBase)
	s := newTestService(t, store, clock)

	undo := s.JustMeMark("m", "s")
	if !s.JustMeNow("m", "s") {
		t.Fatal("mark must be visible immediately")
	}
	undo()
	if s.JustMeNow("m", "s") {
		t.Fatal("undo must remove an unstarted mark with no previous")
	}
}

func TestJustMeMarkERefusesUnreadableBook(t *testing.T) {
	store, clock := newFakeStore(), newFakeClock(appBase)
	store.failReads(meetingsessionapp.JustMeKey, errors.New("read failed"))
	s := newTestService(t, store, clock)
	undo, err := s.JustMeMarkE("m", "s")
	if err == nil || undo != nil {
		t.Fatalf("JustMeMarkE error = %v, undo nil = %v; want a read error and no rollback", err, undo == nil)
	}
}

func TestJustMeMarkEReturnsSaveErrorAndKeepsConservativeMark(t *testing.T) {
	store, clock := newFakeStore(), newFakeClock(appBase)
	store.putErr = errors.New("write failed")
	s := newTestService(t, store, clock)
	if _, err := s.JustMeMarkE("m", "s"); err == nil {
		t.Fatal("JustMeMarkE swallowed the persistence error")
	}
	if !s.JustMeNow("m", "s") {
		t.Fatal("a failed mark save must not remove the conservative in-memory private-turn mark")
	}
}

func TestJustMeUndoKeepsStartedMark(t *testing.T) {
	store, clock := newFakeStore(), newFakeClock(appBase)
	s := newTestService(t, store, clock)

	undo := s.JustMeMark("m", "s")
	s.JustMeStarted("m", "s", false, false)
	undo() // must be a no-op because the turn started
	if !s.JustMeNow("m", "s") {
		t.Fatal("undo must not remove a mark that started")
	}
}

func TestJustMeUndoRestoresPreviousRecord(t *testing.T) {
	store, clock := newFakeStore(), newFakeClock(appBase)
	// A pre-existing started mark.
	store.seed(meetingsessionapp.JustMeKey, `{
		"m/s": {"machine_id":"m","session_id":"s","sent_at":"2026-12-18T11:55:00Z","started":true}
	}`)
	s := newTestService(t, store, clock)

	undo := s.JustMeMark("m", "s") // provisional overwrite
	undo()                         // restore the previous started row

	var persisted map[string]meetingsessionwire.JustMeRecord
	if err := json.Unmarshal(store.raw(meetingsessionapp.JustMeKey), &persisted); err != nil {
		t.Fatal(err)
	}
	row := persisted["m/s"]
	if !row.Started {
		t.Fatalf("undo must restore the previous started record, got %+v", row)
	}
}

func TestJustMeWindowBoundary(t *testing.T) {
	store, clock := newFakeStore(), newFakeClock(appBase)
	s := newTestService(t, store, clock)
	s.JustMeSent("m", "s")

	clock.Advance(3 * time.Hour)
	if !s.JustMeNow("m", "s") {
		t.Error("Just me mark exactly 3h old is still within the inclusive window")
	}
	clock.Advance(time.Nanosecond)
	if s.JustMeNow("m", "s") {
		t.Error("Just me mark over 3h must no longer be now")
	}
}

func TestJustMeStartReopenAndDropViaService(t *testing.T) {
	ctx := context.Background()

	t.Run("ended new turn woken reopens", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		s := newTestService(t, store, clock)
		s.JustMeSent("m", "s")
		s.JustMeStarted("m", "s", false, false)
		s.JustMeEnded("m", "s", true) // held background work

		// A new observation woken by the report reopens the same work.
		s.JustMeStarted("m", "s", true, true)
		var persisted map[string]meetingsessionwire.JustMeRecord
		_ = json.Unmarshal(store.raw(meetingsessionapp.JustMeKey), &persisted)
		row := persisted["m/s"]
		if !row.EndedAt.IsZero() || row.Held {
			t.Fatalf("reopen must clear end and hold, got %+v", row)
		}
		if !s.JustMeNow("m", "s") {
			t.Error("reopened mark must be visible")
		}
	})

	t.Run("ended released new turn without wake drops", func(t *testing.T) {
		store, clock := newFakeStore(), newFakeClock(appBase)
		s := newTestService(t, store, clock)
		s.JustMeSent("m", "s")
		s.JustMeStarted("m", "s", false, false)
		s.JustMeEnded("m", "s", false)

		s.JustMeStarted("m", "s", true, false)
		if _, ok := store.data[meetingsessionapp.JustMeKey]; !ok {
			t.Fatal("expected a save")
		}
		var persisted map[string]meetingsessionwire.JustMeRecord
		_ = json.Unmarshal(store.raw(meetingsessionapp.JustMeKey), &persisted)
		if _, exists := persisted["m/s"]; exists {
			t.Fatal("ended released new turn must drop the mark")
		}
	})

	_ = ctx
}

func TestGuestRoomAndMachineMatching(t *testing.T) {
	ctx := context.Background()
	store, clock := newFakeStore(), newFakeClock(appBase)
	s := newTestService(t, store, clock)

	err := s.PutGuest(ctx, "room1", meetingsessionwire.GuestRecord{
		MachineID: "m1", Tools: []string{"tool.a", "tool.b"}, Kind: meetingsessionwire.GuestKindMeeting, DomainID: "rec-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !s.IsRoom("room1") {
		t.Error("meeting guest must be a room")
	}
	if s.IsRoom("missing") || s.IsRoom("") {
		t.Error("missing/empty session must not be a room")
	}

	domain, found, err := s.RoomOf(ctx, "m1", "room1")
	if err != nil || !found || domain != "rec-1" {
		t.Fatalf("RoomOf same machine = %q,%v,%v", domain, found, err)
	}
	// Default same-machine is exact equality.
	if _, found, _ := s.RoomOf(ctx, "m2", "room1"); found {
		t.Error("RoomOf must not match a different machine by default")
	}

	tools, found, err := s.GuestOf(ctx, "m1", "room1")
	if err != nil || !found || len(tools) != 2 {
		t.Fatalf("GuestOf = %v,%v,%v", tools, found, err)
	}
	tools[0] = "mutated"
	again, _, _ := s.GuestOf(ctx, "m1", "room1")
	if again[0] != "tool.a" {
		t.Error("GuestOf must return a clone so callers cannot mutate stored tools")
	}
	// GuestOf uses exact machine equality even when a privacy alias would relate them.
	if _, found, _ := s.GuestOf(ctx, "m1-alias", "room1"); found {
		t.Error("GuestOf must require exact machine id")
	}
}

func TestRoomOfUsesSameMachinePredicate(t *testing.T) {
	ctx := context.Background()
	store, clock := newFakeStore(), newFakeClock(appBase)
	s := meetingsessionapp.NewService(store,
		meetingsessionapp.WithClock(clock),
		meetingsessionapp.WithSameMachine(func(a, b string) bool { return a == "m1" && b == "m1-alias" }),
	)
	if err := s.PutGuest(ctx, "room1", meetingsessionwire.GuestRecord{
		MachineID: "m1", Kind: meetingsessionwire.GuestKindMeeting, DomainID: "rec-x",
	}); err != nil {
		t.Fatal(err)
	}
	if domain, found, err := s.RoomOf(ctx, "m1-alias", "room1"); err != nil || !found || domain != "rec-x" {
		t.Fatalf("aliased machine RoomOf = %q,%v,%v", domain, found, err)
	}
}

func TestGuestRetentionSweep(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	clock := newFakeClock(appBase)
	// An old non-room guest (31 days) must be swept; an exactly-30-day one survives (strict >); an old meeting
	// room is exempt regardless of age.
	oldBot := appBase.Add(-31 * 24 * time.Hour).Format(time.RFC3339Nano)
	exactBot := appBase.Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
	oldRoom := appBase.Add(-40 * 24 * time.Hour).Format(time.RFC3339Nano)
	store.seed(meetingsessionapp.GuestsKey, `{
		"old-bot": {"machine_id":"m","tools":[],"at":"`+oldBot+`","kind":"bot_handoff"},
		"exact-bot": {"machine_id":"m","tools":[],"at":"`+exactBot+`","kind":"bot_handoff"},
		"old-room": {"machine_id":"m","tools":[],"at":"`+oldRoom+`","kind":"meeting","recording":"r"}
	}`)
	s := newTestService(t, store, clock)
	if err := s.PutGuest(ctx, "new-guest", meetingsessionwire.GuestRecord{MachineID: "m", Kind: "bot_group"}); err != nil {
		t.Fatal(err)
	}
	var persisted map[string]meetingsessionwire.GuestRecord
	if err := json.Unmarshal(store.raw(meetingsessionapp.GuestsKey), &persisted); err != nil {
		t.Fatal(err)
	}
	if _, ok := persisted["old-bot"]; ok {
		t.Error("non-room guest older than 30 days must be swept")
	}
	if _, ok := persisted["exact-bot"]; !ok {
		t.Error("guest exactly 30 days old must survive (strict >)")
	}
	if _, ok := persisted["old-room"]; !ok {
		t.Error("meeting room must be exempt from the age sweep")
	}
	if _, ok := persisted["new-guest"]; !ok {
		t.Error("the newly put guest must be stored")
	}
	if !persisted["new-guest"].At.Equal(appBase) {
		t.Errorf("PutGuest must stamp At with the clock: got %v want %v", persisted["new-guest"].At, appBase)
	}
}

func TestReaderInterfaceSatisfied(t *testing.T) {
	var _ meetingsessionapp.Reader = (*meetingsessionapp.Service)(nil)
}
