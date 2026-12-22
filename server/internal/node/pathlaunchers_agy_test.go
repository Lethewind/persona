package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestAgyPathLaunchers(t *testing.T) {
	skipPOSIXOnWindows(t, "agy wrapper scripts on PATH (#! and the executable bit)")
	bin := t.TempDir()
	a := filepath.Join(bin, "agy-a")
	b := filepath.Join(bin, "agy-b")
	writeScript(t, a, `#!/bin/sh
AGY_ACCOUNT=a exec "$HOME/.local/bin/agy" --dangerously-skip-permissions "$@"
`, 0o755)
	writeScript(t, b, `#!/bin/sh
export AGY_ACCOUNT=b ANTHROPIC_BASE_URL=https://example.com ANTHROPIC_MODEL=claude-model CLAUDE_CONFIG_DIR=/tmp/claude-profile
exec /usr/bin/env /usr/local/bin/agy --model example-high --mode=auto --effort low \
  --settings '{"modelProvider":"example"}' "$@";
`, 0o755)
	writeScript(t, filepath.Join(bin, "agy-c"), `#!/bin/sh
export ANTHROPIC_MODEL=claude-model
export AGY_ACCOUNT=c; exec agy "$@"
`, 0o755)
	for _, tc := range []struct{ name, body string }{
		{"acp", `exec agy acp "$@"`},
		{"models", `exec agy models "$@"`},
		{"print", `exec agy -p 'prompt' "$@"`},
		{"prompt", `exec agy --dangerously-skip-permissions 'prompt' "$@"`},
		{"missing-value", `exec agy --model "$@"`},
		{"end-of-options", `exec agy -- "$@"`},
		{"missing-forward", `export AGY_ACCOUNT=b; exec agy`},
		{"literal-forward", `exec agy '$@'`},
		{"pipeline-in", "printf test |\n agy \"$@\""},
		{"pipeline-out", `agy "$@" | cat`},
		{"pipeline-next-line", "agy \"$@\" |\n cat"},
		{"not-final", "agy \"$@\"\nprintf done"},
	} {
		writeScript(t, filepath.Join(bin, tc.name), "#!/bin/sh\n"+tc.body+"\n", 0o755)
	}
	scan := scanPath(bin, nil)
	if got := launcherNames(scan.list); !slices.Equal(got, []string{"agy-a:path", "agy-b:path", "agy-c:path"}) {
		t.Fatalf("PATH launchers = %v", got)
	}
	for _, l := range scan.list {
		if l.Agent != agyAgent || !l.RunHere || l.RuntimeFallback || l.BaseURL != "" || l.ConfigDir != "" {
			t.Errorf("Antigravity launcher = %+v", l)
		}
	}
	if scan.list[0].Model != "" || scan.list[1].Model != "example-high" || scan.list[2].Model != "" {
		t.Errorf("PATH models = %q, %q, %q", scan.list[0].Model, scan.list[1].Model, scan.list[2].Model)
	}
	if len(scan.settings) != 0 || scan.files["agy-a"] != a || scan.files["agy-b"] != b {
		t.Errorf("settings = %v, scripts = %v", scan.settings, scan.files)
	}
	p, err := scriptProbe(a, []string{"--model", "selected"})
	if err != nil || p.Agent != agyAgent || p.Env["AGY_ACCOUNT"] != "a" ||
		!slices.Equal(p.Args, []string{"--dangerously-skip-permissions", "--model", "selected"}) {
		t.Fatalf("script probe = %+v, %v", p, err)
	}
}

