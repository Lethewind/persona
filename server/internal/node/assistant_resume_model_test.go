//go:build !node_shard || node_assistant

package node

import (
	"os"
	"path/filepath"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// A conversation whose model configuration names no model resumes on its launcher's default: Claude Code would keep
// the model the session ran on last, so the node names the default unless the launcher names a model itself (#2487).
func TestAssistantResumeModel(t *testing.T) {
	configured := func(model string) modelExecution {
		return modelExecution{Model: model, Fingerprint: "configured", IsMain: true}
	}
	for _, tt := range []struct {
		name, rc, launcher string
		user, project      string // the user's settings.json, the project's .claude/settings.json
		execution          modelExecution
		resume             bool
		want               string // the --model it starts with, "" for none
	}{
		{"the default", "", "claude", "", "", configured(""), true, "default"},
		{"the user's settings", "", "claude", `{"model":"sonnet"}`, "", configured(""), true, "sonnet"},
		{"the project's over the user's", "", "claude", `{"model":"sonnet"}`, `{"model":"opus"}`, configured(""), true, "opus"},
		{"a configured model", "", "claude", `{"model":"sonnet"}`, "", configured("haiku"), true, "haiku"},
		{"a new conversation", "", "claude", "", "", configured(""), false, ""},
		{"a hub that resolved nothing", "", "claude", "", "", modelExecution{}, true, ""},
		{"the shell exports a model", "export ANTHROPIC_MODEL=gateway-model", "claude", "", "", configured(""), true, ""},
		{"a settings env names a model", "", "claude", `{"env":{"ANTHROPIC_DEFAULT_OPUS_MODEL":"gateway-opus"}}`, "", configured(""), true, ""},
		{"the launcher names a model", `function pinned { export ANTHROPIC_MODEL=gateway-model; command claude "$@"; }`, "pinned", "", "", configured(""), true, ""},
		{"the launcher passes --model", `function fixed { command claude --model gateway-model "$@"; }`, "fixed", "", "", configured(""), true, ""},
		{"a launcher that names none", `function plain { command claude "$@"; }`, "plain", `{"model":"sonnet"}`, "", configured(""), true, "sonnet"},
		{"a model setting that is no model id", "", "claude", `{"model":"not a model"}`, "", configured(""), true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fakeClaudeHome(t, "read line\nprintf '%s\\n' '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
			for _, k := range append([]string{"CLAUDE_CONFIG_DIR"}, nodeassistant.ClaudeModelVars()...) {
				t.Setenv(k, "")
			}
			managed, managedDirs := claudeManagedSettings, claudeManagedSettingsDirs
			claudeManagedSettings, claudeManagedSettingsDirs = nil, nil
			t.Cleanup(func() { claudeManagedSettings, claudeManagedSettingsDirs = managed, managedDirs })
			writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), tt.rc+"\n")
			settleFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"))
			n := codexTestNode(t)
			n.home = os.Getenv("HOME")
			n.dir = t.TempDir()
			withFakeHub(t, n)
			cwd := t.TempDir()
			profile := n.profiles().ConfigDir(tt.launcher, "")
			if tt.resume {
				profile = n.claudeDirsOwner().DefaultDir()
			}
			for dir, s := range map[string]string{profile: tt.user, filepath.Join(cwd, ".claude"): tt.project} {
				if s == "" {
					continue
				}
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(s), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			p, err := n.spawnClaude("11111111-2222-3333-4444-555555555555", cwd, tt.launcher, tt.resume, false, tt.execution)
			if err != nil {
				t.Fatal(err)
			}
			defer n.stopAssistant(p.ID())
			got := ""
			if i := indexOf(nowOf(p).Cmd.Args, "--model"); i >= 0 && i+1 < len(nowOf(p).Cmd.Args) {
				got = nowOf(p).Cmd.Args[i+1]
			}
			if got != tt.want {
				t.Fatalf("--model %q, want %q: %q", got, tt.want, nowOf(p).Cmd.Args)
			}
		})
	}
}

