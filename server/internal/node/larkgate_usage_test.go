//go:build !windows && (!node_shard || node_larkgate)

package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func commandGateUsageNode(t *testing.T) (*Node, *fakeHub, string) {
	t.Helper()
	n := codexTestNode(t)
	n.dir = filepath.Join(n.home, ".persona")
	fh := withFakeHub(t, n)
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: proto.Bool(false)} }
	cwd := filepath.Join(n.dir, "assistant")
	n.processes.Register(testThread, "", &assistantProc{id: testThread, agent: "claude", cwd: cwd, exited: make(chan struct{})})
	n.noteModes(testThread, proto.ModeBypass, "")
	n.setPolicy(proto.AssistantLark{Gates: []proto.CommandGate{
		{
			Command: "ats", Script: "tasks/scripts/api.sh", Title: "ATS",
			Auth: &proto.GateAuth{Header: "Authorization", Value: "Bearer ${ATS_TOKEN}"},
			Rules: []proto.LarkRule{
				{Method: "GET", Path: "/tasks", Action: "allow"},
				{Method: "GET", Path: "/tasks/*", Action: "allow"},
				{Method: "GET", Path: "/tasks/*/evidence", Action: "allow"},
				{Method: "POST", Path: "/tasks", Action: "confirm"},
				{Method: "*", Path: "**", Action: "deny"},
			},
			Tool: &proto.GateTool{Name: "task_queue"},
		},
		exampleGate(""),
	}}, time.Now().Add(time.Hour))
	// The fixture script marks every invocation. There is no upstream address, so wrapper setup opens no listener.
	for _, g := range n.policyConfig().Gates {
		script := filepath.Join(cwd, ".claude", "skills", g.Script)
		if err := os.MkdirAll(filepath.Dir(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(script, []byte("printf 'script argument: <%s>\\n' \"$@\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, release := n.assistantLarkEnv(cwd, testThread)
	t.Cleanup(release)
	return n, fh, cwd
}

func TestCommandGateUsagePermission(t *testing.T) {
	n, fh, cwd := commandGateUsageNode(t)
	for _, tc := range []struct {
		command, decision string
		cards             int
		write             bool
	}{
		{command: `ats --help`, decision: "allow"},
		{command: `ats -h`, decision: "allow"},
		{command: `ats help`, decision: "allow"},
		{command: `ats --version`, decision: "allow"},
		{command: `ats --help 2>&1 | head -5`, decision: "allow"},
		{command: `timeout 20 ats --help`, decision: "allow"},
		{command: `timeout 20 ats --help 2>&1 | head -5`, decision: "allow"},
		{command: `ex '--help'`, decision: "allow"},
		{command: `ats GET /tasks`, decision: "allow"},
		{command: `ats POST /tasks '{}'`, decision: "deny", cards: 1, write: true},
		{command: `ats POST /tasks --help`, decision: "deny"},
		{command: `ats DELETE /tasks/1`, decision: "deny"},
		{command: `ats --help && ats POST /tasks '{}'`, decision: "deny"},
		{command: `ats --help; ats POST /tasks '{}'`, decision: "deny"},
		{command: `ats --help; rm -rf ./build`, decision: "deny", cards: 1},
		{command: `ats unknown_subcommand`, decision: "deny", cards: 1},
		{command: `ats --help POST /tasks`, decision: "deny", cards: 1},
		{command: `ats --help "$@"`, decision: "deny", cards: 1},
		{command: `ats --help=false`, decision: "deny", cards: 1},
		{command: `ats --help > ./output`, decision: "deny", cards: 1},
		{command: `ats --help 2>&3`, decision: "deny", cards: 1},
		{command: `ats --help | head -5 notes.txt`, decision: "deny", cards: 1},
		{command: `ats --help | head $(printf '%s' -5)`, decision: "deny", cards: 1},
		{command: `ats --help | xargs ats POST /tasks`, decision: "deny"},
		{command: `timeout "$LIMIT" ats --help`, decision: "deny", cards: 1},
		{command: `bash .claude/skills/tasks/scripts/api.sh --help`, decision: "deny", cards: 1},
	} {
		t.Run(tc.command, func(t *testing.T) {
			if tc.cards > 0 { // the conversation is in Full access, which lets what would ask through (#25228)
				tc.decision, tc.cards = "allow", 0
			}
			before := len(fh.interactions())
			ix := proto.Interaction{SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute)}
			decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, tc.command, ix)
			cards := fh.interactions()[before:]
			if err != nil || decision != tc.decision || len(cards) != tc.cards {
				t.Fatalf("decision=%q reason=%q err=%v cards=%d, want %q and %d cards", decision, reason, err, len(cards), tc.decision, tc.cards)
			}
			if tc.cards > 0 && (cards[0].Kind != proto.IxPermission || cards[0].ToolName != "ATS" || cards[0].WriteOperation != tc.write) {
				t.Fatalf("card kind=%q name=%q write=%v, want ATS permission with write=%v", cards[0].Kind, cards[0].ToolName, cards[0].WriteOperation, tc.write)
			}
		})
	}
}

func TestCommandGateUsageRequiresManagedWrapper(t *testing.T) {
	n, fh, cwd := commandGateUsageNode(t)
	n.noteModes(testThread, proto.ModeDefault, "")
	if err := os.WriteFile(filepath.Join(n.assistantBin(cwd), "ats"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ix := proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)}
	decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, "ats --help", ix)
	if err != nil || decision != "deny" || len(fh.interactions()) != 1 {
		t.Fatalf("decision=%q reason=%q err=%v cards=%d, want confirmation for an unrecognized wrapper", decision, reason, err, len(fh.interactions()))
	}
	// Full access lets the unrecognized wrapper through without a card (#25228).
	n.noteModes(testThread, proto.ModeBypass, "")
	if decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, "ats --help", ix); err != nil || decision != "allow" || len(fh.interactions()) != 1 {
		t.Fatalf("Full access: decision=%q reason=%q err=%v cards=%d, want allow without another card", decision, reason, err, len(fh.interactions()))
	}
}

