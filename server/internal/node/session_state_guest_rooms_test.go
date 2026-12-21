//go:build !node_shard || node_session

package node

import (
	"fmt"
	"testing"
	"time"
)

// hasGuestRoomID answers from an index of Sessions by GuestRoomID (#31687): every write path keeps it right, a lookup
// returns the record as it is now, and records without a room cost nothing per lookup.
func TestHasGuestRoomIDFollowsEveryWrite(t *testing.T) {
	s := newState()
	live := func(roomID string) (sessionState, bool) {
		t.Helper()
		v, ok := s.hasGuestRoomID(roomID)
		if ok && v.Guest != nil && len(v.Guest) == 0 && v.Launcher == "" {
			return sessionState{}, false // a revoked room's tombstone, not a live record
		}
		return v, ok
	}
	if _, ok := live("room-a"); ok {
		t.Fatal("empty state found room-a")
	}

	// put: a new record with a room, after a lookup built the index.
	s.put("agy-a", sessionState{Launcher: agyAgent, Cwd: "/tmp/a", GuestKind: guestMeeting, GuestRoomID: "room-a"})
	if v, ok := live("room-a"); !ok || v.Cwd != "/tmp/a" {
		t.Fatalf("after put: hasGuestRoomID(room-a) = %+v, %v", v, ok)
	}

	// update: the room moves to another id; the old one is gone.
	s.update("agy-a", func(v *sessionState) bool { v.GuestRoomID = "room-a2"; return true })
	if _, ok := live("room-a"); ok {
		t.Fatal("after update: room-a still found")
	}
	if _, ok := live("room-a2"); !ok {
		t.Fatal("after update: room-a2 not found")
	}

	// setUltracode / restoreLaunch keep the room: the lookup returns the record as it is now.
	s.setUltracode("agy-a", ultracodeRecord{})
	if v, ok := live("room-a2"); !ok || v.Ultracode == nil {
		t.Fatalf("after setUltracode: hasGuestRoomID(room-a2) = %+v, %v; want the record with its ultracode", v, ok)
	}
	s.restoreLaunch("agy-a", sessionState{}, false, "agy-other")
	if v, ok := live("room-a2"); !ok || v.Launcher != "agy-other" {
		t.Fatalf("after restoreLaunch: hasGuestRoomID(room-a2) = %+v, %v", v, ok)
	}

	// updateOrCreate, adoptSwitch and merge: new records with a room.
	s.updateOrCreate("agy-b", sessionState{Launcher: agyAgent, Cwd: "/tmp/b"}, func(v *sessionState) bool {
		v.GuestRoomID = "room-b"
		return true
	})
	s.adoptSwitch("agy-c", sessionState{Launcher: agyAgent, Cwd: "/tmp/c", GuestRoomID: "room-c"})
	s.merge(map[string]sessionState{"agy-d": {Launcher: agyAgent, Cwd: "/tmp/d", StartedAt: time.Now(), GuestRoomID: "room-d"}})
	for _, room := range []string{"room-b", "room-c", "room-d"} {
		if _, ok := live(room); !ok {
			t.Fatalf("%s not found", room)
		}
	}

	// delete and revokeGuestWithCwd: the live record is gone (what is left is the revoked room's tombstone).
	s.delete("agy-b")
	s.revokeGuestWithCwd("agy-c", guestMeeting, "/tmp/c")
	for _, room := range []string{"room-b", "room-c"} {
		if _, ok := live(room); ok {
			t.Fatalf("%s still live after it was removed", room)
		}
		if v, ok := s.hasGuestRoomID(room); !ok || v.Guest == nil || len(v.Guest) != 0 {
			t.Fatalf("%s: hasGuestRoomID = %+v, %v; want the revoked room's tombstone", room, v, ok)
		}
	}
	if _, ok := live("room-d"); !ok {
		t.Fatal("room-d lost when other records were removed")
	}

	// A record without a room, written after the index was built, does not make one up.
	s.put("plain", sessionState{Launcher: agyAgent, Cwd: "/tmp/plain"})
	if _, ok := live("plain"); ok {
		t.Fatal("a record without GuestRoomID was found by its own id")
	}
}

// Two records naming one room: the lookup answers with the same one every time (the smaller id).
func TestHasGuestRoomIDSharedRoomIsStable(t *testing.T) {
	s := newState()
	s.put("agy-z", sessionState{Launcher: agyAgent, Cwd: "/tmp/z", GuestRoomID: "room"})
	s.put("agy-y", sessionState{Launcher: agyAgent, Cwd: "/tmp/y", GuestRoomID: "room"})
	for range 20 {
		s.update("agy-z", func(v *sessionState) bool { v.GuestRoomID = ""; return true })
		s.update("agy-z", func(v *sessionState) bool { v.GuestRoomID = "room"; return true })
		if v, ok := s.hasGuestRoomID("room"); !ok || v.Cwd != "/tmp/y" {
			t.Fatalf("hasGuestRoomID(room) = %+v, %v; want agy-y's record", v, ok)
		}
	}
}

// BenchmarkHasGuestRoomIDMiss is the lookup the session list makes for each of its sessions, on a node with a few
// thousand records (#31687: about 4,400 on the node that stalled).
func BenchmarkHasGuestRoomIDMiss(b *testing.B) {
	s := newState()
	for i := range 4400 {
		v := sessionState{Launcher: agyAgent, Cwd: fmt.Sprintf("/tmp/s%d", i), SegmentInputs: []string{"a", "b"}}
		if i%1000 == 0 {
			v.GuestRoomID = fmt.Sprintf("room-%d", i)
		}
		s.Sessions[fmt.Sprintf("agy-%d", i)] = v
	}
	b.ResetTimer()
	for i := range b.N {
		if _, ok := s.hasGuestRoomID(fmt.Sprintf("agy-%d", i%4400)); ok {
			b.Fatal("a session id was taken for a room")
		}
	}
}
