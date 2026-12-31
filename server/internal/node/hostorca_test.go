// This file is intentionally shard-untagged: it owns the package's single TestMain and the process-wide test harness
// (HOME isolation, child-mode dispatch and the partitioned re-execution). Every shard binary - including the empty
// shard and the agy/claude/larkgate/cursoracp/t3codebridge shards - must link that entrypoint, or those shards run
// without the isolation and child-mode handling the rest of the suite relies on. The host Orca tests in this file
// therefore compile in every shard too; the permanent node-shard guard forbids moving TestMain/init into a tagged file.

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/node/agentexec/t3code"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testhome"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Orca as the machine's engine (hostorca.go, engine.go), driven through the node's requests against a fake Orca
// runtime socket (orcarttest) and a fake process table. No test here talks to a real Orca.

// isolateNodeTestHome points HOME at a throw-away directory for the whole test binary so a test reaching the
// generated-config/hook installer can never rewrite the developer's real ~/.persona (the incident where a plain
// `go test ./internal/node/` replaced the live hook commands with the deleted go-build test binary). The
// partitioned run re-executes this binary with the marker set, so children reuse the parent's home instead of
// each making one. It deliberately does not fail the run on a leftover .persona: generated plugin files are
// expected in the sandbox, and CI already runs the suite under a temporary HOME (scripts/test/server_test_env.py).
func isolateNodeTestHome() (string, func()) {
	if h := os.Getenv(nodeTestHomeMarker); h != "" {
		return h, func() {}
	}
	// Resolve the Go paths under the real HOME before redirecting it: tests spawn `go build`, and an empty HOME
	// would lose the developer's GOENV/GOPROXY and caches (#5191).
	pinnedGo := testhome.PinnedGoEnv()
	dir := "/tmp"
	if _, err := os.Stat("/tmp"); err != nil {
		dir = os.TempDir()
	}
	home, err := os.MkdirTemp(dir, "persona-node-test-home-")
	if err != nil {
		panic(err)
	}
	codexhome.RemoveStaleTempDirs(dir, "cxbus", time.Now())
	// Homes left by killed runs (test timeout, SIGKILL) never reach the exit cleanup; sweep those older than a day.
	codexhome.RemoveStaleTempDirs(dir, "persona-node-test-home-", time.Now())
	if resolved, err := filepath.EvalSymlinks(home); err == nil {
		home = resolved
	}
	_ = os.Setenv(nodeTestHomeMarker, home)
	_ = os.Setenv("HOME", home)
	_ = os.Setenv("USERPROFILE", home) // Windows parity for the path helpers
	for k, v := range pinnedGo {
		_ = os.Setenv(k, v)
	}
	// Clear developer environment locators once in the top-level test process: partition children and re-executed
	// fake CLI child processes inherit nodeTestHomeMarker and keep whatever the node under test passes them.
	for _, k := range []string{
		"PERSONA_HOME", legacyEnv("PERSONA_HOME"), "CLAUDE_CONFIG_DIR", "CODEX_HOME",
		"ANTHROPIC_BASE_URL", "PERSONA_MANAGED_LAUNCHER_SETTINGS", "PERSONA_MANAGED_LAUNCHER_CONFIG",
		"PERSONA_CURSOR_HOME", "PERSONA_ASSISTANT", "PERSONA_SKILLS_DIR", "PERSONA_PLUGIN_SKILLS_DIR",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "ZDOTDIR",
	} {
		_ = os.Unsetenv(k)
	}
	return home, func() { _ = os.RemoveAll(home) }
}

// nodeTestHomeCleanup removes this process's throw-away home. Test helper processes (fake CLIs, adapters, plugins)
// call os.Exit from inside m.Run, which skips the cleanup TestMain runs after m.Run returns; exitNodeTest runs the
// closure first so those processes do not leave a persona-node-test-home-* directory behind (#40717). It is a no-op
// for partition/child processes that inherited the marker and reuse the parent's home.
var nodeTestHomeCleanup func()

func exitNodeTest(code int) {
	if nodeTestHomeCleanup != nil {
		nodeTestHomeCleanup()
	}
	os.Exit(code)
}

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && (os.Args[1] == "mcp" || os.Args[1] == "readonly-reports-mcp-test") {
		os.Exit(runReadonlyReportsMCP())
	}
	_, cleanupHome := isolateNodeTestHome()
	nodeTestHomeCleanup = cleanupHome
	code, done := nodeTestModes()
	if !done {
		// A plain run of the whole package: its tests in concurrent processes of this binary (partition_test.go, #5734).
		var ran bool
		if code, ran = runPartitioned(); !ran {
			code = nodeTestMain(m)
		}
	}
	code = codexhome.CheckTempFixtures(code, "", "cxbus")
	cleanupHome()
	os.Exit(code)
}

// nodeTestModes runs the test binary as one of the programs the tests start it as (a fake CLI, the runner, a plugin's
// program, the preflight's child) and readies what every process of it needs; done says it ran as one, code its exit.
func nodeTestModes() (code int, done bool) {
	// A native executable boundary for runStartFile's readonly launcher tests.
	// The start-helper child still enters the test harness; its probe and
	// receiver children act as a disposable Codex CLI without opening a TUI.
	if out := os.Getenv("NODE_TEST_READONLY_CLI_OUTPUT"); out != "" && len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.") {
		if len(os.Args) == 2 && os.Args[1] == "--help" {
			_ = os.WriteFile(out+".probed", []byte("yes"), 0o600)
			fmt.Print(os.Getenv("NODE_TEST_READONLY_CLI_HELP"))
		} else {
			data, _ := json.Marshal(os.Args[1:])
			if err := os.WriteFile(out, data, 0o600); err != nil {
				return 1, true
			}
		}
		return 0, true
	}
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "fixture"); err != nil {
			return 1, true
		}
		return 0, true
	}
	// The tests make, commit to and add worktrees to repositories of their own: none of that may reach the repository
	// this run was started from (`git bisect run` exports GIT_DIR; #13610).
	testhome.ClearGit()
	// No test moves a real shell into a systemd scope of the machine running it; agentscope_test.go sets its own.
	agentScopeSupport = func() (bool, int) { return false, 0 }
	// No test reads the agy processes running on the machine: none has a conversation open unless a test says so.
	agyBrainOpen = func(context.Context) (map[string][]int, bool) { return nil, true }
	if os.Getenv("NODE_TEST_TASK_TERMINAL_IDLE") == "1" {
		fmt.Println("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 0, true
	}
	if os.Getenv("NODE_TEST_LAUNCH") == "1" { // the real managed-launch path, before the test harness clears its environment
		if err := Launch(context.Background(), os.Args[2], os.Args[3:], ""); err != nil {
			panic(err)
		}
		return 0, true
	}
	if mode := os.Getenv("NODE_TEST_PLUGIN"); mode != "" { // the test binary as a plugin's program (plugins_test.go)
		runTestPlugin(mode)
	}
	if os.Getenv("PERSONA_TEST_CLAUDE_USAGE_CLI") == "1" { // fake Claude CLI before TestMain unsets CLAUDE_CONFIG_DIR
		runFakeClaudeUsageCLI()
		return 0, true
	}
	if os.Getenv("GO_WANT_FAKE_CURSOR_ACP") == "1" { // fake cursor-agent acp before TestMain unsets PERSONA_HOME
		runFakeCursorACPServer()
		exitNodeTest(0)
	}
	if os.Getenv("NODE_TEST_PREFLIGHT") == "1" { // the test binary as the preflight's child (preflight_test.go)
		// NODE_TEST_PREFLIGHT_SLOW: start that much later, as on a busy machine; NODE_TEST_PREFLIGHT_STARTED: a file
		// to write the time to once running, for a test that times the run without the start.
		if d, err := time.ParseDuration(os.Getenv("NODE_TEST_PREFLIGHT_SLOW")); err == nil {
			time.Sleep(d)
		}
		if f := os.Getenv("NODE_TEST_PREFLIGHT_STARTED"); f != "" {
			_ = os.WriteFile(f, []byte(time.Now().Format(time.RFC3339Nano)), 0o600)
		}
		PreflightChild(os.Args[1:], os.Stdout)
		return 0, true
	}
	return 0, false
}

