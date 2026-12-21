//go:build !node_shard || node_launcher

package node

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestModelAliasSettingsArePrivateAndIsolated(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	base := filepath.Join(home, "base.json")
	writeFile(t, base, `{"model":"main","env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"original","ANTHROPIC_DEFAULT_HAIKU_MODEL":"default-fast","EXAMPLE_AUTH":"test-value"}}`)
	start := func(model string) string {
		t.Helper()
		path, selected, err := n.claudeModelAliasSettings(t.Context(), "claude", home, base, proto.ModelAliases{"sonnet_model": model}, "")
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || !permIs(info, 0o600) {
			t.Fatalf("settings must be private: %v", err)
		}
		settings := readSettings(t, path)
		env, _ := settings["env"].(map[string]any)
		if selected != "main" || settings["model"] != "main" || env["ANTHROPIC_DEFAULT_SONNET_MODEL"] != model ||
			env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "default-fast" || env["EXAMPLE_AUTH"] != "test-value" {
			t.Fatal("override lost inherited settings or modified the main model")
		}
		return path
	}
	first := start("vendor/one")
	assertModelSettingsHMAC(t, n.dir, "model-aliases", first)
	if first != start("vendor/one") {
		t.Error("identical alias settings did not reuse their path")
	}
	if first == start("vendor/two") || readSettings(t, base)["env"].(map[string]any)["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "original" {
		t.Fatal("a start overwrote shared settings")
	}
}

func assertModelSettingsHMAC(t *testing.T, dir, kind, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) == fmt.Sprintf("%s-%x.json", kind, sha256.Sum256(raw)) {
		t.Fatal("settings filename exposes an unkeyed digest")
	}
	keyPath := filepath.Join(dir, "model-settings.key")
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("settings key mode = %04o, want 0600", info.Mode().Perm())
	}
	key, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	if filepath.Base(path) != fmt.Sprintf("%s-%x.json", kind, mac.Sum(nil)) {
		t.Fatal("settings filename does not match the digest from the persisted key")
	}
}

func TestWriteModelSettingsReusesKeyAcrossProcesses(t *testing.T) {
	const dirEnv = "NODE_TEST_MODEL_SETTINGS_DIR"
	const pathEnv = "NODE_TEST_MODEL_SETTINGS_PATH"
	settings := []byte(`{"env":{"EXAMPLE_AUTH":"fixture-value"}}`)
	if dir := os.Getenv(dirEnv); dir != "" {
		path, err := writeModelSettings(dir, "fixture", settings)
		if err != nil {
			t.Fatal(err)
		}
		if path != os.Getenv(pathEnv) {
			t.Fatal("the child process used a different settings path")
		}
		return
	}
	t.Parallel()
	dir := t.TempDir()
	path, err := writeModelSettings(dir, "fixture", settings)
	if err != nil {
		t.Fatal(err)
	}
	assertModelSettingsHMAC(t, dir, "fixture", path)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWriteModelSettingsReusesKeyAcrossProcesses$")
	cmd.Env = append(os.Environ(), dirEnv+"="+dir, pathEnv+"="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("settings writer subprocess: %v\n%s", err, out)
	}
	otherDir := t.TempDir()
	otherPath, err := writeModelSettings(otherDir, "fixture", settings)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) == filepath.Base(otherPath) {
		t.Fatal("different node directories used the same settings digest")
	}
}

func TestWriteModelSettingsUsesKeyWhenItCannotPersistOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "model-settings.key"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := []byte(`{"env":{"EXAMPLE_AUTH":"fixture-value"}}`)
	first, err := writeModelSettings(dir, "fixture", settings)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(first) == fmt.Sprintf("fixture-%x.json", sha256.Sum256(settings)) {
		t.Fatal("an unavailable key file exposed an unkeyed digest")
	}
	second, err := writeModelSettings(dir, "fixture", settings)
	if err != nil || first != second {
		t.Fatalf("unavailable key file should permit reuse within this process: %v", err)
	}
}

func TestDispatchClaudeEnvNeverInheritsNativeAliases(t *testing.T) {
	env := map[string]any{
		"ANTHROPIC_MODEL":                      "claude-opus-5-5",
		"ANTHROPIC_DEFAULT_SONNET_MODEL":       "vendor/claude-sonnet-5",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL":        "haiku",
		"ANTHROPIC_DEFAULT_FABLE_MODEL":        "anthropic.claude-fable-5",
		"CLAUDE_CODE_SUBAGENT_MODEL":           "claude-haiku-4-5",
		"CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK": "0",
	}
	if model := dispatchClaudeEnv(env, proto.ModelAliases{"opus_model": "claude-opus-5-5"}, "vendor/main", "", nil); model != "vendor/main" {
		t.Fatal("dispatch inherited a native default")
	}
	for _, key := range []string{"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL", "CLAUDE_CODE_SUBAGENT_MODEL"} {
		if env[key] != "vendor/main" {
			t.Fatalf("unexpected automatic model in %s", key)
		}
	}
	if env[workflowSubagentModelEnv] != "inherit" {
		t.Fatalf("workflow steps must keep the model their agent() call names, got %q", env[workflowSubagentModelEnv])
	}
	if env["CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK"] != "1" || env["ANTHROPIC_DEFAULT_OPUS_MODEL"] != "claude-opus-5-5" {
		t.Fatal("dispatch did not disable native fallback or preserve the explicit opt-in")
	}
}

// An alias's own --settings is found as the shell would pass it: either form, the last of several, ~ and $HOME
// left for the node to expand. One without, or a function, has none.
func TestAliasOwnSettings(t *testing.T) {
	defs := `alias work="claude --settings ~/.claude/settings.work.json --dangerously-skip-permissions"
alias eqs='claude --settings=$HOME/s.json'
alias two="claude --settings a.json --settings b.json --model m"
alias plain="claude --model m"
alias other="ls --settings x"
`
	_, _, settings, _ := mergeLaunchers(asNode(t, defs, launcherScript))
	want := map[string]string{"work": "~/.claude/settings.work.json", "eqs": "$HOME/s.json", "two": "b.json"}
	if len(settings) != len(want) {
		t.Fatalf("settings %v, want %v", settings, want)
	}
	for k, v := range want {
		if settings[k] != v {
			t.Errorf("%s: %q, want %q", k, settings[k], v)
		}
	}
}

// A claude start of a launcher with its own settings passes one file that is both: the launcher's env (its token)
// and keys, and Persona's hooks after its own. Claude Code keeps only the last --settings: before, the launcher's
// was dropped and claude was "Not logged in".
func TestClaudeSettingsMergesTheLaunchers(t *testing.T) {
	home, cwd := t.TempDir(), t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), logger: log.New(io.Discard, "", 0)}
	ours := filepath.Join(n.dir, "claude-settings.json")
	writeFile(t, ours, `{"hooks":{"PreToolUse":[{"matcher":"AskUserQuestion","hooks":[{"type":"command","command":"personad hook"}]}],
		"Stop":[{"hooks":[{"type":"command","command":"personad hook"}]}]}}`)
	writeFile(t, filepath.Join(home, ".claude/settings.work.json"), `{"env":{"ANTHROPIC_AUTH_TOKEN":"tok","ANTHROPIC_BASE_URL":"https://gw.example.com"},
		"model":"m1","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"their-hook"}]}]}}`)
	writeFile(t, filepath.Join(cwd, "rel.json"), `{"model":"rel"}`)
	withLauncherSettings(t, map[string]string{
		"work": "~/.claude/settings.work.json", "home": "$HOME/.claude/settings.work.json", "rel": "rel.json",
		"inline": `{"model":"inline"}`, "gone": "~/missing.json", "broken": "{not json",
	})
	ctx := context.Background()

	got := n.claudeSettings(ctx, "work", ours, cwd)
	if got != filepath.Join(n.dir, "launcher-settings", "work-claude-settings.json") {
		t.Fatalf("path %s", got)
	}
	s := readSettings(t, got)
	env, _ := s["env"].(map[string]any)
	if env["ANTHROPIC_AUTH_TOKEN"] != "tok" || env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" || s["model"] != "m1" {
		t.Errorf("the launcher's settings are not all there: %v", s)
	}
	if c := hookCommands(t, s, "PreToolUse"); len(c) != 2 || c[0] != "their-hook" || c[1] != "personad hook" {
		t.Errorf("PreToolUse %v, want its own then Persona's", c)
	}
	if c := hookCommands(t, s, "Stop"); len(c) != 1 || c[0] != "personad hook" {
		t.Errorf("Stop %v", c)
	}
	if fi, err := os.Stat(got); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v (%v): it holds the launcher's token", fi.Mode(), err)
	}

	for launcher, model := range map[string]string{"home": "m1", "rel": "rel", "inline": "inline"} {
		if s := readSettings(t, n.claudeSettings(ctx, launcher, ours, cwd)); s["model"] != model || len(hookCommands(t, s, "Stop")) != 1 {
			t.Errorf("%s: %v", launcher, s)
		}
	}
	// Nothing to merge, or nothing that can be: Persona's file, as before.
	for _, launcher := range []string{"claude", "plain", "gone", "broken"} {
		if got := n.claudeSettings(ctx, launcher, ours, cwd); got != ours {
			t.Errorf("%s: %s, want %s", launcher, got, ours)
		}
	}
}

