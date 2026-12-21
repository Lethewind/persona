//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func dialKeepRuntime(t *testing.T, path string, hello map[string]any) (*rpc.Peer, map[string]any, func() [][]string) {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var keeps [][]string
	p := rpc.New("r", conn)
	p.OnRequest = func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		return map[string]any{"ok": true}, nil
	}
	p.OnEvent = func(event string, params json.RawMessage) {
		if event == "runtime.keep" {
			var body struct {
				Sessions []string `json:"sessions"`
			}
			if json.Unmarshal(params, &body) == nil {
				mu.Lock()
				keeps = append(keeps, slices.Clone(body.Sessions))
				mu.Unlock()
			}
		}
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	go func() { _ = p.Serve(serveCtx, conn) }()
	t.Cleanup(func() { serveCancel(); _ = conn.Close() })
	var res map[string]any
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := p.Call(ctx, "runtime.hello", hello, &res); err != nil {
		t.Fatalf("runtime.hello: %v", err)
	}
	return p, res, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(keeps)
	}
}

func TestRuntimeKeepHelloAndLiveConfigurePush(t *testing.T) {
	rh := sharedHost(t)
	n, _ := runtimeNodeOn(t, rh)

	// Connect runtime before keep_sessions is configured.
	_, hello1, keeps1 := dialKeepRuntime(t, rh.path, map[string]any{"runtime": "agy", "agent": "agy", "version": "1"})
	if _, has := hello1["keep_sessions"]; has {
		t.Fatalf("hello before keep_sessions configured should omit keep_sessions, got %v", hello1["keep_sessions"])
	}

	const mainSeg = "agy-00000000-0000-4000-8000-000000000001"
	const leadSeg = "agy-00000000-0000-4000-8000-000000000002"
	if _, err := nodeCall(t, n, "node.configure", map[string]any{
		"keep_sessions": []string{leadSeg, mainSeg},
	}); err != nil {
		t.Fatalf("node.configure keep_sessions: %v", err)
	}

	waitFor(t, "connected runtime receives runtime.keep", func() bool {
		got := keeps1()
		return len(got) == 1 && slices.Equal(got[0], []string{mainSeg, leadSeg})
	})

	// A runtime connecting after keep_sessions is configured receives it atomically in runtime.hello.
	_, hello2, keeps2 := dialKeepRuntime(t, rh.path, map[string]any{"runtime": "agy-desktop", "agent": "agy", "version": "1"})
	rawKeep, _ := json.Marshal(hello2["keep_sessions"])
	wantKeep, _ := json.Marshal([]string{mainSeg, leadSeg})
	if string(rawKeep) != string(wantKeep) {
		t.Fatalf("hello keep_sessions = %s, want %s", rawKeep, wantKeep)
	}

	// Updating keep_sessions pushes a fresh runtime.keep to all connected runtimes.
	const rotatedSeg = "agy-00000000-0000-4000-8000-000000000003"
	if _, err := nodeCall(t, n, "node.configure", map[string]any{
		"keep_sessions": []string{rotatedSeg},
	}); err != nil {
		t.Fatalf("node.configure updated keep_sessions: %v", err)
	}
	waitFor(t, "both runtimes receive updated runtime.keep", func() bool {
		g1, g2 := keeps1(), keeps2()
		return len(g1) == 2 && slices.Equal(g1[1], []string{rotatedSeg}) &&
			len(g2) == 1 && slices.Equal(g2[0], []string{rotatedSeg})
	})

	// Clearing keep_sessions pushes an explicit empty list.
	if _, err := nodeCall(t, n, "node.configure", map[string]any{
		"keep_sessions": []string{},
	}); err != nil {
		t.Fatalf("node.configure clear keep_sessions: %v", err)
	}
	waitFor(t, "connected runtime receives empty runtime.keep", func() bool {
		g1 := keeps1()
		return len(g1) == 3 && len(g1[2]) == 0
	})
}

func TestBoundQuietAgyAssistantsKeepsActiveLogicalSegmentsAndStaysFailClosedForMissing(t *testing.T) {
	n, _ := runtimeNode(t)
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	assistant := func(id string) {
		n.state.put(id, sessionState{Launcher: agyAgent, Cwd: t.TempDir(), RuntimeAssistant: true})
	}
	var rows []proto.Session
	addRow := func(id string, age time.Duration) {
		assistant(id)
		rows = append(rows, proto.Session{SessionID: id, Agent: agyAgent, Status: proto.StatusIdle, UpdatedAt: now.Add(-age)})
	}
	for i := range maxAssistantOffline + 25 {
		addRow(fmt.Sprintf("agy-00000000-0000-4000-8000-%012d", i+100), time.Duration(i)*time.Minute)
	}
	const mainPhysical = "agy-00000000-0000-4000-8000-000000000001"
	const leadPhysical = "agy-00000000-0000-4000-8000-000000000002"
	const deletedPhysical = "agy-00000000-0000-4000-8000-000000000099"
	addRow(mainPhysical, 3*time.Hour)
	addRow(leadPhysical, 10*24*time.Hour)

	// Kept list includes active physical segments plus a deleted physical ID not present in rows.
	n.setKept([]string{mainPhysical, leadPhysical, deletedPhysical})

	got := n.boundQuietAgyAssistants(rows, now)
	listed := make(map[string]bool, len(got))
	for _, r := range got {
		listed[r.SessionID] = true
	}
	if !listed[mainPhysical] || !listed[leadPhysical] {
		t.Fatalf("kept active physical segments dropped: main=%v lead=%v", listed[mainPhysical], listed[leadPhysical])
	}
	if listed[deletedPhysical] {
		t.Fatal("deleted physical session must stay fail-closed and never be fabricated into the list")
	}
	if len(got) != maxAssistantOffline+2 {
		t.Fatalf("listed %d rows, want %d (newest %d quiet + 2 kept)", len(got), maxAssistantOffline+2, maxAssistantOffline)
	}
}