func TestCommandGateUsageWrapper(t *testing.T) {
	n, _, cwd := commandGateUsageNode(t)
	wrapper := filepath.Join(n.assistantBin(cwd), "ats")
	ctx := t.Context()
	for _, flag := range []string{"--help", "-h", "help", "--version"} {
		out, err := exec.CommandContext(ctx, wrapper, flag).CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.HasPrefix(string(out), "usage: ats METHOD PATH") || strings.Contains(string(out), "script argument") {
			t.Fatalf("%s output=%q err=%v, want usage and exit 2 without running the skill", flag, out, err)
		}
	}
	t.Setenv("PERSONA_ASSISTANT_BIN", filepath.Dir(wrapper))
	out, err := exec.CommandContext(ctx, wrapper, "POST", "/tasks", "--help").CombinedOutput()
	if err != nil || string(out) != "script argument: <POST>\nscript argument: </tasks>\nscript argument: <--help>\n" {
		t.Fatalf("output=%q err=%v, want the script to receive all three argument words", out, err)
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "ats --help 2>&1 | head -5")
	cmd.Env = []string{"PATH=" + filepath.Dir(wrapper) + ":/usr/bin:/bin"}
	out, err = cmd.CombinedOutput()
	if err != nil || !strings.HasPrefix(string(out), "usage: ats METHOD PATH") {
		t.Fatalf("pipeline output=%q err=%v, want usage from the generated command on PATH", out, err)
	}
}

func TestCommandGateUsageLeavesProxyWritesUnapproved(t *testing.T) {
	n, fh, cwd := commandGateUsageNode(t)
	// A relayed fixture exercises ServeHTTP directly with no listening socket and no upstream network.
	n.editPolicy(func(c *proto.AssistantLark) { c.Gates[0].Relay = true })
	ix := proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)}
	decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, "ats --help", ix)
	if err != nil || decision != "allow" || len(fh.interactions()) != 0 {
		t.Fatalf("decision=%q reason=%q err=%v cards=%d, want a card-free usage request", decision, reason, err, len(fh.interactions()))
	}
	proxy := n.gates()
	proxy.mu.Lock()
	proxy.keys["usage-test"] = gateKey{command: "ats", session: testThread}
	proxy.mu.Unlock()
	for _, tc := range []struct {
		method, path, body, reason string
	}{
		{http.MethodPost, "/tasks", "{}", "要用户先在手机上确认"},
		{http.MethodPost, "/tasks", "--help", "要用户先在手机上确认"},
		{http.MethodDelete, "/tasks/1", "", "按配置不允许"},
	} {
		t.Run(tc.method+" "+tc.path+" "+tc.body, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/usage-test"+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			proxy.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), tc.reason) {
				t.Fatalf("proxy response=%d %q, want forbidden with %q", rec.Code, rec.Body.String(), tc.reason)
			}
		})
	}
}

func TestCommandGateUsageRuntimeTool(t *testing.T) {
	n, fh, cwd := commandGateUsageNode(t)
	n.state.put(testThread, sessionState{Cwd: cwd})
	res := n.assistantGateTool(context.Background(), &n.policyConfig().Gates[0], testThread, json.RawMessage(`{"args":["--help"]}`))
	if out := resultText(res); !strings.HasPrefix(out, "usage: ats METHOD PATH") || strings.Contains(out, "script argument") || len(fh.interactions()) != 0 {
		t.Fatalf("result=%q cards=%d, want usage without running the skill or asking for permission", out, len(fh.interactions()))
	}
}

func TestCommandGateUsageRuntimeBash(t *testing.T) {
	n, fh, cwd := commandGateUsageNode(t)
	n.processes.Forget(testThread, "", n.processes.Session(testThread))
	n.state.put(testThread, sessionState{Cwd: cwd})
	ix := proto.Interaction{
		SessionID: testThread, ToolName: "Bash", ExpiresAt: time.Now().Add(time.Minute),
		ToolInput: json.RawMessage(`{"command":"ats --help"}`),
	}
	res, handled, err := n.runtimeAssistantCommandGate(context.Background(), ix, testThread, cwd, t.TempDir(), false, proto.Session{}, "")
	decision, ok := res.(proto.Resolution)
	if err != nil || !handled || !ok || decision.Allow == nil || !*decision.Allow || len(fh.interactions()) != 0 {
		t.Fatalf("resolution=%+v handled=%v err=%v cards=%d, want a card-free allow", res, handled, err, len(fh.interactions()))
	}
}