func TestPluginWorktreeCwd(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, "state")}
	root := filepath.Join(n.dir, nodePluginsDir)
	cwd := mkdir(t, filepath.Join(root, "plugin", "worktree"))
	outside := mkdir(t, filepath.Join(home, "project"))
	outsideChild := mkdir(t, filepath.Join(outside, "child"))
	escapeChild := filepath.Join(root, "escape-child")
	links := map[string]string{
		filepath.Join(root, "escape"): outside,
		filepath.Join(home, "alias"):  cwd,
		filepath.Join(home, "root"):   root,
		escapeChild:                   outsideChild,
	}
	for name, target := range links {
		if err := os.Symlink(target, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, cwd string
		want      bool
	}{
		{"empty", "", false},
		{"inside", cwd, true},
		{"root itself", root, false},
		{"symlink to root itself", filepath.Join(home, "root"), false},
		{"prefix sibling", filepath.Join(root+"-backup", "plugin"), false},
		{"ordinary directory", outside, false},
		{"symlink out of root", filepath.Join(root, "escape"), false},
		{"parent segment after a symlink", escapeChild + string(filepath.Separator) + filepath.FromSlash("../child"), false},
		{"symlink into root", filepath.Join(home, "alias"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := n.pluginWorktreeCwd(tc.cwd); got != tc.want {
				t.Errorf("pluginWorktreeCwd(%q) = %v, want %v", tc.cwd, got, tc.want)
			}
		})
	}
	t.Run("symlinked plugin root and data directory fallback", func(t *testing.T) {
		state := mkdir(t, filepath.Join(home, "fallback"))
		t.Setenv("PERSONA_HOME", state)
		if err := os.Symlink(root, filepath.Join(state, nodePluginsDir)); err != nil {
			t.Fatal(err)
		}
		n := &Node{home: home}
		if !n.pluginWorktreeCwd(cwd) || n.pluginWorktreeCwd(root) {
			t.Error("resolved plugin root must contain its descendants and exclude itself")
		}
	})
}

func TestClaudePluginWorktreeSettingsWithoutHooksPlugin(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(t.TempDir(), home); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), logger: log.New(io.Discard, "", 0)}
	ctx := context.Background()
	cwd := mkdir(t, filepath.Join(n.dir, nodePluginsDir, "plugin", "worktree"))
	repo := mkdir(t, filepath.Join(home, "project"))
	n.setManaged([]proto.ManagedLauncher{{Name: "gateway", BaseURL: "https://gateway.example.com"}})
	withLauncherSettings(t, map[string]string{"work": "project-settings.json"})

	ours := filepath.Join(n.dir, "claude-settings.json")
	writeFile(t, ours, `{"claudeMdExcludes":["project-rules/**"],"hooks":{"Stop":[{"hooks":[{"type":"command","command":"personad hook"}]}]}}`)
	writeFile(t, filepath.Join(cwd, "project-settings.json"),
		`{"claudeMdExcludes":["custom-rules/**","project-rules/**"],"model":"custom-model"}`)
	assistant := filepath.Join(n.dir, "assistant-settings.json")
	writeFile(t, assistant, `{}`)
	if s, h := n.claudeStartSettings(ctx, "claude", "assistant", cwd); s != assistant || h != "" {
		t.Fatalf("assistant settings = %q, hooks = %q", s, h)
	}

	for _, launcher := range []string{"claude", "gateway", "work"} {
		t.Run(launcher, func(t *testing.T) {
			path := n.claudeSettings(ctx, launcher, ours, cwd)
			if want := filepath.Join(n.dir, "launcher-settings"); filepath.Dir(path) != want {
				t.Fatalf("settings = %q, want a generated file in %q", path, want)
			}
			if s, h := n.claudeStartSettings(ctx, launcher, "claude", cwd); s != path || h != "" {
				t.Fatalf("start settings = %q, hooks = %q", s, h)
			}
			s := readSettings(t, path)
			wantExcludes := append(pluginWorktreeHomeExcludes(t, home), "project-rules/**")
			if launcher == "work" {
				wantExcludes = append(wantExcludes, "custom-rules/**")
				if s["model"] != "custom-model" {
					t.Error("merged settings lost the alias's model")
				}
			}
			got := excludesOf(s)
			for _, path := range wantExcludes {
				if !slices.Contains(got, path) {
					t.Errorf("missing exclusion %q", path)
				}
			}
			slices.Sort(got)
			if unique := slices.Compact(got); len(unique) != len(got) {
				t.Error("duplicate worktree exclusions")
			}
			if got := hookCommands(t, s, "Stop"); !slices.Equal(got, []string{"personad hook"}) {
				t.Errorf("hooks = %v", got)
			}
		})
	}
	for _, launcher := range []string{"claude", "gateway"} {
		if got := excludesOf(readSettings(t, n.claudeSettings(ctx, launcher, ours, repo))); !slices.Equal(got, []string{"project-rules/**"}) {
			t.Errorf("normal workspace %s excludes = %v", launcher, got)
		}
	}
}

func TestClaudePluginWorktreeSettingsUseLaunchConfigDir(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	cwd := mkdir(t, filepath.Join(n.dir, nodePluginsDir, "plugin", "worktree"))
	repo := mkdir(t, filepath.Join(home, "project"))
	defaultProfile := mkdir(t, filepath.Join(home, ".claude"))
	plainProfile := mkdir(t, filepath.Join(home, ".config", "claude-work"))
	managedProfile := mkdir(t, filepath.Join(home, "Managed Claude"))
	explicitProfile := mkdir(t, filepath.Join(home, "Explicit Claude"))
	startDir := "~/.config/claude-work"
	n.claudeStartDir.Store(&startDir)
	if got := n.launcherCommand("claude"); got != `CLAUDE_CONFIG_DIR="$HOME"/.config/claude-work claude` {
		t.Fatalf("plain Claude command = %q", got)
	}
	n.setManaged([]proto.ManagedLauncher{{
		Name: "gateway", BaseURL: "https://gateway.example.com",
		Env: "CLAUDE_CONFIG_DIR=" + managedProfile,
	}})
	writeFile(t, filepath.Join(n.dir, "claude-settings.json"), `{}`)
	plugin := n.hooksPlugin("claude")

	for _, mode := range []struct {
		name    string
		plugins bool
	}{{"settings hooks", false}, {"hooks plugin", true}} {
		t.Run(mode.name, func(t *testing.T) {
			wantHooks := ""
			if mode.plugins {
				n.claudeV.set("2.1.318")
				writeFile(t, filepath.Join(plugin, "hooks", "hooks.json"), `{"hooks":{}}`)
				wantHooks = plugin
			}
			for _, tc := range []struct {
				name, launcher, profile, unwanted string
				configDir                         []string
			}{
				{name: "plain Claude", launcher: "claude", profile: plainProfile, unwanted: managedProfile},
				{name: "managed launcher", launcher: "gateway", profile: managedProfile, unwanted: plainProfile},
				{name: "explicit managed profile", launcher: "gateway", profile: explicitProfile, unwanted: managedProfile, configDir: []string{explicitProfile}},
				{name: "empty managed profile", launcher: "gateway", profile: defaultProfile, unwanted: managedProfile, configDir: []string{""}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					path, hooks := n.claudeStartSettings(t.Context(), tc.launcher, "claude", cwd, tc.configDir...)
					if hooks != wantHooks {
						t.Fatalf("hooks = %q, want %q", hooks, wantHooks)
					}
					settings := readSettings(t, path)
					excludes := excludesOf(settings)
					for _, profile := range homeSpellings(t, tc.profile) {
						for _, instruction := range []string{"CLAUDE.md", "AGENTS.md", filepath.Join("rules", "**")} {
							if want := filepath.Join(profile, instruction); !slices.Contains(excludes, want) {
								t.Errorf("missing exclusion %q", want)
							}
						}
					}
					if stale := filepath.Join(tc.unwanted, "CLAUDE.md"); slices.Contains(excludes, stale) {
						t.Errorf("excluded a profile this launch does not use: %q", stale)
					}
					if len(tc.configDir) != 0 {
						env, _ := settings["env"].(map[string]any)
						if _, pinned := env["CLAUDE_CONFIG_DIR"]; pinned {
							t.Error("the managed launcher overrode the explicit profile in settings.env")
						}
					}
					regular, _ := n.claudeStartSettings(t.Context(), tc.launcher, "claude", repo, tc.configDir...)
					if regular != "" {
						if got := excludesOf(readSettings(t, regular)); len(got) != 0 {
							t.Errorf("normal workspace excludes = %v", got)
						}
					}
				})
			}
		})
	}
}

