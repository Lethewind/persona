//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// withHubSwitchWindow shortens or lengthens the window for one test.
func withHubSwitchWindow(t *testing.T, d time.Duration) {
	t.Helper()
	was := hubSwitchWindow
	hubSwitchWindow = d
	t.Cleanup(func() { hubSwitchWindow = was })
}

// awaitHubAsync runs awaitHub and hands back what it returned.
func awaitHubAsync(ctx context.Context, rh *RuntimeHost) <-chan runtimeEndpoint {
	got := make(chan runtimeEndpoint, 1)
	go func() { got <- rh.awaitHub(ctx) }()
	return got
}

func hubDown(rh *RuntimeHost, at time.Time) {
	rh.mu.Lock()
	rh.hub.Snapshot().Release()
	rh.hubGate.downLocked(at)
	rh.mu.Unlock()
}

func hubUp(rh *RuntimeHost, n *Node) {
	rh.mu.Lock()
	rh.hub.Bind(n)
	rh.hubGate.upLocked()
	rh.mu.Unlock()
}

func TestAwaitHubWithoutAnyHubFailsAtOnce(t *testing.T) {
	rh := &RuntimeHost{}
	start := time.Now()
	if n := rh.awaitHub(t.Context()); n != nil || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("a node that never had a hub: %v after %s, want nil at once", n, time.Since(start))
	}
}

func TestAwaitHubLongGoneFailsAtOnce(t *testing.T) {
	rh := &RuntimeHost{}
	hubDown(rh, time.Now().Add(-hubSwitchWindow-time.Second))
	start := time.Now()
	if n := rh.awaitHub(t.Context()); n != nil || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("a hub gone past the window: %v after %s, want nil at once", n, time.Since(start))
	}
}

func TestAwaitHubWaitsOutASwitch(t *testing.T) {
	rh := &RuntimeHost{}
	first := &Node{}
	hubUp(rh, first)
	if n := rh.awaitHub(t.Context()); n != first {
		t.Fatalf("a connected hub: %v, want the node serving it", n)
	}
	hubDown(rh, time.Now())
	got := awaitHubAsync(t.Context(), rh)
	select {
	case n := <-got:
		t.Fatalf("returned %v while the hub was switching, want it to wait", n)
	case <-time.After(200 * time.Millisecond):
	}
	next := &Node{}
	hubUp(rh, next)
	select {
	case n := <-got:
		if n != next {
			t.Fatalf("after the switch: %v, want the next node", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting after the hub came back")
	}
}

// A second loss before the first wait ends keeps the first loss's deadline: the window counts from when the hub went
// away, not from the latest flap.
func TestAwaitHubKeepsTheFirstLossAcrossAFlap(t *testing.T) {
	withHubSwitchWindow(t, 400*time.Millisecond)
	rh := &RuntimeHost{}
	hubDown(rh, time.Now())
	hubDown(rh, time.Now().Add(time.Hour)) // still down: not a new loss
	start := time.Now()
	if n := rh.awaitHub(t.Context()); n != nil {
		t.Fatalf("got %v, want nil once the window is over", n)
	}
	if took := time.Since(start); took < 300*time.Millisecond || took > 2*time.Second {
		t.Fatalf("waited %s, want about the 400 ms window", took)
	}
}

func TestAwaitHubEndsWithItsContext(t *testing.T) {
	rh := &RuntimeHost{}
	hubDown(rh, time.Now())
	ctx, cancel := context.WithCancel(t.Context())
	got := awaitHubAsync(ctx, rh)
	cancel()
	select {
	case n := <-got:
		if n != nil {
			t.Fatalf("got %v after the caller gave up", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("still waiting after the caller gave up")
	}
}

func TestMCPOpIDKeepsTheCallersOrMakesOne(t *testing.T) {
	if got := mcpOpID(" call-1 "); got != "call-1" {
		t.Fatalf("caller's id: %q", got)
	}
	a, b := mcpOpID(""), mcpOpID("")
	if len(a) != 36 || a == b {
		t.Fatalf("made ids %q, %q: want two different UUIDs", a, b)
	}
}

// A runtime's tool call made while the hub is switching (its connection ended moments ago) waits for the next
// connection and goes out on it with its operation id, instead of failing with "Persona hub is not connected".
func TestRuntimeToolCallWaitsForTheNextHubConnection(t *testing.T) {
	rh := sharedHost(t)
	rt := dialRuntimeAt(t, rh.path, dshHello())
	a, _ := runtimeNodeOn(t, rh)
	detachTestHub(rh, a) // the hub went away: a planned restart

	type answer struct {
		res proto.ToolResult
		err error
	}
	done := make(chan answer, 1)
	go func() {
		var res proto.ToolResult
		err := rt.peer.Call(context.Background(), "mcp.call",
			map[string]any{"name": "phone_contacts", "args": map[string]any{}, "op_id": "switch-call-1"}, &res)
		done <- answer{res, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("the call ended while the hub was switching: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}

	tap := &syncBuffer{}
	_, hub := runtimeNodeTapped(t, rh, tap) // the next hub connection
	calls := assistantHub(hub)
	select {
	case got := <-done:
		if got.err == nil && got.res.IsError && strings.Contains(toolText(got.res), "not connected") {
			t.Fatalf("the call failed instead of waiting: %+v", got.res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the call is still waiting after the hub came back")
	}
	waitFor(t, "the call reached the next hub with its id", func() bool {
		return strings.Contains(tap.String(), `"op_id":"switch-call-1"`)
	})

	// A call while connected carries an id as well; one is made when the runtime sends none.
	var res proto.ToolResult
	if err := rt.peer.Call(context.Background(), "mcp.call", map[string]any{"name": "phone_contacts", "args": map[string]any{}}, &res); err != nil {
		t.Fatal(err)
	}
	calls.mu.Lock()
	last := calls.calls[len(calls.calls)-1]
	calls.mu.Unlock()
	var p struct {
		OpID string `json:"op_id"`
	}
	if err := json.Unmarshal(last, &p); err != nil || len(p.OpID) != 36 {
		t.Fatalf("a call without an id reached the hub as %s", last)
	}
}

// A hub gone for longer than the window fails the call at once, as before.
func TestRuntimeToolCallFailsAtOnceAfterTheWindow(t *testing.T) {
	withHubSwitchWindow(t, 50*time.Millisecond)
	rh := sharedHost(t)
	rt := dialRuntimeAt(t, rh.path, dshHello())
	a, _ := runtimeNodeOn(t, rh)
	detachTestHub(rh, a)
	rh.mu.Lock()
	rh.hubGate.lost = time.Now().Add(-time.Second) // gone for longer than the window
	rh.mu.Unlock()
	start := time.Now()
	var res proto.ToolResult
	if err := rt.peer.Call(context.Background(), "mcp.call", map[string]any{"name": "phone_contacts", "args": map[string]any{}}, &res); err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(toolText(res), "not connected") || time.Since(start) > time.Second {
		t.Fatalf("after the window: %+v in %s, want \"not connected\" at once", res, time.Since(start))
	}
}

// toolText is a tool result's text.
func toolText(r proto.ToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}
