//go:build !windows && (!node_shard || node_codex)

package node

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexDesktopQueueOnlyUnarchivedStateDBThreadWithoutThreadSource(t *testing.T) {
	home := unavailableCodexBus(t, false)
	const threadID = "019a0000-0000-7000-8000-000000000401"
	cwd := t.TempDir()
	now := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	rollout := filepath.Join(home, threadID+".jsonl")
	if err := os.WriteFile(rollout, []byte(
		`{"type":"session_meta","payload":{"id":"`+threadID+`","cwd":"`+filepath.ToSlash(cwd)+`","originator":"Codex Desktop","source":"vscode","cli_version":"0.171.0-alpha.13.2"}}`+"\n"+
			`{"type":"event_msg","payload":{"type":"task_started"}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	writeGlobalStateSQLite(t, home, map[string]any{
		"local-projects": map[string]codexAppProject{},
	})
	projectSQL(t, home, codexAppSchema+
		codexAppRow(threadID, rollout, cwd, "Queue-only desktop chat", now, 0, "Codex Desktop"))
	codexAppDBs.Lock()
	clear(codexAppDBs.byHome)
	codexAppDBs.Unlock()

	cli := fakeNativeQueueCLI(t, home, "", "", false)
	withCodexQueueWriter(t, home, "")
	wantHome := realPath(home)
	prevCLI := codexDesktopQueueCLI
	codexDesktopQueueCLI = func(h string) string {
		if realPath(h) == wantHome {
			return cli
		}
		return ""
	}
	t.Cleanup(func() { codexDesktopQueueCLI = prevCLI })

	n := remoteTestNode(t)
	n.home = filepath.Dir(home)
	n.configureCodex(proto.CodexConfig{})
	id := n.registerCodex(home, threadID, rollout)
	n.codices.mu.Lock()
	if n.codices.liveRollouts == nil {
		n.codices.liveRollouts = map[string]string{}
	}
	n.codices.liveRollouts[id] = "app-server"
	n.codices.mu.Unlock()

	rows := rowsByThread(n.codexSessions(map[string]bool{}))
	row, ok := rows[threadID]
	if !ok {
		t.Fatalf("queue-only desktop chat missing: %+v", rows)
	}
	if row.AgentName != "Codex App" || row.SpaceKind != "codex_app" || !row.Capabilities.Send || row.Capabilities.Interrupt || row.ReadOnlyReason != "" {
		t.Fatalf("queue-only desktop chat = agent:%q space:%q send:%v interrupt:%v reason:%q",
			row.AgentName, row.SpaceKind, row.Capabilities.Send, row.Capabilities.Interrupt, row.ReadOnlyReason)
	}
}
