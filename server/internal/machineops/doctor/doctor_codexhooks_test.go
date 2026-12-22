package doctor_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/machineops/doctor"
)

func TestCodexHooksFileIssuesLocalValidation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mutate     func(string)
		wantIssues bool
	}{
		{name: "installed", wantIssues: false},
		{name: "missing", mutate: func(path string) { _ = os.Remove(path) }, wantIssues: true},
		{name: "malformed", mutate: func(path string) { _ = os.WriteFile(path, []byte("{"), 0o600) }, wantIssues: true},
		{name: "missing event", mutate: func(path string) { _ = os.WriteFile(path, []byte(`{"hooks":{}}`), 0o600) }, wantIssues: true},
		{name: "synchronous", mutate: func(path string) {
			b, _ := os.ReadFile(path)
			_ = os.WriteFile(path, []byte(strings.ReplaceAll(string(b), `"async": true`, `"async": false`)), 0o600)
		}, wantIssues: true},
		{name: "long timeout", mutate: func(path string) {
			b, _ := os.ReadFile(path)
			_ = os.WriteFile(path, []byte(strings.ReplaceAll(string(b), `"timeout": 5`, `"timeout": 60`)), 0o600)
		}, wantIssues: true},
		{name: "permission request", mutate: func(path string) {
			b, _ := os.ReadFile(path)
			var file map[string]json.RawMessage
			_ = json.Unmarshal(b, &file)
			var hooks map[string]json.RawMessage
			_ = json.Unmarshal(file["hooks"], &hooks)
			hooks["PermissionRequest"] = json.RawMessage(`[{"hooks":[{"type":"command","command":"personad codex-hook","async":true,"timeout":5}]}]`)
			file["hooks"], _ = json.Marshal(hooks)
			b, _ = json.Marshal(file)
			_ = os.WriteFile(path, b, 0o600)
		}, wantIssues: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "hooks.json")
			if _, err := codexhooks.InstallHooks(path, "personad codex-hook"); err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil {
				tc.mutate(path)
			}
			before, _ := os.ReadFile(path)
			installed := false
			issues := doctor.CodexHooksFileIssues(home, "en", &installed)
			if (len(issues) > 0) != tc.wantIssues {
				t.Fatalf("issues = %v (installed=%v), wantIssues=%v", issues, installed, tc.wantIssues)
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("Doctor modified hook configuration")
			}
		})
	}
}