func TestClaudePluginWorktreeSettingsExcludeAncestorInstructions(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	plugins := filepath.Join(n.dir, nodePluginsDir)
	parent := filepath.Join(plugins, "plugin", "checkouts")
	worktree := filepath.Join(parent, "worktree")
	subdir := filepath.Join(worktree, "subdir")
	cwd := mkdir(t, filepath.Join(subdir, "nested"))
	writeFile(t, filepath.Join(worktree, ".git"), "gitdir: ../metadata\n")
	writeFile(t, filepath.Join(n.dir, "claude-settings.json"), `{}`)
	files := []string{"CLAUDE.md", "CLAUDE.local.md"}
	for _, dir := range []string{home, n.dir, parent, worktree, subdir, cwd} {
		for _, file := range files {
			writeFile(t, filepath.Join(dir, file), "# Startup instructions\n")
		}
	}

	path, _ := n.claudeStartSettings(t.Context(), "claude", "claude", cwd)
	got := excludesOf(readSettings(t, path))
	volumeRoot := filepath.VolumeName(cwd) + string(filepath.Separator)
	for _, dir := range []string{parent, filepath.Dir(parent), plugins, n.dir, home, volumeRoot} {
		for _, spelling := range homeSpellings(t, dir) {
			for _, file := range files {
				if want := filepath.Join(spelling, file); !slices.Contains(got, want) {
					t.Errorf("missing ancestor exclusion %q", want)
				}
			}
		}
	}
	for _, dir := range []string{worktree, subdir, cwd} {
		for _, spelling := range homeSpellings(t, dir) {
			for _, file := range files {
				if keep := filepath.Join(spelling, file); slices.Contains(got, keep) {
					t.Errorf("excluded a worktree instruction %q", keep)
				}
			}
		}
	}

	n.claudeStartDir.Store(&worktree)
	localProfile, _ := n.claudeStartSettings(t.Context(), "claude", "claude", cwd)
	if excludes := excludesOf(readSettings(t, localProfile)); !slices.Equal(excludes, got) {
		t.Errorf("a profile inside the worktree added exclusions: %v, want %v", excludes, got)
	}
	n.claudeStartDir.Store(nil)

	other := mkdir(t, filepath.Join(plugins, "other", "worktree"))
	otherPath, _ := n.claudeStartSettings(t.Context(), "claude", "claude", other)
	if path == otherPath {
		t.Fatal("two worktrees with different ancestors share a settings file")
	}
	if after := excludesOf(readSettings(t, path)); !slices.Equal(after, got) {
		t.Errorf("another worktree rewrote the exclusions: %v, want %v", after, got)
	}
}

// A managed launcher's gateway must be in the settings file: settings env wins over the process env, so the user's
// global settings (another gateway) would otherwise replace it.
func TestManagedSettingsCarryTheLaunchersEnv(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), logger: log.New(io.Discard, "", 0)}
	ours := filepath.Join(n.dir, "claude-settings.json")
	writeFile(t, ours, `{"env":{"ANTHROPIC_AUTH_TOKEN":"global"},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"personad hook"}]}]}}`)
	n.setManaged([]proto.ManagedLauncher{{Name: "m", BaseURL: "https://gw.example.com", Model: "m1", APIKey: "k"}})
	got := n.claudeSettings(context.Background(), "m", ours, home)
	if got == ours {
		t.Fatal("a managed launcher used Persona's bare settings")
	}
	s := readSettings(t, got)
	env, _ := s["env"].(map[string]any)
	if env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" || env["ANTHROPIC_API_KEY"] != "k" {
		t.Errorf("the launcher's gateway is missing: %v", env)
	}
	if len(hookCommands(t, s, "Stop")) != 1 {
		t.Errorf("Persona's hooks are missing: %v", s)
	}
	if s["enableArtifact"] != false || env["CLAUDE_CODE_DISABLE_ARTIFACT"] != "1" {
		t.Errorf("Artifacts are not off for a gateway: enableArtifact %v, env %v", s["enableArtifact"], env["CLAUDE_CODE_DISABLE_ARTIFACT"])
	}
	if s["apiKeyHelper"] != "" {
		t.Errorf("the user-global apiKeyHelper must be disabled for a managed launcher: %v", s["apiKeyHelper"])
	}
}

