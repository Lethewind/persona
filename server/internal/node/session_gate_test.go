//go:build !node_shard || node_session

package node

import (
	"bytes"
	"context"
	"log"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// After a manager restart (a new Node attaches to a resident node's shared runtime host while
// the external runtime connection stays up), sessions reported afterwards must be pushed once
// the new connection's listing gate opens.
func TestRuntimeNewSessionPushedAfterHubReconnect(t *testing.T) {
	rh := sharedHost(t)
	a, hubA := runtimeNodeOn(t, rh)
	listed(t, a) // the manager's first sessions.list clears the listing gate
	rt := dialRuntimeAt(t, rh.path, map[string]any{
		"runtime":  agyRuntimeID,
		"agent":    agyAgent,
		"name":     "Antigravity",
		"version":  "0.1.0",
		"launcher": "agy",
		"caps":     map[string]any{"start": true, "send": true, "interrupt": true, "rename": true},
	})
	old := "agy-11111111-1111-4111-8111-111111111111"
	fresh := "agy-22222222-2222-4222-8222-222222222222"
	row := func(id string) map[string]any {
		return map[string]any{
			"session_id":         id,
			"status":             "idle",
			"cwd":                "/tmp",
			"title":              id[:12],
			"agent":              agyAgent,
			"started_by_persona": true,
		}
	}
	has := func(lists [][]proto.Session, id string) bool {
		for _, l := range lists {
			if slices.ContainsFunc(l, func(s proto.Session) bool { return s.SessionID == id }) {
				return true
			}
		}
		return false
	}
	_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{row(old)}})
	waitFor(t, "hub A pushed the old row", func() bool {
		hubA.mu.Lock()
		defer hubA.mu.Unlock()
		return has(hubA.lists, old)
	})

	// The manager restarts: the old connection ends, a new one attaches; the runtime connection stays.
	detachTestHub(rh, a)
	b, hubB := runtimeNodeOn(t, rh)
	listed(t, b)
	waitFor(t, "runtime told hub back", func() bool {
		st := rt.hubStates()
		return len(st) > 0 && st[len(st)-1]
	})

	_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{row(old), row(fresh)}})
	waitFor(t, "hub B pushed the new runtime row", func() bool {
		hubB.mu.Lock()
		defer hubB.mu.Unlock()
		return has(hubB.lists, fresh)
	})
	if _, ok := listed(t, b)[fresh]; !ok {
		t.Fatal("pushed to hub B but sessions.list misses the fresh row")
	}
}

// While a new connection's listing gate remains closed (sessionListingPending=true), pushes are
// suppressed, leave a rate-limited log entry that escalates to WARNING once the gate stays
// closed past sessionGateWarnAt, and sessions.exists fails closed (unavailable). Once the gate
// opens via sessions.list, the row is visible, gate-open is logged, and sessions.exists answers true.
func TestSessionGateClosedLogsRateLimitedWarning(t *testing.T) {
	oldEvery, oldWarn := sessionGateLogEvery, sessionGateWarnAt
	sessionGateLogEvery, sessionGateWarnAt = 120*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() {
		sessionGateLogEvery, sessionGateWarnAt = oldEvery, oldWarn
	})

	rh := sharedHost(t)
	a, _ := runtimeNodeOn(t, rh)
	listed(t, a)
	rt := dialRuntimeAt(t, rh.path, map[string]any{
		"runtime":  agyRuntimeID,
		"agent":    agyAgent,
		"name":     "Antigravity",
		"version":  "0.1.0",
		"launcher": "agy",
		"caps":     map[string]any{"start": true, "send": true, "interrupt": true, "rename": true},
	})
	detachTestHub(rh, a)
	b, hubB := runtimeNodeOn(t, rh)
	logs := &lockedLogBuffer{}
	b.logger = log.New(logs, "", 0)
	b.sessionListingPending.Store(true) // as Serve leaves it until the manager configures or lists
	b.mu.Lock()
	b.gateClosedSince = time.Now()
	b.mu.Unlock()

	fresh := "agy-33333333-3333-4333-8333-333333333333"
	pushFresh := func(title string) {
		_ = rt.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []map[string]any{{
				"session_id":         fresh,
				"status":             "working",
				"cwd":                "/tmp",
				"agent":              agyAgent,
				"started_by_persona": true,
				"title":              title,
			}},
		})
	}

	// Burst of pushes inside one rate-limit window should produce at most one deferred log.
	for i := 0; i < 4; i++ {
		pushFresh("burst-" + strings.Repeat("x", i+1))
	}
	waitFor(t, "the registry has the fresh row", func() bool {
		return slices.ContainsFunc(rh.reg.appendSessions(nil), func(s proto.Session) bool { return s.SessionID == fresh })
	})
	waitFor(t, "closed session listing gate logged", func() bool {
		return strings.Contains(logs.String(), "sessionListingPending")
	})
	firstCount := strings.Count(logs.String(), "sessionListingPending")
	if firstCount != 1 {
		t.Fatalf("rate-limited log count inside one window = %d, want 1\nlogs:\n%s", firstCount, logs.String())
	}

	// While the gate is closed, sessions.exists has no fresh published inventory and fails closed.
	if _, err := b.sessionsExists(context.Background(), devicewire.SessionsExistsParams{SessionID: wireids.SessionID(fresh)}); err == nil {
		t.Fatal("expected sessions.exists error while listing gate has never opened")
	}

	// Advance past sessionGateWarnAt and sessionGateLogEvery without sleeping, then trigger
	// another suppressed push and verify it escalates to WARNING.
	b.mu.Lock()
	b.gateClosedSince = time.Now().Add(-2 * time.Minute)
	b.gateDropLogAt = time.Now().Add(-2 * time.Minute)
	b.mu.Unlock()
	pushFresh("after-warn")
	waitFor(t, "escalated WARNING logged when gate stayed closed", func() bool {
		return strings.Contains(logs.String(), "WARNING: session list publish blocked")
	})

	if got := hubB.listCount(); got != 0 {
		t.Fatalf("pushes to hub B while gate is closed = %d, want 0", got)
	}
	if _, inPull := listed(t, b)[fresh]; !inPull {
		t.Fatal("sessions.list pull did not return the fresh row")
	}
	if !strings.Contains(logs.String(), "session list gate opened") {
		t.Fatalf("expected gate-opened log after sessions.list, got:\n%s", logs.String())
	}
	// Once sessions.list populated the fresh probe inventory, sessions.exists confirms presence.
	reply, err := b.sessionsExists(context.Background(), devicewire.SessionsExistsParams{SessionID: wireids.SessionID(fresh)})
	if err != nil || !reply.Exists {
		t.Fatalf("sessions.exists after gate opened = (%+v, %v), want exists=true", reply, err)
	}
}