// nodeTestMain readies the tests' stand-ins for the machine and runs them.
func nodeTestMain(m *testing.M) int {
	// Nor `node doctor` as the preflight's child: the test binary again, in that mode, given long enough to come up
	// under the whole server suite's load (#1110); only a child that never starts waits that long.
	preflightChildCmd = func(string) ([]string, []string) {
		self, _ := os.Executable()
		return []string{self}, []string{"NODE_TEST_PREFLIGHT=1"}
	}
	preflightStart = 30 * time.Second
	// A Codex the fake herdr starts or resumes never draws its input box, so each start would watch the full 8 s for
	// the update offer; the tests that show the offer show it at once, and a second still reads the screen a few times.
	codexStartupLook = time.Second
	// No test may reach the user's running Orca: the default metadata path points nowhere.
	os.Setenv("ORCA_USER_DATA_PATH", "/tmp/persona-test-no-orca")
	// Nor an Orca app installed on the developer's machine: Orca is not installed unless a test says so.
	orcaInstalled = func() (bool, string) { return false, "" }
	// Nor the user's book of Orca chats in the node's cache folder (orcabridge_book.go): kept in memory unless a test
	// gives it a file.
	orcaBookPath = func() string { return "" }
	// Nor the user's botmux: a node registers no botmux host unless a test gives it one.
	botmuxBin = func() string { return "" }
	// Nor the user's Tern or Rex: node.info skips external binary probing unless a test opts in.
	probeExtraEngines = false
	// Nor the user's gh outside the test's PATH (ghpath.go).
	ghFallbackDirs = func() []string { return nil }
	// Nor the user's Codex catalog: a model recovery on a Codex list runs no `codex debug models` (a test that wants
	// windows gives its own, assistant_fallback_window.go).
	codexDebugModels = func(context.Context, *Node, string) ([]byte, error) { return nil, errors.New("no codex in tests") }
	// Codex app-server usage probes are opt-in per Node (WithCodexUsageCLI); zero and New fixtures stay disconnected.
	claudeUsageCommand = func(context.Context, string, []string, []string, bool) (*exec.Cmd, error) {
		return nil, errors.New("no claude in tests")
	}
	// Nor the ChatGPT app's bundled codex: a test that wants one sets its own (codex_bundled_test.go).
	bundledCodexCLI = func() string { return "" }
	// Nor the user's Paseo: its home points nowhere (a test that wants one sets its own).
	os.Setenv("PASEO_HOME", "/tmp/persona-test-no-paseo")
	// Nor the user's Cindy: its home points nowhere (a test that wants one sets its own).
	os.Setenv("CINDY_HOME", "/tmp/persona-test-no-cindy")
	// Nor the user's T3 Code: its home points nowhere and its command line is not found (a test that wants one sets
	// its own).
	os.Setenv("T3CODE_HOME", "/tmp/persona-test-no-t3code")
	t3code.Bin = func() string { return "" }
	// Nor the user's login shell on macOS, where the account's bash or zsh decides the node's shell (loginShellProgram,
	// #16217): the fixtures write ~/.zshrc, so a developer whose login shell is bash would run them in a bash that
	// never reads it. zsh, as on most Macs; a test that wants another sets SHELL, or macLoginShell for an unset one.
	pinTestLoginShell()
	// Default both proxy detectors to empty so tests use their own system and login-shell proxy fixtures.
	detectSystemProxy = func(context.Context) systemProxy { return systemProxy{} }
	detectShellProxy = func(context.Context) shellProxy { return shellProxy{} }
	// Nor the user's herdr or herdr-core: their sockets point nowhere, and no session named in the environment picks
	// another. These tests run from inside a herdr pane, whose HERDR_SOCKET_PATH names the user's running server, and
	// the tests that build a node's default hosts (engineHostsFor) pinged it, listed its Agents and subscribed to its
	// events (#13549); without it the default socket is the one under the real home. A test that wants a herdr gives its
	// client the fake's socket.
	os.Setenv("HERDR_SOCKET_PATH", noHerdrSocket)
	os.Unsetenv("HERDR_SESSION")
	os.Setenv("HC_SOCKET", noHerdrCoreSocket)
	os.Unsetenv("HC_SESSION")
	// Nor the user's login shell: herdr's panes run zsh, whatever the machine's is (a test that wants another sets it).
	herdrPaneShell = func() string { return "/bin/zsh" }
	// Nor the user's herdr config on Windows, where a restored pane's shell is its [terminal] default_shell
	// (herdrstart_windows.go): a restored pane runs herdrPaneShell's shell, as on macOS and Linux. A test that wants
	// Windows' sets it (withWindowsRestore).
	herdrRestoreShells = func(string) []string { return []string{herdrPaneShell()} }
	return m.Run()
}

// The claude terminals are live sessions, each named by its claude process's sessions/<pid>.json (found by the pane key
// in its environment); a terminal whose claude exited (Orca still says claude), a shell and another machine's terminal
// are not; spaces are worktrees named by branch, slots their tabs; states come from worktree.ps (waiting → blocked).
func TestOrcaListsClaudeTerminals(t *testing.T) {
	n, f, o, procs, home := orcaNode(t)
	for _, id := range []string{sidA, sidB, sidC} {
		writeTranscript(t, home, orcaCwd, id, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	}
	writeClaudePID(t, home, 4242, sidA)
	writeClaudePID(t, home, 4343, sidB)
	writeClaudePID(t, home, 4444, sidC)
	remote := orcaTerm("term_r", "tabR", "leafR", "claude")
	remote["executionHostId"] = "ssh-test-host"
	o.SetTerminals(
		orcaTerm("term_1", "tab1", "leaf1", "claude"),
		orcaTerm("term_2", "tab1", "leaf2", "claude"),
		orcaTerm("term_3", "tab2", "leaf3", "claude"), // no row yet: unknown
		orcaTerm("term_4", "tab2", "leaf4", "claude"), // its claude exited
		orcaTerm("term_5", "tab3", "leaf5", ""),       // a shell
		remote,
	)
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "claude", "working"),
		orcarttest.Agent("tab1:leaf2", "claude", "waiting"),
		orcarttest.Agent("tab2:leaf4", "claude", "done"),
	))
	procs.set("tab1:leaf1", orca.NewProc(4242, "claude", "", time.Time{}, ""))
	procs.set("tab1:leaf2", orca.NewProc(4343, "claude", "", time.Time{}, ""))
	procs.set("tab2:leaf3", orca.NewProc(4444, "claude", "", time.Time{}, ""))
	procs.set("tabR:leafR", orca.NewProc(4545, "claude", "", time.Time{}, "")) // cannot happen, but must not matter

	list := listSessions(t, n)
	m := byID(list)
	a, b, c := m[sidA], m[sidB], m[sidC]
	if a.PaneID != "orca:tab1:leaf1" || a.Status != proto.StatusWorking || a.SpaceKind != host.Orca ||
		a.SpaceID != "repo::"+orcaCwd || a.SpaceName != "feature-x" || a.SpaceIndex != 1 || a.SlotID != "tab1" ||
		a.SlotName != "tab tab1" || a.SlotIndex != 1 {
		t.Errorf("term_1: %+v", a)
	}
	if b.PaneID != "orca:tab1:leaf2" || b.Status != proto.StatusBlocked {
		t.Errorf("term_2: %+v", b)
	}
	if c.PaneID != "orca:tab2:leaf3" || c.Status != proto.StatusUnknown || c.SlotIndex != 2 {
		t.Errorf("term_3: %+v", c)
	}
	live := 0
	for _, s := range list {
		if s.PaneID != "" {
			live++
		}
	}
	if live != 3 {
		t.Errorf("%d live sessions: %v", live, ids(list))
	}
	// Listing reads; it neither types nor reads screens: only the claude without a row is asked about (Orca's own
	// reading of the terminal, the state when its hooks have none); herdr is not asked.
	if tr := o.Trace(); strings.Join(tr, "|") != `terminal.agentStatus {"terminal":"term_3"}` {
		t.Errorf("orca calls beyond listing: %v", tr)
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
	if tr := f.trace(); len(tr) != 0 {
		t.Errorf("herdr called: %v", tr)
	}
}

