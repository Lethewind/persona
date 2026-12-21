package cursor

import (
	"os"
	"path/filepath"
	"testing"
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
