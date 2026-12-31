package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentIntroducedDetectorsAndCodexStartedAt(t *testing.T) {
	for _, tc := range []struct {
		name, agent, own string
		env              map[string]string
		want             bool
	}{
		{"empty", "claude", "s1", nil, false}, {"claude own", "claude", "s1", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, false},
		{"claude parent", "claude", "s2", map[string]string{"CLAUDE_CODE_SESSION_ID": "s1"}, true}, {"claude child", "claude", "s2", map[string]string{"CLAUDE_CODE_CHILD_SESSION": "1"}, true},
		{"claude by codex", "claude", "s2", map[string]string{"CODEX_THREAD_ID": "t1"}, true}, {"codex by claude", "codex", "t1", map[string]string{"CLAUDECODE": "1"}, true},
		{"codex own", "codex", "t1", map[string]string{"CODEX_THREAD_ID": "t1"}, false}, {"codex parent", "codex", "t2", map[string]string{"CODEX_THREAD_ID": "t1"}, true},
		{"agy by codex", agyAgent, "c1", map[string]string{"CODEX_THREAD_ID": "t1"}, true}, {"agy own", agyAgent, "c1", map[string]string{agyConversationEnv: "c1"}, false},
		{"persona 1", "codex", "t1", map[string]string{"PERSONA_AGENT_INTRODUCED": "1"}, true}, {"persona 0", "codex", "t1", map[string]string{"PERSONA_AGENT_INTRODUCED": "0"}, false},
	} {
		if got := agentIntroducedByEnv(tc.env, tc.agent, tc.own); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	if p := pickedEnv("FOO=bar\x00CODEX_THREAD_ID=t9\x00PERSONA_AGENT_INTRODUCED=1"); p["CODEX_THREAD_ID"] != "t9" || p["PERSONA_AGENT_INTRODUCED"] != "1" {
		t.Fatalf("pickedEnv=%+v", p)
	}

	dir := t.TempDir()
	rollout := filepath.Join(dir, "rollout-agent.jsonl")
	_ = os.WriteFile(rollout, []byte(`{"timestamp":"2026-11-28T00:00:00Z","type":"session_meta","payload":{"id":"t1","originator":"Codex Desktop","source":"vscode","thread_source":"agent_created_thread"}}`+"\n"), 0o600)
	s := proto.Session{SessionID: "t1", Agent: "codex"}
	(&Node{}).decorateCodexSessionIn(&s, codexSource{thread: "t1", path: rollout}, "", nil, nil)
	if !s.AgentIntroduced() || s.IsSubagent || s.StartedAt().IsZero() {
		t.Fatalf("codex: intro=%v sub=%v started=%v", s.AgentIntroduced(), s.IsSubagent, s.StartedAt())
	}
	if !codexdesktop.AppRowOrigin(appdb.Thread{Source: "vscode", ThreadSource: "agent_created_thread"}).AgentCreated() || !codexdesktop.AppRowOrigin(appdb.Thread{Source: "cli", Originator: "codex_exec"}).Exec() || codexdesktop.AppRowOrigin(appdb.Thread{Source: "vscode", ThreadSource: "user"}).AgentCreated() {
		t.Fatal("appdb.Thread.origin mismatch")
	}
	for _, tc := range []struct {
		line string
		want bool
	}{
		{`{"type":"user","cwd":"/repo","isSidechain":false,"message":{"role":"user","content":"hi"}}`, false},
		{`{"type":"user","cwd":"/repo","message":{"role":"user","content":"\"isSidechain\":true \"teamName\":\"x\""}}`, false},
		{`{"type":"user","cwd":"/repo","isSidechain":true,"message":{"role":"user","content":"hi"}}`, true},
		{`{"type":"user","cwd":"/repo","teamName":"alpha","message":{"role":"user","content":"hi"}}`, true},
		{`{"type":"user","cwd":"/repo","agentName":"rev","message":{"role":"user","content":"hi"}}`, true},
	} {
		if _, _, got := parseTranscriptHeadBytes([]byte(tc.line + "\n")); got != tc.want {
			t.Errorf("want %v for %s", tc.want, tc.line)
		}
	}
	big := filepath.Join(dir, "big.jsonl")
	_ = os.WriteFile(big, []byte(`{"type":"user","cwd":"/repo","message":{"role":"user","content":"`+strings.Repeat("a", 300*1024)+`"},"isSidechain":true}`+"\n"), 0o600)
	f, _ := os.Open(big)
	defer f.Close()
	if _, _, got := transcriptHead(f); !got {
		t.Fatal(">256KB line-1 sidechain must be detected")
	}
	list := []proto.Session{{SessionID: "p", PaneID: "w:1"}, {SessionID: "c", PaneID: "w:2"}}
	linkHostChildren(list, map[string]host.Agent{"p": {PaneID: "w:1"}, "c": {PaneID: "w:2", ParentPaneID: "w:1"}})
	if list[0].AgentIntroduced() || !list[1].AgentIntroduced() || list[1].ParentAgentID() != "p" {
		t.Fatalf("linkHostChildren: %+v", list)
	}
	a, b := proto.Session{SessionID: "s1", Status: proto.StatusDone}, proto.Session{SessionID: "s1", Status: proto.StatusDone}
	b.SetAgentIntroduced(true)
	if listKey([]proto.Session{a}) == listKey([]proto.Session{b}) {
		t.Fatal("listKey must include agent_introduced")
	}
}
