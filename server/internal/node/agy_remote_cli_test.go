//go:build !node_shard || node_agy

package node

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// The built-in remote pane launcher types `agy --remote-agent` with the start's model, effort and mode after it, and
// herdr is told it is agy, as for the local launcher. The local agy line stays exactly as before.
func TestAgyRemoteCLIStartTypesRemoteAgent(t *testing.T) {
	testkit.Slow(t, "waits out the 1 s abandoned-start wait in each case")
	for _, tc := range []struct{ launcher, mode, want string }{
		{agyRemoteCLILauncher, "", "HERDR_AGENT=agy agy --remote-agent --dangerously-skip-permissions"},
		{agyRemoteCLILauncher, "acceptEdits", "HERDR_AGENT=agy agy --remote-agent --mode accept-edits"},
		{agyRemoteCLILauncher, "default", "HERDR_AGENT=agy agy --remote-agent"},
		{agyAgent, "", "HERDR_AGENT=agy agy --dangerously-skip-permissions"},
		{agyAgent, "acceptEdits", "HERDR_AGENT=agy agy --mode accept-edits"},
	} {
		t.Run(tc.launcher+" "+tc.mode, func(t *testing.T) {
			n, f, home := herdrNode(t)
			setLauncherList(t, []proto.Launcher{{Name: agyAgent, Agent: agyAgent, Source: "zshrc"}, builtinAgyRemoteRow()})
			f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
			f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.after(func(c herdrCall) {
				if c.Method == "pane.send_input" && strings.Contains(c.String(), "HERDR_AGENT=") {
					cancel()
				}
			})
			_, _ = n.startWorkAgent(ctx, n.hosts.Get(host.Herdr).(*herdrHost), home, tc.launcher, agyAgent, "", "", tc.mode, "do the thing", "w1", "")
			want := call("pane.send_input", map[string]any{"pane_id": "w1:p2", "keys": []string{"Enter"}, "text": inAgentEnv(n.dir, tc.want, shellQuote)})
			var got []string
			for _, c := range f.trace("pane.send_input") {
				if strings.Contains(c, "HERDR_AGENT=") {
					got = append(got, c)
				}
			}
			if len(got) != 1 || got[0] != want {
				t.Errorf("typed %v, want %s", got, want)
			}
		})
	}
}

// herdr resumes a remote pane with the same flag in front of the model, effort, mode and conversation.
func TestAgyRemoteCLIResumeKeepsRemoteAgent(t *testing.T) {
	n, _ := testNode(t)
	setLauncherList(t, []proto.Launcher{{Name: agyAgent, Agent: agyAgent, Source: "zshrc"}, builtinAgyRemoteRow()})
	argv, ok := n.agentResumeArgv(agentLaunch{Agent: agyAgent, Launcher: agyRemoteCLILauncher, Model: "example",
		Effort: "high", Mode: "acceptEdits", AgyConversation: agyTestID}, "agy-"+agyTestID)
	want := "agy --remote-agent --model example --effort high --mode accept-edits --conversation " + agyTestID
	if !ok || len(argv) != 2 || !strings.Contains(argv[1], want) {
		t.Fatalf("resume = %q, %v; want it to contain %q", argv, ok, want)
	}
	argv, ok = n.agentResumeArgv(agentLaunch{Agent: agyAgent, Launcher: agyAgent, Mode: "acceptEdits"}, "agy-"+agyTestID)
	if !ok || len(argv) != 2 || strings.Contains(argv[1], agyRemoteAgentFlag) || !strings.Contains(argv[1], "agy --mode accept-edits") {
		t.Fatalf("local resume = %q, %v", argv, ok)
	}
}

