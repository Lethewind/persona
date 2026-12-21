//go:build !node_shard || node_agy

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// fakeAgyTerminal stands in for an agy in a terminal no engine runs that holds agyTestID's presence lock: pid 4242,
// started with token (none: ""), serving its language server on a loopback test server. It returns what the server
// was asked.
func fakeAgyTerminal(t *testing.T, token string, status int) func() []agyLSCall {
	t.Helper()
	var mu sync.Mutex
	var calls []agyLSCall
	ls := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls = append(calls, agyLSCall{path: r.URL.Path, token: r.Header.Get("X-Antigravity-Csrf-Token"), body: string(body)})
		mu.Unlock()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(ls.Close)
	host, port, _ := net.SplitHostPort(ls.Listener.Addr().String())
	p, _ := strconv.Atoi(port)

	oldProcs, oldToken, oldOf, oldListeners := agyListProcs, agyServerToken, agyPresenceOf, agyListeners
	t.Cleanup(func() {
		agyListProcs, agyServerToken, agyPresenceOf, agyListeners = oldProcs, oldToken, oldOf, oldListeners
	})
	agyListProcs = func(context.Context) (map[int]proc, error) {
		return map[int]proc{4242: {cmd: "agy"}, 4343: {cmd: "zsh"}, 4444: {cmd: "agy"}}, nil
	}
	agyServerToken = func(_ context.Context, pid int) string {
		if pid == 4242 {
			return token
		}
		return "" // 4444: an agy started without one, with another conversation
	}
	agyPresenceOf = func(_ context.Context, pid int) string {
		switch pid {
		case 4242:
			return agyTestID
		case 4444:
			return agyOtherTestID
		}
		t.Errorf("asked which conversation pid %d holds", pid)
		return ""
	}
	agyListeners = func(_ context.Context, pid int) []listener {
		if pid != 4242 {
			t.Errorf("asked for the listeners of pid %d", pid)
		}
		// The process's HTTPS port answers no health check; another process's port is never used.
		return []listener{{pid: 4242, addr: host, port: 1}, {pid: 9999, addr: host, port: p}, {pid: 4242, addr: host, port: p}}
	}
	return func() []agyLSCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]agyLSCall(nil), calls...)
	}
}

type agyLSCall struct{ path, token, body string }

