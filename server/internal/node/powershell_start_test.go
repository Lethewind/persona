package node

import (
	"context"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

const powerShellTestBash = `C:\Program Files\Git\bin\bash.exe`

func withPowerShellTestBash(t *testing.T) {
	t.Helper()
	old := powerShellStartShell
	powerShellStartShell = func() (string, error) { return powerShellTestBash, nil }
	t.Cleanup(func() { powerShellStartShell = old })
}

func TestPowerShellQuote(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"empty", "", "''"},
		{"plain", "plain", "'plain'"},
		{"spaces", `C:\a path\start.sh`, "'C:\\a path\\start.sh'"},
		{"apostrophe", `C:\O'Brien\start.sh`, "'C:\\O''Brien\\start.sh'"},
		{"smart quotes", `C:\‘’‚‛“”\start.sh`, "'C:\\‘‘’’‚‚‛‛“”\\start.sh'"},
		{"dollar", `$HOME\start.sh`, "'$HOME\\start.sh'"},
		{"backtick", "`HOME\\start.sh", "'`HOME\\start.sh'"},
		{"operators", `a&b;c`, "'a&b;c'"},
		{"non-ASCII", `雪😀`, "'雪😀'"},
		{"UNC", `\\server\share\start.sh`, "'\\\\server\\share\\start.sh'"},
		{"drive root", `C:\`, "'C:\\'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := powerShellQuote(tc.in); got != tc.want {
				t.Fatalf("powerShellQuote(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

const (
	r3MainDirect    = `claude --session-id 0e000000-0000-4000-8000-0000000000aa --settings 'C:'\\'Users'\\'u'\\'settings.json' --mcp-config 'C:'\\'node dir/mcp.json' --allowedTools 'mcp__persona__report_to_supervisor,mcp__jarvis__report_to_supervisor,mcp__persona__todo_decisions,mcp__jarvis__todo_decisions,mcp__persona__todo_decision_add,mcp__jarvis__todo_decision_add,mcp__persona__todo_bind_thread,mcp__jarvis__todo_bind_thread,mcp__persona__todo_visual,mcp__jarvis__todo_visual,mcp__persona__task_plan,mcp__jarvis__task_plan,mcp__persona__task_review,mcp__jarvis__task_review'`
	r3MainStartPath = `C:\node dir\agent start.sh`
	r3MainAnchor    = "session id"
)

func withWindowsAdoptedPanes(t *testing.T) {
	t.Helper()
	old := adoptedPaneShells
	adoptedPaneShells = windowsAdoptedPaneShells
	t.Cleanup(func() { adoptedPaneShells = old })
}

func TestAdoptedPowerShellOffWindowsUsesMainBytes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows turns an innermost PowerShell into the handoff")
	}
	n := &Node{dir: `C:\node dir`}
	created := &host.Created{Pane: host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}}
	ctx := withAdoptedPane(context.Background(), created, []string{"bash", "pwsh"})
	shells := n.startPaneShells(ctx, &herdrHost{}, created)
	if !reflect.DeepEqual(shells, []string{"bash", "pwsh"}) {
		t.Fatalf("adopted shells = %q, want main's raw stack", shells)
	}
	cmd := n.agentStartCommand(r3MainDirect, shellQuote, shells...)
	useStartFile := n.typesStartFile(&herdrHost{}, shells...)
	if useStartFile {
		t.Fatal("adopted pwsh stack moved to a start file off Windows")
	}
	if got := startLineChoice(cmd, r3MainStartPath, r3MainAnchor, powerShellTestBash, useStartFile, shells...); got != r3MainDirect {
		t.Fatalf("typed = %q, want main %q", got, r3MainDirect)
	}
}

func TestStartLineChoiceKeepsPosixBytes(t *testing.T) {
	const cmd = "claude --session-id 0e000000-0000-4000-8000-0000000000aa"
	if got := startLineChoice(cmd, "unused", "anchor", powerShellTestBash, false, "/bin/zsh"); got != cmd {
		t.Fatalf("direct command = %q", got)
	}
	for _, tc := range []struct{ shell, want string }{
		{"/bin/zsh", `. '/tmp/node dir/agent start.sh' && true 'session id'`},
		{"-fish", `source '/tmp/node dir/agent start.sh' && true 'session id'`},
		{"/bin/tcsh", `. '/tmp/node dir/agent start.sh' && true 'session id'`},
	} {
		if got := startLineChoice(cmd, `/tmp/node dir/agent start.sh`, "session id", powerShellTestBash, true, tc.shell); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.shell, got, tc.want)
		}
	}
	n, _ := testNode(t)
	n.dir = "/tmp/node dir"
	for _, shells := range [][]string{{"/bin/zsh"}, {"/opt/homebrew/bin/fish"}, {"/bin/tcsh"}, {"pwsh"}, {}} {
		if got, want := n.agentStartCommand(cmd, shellQuote, shells...), n.agentCommand(cmd, shellQuote, shells...); got != want {
			t.Errorf("%v: agentStartCommand = %q, want existing %q", shells, got, want)
		}
	}
}

func TestPowerShellStartParseErrorIsRetyped(t *testing.T) {
	line := powerShellStartLine(powerShellTestBash, `C:\node dir\agent-start.sh`, startID)
	probe := &startProbe{anchor: startID}
	probe.typed(&typedStart{line: line})
	for _, tc := range []struct{ name, screen, want string }{
		{"PowerShell 5.1", "PS> " + line + "\r\nAt line:1 char:72\r\n" +
			"+ CategoryInfo          : ParserError: (:) [], ParentContainsErrorRecordException\r\n" +
			"+ FullyQualifiedErrorId : UnexpectedToken\r\n",
			"+ CategoryInfo          : ParserError: (:) [], ParentContainsErrorRecordException"},
		{"PowerShell 7", "PS> " + line + "\nParserError:\nLine |\n   1 | " + line +
			"\n     | Unexpected token '-ic' in expression or statement.\n", "ParserError:"},
		{"unterminated string", "PS> " + line + "\nParserError:\nLine |\n   1 | " + line +
			"\n     | The string is missing the terminator: '.\n     + FullyQualifiedErrorId : TerminatorExpectedAtEndOfString\n", "ParserError:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !probe.mayBeRejected(tc.screen) {
				t.Fatal("the parser error did not trigger a full-screen check")
			}
			if got := probe.rejectedLine(tc.screen); got != tc.want {
				t.Fatalf("rejected line = %q, want %q", got, tc.want)
			}
		})
	}
	if got := probe.rejectedLine("ParserError:\nPS> " + line); got != "" {
		t.Fatalf("an error before the typed line was accepted: %q", got)
	}
}

func TestPowerShellParseTriggerIsLimitedToPowerShellStarts(t *testing.T) {
	for _, screen := range []string{"SyntaxError: Unexpected token }", "ParserError: ordinary agent output"} {
		if mayBeRejected(screen) {
			t.Fatalf("main's POSIX predicate changed for %q", screen)
		}
		probe := &startProbe{anchor: startID}
		probe.typed(&typedStart{line: `. '/tmp/agent start.sh' && true '` + startID + `'`})
		if probe.mayBeRejected(screen) {
			t.Fatalf("a POSIX start would make an extra full-screen read for %q", screen)
		}
		probe.typed(&typedStart{line: powerShellStartLine(powerShellTestBash, `C:\start.sh`, startID)})
		if !probe.mayBeRejected(screen) {
			t.Fatalf("a PowerShell start did not recognize its parser error %q", screen)
		}
	}
	if !mayBeRejected("zsh: parse error near `done'") {
		t.Fatal("the existing POSIX parse-error predicate was lost")
	}
}