func TestResumeModelOfPrecedenceAndUnset(t *testing.T) {
	setup := func(t *testing.T, rc string) (*Node, string, string) {
		t.Helper()
		fakeClaudeHome(t, "exit 0\n")
		for _, k := range append([]string{"CLAUDE_CONFIG_DIR"}, nodeassistant.ClaudeModelVars()...) {
			t.Setenv(k, "")
		}
		managed, managedDirs := claudeManagedSettings, claudeManagedSettingsDirs
		claudeManagedSettings, claudeManagedSettingsDirs = nil, nil
		t.Cleanup(func() { claudeManagedSettings, claudeManagedSettingsDirs = managed, managedDirs })
		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), rc+"\n")
		settleFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"))
		n := codexTestNode(t)
		n.home = os.Getenv("HOME")
		n.dir = t.TempDir()
		cwd := t.TempDir()
		profile := n.claudeDirsOwner().DefaultDir()
		return n, cwd, profile
	}
	writeJSON := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("launcher unset clears shell model env", func(t *testing.T) {
		rc := "export ANTHROPIC_MODEL=shell-gateway\nfunction clean { unset ANTHROPIC_MODEL; command claude \"$@\"; }\n"
		n, cwd, profile := setup(t, rc)
		writeJSON(t, filepath.Join(profile, "settings.json"), `{"model":"sonnet"}`)
		got, ok := n.resumeModelOf("clean", cwd, "", profile)
		if !ok || got != "sonnet" {
			t.Fatalf("resumeModelOf = (%q, %v), want (%q, true)", got, ok, "sonnet")
		}
	})

	t.Run("project settings env wins over user empty override", func(t *testing.T) {
		n, cwd, profile := setup(t, "")
		writeJSON(t, filepath.Join(cwd, ".claude", "settings.json"), `{"env":{"ANTHROPIC_MODEL":"project-gateway"}}`)
		writeJSON(t, filepath.Join(profile, "settings.json"), `{"env":{"ANTHROPIC_MODEL":""}}`)
		got, ok := n.resumeModelOf("claude", cwd, "", profile)
		if !ok || got != "" {
			t.Fatalf("resumeModelOf = (%q, %v), want (%q, true)", got, ok, "")
		}
	})

	t.Run("higher settings empty env clears user and shell model env", func(t *testing.T) {
		n, cwd, profile := setup(t, "export ANTHROPIC_MODEL=shell-gateway")
		writeJSON(t, filepath.Join(cwd, ".claude", "settings.local.json"), `{"env":{"ANTHROPIC_MODEL":""}}`)
		writeJSON(t, filepath.Join(profile, "settings.json"), `{"env":{"ANTHROPIC_MODEL":"user-gateway"}}`)
		got, ok := n.resumeModelOf("claude", cwd, "", profile)
		if !ok || got != "default" {
			t.Fatalf("resumeModelOf = (%q, %v), want (%q, true)", got, ok, "default")
		}
	})

	t.Run("managed drop-ins override base file in reverse alphabetical order", func(t *testing.T) {
		n, cwd, profile := setup(t, "")
		managedRoot := t.TempDir()
		baseFile := filepath.Join(managedRoot, "managed-settings.json")
		dropInDir := filepath.Join(managedRoot, "managed-settings.d")
		writeJSON(t, baseFile, `{"model":"haiku","env":{"ANTHROPIC_MODEL":"base-gateway"}}`)
		writeJSON(t, filepath.Join(dropInDir, "10-first.json"), `{"model":"sonnet","env":{"ANTHROPIC_MODEL":"first-gateway"}}`)
		writeJSON(t, filepath.Join(dropInDir, "20-second.json"), `{"model":"opus","env":{"ANTHROPIC_MODEL":""}}`)
		writeJSON(t, filepath.Join(dropInDir, ".99-hidden.json"), `{"model":"haiku","env":{"ANTHROPIC_MODEL":"hidden-gateway"}}`)
		if err := os.MkdirAll(filepath.Join(dropInDir, "99-dir.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		claudeManagedSettings = []string{baseFile}
		claudeManagedSettingsDirs = []string{dropInDir}
		got, ok := n.resumeModelOf("claude", cwd, "", profile)
		if !ok || got != "opus" {
			t.Fatalf("resumeModelOf = (%q, %v), want (%q, true)", got, ok, "opus")
		}
	})
}