func TestSessionsListMarksIncompleteWhileReadyRuntimeHasNotListed(t *testing.T) {
	n, _, _ := herdrNode(t)
	var logs bytes.Buffer
	n.logger = log.New(&logs, "", 0)
	n.runtimes = newRuntimeRegistry()
	addRuntime := func(h runtimeHello) *runtimeConn {
		c1, c2 := net.Pipe()
		t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
		rc := n.runtimes.add(rpc.New("node", c2))
		rc.ready, rc.hello = true, h
		return rc
	}
	conn := addRuntime(runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Name: "Antigravity"})

	// Non-publishing sessionList must not toggle the transition log state.
	_ = n.sessionList(context.Background(), false)
	if logs.Len() != 0 || n.listIncomplete.Load() {
		t.Fatalf("non-publishing sessionList toggled log state: incomplete=%v logs=%q", n.listIncomplete.Load(), logs.String())
	}
	n.mu.Lock()
	n.lastList = "stale-complete-key"
	n.mu.Unlock()
	if out, err := request(t, n, "sessions.list", map[string]any{}); err != nil || out["incomplete"] != true {
		t.Fatalf("sessions.list with unlisted runtime = (%+v, %v), want incomplete=true", out, err)
	}
	n.mu.Lock()
	cleared := n.lastList == ""
	n.mu.Unlock()
	if !cleared {
		t.Fatal("incomplete sessions.list reply did not clear n.lastList")
	}

	// Runtime unlisted during appendSessions that finishes before the post-build check.
	midPass := newCodexListPass()
	_ = n.sessionListIn(context.Background(), false, midPass)
	n.runtimes.setSessions(conn, nil)
	if !n.sessionListIncomplete(midPass, false) {
		t.Fatal("snapshot copied while runtime was unlisted must stay incomplete after it lists")
	}
	// Runtime that connects and delivers its first list after appendSessions but before post-build check.
	latePass := newCodexListPass()
	_ = n.sessionListIn(context.Background(), false, latePass)
	lateConn := addRuntime(runtimeHello{Runtime: "paseo", Name: "Paseo"})
	n.runtimes.setSessions(lateConn, []proto.Session{{SessionID: "paseo-1"}})
	if name, inc := n.runtimes.incompleteSince(latePass.runtimeSnap); !inc || name != "Paseo" || !n.sessionListIncomplete(latePass, false) {
		t.Fatalf("post-copy first-list runtime = (%q, %v), want (Paseo, true)", name, inc)
	}
	if out, err := request(t, n, "sessions.list", map[string]any{}); err != nil || out["incomplete"] != nil {
		t.Fatalf("sessions.list after all runtimes listed = (%+v, %v), want omitted incomplete", out, err)
	}
	if !strings.Contains(logs.String(), `unlisted_runtime="Antigravity"`) || !strings.Contains(logs.String(), "session list complete again") {
		t.Fatalf("expected runtime-named incomplete/complete transition logs, got:\n%s", logs.String())
	}
}

func TestSessionsListMarksIncompleteWhenCodexHomeUnavailable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		slowRoot := t.TempDir()
		slowHome := canonicalCodexHome(filepath.Join(slowRoot, ".codex"), n.home)
		writeThread(t, slowRoot, "aaaa0000-0000-4000-8000-000000000001", n.home, "first")
		n.configureCodex(proto.CodexConfig{Homes: []string{slowHome}})
		entered, unblock := blockCodexGlobsFor(t, n, slowHome, &codexAppDBGlob)
		n.indexCodexHome(slowHome, time.Time{})
		<-entered

		call := func() map[string]any {
			t.Helper()
			out, err := request(t, n, "sessions.list", map[string]any{})
			if err != nil {
				t.Fatalf("sessions.list: %v", err)
			}
			return out
		}
		if out := call(); out["incomplete"] != true {
			t.Fatalf("sessions.list with unavailable Codex home: incomplete=%v, want true", out["incomplete"])
		}
		unblock()
		if out := call(); out["incomplete"] != nil {
			t.Fatalf("sessions.list after Codex home recovered should omit incomplete, got %v", out["incomplete"])
		}
	})
}
