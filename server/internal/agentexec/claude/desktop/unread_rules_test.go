package desktop

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func unreadDesktopTimes(focused, turnEdge int64) string {
	return fmt.Sprintf(`,"lastFocusedAt":%d,"lastTurnEdgeAt":%d`, focused, turnEdge)
}

// A resting session's last turn is unread when it ended after the app last brought the session into view, unless the
// node finds someone attending it (the app in front, the person active, the session the app shows); that is kept, also
// across a restart, until a later turn ends.
func TestDesktopTurnUnreadUntilSeen(t *testing.T) {
	third := t.TempDir()
	const (
		watched = "dddddddd-1111-4000-8000-000000000001" // the session the app shows
		beside  = "dddddddd-1111-4000-8000-000000000002" // brought into view with it: a split view
		other   = "dddddddd-1111-4000-8000-000000000003" // brought into view a minute before: not shown now
		opened  = "dddddddd-1111-4000-8000-000000000004" // brought into view after its last turn ended
		fresh   = "dddddddd-1111-4000-8000-000000000005" // no turn yet
	)
	now := time.Now().UnixMilli()
	writeIndexEntryFixture(t, third, "w", watched, false, nil, unreadDesktopTimes(now-60_000, now-10_000))
	writeIndexEntryFixture(t, third, "b", beside, false, nil, unreadDesktopTimes(now-63_000, now-10_000))
	writeIndexEntryFixture(t, third, "o", other, false, nil, unreadDesktopTimes(now-120_000, now-10_000))
	writeIndexEntryFixture(t, third, "p", opened, false, nil, unreadDesktopTimes(now-150_000, now-200_000))
	writeIndexEntryFixture(t, third, "f", fresh, false, nil, unreadDesktopTimes(now-200_000, 0))
	dir := t.TempDir()
	store := &SeenStore{}
	at := false
	attended := func() bool { return at }
	read := func() ClaudeDesktopIndex { return ReadIndexDirs([]string{third}) }
	x := read()

	for id, want := range map[string]bool{watched: true, beside: true, other: true, opened: false, fresh: false} {
		if got := store.TurnUnread(dir, id, x, attended, time.Now().UnixMilli); got != want {
			t.Errorf("%s with nobody at the app: unread %v, want %v", id, got, want)
		}
	}
	// Someone at the app: what it shows is seen (both panes of a split), what it does not show is not.
	at = true
	for id, want := range map[string]bool{watched: false, beside: false, other: true} {
		if got := store.TurnUnread(dir, id, x, attended, time.Now().UnixMilli); got != want {
			t.Errorf("%s with someone at the app: unread %v, want %v", id, got, want)
		}
	}
	// Seen stays seen once they leave, and after a restart (a new store on the same state directory).
	at = false
	for _, s := range []*SeenStore{store, {}} {
		if s.TurnUnread(dir, watched, x, attended, time.Now().UnixMilli) || s.TurnUnread(dir, beside, x, attended, time.Now().UnixMilli) {
			t.Error("a turn seen while it was shown became unread again")
		}
	}
	// What is kept is only what still matters: not the sessions whose last turn the app showed anyway.
	b, _ := os.ReadFile(filepath.Join(dir, SeenFile))
	var kept map[string]int64
	if json.Unmarshal(b, &kept) != nil || len(kept) != 2 || kept[watched] == 0 || kept[beside] == 0 {
		t.Errorf("kept %s", b)
	}
	// A later turn that ends while nobody looks is unread again.
	p := writeIndexEntryFixture(t, third, "w", watched, false, nil, unreadDesktopTimes(now-60_000, time.Now().UnixMilli()+1_000))
	later := time.Now().Add(time.Minute)
	_ = os.Chtimes(p, later, later) // read again
	if !store.TurnUnread(dir, watched, read(), attended, time.Now().UnixMilli) {
		t.Error("a later turn nobody saw is not unread")
	}
}

// What macOS's commands print: lsappinfo's bundle id line and ioreg's idle time in nanoseconds.
func TestAttendedFromMacOSOutput(t *testing.T) {
	if id := FrontBundleID(`"CFBundleIdentifier"="com.anthropic.claudefordesktop"` + "\n"); id != BundleID {
		t.Errorf("bundle id %q", id)
	}
	if id := FrontBundleID("ASN:0x0-0x1:\n"); id != "" {
		t.Errorf("no bundle id: %q", id)
	}
	if d, ok := HIDIdle(`+-o IOHIDSystem  <class IOHIDSystem>` + "\n" + `  |   "HIDIdleTime" = 6425263791` + "\n"); !ok || d != 6425263791*time.Nanosecond {
		t.Errorf("idle %v %v", d, ok)
	}
	if _, ok := HIDIdle("nothing\n"); ok {
		t.Error("an idle time from nothing")
	}
}