// A send reads the plain screen once (a dialog refuses it; text in Claude's box would be probed first:
// hostorca_sendbox_test.go), checks the claude is in front, pastes the text (our own bracketed paste, no enter), checks
// again and submits with a separate carriage return; nothing after.
func TestOrcaSendChecksForADialogThenPrompts(t *testing.T) {
	n, o, _ := orcaSession(t)
	n.claudeTiming.Grace = 50 * time.Millisecond
	o.SetScreen("term_1", orcaClaudeScreen(orcaManualFooter))
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond) // past the grace: nothing colored to check, no enter pressed after
	assertTrace(t, o.Trace(), []string{
		`terminal.read {"screen":true,"terminal":"term_1"}`,
		`terminal.agentStatus {"terminal":"term_1"}`,
		orcarttest.SendCall("term_1", map[string]any{"text": "\x1b[200~hello\x1b[201~"}),
		`terminal.agentStatus {"terminal":"term_1"}`,
		orcarttest.SendCall("term_1", map[string]any{"text": "\r"}),
	})
	if w := o.Writes(); len(w) != 2 || w[0].Enter || w[0].Pasted || w[1].Text != "\r" {
		t.Errorf("writes %+v", w)
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}

	o.Reset()
	o.SetScreen("term_1", "Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n")
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, _ := refusalOf(t, err); code != "dialog_open" {
		t.Fatalf("send into a dialog: %v", err)
	}
	if tr := o.Trace("terminal.send"); len(tr) != 0 {
		t.Errorf("typed into a dialog: %v", tr)
	}
}

func TestOrcaSendsToForegroundTraeCLI(t *testing.T) {
	for _, executable := range []string{"traecli", "traex"} {
		t.Run(executable, func(t *testing.T) {
			n, _, o, procs, home := orcaNode(t)
			const pane = "tab1:leaf1"
			command := "/opt/bin/" + executable
			pid := os.Getpid() // the writer lock must name a live process owned by this user
			writeTraexOwner(t, home, threadMain, pid)
			traexCache.Lock()
			previous, present := traexCache.panes[pid]
			traexCache.panes[pid] = "orca:" + pane
			traexCache.Unlock()
			t.Cleanup(func() {
				traexCache.Lock()
				defer traexCache.Unlock()
				if present {
					traexCache.panes[pid] = previous
				} else {
					delete(traexCache.panes, pid)
				}
			})
			o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", traexAgent))
			o.SetScreen("term_1", "› Ask Codex to do anything\n")
			setProcess := func(state string) {
				args := fmt.Sprintf("%d %s 01:00 %s", pid, state, command)
				env := fmt.Sprintf("%d %s ORCA_PANE_KEY=%s", pid, command, pane)
				procs.set(pane, orca.ParsePSEnv(env, orca.ParsePSArgs(args, time.Now()), nil)[pane]...)
			}
			setProcess("S+")
			if s := byID(listSessions(t, n))[threadMain]; s.Agent != traexAgent || s.PaneID != "orca:"+pane {
				t.Fatalf("TRAE CLI conversation is not bound to its terminal: %+v", s)
			}
			o.Reset()

			req := map[string]any{"session_id": threadMain, "text": "hello"}
			if _, err := request(t, n, "session.send", req); err != nil {
				t.Fatalf("send to foreground TRAE CLI: %v", err)
			}
			if writes := o.Writes(); len(writes) != 2 || writes[0].Text != "\x1b[200~hello\x1b[201~" || writes[1].Text != "\r" {
				t.Fatalf("expected a bracketed paste and a separate submit, got %+v", writes)
			}

			o.Reset()
			setProcess("S") // the same process and pane still exist, but TRAE CLI no longer owns the foreground group
			if _, err := request(t, n, "session.send", req); err == nil {
				t.Fatal("the background TRAE CLI process accepted a send")
			} else if code, data := refusalOf(t, err); code != "not_delivered" || data["delivered"] != "none" {
				t.Fatalf("expected a refusal before typing, got %v", err)
			}
			if writes := o.Writes(); len(writes) != 0 {
				t.Fatalf("wrote into the terminal without TRAE CLI in front: %+v", writes)
			}
		})
	}
}

