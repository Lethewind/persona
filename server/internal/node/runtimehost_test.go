//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/bridgehub"
	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func companionHelloTestHost(ctx context.Context) (*RuntimeHost, <-chan struct{}) {
	rh := NewRuntimeHost("test", "", "runtime.sock")
	rh.logger = log.New(io.Discard, "", 0)
	wake := make(chan struct{}, 1)
	rh.ctx, rh.socketCheck = ctx, wake
	return rh, wake
}

func wantCompanionSocketWake(t *testing.T, wake <-chan struct{}, want bool) {
	t.Helper()
	var woke bool
	select {
	case <-wake:
		woke = true
	default:
	}
	if woke != want {
		t.Fatalf("socket worker wake = %t, want %t", woke, want)
	}
}

func TestCompanionHelloTimeoutsShareSocketCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("early checks are for the Unix runtime socket")
	}
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		rh, wake := companionHelloTestHost(ctx)
		var agy, opencode companionHello
		defer agy.watch(ctx, rh, nil)()
		gap := companionCheckWindow / 2
		synctest.Sleep(gap)
		defer opencode.watch(ctx, rh, nil)()
		synctest.Sleep(companionHelloGrace - gap - time.Nanosecond)
		wantCompanionSocketWake(t, wake, false)
		synctest.Sleep(time.Nanosecond)
		wantCompanionSocketWake(t, wake, true)
		// A worker could have drained the first wake before this second timeout.
		synctest.Sleep(gap)
		wantCompanionSocketWake(t, wake, false)
		synctest.Sleep(2 * companionHelloGrace)
		wantCompanionSocketWake(t, wake, false)
	})
}

func TestCompanionHelloWaitEndsWithLaunch(t *testing.T) {
	for _, reason := range []string{"registered before start returned", "registered after start", "runner exited", "yielded", "context canceled", "named pipe"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				rh, wake := companionHelloTestHost(t.Context())
				rh.opencode().instance = "builtin-test"
				register := func() {
					conn, hello := startOpencodeHello(t, ctx, rh, opencodeRuntimeID, "builtin-test")
					if err := <-hello; err != nil {
						conn.Close()
						t.Fatal(err)
					}
					_ = conn.Close()
				}
				if reason == "registered before start returned" {
					register()
				}
				if reason == "named pipe" {
					rh.pipe = `\\.\pipe\persona-test-runtime`
				}
				exited := make(chan struct{})
				rh.opencode().mu.Lock()
				stop := rh.opencode().hello.watch(ctx, rh, exited)
				rh.opencode().mu.Unlock()
				defer stop()
				switch reason {
				case "registered after start":
					register()
				case "runner exited":
					close(exited)
				case "yielded":
					stop()
				case "context canceled":
					cancel()
				}
				synctest.Sleep(companionHelloGrace)
				wantCompanionSocketWake(t, wake, false)
			})
		})
	}
}

func TestCompanionHelloIgnoresExternalAndPreviousInstances(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("early checks are for the Unix runtime socket")
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		rh, wake := companionHelloTestHost(ctx)
		var previous companionHello
		stopPrevious := previous.watch(ctx, rh, nil)
		stopPrevious()
		rh.opencode().instance = "current"
		defer rh.opencode().hello.watch(ctx, rh, nil)()
		for _, id := range []string{opencodeRuntimeID + "-external", opencodeRuntimeID} {
			conn, hello := startOpencodeHello(t, ctx, rh, id, "previous")
			defer conn.Close()
			if err := <-hello; err != nil {
				t.Fatal(err)
			}
		}
		synctest.Sleep(companionHelloGrace)
		wantCompanionSocketWake(t, wake, true)
	})
}