func TestManagedGatewaySettingsMaskInheritedModels(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	const gateway = "https://custom-gateway.invalid"
	modelVars := []string{
		"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_FABLE_MODEL", "ANTHROPIC_SMALL_FAST_MODEL",
		"CLAUDE_CODE_SUBAGENT_MODEL", "ANTHROPIC_CUSTOM_MODEL_OPTION", "ANTHROPIC_CUSTOM_MODEL_OPTION_NAME",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION", "CLAUDE_CODE_MODEL_CAPABILITIES",
	}
	userEnv := map[string]string{gatewayDiscoveryVar: "1"}
	for _, key := range modelVars {
		userEnv[key] = "other-gateway-model"
	}
	user, err := json.Marshal(map[string]any{
		"env": userEnv, "model": "other-gateway-model",
		"modelPicker": map[string]any{"options": []map[string]string{{"model": "other-gateway-model"}}},
		"permissions": map[string]any{"deny": []string{"Bash"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		base       string
		ownProfile bool
		profile    string
		user       string
		mask       bool
	}{
		{name: "default profile", base: gateway, user: string(user), mask: true},
		{name: "resolved default profile", base: gateway, profile: "~/.claude", user: string(user), mask: true},
		{name: "unset profile", base: gateway, profile: "default", user: string(user), mask: true},
		{name: "official endpoint", base: "https://" + proto.AnthropicAPIHost, user: string(user)},
		{name: "launcher profile", base: gateway, ownProfile: true, user: string(user)},
		{name: "session profile", base: gateway, profile: "~/separate-profile", user: string(user)},
		{name: "no model settings", base: gateway, user: `{"env":{"EXAMPLE_SETTING":"preserve-me"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			global := filepath.Join(home, ".claude", "settings.json")
			writeFile(t, global, tc.user)
			launcher := proto.ManagedLauncher{Name: "gateway", BaseURL: tc.base}
			if tc.ownProfile {
				dir := filepath.Join(home, "launcher-profile")
				launcher.Env = "CLAUDE_CONFIG_DIR=" + dir
				writeFile(t, filepath.Join(dir, "settings.json"), tc.user)
			}
			var configDir []string
			if tc.profile != "" {
				configDir = []string{n.expandClaudeDir(tc.profile)}
				if tc.profile == "~/separate-profile" {
					writeFile(t, filepath.Join(configDir[0], "settings.json"), tc.user)
				}
			}
			n.setManaged([]proto.ManagedLauncher{launcher})
			ours := filepath.Join(n.dir, "claude-settings.json")
			writeFile(t, ours, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"personad hook"}]}]}}`)
			path := n.claudeSettings(t.Context(), launcher.Name, ours, home, configDir...)
			s := readSettings(t, path)
			env := s["env"].(map[string]any)
			for _, key := range modelVars {
				value, set := env[key]
				if set != tc.mask || set && value != "" {
					t.Errorf("settings env %s = %v (set %v), want an empty override only with masking (%v)", key, value, set, tc.mask)
				}
			}
			if model, set := s["model"]; set != tc.mask || set && model != "" {
				t.Errorf("model = %v (set %v), want an empty override only with masking (%v)", model, set, tc.mask)
			}
			if picker, set := s["modelPicker"]; set != tc.mask {
				t.Errorf("modelPicker present = %v, want %v", set, tc.mask)
			} else if set {
				raw, err := json.Marshal(picker)
				if err != nil || string(raw) != `{"options":[]}` {
					t.Errorf("modelPicker = %s, want an empty options array (error: %v)", raw, err)
				}
			}
			if _, set := env[gatewayDiscoveryVar]; set {
				t.Error("settings unexpectedly overrode gateway discovery")
			}
			if hooks := hookCommands(t, s, "Stop"); !slices.Equal(hooks, []string{"personad hook"}) {
				t.Errorf("the start's hooks changed: %v", hooks)
			}
			if _, present := s["permissions"]; present {
				t.Error("picked up unrelated permissions in the generated settings")
			}
			if raw, err := os.ReadFile(global); err != nil || string(raw) != tc.user {
				t.Fatalf("the start modified user settings (read error: %v)", err)
			}
		})
	}
}

func TestManagedGatewaySettingsKeepExplicitModelSettings(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"model":"other-gateway-model",
		"modelPicker":{"options":[{"model":"other-gateway-model"}]},
		"env":{"ANTHROPIC_DEFAULT_SONNET_MODEL":"other-gateway-model","ANTHROPIC_DEFAULT_HAIKU_MODEL":"other-gateway-model",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION":"Other gateway","CLAUDE_CODE_MODEL_CAPABILITIES":"other-gateway-model"}}`)
	ours := filepath.Join(n.dir, "claude-settings.json")
	writeFile(t, ours, `{"model":"configured-model","modelPicker":{"options":[{"model":"configured-model"}]},
		"env":{"CLAUDE_CODE_MODEL_CAPABILITIES":"configured-capabilities"}}`)
	launcher := proto.ManagedLauncher{Name: "gateway", BaseURL: "https://custom-gateway.invalid",
		SonnetModel: "configured-tier", Env: "ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION=Configured model"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	s := readSettings(t, n.claudeSettings(t.Context(), launcher.Name, ours, home))
	if s["model"] != "configured-model" {
		t.Errorf("explicit model = %v, want configured-model", s["model"])
	}
	if picker, err := json.Marshal(s["modelPicker"]); err != nil || string(picker) != `{"options":[{"model":"configured-model"}]}` {
		t.Errorf("explicit modelPicker was replaced: %s (error: %v)", picker, err)
	}
	env := s["env"].(map[string]any)
	for key, want := range map[string]string{
		"ANTHROPIC_DEFAULT_HAIKU_MODEL": "", "ANTHROPIC_DEFAULT_SONNET_MODEL": "configured-tier",
		"ANTHROPIC_CUSTOM_MODEL_OPTION_DESCRIPTION": "Configured model", "CLAUDE_CODE_MODEL_CAPABILITIES": "configured-capabilities",
	} {
		if env[key] != want {
			t.Errorf("settings env %s = %v, want %q", key, env[key], want)
		}
	}
}

func TestManagedGatewayAliasSettingsKeepModelClears(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	writeFile(t, filepath.Join(home, ".claude", "settings.json"),
		`{"model":"other-gateway-model","env":{"ANTHROPIC_MODEL":"other-gateway-model"}}`)
	launcher := proto.ManagedLauncher{Name: "gateway", BaseURL: "https://custom-gateway.invalid"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	base, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"", "configured-model"} {
		path, selected, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, home, base, nil, model)
		if err != nil {
			t.Fatal(err)
		}
		s := readSettings(t, path)
		env := s["env"].(map[string]any)
		if selected != model || s["model"] != model || env["ANTHROPIC_MODEL"] != model {
			t.Errorf("selected %q, model %v, ANTHROPIC_MODEL %v, want all %q", selected, s["model"], env["ANTHROPIC_MODEL"], model)
		}
	}
}

// A managed launcher authenticates with its own gateway key: an apiKeyHelper anywhere in Persona's settings would still
// run and present another machine's token to the gateway, which rejects it with 401. The merged settings pin it off.
func TestManagedSettingsDisableTheAPIKeyHelper(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona"), logger: log.New(io.Discard, "", 0)}
	ours := filepath.Join(n.dir, "claude-settings.json")
	writeFile(t, ours, `{"apiKeyHelper":"/home/me/.cpa/get-key","env":{"ANTHROPIC_API_KEY":"global"}}`)
	n.setManaged([]proto.ManagedLauncher{{Name: "m", BaseURL: "https://gw.example.com", Model: "m1", APIKey: "k"}})
	if s := readSettings(t, n.claudeSettings(context.Background(), "m", ours, home)); s["apiKeyHelper"] != "" {
		t.Errorf("apiKeyHelper %v, want the helper disabled", s["apiKeyHelper"])
	}
}

// Persona's own settings not written yet (a test's node; a write that failed): the managed launcher's gateway still
// goes in, alone, and nothing is logged (#1364: a node without a logger crashed here).
func TestManagedSettingsWithoutPersonasFile(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	ours := filepath.Join(n.dir, "claude-settings.json")
	n.setManaged([]proto.ManagedLauncher{{Name: "m", BaseURL: "https://gw.example.com", Model: "m1", APIKey: "k"}})
	got := n.claudeSettings(context.Background(), "m", ours, home)
	if got == ours {
		t.Fatal("the bare settings, which are not there")
	}
	if env, _ := readSettings(t, got)["env"].(map[string]any); env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" {
		t.Errorf("the launcher's gateway is missing: %v", env)
	}
	if readSettings(t, got)["enableArtifact"] != false {
		t.Error("Artifacts are not off in the env-only settings (the hooks-as-plugin start)")
	}
	if readSettings(t, got)["apiKeyHelper"] != "" {
		t.Error("the apiKeyHelper is not disabled in the env-only settings (the hooks-as-plugin start)")
	}
	writeFile(t, ours, `null`)
	if env, _ := readSettings(t, n.claudeSettings(context.Background(), "m", ours, home))["env"].(map[string]any); env["ANTHROPIC_API_KEY"] != "k" {
		t.Errorf("settings that say null: %v", env)
	}
}

// A managed launcher's start gets its own settings file (#17035): the launcher's gateway and the model this start
// runs, with the per-start aliases on top. The shared "<launcher>-env-settings.json" is never changed by a start, so
// one conversation's alias cannot reach another's, and two starts never share a file.
func TestModelAliasSettingsForAManagedLauncher(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	n.setManaged([]proto.ManagedLauncher{{Name: "m", BaseURL: "https://gw.example.com", Model: "gateway-model", APIKey: "secret"}})
	l, ok := n.managedLauncher("m")
	if !ok {
		t.Fatal("the managed launcher is gone")
	}
	shared, err := n.mergeManagedSettings("m", l, "", home)
	if err != nil {
		t.Fatal(err)
	}
	// The start that brings no alias of its own still runs on the launcher's gateway and model: it cannot use the
	// shared file itself, since another start's alias must not be in it.
	provided, selected, err := n.claudeModelAliasSettings(t.Context(), "m", home, shared, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if selected != "gateway-model" {
		t.Fatalf("selected %q, want the gateway's model", selected)
	}
	s := readSettings(t, provided)
	env, _ := s["env"].(map[string]any)
	if s["model"] != "gateway-model" || env["ANTHROPIC_MODEL"] != "gateway-model" ||
		env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" || env["ANTHROPIC_API_KEY"] != "secret" {
		t.Fatalf("the launcher's gateway and model are missing: %v", s)
	}
	// A second start with its own alias gets another private file; neither it nor the shared file changes what the
	// first start wrote.
	aliased, selected, err := n.claudeModelAliasSettings(t.Context(), "m", home, shared,
		proto.ModelAliases{"sonnet_model": "vendor/sonnet"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if selected != "gateway-model" || aliased == provided {
		t.Fatalf("second start: settings %q (first %q), selected %q; want its own file", aliased, provided, selected)
	}
	if env, _ := readSettings(t, aliased)["env"].(map[string]any); env["ANTHROPIC_DEFAULT_SONNET_MODEL"] != "vendor/sonnet" {
		t.Fatalf("the per-start alias is missing: %v", env)
	}
	for name, path := range map[string]string{"the shared settings": shared, "the first start": provided} {
		if env, _ := readSettings(t, path)["env"].(map[string]any); env["ANTHROPIC_DEFAULT_SONNET_MODEL"] == "vendor/sonnet" {
			t.Errorf("a per-start alias reached %s: %v", name, env)
		}
	}
}

func TestClaudeOverrideRebindsLauncherModelDefaults(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com",
		Model: "provider/default-model", SonnetModel: "provider/standard", TimeoutMS: 65000,
		Env: "EXAMPLE_SETTING=preserve-me"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	shared, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, model, wantModel, wantSubagent string
		aliases                              proto.ModelAliases
	}{
		{name: "default", wantModel: launcher.Model, wantSubagent: "inherit"},
		{name: "first override", model: "provider/first", wantModel: "provider/first", wantSubagent: "inherit"},
		{name: "second override", model: "provider/second", wantModel: "provider/second", wantSubagent: "inherit"},
		{name: "explicit subagent", model: "provider/third", wantModel: "provider/third", wantSubagent: launcher.Model,
			aliases: proto.ModelAliases{"subagent_model": launcher.Model}},
	}
	paths := make(chan string, len(cases))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path, selected, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, home, shared, tc.aliases, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if selected != tc.wantModel || path == shared {
				t.Fatalf("selected %q, private settings = %t", selected, path != shared)
			}
			paths <- path
			env := readSettings(t, path)["env"].(map[string]any)
			for key, want := range map[string]string{
				"ANTHROPIC_MODEL": tc.wantModel, "ANTHROPIC_DEFAULT_OPUS_MODEL": tc.wantModel,
				"ANTHROPIC_DEFAULT_HAIKU_MODEL": tc.wantModel, "ANTHROPIC_DEFAULT_SONNET_MODEL": launcher.SonnetModel,
				"CLAUDE_CODE_SUBAGENT_MODEL": tc.wantSubagent, "CLAUDE_CODE_WORKFLOW_SUBAGENT_MODEL": "inherit",
				"ANTHROPIC_BASE_URL": launcher.BaseURL, "API_TIMEOUT_MS": "65000", "EXAMPLE_SETTING": "preserve-me",
			} {
				if got := env[key]; got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
	t.Cleanup(func() {
		close(paths)
		seen := map[string]bool{}
		for path := range paths {
			if seen[path] {
				t.Error("two concurrent starts used the same settings file")
			}
			seen[path] = true
		}
		env := readSettings(t, shared)["env"].(map[string]any)
		if env["ANTHROPIC_MODEL"] != launcher.Model || env["CLAUDE_CODE_SUBAGENT_MODEL"] != launcher.Model {
			t.Fatal("a per-session model changed the shared settings")
		}
	})
}

func TestManagedClaudeLaunchOverridePreservesLastGeneratedSettings(t *testing.T) {
	launcher := proto.ManagedLauncher{Name: "test-launcher", Model: "provider/default-model", SonnetModel: "provider/standard"}
	base, err := writeSettings(t.TempDir(), "base.json", []byte(`{"env":{"ANTHROPIC_MODEL":"provider/default-model",`+
		`"CLAUDE_CODE_SUBAGENT_MODEL":"provider/default-model","EXAMPLE_SETTING":"keep"},"fastMode":true}`))
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--settings", `{"fastMode":false}`, "--settings=" + base, "--model", "provider/override", "--", "--settings=prompt"}
	gotArgs, gotEnv, err := managedClaudeLaunchOverride(args, managedEnv(launcher), launcher.Model, nil, filepath.Dir(filepath.Dir(base)))
	if err != nil {
		t.Fatal(err)
	}
	path := settingsArg(gotArgs)
	if path == base || gotArgs[6] != "--settings=prompt" || settingsArg(args) != base {
		t.Fatal("an override must replace only the effective settings in its own argument vector")
	}
	settings := readSettings(t, path)
	env := settings["env"].(map[string]any)
	if settings["fastMode"] != true || env["EXAMPLE_SETTING"] != "keep" {
		t.Fatal("overriding the model lost unrelated settings")
	}
	for key, want := range map[string]string{
		"ANTHROPIC_MODEL": "provider/override", "CLAUDE_CODE_SUBAGENT_MODEL": "inherit",
		"ANTHROPIC_DEFAULT_OPUS_MODEL": "provider/override", "ANTHROPIC_DEFAULT_SONNET_MODEL": launcher.SonnetModel,
	} {
		if got := envValue(gotEnv, key); got != want {
			t.Errorf("child %s = %q, want %q", key, got, want)
		}
	}
	if env["ANTHROPIC_MODEL"] != "provider/override" || env["CLAUDE_CODE_SUBAGENT_MODEL"] != "inherit" ||
		readSettings(t, base)["env"].(map[string]any)["ANTHROPIC_MODEL"] != launcher.Model {
		t.Fatal("per-session settings and shared settings must retain their respective models")
	}
}

func TestClaudeAliasSettingsPreserveExplicitModelRoutes(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com",
		Model: "provider/default", SubagentModel: "provider/default", SonnetModel: "provider/default", HaikuModel: "anthropic/claude-haiku-4-5",
		Env: "ANTHROPIC_MODEL=provider/env-main\nANTHROPIC_SMALL_FAST_MODEL=provider/default\nCLAUDE_CODE_WORKFLOW_SUBAGENT_MODEL=provider/workflow"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	base, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	path, _, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, home, base, nil, "provider/selected")
	if err != nil {
		t.Fatal(err)
	}
	env := readSettings(t, path)["env"].(map[string]any)
	for key, want := range map[string]string{
		"ANTHROPIC_MODEL": "provider/selected", "ANTHROPIC_DEFAULT_OPUS_MODEL": "provider/selected",
		"ANTHROPIC_DEFAULT_SONNET_MODEL": launcher.Model, "ANTHROPIC_DEFAULT_HAIKU_MODEL": launcher.HaikuModel,
		"ANTHROPIC_SMALL_FAST_MODEL": launcher.Model,
		"CLAUDE_CODE_SUBAGENT_MODEL": launcher.Model, workflowSubagentModelEnv: "provider/workflow",
	} {
		if got := env[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestManagedClaudeLaunchOverrideRepairsLegacyResume(t *testing.T) {
	launcher := proto.ManagedLauncher{Model: "provider/default", Env: "ANTHROPIC_MODEL=provider/env-main"}
	dir := t.TempDir()
	base, err := writeSettings(dir, "legacy.json", []byte(`{"model":"provider/selected","env":{`+
		`"ANTHROPIC_MODEL":"provider/selected","CLAUDE_CODE_SUBAGENT_MODEL":"provider/default",`+
		`"CLAUDE_CODE_WORKFLOW_SUBAGENT_MODEL":"provider/default","ANTHROPIC_DEFAULT_OPUS_MODEL":"provider/default",`+
		`"ANTHROPIC_DEFAULT_SONNET_MODEL":"provider/standard"}}`))
	if err != nil {
		t.Fatal(err)
	}
	args, env, err := managedClaudeLaunchOverride([]string{"--resume", "fixture", "--settings", base, "--model=provider/selected"}, managedEnv(launcher), launcher.Model, nil, dir)
	if err != nil {
		t.Fatal(err)
	}
	settingsEnv := readSettings(t, settingsArg(args))["env"].(map[string]any)
	for key, want := range map[string]string{
		"ANTHROPIC_MODEL": "provider/selected", "CLAUDE_CODE_SUBAGENT_MODEL": "inherit",
		workflowSubagentModelEnv: "inherit", "ANTHROPIC_DEFAULT_OPUS_MODEL": "provider/selected",
		"ANTHROPIC_DEFAULT_SONNET_MODEL": "provider/standard",
	} {
		if settingsEnv[key] != want || envValue(env, key) != want {
			t.Errorf("%s: settings = %q, child = %q, want %q", key, settingsEnv[key], envValue(env, key), want)
		}
	}
}

// A gateway start keeps every tier on a model the gateway serves, while its subagent routes inherit (#28427): Claude
// Code then runs a subagent or workflow agent() that names a model on that model, and one that names none on the
// session's current model. Only an explicit subagent_model is concrete, and never in the workflow route, which would
// replace the model an agent() call names. A restart on another model moves the tiers and keeps the subagent routes.
func TestClaudeAliasSettingsLeaveSubagentModelsToTheirCalls(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir, dir: dir}
	launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com", Model: "provider/default"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	base, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	launchEnv := managedEnv(launcher)
	defaults := managedClaudeModelDefaults(launcher, launchEnv)
	for _, tc := range []struct {
		name, subagent string
		aliases        proto.ModelAliases
	}{
		{name: "inherited", subagent: "inherit"},
		{name: "explicit subagent model", subagent: "provider/helper", aliases: proto.ModelAliases{"subagent_model": "provider/helper"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, dir, base, tc.aliases, "provider/selected")
			if err != nil {
				t.Fatal(err)
			}
			for _, model := range []string{"provider/selected", "provider/next"} {
				args, env, err := managedClaudeLaunchOverride([]string{"--resume", "fixture", "--settings", path, "--model=" + model}, launchEnv, launcher.Model, defaults, dir)
				if err != nil {
					t.Fatal(err)
				}
				settingsEnv := readSettings(t, settingsArg(args))["env"].(map[string]any)
				for key, want := range map[string]string{
					"ANTHROPIC_MODEL": model, "ANTHROPIC_DEFAULT_OPUS_MODEL": model, "ANTHROPIC_DEFAULT_SONNET_MODEL": model,
					"ANTHROPIC_DEFAULT_HAIKU_MODEL": model, "ANTHROPIC_DEFAULT_FABLE_MODEL": model, "ANTHROPIC_SMALL_FAST_MODEL": model,
					"CLAUDE_CODE_SUBAGENT_MODEL": tc.subagent, workflowSubagentModelEnv: "inherit",
				} {
					if settingsEnv[key] != want || envValue(env, key) != want {
						t.Errorf("--model %s: %s: settings = %q, child = %q, want %q", model, key, settingsEnv[key], envValue(env, key), want)
					}
				}
			}
		})
	}
}

// A start written before #28427 pinned its subagent routes to the start model and listed them as inherited; its
// restart writes them as inherit and keeps the tiers on the model it runs.
func TestManagedClaudeLaunchOverrideReleasesPinnedSubagentRoutes(t *testing.T) {
	dir := t.TempDir()
	launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com", Model: "provider/default"}
	routes := []string{"ANTHROPIC_DEFAULT_FABLE_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_OPUS_MODEL",
		"ANTHROPIC_DEFAULT_SONNET_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "CLAUDE_CODE_SUBAGENT_MODEL", workflowSubagentModelEnv}
	env := map[string]string{"ANTHROPIC_MODEL": "provider/selected", claudeInheritedModelRoutesEnv: strings.Join(routes, ","), "EXAMPLE_SETTING": "keep"}
	for _, key := range routes {
		env[key] = "provider/selected"
	}
	raw, err := json.Marshal(map[string]any{"model": "provider/selected", "env": env})
	if err != nil {
		t.Fatal(err)
	}
	old, err := writeSettings(dir, "model-aliases-old.json", raw)
	if err != nil {
		t.Fatal(err)
	}
	launchEnv := managedEnv(launcher)
	args, childEnv, err := managedClaudeLaunchOverride([]string{"--resume", "fixture", "--settings", old, "--model=provider/selected"},
		launchEnv, launcher.Model, managedClaudeModelDefaults(launcher, launchEnv), dir)
	if err != nil {
		t.Fatal(err)
	}
	settings := readSettings(t, settingsArg(args))
	settingsEnv := settings["env"].(map[string]any)
	if settingsArg(args) == old || settings["model"] != "provider/selected" || settingsEnv["EXAMPLE_SETTING"] != "keep" ||
		settingsEnv[claudeInheritedModelRoutesEnv] != env[claudeInheritedModelRoutesEnv] {
		t.Fatalf("the restart must write its own settings from the old file: %v", settings)
	}
	for _, key := range append(routes, "ANTHROPIC_MODEL") {
		want := "provider/selected"
		if key == "CLAUDE_CODE_SUBAGENT_MODEL" || key == workflowSubagentModelEnv {
			want = "inherit"
		}
		if settingsEnv[key] != want || envValue(childEnv, key) != want {
			t.Errorf("%s: settings = %q, child = %q, want %q", key, settingsEnv[key], envValue(childEnv, key), want)
		}
	}
}

func TestManagedClaudeLaunchOverrideWithEmptyDefault(t *testing.T) {
	dir := t.TempDir()
	base, err := writeSettings(dir, "base.json", []byte(`{"env":{"CLAUDE_CODE_SUBAGENT_MODEL":""}}`))
	if err != nil {
		t.Fatal(err)
	}
	launcher := proto.ManagedLauncher{}
	launchEnv := managedEnv(launcher)
	args, env, err := managedClaudeLaunchOverride([]string{"--settings", base, "-m", "provider/selected"}, launchEnv, "", managedClaudeModelDefaults(launcher, launchEnv), dir)
	if err != nil {
		t.Fatal(err)
	}
	settingsEnv := readSettings(t, settingsArg(args))["env"].(map[string]any)
	for key, want := range map[string]string{"ANTHROPIC_MODEL": "provider/selected", "CLAUDE_CODE_SUBAGENT_MODEL": "inherit"} {
		if settingsEnv[key] != want || envValue(env, key) != want {
			t.Errorf("%s: settings = %q, child = %q, want %q", key, settingsEnv[key], envValue(env, key), want)
		}
	}
}

func TestClaudeOverrideRebindsLegacySettingsWithLauncherDefaults(t *testing.T) {
	const selected = "provider/selected"
	const earlierOverride = "provider/earlier-override"
	for _, tc := range []struct {
		name, current, route, settingsModel, settingsEnvModel string
	}{
		{name: "dispatch fallback", current: "provider/default-model", route: "deepseek-chat", settingsModel: "deepseek-chat"},
		{name: "implicit dispatch fallback", route: "deepseek-chat"},
		{name: "empty default after override", route: "deepseek-chat", settingsModel: earlierOverride, settingsEnvModel: earlierOverride},
		{name: "native default after override", current: "claude-opus-4-5", route: "deepseek-chat", settingsModel: earlierOverride, settingsEnvModel: earlierOverride},
		{name: "older settings model", current: "provider/default-model", route: "provider/old-default", settingsModel: "provider/old-default[1m]", settingsEnvModel: "provider/old-main"},
		{name: "older settings environment", route: "provider/old-default", settingsEnvModel: "provider/old-default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			n := &Node{home: dir, dir: dir}
			launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com", Model: tc.current, SonnetModel: tc.route}
			n.setManaged([]proto.ManagedLauncher{launcher})
			legacy := map[string]any{
				"env": map[string]string{
					"ANTHROPIC_MODEL":                tc.settingsEnvModel,
					"ANTHROPIC_DEFAULT_OPUS_MODEL":   tc.route,
					"ANTHROPIC_DEFAULT_SONNET_MODEL": tc.route,
					"ANTHROPIC_DEFAULT_FABLE_MODEL":  tc.route,
					"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "provider/legacy-explicit",
					"ANTHROPIC_SMALL_FAST_MODEL":     tc.route,
					"CLAUDE_CODE_SUBAGENT_MODEL":     tc.route,
					workflowSubagentModelEnv:         tc.route,
				},
			}
			if tc.settingsModel != "" {
				legacy["model"] = tc.settingsModel
			}
			raw, err := json.Marshal(legacy)
			if err != nil {
				t.Fatal(err)
			}
			base, err := writeSettings(dir, "legacy.json", raw)
			if err != nil {
				t.Fatal(err)
			}
			aliasPath, _, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, dir, base, nil, selected)
			if err != nil {
				t.Fatal(err)
			}
			launchEnv := managedEnv(launcher)
			args, env, err := managedClaudeLaunchOverride([]string{"--resume", "fixture", "--settings", base, "--model=" + selected},
				launchEnv, launcher.Model, managedClaudeModelDefaults(launcher, launchEnv), dir)
			if err != nil {
				t.Fatal(err)
			}
			aliasSettings := readSettings(t, aliasPath)
			resumeSettings := readSettings(t, settingsArg(args))
			if aliasSettings["model"] != selected || tc.settingsModel != "" && resumeSettings["model"] != selected {
				t.Errorf("settings model: alias = %q, resume = %q, want %q", aliasSettings["model"], resumeSettings["model"], selected)
			}
			aliasEnv := aliasSettings["env"].(map[string]any)
			resumeEnv := resumeSettings["env"].(map[string]any)
			for key, want := range map[string]string{
				"ANTHROPIC_MODEL":                selected,
				"ANTHROPIC_DEFAULT_OPUS_MODEL":   selected,
				"ANTHROPIC_DEFAULT_SONNET_MODEL": tc.route,
				// The legacy file pinned Fable to its old default. Without provenance it is inferred to inherit.
				"ANTHROPIC_DEFAULT_FABLE_MODEL": selected,
				"ANTHROPIC_DEFAULT_HAIKU_MODEL": "provider/legacy-explicit",
				"ANTHROPIC_SMALL_FAST_MODEL":    selected,
				"CLAUDE_CODE_SUBAGENT_MODEL":    "inherit",
				workflowSubagentModelEnv:        "inherit",
			} {
				if aliasEnv[key] != want || resumeEnv[key] != want || envValue(env, key) != want {
					t.Errorf("%s: alias = %q, resume = %q, child = %q, want %q", key, aliasEnv[key], resumeEnv[key], envValue(env, key), want)
				}
			}
		})
	}
}

func TestManagedClaudeLaunchOverridePreservesNativeTierDefinitions(t *testing.T) {
	for _, baseURL := range []string{"", "https://api.anthropic.com"} {
		t.Run(baseURL, func(t *testing.T) {
			launcher := proto.ManagedLauncher{BaseURL: baseURL, Model: "claude-opus-4-5", SonnetModel: "claude-sonnet-4-5", HaikuModel: "haiku"}
			launchEnv := managedEnv(launcher)
			_, env, err := managedClaudeLaunchOverride([]string{"--model=sonnet"}, launchEnv, launcher.Model, managedClaudeModelDefaults(launcher, launchEnv), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{
				"ANTHROPIC_MODEL": launcher.SonnetModel, "ANTHROPIC_DEFAULT_OPUS_MODEL": launcher.Model,
				"ANTHROPIC_DEFAULT_SONNET_MODEL": launcher.SonnetModel, "ANTHROPIC_DEFAULT_HAIKU_MODEL": "haiku",
				"CLAUDE_CODE_SUBAGENT_MODEL": "inherit",
			} {
				if got := envValue(env, key); got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
		})
	}
}

func TestManagedClaudeLaunchOverrideReusesPrivateSettings(t *testing.T) {
	launchEnv := managedEnv(proto.ManagedLauncher{Model: "provider/default"})
	dir := t.TempDir()
	base, err := writeSettings(dir, "base.json", []byte(`{"env":{"ANTHROPIC_MODEL":"provider/default","EXAMPLE_AUTH":"fixture-value"}}`))
	if err != nil {
		t.Fatal(err)
	}
	paths := make(chan string, 4)
	t.Run("concurrent launches", func(t *testing.T) {
		for _, model := range []string{"provider/one", "provider/one", "provider/two", "provider/two"} {
			t.Run(model, func(t *testing.T) {
				t.Parallel()
				args, _, err := managedClaudeLaunchOverride([]string{"--settings", base, "--model=" + model}, launchEnv, "", nil, dir)
				if err != nil {
					t.Fatal(err)
				}
				path := settingsArg(args)
				paths <- path
				assertModelSettingsHMAC(t, dir, "model-override", path)
				info, err := os.Stat(path)
				if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
					t.Fatalf("override settings must be private: %v", err)
				}
				env := readSettings(t, path)["env"].(map[string]any)
				if env["ANTHROPIC_MODEL"] != model || env["EXAMPLE_AUTH"] != "fixture-value" {
					t.Error("concurrent override changed the model or unrelated settings")
				}
			})
		}
	})
	close(paths)
	counts := map[string]int{}
	for path := range paths {
		counts[path]++
	}
	args, _, err := managedClaudeLaunchOverride([]string{"--settings", base, "--model=provider/one"}, launchEnv, "", nil, dir)
	if err != nil || counts[settingsArg(args)] != 2 {
		t.Fatalf("a later launch must reuse the same settings path: %v", err)
	}
	files, err := os.ReadDir(filepath.Dir(base))
	if err != nil || len(counts) != 2 || len(files) != 3 {
		t.Fatalf("want two reusable overrides and the base file, got %d paths and %d files: %v", len(counts), len(files), err)
	}
	for path, count := range counts {
		if path == base || count != 2 {
			t.Error("each distinct model must reuse its own settings path")
		}
	}
}

func TestManagedClaudeLauncherArgsModelPrecedence(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir, dir: dir}
	launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com",
		Model: "provider/default", SubagentModel: "provider/default", SonnetModel: "provider/default",
		Env: "ANTHROPIC_MODEL=provider/env-main\nANTHROPIC_DEFAULT_HAIKU_MODEL=provider/default"}
	base, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	launcher.Args = []string{"--settings", base, "--model=provider/from-launcher"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	alwaysFable, _, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, dir, base, proto.ModelAliases{"fable_model": launcher.Model}, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, model, fable string
		args               []string
	}{
		{name: "launcher argument", model: "provider/from-launcher", fable: "provider/from-launcher"},
		{name: "caller argument", model: "provider/from-caller", fable: "provider/from-caller", args: []string{"-m", "provider/from-caller"}},
		{name: "caller settings with an explicit alias", model: "provider/from-launcher", fable: launcher.Model, args: []string{"--settings=" + alwaysFable}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(n.launcherEnv(launcher.Name))
			if err != nil {
				t.Fatal(err)
			}
			var resp launcherEnvResponse
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatal(err)
			}
			argv, err := resp.claudeArgs(tc.args, dir, func(msg string) { t.Fatal(msg) })
			if err != nil {
				t.Fatal(err)
			}
			if modelArg(argv) != tc.model || tc.model != "provider/from-launcher" && slices.Contains(argv, "--model=provider/from-launcher") {
				t.Fatal("the effective model flag must come from the caller when it sets one")
			}
			env := readSettings(t, settingsArg(argv))["env"].(map[string]any)
			for key, want := range map[string]string{
				"ANTHROPIC_MODEL": tc.model, "ANTHROPIC_DEFAULT_OPUS_MODEL": tc.model,
				"ANTHROPIC_DEFAULT_FABLE_MODEL": tc.fable, "ANTHROPIC_DEFAULT_HAIKU_MODEL": launcher.Model,
				"ANTHROPIC_DEFAULT_SONNET_MODEL": launcher.Model, "CLAUDE_CODE_SUBAGENT_MODEL": launcher.Model,
			} {
				if env[key] != want || envValue(resp.Env, key) != want {
					t.Errorf("%s: settings = %q, child = %q, want %q", key, env[key], envValue(resp.Env, key), want)
				}
			}
		})
	}
}