// A message or an interrupt for a conversation an agy in a terminal no engine runs holds goes to that agy's own
// language server with the token it was started with, as the user's turn of that one conversation; without a token the
// node can read it is refused as before (agyoutside.go).
func TestAgyOutsideTerminalTakesTheMessage(t *testing.T) {
	n, _, _ := herdrNode(t)
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", dir)
	lock := writeAgyPresenceFile(t, dir, agyTestID)
	withAgyPresenceHooks(t, func(path string) agyLockState {
		if path == lock {
			return agyLockHeld
		}
		return agyLockMissing
	}, nil)
	acpRow := "agy-" + agyTestID
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil) // a call that reached it would fail: it has no peer
	companion.ready, companion.hello.Runtime = true, agyAgent
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: acpRow, Agent: agyAgent, Status: proto.StatusIdle}})
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK)

	res, err := request(t, n, "session.send", map[string]any{"session_id": acpRow, "text": "从手机来的", "client_msg_id": "c1"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if res["ok"] != true {
		t.Fatalf("send answered %v", res)
	}
	if _, err := request(t, n, "session.interrupt", map[string]any{"session_id": acpRow}); err != nil {
		t.Fatalf("interrupt: %v", err)
	}
	got := calls()
	if len(got) != 2 {
		t.Fatalf("the language server was asked %+v", got)
	}
	var send struct {
		Cascade string              `json:"cascadeId"`
		Items   []map[string]string `json:"items"`
	}
	if err := json.Unmarshal([]byte(got[0].body), &send); err != nil {
		t.Fatal(err)
	}
	if got[0].path != agyLSService+"SendUserCascadeMessage" || got[0].token != "tok-1" || send.Cascade != agyTestID ||
		len(send.Items) != 1 || send.Items[0]["text"] != "从手机来的" {
		t.Fatalf("send went as %+v", got[0])
	}
	if got[1].path != agyLSService+"CancelCascadeInvocation" || got[1].token != "tok-1" {
		t.Fatalf("interrupt went as %+v", got[1])
	}
	if !n.echoes.known(acpRow) {
		t.Fatal("the send's client_msg_id is not expected in the row's items")
	}

	// Another conversation an agy without a token holds is refused as before, and nothing reaches the server.
	other := writeAgyPresenceFile(t, dir, agyOtherTestID)
	withAgyPresenceHooks(t, func(path string) agyLockState {
		if path == lock || path == other {
			return agyLockHeld
		}
		return agyLockMissing
	}, nil)
	if _, err := request(t, n, "session.send", map[string]any{"session_id": "agy-" + agyOtherTestID, "text": "x"}); refusalCode(err) != codeAgyInTerminal {
		t.Fatalf("a send to an agy without a token: %v", err)
	}
	if len(calls()) != 2 {
		t.Fatal("a refused send reached a language server")
	}
}

// A conversation whose agy started without a token the node can read is refused with nothing sent, and a language
// server that refuses the call says not delivered.
func TestAgyOutsideTerminalRefusals(t *testing.T) {
	for _, c := range []struct {
		name, token string
		status      int
		code        string
	}{
		{name: "no token", token: "", status: http.StatusOK, code: codeAgyInTerminal},
		{name: "the token is refused", token: "stale", status: http.StatusUnauthorized, code: notDelivered},
	} {
		t.Run(c.name, func(t *testing.T) {
			n, _, _ := herdrNode(t)
			dir := t.TempDir()
			t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", dir)
			lock := writeAgyPresenceFile(t, dir, agyTestID)
			withAgyPresenceHooks(t, func(path string) agyLockState {
				if path == lock {
					return agyLockHeld
				}
				return agyLockMissing
			}, nil)
			n.runtimes = newRuntimeRegistry()
			calls := fakeAgyTerminal(t, c.token, c.status)
			_, err := request(t, n, "session.send", map[string]any{"session_id": "agy-" + agyTestID, "text": "x", "client_msg_id": "c1"})
			if refusalCode(err) != c.code {
				t.Fatalf("send: %v, want %s", err, c.code)
			}
			if c.token == "" && len(calls()) != 0 {
				t.Fatal("a call without a token reached the language server")
			}
		})
	}
}

// The session list keeps the row of a conversation such an agy holds sendable, and lists the one an agy without a token
// holds view only (#22517).
func TestMarkAgyExitedKeepsAReachableTerminalSendable(t *testing.T) {
	n, _, home := herdrNode(t)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", root)
	sweep := agyPresenceLockSweep
	agyPresenceLockSweep = func(paths []string) []agyLockState {
		states := make([]agyLockState, len(paths))
		for i := range states {
			states[i] = agyLockHeld
		}
		return states
	}
	t.Cleanup(func() { agyPresenceLockSweep = sweep })
	fakeAgyTerminal(t, "tok-1", http.StatusOK)

	caps := &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true}
	rows := []proto.Session{
		{SessionID: "agy-" + agyTestID, Agent: agyAgent, Status: proto.StatusIdle, Capabilities: caps},
		{SessionID: "agy-" + agyOtherTestID, Agent: agyAgent, Status: proto.StatusIdle, Capabilities: caps},
	}
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready, h.hello.Runtime = true, agyRuntimeID
	n.runtimes.setSessionList(h, rows, agyRowExtras{}, nil)
	list := append([]proto.Session(nil), rows...)
	n.markAgyExited(list)
	if list[0].ReadOnlyReason != "" || list[0].Capabilities != caps {
		t.Fatalf("the reachable terminal's row: %q %+v", list[0].ReadOnlyReason, list[0].Capabilities)
	}
	if list[1].ReadOnlyReason != proto.ReadOnlyAgyTerminal || list[1].Capabilities.Send {
		t.Fatalf("the unreachable terminal's row: %q %+v", list[1].ReadOnlyReason, list[1].Capabilities)
	}
}

// Two agy processes that both claim a conversation leave it out: which one has it open cannot be told.
func TestAgyOutsideHoldersDropATwiceClaimedConversation(t *testing.T) {
	oldProcs, oldToken, oldOf := agyListProcs, agyServerToken, agyPresenceOf
	t.Cleanup(func() { agyListProcs, agyServerToken, agyPresenceOf = oldProcs, oldToken, oldOf })
	agyListProcs = func(context.Context) (map[int]proc, error) {
		return map[int]proc{1: {cmd: "agy"}, 2: {cmd: "agy"}, 3: {cmd: "agy"}}, nil
	}
	agyServerToken = func(context.Context, int) string { return "t" }
	agyPresenceOf = func(_ context.Context, pid int) string {
		if pid == 3 {
			return agyOtherTestID
		}
		return agyTestID
	}
	got := agyOutsideHolders(context.Background())
	if _, ok := got[agyTestID]; ok || got[agyOtherTestID].pid != 3 {
		t.Fatalf("holders %+v", got)
	}
}

