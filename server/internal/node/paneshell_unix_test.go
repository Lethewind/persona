//go:build !windows

package node

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// A classic herdr pane reads its start line with the shell herdr actually opened, not the node's login shell.
// The host's own answer wins; otherwise the pane's original shell wins over default_shell and the login shell.
func TestHerdrFreshPaneShellOnUnix(t *testing.T) {
	const (
		bash = "/bin/bash"
		fish = "/usr/bin/fish"
		zsh  = "/bin/zsh"
	)
	for _, tc := range []struct {
		name        string
		kind        string
		hostShell   string
		configShell string
		foreground  any
		shellPID    int
		want        []string
	}{
		{name: "foreground fish with bash login", kind: host.Herdr, foreground: foreground([2]string{"fish", fish}), want: []string{fish}},
		{name: "configured fish without a foreground answer", kind: host.Herdr, configShell: fish,
			foreground: herdrFail{Code: "internal", Message: "process lookup failed"}, want: []string{fish}},
		{name: "startup child shell", kind: host.Herdr, configShell: bash, shellPID: 100,
			foreground: foreground([2]string{"fish", fish}, [2]string{"bash", bash}), want: []string{fish}},
		{name: "shell PID identifies the pane shell by identity", kind: host.Herdr, configShell: bash, shellPID: 101,
			foreground: foreground([2]string{"sh", "/bin/sh"}, [2]string{"fish", fish}, [2]string{"bash", bash}), want: []string{fish}},
		{name: "only the child shell is reported", kind: host.Herdr, configShell: fish, shellPID: 101,
			foreground: foreground([2]string{"bash", bash}), want: []string{fish}},
		{name: "older report without shell PID", kind: host.Herdr, configShell: bash,
			foreground: foreground([2]string{"fish", fish}, [2]string{"bash", bash}), want: []string{fish}},
		{name: "non-shell foreground uses config", kind: host.Herdr, configShell: fish,
			foreground: foreground([2]string{"fish", fish}, [2]string{"node", "node"}), want: []string{fish}},
		{name: "host answer wins", kind: host.Herdr, hostShell: zsh, configShell: fish,
			foreground: foreground([2]string{"fish", fish}), want: []string{zsh}},
		{name: "login shell remains the last fallback", kind: host.Herdr,
			foreground: herdrFail{Code: "internal", Message: "process lookup failed"}, want: []string{bash}},
		{name: "nonclassic pane keeps the old fallback", kind: host.Orca, configShell: fish, want: []string{bash}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withPaneShell(t, bash)
			n, f, home := herdrNode(t)
			if tc.configShell != "" {
				writeFile(t, filepath.Join(home, ".config", "herdr", "config.toml"),
					"[terminal]\ndefault_shell = "+strconvQuote(tc.configShell)+"\n")
			}
			if tc.foreground != nil {
				if tc.shellPID != 0 {
					tc.foreground.(map[string]any)["process_info"].(map[string]any)["shell_pid"] = tc.shellPID
				}
				f.reply("pane.process_info", tc.foreground)
			}
			kind := tc.kind
			if kind == "" {
				kind = host.Herdr
			}
			created := &host.Created{Pane: host.PaneRef{Kind: kind, ID: "w1:p2"}, Shell: tc.hostShell}
			got := n.startPaneShells(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), created)
			if !slices.Equal(got, tc.want) {
				t.Errorf("pane shells = %q, want %q (login shell %q)", got, tc.want, bash)
			}
		})
	}
}

func TestAdoptedHerdrPaneKeepsNestedShell(t *testing.T) {
	n, _, _ := herdrNode(t)
	launch := n.hosts.Get(host.Herdr).(*herdrHost)
	created := &host.Created{Pane: host.PaneRef{Kind: host.Herdr, ID: "w1:p2"}}
	want := []string{"fish", "bash"}
	ctx := withAdoptedPane(t.Context(), created, want)
	shells := n.startPaneShells(ctx, launch, created)
	if !slices.Equal(shells, want) {
		t.Errorf("adopted pane shells = %q, want %q", shells, want)
	}
}

