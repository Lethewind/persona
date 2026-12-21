//go:build !node_shard || node_session

package node

import (
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Regression test for #19312: sessionListIn must scan liveClaudes at most once per pass even with many offline
// Claude transcripts and unhooked live panes, while still discovering BypassAvailable on live Claude panes.
func TestSessionListScansLiveClaudesOnceAcrossOfflineAndLiveRows(t *testing.T) {
	n := transcriptListNode(t, 20)
	n.hooks = newHookTurns()

	liveBypassID := listID(101)
	livePlainID := listID(102)
	liveOtherID := listID(103)
	n.agents[liveBypassID] = host.Agent{Agent: "claude", AgentStatus: proto.StatusIdle, Cwd: "/work/app", PaneID: "w1:p1"}
	n.agents[livePlainID] = host.Agent{Agent: "claude", AgentStatus: proto.StatusIdle, Cwd: "/work/app", PaneID: "w1:p2"}
	n.agents[liveOtherID] = host.Agent{Agent: agyAgent, AgentStatus: proto.StatusIdle, Cwd: "/work/app", PaneID: "w1:p3"}

	pid := os.Getpid()
	writeClaudeSession(t, n.home, pid, liveBypassID, "cli")

	oldArgv := processArgv
	processArgv = func(p int) ([]string, error) {
		if p == pid {
			return []string{"claude", "--dangerously-skip-permissions"}, nil
		}
		return nil, errors.New("no such process")
	}
	t.Cleanup(func() { processArgv = oldArgv })

	before := n.liveClaudeScans.Load()
	rows := n.sessionList(context.Background(), false)
	scans := n.liveClaudeScans.Load() - before
	if scans != 1 {
		t.Fatalf("liveClaudes scanned %d times in one sessionList pass, want 1", scans)
	}

	var foundBypass, foundPlain bool
	for _, r := range rows {
		switch r.SessionID {
		case liveBypassID:
			foundBypass = true
			if !r.BypassAvailable {
				t.Errorf("live Claude session %s has BypassAvailable=false, want true", liveBypassID)
			}
		case livePlainID:
			foundPlain = true
			if r.BypassAvailable {
				t.Errorf("live Claude session %s has BypassAvailable=true, want false", livePlainID)
			}
		}
	}
	if !foundBypass || !foundPlain {
		t.Fatalf("missing expected live rows (foundBypass=%v, foundPlain=%v, total=%d)", foundBypass, foundPlain, len(rows))
	}
}

func TestDecorateOfflineRowDoesNotScanLiveClaudes(t *testing.T) {
	n, _ := listNode(t)
	n.hooks = newHookTurns()

	before := n.liveClaudeScans.Load()
	row := proto.Session{SessionID: listID(200), Agent: "claude", Status: proto.StatusOffline}
	n.decorate(&row)
	if scans := n.liveClaudeScans.Load() - before; scans != 0 {
		t.Fatalf("decorate on offline row scanned liveClaudes %d times, want 0", scans)
	}
}

// Regression test for #19312: listStarted must not block indefinitely when a sessionList build is already running
// or slow; it waits at most listPushWait via publishSessionsSoon and queues a coalesced push.
func TestListStartedBoundsListPushWait(t *testing.T) {
	n, h := listNode(t)
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	n.peer = rpc.New("n", c1)

	oldWait := listPushWait
	listPushWait = 40 * time.Millisecond
	t.Cleanup(func() { listPushWait = oldWait })

	// Simulate an in-flight slow sessionList build in listPush.
	n.listPush.mu.Lock()
	n.listPush.building = true
	n.listPush.mu.Unlock()
	t.Cleanup(func() {
		n.listPush.mu.Lock()
		n.listPush.building = false
		n.listPush.again = false
		n.listPush.next = nil
		n.listPush.mu.Unlock()
	})

	start := time.Now()
	started, err := n.listStarted(h, proto.Session{
		SessionID: agyAgent + "-" + listID(300),
		Agent:     agyAgent,
		Status:    proto.StatusIdle,
		Cwd:       "/work/app",
	}, "")
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("listStarted failed: %v", err)
	}
	if started == nil || started.SessionID != agyAgent+"-"+listID(300) {
		t.Fatalf("listStarted returned %+v", started)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("listStarted blocked for %v with listPushWait=%v", elapsed, listPushWait)
	}
	n.listPush.mu.Lock()
	again := n.listPush.again
	n.listPush.mu.Unlock()
	if !again {
		t.Errorf("listStarted did not queue a coalesced follow-up list push")
	}
}
