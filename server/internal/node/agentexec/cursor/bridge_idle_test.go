package cursor

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCursorBridgeIdleChecksAllTurns(t *testing.T) {
	s := &cursorACPSession{id: "s", status: "idle"}
	b := &cursorACPBridge{home: t.TempDir(), sessions: map[string]*cursorACPSession{"s": s}}
	probe := func(want bool) {
		t.Helper()
		out, err := b.request(t.Context(), "runtime.check_idle", []byte("{}"))
		reply, ok := out.(map[string]bool)
		if err != nil || !ok || reply["idle"] != want {
			t.Fatalf("reply=%v err=%v, want %v", out, err, want)
		}
	}
	probe(true)
	s.busy = true
	probe(false)
	s.busy = false
	s.activeAsks = 1
	probe(false)
	s.activeAsks = 0
	s.queued = []cursorACPQueuedPrompt{{}}
	probe(false)
	s.queued = nil
	s.status = "future"
	probe(false)
}

func TestCursorIdleRejectsIncompleteDiskSession(t *testing.T) {
	b := &cursorACPBridge{home: t.TempDir()}
	path := filepath.Join(cursorACPSessionsRoot(b.home), "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if b.checkIdle(t.Context()) {
		t.Fatal("incomplete disk record ignored")
	}
}

func TestCursorIdleRequiresKnownStoreCoverage(t *testing.T) {
	b := &cursorACPBridge{home: t.TempDir()}
	root := cursorACPSessionsRoot(b.home)
	db := filepath.Join(root, "bbbbbbbb-bbbb-4bbb-bbbb-bbbbbbbbbbbb", "store.db")
	b.sessions = map[string]*cursorACPSession{"s": {id: "s", status: "idle", storeDB: db}}
	if b.checkIdle(t.Context()) {
		t.Error("missing root with a known disk store authorized release")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if b.checkIdle(t.Context()) {
		t.Error("a partial directory listing authorized release")
	}
}

// The disk rescan of a session with no worker ages its status, but leaves a finished turn done until it is offline.
func TestCursorRefreshKeepsFinishedTurnDone(t *testing.T) {
	const uuid = "cccccccc-cccc-4ccc-cccc-cccccccccccc"
	old := cursorIdleWindow + time.Hour
	for _, c := range []struct {
		status string
		age    time.Duration
		want   string
	}{
		{proto.StatusDone, 0, proto.StatusDone},
		{proto.StatusDone, old, proto.StatusOffline},
		{proto.StatusWorking, 0, proto.StatusIdle},
		{proto.StatusOffline, 0, proto.StatusIdle},
		{proto.StatusIdle, old, proto.StatusOffline},
	} {
		home := t.TempDir()
		dir := filepath.Join(cursorACPSessionsRoot(home), uuid)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-c.age)
		for name, body := range map[string]string{"store.db": "x", "meta.json": `{"cwd":"/src/app"}`} {
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		s := &cursorACPSession{id: cursorIDPrefix + uuid, status: c.status, updatedAt: at}
		b := newCursorACPBridge(home, nil, nil)
		b.sessions = map[string]*cursorACPSession{s.id: s}
		b.refresh(false)
		if s.status != c.want {
			t.Errorf("status %q aged %v: rescan gives %q, want %q", c.status, c.age, s.status, c.want)
		}
	}
}
