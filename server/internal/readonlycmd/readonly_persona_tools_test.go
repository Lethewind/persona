package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestReadonlyPersonaInternalToolsAndScratchJSONFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := filepath.Join(home, "work")
	scratchDir := filepath.Join(home, ".persona", "scratch")
	customState := filepath.Join(home, "custom-state")
	customScratch := filepath.Join(customState, "scratch")
	sshDir := filepath.Join(home, ".ssh")
	for _, dir := range []string{cwd, scratchDir, customScratch, sshDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	scratchPayload := filepath.Join(scratchDir, "report.json")
	customPayload := filepath.Join(customScratch, "report.json")
	hubJSON := filepath.Join(home, ".persona", "hub.json")
	adminCred := filepath.Join(home, ".persona", "admin.cred")
	sshKey := filepath.Join(sshDir, "id_ed25519")
	scratchManager := filepath.Join(scratchDir, "manager.json")
	scratchEnv := filepath.Join(scratchDir, ".env")
	for path, body := range map[string]string{
		scratchPayload: `{"kind":"done","text":"ok"}`,
		customPayload:  `{"kind":"done","text":"custom"}`,
		hubJSON:        `{"token":"redacted-test"}`,
		adminCred:      `secret`,
		sshKey:         `PRIVATE KEY`,
		scratchManager: `{"hub":"https://h.example","token":"t"}`,
		scratchEnv:     `SECRET=1`,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	symlinkToHub := filepath.Join(scratchDir, "leak-hub.json")
	symlinkToSSH := filepath.Join(scratchDir, "leak-ssh.json")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(hubJSON, symlinkToHub); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(sshKey, symlinkToSSH); err != nil {
			t.Fatal(err)
		}
	}

	eval := func(cmd string, stateDirs ...string) Verdict {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		return EvaluateForDispatch(raw, cwd, nil, stateDirs...)
	}

	// Expected allowed read-only internal reporting and task-context tools.
	allowed := []string{
		"personad tool report_to_supervisor --json-file=" + scratchPayload,
		"personad tool report_to_supervisor --json-file " + scratchPayload,
		"personad tool report_to_supervisor '--json-file=~/.persona/scratch/report.json'",
		"personad tool report_to_supervisor --json-file '~/.persona/scratch/report.json'",
		"personad tool a2a_report --json-file=" + scratchPayload,
		"personad tool a2a_get",
		"personad tool a2a_read --schema",
		"personad tool a2a_sessions",
		"personad tool expand_event --schema",
		"personad tool todo_decisions",
		"personad tool todo_repositories_get --schema",
		`printf '{"kind":"done"}' | personad tool report_to_supervisor -`,
		`printf '{"id":"t1"}' | personad tool todo_decisions -`,
	}
	for _, cmd := range allowed {
		if v := eval(cmd); !v.Allowed {
			t.Errorf("command %q denied (%s: %s), want allowed", cmd, v.Code, v.Subject)
		}
	}
	if v := eval("personad tool report_to_supervisor --json-file="+customPayload, customState); !v.Allowed {
		t.Errorf("custom state scratch json-file denied (%s: %s), want allowed", v.Code, v.Subject)
	}

	// Non-local card Safe() check allows lexical ~/.persona/scratch payload and new read-only tools.
	for _, cmd := range []string{
		"personad tool report_to_supervisor '--json-file=~/.persona/scratch/report.json'",
		"personad tool todo_decisions",
		"personad tool todo_repositories_get",
		"personad tool a2a_read --schema",
		"personad tool a2a_sessions",
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if !Safe(raw, "/example/work") {
			t.Errorf("card Safe(%q) = false, want true", cmd)
		}
	}

	// Redlines: mutating/admin Persona tools, credential files under .persona or ~/.ssh,
	// traversal/symlink escapes from scratch, and raw JSON-RPC bypass must stay denied.
	denied := []string{
		"personad tool report_to_supervisor --json-file=" + hubJSON,
		"personad tool report_to_supervisor --json-file=" + adminCred,
		"personad tool report_to_supervisor --json-file=" + sshKey,
		"personad tool report_to_supervisor --json-file=" + scratchManager,
		"personad tool report_to_supervisor --json-file=" + scratchEnv,
		"personad tool report_to_supervisor '--json-file=~/.persona/hub.json'",
		"personad tool report_to_supervisor '--json-file=~/.persona/scratch/../hub.json'",
		"personad tool report_to_supervisor '--json-file=~/.persona/scratch/manager.json'",
		"personad tool report_to_supervisor '--json-file=~/.persona/scratch/.env'",
		"personad tool report_to_supervisor '--json-file=~/.ssh/id_ed25519'",
		"personad tool persona_settings",
		"personad tool task_plan",
		"personad tool todo_delete",
		"personad tool todo_decision_add",
		"personad tool secret_run",
		"personad tool message_send",
		"personad tool a2a_send",
		"personad tool a2a_cancel",
		`printf '{"jsonrpc":"2.0","method":"tools/list","id":1}\n' | personad mcp`,
	}
	if runtime.GOOS != "windows" {
		denied = append(denied,
			"personad tool report_to_supervisor --json-file="+symlinkToHub,
			"personad tool report_to_supervisor --json-file="+symlinkToSSH,
		)
	}
	for _, cmd := range denied {
		if v := eval(cmd); v.Allowed {
			t.Errorf("redline command %q was allowed, want denied", cmd)
		}
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if Safe(raw, "/example/work") {
			t.Errorf("redline card Safe(%q) was allowed, want denied", cmd)
		}
	}
}
