package codexhooks_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
)

func TestCodexHookInstallKeepsUserHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.json")
	const user = `{"command":"user-hook --tag codex-hook","type":"command","future":{"n":9007199254740993}}`
	const original = `{
		"future":{"n":9007199254740993},
		"hooks":{
			"PermissionRequest":[{"matcher":"Bash","future":true,"hooks":[` + user + `,
				{"command":"\"C:\\Program Files\\Persona\\persona-node.exe\" codex-hook","async":false}]}],
			"SessionStart":[{"hooks":[{"command":"exec '/old directory/bin/personad' codex-hook","async":false}]},{"hooks":[` + user + `]}],
			"SessionEnd":[{"hooks":[{"command":"/old/personad hook --persona-home '/old directory' --codex"}]}]
		}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	const command = `exec '/new directory/bin/persona-node' codex-hook`
	if changed, err := codexhooks.InstallHooks(path, command); err != nil || !changed {
		t.Fatalf("initial install = %v, %v", changed, err)
	}
	if changed, err := codexhooks.InstallHooks(path, command); err != nil || changed {
		t.Fatalf("repeat install = %v, %v", changed, err)
	}
	var file struct {
		Future json.RawMessage
		Hooks  map[string][]struct {
			Matcher string
			Future  bool
			Hooks   []json.RawMessage
		}
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &file); err != nil {
		t.Fatal(err)
	}
	perm := file.Hooks["PermissionRequest"]
	if !codexhooks.SameGroups([]json.RawMessage{file.Future}, []json.RawMessage{json.RawMessage(`{"n":9007199254740993}`)}) ||
		len(perm) != 1 || !perm[0].Future || perm[0].Matcher != "Bash" || !codexhooks.SameGroups(perm[0].Hooks, []json.RawMessage{json.RawMessage(user)}) {
		t.Fatalf("user configuration changed: %s", body)
	}
	if _, exists := file.Hooks["SessionEnd"]; exists {
		t.Fatalf("stale Persona event remains: %s", body)
	}
	for event, groups := range file.Hooks {
		timeout := 5
		if event == codexhooks.EventInterrupt {
			timeout = 3
		}
		managed := 0
		for _, group := range groups {
			for _, raw := range group.Hooks {
				if !codexhooks.IsPersonaHook(raw) {
					continue
				}
				managed++
				var handler struct {
					Type, Command string
					Async         bool
					Timeout       int
				}
				if json.Unmarshal(raw, &handler) != nil || handler.Type != "command" ||
					handler.Command != command || !handler.Async || handler.Timeout != timeout {
					t.Fatalf("unexpected %s handler: %s", event, raw)
				}
				if strings.HasSuffix(event, "ToolUse") && group.Matcher != "request_user_input" {
					t.Fatalf("%s matcher = %q", event, group.Matcher)
				}
			}
		}
		if event == "PermissionRequest" && managed != 0 || event != "PermissionRequest" && managed != 1 {
			t.Fatalf("%s has %d Persona hooks", event, managed)
		}
	}
	if len(file.Hooks) != 9 {
		t.Fatalf("unexpected hook events: %s", body)
	}
}