// A foreground agy in an Orca terminal is an agy pane (#16531). Persona's own hook names its conversation (the only
// source on macOS, which has no presence lock to read), so the companion's agy-<conversation> row merges into the
// pane's, and a message or an interrupt for it goes to the terminal instead of being refused as agy_in_terminal while
// that agy holds the conversation's presence lock. A background agy is no agent pane.
func TestOrcaSendsToForegroundAgy(t *testing.T) {
	n, _, o, procs, _ := orcaNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	const pane, pid, command = "tab1:leaf1", 4646, "/usr/local/bin/agy"
	paneID := "orca:" + pane
	oldPresence := agyPresenceOf
	agyPresenceOf = func(context.Context, int) string { return "" } // the hook alone names the conversation
	t.Cleanup(func() { agyPresenceOf = oldPresence })
	withAgyPresenceHooks(t, func(path string) agyLockState {
		if filepath.Base(path) == agyTestID+".lock" {
			return agyLockHeld // the terminal's agy has the conversation open
		}
		return agyLockMissing
	}, nil)
	acpRow := "agy-" + agyTestID
	n.runtimes = newRuntimeRegistry()
	companion := n.runtimes.add(nil) // a call that reached it would fail: it has no peer
	readyAs(companion, agyAgent, "")
	n.runtimes.setSessions(companion, []proto.Session{{SessionID: acpRow, Agent: agyAgent, Cwd: orcaCwd, Status: proto.StatusIdle}})
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":"<USER_REQUEST>\nFix the auth bug\n</USER_REQUEST>"}`+"\n")
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", ""))
	o.SetScreen("term_1", "> \n")
	setProcess := func(state string) {
		args := fmt.Sprintf("%d %s 01:00 %s", pid, state, command)
		env := fmt.Sprintf("%d %s ORCA_PANE_KEY=%s", pid, command, pane)
		procs.set(pane, orca.ParsePSEnv(env, orca.ParsePSArgs(args, time.Now()), nil)[pane]...)
	}
	setProcess("S+")
	if r := n.hookReport(paneID, "PreInvocation", agyTestID); r["ok"] != true {
		t.Fatalf("hook report refused: %v", r)
	}
	n.mu.Lock() // older than panes.AgyReportGrace: only a pane listed as running agy keeps it
	seedAgyReport(n, paneID, panes.NewAgyReport(agyTestID, "", "PreInvocation", time.Now().Add(-time.Minute)))
	n.mu.Unlock()

	paneRow := otherSession(host.Agent{Agent: agyAgent, PaneID: paneID})
	var agyRows []string
	for _, s := range listSessions(t, n) {
		if s.Agent == agyAgent {
			agyRows = append(agyRows, s.SessionID+"@"+s.PaneID)
		}
	}
	if len(agyRows) != 1 || agyRows[0] != paneRow+"@"+paneID {
		t.Fatalf("agy rows %v, want the Orca pane's %s alone", agyRows, paneRow)
	}

	// The terminal plays agy: the submit appends the typed message to its conversation.
	o.Handle("terminal.send", func(p map[string]any) any {
		text, _ := p["text"].(string)
		if text == "\r" {
			line := fmt.Sprintf(`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>\nhello from the phone\n</USER_REQUEST>"}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))
			f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				return orcarttest.Fail{Code: "test_write_failed"}
			}
			_, err = f.WriteString(line)
			if cerr := f.Close(); err != nil || cerr != nil {
				return orcarttest.Fail{Code: "test_write_failed"}
			}
		}
		return map[string]any{"send": map[string]any{"handle": p["terminal"], "accepted": true, "bytesWritten": len(text)}}
	})
	o.Reset()
	if _, err := request(t, n, "session.send", map[string]any{"session_id": acpRow, "text": "hello from the phone"}); err != nil {
		t.Fatalf("send to a conversation an Orca terminal's agy has open: %v", err)
	}
	if _, err := request(t, n, "session.interrupt", map[string]any{"session_id": acpRow}); err != nil {
		t.Fatalf("interrupt of a conversation an Orca terminal's agy has open: %v", err)
	}
	writes := o.Writes()
	if len(writes) != 3 || writes[0].Text != pasteStart+"hello from the phone"+pasteEnd || writes[1].Text != "\r" ||
		writes[2].Text != "\x1b" {
		t.Fatalf("expected a bracketed paste, a separate submit and an escape in the terminal, got %+v", writes)
	}

	// The same agy, no longer in its terminal's foreground group: refused with nothing typed (by the pane's own check
	// while the last list still has the pane, else as a conversation a terminal holds).
	setProcess("S")
	o.Reset()
	if _, err := request(t, n, "session.send", map[string]any{"session_id": acpRow, "text": "again"}); err == nil {
		t.Fatal("a background agy's conversation took a message")
	} else if code, data := refusalOf(t, err); code != "not_delivered" && code != codeAgyInTerminal || data["delivered"] != "none" {
		t.Fatalf("expected a refusal before typing, got %v", err)
	}
	if writes := o.Writes(); len(writes) != 0 {
		t.Fatalf("wrote into the terminal without agy in front: %+v", writes)
	}
}

// Orca turning the input down (nothing written) is a refusal the app can retry: a permission dialog is dialog_open,
// no agent in front / a gone or read-only terminal is not_delivered.
func TestOrcaSendRefusedByOrca(t *testing.T) {
	n, o, _ := orcaSession(t)
	o.SetScreen("term_1", "❯ \n")
	for _, c := range []struct {
		answer any
		code   string
	}{
		{map[string]any{"send": map[string]any{"accepted": false, "bytesWritten": 0, "refusedReason": "permission"}}, "dialog_open"},
		{map[string]any{"send": map[string]any{"accepted": false, "bytesWritten": 0, "refusedReason": "no-agent"}}, "not_delivered"},
		{orcarttest.Fail{Code: "terminal_not_writable"}, "not_delivered"},
	} {
		o.Handle("terminal.send", func(map[string]any) any { return c.answer })
		_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
		if got, data := refusalOf(t, err); got != c.code || data["delivered"] != "none" {
			t.Errorf("%v: %v %v", c.answer, got, data)
		}
	}
	// An error that leaves open whether Orca wrote: not a clean refusal.
	o.Handle("terminal.send", func(map[string]any) any { return orcarttest.Fail{Code: "runtime_error"} })
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	var re *rpc.Error
	if err == nil || errors.As(err, &re) && re.Code == "not_delivered" {
		t.Errorf("runtime_error: %v", err)
	}
}

// The claude exited and the pane is back at its shell (Orca may still name claude): the shell does not get the
// message as a command — refused before anything is typed, and the session is no longer live.
func TestOrcaSendAfterTheAgentExited(t *testing.T) {
	pid, exit := idleTerminalTestProcess(t)
	n, o, procs := orcaSessionWithPID(t, pid)
	o.SetScreen("term_1", "$ \n")
	exit()
	procs.set("tab1:leaf1")
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "rm -rf build"})
	if code, _ := refusalOf(t, err); code != "not_delivered" {
		t.Fatalf("send to an exited agent: %v", err)
	}
	if tr := o.Trace("terminal.send"); len(tr) != 0 {
		t.Errorf("typed: %v", tr)
	}
	staleScan(n.hosts.Get(host.Orca).(*orcaHost))
	if m := byID(listSessions(t, n)); m[sidA].PaneID != "" {
		t.Errorf("an exited agent still listed live: %+v", m[sidA])
	}
}

// Keys go as their bytes, one write each; text is typed as is, then its keys; an unknown key is refused before
// anything is pressed.
func TestOrcaKeysAndText(t *testing.T) {
	n, o, _ := orcaSession(t)
	if _, err := request(t, n, "session.keys", map[string]any{"session_id": sidA, "keys": []string{"esc", "shift+tab", "ctrl+u", "up"}}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, o.Trace(), []string{
		orcarttest.SendCall("term_1", map[string]any{"text": "\x1b"}),
		orcarttest.SendCall("term_1", map[string]any{"text": "\x1b[Z"}),
		orcarttest.SendCall("term_1", map[string]any{"text": "\x15"}),
		orcarttest.SendCall("term_1", map[string]any{"text": "\x1b[A"}),
	})
	o.Reset()
	if _, err := request(t, n, "session.keys", map[string]any{"session_id": sidA, "text": "yes please", "keys": []string{"enter"}}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, o.Trace(), []string{
		`terminal.agentStatus {"terminal":"term_1"}`,
		orcarttest.SendCall("term_1", map[string]any{"text": "yes please"}),
		orcarttest.SendCall("term_1", map[string]any{"text": "\r"}),
	})
	o.Reset()
	if _, err := request(t, n, "session.keys", map[string]any{"session_id": sidA, "keys": []string{"enter", "hyper+q"}}); err == nil {
		t.Error("an unknown key was taken")
	}
	if tr := o.Trace(); len(tr) != 0 {
		t.Errorf("pressed before refusing: %v", tr)
	}
	for k, want := range map[string]string{"enter": "\r", "backspace": "\x7f", "ctrl+c": "\x03", "tab": "\t", "1": "1",
		"y": "y", "down": "\x1b[B", "space": " "} {
		if got, ok := orcaKeyBytes(k); !ok || got != want {
			t.Errorf("%s = %q", k, got)
		}
	}
}

// A colored screen read gets the plain rows (CRLF-ended like colored ones); "recent" asks for Orca's output tail
// first (hostorca_launch.go), and reads the screen when Orca answers with the screen (nothing above it).
func TestOrcaScreenIsPlain(t *testing.T) {
	n, o, _ := orcaSession(t)
	o.SetScreen("term_1", "line one\nline two\n")
	res, err := request(t, n, "session.screen", map[string]any{"session_id": sidA, "format": "ansi"})
	if err != nil {
		t.Fatal(err)
	}
	if res["text"] != "line one\r\nline two\r\n" || res["status"] != proto.StatusDone {
		t.Errorf("screen = %q", res)
	}
	if _, err := request(t, n, "session.screen", map[string]any{"session_id": sidA, "source": "recent", "lines": 500}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, o.Trace(), []string{
		`terminal.read {"screen":true,"terminal":"term_1"}`,
		`terminal.read {"limit":750,"terminal":"term_1"}`,
		`terminal.read {"screen":true,"terminal":"term_1"}`,
	})
	if _, err := request(t, n, "terminal.watch", map[string]any{"session_id": sidA}); err == nil ||
		!strings.HasPrefix(err.Error(), "unsupported") {
		t.Errorf("terminal.watch = %v", err)
	}
}

// A handle Orca no longer knows (the terminal came back under a new one) is looked up again by the pane key.
func TestOrcaStaleHandle(t *testing.T) {
	n, o, _ := orcaSession(t)
	o.SetTerminals(orcaTerm("term_1b", "tab1", "leaf1", "claude"))
	o.SetScreen("term_1b", "hi\n")
	res, err := request(t, n, "session.screen", map[string]any{"session_id": sidA})
	if err != nil || res["text"] != "hi\n" {
		t.Fatalf("screen = %v, %v", res, err)
	}
	assertTrace(t, o.Trace("terminal.read"), []string{
		`terminal.read {"screen":true,"terminal":"term_1"}`,
		`terminal.read {"screen":true,"terminal":"term_1b"}`,
	})
}

// session.close: ctrl+c twice, then terminal.close (Orca closes the pane, its tab when it was the only one). A
// terminal already gone counts as closed.
func TestOrcaClose(t *testing.T) {
	n, o, _ := orcaSession(t)
	if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, o.Trace(), []string{
		orcarttest.SendCall("term_1", map[string]any{"text": "\x03"}),
		orcarttest.SendCall("term_1", map[string]any{"text": "\x03"}),
		`terminal.close {"terminal":"term_1"}`,
	})

	n, o, _ = orcaSession(t)
	o.SetTerminals() // gone before the close
	if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err != nil {
		t.Errorf("close of a gone terminal: %v", err)
	}
	if tr := o.Trace("terminal.close"); len(tr) != 0 {
		t.Errorf("closed a terminal that is not there: %v", tr)
	}
}

// Container and Agent renames use different runtime operations and exact scoped identities.
func TestOrcaRenameTargetsTheWorktreeOrAgent(t *testing.T) {
	n, o, _ := orcaSession(t)
	if _, err := request(t, n, "worktree.rename", map[string]any{"kind": "orca", "workspace_id": "repo::" + orcaCwd, "name": "  Backend work  "}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, o.Trace("worktree.set"), []string{`worktree.set {"displayName":"Backend work","worktree":"id:repo::` + orcaCwd + `"}`})
	if len(o.Trace("terminal.rename", "terminal.send")) != 0 {
		t.Fatal("renaming a worktree touched its Agent")
	}
	o.Reset()
	if _, err := request(t, n, "session.rename", map[string]any{"session_id": sidA, "tab_name": "Agent review"}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, o.Trace("terminal.rename"), []string{`terminal.rename {"terminal":"term_1","title":"Agent review"}`})
	if len(o.Trace("worktree.set")) != 0 {
		t.Fatal("renaming an Agent touched its worktree")
	}
	o.Reset()
	for _, body := range []map[string]any{
		{"kind": "orca", "workspace_id": "missing", "name": "Other"},
		{"kind": "orca", "workspace_id": "repo::" + orcaCwd, "name": " "},
		{"kind": "orca", "workspace_id": "repo::" + orcaCwd, "name": strings.Repeat("x", maxLabel+1)},
	} {
		if _, err := request(t, n, "worktree.rename", body); err == nil {
			t.Fatal("invalid worktree rename accepted")
		}
	}
	o.SetTerminals()
	if _, err := request(t, n, "session.rename", map[string]any{"session_id": sidA, "tab_name": "Gone"}); err == nil {
		t.Fatal("renamed a missing terminal")
	}
	if len(o.Trace("worktree.set", "terminal.rename", "terminal.send")) != 0 {
		t.Fatal("a refused rename reached another target")
	}
}

// Orca not running (no metadata, or its socket gone): no sessions at once, nothing logged, the refresh succeeds.
func TestOrcaAbsentOrGone(t *testing.T) {
	n, _, o, procs, home := orcaNode(t)
	writeClaudePID(t, home, 4242, sidB)
	writeTranscript(t, home, orcaCwd, sidB, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "claude"))
	procs.set("tab1:leaf1", orca.NewProc(4242, "claude", "", time.Time{}, ""))
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agent(sidB); !ok {
		t.Fatal("Orca's session not found")
	}
	o.Stop()
	time.Sleep(time.Second) // past the failed list kept for Agents
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agent(sidB); ok {
		t.Error("Orca quit, its session is still live")
	}

	var logged []string
	var mu sync.Mutex
	c := &orcart.Client{MetaPath: "/tmp/persona-no-such-dir/orca-runtime.json", Log: func(format string, args ...any) {
		mu.Lock()
		logged = append(logged, fmt.Sprintf(format, args...))
		mu.Unlock()
	}}
	h := newOrcaHost(c)
	h.scan = procs.scan
	n.hosts.Set(h)
	start := time.Now()
	for range 3 {
		if err := n.refreshHosts(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("3 refreshes took %s", took)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logged) != 0 {
		t.Errorf("logged %q", logged)
	}
}

// Orca pushes nothing on its socket: with Orca as the engine no change stream starts, and the poll takes a snapshot
// every second (not herdr's slow snapshot, which relies on its events).
func TestOrcaPollsEverySecond(t *testing.T) {
	n, _, o, _, _ := orcaNode(t)
	_, stop := pollNode(t, n)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	n.watchEngine(ctx)
	time.Sleep(3200 * time.Millisecond)
	stop()
	if got := o.Count("terminal.list"); got < 3 {
		t.Errorf("%d snapshots in 3 s", got)
	}
	if n.events.isLive() {
		t.Error("a change stream counts as live for Orca")
	}
}

// engine.use orca swaps the hosts for Orca's and lists its sessions; back to herdr drops them.
func TestOrcaEngineUse(t *testing.T) {
	n, _, home := herdrNode(t)
	o := orcarttest.New(t)
	t.Setenv("ORCA_USER_DATA_PATH", filepath.Dir(o.MetaPath))
	writeClaudePID(t, home, 4242, sidB)
	writeTranscript(t, home, orcaCwd, sidB, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "claude"))
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "", orcarttest.Agent("tab1:leaf1", "claude", "working")))
	procs := &fakeProcs{}
	procs.set("tab1:leaf1", orca.NewProc(4242, "claude", "", time.Time{}, ""))
	old := orcaScan
	orcaScan = procs.scan
	t.Cleanup(func() { orcaScan = old })
	if _, err := request(t, n, "engine.use", map[string]any{"engine": "orca"}); err != nil {
		t.Fatal(err)
	}
	h, ok := n.hosts.Get(host.Orca).(*orcaHost)
	if !ok || len(n.hosts.All()) != 2 || n.hosts.All()[1].Kind() != host.Tmux {
		t.Fatalf("hosts %v", hostKinds(n))
	}
	if m := byID(listSessions(t, n)); m[sidB].PaneID != "orca:tab1:leaf1" || m[sidB].Status != proto.StatusWorking ||
		m[sidB].SpaceName != "orcaproj" {
		t.Errorf("sessions %v", m)
	}
	if n.defaultHost() != host.Host(h) {
		t.Error("Orca is not the default host")
	}
	if _, err := request(t, n, "engine.use", map[string]any{"engine": "herdr"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agent(sidB); ok {
		t.Error("Orca's session kept after switching back")
	}
}

// Text goes in only when an agent is in front: Orca writes anything else raw into whatever is there (a shell would run
// it). Not in front — our scan finds none (suspended, background, nested: TestOrcaProcessParsing), or the scan failed
// — is refused before anything is typed, for prompts, typed text and keys that type; enter / esc / ctrl+c still go
// (a stuck pane can be interrupted and closed). Orca's own "no agent" is not a refusal (TestOrcaSendsWhileClaudeHas
// BackgroundTasks).
func TestOrcaRefusesTextWithoutAnAgentInFront(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(o *orcarttest.Fake, p *fakeProcs)
	}{
		{"no agent process in front", func(_ *orcarttest.Fake, p *fakeProcs) { p.set("tab1:leaf1") }},
		{"the process scan failed", func(_ *orcarttest.Fake, p *fakeProcs) {
			p.mu.Lock()
			p.err = errors.New("ps: exit status 1")
			p.mu.Unlock()
		}},
	} {
		n, o, procs := orcaSession(t)
		o.SetScreen("term_1", "❯ \n")
		c.setup(o, procs)
		for _, req := range []map[string]any{
			{"session_id": sidA, "text": "rm -rf build"},
		} {
			_, err := request(t, n, "session.send", req)
			if code, data := refusalOf(t, err); code != "not_delivered" || data["delivered"] != "none" {
				t.Errorf("%s: send: %v", c.name, err)
			}
		}
		for _, req := range []map[string]any{
			{"session_id": sidA, "text": "yes", "keys": []string{"enter"}},
			{"session_id": sidA, "keys": []string{"y"}},
		} {
			if _, err := request(t, n, "session.keys", req); err == nil {
				t.Errorf("%s: keys %v went in", c.name, req)
			}
		}
		if w := o.Writes(); len(w) != 0 {
			t.Errorf("%s: wrote %+v", c.name, w)
		}
		if _, err := request(t, n, "session.keys", map[string]any{"session_id": sidA, "keys": []string{"ctrl+c"}}); err != nil {
			t.Errorf("%s: ctrl+c: %v", c.name, err)
		}
		if w := o.Writes(); len(w) != 1 || w[0].Text != "\x03" {
			t.Errorf("%s: ctrl+c writes %+v", c.name, w)
		}
	}
}

// A permission dialog in front (Orca's agentStatus): a prompt would answer it — refused as dialog_open; the dialog's
// own answer keys go through.
func TestOrcaPermissionDialog(t *testing.T) {
	n, o, _ := orcaSession(t)
	o.SetScreen("term_1", "❯ \n") // our screen check sees nothing: Orca knows better
	o.SetAgentStatus("term_1", true, "permission")
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, data := refusalOf(t, err); code != "dialog_open" || data["delivered"] != "none" {
		t.Fatalf("prompt into a permission dialog: %v", err)
	}
	if _, err := request(t, n, "session.keys", map[string]any{"session_id": sidA, "keys": []string{"1"}}); err != nil {
		t.Fatalf("answer key: %v", err)
	}
	if w := o.Writes(); len(w) != 1 || w[0].Text != "1" {
		t.Errorf("writes %+v", w)
	}
}

// The terminal behind the pane gets another process between the check that an agent is in front and the write (a new
// incarnation): the write, fenced to the process that was checked, is refused, nothing typed — it is not retried
// against the new one.
func TestOrcaNewIncarnationRefusesWrites(t *testing.T) {
	n, o, _ := orcaSession(t)
	o.SetScreen("term_1", "❯ \n")
	o.Handle("terminal.agentStatus", func(map[string]any) any {
		t2 := orcaTerm("term_1", "tab1", "leaf1", "claude")
		t2["incarnationId"] = "inc-new"
		o.SetTerminals(t2)
		return map[string]any{"agentStatus": map[string]any{"handle": "term_1", "isRunningAgent": true, "status": nil}}
	})
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, _ := refusalOf(t, err); code != "not_delivered" {
		t.Fatalf("send to a replaced process: %v", err)
	}
	if w := o.Writes(); len(w) != 0 {
		t.Errorf("wrote %+v", w)
	}
	// A read follows the pane to its new process.
	o.SetScreen("term_1", "new\n")
	if res, err := request(t, n, "session.screen", map[string]any{"session_id": sidA}); err != nil || res["text"] != "new\n" {
		t.Errorf("read after the change: %v %v", res, err)
	}
}

// A multi-line message goes in whole: one bracketed paste (its newlines stay in the input instead of each
// submitting, which Orca's raw path for a fresh agent would do), an ESC inside it made inert, then one carriage return.
func TestOrcaMultiLinePrompt(t *testing.T) {
	n, o, _ := orcaSession(t)
	o.SetScreen("term_1", "❯ \n")
	text := "first line\nsecond \x1b[201~ line\nthird"
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": text}); err != nil {
		t.Fatal(err)
	}
	w := o.Writes()
	if len(w) != 2 || w[0].Text != "\x1b[200~first line\nsecond <ESC>[201~ line\nthird\x1b[201~" || w[0].Enter || w[1].Text != "\r" {
		t.Errorf("writes %+v", w)
	}
	if strings.Count(w[0].Text, "\x1b") != 2 {
		t.Errorf("an ESC from the text reached the terminal: %q", w[0].Text)
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
}

// Once the paste went in, a failure (the submit refused, the agent no longer in front) leaves the text possibly in
// the input: delivered unknown, not a clean refusal.
func TestOrcaPromptSubmitFails(t *testing.T) {
	for _, name := range []string{"submit refused", "agent gone before the submit"} {
		n, o, procs := orcaSession(t)
		o.SetScreen("term_1", "❯ \n")
		o.Handle("terminal.send", func(p map[string]any) any {
			if p["text"] == "\r" {
				return orcarttest.Fail{Code: "terminal_not_writable"}
			}
			if name == "agent gone before the submit" {
				o.SetAgentStatus("term_1", false, "")
				procs.set("tab1:leaf1")
			}
			return map[string]any{"send": map[string]any{"handle": "term_1", "accepted": true, "bytesWritten": 10}}
		})
		_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
		var re *rpc.Error
		if !errors.As(err, &re) || !maybeDelivered(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A session that is not running that Orca does not resume (no Claude transcript) is refused, nothing typed, with a
// reason: its claude not in front when its pane is still there (suspended), else not running — not "unsupported".
// A message to a stopped agent is refused (#4754); the user's Resume (session.start) brings back a Claude session
// whose pane is gone on Orca (#5548), and on Herdr App as herdr does (#2532).
func TestNotRunningOnAnEngineWithoutResume(t *testing.T) {
	knownProbes(t, "claude-gpt")
	pid, exit := idleTerminalTestProcess(t)
	n, o, procs := orcaSessionWithPID(t, pid)
	n.claudeStart, n.claudeReady = 200*time.Millisecond, 200*time.Millisecond
	exit()
	procs.set("tab1:leaf1") // suspended: no claude in front
	staleScan(n.hosts.Get(host.Orca).(*orcaHost))
	listSessions(t, n)
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, data := refusalOf(t, err); code != "agent_not_in_front" || data["delivered"] != "none" {
		t.Fatalf("suspended: %v", err)
	}
	if !strings.Contains(err.Error(), "不在前台") {
		t.Errorf("message %q", err)
	}
	if w := o.Writes(); len(w) != 0 {
		t.Errorf("wrote %+v", w)
	}
	o.SetTerminals() // the terminal closed: a message is refused, Resume brings it back in a new one with its launcher
	st := recordtest.Of(n.state, sidA)
	st.Launcher = "claude-gpt"
	recordtest.Set(n.state, sidA, st)
	_, err = request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, _ := refusalOf(t, err); code != agentStopped {
		t.Fatalf("a message to a stopped agent: %v", err)
	}
	starts := orcaTypedStarts(o)
	_, err = request(t, n, "session.start", map[string]any{"resume_session_id": sidA})
	if s := strings.Join(starts(), "\n"); !strings.Contains(s, "--resume "+sidA) || !strings.Contains(s, "claude-gpt") {
		t.Fatalf("gone: not resumed with its launcher; calls %v; start error: %v", o.Trace(), err)
	}
	const unknown = "0e000000-0000-4000-8000-0000000000ff" // no Claude transcript: not Orca's to resume
	_, err = request(t, n, "session.send", map[string]any{"session_id": unknown, "text": "hello"})
	if code, data := refusalOf(t, err); code != "not_running" || data["delivered"] != "none" || !strings.Contains(err.Error(), "Orca") {
		t.Fatalf("no transcript: %v", err)
	}
	const cx = "0e000000-0000-4000-8000-0000000000fe" // a Codex Persona started, exited: its rollout is no Claude transcript
	writeRollout(t, n.home, cx, orcaCwd, time.Now(), time.Now().Add(-time.Minute))
	recordtest.Set(n.state, cx, recordtest.Row{Launcher: "codex", Cwd: orcaCwd})
	o.Reset()
	_, err = request(t, n, "session.send", map[string]any{"session_id": cx, "text": "hello"})
	if code, _ := refusalOf(t, err); code != agentStopped {
		t.Fatalf("codex: %v", err)
	}
	if c := o.Trace("terminal.create", "terminal.send"); len(c) != 0 {
		t.Errorf("codex resumed in Orca: %v", c)
	}

	// Herdr App resumes it as herdr does (#2532): a new tab, its launcher with --resume through the start file.
	herdrPID, exitHerdr := idleTerminalTestProcess(t)
	hn, hc := hcSessionWithPID(t, herdrPID)
	hn.claudeStart, hn.claudeReady = 200*time.Millisecond, 200*time.Millisecond // the fake shell never runs claude
	hc.doc = appDoc(hcCwd)
	var typed string
	hc.handle("terminal.send", func(p map[string]any) any {
		typed, _ = startFileCommand(str(p["text"]))
		return map[string]any{}
	})
	exitHerdr()
	hc.setTerminals()
	listSessions(t, hn)
	_, err = request(t, hn, "session.start", map[string]any{"resume_session_id": sidA})
	if isRefusal(err, "not_running") {
		t.Fatalf("herdr-core: %v", err)
	}
	if r := hc.trace("terminal.run"); len(r) != 1 || !strings.Contains(typed, "--resume "+sidA) {
		t.Fatalf("herdr-core: not resumed in a new tab: runs %v, typed %q (%v)", r, typed, err)
	}
}

// States: a pane without a worktree.ps row takes Orca's agentStatus (working / permission → blocked / idle → done);
// a row older than the pane's agent process is the previous agent's and does not count.
func TestOrcaStatusFallbackAndStaleRows(t *testing.T) {
	n, _, o, procs, home := orcaNode(t)
	writeTranscript(t, home, orcaCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeTranscript(t, home, orcaCwd, sidB, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, 4242, sidA)
	writeClaudePID(t, home, 4343, sidB)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "claude"), orcaTerm("term_2", "tab2", "leaf2", "claude"))
	old := orcarttest.Agent("tab2:leaf2", "claude", "working")
	old["updatedAt"] = time.Now().Add(-time.Hour).UnixMilli()
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "", old))
	o.SetAgentStatus("term_1", true, "permission")
	o.SetAgentStatus("term_2", true, "idle")
	procs.set("tab1:leaf1", orca.NewProc(4242, "claude", "", time.Now().Add(-time.Minute), ""))
	procs.set("tab2:leaf2", orca.NewProc(4343, "claude", "", time.Now().Add(-time.Minute), ""))
	m := byID(listSessions(t, n))
	if m[sidA].Status != proto.StatusBlocked || m[sidB].Status != proto.StatusDone {
		t.Errorf("states %s %s", m[sidA].Status, m[sidB].Status)
	}
	// The fallback is cached: the next poll does not ask again.
	o.Reset()
	listSessions(t, n)
	if c := o.Count("terminal.agentStatus"); c != 0 {
		t.Errorf("asked again %d times", c)
	}
}

// Polling is light: the layouts (costly for Orca) come only when the terminals or a topology changed; worktree.ps
// answers "unchanged" to its snapshot; Agents after a Snapshot reuses its look.
func TestOrcaPollingCost(t *testing.T) {
	n, o, _ := orcaSession(t)
	h := n.hosts.Get(host.Orca).(*orcaHost)
	for range 3 {
		listSessions(t, n)
	}
	layouts := func() int {
		c := 0
		for _, l := range o.Trace("terminal.list") {
			if strings.Contains(l, `"includeVisualLayouts":true`) {
				c++
			}
		}
		return c
	}
	if c := layouts(); c != 0 {
		t.Errorf("%d layout reads without a change", c)
	}
	if tr := o.Trace("worktree.ps"); len(tr) != 3 || strings.Contains(tr[1], "null") {
		t.Errorf("worktree.ps %v", tr)
	}
	o.SetRevision("repo::"+orcaCwd, 2)
	listSessions(t, n)
	if c := layouts(); c != 1 {
		t.Errorf("%d layout reads after a topology change", c)
	}
	o.Reset()
	if _, err := h.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Agents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := o.Count("terminal.list"); c != 1 {
		t.Errorf("Snapshot then Agents listed %d times", c)
	}
}

// A hook reporting an Orca pane is bound only on a machine whose engine is Orca; a herdr machine stays as it was.
func TestOrcaHookPaneBinding(t *testing.T) {
	const pane = "orca:tab1:leaf1"
	n, _, _ := herdrNode(t)
	_, _ = hubPipe(t, n), 0
	hook := func(id string) {
		in, _ := json.Marshal(hookInput{SessionID: wireids.SessionID(id), HookEventName: "Notification"})
		_, _ = n.handleHook(context.Background(), sockRequest{Kind: "hook", Input: in, Pane: pane})
	}
	if hook(sidA); boundTo(n, pane) != "" {
		t.Error("an Orca pane bound on a herdr machine")
	}
	n.eng.name = proto.EngineOrca
	if hook(sidA); boundTo(n, pane) != sidA {
		t.Error("an Orca pane not bound on an Orca machine")
	}
	receipt := func() bool { st, _ := recordtest.Get(n.state, sidA); return st.OrcaTerminal != nil }
	recordtest.Put(n.state, sidA, recordtest.Row{Pane: pane, OrcaTerminal: &recordwire.OrcaTerminal{}})
	token := bindReadonlyReport(t, n, pane, sidA)
	if hook(sidA); !receipt() || !n.readonlyReports.Make().Has(token) {
		t.Error("a repeated hook ended the pane's grant or its terminal receipt")
	}
	if hook(sidB); receipt() || n.readonlyReports.Make().Has(token) {
		t.Error("another session's hook left the pane's old grant or terminal receipt")
	}
}

// A child worktree (Orca's "N children") carries its parent's id as its space's parent, on the space and on the sessions
// in it; a top-level one, and one that names itself, has none (#2073).
func TestOrcaChildWorktreeNamesItsParent(t *testing.T) {
	n, _, o, procs, home := orcaNode(t)
	writeTranscript(t, home, orcaCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	writeClaudePID(t, home, 4242, sidA)
	o.SetTerminals(orcaTerm("term_1", "tab1", "leaf1", "claude"))
	parent := orcarttest.Worktree("repo::/code/main", "/code/main", "refs/heads/main")
	child := orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x", orcarttest.Agent("tab1:leaf1", "claude", "working"))
	child["parentWorktreeId"] = "repo::/code/main"
	self := orcarttest.Worktree("repo::/code/self", "/code/self", "refs/heads/self")
	self["parentWorktreeId"] = "repo::/code/self"
	o.SetWorktrees(parent, child, self)
	procs.set("tab1:leaf1", orca.NewProc(4242, "claude", "", time.Time{}, ""))

	if s := byID(listSessions(t, n))[sidA]; s.SpaceID != "repo::"+orcaCwd || s.ParentSpaceID != "repo::/code/main" {
		t.Errorf("child session: space %q parent %q", s.SpaceID, s.ParentSpaceID)
	}
	h := n.hosts.Get(host.Orca)
	snap, err := h.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := h.(interface {
		Spaces(context.Context) ([]host.Space, error)
	}).Spaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for name, spaces := range map[string][]host.Space{"snapshot": snap.Spaces, "catalog": catalog} {
		got := map[string]string{}
		for _, sp := range spaces {
			got[sp.ID] = sp.ParentID
		}
		want := map[string]string{"repo::/code/main": "", "repo::" + orcaCwd: "repo::/code/main", "repo::/code/self": ""}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s parents %v, want %v", name, got, want)
		}
	}
}

func TestOrcaEngineRegistration(t *testing.T) {
	if hs := engineHosts(proto.EngineOrca, nil); len(hs) != 1 || hs[0].Kind() != host.Orca {
		t.Errorf("orca hosts %v", hs)
	}
}

// orcaWorker is a worktree.ps agent row of a worker its coordinator in pane coordinator dispatched (parentPaneKey).
func orcaWorker(paneKey, coordinator, agentType, state string) map[string]any {
	row := orcarttest.Agent(paneKey, agentType, state)
	row["parentPaneKey"] = coordinator
	return row
}

// Orca's workers are the children of the coordinator Orca names for them (#4575, #25242): each worker is a subagent
// whose parent_session_id is its coordinator's session, siblings name the same one and a worker a worker dispatched
// names that worker. One waiting for the user stays a row and names its coordinator in asking_parent_session_id. A
// worker whose coordinator is not listed here is an orphan subagent. A row left from an earlier agent in the pane is
// no worker. None is a side session.
func TestOrcaWorkersFoldUnderTheirCoordinator(t *testing.T) {
	n, _, o, procs, home := orcaNode(t)
	ids := []string{sidA, sidB, sidC, sidD, sidE, sidF}
	for i, id := range ids {
		writeTranscript(t, home, orcaCwd, id, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
		writeClaudePID(t, home, 5000+i, id)
	}
	o.SetTerminals(
		orcaTerm("term_1", "tab1", "leaf1", "claude"), // the coordinator
		orcaTerm("term_2", "tab2", "leaf2", "claude"), // two of its workers
		orcaTerm("term_3", "tab2", "leaf3", "claude"),
		orcaTerm("term_4", "tab3", "leaf4", "claude"), // a worker the first worker dispatched
		orcaTerm("term_5", "tab4", "leaf5", "claude"), // a worker of a coordinator not listed here
		orcaTerm("term_6", "tab5", "leaf6", "claude"), // a new claude in a pane whose row is an earlier worker's
	)
	stale := orcaWorker("tab5:leaf6", "tab1:leaf1", "claude", "done")
	o.SetWorktrees(orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x",
		orcarttest.Agent("tab1:leaf1", "claude", "working"),
		orcaWorker("tab2:leaf2", "tab1:leaf1", "claude", "working"),
		orcaWorker("tab2:leaf3", "tab1:leaf1", "claude", "waiting"),
		orcaWorker("tab3:leaf4", "tab2:leaf2", "claude", "working"),
		orcaWorker("tab4:leaf5", "tab9:leaf9", "claude", "done"),
		stale,
	))
	for i, pane := range []string{"tab1:leaf1", "tab2:leaf2", "tab2:leaf3", "tab3:leaf4", "tab4:leaf5"} {
		procs.set(pane, orca.NewProc(5000+i, "claude", "", time.Time{}, ""))
	}
	// Started after the row was last updated (updatedAt 1): the row is the earlier agent's.
	procs.set("tab5:leaf6", orca.NewProc(5005, "claude", "", time.Now(), ""))

	m := byID(listSessions(t, n))
	type place struct {
		subagent       bool
		parent, asking string
	}
	want := map[string]place{
		sidA: {},                // the coordinator
		sidB: {true, sidA, ""},  // its workers
		sidC: {false, "", sidA}, // waiting for the user: a row of its own meanwhile
		sidD: {true, sidB, ""},  // the first worker's worker
		sidE: {subagent: true},  // an orphan: its coordinator is not listed here
		sidF: {},                // the row is an earlier agent's
	}
	for id, w := range want {
		s, ok := m[id]
		if !ok {
			t.Fatalf("%s not listed: %v", id, ids)
		}
		got := place{s.IsSubagent, s.ParentSessionID, s.AskingParentSessionID()}
		if got != w {
			t.Errorf("%s (%s) = %+v, want %+v", id, s.PaneID, got, w)
		}
		if s.ParentAgentID() != "" {
			t.Errorf("%s (%s) is a side of %q", id, s.PaneID, s.ParentAgentID())
		}
		if isWorker := w.subagent || w.asking != ""; s.AgentIntroduced() != isWorker {
			t.Errorf("%s agent_introduced = %v, want %v", id, s.AgentIntroduced(), isWorker)
		}
	}
	if inv := o.Invalid(); len(inv) != 0 {
		t.Errorf("params Orca would refuse: %v", inv)
	}
}

// runFakeClaudeUsageCLI implements both Claude Code's stream-json control protocol and `-p /usage` for tests.
// Invoked from TestMain before the test harness unsets CLAUDE_CONFIG_DIR.
func runFakeClaudeUsageCLI() {
	if os.Getenv("PERSONA_TEST_REQUIRE_WRAPPER") == "1" && os.Getenv("PERSONA_TEST_CLAUDE_WRAPPER") != "1" {
		exitNodeTest(1)
	}
	cfgEnv, set := os.LookupEnv("CLAUDE_CONFIG_DIR")
	dir := cfgEnv
	if !set {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	if _, err := os.Stat(filepath.Join(dir, "fixture-control")); err != nil {
		if h := os.Getenv("PERSONA_TEST_CLAUDE_DEFAULT_DIR"); h != "" {
			dir = h
		}
	}
	val := "<unset>"
	if set {
		val = cfgEnv
	}
	_ = os.WriteFile(filepath.Join(dir, "fixture-config-dir-env"), []byte(val), 0o600)
	f, err := os.OpenFile(filepath.Join(dir, "fixture-count"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = f.WriteString("1\n")
		_ = f.Close()
	}

	args := os.Args
	// The --settings this invocation got, so a test can read what a directory's claude is started with. The file itself
	// lives in the probe's own temporary directory and is gone by the time the test looks.
	if i := slices.Index(args, "--settings"); i >= 0 && i+1 < len(args) {
		rec := map[string]any{"path": args[i+1]}
		if st, err := os.Stat(args[i+1]); err == nil {
			rec["mode"] = st.Mode().Perm().String()
		}
		if b, err := os.ReadFile(args[i+1]); err == nil {
			var s map[string]any
			if json.Unmarshal(b, &s) == nil {
				rec["settings"] = s
			}
		}
		if b, err := json.Marshal(rec); err == nil {
			if f, err := os.OpenFile(filepath.Join(dir, "fixture-settings"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.Write(append(b, '\n'))
				_ = f.Close()
			}
		}
	}
	if slices.Contains(args, "/usage") {
		body, _ := os.ReadFile(filepath.Join(dir, "fixture-print"))
		_, _ = os.Stdout.Write(body)
		return
	}

	// As Claude Code does: sessions/<pid>.json while it runs, removed when it ends on its own (end of input), left
	// behind when it is killed.
	register := os.Getenv("PERSONA_TEST_CLAUDE_USAGE_REGISTER") == "1"
	if register {
		reg := filepath.Join(dir, "sessions", strconv.Itoa(os.Getpid())+".json")
		_ = os.MkdirAll(filepath.Dir(reg), 0o700)
		_ = os.WriteFile(reg, []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`}`), 0o600)
		defer os.Remove(reg)
	}

	scanner := bufio.NewScanner(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for scanner.Scan() {
		var msg struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil || msg.Type != "control_request" {
			continue
		}
		switch msg.Request.Subtype {
		case "initialize":
			body, _ := os.ReadFile(filepath.Join(dir, "fixture-control"))
			if strings.TrimSpace(string(body)) == "init-crash" {
				exitNodeTest(1)
			}
			_ = out.Encode(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype":    "success",
					"request_id": msg.RequestID,
					"response":   map[string]any{"account": map[string]any{"subscriptionType": "Claude Pro"}},
				},
			})
		case "get_usage":
			body, err := os.ReadFile(filepath.Join(dir, "fixture-control"))
			if err != nil {
				exitNodeTest(1)
			}
			switch strings.TrimSpace(string(body)) {
			case "block":
				_ = os.WriteFile(filepath.Join(dir, "fixture-started"), nil, 0o600)
				continue // stay blocked in scanner.Scan() until killed by cancel
			case "unsupported":
				_ = out.Encode(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "error",
						"request_id": msg.RequestID,
						"error":      "Unsupported control request subtype: get_usage",
					},
				})
				return
			default:
				_ = out.Encode(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "success",
						"request_id": msg.RequestID,
						"response":   json.RawMessage(body),
					},
				})
				if register {
					continue // wait for more input, as Claude Code does
				}
				return
			}
		}
	}
}
