//go:build !node_shard || node_launcher

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestClaudeSettingsFlagAndPS(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{
			name: "separate flag",
			argv: []string{"claude", "--setting-sources", "project,local", "--settings", "/home/user/.claude/profiles/custom.json", "--resume", "abc"},
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "equals flag",
			argv: []string{"claude", "--settings=/home/user/.claude/profiles/custom.json"},
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "last settings wins",
			argv: []string{"claude", "--settings", "/tmp/first.json", "--settings=/tmp/second.json"},
			want: "/tmp/second.json",
		},
		{
			name: "ignores flag after double dash",
			argv: []string{"claude", "--", "--settings", "/tmp/ignored.json"},
			want: "",
		},
		{
			name: "ignores inline json",
			argv: []string{"claude", "--settings", `{"env":{"ANTHROPIC_BASE_URL":"https://example.com"}}`},
			want: "",
		},
		{
			name: "no settings flag",
			argv: []string{"claude", "--resume", "abc"},
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run("argv/"+tc.name, func(t *testing.T) {
			if got := claudeSettingsFlag(tc.argv); got != tc.want {
				t.Fatalf("claudeSettingsFlag(%v) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}

	psCases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "separate flag before env",
			line: " 4242 /usr/local/bin/claude --setting-sources project,local --settings /home/user/.claude/profiles/custom.json HOME=/home/user PATH=/usr/bin",
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "equals flag before option",
			line: " 4242 claude --settings=/home/user/.claude/profiles/custom.json --resume sid HOME=/home/user",
			want: "/home/user/.claude/profiles/custom.json",
		},
		{
			name: "path with space before env",
			line: " 4242 claude --settings /home/a b/.claude/profiles/custom.json HOME=/home/a",
			want: "/home/a b/.claude/profiles/custom.json",
		},
		{
			name: "ignores inline json",
			line: ` 4242 claude --settings {"env":{"A":"B"}} HOME=/home/user`,
			want: "",
		},
		{
			name: "no settings flag",
			line: " 4242 claude --resume sid HOME=/home/user",
			want: "",
		},
	}
	for _, tc := range psCases {
		t.Run("ps/"+tc.name, func(t *testing.T) {
			if got := psSettingsFlag(tc.line); got != tc.want {
				t.Fatalf("psSettingsFlag(%q) = %q, want %q", tc.line, got, tc.want)
			}
		})
	}
}

func TestInferLauncherFromWrapperSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	profileDir := filepath.Join(home, ".claude", "profiles")
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customProfile := filepath.Join(profileDir, "custom.json")
	sharedProfile := filepath.Join(profileDir, "shared.json")
	for _, p := range []string{customProfile, sharedProfile} {
		if err := os.WriteFile(p, []byte(`{"env":{"ANTHROPIC_BASE_URL":"https://api.example.com"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	symlinkProfile := filepath.Join(home, "custom-link.json")
	if err := os.Symlink(customProfile, symlinkProfile); err != nil {
		t.Fatal(err)
	}

	setCache := func(list []proto.Launcher, settings map[string]string) {
		shellLaunchersOf(t, list...)
		launcherCache.Lock()
		launcherCache.settings = settings
		launcherCache.Unlock()
	}

	setCache(
		[]proto.Launcher{
			{Name: "claude-custom", Source: "path"},
			{Name: "claude-shared-a", Source: "path"},
			{Name: "claude-shared-b", Source: "path"},
			{Name: "claude-env", BaseURL: "https://env.example.com", Model: "example-model", Source: "zshrc"},
		},
		map[string]string{
			"claude-custom":   "$HOME/.claude/profiles/custom.json",
			"claude-shared-a": sharedProfile,
			"claude-shared-b": sharedProfile,
		},
	)

	newTestNode := func(pid int, sid, cwd string, pe procEnv) *Node {
		t.Helper()
		sessDir := filepath.Join(home, ".claude", "sessions")
		if err := os.MkdirAll(sessDir, 0o755); err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(map[string]any{"sessionId": sid, "cwd": cwd})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sessDir, "4242.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
		n := &Node{
			home:  home,
			state: &stateFile{},
			cdirs: newClaudeDirs(),
		}
		n.cdirs.scan = func() map[int]procEnv {
			return map[int]procEnv{pid: pe}
		}
		return n
	}

	t.Run("unique --settings space form resolves wrapper launcher without env hints", func(t *testing.T) {
		sid := "11111111-1111-4111-8111-111111111111"
		argv := []string{"claude", "--setting-sources", "project,local", "--settings", customProfile}
		n := newTestNode(4242, sid, home, procEnv{Cmd: true, Settings: claudeSettingsFlag(argv)})
		if got := n.inferLauncher(sid); got != "claude-custom" {
			t.Fatalf("inferLauncher = %q, want claude-custom", got)
		}
		if launcher, known := n.ownLauncher(sid); launcher != "claude-custom" || !known {
			t.Fatalf("ownLauncher = (%q, %v), want (claude-custom, true)", launcher, known)
		}
	})

	t.Run("unique --settings= form resolves wrapper launcher", func(t *testing.T) {
		sid := "22222222-2222-4222-8222-222222222222"
		argv := []string{"claude", "--settings=" + customProfile}
		n := newTestNode(4242, sid, home, procEnv{Cmd: true, Settings: claudeSettingsFlag(argv)})
		if got := n.inferLauncher(sid); got != "claude-custom" {
			t.Fatalf("inferLauncher = %q, want claude-custom", got)
		}
	})

	t.Run("relative --settings path resolved against session cwd matches", func(t *testing.T) {
		sid := "33333333-3333-4333-8333-333333333333"
		argv := []string{"claude", "--settings", "profiles/custom.json"}
		n := newTestNode(4242, sid, filepath.Join(home, ".claude"), procEnv{Cmd: true, Settings: claudeSettingsFlag(argv)})
		if got := n.inferLauncher(sid); got != "claude-custom" {
			t.Fatalf("inferLauncher = %q, want claude-custom", got)
		}
	})

	t.Run("symlinked --settings path matches canonical pathSettings", func(t *testing.T) {
		sid := "44444444-4444-4444-8444-444444444444"
		argv := []string{"claude", "--settings", symlinkProfile}
		n := newTestNode(4242, sid, home, procEnv{Cmd: true, Settings: claudeSettingsFlag(argv)})
		if got := n.inferLauncher(sid); got != "claude-custom" {
			t.Fatalf("inferLauncher = %q, want claude-custom", got)
		}
	})

	t.Run("shared --settings profile across two launchers stays ambiguous and unknown", func(t *testing.T) {
		sid := "55555555-5555-4555-8555-555555555555"
		argv := []string{"claude", "--settings", sharedProfile}
		n := newTestNode(4242, sid, home, procEnv{Cmd: true, Settings: claudeSettingsFlag(argv)})
		if got := n.inferLauncher(sid); got != "" {
			t.Fatalf("inferLauncher = %q, want empty for ambiguous shared profile", got)
		}
		if launcher, known := n.ownLauncher(sid); launcher != "claude" || known {
			t.Fatalf("ownLauncher = (%q, %v), want (claude, false)", launcher, known)
		}
	})

	t.Run("native default claude without --settings stays unknown and env inference still works", func(t *testing.T) {
		sidDefault := "66666666-6666-4666-8666-666666666666"
		n := newTestNode(4242, sidDefault, home, procEnv{Cmd: true})
		if got := n.inferLauncher(sidDefault); got != "" {
			t.Fatalf("native default inferLauncher = %q, want empty", got)
		}

		sidEnv := "77777777-7777-4777-8777-777777777777"
		nEnv := newTestNode(4242, sidEnv, home, procEnv{Cmd: true, BaseURL: "https://env.example.com", Model: "example-model"})
		if got := nEnv.inferLauncher(sidEnv); got != "claude-env" {
			t.Fatalf("env inferLauncher = %q, want claude-env", got)
		}
	})
}
