package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/agentexec/termhost/hostproc"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// The process tables below are what a real Windows 11 machine showed under a herdr 0.9.5 pane (#9854): Git Bash's
// bin\bash.exe starts usr\bin\bash.exe, which forks once more before it runs a Windows program.

// withWindowsHerdrFront puts the Windows build's Run Agent Here reading in place on any OS.
func withWindowsHerdrFront(t *testing.T) {
	t.Helper()
	withWindowsAdoptedPanes(t)
	old := windowsHerdrFront
	windowsHerdrFront = true
	t.Cleanup(func() { windowsHerdrFront = old })
}

// runHereOn is Run Agent Here (runAgentInPane) in pane w1:p2 of a fake herdr that names fg in front of it, on a
// machine whose process table is procs (nil: the table is not to be read). It returns what was typed into the pane,
// the start files the node had written when it typed, and the start's error.
func runHereOn(t *testing.T, fg []any, procs map[int]proc) (inputs []string, files map[string]string, err error) {
	t.Helper()
	n, f, home := actionNode(t)
	files = make(map[string]string)
	n.hosts.Get(host.Herdr).(*herdrHost).SetProcLister(func(context.Context) (map[int]hostproc.Proc, error) {
		if procs == nil {
			t.Error("read the process table")
		}
		return hostProcListerFrom(procs)(context.Background())
	})
	f.reply("pane.process_info", map[string]any{"process_info": map[string]any{"shell_pid": 100, "foreground_processes": fg}})
	f.reply("agent.prompt", map[string]any{})
	var mu sync.Mutex
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" {
			return
		}
		// Whatever was typed, the agent comes up, so a start that typed the wrong line fails below instead of waiting
		// for an agent that never comes.
		left, _ := filepath.Glob(filepath.Join(n.dir, startScriptPrefix+"*"))
		mu.Lock()
		for _, path := range left {
			if b, err := os.ReadFile(path); err == nil {
				files[path] = string(b)
			}
		}
		mu.Unlock()
		f.reply("session.snapshot", snapshot(nil, nil, []any{
			agentOf(cursorAgent, "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, cursorAgent),
		}, nil))
	})
	_, err = n.runAgentInPane(context.Background(), "w1:p2", cursorAgent)
	for _, c := range f.calls() {
		if c.Method == "pane.send_input" {
			typed := c.Typed // a scripted start's line; the fake hands its Params the start file's command (#25656)
			if typed == "" {
				typed = str(c.Params["text"])
			}
			inputs = append(inputs, typed)
		}
	}
	closesNothing(t, f)
	mu.Lock()
	defer mu.Unlock()
	return inputs, files, err
}

