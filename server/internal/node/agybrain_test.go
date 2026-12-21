//go:build !node_shard || node_agy

package node

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// withAgyBrainOpen stands in for the agy processes' open brain directories (agypresence.go, #23231).
func withAgyBrainOpen(t *testing.T, open map[string][]int, ok bool) {
	t.Helper()
	old := agyBrainOpen
	agyBrainOpen = func(context.Context) (map[string][]int, bool) { return open, ok }
	agyBrainRead.invalidate()
	t.Cleanup(func() { agyBrainOpen = old; agyBrainRead.invalidate() })
}

// An agy that opened a conversation whose lock another process held keeps none, only that conversation's brain
// directory: it is still the one it has open. A presence lock is the current one whenever there is one.
func TestAgyPresenceConversationWithoutLock(t *testing.T) {
	root := "/Users/me/.gemini/antigravity-cli"
	brain := func(id string) string { return filepath.Join(root, "brain", id) }
	for _, c := range []struct {
		name  string
		files []string
		want  string
	}{
		{"only its brain directory", []string{filepath.Join(root, "presence"), brain(agyTestID), filepath.Join(brain(agyTestID), ".system_generated")}, agyTestID},
		{"a file in it", []string{filepath.Join(brain(agyTestID), ".user_uploaded", "a.jpg")}, agyTestID},
		{"two brain directories", []string{brain(agyTestID), brain(agyOtherTestID)}, ""},
		{"the lock wins over brain directories", []string{brain(agyOtherTestID), filepath.Join(root, "presence", agyTestID+".lock"), brain(agyTestID)}, agyTestID},
		{"brain root only", []string{filepath.Join(root, "brain")}, ""},
	} {
		if got := agyPresenceConversation(c.files); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A conversation whose lock is missing or free is open while an agy outside the node has its brain directory open,
// and taken for open when the agy processes cannot be read: never free for the companion's own agy acp.
func TestAgyPresenceProbeBrain(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "presence", agyTestID+".lock")
	withAgyBrainOpen(t, map[string][]int{agyOtherTestID: {7}}, true)
	if got := agyPresenceLockProbe(lock); got != agyLockMissing {
		t.Fatalf("another conversation open: %v, want missing", got)
	}
	withAgyBrainOpen(t, map[string][]int{agyTestID: {7}}, true)
	if got := agyPresenceLockProbe(lock); got != agyLockHeld {
		t.Fatalf("brain directory open: %v, want held", got)
	}
	withAgyBrainOpen(t, nil, false)
	if got := agyPresenceLockProbe(lock); got != agyLockHeld {
		t.Fatalf("processes unreadable: %v, want held", got)
	}
	withAgyBrainOpen(t, map[string][]int{agyTestID: {7}}, true)
	other := filepath.Join(dir, "presence", agyOtherTestID+".lock")
	if got := agyPresenceLockSweep([]string{lock, other}); got[0] != agyLockHeld || got[1] != agyLockMissing {
		t.Fatalf("sweep: %v", got)
	}
	// A lock the node cannot read (no /proc/locks): held when an agy has the conversation open, else still unknown,
	// for the transcript fallback, also when the processes cannot be read.
	if got := agyBrainState(agyLockUnknown, lock, map[string][]int{agyTestID: {7}}, true); got != agyLockHeld {
		t.Fatalf("unknown lock, brain open: %v", got)
	}
	if got := agyBrainState(agyLockUnknown, lock, nil, false); got != agyLockUnknown {
		t.Fatalf("unknown lock, processes unreadable: %v", got)
	}
}

// The agy processes the node started (the companion's agy acp under it) open brain directories as well, and so does an
// external companion's agy acp, which is not under it: only the others count. A process gone while it was read is
// skipped; a live one that cannot be read leaves the whole read unknown.
func TestAgyBrainHolders(t *testing.T) {
	self, live := os.Getpid(), os.Getppid() // live: a process of this user that runs, outside this test's tree
	oldProcs, oldFiles, oldACP := agyListProcs, agyProcFiles, agyIsACP
	t.Cleanup(func() { agyListProcs, agyProcFiles, agyIsACP = oldProcs, oldFiles, oldACP })
	agyListProcs = func(context.Context) (map[int]proc, error) {
		return map[int]proc{
			live: {ppid: 1, cmd: "agy"},     // a terminal's agy
			200:  {ppid: self, cmd: "node"}, // the built-in companion
			201:  {ppid: 200, cmd: "agy"},   // its agy acp
			202:  {ppid: 1, cmd: "agy"},     // an external companion's agy acp
			300:  {ppid: 1, cmd: "zsh"},
		}, nil
	}
	agyIsACP = func(pid int) bool { return pid == 201 || pid == 202 }
	agyProcFiles = func(_ context.Context, pid int) ([]string, bool) {
		if pid != live {
			t.Errorf("read the files of pid %d", pid)
		}
		return []string{"/a/brain/" + agyTestID, "/a/brain/" + agyOtherTestID + "/x"}, true
	}
	open, ok := agyBrainHolders(t.Context())
	if !ok || len(open[agyTestID]) != 1 || open[agyTestID][0] != live || len(open[agyOtherTestID]) != 1 || len(open) != 2 {
		t.Fatalf("open %v ok %v", open, ok)
	}
	agyProcFiles = func(context.Context, int) ([]string, bool) { return nil, false }
	if _, ok := agyBrainHolders(t.Context()); ok {
		t.Fatal("a live agy whose files cannot be read read as nothing open")
	}
	agyListProcs = func(context.Context) (map[int]proc, error) {
		return map[int]proc{1 << 30: {ppid: 1, cmd: "agy"}}, nil // gone by the time it is read
	}
	if open, ok := agyBrainHolders(t.Context()); !ok || len(open) != 0 {
		t.Fatalf("a gone agy: open %v ok %v", open, ok)
	}
}

// agyTerminalNode is a node whose companion lists agyTestID and would fail any call that reached it (no peer), with
// agy's data in a directory of its own where no presence lock exists.
func agyTerminalNode(t *testing.T) (*Node, string) {
	t.Helper()
	n, _, _ := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
	row := "agy-" + agyTestID
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil)
	companion.ready, companion.hello.Runtime = true, agyAgent
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: row, Agent: agyAgent, Status: proto.StatusIdle}})
	return n, row
}

