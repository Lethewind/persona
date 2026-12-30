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
	n, f := workingCodexQueue(t, queuedEntryFixture("q1", "route marker"))
	id := f.id
	// The real default /t session is a live herdr pane agent; sendQueuedNow
	// branches to the Codex reconcile from n.agent(id). Register it only after
	// seeding so the seed stays on the app-server test wire.
	seedLiveAgents(n, map[string]host.Agent{id: {Agent: "codex", PaneID: "wR:p1", AgentStatus: proto.StatusWorking}})

	ctx := withSessionRoute(context.Background(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "one",
	})
	if _, err := n.handleMethod(ctx, "session.queue.send_now",
		[]byte(`{"session_id":"`+id+`","expected_queue_revision":"`+terminalRevision("q1")+`"}`)); err != nil {
		t.Fatalf("Send now must be reachable under the leased app_server route: %v", err)
	}
	if f.count("turn/steer") != 1 || f.count("thread/queue/delete") != 1 {
		t.Fatalf("want one steer and one delete, got steer=%d delete=%d",
			f.count("turn/steer"), f.count("thread/queue/delete"))
	}
}