func TestAgyAliasLaunchers(t *testing.T) {
	const defs = `
_claude_launchers() { printf '%-26s%-40s%s\n' taken https://example.com helper-model; }
alias agy-a='AGY_ACCOUNT=a agy --dangerously-skip-permissions'
alias agy-b='export AGY_ACCOUNT=b; command "$HOME/.local/bin/agy" --model=example-b --settings "{}"'
alias agy-c='noglob exec env AGY_ACCOUNT=c /usr/local/bin/agy --mode auto --model "example c"'
alias agy-d='export AGY_ACCOUNT=d; exec /usr/bin/env /usr/local/bin/agy'
alias agy='agy --model local-override'
alias taken='agy --model other'
alias codex-alt='codex --model codex-model'
alias agy-acp='agy acp'
alias agy-models='agy models'
alias agy-print='agy -p "prompt"'
alias agy-pipe='agy | cat'
alias agy-trailing='agy; echo something'
alias agy-prefix='export AGY_ACCOUNT=a && agy'
`
	for shell, run := range map[string]func(*testing.T, string, string) string{"bash": asBash, "zsh": asNode} {
		t.Run(shell, func(t *testing.T) {
			list, codex, settings, _ := mergeLaunchers(run(t, defs, launcherScript))
			rows := byName(list)
			for name, model := range map[string]string{"agy-a": "", "agy-b": "example-b", "agy-c": "example c", "agy-d": ""} {
				l := rows[name]
				if l.Agent != agyAgent || !l.RunHere || l.Source != "zshrc" || l.RuntimeFallback || l.Model != model {
					t.Errorf("%s = %+v, want agy alias with model %q", name, l, model)
				}
			}
			for _, name := range []string{"agy-acp", "agy-models", "agy-print", "agy-pipe", "agy-trailing", "agy-prefix"} {
				if _, ok := rows[name]; ok {
					t.Errorf("non-launcher %q was listed", name)
				}
			}
			if rows["agy"].Model != "" || rows["taken"].Model != "helper-model" || rows["taken"].Agent != "" ||
				rows["codex-alt"].Agent != "codex" || !slices.Equal(codex["codex-alt"], []string{"codex", "--model", "codex-model"}) ||
				len(settings) != 0 {
				t.Fatalf("merged launchers = %+v, codex = %v, settings = %v", list, codex, settings)
			}
			if len(rows) != len(list) {
				t.Fatalf("duplicate launchers: %+v", list)
			}
		})
	}
}

