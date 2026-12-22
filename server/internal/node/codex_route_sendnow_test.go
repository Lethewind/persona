//go:build !node_shard || node_codex

package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Real-UI round 4 (#21867): on a default /t pane Codex the manager leases the
// app_server route (bestAvailableRoute ties the live app_server and terminal
// routes and "app_server" sorts first). session.queue.send_now used to be on
// handleMethod's forceAppServer codex_read_only blacklist, so the Web's Send
// now was a guaranteed 409 even though sendCodexQueuedNow is the app-server
// reconcile. It must stay reachable under that lease. The un-routed external
// Codex stays read-only and is covered by the existing external-codex tests.
func TestCodexSendNowReachableUnderLeasedAppServerRoute(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(context.Background(), id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	// The real default /t session is a live herdr pane agent; sendQueuedNow
	// branches to the Codex reconcile from n.agent(id). Register it only after
	// seeding so the seed stays on the app-server test wire.
	n.mu.Lock()
	n.agents = map[string]host.Agent{id: {Agent: "codex", PaneID: "wR:p1", AgentStatus: proto.StatusWorking}}
	n.mu.Unlock()
	c := n.codices.remotes["one"]
	c.mu.Lock()
	th := c.threads[remoteRaw]
	th.status, th.turn = proto.StatusWorking, "review-turn"
	c.threads[remoteRaw] = th
	c.mu.Unlock()

	deleted := false
	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			data := []any{}
			if !deleted {
				data = append(data, queuedEntryFixture("q1", "route marker"))
			}
			return map[string]any{"data": data}, true
		case "thread/queue/delete":
			deleted = true
			return map[string]any{}, true
		case "turn/steer":
			return map[string]any{}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	ctx := withSessionRoute(context.Background(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "one",
	})
	if _, err := n.handleMethod(ctx, "session.queue.send_now",
		[]byte(`{"session_id":"`+id+`"}`)); err != nil {
		t.Fatalf("Send now must be reachable under the leased app_server route: %v", err)
	}
	if f.count("turn/steer") != 1 || f.count("thread/queue/delete") != 1 {
		t.Fatalf("want one steer and one delete, got steer=%d delete=%d",
			f.count("turn/steer"), f.count("thread/queue/delete"))
	}
}