func TestManagedClaudeLaunchOverrideRebindsDispatchFallbackModel(t *testing.T) {
	dir := t.TempDir()
	n := &Node{home: dir, dir: dir}
	launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	base, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	path, _, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, dir, base, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	launchEnv := managedEnv(launcher)
	args, env, err := managedClaudeLaunchOverride([]string{"--settings", path, "--model=provider/selected"}, launchEnv,
		launcher.Model, managedClaudeModelDefaults(launcher, launchEnv), dir)
	if err != nil {
		t.Fatal(err)
	}
	settingsEnv := readSettings(t, settingsArg(args))["env"].(map[string]any)
	for key, want := range map[string]string{"ANTHROPIC_MODEL": "provider/selected", "CLAUDE_CODE_SUBAGENT_MODEL": "inherit", workflowSubagentModelEnv: "inherit"} {
		if settingsEnv[key] != want || envValue(env, key) != want {
			t.Errorf("%s: settings = %q, child = %q, want %q", key, settingsEnv[key], envValue(env, key), want)
		}
	}
}

func TestManagedClaudeLaunchUsesOverrideInSettingsAndChildEnvironment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX Claude executable")
	}
	home := launchKeyHome(t)
	n := &Node{home: home, dir: filepath.Dir(nodeclient.SocketPath()), bin: os.Args[0]}
	launcher := proto.ManagedLauncher{Name: "test-launcher", BaseURL: "https://gateway.example.com",
		Model: "provider/default-model", APIKey: "fixture-auth", Auth: "bearer", TimeoutMS: 65000,
		Env: "EXAMPLE_SETTING=preserve-me"}
	shared, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	withArgs := launcher
	withArgs.Name = "test-launcher-with-args"
	withArgs.Args = []string{"--settings", shared, "--model=provider/launcher-arg"}
	n.setManaged([]proto.ManagedLauncher{launcher, withArgs})
	claude := filepath.Join(home, "bin", "claude")
	writeExecutable(t, claude, `#!/bin/sh
test "$ANTHROPIC_AUTH_TOKEN" = fixture-auth || exit 1
test "$ANTHROPIC_BASE_URL" = https://gateway.example.com || exit 2
test "$API_TIMEOUT_MS" = 65000 && test "$EXAMPLE_SETTING" = preserve-me || exit 3
printf '%s\n' "$ANTHROPIC_MODEL" "$CLAUDE_CODE_SUBAGENT_MODEL"
while [ "$#" -gt 0 ]; do
  case "$1" in
    --settings) shift; settings=$1 ;;
    --settings=*) settings=${1#--settings=} ;;
  esac
  shift
done
printf '%s\n' "$settings"
`)
	t.Setenv("PATH", filepath.Dir(claude))
	t.Setenv("NODE_TEST_LAUNCH", "1")
	t.Setenv("ANTHROPIC_MODEL", "inherited-model")
	t.Setenv("CLAUDE_CODE_SUBAGENT_MODEL", "inherited-subagent")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := n.listenOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		launcher string
		args     []string
		want     string
	}{
		{launcher.Name, []string{"--settings", shared}, launcher.Model},
		{launcher.Name, []string{"--settings", shared, "--model", "provider/override"}, "provider/override"},
		{withArgs.Name, nil, "provider/launcher-arg"},
		{withArgs.Name, []string{"-m", "provider/override"}, "provider/override"},
	} {
		args := append([]string{"launch", tc.launcher}, tc.args...)
		want, wantSubagent := tc.want, "inherit"
		if want == launcher.Model {
			wantSubagent = launcher.Model // the shared settings, which no start rewrote
		}
		out, err := exec.CommandContext(ctx, n.bin, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("managed launch failed: %v\n%s", err, out)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) != 3 {
			t.Fatalf("unexpected child output: %q", out)
		}
		if lines[0] != want || lines[1] != wantSubagent {
			t.Errorf("child models = %q, want %q and %q", lines[:2], want, wantSubagent)
		}
		if (lines[2] == shared) != (want == launcher.Model) {
			t.Error("only an override should need its own settings file")
		}
		env := readSettings(t, lines[2])["env"].(map[string]any)
		if env["ANTHROPIC_MODEL"] != want || env["CLAUDE_CODE_SUBAGENT_MODEL"] != wantSubagent {
			t.Errorf("settings models do not match %q and %q", want, wantSubagent)
		}
		if env["ANTHROPIC_AUTH_TOKEN"] != launcher.APIKey || env["ANTHROPIC_BASE_URL"] != launcher.BaseURL ||
			env["API_TIMEOUT_MS"] != "65000" || env["EXAMPLE_SETTING"] != "preserve-me" {
			t.Error("settings lost launcher's connection settings or custom environment")
		}
	}
}