func TestHerdrFreshPaneLaunchWaitsForFish(t *testing.T) {
	for _, entry := range []string{"claude", "codex", "codex resume", "pi resume"} {
		t.Run(entry, func(t *testing.T) {
			const fish = "/usr/bin/fish"
			withPaneShell(t, fish)
			n, f, home := herdrNode(t)
			watchShell(n)
			n.shellQuiet = time.Millisecond
			newShellTab(f, "fish")
			f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": filepath.Base(home)}}})
			writeFile(t, filepath.Join(home, ".config", "herdr", "config.toml"), "[terminal]\ndefault_shell = "+strconvQuote(fish)+"\n")
			f.setScreen("w1:p2", "fish> ")
			var sawScreen atomic.Bool
			f.after(func(c herdrCall) {
				if c.Method == "pane.read" && str(c.Params["pane_id"]) == "w1:p2" {
					sawScreen.Store(true)
				}
			})
			f.handle("pane.process_info", func(map[string]any) any {
				if !sawScreen.Load() {
					return foreground([2]string{"fish", fish}, [2]string{"bash", "/bin/bash"})
				}
				return foreground([2]string{"fish", fish})
			})
			// Stop at the terminal input boundary after fakeHerdr has captured the generated command.
			f.reply("pane.send_input", herdrFail{Code: "pane_send_failed", Message: "test captured the launch command"})
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			launch := n.hosts.Get(host.Herdr).(*herdrHost)
			var err error
			switch entry {
			case "claude":
				_, err = requestCtx(t, ctx, n, "session.start", map[string]any{"cwd": home, "workspace_id": "w1", "launcher": "claude"})
			case "codex":
				_, err = n.startCodex(ctx, launch, home, "codex", []string{"codex", "-m", "test-model"}, modelExecution{}, "", "w1", "", "")
			case "codex resume":
				err = n.resumeCodex(ctx, launch, startThread, sessionState{Cwd: home}, []string{"codex"}, "", "w1", "")
			case "pi resume":
				_, err = n.resumeInTerminal(ctx, home, []string{"pi", "--session", "example.jsonl"}, piSID, nil, nil)
			}
			if err == nil || !strings.Contains(err.Error(), "test captured the launch command") {
				t.Fatalf("launch did not reach terminal input: %v", err)
			}
			var sawRead bool
			for _, c := range f.calls() {
				if str(c.Params["pane_id"]) != "w1:p2" {
					continue
				}
				switch c.Method {
				case "pane.read":
					sawRead = true
				case "pane.process_info":
					if !sawRead {
						t.Error("looked up the shell before settling the new pane")
					}
				case "pane.send_input":
					if cmd := str(c.Params["text"]); strings.HasPrefix(cmd, "unset ") {
						t.Error("the new fish pane got a POSIX unset command")
					}
					return
				}
			}
			t.Fatal("no command typed to the fresh pane")
		})
	}
}

// Drive the same resolved shell list through agentCommand and typeStart as a Claude start does, then let real fish
// read the generated file. Before the fix a bash login selected `.` and an unset prefix, so fish never ran claude.
func TestHerdrFishPaneStartFile(t *testing.T) {
	fish, err := exec.LookPath("fish")
	if err != nil {
		t.Skip("fish is not installed")
	}
	withPaneShell(t, "/bin/bash")
	n, f, home := herdrNode(t)
	writeFile(t, filepath.Join(home, ".config", "herdr", "config.toml"), "[terminal]\ndefault_shell = "+strconvQuote(fish)+"\n")
	f.reply("pane.process_info", foreground([2]string{"fish", fish}, [2]string{"bash", "/bin/bash"}))
	fakeProgram(t, filepath.Join(home, "bin", "claude"), `printf '%s' "${PERSONA_HOME-unset}" >"$HOME/claude-env"`)
	launch := n.hosts.Get(host.Herdr).(*herdrHost)
	created := &host.Created{Pane: host.PaneRef{Kind: host.Herdr, ID: "w1:p2"}, SlotID: "w1:t2", SpaceID: "w1"}
	ctx := context.Background()
	shells := n.startPaneShells(ctx, launch, created)
	if !slices.Equal(shells, []string{fish}) {
		t.Errorf("pane shells = %q, want fish %q", shells, fish)
	}
	line := n.claudeCommandLine(claudeLaunch{Launcher: "claude"}, "--session-id "+startID, shellQuote)
	cmd := n.agentStartCommand(withHerdrAgent(typedHerdrAgent(launch, "claude", shells...), line), shellQuote, shells...)
	if strings.Contains(cmd, "unset ") {
		t.Errorf("fish start command contains bash-only unset: %q", cmd)
	}
	typed, err := n.typeStart(ctx, launch, created, "w1", startID, cmd, shells...)
	if err != nil {
		t.Fatal(err)
	}
	defer typed.done()
	if typed.path == "" {
		t.Fatal("the start did not use a start file")
	}
	if !strings.HasPrefix(typed.line, "source ") {
		t.Errorf("fish typed line = %q, want source", typed.line)
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	command := exec.CommandContext(runCtx, fish, "-ic", typed.line)
	command.Env = []string{
		"HOME=" + home,
		"SHELL=/bin/bash",
		"PATH=" + filepath.Join(home, "bin") + ":/usr/bin:/bin",
	}
	out, runErr := command.CombinedOutput()
	cancel()
	if runErr != nil {
		t.Errorf("fish could not run the start file: %v\n%s", runErr, out)
	}
	if got, err := os.ReadFile(filepath.Join(home, "claude-env")); err != nil {
		t.Errorf("claude did not run: %v", err)
	} else if string(got) != n.dir {
		t.Errorf("claude PERSONA_HOME = %q, want %q", got, n.dir)
	}
}
