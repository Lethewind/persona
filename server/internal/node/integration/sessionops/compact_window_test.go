package sessionops_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const (
	autoWindow = "CLAUDE_CODE_AUTO_COMPACT_WINDOW"
	maxWindow  = "CLAUDE_CODE_MAX_CONTEXT_TOKENS"
)

// settings is the settings Persona wrote for the process, beside those its launcher gives it.
func (l launched) settings(t *testing.T) map[string]any {
	t.Helper()
	path := l.settingsFile()
	if path == "" {
		t.Fatalf("started without settings of Persona's: %q", l.Args)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (l launched) settingsFile() string {
	for i, arg := range l.Args {
		if arg == "--settings" && i+1 < len(l.Args) && filepath.Base(filepath.Dir(l.Args[i+1])) == "launcher-settings" {
			return l.Args[i+1]
		}
	}
	return ""
}

// declares is what the settings say of name, unknownIn when they say nothing.
func (l launched) declares(t *testing.T, name string) string {
	t.Helper()
	env, _ := l.settings(t)["env"].(map[string]any)
	if v, ok := env[name].(string); ok {
		return v
	}
	return unknownIn
}

// ownLauncher puts a launcher of the user's on this computer: a script, or a function of their shell.
func ownLauncher(t *testing.T, name, body string) {
	t.Helper()
	home := os.Getenv("HOME")
	if strings.HasPrefix(body, "#!") {
		fakeexe.WriteMode(t, filepath.Join(home, ".local", "bin", name), body, 0o700)
		return
	}
	for _, rc := range []string{".bashrc", ".zshrc"} { // which shell runs launchers depends on the computer
		if err := os.WriteFile(filepath.Join(home, rc), []byte("function "+name+" { "+body+" }\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// unsetWindows has the node start with none of these said in its own environment.
func unsetWindows(t *testing.T) {
	t.Helper()
	for _, name := range []string{autoWindow, maxWindow, "ENABLE_TOOL_SEARCH", "ANTHROPIC_BASE_URL"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
}

// What Claude Code is told of its window. A launcher's own words reach it as they are; Persona adds nothing for an
// ordinary conversation, and nothing at all when the launcher says less than the manager's window. The window of a main
// or a leader's conversation is written over what a launcher says. A provider of the manager's says its own.
func TestCompactWindowClaudeIsTold(t *testing.T) {
	quietSkills(t)
	const gateway = "https://gw.example.com"
	own := map[string]string{
		"nothing":      "#!/bin/sh\nexport ANTHROPIC_BASE_URL=" + gateway + "\nexec claude \"$@\"\n",
		"1M":           "#!/bin/sh\nexport " + autoWindow + "=1000000 " + maxWindow + "=1000000\nexec claude \"$@\"\n",
		"200K":         "#!/bin/sh\nexport " + autoWindow + "=200000 " + maxWindow + "=1000000\nexec claude \"$@\"\n",
		"settings 1M":  "#!/bin/sh\nexec claude --settings '{\"env\":{\"" + autoWindow + "\":\"1000000\",\"" + maxWindow + "\":\"1000000\"}}' \"$@\"\n",
		"settings 200": "#!/bin/sh\nexec claude --settings '{\"env\":{\"" + autoWindow + "\":\"200000\",\"" + maxWindow + "\":\"1000000\"}}' \"$@\"\n",
		"function":     "export " + maxWindow + "=1000000 " + autoWindow + "=200000; command claude \"$@\";",
		"function 200": "export " + maxWindow + "=200000; command claude \"$@\";",
		"function 128": "export " + maxWindow + "=128000 " + autoWindow + "=128000; command claude \"$@\";",
		"function 1M":  "export " + autoWindow + "=1000000; command claude \"$@\";",
		"gateway":      "( export ANTHROPIC_BASE_URL=http://127.0.0.1:9; command claude --model opus \"$@\" )",
	}
	held := func(main bool) map[string]any { return map[string]any{"is_main": main, "main_compact_window": 400_000} }
	for i, c := range []struct {
		name, launcher string
		more           map[string]any
		auto, max      string // what the process has in its environment
		toldAuto       string // what Persona's settings say
		toolSearch     string // "" is not looked at
	}{
		{"a leader's, nothing declared", "nothing", held(false), "400000", unknownIn, "400000", ""},
		{"the main one, nothing declared", "nothing", held(true), "400000", unknownIn, "400000", ""},
		{"a leader's, 1M declared", "1M", held(false), "1000000", "1000000", "400000", ""},
		{"the main one, 1M declared", "1M", held(true), "1000000", "1000000", "400000", ""},
		{"a leader's, 200K declared", "200K", held(false), "200000", "1000000", unknownIn, ""},
		{"a leader's, 1M in the settings", "settings 1M", held(false), "400000", unknownIn, "400000", ""},
		{"a leader's, 200K in the settings", "settings 200", held(false), unknownIn, unknownIn, "200000", ""},
		{"an ordinary one, nothing declared", "nothing", nil, unknownIn, unknownIn, unknownIn, ""},
		{"an ordinary one, 1M declared", "1M", nil, "1000000", "1000000", unknownIn, ""},
		{"a leader's, plain claude", "", held(false), "400000", unknownIn, "400000", ""},
		{"a function that declares both", "function", nil, "200000", "1000000", unknownIn, "true"},
		{"a function that declares both, the main one", "function", map[string]any{"is_main": true}, "200000", "1000000", unknownIn, "true"},
		{"a function for a 200K model", "function 200", nil, unknownIn, "200000", unknownIn, "true"},
		{"a function for a small model", "function 128", nil, "128000", "128000", unknownIn, "true"},
		{"a function that declares 1M", "function 1M", nil, "1000000", unknownIn, unknownIn, "true"},
		{"a gateway's function", "gateway", nil, unknownIn, unknownIn, unknownIn, "false"},
	} {
		t.Run(c.name, func(t *testing.T) {
			unsetWindows(t)
			n := startNode(t, nil)
			n.configure()
			talk := n.talk("claude", startAssistantDir())
			if c.launcher != "" {
				talk.launcher = fmt.Sprintf("testlauncher%d", i) // the node keeps what it read of a launcher by its name
				ownLauncher(t, talk.launcher, own[c.launcher])
			}
			run := talk.says("hello", c.more)
			if auto, limit := run.env(autoWindow), run.env(maxWindow); auto != c.auto || limit != c.max {
				t.Errorf("it runs with %s and %s, want %s and %s", auto, limit, c.auto, c.max)
			}
			if got := run.declares(t, autoWindow); got != c.toldAuto {
				t.Errorf("the settings say %s, want %s", got, c.toldAuto)
			}
			if got := run.env("ENABLE_TOOL_SEARCH"); c.toolSearch != "" && got != c.toolSearch {
				t.Errorf("ENABLE_TOOL_SEARCH = %s, want %s", got, c.toolSearch)
			}
			main, _ := c.more["is_main"].(bool)
			if got, _ := n.stored(talk.id)["is_main"].(bool); got != main {
				t.Errorf("is_main = %v", got)
			}
		})
	}
	t.Run("a provider of the manager's", func(t *testing.T) {
		unsetWindows(t)
		n := startNode(t, nil)
		n.configure()
		claude := n.managedClaude(proto.ManagedLauncher{Name: "gw", Model: "big", CompactWindow: 200_000, Models: []proto.ProviderModel{{ID: "big", ContextWindow: 1_000_000}}},
			proto.ManagedLauncher{Name: "bare", Model: "m"})
		for launcher, want := range map[string][2]string{"gw": {"200000", "1000000"}, "bare": {unknownIn, unknownIn}} {
			before := len(claude.all())
			got := n.call("assistant.send", map[string]any{"launcher": launcher, "cwd": startAssistantDir(), "text": "hello", "is_main": true})
			if got.result == "" {
				t.Fatalf("%s: %+v", launcher, got)
			}
			n.until("its process", func() bool { return len(claude.all()) == before+1 })
			if run := claude.last(); run.env(autoWindow) != want[0] || run.env(maxWindow) != want[1] {
				t.Fatalf("%s: it runs with %s and %s, want %s", launcher, run.env(autoWindow), run.env(maxWindow), want)
			}
		}
	})
}

// Codex is told a limit by the manager's provider alone. What the user's launcher or the manager's window says is not
// passed on.
func TestCompactWindowCodexIsTold(t *testing.T) {
	quietSkills(t)
	for _, c := range []struct {
		name, launcher, function string
		managed                  *proto.ManagedLauncher
		more                     map[string]any
		limit                    any
	}{
		{"nothing declared", "codex", "", nil, nil, nil},
		{"a leader's", "codex", "", nil, map[string]any{"main_compact_window": 400_000}, nil},
		{"a function", "testcodex1", "command codex \"$@\";", nil, map[string]any{"main_compact_window": 400_000}, nil},
		{"a function with a limit", "testcodex2", "command codex -c model_auto_compact_token_limit=123456 \"$@\";", nil, nil, nil},
		{"a provider's", "codexgw", "", &proto.ManagedLauncher{Name: "codexgw", Agent: "codex", CompactWindow: 300_000}, nil, 300_000.0},
		{"a provider's, the main one", "codexgw", "", &proto.ManagedLauncher{Name: "codexgw", Agent: "codex", CompactWindow: 300_000}, map[string]any{"is_main": true}, 300_000.0},
		{"a provider that declares nothing", "codexbare", "", &proto.ManagedLauncher{Name: "codexbare", Agent: "codex"}, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			unsetWindows(t)
			n := startNode(t, nil)
			n.configure()
			codex := n.installCodex()
			if c.function != "" {
				ownLauncher(t, c.launcher, c.function)
			}
			if c.managed != nil {
				t.Setenv(managedRuns, "codex")
				n.must("launchers.managed", map[string]any{"launchers": []proto.ManagedLauncher{*c.managed}})
			}
			more := map[string]any{"launcher": c.launcher}
			maps.Copy(more, c.more)
			n.startCodex(codex, more)
			var thread struct {
				Config map[string]any `json:"config"`
			}
			if err := json.Unmarshal([]byte(codex.got("thread/start")[0]), &thread); err != nil {
				t.Fatal(err)
			}
			if got := thread.Config["model_auto_compact_token_limit"]; got != c.limit {
				t.Fatalf("the thread's limit is %v, want %v", got, c.limit)
			}
		})
	}
}

// The window the manager holds a conversation to is part of what its process was started with: the same one keeps it,
// none starts another. A process kept ready with the window runs the main conversation.
func TestCompactWindowOfTheProcess(t *testing.T) {
	quietSkills(t)
	unsetWindows(t)
	n := startNode(t, nil)
	n.configure()
	c := n.talk("claude", n.prepares(".persona/assistant", []string{}))
	c.launcher = "customcc"
	ownLauncher(t, c.launcher, "#!/bin/sh\nexport ANTHROPIC_BASE_URL=https://gw.example.com\nexec claude \"$@\"\n")
	model := map[string]any{"model": "claude-opus-5-5[1m]", "model_fingerprint": "fp"}
	held := map[string]any{"main_compact_window": 400_000}
	maps.Copy(held, model)
	stored := func() float64 {
		window, _ := n.stored(c.id)["main_compact_window"].(float64)
		return window
	}
	first := c.says("hello", held)
	if main, _ := n.stored(c.id)["is_main"].(bool); main || stored() != 400_000 {
		t.Fatalf("main %v, window %v", main, stored())
	}
	if c.says("the same window", held) != first {
		t.Fatal("the same window started another process")
	}
	next := c.says("none", model)
	if next == first || next.env(autoWindow) != unknownIn || stored() != 0 {
		t.Fatalf("without the window: another process %v, %s, stored %v", next != first, next.env(autoWindow), stored())
	}

	main := mainAsks(map[string]any{"main_compact_window": 400_000})
	other := *c
	other.id = ""
	spare := other.warms(main)
	if spare.env(autoWindow) != "400000" {
		t.Fatalf("the process kept ready runs with %s", spare.env(autoWindow))
	}
	if other.says("the main one", main) != spare {
		t.Fatal("the main conversation did not take the process kept ready")
	}
}

// Persona's settings for a start say what its own say, what the launcher's say, and switch the user's development
// plugins and skills off. A launcher whose settings are gone by then, as those it writes for each start are, is started
// on Persona's; Claude Code is still given the launcher's own file. Settings that do not read stop the start.
func TestCompactWindowSettings(t *testing.T) {
	quietSkills(t)
	unsetWindows(t)
	n := startNode(t, nil)
	n.configure()
	home := os.Getenv("HOME")
	c := n.talk("claude", startAssistantDir())
	c.launcher = "testsettings"
	own := filepath.Join(home, "own.json")
	writes(t, own, []byte(`{"env":{"LAUNCHER":"yes"},"permissions":{"allow":["Read"]}}`))
	ownLauncher(t, c.launcher, "#!/bin/sh\nexec claude --settings \""+own+"\" \"$@\"\n")
	run := c.says("hello", map[string]any{"is_main": true})
	settings := run.settings(t)
	if run.declares(t, "LAUNCHER") != "yes" || run.declares(t, "CLAUDE_CODE_DISABLE_BUNDLED_SKILLS") != "1" || settings["permissions"] == nil {
		t.Fatalf("settings %v", settings)
	}
	plugins, _ := settings["enabledPlugins"].(map[string]any)
	for _, name := range []string{"feature-dev@claude-plugins-official", "frontend-design@claude-plugins-official", "mattpocock-skills@claude-plugins-official", "gopls-lsp@claude-plugins-official", "context7@claude-plugins-official", "claude-hud@claude-hud"} {
		if plugins[name] != false {
			t.Errorf("the plugin %s is not switched off: %v", name, plugins)
		}
	}
	skills, _ := settings["skillOverrides"].(map[string]any)
	for _, name := range []string{"design", "doctor", "plugin-authoring", "ui-ux-pro-max"} {
		if skills[name] != "off" {
			t.Errorf("the skill %s is not switched off: %v", name, skills)
		}
	}
	if info, err := os.Stat(run.settingsFile()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the settings file: %v (%v)", info, err)
	}

	before := len(c.cli.all())
	c.id, c.launcher = "", "testbroken"
	broken := filepath.Join(home, "broken.json")
	writes(t, broken, []byte("not json"))
	ownLauncher(t, c.launcher, "#!/bin/sh\nexec claude --settings \""+broken+"\" \"$@\"\n")
	if got := c.sends("hello", nil); got.result != "" || len(c.cli.all()) != before {
		t.Fatalf("settings that do not read were ignored: %+v", got)
	}

	c.launcher = "testtemp"
	ownLauncher(t, c.launcher, `local f; f=$(mktemp "$HOME/launcher-XXXXXX"); printf '%s' '{"env":{"LAUNCHER":"yes"}}' > "$f"; ( trap 'rm -f -- "$f"' EXIT; command claude "$@" --settings "$f" );`)
	run = c.says("hello", map[string]any{"is_main": true})
	if last := run.Args[len(run.Args)-1]; !strings.HasPrefix(filepath.Base(last), "launcher-") {
		t.Fatalf("Claude Code was not given the launcher's own file last: %q", run.Args)
	}
	if run.declares(t, "CLAUDE_CODE_DISABLE_BUNDLED_SKILLS") != "1" {
		t.Fatalf("settings %v", run.settings(t))
	}
}
