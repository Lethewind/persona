package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

func claudeReply(ts time.Time, id, model string, in, write1h, read, out int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":%q,"model":%q,"content":[],"usage":{"input_tokens":%d,`+
		`"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":%d,"cache_creation":{"ephemeral_1h_input_tokens":%d}}}}`+"\n",
		ts.Format(time.RFC3339Nano), id, model, in, write1h, read, out, write1h)
}

// scanFile scans path the way a sweep does, with the stat usageFiles takes of it and its agent's adapter
// (testUsagePath).
func scanFile(t *testing.T, m *usageMeter, path string, cutoff time.Time) {
	t.Helper()
	m.Scan(testUsagePath(t, path), cutoff)
}

// testUsagePath is path as usageFiles lists it: a rollout is Codex's, anything else a Claude Code transcript.
func testUsagePath(t *testing.T, path string) usagePath {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return usagePath{Path: path, Stat: st, Source: testUsageAdapter(path)}
}

func testUsageAdapter(path string) usagemeterlocal.UsageSource {
	if strings.HasPrefix(filepath.Base(path), "rollout-") {
		return usagemeterlocal.Codex{}
	}
	return usagemeterlocal.Claude{}
}

// A workflow run's agents write <session>/subagents/workflows/<run>/agent-*.jsonl (#9255): the sweep lists them in
// every config directory, their replies count under their session's launcher, and a reply that is also in another
// transcript is counted once.
func TestUsageMeterCountsWorkflowAgents(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	session := filepath.Join(home, ".claude", "projects", "-work-app", "s1")
	files := map[string]string{
		session + ".jsonl": claudeReply(now, "m1", "claude-opus-5-5", 2, 100, 1000, 50),
		filepath.Join(session, "subagents", "workflows", "wf_1", "agent-a.jsonl"): claudeReply(now, "m1", "claude-opus-5-5", 2, 100, 1000, 50) +
			claudeReply(now, "w1", "claude-opus-5-5", 3, 10, 2000, 70),
		filepath.Join(session, "subagents", "workflows", "wf_1", "agent-b.jsonl"): claudeReply(now, "w2", "claude-sonnet-5-5", 4, 20, 3000, 90),
		filepath.Join(session, "subagents", "workflows", "wf_1", "journal.jsonl"): claudeReply(now, "j1", "claude-opus-5-5", 9, 9, 9, 9),
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := newUsageMeter()
	sessions := map[string]bool{}
	m.LauncherOf = func(s string) string { sessions[s] = true; return "claude" }
	cutoff := now.Add(-usageWindow)
	listed := 0
	for _, f := range n.usageFiles(cutoff) {
		listed++
		m.Scan(f, cutoff)
	}
	if listed != 3 {
		t.Fatalf("listed %d transcripts, want the session's and its two workflow agents' (not the run's journal)", listed)
	}
	minute := now.Unix() / 60 * 60
	if b := m.Buckets[usageKey{Minute: minute, Model: "claude-opus-5-5", Launcher: "claude", Agent: tokenuse.Claude, Dir: ""}]; b == nil || b.Requests != 2 || b.Output != 120 || b.CacheRead != 3000 {
		t.Fatalf("opus = %+v, want m1 once and w1", b)
	}
	if b := m.Buckets[usageKey{Minute: minute, Model: "claude-sonnet-5-5", Launcher: "claude", Agent: tokenuse.Claude, Dir: ""}]; b == nil || b.Requests != 1 || b.Output != 90 {
		t.Fatalf("sonnet = %+v, want w2", b)
	}
	if len(sessions) != 1 || !sessions["s1"] {
		t.Fatalf("launchers asked for %v, want the workflow's session s1", sessions)
	}
}

func testSource(n *Node, agent string) usagemeterlocal.UsageSource {
	for _, src := range n.usageAdapters() {
		if src.Agent() == agent {
			return src
		}
	}
	panic("missing usage source: " + agent)
}