// A managed gateway launcher that serves Claude IDs (its own Model is one): the tier's explicit Claude model is the
// one the start runs, and a start that names none runs the launcher's own default, never an invented dispatch model. The hub marks a
// tier's model explicit (assistant applyStartTier) so control.go hands it through as requested.
func TestClaudeGatewayKeepsExplicitClaudeModel(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home, dir: filepath.Join(home, ".persona")}
	launcher := proto.ManagedLauncher{Name: "claude-gateway", BaseURL: "https://gateway.example.com", Model: "claude-opus-5-5"}
	n.setManaged([]proto.ManagedLauncher{launcher})
	shared, err := n.mergeManagedSettings(launcher.Name, launcher, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, requested, want string }{
		{"explicit tier model", "claude-opus-5-5", "claude-opus-5-5"},
		{"no model", "", "claude-opus-5-5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, selected, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, home, shared, nil, tc.requested)
			if err != nil {
				t.Fatal(err)
			}
			env := readSettings(t, path)["env"].(map[string]any)
			if selected != tc.want || env["ANTHROPIC_MODEL"] != tc.want {
				t.Fatalf("selected %q, ANTHROPIC_MODEL %v, want %q", selected, env["ANTHROPIC_MODEL"], tc.want)
			}
		})
	}
}

