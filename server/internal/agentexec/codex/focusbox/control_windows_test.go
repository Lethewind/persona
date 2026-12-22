//go:build windows && focuslab

package focusbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestControlTransitions(t *testing.T) {
	s, target := setup(t)
	command := func(c Command, ok bool) View {
		t.Helper()
		v, e := s.Control(target, c, nil)
		if ok != (e == nil) {
			t.Fatalf("%s: %v", c.Action, e)
		}
		return v
	}
	v := command(Command{Action: "status"}, true)
	if !v.Enabled || len(v.Rows) != 1 || v.Rows[0].State != Held {
		t.Fatal(v)
	}
	old := v.Revision
	command(Command{Action: "disable", Revision: old}, false)
	v = command(Command{Action: "cancel", ID: "m", Revision: old}, true)
	command(Command{Action: "disable", Revision: old}, false)
	v = command(Command{Action: "disable", Revision: v.Revision}, true)
	if v.Enabled {
		t.Fatal(v)
	}
	if _, e := s.Hold(target, "x", "ordinary"); !errors.Is(e, ErrBlocked) {
		t.Fatal(e)
	}
	command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "ordinary"}, false)
	v = command(Command{Action: "enable", Revision: v.Revision}, true)
	v = command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "private"}, true)
	v = command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "private"}, true)
	if len(v.Rows) != 2 || v.Rows[1].State != Held {
		t.Fatal(v)
	}
	command(Command{Action: "hold", Revision: v.Revision, ID: "x", Text: "changed"}, false)
	f := &fake{}
	manual := func(b Box, id, a string) error { _, e := s.Manual(b, id, a, f); return e }
	v, e := s.Control(target, Command{Action: "release-once", ID: "x", Revision: v.Revision}, manual)
	if e != nil || v.Rows[1].State != Queued || f.calls.Load() != 1 {
		t.Fatal(v, e)
	}
	command(Command{Action: "disable", Revision: v.Revision}, false)
	f.found = Consumed
	v, e = s.Control(target, Command{Action: "check", ID: "x", Revision: v.Revision}, manual)
	if e != nil || v.Rows[1].State != Consumed || f.calls.Load() != 1 {
		t.Fatal(v, e)
	}
	command(Command{Action: "disable", Revision: v.Revision}, true)
}

// Permission and provenance may change after hold. A stale phone view must
// never start transport or advance the sealed revision after such a change.
func TestFocusLabRechecksAccessBeforeRelease(t *testing.T) {
	base := t.TempDir()
	t.Setenv("USERPROFILE", base)
	store := Open(t.TempDir())
	target := Target{Session: "session", Home: filepath.Join(base, ".codex"), Thread: fixtureThread}
	if err := store.Init(target); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Hold(target, "m", "private"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_FOCUS_LAB_DIR", store.dir)
	before, err := store.Read()
	if err != nil {
		t.Fatal(err)
	}
	release := []byte(fmt.Sprintf(`{"action":"release-once","id":"m","revision":"%d"}`, before.Revision))
	eligible, tainted := true, false
	client := NewClient(target.Session, target.Home, target.Thread, true, func() bool { return eligible }, func() bool { return tainted })
	probes := 0
	client.verifiedCLI = func() string { probes++; return "" }
	eligible = false
	if _, err := client.Control([]byte(`{"action":"status"}`)); err == nil {
		t.Fatal("lost access to chat but read its state")
	}
	if _, err := client.Control(release); err == nil {
		t.Fatal("release after loss of access")
	}
	eligible, tainted = true, true
	if _, err := client.Control(release); err == nil {
		t.Fatal("release after external content")
	}
	if probes != 0 {
		t.Fatal("Desktop probed despite changed permission or provenance")
	}
	tainted = false
	if _, err := client.Control(release); err == nil || probes != 1 {
		t.Fatal("expected one verified-client lookup after restoring eligibility")
	}
	after, err := store.Read()
	if err != nil || before.Revision != after.Revision || len(after.Rows) != 1 || after.Rows[0].State != Held {
		t.Fatal("rejected release changed the outbox", err)
	}
}
