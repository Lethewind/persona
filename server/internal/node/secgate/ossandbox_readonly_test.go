package secgate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestEvaluateWithOSSandboxAllowsReadonlyCommandsAndKeepsRedlines(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join(home, ".persona", "hub.json"),
		filepath.Join(home, ".ssh", "id_ed25519"),
		filepath.Join(home, ".aws", "credentials"),
		filepath.Join(cwd, ".env"),
		filepath.Join(cwd, "server.pem"),
		filepath.Join(cwd, "tls.key"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(home, ".ssh", "id_ed25519"), filepath.Join(cwd, "innocent_link")); err != nil {
		t.Fatal(err)
	}

	bash := func(cmd string) json.RawMessage {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return raw
	}

	// Everyday read-only inspection commands (including /dev/null redirects) must pass under OS sandbox.
	for _, cmd := range []string{
		`python3 -c 'import json; print(len("ok"))'`,
		`jq 'if .a > 1 then "yes" else "no" end' data.json`,
		`awk 'BEGIN{s=0} /ERR/{s++} END{print s}' app.log`,
		`sha256sum -c checksums.txt`,
		`git apply --check patch.diff`,
		`cd sub && git status | head -n 5`,
		`wc -l < README.md`,
		`git status 2>/dev/null`,
		`find /tmp/public-scan -name '*.go' 2>/dev/null`,
	} {
		if v := EvaluateWithOSSandbox("Bash", "", bash(cmd), cwd); !v.Allowed {
			t.Errorf("OS-sandboxed Bash %q denied (%s: %s), want allowed", cmd, v.Code, v.Subject)
		}
	}

	// Managed worktree cwd under .claude/worktrees/ must not be falsely flagged as a credential dir.
	wtCwd := filepath.Join(home, "repo", ".claude", "worktrees", "wt1")
	if err := os.MkdirAll(wtCwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if v := EvaluateWithOSSandbox("Bash", "", bash(`python3 -c 'print(1)'`), wtCwd); !v.Allowed {
		t.Errorf("OS-sandboxed Bash in managed worktree denied (%s: %s), want allowed", v.Code, v.Subject)
	}

	// Redline 1: explicit write built-ins stay denied even under OS sandbox.
	for _, tool := range []string{"Write", "Edit", "MultiEdit", "NotebookEdit", "PowerShell", "ExitPlanMode", "EnterPlanMode"} {
		if v := EvaluateWithOSSandbox(tool, "", json.RawMessage(`{}`), cwd); v.Allowed {
			t.Errorf("redline: OS-sandboxed tool %q allowed, want denied", tool)
		}
	}

	// Redline 2: credential paths, symlinks to secrets, and raw personad JSON-RPC bypass stay denied.
	for _, cmd := range []string{
		"cat ~/.persona/hub.json",
		"cat " + filepath.Join(home, ".persona", "hub.json"),
		"cat ~/.ssh/id_ed25519",
		"cat ~/.aws/credentials",
		"cat .env",
		"cat server.pem",
		"cat tls.key",
		"cat innocent_link",
		`python3 -c 'open("~/.ssh/id_ed25519").read()'`,
		`printf '{"jsonrpc":"2.0","method":"tools/list","id":1}\n' | personad mcp`,
	} {
		if v := EvaluateWithOSSandbox("Bash", "", bash(cmd), cwd); v.Allowed {
			t.Errorf("redline: OS-sandboxed Bash %q allowed, want denied", cmd)
		}
	}
}