// A preset start that reaches the node without explicit_model (an older hub, or a start path that does not mark it)
// on a gateway launcher whose own default is a Claude ID: the per-start settings run the preset's model, never the
// non-Claude dispatch fallback the gateway does not serve. A gateway with a non-Claude default still drops a
// defaulted Claude ID for its own dispatch model.
func TestClaudeGatewayTierStartKeepsPresetModel(t *testing.T) {
	aliases := proto.ModelAliases{"opus_model": "claude-opus-5-5[1m]", "sonnet_model": "claude-sonnet-5-5[1m]"}
	for _, tc := range []struct {
		name, launcherModel, want string
		execution                 modelExecution
	}{
		{"fast tier", "claude-opus-5-5[1m]", "claude-sonnet-5-5[1m]", modelExecution{Model: "claude-sonnet-5-5[1m]"}},
		{"dev tier", "claude-opus-5-5[1m]", "claude-opus-5-5[1m]", modelExecution{Model: "claude-opus-5-5[1m]"}},
		{"explicit model", "claude-opus-5-5[1m]", "claude-sonnet-5-5", modelExecution{Model: "claude-sonnet-5-5", ExplicitModel: "claude-sonnet-5-5"}},
		{"non-Claude gateway default", "provider/default-model", "provider/default-model", modelExecution{Model: "claude-sonnet-5-5[1m]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			launcher := proto.ManagedLauncher{Name: "gateway", BaseURL: "https://gateway.example.com", Model: tc.launcherModel}
			n.setManaged([]proto.ManagedLauncher{launcher})
			shared, err := n.mergeManagedSettings(launcher.Name, launcher, "")
			if err != nil {
				t.Fatal(err)
			}
			managed, managedHere := n.managedLauncher(launcher.Name)
			requested := claudeAliasRequest(tc.execution, managed, managedHere)
			path, selected, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, home, shared, aliases, requested)
			if err != nil {
				t.Fatal(err)
			}
			settings := readSettings(t, path)
			env := settings["env"].(map[string]any)
			if selected != tc.want || settings["model"] != tc.want || env["ANTHROPIC_MODEL"] != tc.want {
				t.Fatalf("selected %q, model %v, ANTHROPIC_MODEL %v, want %q", selected, settings["model"], env["ANTHROPIC_MODEL"], tc.want)
			}
			if tc.launcherModel != "provider/default-model" && (selected == "deepseek-chat" || env["ANTHROPIC_MODEL"] == "deepseek-chat") {
				t.Fatal("a Claude gateway start fell back to the non-Claude dispatch model")
			}
		})
	}
}