func TestAgyWrapperModelsAndWorkAgentCommand(t *testing.T) {
	skipPOSIXOnWindows(t, "agy wrapper scripts on PATH (#! and the executable bit)")
	t.Setenv("AGY_ACCOUNT", "")
	n, home := testNode(t)
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", home)
	bin := filepath.Join(home, ".local", "bin")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	writeScript(t, filepath.Join(bin, "agy"), `#!/bin/sh
case "$AGY_ACCOUNT:$*" in
  'a:--dangerously-skip-permissions models') printf 'account-a-model\tAccount A Model\n' ;;
  'b:--model fixed-model models') printf 'account-b-model\tAccount B Model\n' ;;
  ':models') printf 'default-model\tDefault Model\n' ;;
  ':--remote-agent --project research-1 models') printf 'remote-model\tRemote Model\n' ;;
  :--remote-agent*-p*) echo 'Error: --remote-agent does not support --print yet' >&2; exit 1 ;;
  *) exit 2 ;;
esac
`, 0o755)
	writeScript(t, filepath.Join(bin, "agy-a"), `#!/bin/sh
AGY_ACCOUNT=a exec "$HOME/.local/bin/agy" --dangerously-skip-permissions "$@"
`, 0o755)
	writeScript(t, filepath.Join(bin, "agy-research"), `#!/bin/sh
exec "$HOME/.local/bin/agy" --remote-agent --project research-1 "$@"
`, 0o755)
	writeScript(t, filepath.Join(bin, "claude"), "#!/bin/sh\nexit 0\n", 0o755)
	for _, rc := range []string{".bashrc", ".bash_profile", ".zshrc"} {
		writeFile(t, filepath.Join(home, rc), `export PATH="$HOME/.local/bin"
alias agy-b='export AGY_ACCOUNT=b; command "$HOME/.local/bin/agy" --model fixed-model'
`)
	}
	withShellLaunchers(t)
	launcherCache.Lock()
	oldCodex, oldAliases, oldSettings, oldScripts := launcherCache.codex, launcherCache.codexAliases, launcherCache.settings, launcherCache.scripts
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.codex, launcherCache.codexAliases, launcherCache.settings, launcherCache.scripts = oldCodex, oldAliases, oldSettings, oldScripts
		launcherCache.Unlock()
	})
	ctx := t.Context()
	list, err := n.launchers(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	rows := byName(list)
	if rows["claude"].Name != "claude" {
		t.Fatal("an Antigravity wrapper displaced the plain Claude launcher")
	}
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil)
	companion.ready = true
	companion.hello = runtimeHello{Runtime: agyAgent, Agent: agyAgent, Launchers: []runtimeLauncher{
		{Name: agyAgent, Agent: agyAgent, Models: []proto.AgentModel{{ID: "companion-model"}}},
	}}
	companion.hello.Caps.Start = true
	if n.runtimeOf(agyAgent) != companion {
		t.Fatal("the companion did not provide the plain agy launcher")
	}
	for _, tc := range []struct{ name, source, model string }{
		{"agy-a", "path", "account-a-model"},
		{"agy-b", "zshrc", "account-b-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := rows[tc.name]
			if l.Agent != agyAgent || l.Source != tc.source || l.RuntimeFallback {
				t.Fatalf("discovered launcher = %+v", l)
			}
			if n.agentKindOf(tc.name, "") != agyAgent || n.launcherModelsAgent(ctx, tc.name, "") != agyAgent ||
				n.startAgentType(tc.name, "") != agyAgent || !n.usesAgyPane(ctx, tc.name, "") {
				t.Fatalf("%s was not recognized as an Antigravity pane launcher", tc.name)
			}
			if runtime, _ := n.startRuntimeIn(ctx, tc.name); runtime != nil {
				t.Fatalf("%s routed to runtime %s", tc.name, runtime.id())
			}
			models, err := n.launcherModels(ctx, tc.name, agyAgent, false)
			if err != nil || models.Agent != agyAgent || len(models.Models) != 1 || models.Models[0].ID != tc.model {
				t.Fatalf("launcher models = %+v, %v", models, err)
			}
			cmd := workAgentCommand(n.launcherCommand(tc.name), agyAgent, tc.model, "high", "acceptEdits")
			want := tc.name + " --model " + tc.model + " --effort high --mode accept-edits"
			if cmd != want {
				t.Fatalf("start command = %q, want %q", cmd, want)
			}
			argv, ok := n.agentResumeArgv(agentLaunch{Agent: agyAgent, Launcher: tc.name, Model: tc.model,
				Effort: "high", Mode: "acceptEdits", AgyConversation: agyTestID}, "agy-"+agyTestID)
			if !ok || len(argv) != 2 || !strings.Contains(argv[1], want+" --conversation "+agyTestID) {
				t.Fatalf("resume command = %q, %v", argv, ok)
			}
		})
	}
	// The built-in remote pane launcher is listed beside them, runs in a pane even while the companion is connected,
	// asks plain agy for its models and types --remote-agent only on its start and resume lines.
	t.Run(agyRemoteCLILauncher, func(t *testing.T) {
		l := rows[agyRemoteCLILauncher]
		if !isAgyRemoteCLIRow(l) || l.RuntimeFallback {
			t.Fatalf("remote launcher = %+v", l)
		}
		if n.agentKindOf(agyRemoteCLILauncher, "") != agyAgent || n.startAgentType(agyRemoteCLILauncher, "") != agyAgent ||
			!n.usesAgyPane(ctx, agyRemoteCLILauncher, "") {
			t.Fatal("the remote launcher was not recognized as an Antigravity pane launcher")
		}
		if runtime, _ := n.startRuntimeIn(ctx, agyRemoteCLILauncher); runtime != nil {
			t.Fatalf("the remote launcher routed to runtime %s", runtime.id())
		}
		models, err := n.launcherModels(ctx, agyRemoteCLILauncher, agyAgent, false)
		if err != nil || len(models.Models) != 1 || models.Models[0].ID != "default-model" {
			t.Fatalf("remote launcher models = %+v, %v", models, err)
		}
		cmd := workAgentCommand(n.agyPaneLauncherQ(agyRemoteCLILauncher, shellQuote), agyAgent, "default-model", "", "acceptEdits")
		if want := "agy --remote-agent --model default-model --mode accept-edits"; cmd != want {
			t.Fatalf("start command = %q, want %q", cmd, want)
		}
	})
	// A wrapper that runs agy on remote agents in a project: listed with the mark, its models asked through its own
	// words, checked by that list (agy refuses -p with --remote-agent), started with its own name.
	t.Run("agy-research", func(t *testing.T) {
		l := rows["agy-research"]
		if l.Agent != agyAgent || l.Source != "path" || !l.RemoteAgent || isAgyRemoteCLIRow(l) {
			t.Fatalf("remote wrapper = %+v", l)
		}
		models, err := n.launcherModels(ctx, "agy-research", agyAgent, false)
		if err != nil || len(models.Models) != 1 || models.Models[0].ID != "remote-model" {
			t.Fatalf("remote wrapper models = %+v, %v", models, err)
		}
		if check := n.launcherCheck(ctx, "agy-research"); !check.OK || check.Agent != agyAgent {
			t.Fatalf("remote wrapper check = %+v", check)
		}
		if got := n.agyPaneLauncherQ("agy-research", shellQuote); got != "agy-research" {
			t.Fatalf("remote wrapper pane line = %q", got)
		}
	})
}

