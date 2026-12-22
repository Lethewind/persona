//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"testing"
)

// The routed queue-edit table moved to
// agentexec/codex/codexdesktop/queue_edit_whitebox_test.go under the same
// TestCodexQueueEditUnderAppServerRoute name (#33387, W10-1a3). This node-only
// case keeps the session route gate: an external Codex without an explicit
// app-server route is refused before the Driver is reached.
func TestCodexQueueEditExternalWithoutRouteRefused(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	f.mu.Lock()
	f.response = func(method string, p map[string]any) (any, bool) {
		switch method {
		case "thread/queue/list":
			return map[string]any{"data": []any{queuedEntryFixture("q1", "one")}}, true
		case "thread/queue/delete":
			return map[string]any{"deleted": true}, true
		}
		return nil, false
	}
	f.mu.Unlock()
	body, err := json.Marshal(map[string]any{"session_id": id, "keep": []int{1}, "expected_queue": []string{"one", "two"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = n.handleMethod(context.Background(), "session.queue.edit", body)
	if codeOf(err) != "codex_read_only" {
		t.Fatalf("want codex_read_only without an app-server route, got %v", err)
	}
	if f.count("thread/queue/delete") != 0 || f.count("turn/steer") != 0 {
		t.Fatalf("unrouted edit reached the wire: delete=%d steer=%d",
			f.count("thread/queue/delete"), f.count("turn/steer"))
	}
}