func shellProc(pid int, argv0 string) map[string]any {
	return map[string]any{"pid": pid, "name": filepath.Base(strings.ReplaceAll(argv0, `\`, "/")), "argv0": argv0}
}

// Run Agent Here in a herdr pane on Windows reads what runs inside the pane's shell from the machine's processes:
// the innermost PowerShell 7 shell gets a native script invocation. Legacy shells, a program in front or two children
// refuse the start before a script is written or anything is typed.
func TestWindowsRunAgentHereReadsBelowHerdrsShell(t *testing.T) {
	withWindowsHerdrFront(t)
	const (
		ps51 = `C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`
		pwsh = `C:\Users\u\pwsh7\pwsh.exe`
		bash = `C:/Program Files/Git/bin/bash.exe`
	)
	old := powerShellStartShell
	powerShellStartShell = func() (string, error) { return pwsh, nil }
	t.Cleanup(func() { powerShellStartShell = old })
	gitBash := map[int]proc{100: {ppid: 1, cmd: "bash.exe"}, 101: {ppid: 100, cmd: "bash.exe"}}
	for _, tc := range []struct {
		name  string
		shell string
		procs map[int]proc
		want  string // "script", "powershell7_required", or the refusal's code
	}{
		{"Windows PowerShell", ps51, map[int]proc{100: {ppid: 1, cmd: "powershell.exe"}}, "powershell7_required"},
		{"PowerShell 7", pwsh, map[int]proc{100: {ppid: 1, cmd: "pwsh.exe"}}, "script"},
		{"Git Bash", bash, gitBash, "powershell7_required"},
		{"Git Bash in Windows PowerShell", ps51, map[int]proc{
			100: {ppid: 1, cmd: "powershell.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"},
		}, "powershell7_required"},
		{"Git Bash in PowerShell 7", pwsh, map[int]proc{
			100: {ppid: 1, cmd: "pwsh.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"},
		}, "powershell7_required"},
		{"Windows PowerShell in Git Bash", bash, map[int]proc{
			100: {ppid: 1, cmd: "bash.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"}, 103: {ppid: 102, cmd: "powershell.exe"},
		}, "powershell7_required"},
		{"PowerShell 7 in Git Bash", bash, map[int]proc{
			100: {ppid: 1, cmd: "bash.exe"}, 101: {ppid: 100, cmd: "bash.exe"}, 102: {ppid: 101, cmd: "bash.exe"}, 103: {ppid: 102, cmd: "pwsh.exe"},
		}, "script"},
		{"a program in front of PowerShell", pwsh, map[int]proc{100: {ppid: 1, cmd: "pwsh.exe"}, 104: {ppid: 100, cmd: "PING.EXE"}}, "pane_not_at_prompt"},
		{"two programs under the shell", ps51, map[int]proc{
			100: {ppid: 1, cmd: "powershell.exe"}, 105: {ppid: 100, cmd: "bash.exe"}, 106: {ppid: 100, cmd: "node.exe"},
		}, "pane_foreground_unknown"},
		{"cmd.exe", `C:\WINDOWS\system32\cmd.exe`, map[int]proc{100: {ppid: 1, cmd: "cmd.exe"}}, "pane_not_at_prompt"},
		{"PowerShell 7 this machine no longer runs", pwsh, map[int]proc{7: {ppid: 1, cmd: "explorer.exe"}}, "script"},
		{"Windows PowerShell this machine no longer runs", ps51, map[int]proc{7: {ppid: 1, cmd: "explorer.exe"}}, "powershell7_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inputs, files, err := runHereOn(t, []any{shellProc(100, tc.shell)}, tc.procs)
			switch tc.want {
			case "script":
				if err != nil {
					t.Fatal(err)
				}
				if len(inputs) != 1 || len(files) != 1 {
					t.Fatalf("typed %q (start files %q), want one native script invocation", inputs, files)
				}
				for path, body := range files {
					if !strings.HasPrefix(filepath.Base(path), startScriptPrefix) || filepath.Ext(path) != ".ps1" ||
						strings.TrimSpace(inputs[0]) != "& "+powerShellQuote(path) {
						t.Fatalf("typed %q for %q, want only & '<agent-start-*.ps1>'", inputs, path)
					}
					if !strings.Contains(body, cursorAgent) ||
						!strings.Contains(body, "Remove-Item -LiteralPath "+powerShellQuote(path)) {
						t.Fatalf("start file = %q, want a self-removing PowerShell Agent command", body)
					}
				}
			default:
				if tc.want == "powershell7_required" {
					if err == nil || !strings.Contains(err.Error(), "must run PowerShell 7 (pwsh.exe)") {
						t.Fatalf("error %v, want the PowerShell 7 requirement", err)
					}
				} else if rpcCode(err) != tc.want {
					t.Fatalf("error %v, want %s", err, tc.want)
				}
				if len(inputs) != 0 || len(files) != 0 {
					t.Fatalf("typed %q (start files %q) into a pane it refused", inputs, files)
				}
			}
		})
	}
}

// Off Windows, Run Agent Here keeps herdr's answer and the shared shellProgram: the process table is not read, and a
// Windows PowerShell name is no shell at a prompt, as before.
func TestRunAgentHereOffWindowsReadsHerdrOnly(t *testing.T) {
	old := windowsHerdrFront
	windowsHerdrFront = false
	t.Cleanup(func() { windowsHerdrFront = old })
	inputs, _, err := runHereOn(t, []any{shellProc(100, `C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`)}, nil)
	if rpcCode(err) != "pane_not_at_prompt" || len(inputs) != 0 {
		t.Fatalf("typed %q, error %v; want main's refusal", inputs, err)
	}
}
