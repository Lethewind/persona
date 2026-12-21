package resident

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestParseManagerEpochMode(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		enforce bool
	}{
		{"", false},
		{"observe", false},
		{"other", false},
		{"enforce", true},
		{" ENFORCE ", true},
	} {
		got := ParseManagerEpochMode(tc.raw)
		if got.IsEnforce() != tc.enforce || got.IsObserve() == tc.enforce {
			t.Fatalf("ParseManagerEpochMode(%q) = %s, enforce=%v", tc.raw, got, tc.enforce)
		}
	}
}

// newEpochRPCPair connects a real client/server rpc.Peer pair with AcceptEpoch=true on the server
// so tests exercise real inbound rpc.CallerEpoch(ctx) propagation (not outbound rpc.WithEpoch).
func newEpochRPCPair(t *testing.T, fence *ManagerEpochFence, conn *ConnEpoch, onEvent func(string)) *rpc.Peer {
	t.Helper()
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	t.Cleanup(func() {
		_ = ar.Close()
		_ = aw.Close()
		_ = br.Close()
		_ = bw.Close()
	})
	client := rpc.New("c", aw)
	server := rpc.New("s", bw)
	server.AcceptEpoch = true
	server.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if err := fence.CheckRPC(ctx, conn, method); err != nil {
			return nil, err
		}
		if method == "node.info" {
			var q nodeproto.NodeInfoQuery
			_ = json.Unmarshal(params, &q)
			fence.NoteHandshake(conn, q.ManagerScope, q.ManagerEpoch, rpc.CallerEpoch(ctx))
		}
		return map[string]any{"ok": true}, nil
	}
	server.OnEventContext = func(ctx context.Context, event string, _ json.RawMessage) {
		if fence.CheckRPC(ctx, conn, event) != nil {
			return
		}
		if onEvent != nil {
			onEvent(event)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() { _ = client.Serve(ctx, ar) }()
	go func() { _ = server.Serve(ctx, br) }()
	return client
}

func TestManagerEpochFenceRealPeerCombinationsAndEvents(t *testing.T) {
	fence := NewManagerEpochFence("")
	fence.SetMode(ManagerEpochModeEnforce)

	// (0, 5): no prior handshake epoch; frame epoch 5 advances highest["assistant"] to 5.
	var conn1 ConnEpoch
	c1 := newEpochRPCPair(t, fence, &conn1, nil)
	if err := c1.Call(rpc.WithEpoch(t.Context(), 5), "session.send", map[string]any{}, nil); err != nil {
		t.Fatalf("(0,5) Call err = %v, want nil", err)
	}
	if got := fence.Highest(DefaultManagerScope); got != 5 {
		t.Fatalf("Highest after (0,5) = %d, want 5", got)
	}

	// (7, 5): handshake epoch 7 advances highest to 7, then stale frame epoch 5 is rejected!
	var conn2 ConnEpoch
	events := make(chan string, 4)
	c2 := newEpochRPCPair(t, fence, &conn2, func(ev string) { events <- ev })
	if err := c2.Call(rpc.WithEpoch(t.Context(), 7), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 7, ManagerScope: DefaultManagerScope}, nil); err != nil {
		t.Fatalf("node.info(7) err = %v", err)
	}
	err := c2.Call(rpc.WithEpoch(t.Context(), 5), "session.send", map[string]any{}, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("(7,5) Call err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}

	// (5, 8): connection handshaked at 5, frame epoch 8 advances highest to 8 and passes.
	var conn3 ConnEpoch
	c3 := newEpochRPCPair(t, fence, &conn3, nil)
	if err := c3.Call(rpc.WithEpoch(t.Context(), 5), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 5, ManagerScope: DefaultManagerScope}, nil); err != nil {
		t.Fatalf("node.info(5) err = %v", err)
	}
	if err := c3.Call(rpc.WithEpoch(t.Context(), 8), "session.send", map[string]any{}, nil); err != nil {
		t.Fatalf("(5,8) Call err = %v, want nil", err)
	}
	if got := fence.Highest(DefaultManagerScope); got != 8 {
		t.Fatalf("Highest after (5,8) = %d, want 8", got)
	}

	// (5, 0) anti-bypass: omitting frame epoch on a stale conn (connEpoch=5 < highest=8) MUST still be rejected!
	err = c3.Call(t.Context(), "session.send", map[string]any{}, nil)
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("(5,0) anti-bypass Call err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}

	// Inbound OnEventContext: stale event dropped, fresh event delivered.
	if err := c2.NotifyContext(rpc.WithEpoch(t.Context(), 6), "terminal.input", map[string]any{"data": "stale"}); err != nil {
		t.Fatalf("NotifyContext stale: %v", err)
	}
	if err := c2.NotifyContext(rpc.WithEpoch(t.Context(), 8), "terminal.input", map[string]any{"data": "fresh"}); err != nil {
		t.Fatalf("NotifyContext fresh: %v", err)
	}
	select {
	case ev := <-events:
		if ev != "terminal.input" {
			t.Fatalf("event = %q, want terminal.input", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fresh inbound event")
	}
	// Only 1 event should have been delivered (the stale one was dropped before dispatch).
	select {
	case extra := <-events:
		t.Fatalf("stale inbound event was not dropped: got extra %q", extra)
	default:
	}
}

func TestManagerEpochFenceN1AndPersistence0600AndSymlinkRejected(t *testing.T) {
	dir := t.TempDir()
	permPath := filepath.Join(dir, "perm-occurrences.json")
	sidecar := filepath.Join(dir, "manager-epochs.json")

	r1 := New(permPath)
	fence1 := r1.ManagerEpochs()
	fence1.SetMode(ManagerEpochModeEnforce)

	// N-1 caller (epoch <= 0) passes unconditionally even in enforce mode.
	var n1Conn ConnEpoch
	cN1 := newEpochRPCPair(t, fence1, &n1Conn, nil)
	if err := cN1.Call(t.Context(), "session.send", map[string]any{}, nil); err != nil {
		t.Fatalf("N-1 Call err = %v, want nil", err)
	}

	// Advance epoch via NoteHandshake and verify atomic 0600 persistence.
	var conn1 ConnEpoch
	c1 := newEpochRPCPair(t, fence1, &conn1, nil)
	if err := c1.Call(rpc.WithEpoch(t.Context(), 7), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 7, ManagerScope: DefaultManagerScope}, nil); err != nil {
		t.Fatalf("node.info(7): %v", err)
	}
	if got := fence1.Highest(DefaultManagerScope); got != 7 {
		t.Fatalf("Highest = %d, want 7", got)
	}
	info, err := os.Stat(sidecar)
	if err != nil {
		t.Fatalf("stat sidecar: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("manager-epochs.json mode = %o, want 0600", perm)
	}

	// Simulate Resident process restart: new Resident reloads persisted high-water mark.
	r2 := New(permPath)
	fence2 := r2.ManagerEpochs()
	fence2.SetMode(ManagerEpochModeEnforce)
	if got := fence2.Highest(DefaultManagerScope); got != 7 {
		t.Fatalf("reloaded Highest = %d, want 7", got)
	}
	var staleConn ConnEpoch
	cStale := newEpochRPCPair(t, fence2, &staleConn, nil)
	if err := cStale.Call(rpc.WithEpoch(t.Context(), 5), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 5, ManagerScope: DefaultManagerScope}, nil); err != nil {
		t.Fatalf("stale node.info(5): %v", err)
	}
	err = cStale.Call(rpc.WithEpoch(t.Context(), 5), "session.send", map[string]any{}, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("stale write after restart err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}

	// Symlink sidecar must be ignored by loadLocked (non-regular file rejected).
	symDir := t.TempDir()
	target := filepath.Join(symDir, "target.json")
	if err := os.WriteFile(target, []byte(`{"scopes":{"assistant":99}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symSidecar := filepath.Join(symDir, "manager-epochs.json")
	if err := os.Symlink(target, symSidecar); err != nil {
		t.Fatal(err)
	}
	fSym := NewManagerEpochFence(symSidecar)
	if got := fSym.Highest(DefaultManagerScope); got != 0 {
		t.Fatalf("symlink sidecar loaded epoch %d, want 0", got)
	}
}

func TestManagerEpochFenceScopeIsolationAndEmptyFollowupDoesNotPoisonAssistant(t *testing.T) {
	fence := NewManagerEpochFence("")
	fence.SetMode(ManagerEpochModeEnforce)

	var connA, connB ConnEpoch
	cA := newEpochRPCPair(t, fence, &connA, nil)
	cB := newEpochRPCPair(t, fence, &connB, nil)

	if err := cA.Call(rpc.WithEpoch(t.Context(), 10), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 10, ManagerScope: "assistant"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := cB.Call(rpc.WithEpoch(t.Context(), 25), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 25, ManagerScope: "secondary-manager"}, nil); err != nil {
		t.Fatal(err)
	}
	// Follow-up empty NodeInfoQuery{} from secondary-manager carrying frame epoch 25 MUST preserve
	// ConnEpoch.scope == "secondary-manager" and MUST NOT poison highest["assistant"]!
	if err := cB.Call(rpc.WithEpoch(t.Context(), 25), "node.info", nodeproto.NodeInfoQuery{}, nil); err != nil {
		t.Fatal(err)
	}
	if fence.Highest("assistant") != 10 || fence.Highest("secondary-manager") != 25 {
		t.Fatalf("highest assistant=%d secondary=%d, want 10/25", fence.Highest("assistant"), fence.Highest("secondary-manager"))
	}
	// Assistant at epoch 10 MUST still succeed (was not poisoned to 25!).
	if err := cA.Call(rpc.WithEpoch(t.Context(), 10), "session.send", map[string]any{}, nil); err != nil {
		t.Fatalf("assistant epoch 10 after secondary empty node.info err = %v, want nil", err)
	}
	// Stale assistant at epoch 9 IS rejected.
	var staleA ConnEpoch
	cStaleA := newEpochRPCPair(t, fence, &staleA, nil)
	_ = cStaleA.Call(rpc.WithEpoch(t.Context(), 9), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 9, ManagerScope: "assistant"}, nil)
	err := cStaleA.Call(rpc.WithEpoch(t.Context(), 9), "session.send", map[string]any{}, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("stale assistant write err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}
}

func TestManagerEpochFenceConcurrentPersistMonotonicAndScopeBounds(t *testing.T) {
	sidecar := filepath.Join(t.TempDir(), "manager-epochs.json")
	fence := NewManagerEpochFence(sidecar)

	// Concurrent Observe calls must never regress persisted disk high-water mark.
	var wg sync.WaitGroup
	for e := int64(1); e <= 32; e++ {
		wg.Add(1)
		go func(ep int64) {
			defer wg.Done()
			fence.Observe(DefaultManagerScope, ep)
		}(e)
	}
	wg.Wait()
	reloaded := NewManagerEpochFence(sidecar)
	if got := reloaded.Highest(DefaultManagerScope); got != 32 {
		t.Fatalf("persisted Highest after concurrent Observe = %d, want 32", got)
	}

	// Scope length truncation (<=128) and scope count cap (<=64) while always preserving DefaultManagerScope.
	fCap := NewManagerEpochFence("")
	longScope := strings.Repeat("s", 200)
	fCap.Observe(longScope, 3)
	if fCap.Highest(longScope[:maxManagerScopeBytes]) != 3 {
		t.Fatal("long scope was not normalized to 128 bytes")
	}
	for i := 0; i < 100; i++ {
		fCap.Observe(fmt.Sprintf("scope-%03d", i), 2)
	}
	fCap.Observe(DefaultManagerScope, 11)
	if fCap.Highest(DefaultManagerScope) != 11 {
		t.Fatalf("DefaultManagerScope evicted or rejected under scope cap: got %d, want 11", fCap.Highest(DefaultManagerScope))
	}
	fCap.mu.Lock()
	nScopes := len(fCap.highest)
	fCap.mu.Unlock()
	if nScopes > maxManagerEpochScopes {
		t.Fatalf("tracked scopes = %d, want <= %d", nScopes, maxManagerEpochScopes)
	}
}

func TestManagerEpochFenceObserveVsEnforceAndReadOnlyWhitelist(t *testing.T) {
	fence := NewManagerEpochFence("")
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	var nowNano atomic.Int64
	nowNano.Store(base.UnixNano())
	var logs atomic.Int32
	fence.mu.Lock()
	fence.nowFn = func() time.Time { return time.Unix(0, nowNano.Load()) }
	fence.mu.Unlock()
	fence.SetLogf(func(string, ...any) { logs.Add(1) })

	var fresh, stale ConnEpoch
	cFresh := newEpochRPCPair(t, fence, &fresh, nil)
	cStale := newEpochRPCPair(t, fence, &stale, nil)
	_ = cFresh.Call(rpc.WithEpoch(t.Context(), 5), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 5, ManagerScope: "assistant"}, nil)
	_ = cStale.Call(rpc.WithEpoch(t.Context(), 3), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 3, ManagerScope: "assistant"}, nil)

	// Read-only methods (including fixed "usage.windows") pass even under enforce mode.
	fence.SetMode(ManagerEpochModeEnforce)
	for _, m := range []string{"ping", "node.info", "sessions.list", "session.items", "file.read", "git.status", "node.doctor", "usage.windows"} {
		if err := cStale.Call(rpc.WithEpoch(t.Context(), 3), m, map[string]any{}, nil); err != nil {
			t.Fatalf("stale read-only method %s err = %v, want nil", m, err)
		}
	}
	if got := fence.Stats().ReadOnlyAllowed(); got != 7 { // node.info short-circuits before CheckRPC counter
		t.Fatalf("ReadOnlyAllowed = %d, want 7", got)
	}

	// Write/exec/unknown methods fail closed under enforce mode.
	for _, m := range []string{"session.send", "assistant.send", "node.configure", "usage.windows.refresh", "unknown.future.write"} {
		err := cStale.Call(rpc.WithEpoch(t.Context(), 3), m, map[string]any{}, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
			t.Fatalf("enforce stale %s err = %v, want %s", m, err, nodeproto.CodeStaleManagerEpoch)
		}
	}
	if got := fence.Stats().EnforcedStaleTotal(); got != 5 {
		t.Fatalf("EnforcedStaleTotal = %d, want 5", got)
	}

	// Observe mode allows stale writes, counts them, and rate-limits logs to 1/min.
	fence.SetMode(ManagerEpochModeObserve)
	if err := cStale.Call(rpc.WithEpoch(t.Context(), 3), "session.send", map[string]any{}, nil); err != nil {
		t.Fatalf("observe stale #1 err = %v, want nil", err)
	}
	if err := cStale.Call(rpc.WithEpoch(t.Context(), 3), "assistant.send", map[string]any{}, nil); err != nil {
		t.Fatalf("observe stale #2 err = %v, want nil", err)
	}
	if logs.Load() != 1 {
		t.Fatalf("observe logs within 1m = %d, want 1", logs.Load())
	}
	nowNano.Store(base.Add(2 * time.Minute).UnixNano())
	if err := cStale.Call(rpc.WithEpoch(t.Context(), 3), "session.send", map[string]any{}, nil); err != nil {
		t.Fatalf("observe stale #3 err = %v, want nil", err)
	}
	if logs.Load() != 2 || fence.Stats().ObservedStaleTotal() != 3 {
		t.Fatalf("logs=%d observed=%d, want 2/3", logs.Load(), fence.Stats().ObservedStaleTotal())
	}
}

func TestManagerEpochFenceExcludesManagerHandoverHook8(t *testing.T) {
	// W5-1 Forward Hook #8: manager.handover MUST NEVER be whitelisted as read-only.
	for _, method := range []string{"manager.handover", "manager.handover.prepare", "manager.handover.commit"} {
		if IsReadOnlyManagerEpochMethod(method) {
			t.Fatalf("IsReadOnlyManagerEpochMethod(%q) = true, want false (W5-1 Hook #8)", method)
		}
	}

	fence := NewManagerEpochFence("")
	var fresh, stale ConnEpoch
	cFresh := newEpochRPCPair(t, fence, &fresh, nil)
	cStale := newEpochRPCPair(t, fence, &stale, nil)
	_ = cFresh.Call(rpc.WithEpoch(t.Context(), 5), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 5, ManagerScope: "assistant"}, nil)
	_ = cStale.Call(rpc.WithEpoch(t.Context(), 4), "node.info", nodeproto.NodeInfoQuery{ManagerEpoch: 4, ManagerScope: "assistant"}, nil)

	// Observe mode counts manager.handover as stale (NOT read-only allowed).
	fence.SetMode(ManagerEpochModeObserve)
	if err := cStale.Call(rpc.WithEpoch(t.Context(), 4), "manager.handover", map[string]any{}, nil); err != nil {
		t.Fatalf("observe manager.handover err = %v, want nil", err)
	}
	if st := fence.Stats(); st.ObservedStaleTotal() != 1 || st.ReadOnlyAllowed() != 0 {
		t.Fatalf("observe manager.handover stats: observed=%d readonly=%d, want 1/0", st.ObservedStaleTotal(), st.ReadOnlyAllowed())
	}

	// Enforce mode rejects stale manager.handover with CodeStaleManagerEpoch.
	fence.SetMode(ManagerEpochModeEnforce)
	err := cStale.Call(rpc.WithEpoch(t.Context(), 4), "manager.handover", map[string]any{}, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != nodeproto.CodeStaleManagerEpoch {
		t.Fatalf("enforce stale manager.handover err = %v, want %s", err, nodeproto.CodeStaleManagerEpoch)
	}

	// Fresh epoch succeeds on manager.handover.
	if err := cFresh.Call(rpc.WithEpoch(t.Context(), 5), "manager.handover", map[string]any{}, nil); err != nil {
		t.Fatalf("fresh manager.handover err = %v, want nil", err)
	}
}

func TestSwitchAdmissionCoversResumesAliasesAndNewWrites(t *testing.T) {
	for _, method := range []string{"assistant.turn_resume", "assistant.compact", "session.a2a.wake", "codex.answer",
		"session.source_send", "codex.owner_answer", "assistant.segment.input", "assistant.segment.restore",
		"session.switch", "start.keys", "session.start", "session.send", "future.resume"} {
		if !NeedsSwitchAdmission(method) {
			t.Errorf("unguarded %s", method)
		}
	}
	for _, method := range []string{"node.update.check_idle", "node.info", "ping", "sessions.list", "session.items"} {
		if NeedsSwitchAdmission(method) {
			t.Errorf("blocked inspection %s", method)
		}
	}
}
