package supervisequeue

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func restingWith(status string, queued []string, relayed uint16, unconfirmed ...int) proto.Session {
	return proto.Session{SessionID: "conv1", Status: status, Queued: queued, QueuedRelayed: relayed,
		Hierarchy: &proto.SessionHierarchy{QueuedUnconfirmed: unconfirmed}}
}

// A conversation that rests 30 minutes with a message whose delivery is unconfirmed is told about once; work starts
// the rest over, another message starts over untold, and none forgets it (#38479).
func TestUnconfirmedRestDueTellsOncePerMessage(t *testing.T) {
	var tr SetupTracker
	at := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	due := func(c proto.Session, now time.Time) bool {
		return len(tr.UnconfirmedRestDue([]proto.Session{c}, now, UnconfirmedRestAfter)) == 1
	}
	idle := restingWith(proto.StatusIdle, []string{"in doubt", "relay"}, 1, 0)
	if due(idle, at) || due(idle, at.Add(29*time.Minute)) {
		t.Fatal("told before 30 minutes of rest")
	}
	working := idle
	working.Status = proto.StatusWorking
	if due(working, at.Add(31*time.Minute)) {
		t.Fatal("told while it works")
	}
	if due(idle, at.Add(59*time.Minute)) {
		t.Fatal("work did not start the rest over")
	}
	if !due(idle, at.Add(62*time.Minute)) {
		t.Fatal("not told after 30 minutes of rest")
	}
	if due(idle, at.Add(3*time.Hour)) {
		t.Fatal("told twice about the same message")
	}
	other := restingWith(proto.StatusDone, []string{"another"}, 0, 0)
	if due(other, at.Add(3*time.Hour)) || !due(other, at.Add(3*time.Hour+30*time.Minute)) {
		t.Fatal("another message is told about once, after its own rest")
	}
	if due(restingWith(proto.StatusIdle, []string{"another"}, 0), at.Add(4*time.Hour)) || len(tr.unconfirmed) != 0 {
		t.Fatal("a conversation without unconfirmed messages is forgotten")
	}
}

func TestUnconfirmedKeyCountsOnlyTheRuntimeOwnEntries(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    proto.Session
		want string
	}{
		{"one", restingWith(proto.StatusIdle, []string{"a", "b"}, 0, 1), "b"},
		{"sorted and once", restingWith(proto.StatusIdle, []string{"b", "a", "b"}, 0, 2, 0, 1, 1), "a\x00b"},
		{"relayed index", restingWith(proto.StatusIdle, []string{"a", "relay"}, 1, 1), ""},
		{"out of range", restingWith(proto.StatusIdle, []string{"a"}, 0, -1, 4), ""},
		{"no hierarchy", proto.Session{Queued: []string{"a"}}, ""},
	} {
		if got := unconfirmedKey(tc.c); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOwnerConversationName(t *testing.T) {
	titled := proto.Session{Title: "Release notes", Cwd: "/code/app"}
	folder := proto.Session{Title: "app", Cwd: "/code/app"}
	if got := OwnerConversationName(i18n.En, "main", "main", "m1", titled, true); got != i18n.T(i18n.En, "assistant-conversations.main_chat") {
		t.Fatalf("main chat: %q", got)
	}
	if got := OwnerConversationName(i18n.En, "c1", "main", "c1", titled, true); got != "Release notes" {
		t.Fatalf("titled: %q", got)
	}
	for _, c := range []proto.Session{folder, {Title: "Claude Code"}} {
		if got := OwnerConversationName(i18n.En, "c1", "main", "c1", c, true); got != "c1" {
			t.Fatalf("not named yet (%q): %q", c.Title, got)
		}
	}
	if got := OwnerConversationName(i18n.En, "c1", "main", "c1", titled, false); got != "c1" {
		t.Fatalf("not listed: %q", got)
	}
}

func TestSetupHeldNoticeForAnUnconfirmedMessage(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		n := SetupHeldNotice(lang, "mac", "c1", "Release notes", InputUnconfirmed, "")
		if n.Title != i18n.T(lang, "assistant-conversations.input_unconfirmed_title") || strings.HasPrefix(n.Title, "assistant-conversations.") {
			t.Fatalf("%s unresolved title: %q", lang, n.Title)
		}
		if strings.HasPrefix(n.Body, "assistant-conversations.") || !strings.Contains(n.Body, "Release notes") {
			t.Fatalf("%s body: %q", lang, n.Body)
		}
		if n.SessionID != "c1" || n.DeviceID != "mac" {
			t.Fatalf("addressed to %q on %q", n.SessionID, n.DeviceID)
		}
	}
}