// The remote row is listed beside agy whenever agy is on PATH, under its own name and display name, marked
// RemoteAgent, and never as the companion's fallback. Model lists and sign-in checks run plain agy.
func TestAgyRemoteCLIListedBesideAgy(t *testing.T) {
	parts := []string{"", "", "", "", "", "", "", "/usr/local/bin/agy", "", ""}
	list, _, _, _ := mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
	rows := byName(list)
	remote := rows[agyRemoteCLILauncher]
	if !isAgyRemoteCLIRow(remote) || !remote.RunHere || remote.RuntimeFallback || remote.Assistant || remote.BuiltinCompanion {
		t.Fatalf("remote row = %+v", remote)
	}
	if local := rows[agyAgent]; local.DisplayName != "Antigravity CLI" || !local.RunHere || !local.RuntimeFallback || local.RemoteAgent {
		t.Fatalf("local agy row changed: %+v", local)
	}
	if slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == "agy-remote" }) {
		t.Fatal("the pane launcher must not take the ACP companion's agy-remote name")
	}
	// When agy is the user's own alias (here a Codex one), `agy --remote-agent` is not Antigravity's: no remote row.
	parts[1] = "agy\x1fcodex\x1f--model\x1fm\x1f\x1e"
	list, _, _, _ = mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
	if _, ok := byName(list)[agyRemoteCLILauncher]; ok {
		t.Fatal("remote row listed while agy is the user's own alias")
	}
	// Nor when agy is the user's shell function, or an alias of another agent.
	parts[1], parts[8] = "", agyAgent
	list, _, _, _ = mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
	if _, ok := byName(list)[agyRemoteCLILauncher]; ok {
		t.Fatal("remote row listed while agy is the user's function")
	}
	parts[1], parts[8] = "agy\x1fclaude\x1f--model\x1fm\x1f\x1e", ""
	list, _, _, _ = mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
	if _, ok := byName(list)[agyRemoteCLILauncher]; ok {
		t.Fatal("remote row listed while agy is the user's Claude alias")
	}
	parts[1], parts[7] = "", ""
	list, _, _, _ = mergeLaunchers(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd)
	if _, ok := byName(list)[agyRemoteCLILauncher]; ok {
		t.Fatal("remote row listed without agy on PATH")
	}

	n, _ := testNode(t)
	setLauncherList(t, []proto.Launcher{{Name: agyAgent, Agent: agyAgent, Source: "zshrc"}, remote})
	if got := n.launcherCommand(agyRemoteCLILauncher); got != agyAgent {
		t.Fatalf("launcherCommand(%s) = %q, want plain agy", agyRemoteCLILauncher, got)
	}
	if got := n.agyPaneLauncherQ(agyRemoteCLILauncher, shellQuote); got != "agy --remote-agent" {
		t.Fatalf("pane line = %q", got)
	}
	if got := n.agyPaneLauncherQ(agyAgent, shellQuote); got != agyAgent {
		t.Fatalf("local pane line changed: %q", got)
	}
	// The usage poller never asks the remote row through `acp`.
	if isAgyWrapperLauncher(remote) {
		t.Fatal("the remote row is no usage wrapper")
	}
	if n.agyUsageLaunchers(t.Context()) != nil {
		t.Fatal("a list with agy and its remote row alone started a usage scan")
	}
}

func setLauncherList(t *testing.T, list []proto.Launcher) {
	t.Helper()
	launcherCache.Lock()
	old := launcherCache.list
	launcherCache.list = list
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.list = old
		launcherCache.Unlock()
	})
}

