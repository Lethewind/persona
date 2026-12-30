//go:build !node_shard || node_codex

package node

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
)

// A busy Codex on the default manager terminal route with a ready app-server owner must be
// dispatched to the app-server queue path; without a matching live pane the #18551 lease
// fencing returns route_unavailable before any queue dispatch (#21867 acceptance).
func TestCodexTerminalQueueDispatchRequiresLivePaneAndBusyOwner(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")

	// No terminal route in ctx: the existing non-terminal behavior owns the decision.
	use, err := n.codexTerminalQueueDispatch(context.Background(), id)
	if err != nil || use {
		t.Fatalf("without a terminal route use=%v err=%v", use, err)
	}

	// A terminal route whose pane does not match any live agent is fenced.
	deadRoute := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: "herdr:w1:p404"}
	_, err = n.codexTerminalQueueDispatch(withSessionRoute(context.Background(), deadRoute), id)
	if code := rpcCode(err); code != codeRouteUnavailable {
		t.Fatalf("stale terminal lease must be %s, got %v", codeRouteUnavailable, err)
	}

	// Register a live Codex agent on the exact pane the route names, with the owner tracking
	// an active turn: dispatch must select the app-server queue path.
	pane := "herdr:w1:p7"
	route := proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: terminalRouteID(pane)}
	seedLiveAgents(n, map[string]host.Agent{id: {Agent: "codex", PaneID: pane, AgentStatus: proto.StatusWorking}})

	// Owner exists but the fixture thread is idle right after connect: not busy yet.
	use, err = n.codexTerminalQueueDispatch(withSessionRoute(context.Background(), route), id)
	if err != nil {
		t.Fatal(err)
	}
	if use {
		t.Fatal("idle owner must keep the terminal send path")
	}

	c := n.codices.remotes["one"]
	changeThread(c, func(t *remoteThread) { t.status, t.turn = proto.StatusWorking, "dispatch-turn" })

	use, err = n.codexTerminalQueueDispatch(withSessionRoute(context.Background(), route), id)
	if err != nil || !use {
		t.Fatalf("busy owner with a live leased pane must use the queue path: use=%v err=%v", use, err)
	}
}

// The selected terminal-route helper reuses sendCodex: on a busy owner it performs
// thread/queue/add, marks the queued receipt and warms the projection cache, without any
// terminal prompt. This is the exact call sendLocked makes after codexTerminalQueueDispatch.
func TestCodexTerminalQueueHelperAddsPersistentQueueAndProjects(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(context.Background(), id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	changeThread(c, func(t *remoteThread) { t.status, t.turn = proto.StatusWorking, "helper-turn" })
	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		switch method {
		case "thread/queue/add":
			return map[string]any{"queuedSubmission": map[string]any{"id": "qa1"}}, true
		case "thread/queue/list":
			return map[string]any{"data": []any{queuedEntryFixture("qa1", "terminal marker")}}, true
		}
		return nil, false
	}
	f.mu.Unlock()

	ctx, queued := withSendQueued(sessionexec.WithSendTrace(t.Context(), "cmid-1"))
	pane := "herdr:w1:p7"
	seedLiveAgents(n, map[string]host.Agent{id: {Agent: "codex", PaneID: pane, AgentStatus: proto.StatusWorking}})
	ctx = withSessionRoute(ctx, proto.SessionRouteRef{Kind: proto.SessionRouteTerminal, ID: terminalRouteID(pane)})
	if err := n.send(ctx, id, "terminal marker", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	if !*queued {
		t.Fatal("busy app-server queue/add must mark the response queued")
	}
	if adds := f.sent("thread/queue/add"); len(adds) != 1 || inputText(adds[0]) != "terminal marker" {
		t.Fatalf("expected one queue/add with the marker, got %v", adds)
	}
	// The immediate append in the queue/add success path projects the row at once.
	if got := c.cachedTexts(id); len(got) == 0 || got[len(got)-1] != "terminal marker" {
		t.Fatalf("queue/add must warm the projection cache, got %v", got)
	}
	if err := n.send(ctx, id, "course correction", nil, sendOpts{Steer: true}); err != nil || f.count("turn/steer") != 1 || f.count("thread/queue/add") != 1 {
		t.Fatalf("terminal steer: %v, requests = %v", err, f.sent("turn/steer"))
	}
}