func TestTypeStartWindowsCmdIsRefusedBeforeFileOrInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		shells []string
	}{
		{"foreground", windowsPaneShellDecision(true, "", []string{"powershell.exe", "cmd.exe"}, "")},
		{"config", windowsPaneShellDecision(true, "", nil, `C:\Windows\System32\cmd.exe`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, _ := herdrNode(t)
			n.dir = t.TempDir()
			created := &host.Created{Pane: host.PaneRef{Kind: host.Herdr, ID: "w1:p2"}, SlotID: "w1:t2", SpaceID: "w1"}
			typed, err := n.typeStartMode(context.Background(), n.hosts.Get(host.Herdr).(*herdrHost), created, "w1", startID, "claude", false, tc.shells...)
			const want = "the Windows terminal must run PowerShell 7 (pwsh.exe); configure its default shell before starting an Agent"
			if err == nil || err.Error() != want || typed != nil {
				t.Fatalf("typed = %#v, err = %v, want %q", typed, err, want)
			}
			if left, _ := filepath.Glob(filepath.Join(n.dir, startScriptPrefix+"*")); len(left) != 0 {
				t.Fatalf("cmd.exe created a start file: %v", left)
			}
			if calls := f.trace("pane.send_input"); len(calls) != 0 {
				t.Fatalf("cmd.exe received pane input: %v", calls)
			}
		})
	}
}