// A launcher of the user's own that has the name (a Claude function, an agy alias, a script) is listed instead of the
// built-in row and runs as the shell defines it, with no flag added.
func TestAgyRemoteCLIUserLauncherKeepsItsName(t *testing.T) {
	skipPOSIXOnWindows(t, "launchers listed by bash and zsh login shells")
	const defs = `
_claude_launchers() { printf '%-26s%-40s%s\n' agy-remote-cli https://example.com helper-model; }
`
	for shell, run := range map[string]func(*testing.T, string, string) string{"bash": asBash, "zsh": asNode} {
		t.Run(shell, func(t *testing.T) {
			list, _, _, _ := mergeLaunchers(run(t, defs, launcherScript))
			n := 0
			for _, l := range list {
				if l.Name == agyRemoteCLILauncher {
					n++
					if isAgyRemoteCLIRow(l) || l.RemoteAgent {
						t.Errorf("the user's function was replaced: %+v", l)
					}
				}
			}
			if n != 1 {
				t.Fatalf("%d rows named %s: %+v", n, agyRemoteCLILauncher, list)
			}
		})
	}
	n, _ := testNode(t)
	for _, own := range []proto.Launcher{
		{Name: agyRemoteCLILauncher, Source: "zshrc"},
		{Name: agyRemoteCLILauncher, Agent: agyAgent, Source: "zshrc", RemoteAgent: true},
		{Name: agyRemoteCLILauncher, Agent: agyAgent, Source: "path", RemoteAgent: true, DisplayName: agyRemoteCLIDisplayName},
	} {
		setLauncherList(t, []proto.Launcher{own})
		if got := n.launcherCommand(agyRemoteCLILauncher); got != agyRemoteCLILauncher {
			t.Errorf("%+v: launcherCommand = %q, want the user's own name", own, got)
		}
		if got := n.agyPaneLauncherQ(agyRemoteCLILauncher, shellQuote); got != agyRemoteCLILauncher {
			t.Errorf("%+v: pane line = %q, want no flag added", own, got)
		}
	}
	// Before the first listing a pane line reads the list first, so the user's own launcher of the name keeps its
	// words; when the list cannot be read the name is the built-in row's. launcherCommand never guesses.
	saveAndRestoreNodeLauncherState(t)
	for _, tc := range []struct {
		name string
		scan func(context.Context) ([]byte, error)
		want string
	}{
		{"user's alias", func(context.Context) ([]byte, error) {
			parts := []string{"", "agy-remote-cli\x1fagy\x1f--remote-agent\x1f--project\x1fown\x1f\x1e", "", "", "", "", "", "/usr/local/bin/agy", "", ""}
			return []byte(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd), nil
		}, agyRemoteCLILauncher},
		{"built-in", func(context.Context) ([]byte, error) {
			parts := []string{"", "", "", "", "", "", "", "/usr/local/bin/agy", "", ""}
			return []byte(launcherBegin + strings.Join(parts, "\x1d") + launcherEnd), nil
		}, "agy --remote-agent"},
		{"unreadable", func(context.Context) ([]byte, error) { return nil, errors.New("no shell") }, "agy --remote-agent"},
	} {
		launcherCache.Lock()
		launcherCache.list, launcherCache.at = nil, time.Time{}
		launcherCache.Unlock()
		scanLaunchersFunc = tc.scan
		if got := n.launcherCommand(agyRemoteCLILauncher); got != agyRemoteCLILauncher {
			t.Errorf("%s: cold launcherCommand = %q", tc.name, got)
		}
		if got := n.agyPaneLauncherQ(agyRemoteCLILauncher, dquote); got != tc.want {
			t.Errorf("%s: cold pane line = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A managed launcher of the name is the user's: no flag, no remote mark, whatever row the discovery lists.
func TestAgyRemoteCLIManagedLauncherOfTheName(t *testing.T) {
	n, _ := testNode(t)
	setLauncherList(t, []proto.Launcher{builtinAgyRemoteRow()})
	n.managed.mu.Lock()
	if n.managed.byID == nil {
		n.managed.byID = map[string]proto.ManagedLauncher{}
	}
	n.managed.byID[agyRemoteCLILauncher] = proto.ManagedLauncher{Name: agyRemoteCLILauncher, Agent: agyAgent}
	n.managed.mu.Unlock()
	if n.isAgyRemoteCLI(agyRemoteCLILauncher, true) || n.launcherRemoteAgent(agyRemoteCLILauncher) {
		t.Fatal("a managed launcher took the built-in row's remote mark")
	}
	if got := n.agyPaneLauncherQ(agyRemoteCLILauncher, shellQuote); strings.Contains(got, agyRemoteAgentFlag) {
		t.Fatalf("managed pane line = %q", got)
	}
}

// A model request through a remote-agent launcher is refused before anything runs: it has no pane. The built-in row
// is dispatched as agy by its own row (launcherAgent), never probed and run as Claude.
func TestAgyRemoteLauncherRefusesModelRun(t *testing.T) {
	n, _ := testNode(t)
	setLauncherList(t, []proto.Launcher{builtinAgyRemoteRow(), {Name: "agy-research", Agent: agyAgent, Source: "path", RemoteAgent: true}})
	for _, name := range []string{agyRemoteCLILauncher, "agy-research"} {
		if got := n.launcherAgent(t.Context(), name); got != agyAgent {
			t.Fatalf("launcherAgent(%s) = %q, want agy", name, got)
		}
		_, err := n.RunAgyModel(t.Context(), proto.ModelRunParams{Launcher: name}, false, nil)
		if err == nil || !strings.Contains(err.Error(), "remote agents") {
			t.Fatalf("%s: model run = %v, want a pane-only refusal", name, err)
		}
	}
	// The probe (launcher page, model checks) reads the built-in row as agy, never a Claude it cannot find. Last: a probe
	// may refresh the launcher list.
	if d, _ := n.launcherProbeCached(t.Context(), agyRemoteCLILauncher); d.Agent != agyAgent {
		t.Fatalf("probe = %+v, want agy", d)
	}
}

// Wrappers and aliases pick a remote project with --remote-agent --project <p>; a project that is no literal ID or
// name, or --project without --remote-agent, is not a launcher.
func TestFixedAgyArgsRemoteProject(t *testing.T) {
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"--remote-agent"}, true},
		{[]string{"--remote-agent", "--project", "my-project-1", "$@"}, true},
		{[]string{"--remote-agent", "--project=research.team:42", "--model", "m", "$@"}, true},
		{[]string{"--project", "my-project", "--remote-agent"}, true},
		{[]string{"--project", "my-project"}, false},
		{[]string{"--remote-agent", "--project"}, false},
		{[]string{"--remote-agent", "--project", "-x"}, false},
		{[]string{"--remote-agent", "--project", "$PROJECT"}, false},
		{[]string{"--remote-agent", "--project", "a b"}, false},
		{[]string{"--remote-agent", "--project", "p;rm"}, false},
		{[]string{"--remote-agent", "--project", "p`x`"}, false},
		{[]string{"--remote-agent", "--project", "_p"}, false},
		{[]string{"--remote-agent", "--project", strings.Repeat("p", 129)}, false},
		{[]string{"--remote-agent", "--project", "a", "--project", "b"}, false},
		{[]string{"--remote-agent", "--new-project"}, false},
		{[]string{"--remote-control"}, false},
	} {
		if got := fixedAgyArgs(tc.args, true); got != tc.ok {
			t.Errorf("fixedAgyArgs(%q) = %v, want %v", tc.args, got, tc.ok)
		}
	}
}

// A wrapper script and an alias that run agy on remote agents in a named project are listed as agy launchers and start
// with their own words, marked RemoteAgent; a bad project is no launcher. One named like the built-in row is the user's.
func TestAgyRemoteWrappersAndAliases(t *testing.T) {
	skipPOSIXOnWindows(t, "agy wrapper scripts on PATH and zsh aliases")
	bin := t.TempDir()
	writeScript(t, filepath.Join(bin, "agy-research"), `#!/bin/sh
exec agy --remote-agent --project research-1 "$@"
`, 0o755)
	writeScript(t, filepath.Join(bin, "agy-bad"), `#!/bin/sh
exec agy --remote-agent --project "$PROJECT" "$@"
`, 0o755)
	writeScript(t, filepath.Join(bin, agyRemoteCLILauncher), `#!/bin/sh
exec agy --remote-agent "$@"
`, 0o755)
	scan := scanPath(bin, nil)
	if got := launcherNames(scan.list); !slices.Equal(got, []string{agyRemoteCLILauncher + ":path", "agy-research:path"}) {
		t.Fatalf("PATH launchers = %v", got)
	}
	for _, l := range scan.list {
		if l.Agent != agyAgent || l.RuntimeFallback || !l.RemoteAgent || isAgyRemoteCLIRow(l) || isAgyWrapperLauncher(l) {
			t.Fatalf("remote wrapper = %+v", l)
		}
	}

	const defs = `
alias agy-prod='agy --remote-agent --project prod-project'
alias agy-local-project='agy --project prod-project'
alias agy-remote-cli='agy --remote-agent --project other'
`
	for shell, run := range map[string]func(*testing.T, string, string) string{"bash": asBash, "zsh": asNode} {
		t.Run(shell, func(t *testing.T) {
			list, _, _, _ := mergeLaunchers(run(t, defs, launcherScript))
			rows := byName(list)
			if l := rows["agy-prod"]; l.Agent != agyAgent || l.Source != "zshrc" || !l.RemoteAgent {
				t.Errorf("agy-prod = %+v", l)
			}
			if _, ok := rows["agy-local-project"]; ok {
				t.Error("--project without --remote-agent was listed")
			}
			if l := rows[agyRemoteCLILauncher]; l.Agent != agyAgent || !l.RemoteAgent || isAgyRemoteCLIRow(l) {
				t.Errorf("the user's alias of the built-in name = %+v", l)
			}
		})
	}
	if got := workAgentCommand("agy-research", agyAgent, "", "", "acceptEdits"); got != "agy-research --mode accept-edits" {
		t.Fatalf("wrapper start = %q", got)
	}
}