// agy 1.5.24 with no lock on a conversation a terminal has open: a message is refused with the way to reach it, and
// never goes to the companion's agy acp, which would fork it (#23231).
func TestAgyTerminalWithoutLockRefusesNotForks(t *testing.T) {
	n, row := agyTerminalNode(t)
	withAgyBrainOpen(t, map[string][]int{agyTestID: {5555}}, true)
	for _, method := range []string{"session.send", proto.MethodSessionSendUnseen, "session.interrupt"} {
		_, err := request(t, n, method, map[string]any{"session_id": row, "text": "hi", "client_msg_id": "c-" + method})
		if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
			t.Fatalf("%s: %v, want %s", method, err, codeAgyInTerminal)
		}
	}
	// Nor through a route the manager leased to the companion, nor as a side chat (its native fork loads it).
	route := proto.SessionRouteRef{Kind: proto.SessionRouteRuntime, ID: runtimeRouteID(agyAgent, row)}
	_, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "hi", "client_msg_id": "c-route", "route": route})
	if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
		t.Fatalf("routed send: %v, want %s", err, codeAgyInTerminal)
	}
	_, err = request(t, n, "session.fork", map[string]any{"session_id": row, "text": "aside?", "side": true, "client_msg_id": "c-side"})
	if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
		t.Fatalf("side chat: %v, want %s", err, codeAgyInTerminal)
	}
}

// The same agy, started through persona-node agy, takes the message in its one conversation; a second agy with the
// conversation open as well leaves it refused, since which one shows it cannot be told.
func TestAgyTerminalWithoutLockTakesTheMessage(t *testing.T) {
	n, row := agyTerminalNode(t)
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK) // pid 4242 has agyTestID open, with a token
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
	if _, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "从手机来的", "client_msg_id": "c1"}); err != nil {
		t.Fatalf("send: %v", err)
	}
	if got := calls(); len(got) != 1 || got[0].path != agyLSService+"SendUserCascadeMessage" {
		t.Fatalf("the language server was asked %+v", got)
	}
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242, 5555}}, true)
	n.agyOutside = agyOutsideCache{} // the list's last scan
	if n.agyOutsideReachable(agyTestID) {
		t.Fatal("listed sendable while a second agy has it open")
	}
	_, err := request(t, n, "session.send", map[string]any{"session_id": row, "text": "again", "client_msg_id": "c2"})
	if code, _ := refusalOf(t, err); code != codeAgyInTerminal {
		t.Fatalf("two agy with it open: %v", err)
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("sent with two agy open: %+v", got)
	}
}

