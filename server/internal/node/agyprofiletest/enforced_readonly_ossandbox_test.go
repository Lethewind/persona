package agyprofiletest_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
)

func TestAgyEnforcedReadonlyOSSandboxAllowsInspectionAndKeepsRedlines(t *testing.T) {
	defer ossandbox.SetSupportedForTest(func() bool { return true })()

	var askedMu sync.Mutex
	asked := 0
	hub, sock, cleanup := startResidentAgyPeer(t, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if strings.Contains(method, "interaction") || strings.Contains(method, "ask") {
			askedMu.Lock()
			asked++
			askedMu.Unlock()
		}
		return map[string]any{}, nil
	})
	defer cleanup()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(home, "repo")
	for _, d := range []string{
		work,
		filepath.Join(home, ".ssh"),
		filepath.Join(home, ".aws"),
		filepath.Join(home, ".persona"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(home, ".persona", "hub.json"): `{"token":"secret"}`,
		filepath.Join(home, ".ssh", "id_ed25519"):   "FAKE KEY\n",
		filepath.Join(home, ".aws", "credentials"):  "[default]\n",
		filepath.Join(work, ".env"):                 "SECRET=1\n",
		filepath.Join(work, "server.pem"):           "PRIVATE KEY\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	fr := dialFakeAgy(t, sock, map[string]any{
		"enforce_readonly": true, "modes": true, "model": true,
	})
	sid := "agy-22222222-3333-4444-5555-666666666666"
	fr.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			sess := proto.Session{
				SessionID: sid, Cwd: work, Status: proto.StatusIdle, Launcher: "agy",
				AgentLabel: "Antigravity", StartedByPersona: true,
			}
			_ = fr.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{sess}})
			return map[string]any{"session": sess}, nil
		}
		return map[string]any{"ok": true}, nil
	}

	if _, err := hubCallRaw(t, hub, "session.start", map[string]any{
		"cwd": work, "launcher": "agy", "prompt": "inspect",
		"permission_mode": proto.ModePlan, "enforce_readonly": true, "host": proto.HostAgy,
	}); err != nil {
		t.Fatalf("session.start failed: %v", err)
	}

	ask := func(ix map[string]any) proto.Resolution {
		t.Helper()
		var res proto.Resolution
		if err := fr.peer.Call(t.Context(), "interaction.create", map[string]any{"interaction": ix}, &res); err != nil {
			t.Fatalf("interaction.create: %v", err)
		}
		return res
	}

	// Under OS sandbox, everyday read-only inspection Bash commands must pass without static allowlist friction.
	for i, cmd := range []string{
		`python3 -c 'import json; print(len("ok"))'`,
		`jq 'if .a > 1 then "yes" else "no" end' data.json`,
		`awk 'BEGIN{s=0} /ERR/{s++} END{print s}' app.log`,
		`git status 2>/dev/null`,
		`find /tmp/public-scan -name '*.go' 2>/dev/null`,
	} {
		res := ask(map[string]any{
			"id": "ix-allow-" + string(rune('a'+i)), "session_id": sid, "kind": proto.IxPermission,
			"tool_name": "Bash", "cwd": work, "tool_input": map[string]any{"command": cmd},
		})
		if res.Allow == nil || !*res.Allow {
			t.Errorf("OS-sandboxed Bash %q = %+v, want allow=true", cmd, res)
		}
	}

	// Redline 1: explicit write built-ins and ExitPlanMode stay denied.
	for i, tool := range []string{"Write", "Edit", "MultiEdit", "NotebookEdit", "PowerShell", "ExitPlanMode"} {
		res := ask(map[string]any{
			"id": "ix-write-" + string(rune('a'+i)), "session_id": sid, "kind": proto.IxPermission,
			"tool_name": tool, "cwd": work, "tool_input": map[string]any{},
		})
		if res.Allow == nil || *res.Allow || res.Reason != "gate_rule" {
			t.Errorf("redline write tool %q = %+v, want allow=false reason=gate_rule", tool, res)
		}
	}

	// Redline 2: credential paths and PersonadJSONRPCBypass stay denied even under OS sandbox.
	for i, cmd := range []string{
		"cat ~/.persona/hub.json",
		"cat " + filepath.Join(home, ".persona", "hub.json"),
		"cat ~/.ssh/id_ed25519",
		"cat ~/.aws/credentials",
		"cat .env",
		"cat server.pem",
		`python3 -c 'open("~/.ssh/id_ed25519").read()'`,
		`printf '{"jsonrpc":"2.0","method":"tools/list","id":1}\n' | personad mcp`,
	} {
		res := ask(map[string]any{
			"id": "ix-red-" + string(rune('a'+i)), "session_id": sid, "kind": proto.IxPermission,
			"tool_name": "Bash", "cwd": work, "tool_input": map[string]any{"command": cmd},
		})
		if res.Allow == nil || *res.Allow || res.Reason != "gate_rule" {
			t.Errorf("redline Bash %q = %+v, want allow=false reason=gate_rule", cmd, res)
		}
	}

	askedMu.Lock()
	gotAsked := asked
	askedMu.Unlock()
	if gotAsked != 0 {
		t.Fatalf("hub received %d cards for readonly dispatch, want 0", gotAsked)
	}
}