// `personad agy` adds a fresh token, and keeps one the environment already names.
func TestAgyTerminalEnv(t *testing.T) {
	env := AgyTerminalEnv([]string{"HOME=/h"}, "abc")
	if len(env) != 2 || env[1] != agyServerTokenEnv+"=abc" {
		t.Fatalf("env %v", env)
	}
	kept := []string{agyServerTokenEnv + "=old", "HOME=/h"}
	if env := AgyTerminalEnv(kept, "abc"); len(env) != 2 || env[0] != agyServerTokenEnv+"=old" {
		t.Fatalf("env %v", env)
	}
}

func TestAgyTerminalEnvReplacesEmptyAndWhitespaceToken(t *testing.T) {
	t.Run("empty_value_is_replaced", func(t *testing.T) {
		got := AgyTerminalEnv([]string{agyServerTokenEnv + "=", "HOME=/h"}, "abc")
		want := []string{"HOME=/h", agyServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("whitespace_value_is_replaced", func(t *testing.T) {
		got := AgyTerminalEnv([]string{"HOME=/h", agyServerTokenEnv + "=   \t"}, "abc")
		want := []string{"HOME=/h", agyServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("empty_prefix_before_valid_token_is_stripped", func(t *testing.T) {
		got := AgyTerminalEnv([]string{agyServerTokenEnv + "=", agyServerTokenEnv + "=old", "HOME=/h"}, "abc")
		want := []string{agyServerTokenEnv + "=old", "HOME=/h"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("does_not_mutate_caller_backing_array", func(t *testing.T) {
		backing := []string{"HOME=/h", "SENTINEL=keep"}
		got := AgyTerminalEnv(backing[:1], "abc")
		want := []string{"HOME=/h", agyServerTokenEnv + "=abc"}
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if backing[1] != "SENTINEL=keep" {
			t.Fatalf("caller backing array mutated: backing[1] = %q", backing[1])
		}
	})
}

func TestAgyOutsideReachablePreservesCacheAndTTLOnProbeError(t *testing.T) {
	t.Run("preserves_last_scan_on_listProcs_error", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		fakeAgyTerminal(t, "tok-1", http.StatusOK)
		withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
		if !n.agyOutsideReachable(agyTestID) {
			t.Fatal("not reachable after initial whole scan")
		}
		var calls int
		agyListProcs = func(context.Context) (map[int]proc, error) {
			calls++
			return nil, errors.New("ps failed")
		}
		n.agyOutside.at = time.Time{} // expire TTL
		if !n.agyOutsideReachable(agyTestID) {
			t.Fatal("transient listProcs error wiped cached reachable holder")
		}
		if !n.agyOutsideReachable(agyTestID) {
			t.Fatal("second call within TTL lost cached reachable holder")
		}
		if calls != 1 {
			t.Fatalf("listProcs calls within TTL = %d, want 1", calls)
		}
	})

	t.Run("preserves_last_scan_on_brain_probe_failure", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		fakeAgyTerminal(t, "tok-1", http.StatusOK)
		withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
		if !n.agyOutsideReachable(agyTestID) {
			t.Fatal("not reachable after initial whole scan")
		}
		withAgyBrainOpen(t, nil, false)
		n.agyOutside.at = time.Time{} // expire TTL
		if !n.agyOutsideReachable(agyTestID) {
			t.Fatal("transient brain probe failure wiped cached reachable holder")
		}
	})

	t.Run("honors_ttl_after_cold_probe_error", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		oldProcs := agyListProcs
		t.Cleanup(func() { agyListProcs = oldProcs })
		var calls int
		agyListProcs = func(context.Context) (map[int]proc, error) {
			calls++
			return nil, errors.New("ps failed")
		}
		if n.agyOutsideReachable(agyTestID) {
			t.Fatal("unexpected reachable on failed cold scan")
		}
		if n.agyOutsideReachable(agyOtherTestID) {
			t.Fatal("unexpected reachable on second cold-error lookup")
		}
		if calls != 1 {
			t.Fatalf("cold listProcs error bypassed TTL: calls = %d, want 1", calls)
		}
	})

	t.Run("clears_cache_when_valid_empty_scan_succeeds", func(t *testing.T) {
		n, _, _ := herdrNode(t)
		fakeAgyTerminal(t, "tok-1", http.StatusOK)
		withAgyBrainOpen(t, map[string][]int{agyTestID: {4242}}, true)
		if !n.agyOutsideReachable(agyTestID) {
			t.Fatal("not reachable after initial whole scan")
		}
		agyListProcs = func(context.Context) (map[int]proc, error) {
			return map[int]proc{}, nil
		}
		n.agyOutside.at = time.Time{} // expire TTL
		if n.agyOutsideReachable(agyTestID) {
			t.Fatal("still reachable after valid empty scan")
		}
	})
}

// A call that went out and got no answer may have reached agy: it is said as maybe delivered, so the echo record stays
// and nothing resends it; any other failure is a refusal with nothing delivered.
func TestAgyOutsideErrorSaysWhatMayHaveArrived(t *testing.T) {
	if err := agyOutsideError(errAgyUnconfirmed); !maybeDelivered(err) {
		t.Fatalf("no answer: %v", err)
	}
	if err := agyOutsideError(errors.New("HTTP 401, unauthenticated")); refusalCode(err) != notDelivered || maybeDelivered(err) {
		t.Fatalf("a refused call: %v", err)
	}
}

// A list scan cut short by its deadline keeps the last whole one instead of listing the terminal's row view only.
func TestAgyOutsideReachableKeepsTheLastWholeScan(t *testing.T) {
	n, _, _ := herdrNode(t)
	fakeAgyTerminal(t, "tok-1", http.StatusOK)
	if !n.agyOutsideReachable(agyTestID) {
		t.Fatal("not reachable after a whole scan")
	}
	agyListProcs = func(ctx context.Context) (map[int]proc, error) {
		<-ctx.Done()
		return map[int]proc{}, nil
	}
	n.agyOutside.at = time.Time{} // the TTL has passed
	if !n.agyOutsideReachable(agyTestID) {
		t.Fatal("a scan cut short replaced the last whole one")
	}
}

// While the Antigravity companion runs its own turn on the conversation, or within that turn's settle window, neither a
// message nor an interrupt goes to the terminal's language server (agy_acp_active, as agyTerminalDirect); afterwards both do.
func TestAgyOutsideTerminalWaitsForTheCompanionsTurn(t *testing.T) {
	n, _, _ := herdrNode(t)
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", dir)
	lock := writeAgyPresenceFile(t, dir, agyTestID)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	withAgyPresenceHooks(t, func(path string) agyLockState {
		if path == lock {
			return agyLockHeld
		}
		return agyLockMissing
	}, func() time.Time { return now })
	acpRow := "agy-" + agyTestID
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil)
	companion.ready, companion.hello.Runtime, companion.hello.Agent = true, agyAgent, agyAgent
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: acpRow, Agent: agyAgent, Status: proto.StatusIdle}})
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK)

	refused := func(when string) {
		t.Helper()
		for _, method := range []string{"session.send", "session.interrupt"} {
			_, err := request(t, n, method, map[string]any{"session_id": acpRow, "text": "x", "client_msg_id": "c-" + when})
			if code, data := refusalOf(t, err); code != notDelivered || data["reason"] != "agy_acp_active" {
				t.Fatalf("%s %s: %v", when, method, err)
			}
		}
		if len(calls()) != 0 {
			t.Fatalf("%s: the language server was called: %+v", when, calls())
		}
	}
	finish := n.runtimes.agyWorkBegin(companion, "session.send", acpRow)
	refused("during the companion's turn")
	finish(nil, true)
	now = now.Add(agyExportSettleWindow / 2)
	refused("in the settle window")

	now = now.Add(agyExportSettleWindow)
	if _, err := request(t, n, "session.send", map[string]any{"session_id": acpRow, "text": "x", "client_msg_id": "c-after"}); err != nil {
		t.Fatalf("send after the companion's turn settled: %v", err)
	}
	if _, err := request(t, n, "session.interrupt", map[string]any{"session_id": acpRow}); err != nil {
		t.Fatalf("interrupt after the companion's turn settled: %v", err)
	}
	if len(calls()) != 2 {
		t.Fatalf("after the turn settled the language server was asked %+v", calls())
	}
}

func TestSteerAgyOutsideTerminal(t *testing.T) {
	n, _, _ := herdrNode(t)
	n.runtimes = newRuntimeRegistry()
	calls := fakeAgyTerminal(t, "tok-1", http.StatusOK)
	old := agySummaryStatusFn
	t.Cleanup(func() { agySummaryStatusFn = old })
	agySummaryStatusFn = func(context.Context, string, string) (string, bool, error) {
		if len(calls()) == 0 {
			return "CASCADE_RUN_STATUS_RUNNING", true, nil
		}
		return "CASCADE_RUN_STATUS_IDLE", false, nil
	}
	_, err, handled := n.agyOutsideCall(t.Context(), "session.send", "agy-"+agyTestID, json.RawMessage(`{"steer":true}`), paneMessage{Text: "next"})
	got := calls()
	if !handled || err != nil || len(got) != 2 || got[0].path != agyLSService+"CancelCascadeInvocation" || got[1].path != agyLSService+"SendUserCascadeMessage" {
		t.Fatalf("handled %v, err %v, calls %v", handled, err, got)
	}
}