// A held message the manager sends again reaches a terminal agy with a token as the companion's rows answer it:
// unconfirmed when its line was not seen, never sent a second time.
func TestAgyOutsideSendUnseen(t *testing.T) {
	n, row := agyTerminalNode(t)
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK)
	withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
	_, err := request(t, n, proto.MethodSessionSendUnseen, map[string]any{"session_id": row, "text": "held", "client_msg_id": "h1"})
	if code, _ := refusalOf(t, err); code != proto.CodeEchoUnconfirmed {
		t.Fatalf("send_unseen: %v, want %s", err, proto.CodeEchoUnconfirmed)
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("send_unseen sent %+v", got)
	}
}

func TestAgyIsACPRecognizesLeadingGlobalFlags(t *testing.T) {
	oldArgv := processArgv
	t.Cleanup(func() { processArgv = oldArgv })
	cases := []struct {
		name string
		argv []string
		want bool
	}{
		{"plain acp", []string{"/usr/local/bin/agy", "acp"}, true},
		{"inbox settings before acp", []string{"/usr/local/bin/agy", "--settings", "/tmp/policy/settings.json", "acp", "--gemini-dir", "/tmp/policy/gemini", "--include-default-customizations=false"}, true},
		{"single-dash go flag before acp", []string{"agy", "-settings", "/tmp/policy/settings.json", "acp"}, true},
		{"inline settings before acp", []string{"agy", "--settings=/tmp/policy/settings.json", "acp"}, true},
		{"multiple global flags before acp", []string{"agy", "--gemini_dir", "/tmp/g", "--app_data_dir", "/tmp/a", "--log-file", "/tmp/agy.log", "--settings", "/tmp/s.json", "acp"}, true},
		{"double-dash directly before acp", []string{"agy", "--settings", "/tmp/s.json", "--", "acp"}, true},
		{"terminal interactive no args", []string{"agy"}, false},
		{"empty argv", nil, false},
		{"trailing value flag missing value", []string{"agy", "--settings"}, false},
		{"terminal settings value is acp", []string{"agy", "--settings", "acp"}, false},
		{"terminal print prompt is acp", []string{"agy", "-p", "acp"}, false},
		{"terminal continue flag", []string{"agy", "-c"}, false},
		{"double-dash before non-acp arg", []string{"agy", "--", "chat"}, false},
		{"triple-dash malformed flag fails closed", []string{"agy", "---settings", "/tmp/s.json", "acp"}, false},
		{"unknown leading flag fails closed", []string{"agy", "--unknown-flag", "acp"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			processArgv = func(int) ([]string, error) { return tc.argv, nil }
			if got := agyIsACP(9999); got != tc.want {
				t.Fatalf("agyIsACP(%q) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
	t.Run("unreadable argv fails closed", func(t *testing.T) {
		processArgv = func(int) ([]string, error) { return nil, errors.New("unreadable") }
		if agyIsACP(9999) {
			t.Fatal("agyIsACP returned true on processArgv error")
		}
	})

	// End-to-end through agyBrainHolders using real agyIsACP: external Inbox/Guest ACP worker with
	// leading --settings must be skipped, while a terminal agy and an unreadable-argv agy are kept.
	t.Run("agyBrainHolders skips external inbox acp worker end-to-end", func(t *testing.T) {
		oldProcs, oldFiles := agyListProcs, agyProcFiles
		t.Cleanup(func() { agyListProcs, agyProcFiles = oldProcs, oldFiles })
		live := os.Getppid()
		const inboxACP = 4001
		const unreadPID = 4002
		agyListProcs = func(context.Context) (map[int]proc, error) {
			return map[int]proc{
				live:      {ppid: 1, cmd: "agy"},
				inboxACP:  {ppid: 1, cmd: "agy"},
				unreadPID: {ppid: 1, cmd: "agy"},
			}, nil
		}
		processArgv = func(pid int) ([]string, error) {
			switch pid {
			case inboxACP:
				return []string{"/usr/local/bin/agy", "--settings", "/tmp/policy/settings.json", "acp", "--gemini-dir", "/tmp/policy/gemini"}, nil
			case live:
				return []string{"agy", "--settings", "/tmp/user.json"}, nil
			default:
				return nil, errors.New("EPERM")
			}
		}
		agyProcFiles = func(_ context.Context, pid int) ([]string, bool) {
			if pid == inboxACP {
				t.Errorf("agyBrainHolders inspected files of external Inbox ACP worker pid %d", pid)
			}
			if pid == live {
				return []string{"/a/brain/" + agyTestID}, true
			}
			return []string{"/a/brain/" + agyOtherTestID}, true
		}
		open, ok := agyBrainHolders(t.Context())
		if !ok || len(open) != 2 || len(open[agyTestID]) != 1 || open[agyTestID][0] != live || len(open[agyOtherTestID]) != 1 || open[agyOtherTestID][0] != unreadPID {
			t.Fatalf("agyBrainHolders = %v (ok=%v), want live + unreadPID only", open, ok)
		}
	})
}

// On a busy machine, several terminal processes can exhaust the shared
// presence budget even when each individual file list is readily available.
// An inconclusive scan blocks even an unrelated Companion's first message.
func TestAgyBrainHoldersShareProbeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oldProcs, oldFiles, oldACP := agyListProcs, agyProcFiles, agyIsACP
		defer func() { agyListProcs, agyProcFiles, agyIsACP = oldProcs, oldFiles, oldACP }()
		agyListProcs = func(context.Context) (map[int]proc, error) {
			return map[int]proc{42101: {cmd: "agy"}, 42102: {cmd: "agy"}, 42103: {cmd: "agy"}, 42104: {cmd: "agy"}}, nil
		}
		agyIsACP = func(pid int) bool { return pid == 42104 }
		agyProcFiles = func(ctx context.Context, pid int) ([]string, bool) {
			if pid == 42104 {
				t.Error("examined the companion's own worker")
			}
			select {
			case <-ctx.Done():
				return nil, false
			case <-time.After(agyPresenceProbeTimeout * 2 / 5):
			}
			if pid == 42101 {
				return []string{"/root/brain/" + agyTestID}, true
			}
			return nil, true
		}
		ctx, cancel := context.WithTimeout(t.Context(), agyPresenceProbeTimeout)
		defer cancel()
		open, ok := agyBrainHolders(ctx)
		if !ok || len(open[agyTestID]) != 1 || agyBrainState(agyLockMissing, agyOtherTestID+".lock", open, ok) != agyLockMissing {
			t.Fatalf("presence timed out or lost a terminal holder: ok=%v, open=%v", ok, open)
		}
	})
}

func TestAgyBrainHoldersMultipleBatches(t *testing.T) {
	oldProcs, oldFiles, oldACP := agyListProcs, agyProcFiles, agyIsACP
	t.Cleanup(func() { agyListProcs, agyProcFiles, agyIsACP = oldProcs, oldFiles, oldACP })
	live := os.Getppid()
	agyListProcs = func(context.Context) (map[int]proc, error) {
		ps := map[int]proc{live: {ppid: 1, cmd: "agy"}}
		for i := range 8 {
			ps[(1<<30)+i] = proc{ppid: 1, cmd: "agy"}
		}
		return ps, nil
	}
	agyIsACP = func(int) bool { return false }
	agyProcFiles = func(_ context.Context, pid int) ([]string, bool) {
		if pid == 1<<30 {
			return nil, false
		} // exited between enumeration and inspection
		return []string{"/a/brain/" + agyTestID}, true
	}
	if open, ok := agyBrainHolders(t.Context()); !ok || len(open[agyTestID]) != 8 {
		t.Fatalf("missed holders across batches: %v, %v", open, ok)
	}
	agyProcFiles = func(_ context.Context, pid int) ([]string, bool) { return nil, pid != live }
	if _, ok := agyBrainHolders(t.Context()); ok {
		t.Fatal("incomplete scan treated a live process as absent")
	}
}