func TestExternalAgyRuntimeLauncherBypassesHerdrPane(t *testing.T) {
	n, f, home := herdrNode(t)
	n.logger = log.New(io.Discard, "", 0)
	path := filepath.Join(filepath.Dir(f.sock), "runtime.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if _, err := listenNodeTestRuntime(ctx, n, path); err != nil {
		t.Fatal(err)
	}

	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeexe.Write(t, filepath.Join(bin, "agy"), `#!/bin/sh
if [ "$1" = "models" ]; then
  printf 'cli-model\tCLI Model\n'
  exit 0
fi
exit 0
`) // agy.exe on Windows (#32726)
	for _, rc := range []string{".bashrc", ".bash_profile", ".zshrc"} {
		writeFile(t, filepath.Join(home, rc), "export PATH=\"$HOME/.local/bin\"\n")
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", strings.Join([]string{bin, "/usr/bin", "/bin"}, string(os.PathListSeparator))) // agy.exe on Windows
	withShellLaunchers(t)
	launcherCache.Lock()
	oldCodex, oldAliases, oldSettings, oldScripts := launcherCache.codex, launcherCache.codexAliases, launcherCache.settings, launcherCache.scripts
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.codex, launcherCache.codexAliases, launcherCache.settings, launcherCache.scripts = oldCodex, oldAliases, oldSettings, oldScripts
		launcherCache.Unlock()
	})
	if _, err := n.launchers(ctx, true); err != nil {
		t.Fatal(err)
	}

	// Register the builtin agy companion alongside an external desktop runtime advertising its own launcher name.
	builtin := dialRuntime(t, n, map[string]any{
		"runtime": agyAgent,
		"name":    "Antigravity",
		"agent":   agyAgent,
		"caps":    map[string]any{"start": true},
		"launchers": []map[string]any{{
			"name":   agyAgent,
			"agent":  agyAgent,
			"models": []map[string]any{{"id": "builtin-model", "name": "Builtin Model"}},
		}},
	})
	_ = builtin

	ext := dialRuntime(t, n, map[string]any{
		"runtime": "external-agy-desktop",
		"name":    "External Desktop",
		"agent":   agyAgent,
		"caps":    map[string]any{"start": true},
		"launchers": []map[string]any{{
			"name":   "antigravity",
			"agent":  agyAgent,
			"models": []map[string]any{{"id": "desktop-model", "name": "Desktop Model"}},
		}},
	})
	ext.mu.Lock()
	ext.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{
				"session": proto.Session{
					SessionID: "desktop-agy-1234",
					Cwd:       home,
					Agent:     agyAgent,
					Launcher:  "antigravity",
					Model:     "desktop-model",
					Status:    proto.StatusWorking,
				},
			}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	ext.mu.Unlock()

	// Default behavior for the builtin agy CLI and Persona-managed agy launchers stays on herdr panes.
	if !n.usesAgyPane(ctx, agyAgent, agyAgent) {
		t.Fatal("plain agy with discovered CLI should still use a herdr pane by default")
	}
	n.setCatalog([]proto.ManagedLauncher{{Name: "managed-agy", Agent: agyAgent, Model: "cli-model"}})
	if !n.usesAgyPane(ctx, "managed-agy", agyAgent) {
		t.Fatal("managed agy launcher with discovered CLI should still use a herdr pane by default")
	}

	// An external runtime's own launcher must bypass usesAgyPane when host is omitted so bare starts and
	// model discovery reach that runtime instead of failing in a herdr pane with command not found.
	if n.usesAgyPane(ctx, "antigravity", agyAgent) {
		t.Fatal("external runtime launcher 'antigravity' must not be routed to a herdr pane when host is omitted")
	}
	if !n.usesAgyPane(withStartHost(ctx, proto.EngineHerdr), "antigravity", agyAgent) {
		t.Fatal("explicit host=herdr must still force a herdr pane")
	}

	sess, _, err, ok := n.runtimeStart(ctx, runtimeStartParams{
		Cwd:       home,
		Prompt:    "hello",
		Launcher:  "antigravity",
		AgentType: agyAgent,
	})
	if err != nil || !ok || sess == nil || sess.SessionID != "desktop-agy-1234" {
		t.Fatalf("runtimeStart(antigravity) = (%+v, err=%v, ok=%v), want external runtime session", sess, err, ok)
	}

	models, err := n.launcherModels(ctx, "antigravity", agyAgent, false)
	if err != nil || models.Agent != agyAgent || len(models.Models) != 1 || models.Models[0].ID != "desktop-model" {
		t.Fatalf("launcherModels(antigravity) = (%+v, %v), want desktop-model from external runtime", models, err)
	}

	// If a matching shell/PATH launcher of the same name actually exists, it still takes precedence. PATH launchers are
	// scripts found by #! and the executable bit, which Windows has neither of (#32726).
	if runtime.GOOS == "windows" {
		return
	}
	writeScript(t, filepath.Join(bin, "antigravity"), `#!/bin/sh
exec "$HOME/.local/bin/agy" "$@"
`, 0o755)
	if _, err := n.launchers(ctx, true); err != nil {
		t.Fatal(err)
	}
	if !n.usesAgyPane(ctx, "antigravity", agyAgent) {
		t.Fatal("matching shell/PATH launcher of the same name should still use a herdr pane")
	}
}