// An Agent dispatched without a tier or a model on a gateway launcher whose default is a tier alias (AG: opus, its
// Opus tier a Claude ID) starts on that Claude model: the alias is resolved before deciding the gateway serves Claude
// IDs, and no made-up non-Claude model (deepseek-chat) is ever passed as --model.
func TestUnnamedModelGatewayDispatchRunsClaudeModel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		execution modelExecution
	}{
		{"agent.new default without explicit_model", modelExecution{Model: "claude-opus-5-5"}},
		{"no model at all", modelExecution{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			n := &Node{home: home, dir: filepath.Join(home, ".persona")}
			launcher := proto.ManagedLauncher{Name: "ag", BaseURL: "https://gateway.example.com", Model: "opus", OpusModel: "claude-opus-5-5"}
			n.setManaged([]proto.ManagedLauncher{launcher})
			managed, managedHere := n.managedLauncher(launcher.Name)
			if !servesClaudeIDs(managed) {
				t.Fatal("a launcher whose tier alias resolves to a Claude ID should serve Claude IDs")
			}
			shared, err := n.mergeManagedSettings(launcher.Name, launcher, "")
			if err != nil {
				t.Fatal(err)
			}
			requested := claudeAliasRequest(tc.execution, managed, managedHere)
			path, selected, err := n.claudeModelAliasSettings(t.Context(), launcher.Name, home, shared, nil, requested)
			if err != nil {
				t.Fatal(err)
			}
			env := readSettings(t, path)["env"].(map[string]any)
			if selected != "claude-opus-5-5" || env["ANTHROPIC_MODEL"] != "claude-opus-5-5" {
				t.Fatalf("selected %q, ANTHROPIC_MODEL %v, want claude-opus-5-5", selected, env["ANTHROPIC_MODEL"])
			}
			for key, value := range env {
				if value == "deepseek-chat" {
					t.Fatalf("%s = deepseek-chat: dispatch invented a model", key)
				}
			}
		})
	}
}

// With no model anywhere (no settings, no launcher default), dispatch names none rather than inventing one.
func TestNonClaudeDispatchModelInventsNone(t *testing.T) {
	if got := nonClaudeDispatchModel("", "opus"); got != "" {
		t.Fatalf("got %q, want no model", got)
	}
	if got := nonClaudeDispatchModel("claude-opus-5-5", "provider/model"); got != "provider/model" {
		t.Fatalf("got %q, want the non-Claude model", got)
	}
	if got := nonClaudeDispatchModel("opus", "claude-sonnet-5-5"); got != "claude-sonnet-5-5" {
		t.Fatalf("got %q, want the Claude ID kept", got)
	}
}