// A resident node's runtimes connect before any hub does and stay connected while the hub reconnects: the next
// connection lists their sessions in its first list, and drives them, with no reconnect on the runtime's side. They
// hear the hub come and go.
func TestRuntimeStaysAcrossHubConnections(t *testing.T) {
	rh := sharedHost(t)
	rt := dialRuntimeAt(t, rh.path, dshHello()) // no hub yet
	if hub, _ := rt.helloR["hub"].(bool); hub {
		t.Fatal("hello said a hub is connected before one was")
	}
	if f, _ := json.Marshal(rt.helloR["features"]); string(f) != `["prefer_running","resume_argv","handover","transcript","launchers","start_params","modes","resume","codex_thread","unlisted_transcripts","workspaces","usage","session_live","usage_windows","leader_tools","supervision_policy","a2a_mcp","remote_agent","memory_tools","codex_claims","input","runtime_pools","keep_sessions","agy_conversation"]` {
		t.Fatalf("features %s", f)
	}
	_ = rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "session-1", "status": "done"}}})
	waitFor(t, "the list kept without a hub", func() bool { return len(rh.reg.appendSessions(nil)) == 1 })

	a, _ := runtimeNodeOn(t, rh)
	if _, ok := listed(t, a)["session-1"]; !ok {
		t.Fatal("the first hub connection does not list what the runtime said before it")
	}
	waitFor(t, "told a hub is here", func() bool { return slices.Equal(rt.hubStates(), []bool{true}) })
	if _, err := nodeCall(t, a, "session.watch", map[string]any{"session_id": "session-1", "since_seq": 3}); err != nil {
		t.Fatal(err)
	}

	detachTestHub(rh, a) // that connection ends
	waitFor(t, "told the hub left", func() bool { return slices.Equal(rt.hubStates(), []bool{true, false}) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := rt.peer.Call(ctx, "interaction.create", map[string]any{"interaction": map[string]any{"kind": "permission", "session_id": "session-1"}}, nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "node_gone" {
		t.Fatalf("an ask without a hub: %v (want node_gone, so the runtime asks again once one is back)", err)
	}

	b, _ := runtimeNodeOn(t, rh) // the hub reconnected
	if _, ok := listed(t, b)["session-1"]; !ok {
		t.Fatal("the next connection does not list the runtime's session")
	}
	rh.reg.mu.Lock()
	watching := len(rh.reg.watching)
	rh.reg.mu.Unlock()
	if watching != 0 {
		t.Fatal("the last connection's watches carried over (the hub watches afresh)")
	}
	if _, err := nodeCall(t, b, "session.send", map[string]any{"session_id": "session-1", "text": "back", "client_msg_id": "m-1"}); err != nil {
		t.Fatal(err)
	}
	if len(rt.got("session.send")) != 1 {
		t.Fatal("the same runtime connection does not get the next connection's send")
	}
	waitFor(t, "told a hub is here again", func() bool { return slices.Equal(rt.hubStates(), []bool{true, false, true}) })

	// A late end of the old connection (after the new one attached) changes nothing.
	detachTestHub(rh, a)
	time.Sleep(50 * time.Millisecond)
	if rh.current() != b || len(rt.hubStates()) != 3 {
		t.Fatalf("a stale detach took over: current %p, hub pushes %v", rh.current(), rt.hubStates())
	}
}

// A node serving its one connection itself (no resident node) still opens and closes its own runtime socket with it.
func TestRuntimeOwnSocketWithoutResidentNode(t *testing.T) {
	n, _ := runtimeNode(t)
	if n.runtimeHost == nil || n.runtimeHost.reg != n.runtimes || n.runtimeHost.current() != n {
		t.Fatal("no host of its own")
	}
	rt := dialRuntime(t, n, dshHello())
	if hub, _ := rt.helloR["hub"].(bool); !hub {
		t.Fatal("hello on a node serving a hub said no hub")
	}
}

func TestRuntimeBindingReplacedOnSameEndpoint(t *testing.T) {
	n, _ := testNode(t)
	rh := newNodeTestRuntime(n, "")
	detach := rh.attach(n)
	first := rh.hub.Snapshot()
	disconnect := rh.attach(n)
	detach()
	if first.Current() || rh.current() != n {
		t.Fatal("obsolete detach removed the replacement")
	}
	disconnect()
	if rh.current() != nil {
		t.Fatal("stale connection after detach")
	}
}

// TestRuntimeHostBridgeRegistryWiring binds every bridgeDrivers row to state and
// hooks; the exhaustive 9-driver table is in bridgehub and attach/detach in the
// lifecycle/engine-shutdown tables.
func TestRuntimeHostBridgeRegistryWiring(t *testing.T) {
	rh := testRuntimeHost(t, "test", "runtime.sock")
	if rh.bridges.Len() != len(bridgeDrivers) || len(bridgeDrivers) != 9 {
		t.Fatalf("registry=%d rows=%d, want 9", rh.bridges.Len(), len(bridgeDrivers))
	}
	// Each typed accessor must return the registry-owned pointer, never a second state.
	accessorState := map[string]any{
		cursor.ECursorACPRuntimeID: rh.cursorACP(), agyDesktopRuntimeID: rh.agyDesktop(), kiroRuntimeID: rh.kiro(),
		opencodeRuntimeID: rh.opencode(), agyRuntimeID: rh.agy(), proto.EnginePaseo: rh.paseo(),
		proto.EngineOrca: rh.orca(), proto.EngineCindy: rh.cindy(), proto.EngineT3Code: rh.t3code(),
	}
	for _, d := range bridgeDrivers {
		e, err := rh.bridges.Resolve(bridgehub.LocalKey(d.family))
		if err != nil || e.Driver() != d.family || e.State() == nil || !e.HooksBound() || accessorState[d.family] != e.State() {
			t.Fatalf("bridge %s not fully wired: err=%v entry=%+v", d.family, err, e)
		}
		e.Enable(false) // never-started host: disable/stop are safe no-ops
		e.Stop("wiring test")
	}
	if _, err := rh.bridges.Resolve(bridgehub.LocalKey("missing")); !errors.Is(err, bridgehub.ErrNotFound) {
		t.Fatalf("missing key error=%v, want bridgehub.ErrNotFound", err)
	}
}

// TestRuntimeHostBridgeShapeIsOneRegistry pins W5-7: one bridgehub.Registry and
// no per-driver bridge fields, so a ninth driver is a table row, not a struct field.
func TestRuntimeHostBridgeShapeIsOneRegistry(t *testing.T) {
	rt := reflect.TypeOf(RuntimeHost{})
	legacy := map[string]bool{"paseo": true, "orca": true, "cindy": true, "t3code": true, "agy": true, "agyDesktop": true, "opencode": true, "kiro": true, "cursorACP": true}
	registry, old := 0, 0
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.Type == reflect.TypeOf(bridgehub.Registry{}) {
			registry++
		}
		if legacy[f.Name] {
			old++
		}
	}
	if registry != 1 || old != 0 {
		t.Fatalf("bridge fields registry=%d legacy=%d, want 1/0", registry, old)
	}
}
