//go:build herdrlive && (!node_shard || node_host)

package node

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Against a real herdr on Windows (#8107): what the node types into a new herdr pane whose shell is Windows
// PowerShell 5.1, PowerShell 7, Git Bash or cmd.exe, and what the Claude Code or Codex it starts was given; and herdr's
// own restore after its server restarts (#9853), whose resume_argv the node registers for that shell. It uses the
// machine's real Claude Code, Git for Windows and Codex, in a herdr of its own: never the user's herdr, never a running
// node. From a PowerShell whose environment points at that herdr (HERDR_CONFIG_PATH; no PERSONA_HOME), with the herdr
// server running:
//
//	$env:PERSONA_HERDR_WINDOWS_LIVE = '<an empty run directory>'
//	$env:PERSONA_LIVE_HERDR_SOCKET = '<that herdr's socket path, its HERDR_SOCKET_PATH>'
//	$env:PERSONA_LIVE_PERSONAD = '<personad.exe built from this checkout>'
//	$env:PERSONA_LIVE_HERDR = '<herdr.exe of that herdr>'
//	$env:PERSONA_LIVE_PWSH7 = '<pwsh.exe of PowerShell 7>'      # optional: the pwsh7 case
//	$env:PERSONA_LIVE_CASES = 'powershell51,paths,...'          # optional: a subset
//	go test -tags herdrlive -run TestLiveWindowsHerdrStart -v -timeout 40m ./internal/node/
//
// Each case writes [terminal] default_shell into that herdr's config.toml ($HERDR_CONFIG_PATH) and reloads it, so the
// node resolves the pane's shell as in production (foreground program, then that key). The node reaches herdr through a
// pipe that records every pane.send_input, which is the line the node typed. A started Agent's command line is read
// from Win32_Process and split with CommandLineToArgvW's rules. The multiline and codex cases each send one short
// message, which costs a model call; each restore case sends two. The restore cases stop and start that herdr's
// server and attach a client of their own (restartHerdr). Log lines show the user's profile directory as
// %USERPROFILE%.
func TestLiveWindowsHerdrStart(t *testing.T) {
	run := os.Getenv("PERSONA_HERDR_WINDOWS_LIVE")
	// TestMain points HERDR_SOCKET_PATH nowhere for the unit tests; the test herdr's socket comes under its own name.
	realSock, cfg := os.Getenv("PERSONA_LIVE_HERDR_SOCKET"), os.Getenv("HERDR_CONFIG_PATH")
	bin, herdrBin := os.Getenv("PERSONA_LIVE_PERSONAD"), os.Getenv("PERSONA_LIVE_HERDR")
	if run == "" || realSock == "" || cfg == "" || bin == "" || herdrBin == "" {
		t.Skip("PERSONA_HERDR_WINDOWS_LIVE, PERSONA_LIVE_PERSONAD, PERSONA_LIVE_HERDR, PERSONA_LIVE_HERDR_SOCKET and HERDR_CONFIG_PATH not set")
	}
	// What TestMain and the test files' init changed for the unit tests goes back to production for this run: herdr
	// on Windows names no pane shell (herdrstart_windows.go) and restores a pane into its configured or default shell
	// (windowsRestoreShells), a send waits for the transcript to take a prompt (sendsafe_submit.go), claude's version
	// is asked of the login shell (it decides --plugin-dir), and herdr orders the node's reports by time.
	oldPaneShell, oldRestore, oldVersion, oldSeq := herdrPaneShell, herdrRestoreShells, claudeVersionOf, herdr.ReportSeq
	herdrPaneShell, herdrRestoreShells = func() string { return "" }, windowsRestoreShells
	claudeVersionOf = claudeVersion
	herdr.ReportSeq = func() int64 { return time.Now().UnixNano() }
	t.Cleanup(func() {
		herdrPaneShell, herdrRestoreShells, claudeVersionOf, herdr.ReportSeq = oldPaneShell, oldRestore, oldVersion, oldSeq
	})
	if os.Getenv("PERSONA_HOME") != "" || os.Getenv("CLAUDECODE") != "" {
		t.Fatal("PERSONA_HOME or CLAUDECODE is set: run from the test herdr's environment, never a node's or an Agent's")
	}
	if herdr.Session() != "" {
		t.Fatal("HERDR_SESSION is set")
	}
	cases := map[string]bool{}
	for _, c := range strings.Split(os.Getenv("PERSONA_LIVE_CASES"), ",") {
		if c = strings.TrimSpace(c); c != "" {
			cases[c] = true
		}
	}
	want := func(name string) bool { return len(cases) == 0 || cases[name] }
	if err := os.MkdirAll(run, 0o700); err != nil {
		t.Fatal(err)
	}
	bash := gitBash()
	if bash == "" {
		t.Fatal("no Git Bash on this machine")
	}

	log := newSendLog(t, realSock, filepath.Join(run, "herdr-proxy.sock"))
	t.Setenv("HERDR_SOCKET_PATH", log.path) // herdr's CLI fallback goes through the recorder too
	c := &herdr.Client{Bin: herdrBin, Socket: log.path}
	{
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		spaces, err := c.Workspaces(ctx)
		cancel()
		if err != nil {
			log.mu.Lock()
			why := log.dialErr
			log.mu.Unlock()
			t.Fatalf("herdr through the recorder: %v (relay: %v)", err, why)
		}
		t.Logf("test herdr reached through the recorder: %d workspaces", len(spaces))
	}
	oldCfg, _ := os.ReadFile(cfg)
	t.Cleanup(func() {
		_ = os.WriteFile(cfg, oldCfg, 0o600)
		reloadHerdrConfig(t, herdrBin, realSock)
		closeLiveWorkspaces(t, c)
	})
	setShell := func(t *testing.T, shell string) {
		t.Helper()
		body := "# written by TestLiveWindowsHerdrStart\n"
		if shell != "" {
			body += "[terminal]\ndefault_shell = '" + shell + "'\n"
		}
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		reloadHerdrConfig(t, herdrBin, realSock)
		t.Logf("herdr [terminal] default_shell = %q", redact(shell))
	}

	newLiveNode := func(t *testing.T, dir string) *Node {
		t.Helper()
		n, _ := testNode(t)
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		// The real profile: Claude Code's transcripts and sessions are there (a resume and the first message's check read
		// them). The node's own files are dir's alone.
		n.home, n.dir, n.bin = home, dir, bin
		n.hosts = herdrHosts(c)
		n.shellSettled, n.readyPoll = false, 0 // the production waits for the fresh shell and for claude
		n.claudeTiming = claude.DefaultPaneTiming()
		n.panePIDs, n.modes, n.driving = map[string]panePID{}, map[string]sessionModes{}, map[string]bool{}
		n.localTranscripts.Files().Replace(map[string]*transcript.File{})
		n.transcriptMetaCache.ClearMetaAndScans()
		ctx, cancel := context.WithCancel(context.Background())
		n.firstPromptParent = ctx
		t.Cleanup(n.resumeWait.Wait)
		t.Cleanup(n.engLists.Wait)
		t.Cleanup(func() {
			cancel()
			n.firstWait.Wait()
		})
		t.Cleanup(n.starts.close)
		if err := (&Node{dir: dir, bin: bin}).writeClaudeConfig(); err != nil {
			t.Fatal(err)
		}
		return n
	}
	mkdir := func(t *testing.T, parts ...string) string {
		t.Helper()
		d := filepath.Join(append([]string{run}, parts...)...)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	start := func(t *testing.T, n *Node, params map[string]any) (string, time.Duration, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		began := time.Now()
		res, err := requestCtx(t, ctx, n, "session.start", params)
		took := time.Since(began).Round(100 * time.Millisecond)
		sess, _ := res["session"].(map[string]any)
		id, _ := sess["session_id"].(string)
		if err != nil {
			t.Logf("session.start: error after %s: %s", took, redact(err.Error()))
		} else {
			t.Logf("session.start: %s after %s (pane %v, status %v)", id, took, sess["pane_id"], sess["status"])
			if id == "" {
				t.Fatalf("session.start answered no session: %v", res)
			}
		}
		return id, took, err
	}
	stop := func(t *testing.T, n *Node, id string) {
		t.Helper()
		if id == "" {
			return
		}
		if _, err := request(t, n, "session.close", map[string]any{"session_id": id}); err != nil {
			t.Logf("session.close %s: %v", id, err)
		}
		waitGone(t, id)
		// The node's next look at herdr, as the hub's next list would make: the closed Agent is no longer running.
		deadline := time.Now().Add(20 * time.Second)
		for {
			if _, err := request(t, n, "sessions.list", map[string]any{}); err != nil {
				t.Logf("sessions.list: %v", err)
			}
			if _, running := n.agent(id); !running || time.Now().After(deadline) {
				return
			}
			time.Sleep(time.Second) // sleep-ok: the real node and herdr, polled between session lists
		}
	}

	// 1. The reported case: herdr's default shell, Windows PowerShell 5.1 (no pwsh on PATH), starts Claude.
	if want("powershell51") {
		t.Run("powershell51", func(t *testing.T) {
			setShell(t, "")
			dir := mkdir(t, "case1", ".persona")
			n := newLiveNode(t, dir)
			id, _, err := start(t, n, map[string]any{"cwd": mkdir(t, "case1", "work")})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			defer stop(t, n, id)
			checkPowerShellStart(t, n, c, log, bash, id, "powershell.exe")
		})
	}

	// 2. Paths with a space, an apostrophe, a typographic apostrophe and non-ASCII characters, in the node's directory
	// (start file, mcp.json, plugins, hooks) and in the Agent's folder.
	if want("paths") {
		t.Run("paths", func(t *testing.T) {
			setShell(t, "")
			odd := "it's 测试 ’q’ x"
			dir := mkdir(t, "case2", odd, ".persona")
			n := newLiveNode(t, dir)
			cwd := mkdir(t, "case2", odd, "work tree")
			id, _, err := start(t, n, map[string]any{"cwd": cwd})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			defer stop(t, n, id)
			checkPowerShellStart(t, n, c, log, bash, id, "powershell.exe")
			if got := agentCwd(t, n, id); got != "" && !samePath(got, cwd) {
				t.Errorf("claude's folder %q, want %q", redact(got), redact(cwd))
			}
		})
	}

	// 3. A launcher defined only in ~/.bashrc. herdr gives its panes the profile's HOME, and the account's ~/.bashrc is
	// not ours to change, so this pane is pointed at a test home first: the only step the node does not do itself.
	// The rest is control.go's sequence for a new pane: its shells, the command, the typed start, the wait for claude.
	if want("rclauncher") {
		t.Run("rclauncher", func(t *testing.T) {
			setShell(t, "")
			dir := mkdir(t, "case3", ".persona")
			n := newLiveNode(t, dir)
			cwd := mkdir(t, "case3", "work")
			rcHome := mkdir(t, "case3", "rc home")
			marker := filepath.Join(rcHome, "launcher-ran.txt")
			rc := "gw8107() { printf 'gw8107 ran with %s arguments\\n' \"$#\" > '" + filepath.ToSlash(marker) + "'; command claude \"$@\"; }\n"
			if err := os.WriteFile(filepath.Join(rcHome, ".bashrc"), []byte(rc), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			launch := n.hosts.Get(host.Herdr).(*herdrHost)
			id := newUUID()
			ws, err := n.tabSpace(ctx, launch, cwd, "")
			if err != nil {
				t.Fatal(err)
			}
			created, err := n.newTab(ctx, launch, cwd, ws, "", id)
			if err != nil {
				t.Fatal(err)
			}
			pane := created.Pane.String()
			defer func() { _ = launch.Close(context.Background(), created.Pane, ws, created.SlotID) }()
			if err := n.settleShell(ctx, pane); err != nil {
				t.Fatal(err)
			}
			if err := c.PaneRun(ctx, created.Pane.ID, "$env:HOME = "+powerShellQuote(rcHome)); err != nil {
				t.Fatal(err)
			}
			if err := n.settleShell(ctx, pane); err != nil {
				t.Fatal(err)
			}
			settings, hooks := n.claudeStartSettings(ctx, "gw8107", "claude", cwd)
			spec := claudeLaunch{Launcher: "gw8107", Settings: settings, Hooks: hooks, Display: n.liveRepliesPlugin(hooks), Plugins: n.claudeLoadsPlugins(ctx)}
			line := n.claudeCommandLine(spec, "--session-id "+id, shellQuote)
			shells := n.startPaneShells(ctx, launch, created)
			t.Logf("pane shells: %q", shells)
			if !powerShellPane(shells...) {
				t.Fatalf("a new herdr pane on Windows PowerShell resolved to %q", shells)
			}
			cmd := n.agentStartCommand(withHerdrAgent(typedHerdrAgent(launch, "claude", shells...), line), shellQuote, shells...)
			typed, err := n.typeStart(ctx, launch, created, ws, id, cmd, shells...)
			if err != nil {
				t.Fatalf("typeStart: %v", err)
			}
			probe := n.probeFor(ctx, id, "gw8107", shells)
			probe.typed(typed)
			a, err := n.waitReady(ctx, pane, probe)
			typed.done()
			if err != nil {
				t.Fatalf("claude through the ~/.bashrc launcher did not come up: %v\n%s", err, redact(readTail(c, created.Pane.ID)))
			}
			t.Logf("claude up through gw8107: agent %s in %s", a.Agent, redact(a.Cwd))
			ran, err := os.ReadFile(marker)
			if err != nil {
				t.Fatalf("the ~/.bashrc function did not run: %v", err)
			}
			t.Logf("marker: %s", strings.TrimSpace(string(ran)))
			lines := log.sentTo(created.Pane.ID) // the HOME line first: the harness's own
			if len(lines) != 2 {
				t.Fatalf("typed %d lines: %q", len(lines), redactAll(lines))
			}
			t.Logf("typed by the node (%d bytes): %s", len(lines[1]), redact(lines[1]))
			if !strings.HasPrefix(lines[1], "& "+powerShellQuote(bash)+" -ic '. $''") ||
				!strings.HasSuffix(lines[1], ".sh'''; $null = "+powerShellQuote(id)) {
				t.Errorf("not the Git Bash handoff line")
			}
			argv := claudeArgv(t, id, "claude.exe")
			checkClaudeArgs(t, n, argv, "--session-id", id)
			_ = n.sendKeys(ctx, pane, "ctrl+c")
			_ = n.sendKeys(ctx, pane, "ctrl+c")
		})
	}

	// 4. PowerShell 7 as the pane shell.
	if pwsh := os.Getenv("PERSONA_LIVE_PWSH7"); want("pwsh7") && pwsh != "" {
		t.Run("pwsh7", func(t *testing.T) {
			setShell(t, filepath.ToSlash(pwsh))
			n := newLiveNode(t, mkdir(t, "case4", ".persona"))
			id, _, err := start(t, n, map[string]any{"cwd": mkdir(t, "case4", "work")})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			defer stop(t, n, id)
			checkPowerShellStart(t, n, c, log, bash, id, "pwsh.exe")
		})
	}

	// 5. Git Bash as the pane shell: the start file is sourced in the pane itself, no PowerShell line.
	if want("gitbash") {
		t.Run("gitbash", func(t *testing.T) {
			setShell(t, filepath.ToSlash(bash))
			n := newLiveNode(t, mkdir(t, "case5", ".persona"))
			id, _, err := start(t, n, map[string]any{"cwd": mkdir(t, "case5", "work")})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			defer stop(t, n, id)
			lines := log.sentTo(log.lastPane())
			if len(lines) != 1 {
				t.Fatalf("typed %d lines: %q", len(lines), lines)
			}
			t.Logf("typed into the Git Bash pane: %s", redact(lines[0]))
			prefix := ". '" + filepath.ToSlash(n.dir) + "/" + startScriptPrefix
			if !strings.HasPrefix(lines[0], prefix) || !strings.HasSuffix(lines[0], ".sh' && true "+shellQuote(id)) {
				t.Errorf("the Git Bash line is not the POSIX source line (%s… && true '<id>')", redact(prefix))
			}
			argv := claudeArgv(t, id, "claude.exe")
			checkClaudeArgs(t, n, argv, "--session-id", id)
			checkNoStartFiles(t, n.dir)
		})
	}

	// 6. cmd.exe as the pane shell: refused before anything is written or typed.
	if want("cmd") {
		t.Run("cmd", func(t *testing.T) {
			setShell(t, "cmd.exe")
			n := newLiveNode(t, mkdir(t, "case6", ".persona"))
			before := log.count()
			_, took, err := start(t, n, map[string]any{"cwd": mkdir(t, "case6", "work")})
			if err == nil || !strings.Contains(err.Error(), "cmd.exe cannot start an Agent; PowerShell or Git Bash is required") {
				t.Fatalf("start in a cmd.exe pane: %v", err)
			}
			if took > 6*time.Second {
				t.Errorf("the refusal took %s", took)
			}
			if sent := log.sentSince(before); len(sent) != 0 {
				t.Errorf("typed into the cmd.exe pane: %q", sent)
			}
			if !log.calledSince(before, "tab.close") {
				t.Errorf("the new tab was not closed")
			}
			checkNoStartFiles(t, n.dir)
		})
	}

	// 7. No Git for Windows, as the node sees it: no CLAUDE_CODE_GIT_BASH_PATH, no git on PATH, no Git under the
	// program directories. Uninstalling Git is not safe on a shared machine; gitBash reads exactly these.
	if want("nogit") {
		t.Run("nogit", func(t *testing.T) {
			setShell(t, "")
			n := newLiveNode(t, mkdir(t, "case7", ".persona"))
			cwd := mkdir(t, "case7", "work")
			empty := mkdir(t, "case7", "no programs")
			var path []string
			for _, p := range filepath.SplitList(os.Getenv("PATH")) {
				if _, err := os.Stat(filepath.Join(p, "git.exe")); err != nil {
					path = append(path, p)
				}
			}
			t.Setenv("PATH", strings.Join(path, string(os.PathListSeparator)))
			t.Setenv("CLAUDE_CODE_GIT_BASH_PATH", "")
			t.Setenv("ProgramW6432", empty)
			t.Setenv("ProgramFiles", empty)
			t.Setenv("LOCALAPPDATA", empty)
			if got := gitBash(); got != "" {
				t.Fatalf("Git Bash still found: %s", got)
			}
			before := log.count()
			_, took, err := start(t, n, map[string]any{"cwd": cwd})
			if err == nil || !strings.Contains(err.Error(), "Git Bash") {
				t.Fatalf("start without Git Bash: %v", err)
			}
			if took > 6*time.Second {
				t.Errorf("the refusal took %s", took)
			}
			if sent := log.sentSince(before); len(sent) != 0 {
				t.Errorf("typed without Git Bash: %q", sent)
			}
			checkNoStartFiles(t, n.dir)
		})
	}

	// A launcher no shell defines, in a PowerShell 5.1 pane: Git Bash says it has no such command and exits, PowerShell
	// is back at its prompt, and the start ends with Git Bash's words instead of waiting out claude's start.
	if want("missing") {
		t.Run("missing", func(t *testing.T) {
			setShell(t, "")
			n := newLiveNode(t, mkdir(t, "case9", ".persona"))
			_, took, err := start(t, n, map[string]any{"cwd": mkdir(t, "case9", "work"), "launcher": "nosuch8107"})
			if err == nil {
				t.Fatal("a launcher no shell defines started")
			}
			if lines := log.sentTo(log.lastPane()); len(lines) > 0 {
				t.Logf("typed: %s", redact(lines[0]))
			}
			if !strings.Contains(err.Error(), "nosuch8107") {
				t.Errorf("the refusal does not name the launcher: %v", err)
			}
			if took > 20*time.Second {
				t.Errorf("the refusal took %s", took)
			}
		})
	}

	// 8a/b. A first message of several lines, then a resume of that conversation, in PowerShell 5.1 panes.
	if want("multiline") {
		t.Run("multiline-resume", func(t *testing.T) {
			setShell(t, "")
			n := newLiveNode(t, mkdir(t, "case8", ".persona"))
			cwd := mkdir(t, "case8", "work")
			prompt := "This is an automated test of a two-line first message.\nReply with the single word OK and do nothing else."
			id, _, err := start(t, n, map[string]any{"cwd": cwd, "prompt": prompt})
			if err != nil {
				t.Fatalf("start with a two-line message: %v", err)
			}
			checkPowerShellStart(t, n, c, log, bash, id, "powershell.exe")
			first := firstUserText(t, n, id)
			t.Logf("transcript's first user message: %q", first)
			if first != prompt {
				t.Errorf("first message %q, want %q", first, prompt)
			}
			stop(t, n, id)
			rid, _, err := start(t, n, map[string]any{"cwd": cwd, "resume_session_id": id})
			if err != nil {
				t.Fatalf("resume: %v", err)
			}
			defer stop(t, n, rid)
			if rid != id {
				t.Errorf("resumed as %s, want %s", rid, id)
			}
			lines := log.sentTo(log.lastPane())
			if len(lines) != 1 {
				t.Fatalf("typed %d lines on resume: %q", len(lines), lines)
			}
			t.Logf("typed on resume: %s", redact(lines[0]))
			argv := claudeArgv(t, id, "claude.exe")
			checkClaudeArgs(t, n, argv, "--resume", id)
		})
	}

	// 8c. Codex, with a first message of several lines, in a PowerShell 5.1 pane. codex-start finds codex on the PATH
	// herdr gives its panes, which is the account's: a machine whose only codex.exe is the desktop app's stops there.
	if want("codex") {
		t.Run("codex", func(t *testing.T) {
			setShell(t, "")
			n := newLiveNode(t, mkdir(t, "case8c", ".persona"))
			cwd := mkdir(t, "case8c", "work")
			prompt := "This is an automated test of a two-line first message.\nReply with the single word OK and do nothing else."
			before := log.count()
			id, _, err := start(t, n, map[string]any{"cwd": cwd, "launcher": "codex", "prompt": prompt})
			lines := log.sentSince(before)
			if len(lines) == 0 {
				t.Fatalf("nothing typed: %v", err)
			}
			t.Logf("typed into the PowerShell pane: %s", redact(lines[0]))
			if !strings.Contains(lines[0], ": & "+powerShellQuote(bash)+" -ic ") {
				t.Errorf("the Codex start is not the Git Bash handoff")
			}
			if err != nil && strings.Contains(err.Error(), "codex-start: codex not found in PATH") {
				t.Skipf("the handoff ran personad codex-start, which found no codex on the PATH herdr gives its panes")
			}
			if err != nil {
				t.Fatalf("codex start: %v\n%s", err, redact(readTail(c, log.lastPane())))
			}
			defer stop(t, n, id)
			procs := winProcesses(t)
			found := false
			for _, p := range procs {
				if strings.EqualFold(p.Name, "codex.exe") && descendsFromPane(procs, p) {
					found = true
					argv, _ := windows.DecomposeCommandLine(p.CommandLine)
					t.Logf("codex.exe argv: %q (under %s)", redactAll(argv), chain(procs, p))
				}
			}
			if !found {
				t.Errorf("no codex.exe under the test herdr")
			}
			t.Logf("pane after the start:\n%s", redact(readTail(c, log.lastPane())))
		})
	}

	// 9. herdr's own restore after its server restarts (#9853), in a pane of each shell herdr can restore into: a Claude
	// with one finished turn, the resume_argv the node registered for that shell, herdr stopped and started again, a
	// client attached, and the same conversation going on in the restored pane.
	pwsh := os.Getenv("PERSONA_LIVE_PWSH7")
	for _, rc := range []struct{ name, shell, exe string }{
		{"restore-powershell51", "", "powershell.exe"},
		{"restore-pwsh7", filepath.ToSlash(pwsh), "pwsh.exe"},
		{"restore-gitbash", filepath.ToSlash(bash), ""},
	} {
		if !want(rc.name) || rc.name == "restore-pwsh7" && pwsh == "" {
			continue
		}
		t.Run(rc.name, func(t *testing.T) {
			setShell(t, rc.shell)
			n := newLiveNode(t, mkdir(t, rc.name, ".persona"))
			cwd := mkdir(t, rc.name, "work")
			first := "This is an automated test of herdr's restore. Reply with the single word OK and do nothing else."
			before := log.count()
			id, _, err := start(t, n, map[string]any{"cwd": cwd, "prompt": first})
			if err != nil {
				t.Fatalf("start: %v\n%s", err, redact(readTail(c, log.lastPane())))
			}
			defer stop(t, n, id)
			waitTurn(t, n, id, first)
			pane, argv := log.resumeFor(before, id)
			if pane == "" {
				t.Fatalf("the node reported no resume_argv for %s", id)
			}
			t.Logf("resume_argv the node registered for pane %s (%d elements): %q", pane, len(argv), redactAll(argv))
			if rc.exe == "" {
				if len(argv) != 2 || argv[0] != "eval" || !strings.Contains(argv[1], " --resume "+id) {
					t.Fatalf("a Git Bash pane's resume_argv is not the eval line")
				}
			} else {
				if len(argv) != 4 || argv[0] != "." || argv[1] != bash || argv[2] != "-ic" || !strings.HasPrefix(argv[3], ". <(base64 -d <<< ") {
					t.Fatalf("a PowerShell pane's resume_argv is not the Git Bash handoff")
				}
				b64 := strings.TrimSuffix(strings.TrimPrefix(argv[3], ". <(base64 -d <<< "), ")")
				cmd, err := base64.StdEncoding.DecodeString(b64)
				if err != nil {
					t.Fatalf("base64: %v", err)
				}
				t.Logf("Git Bash is handed (%d bytes): %s", len(cmd), redact(string(cmd)))
				if !strings.Contains(string(cmd), " --resume "+id) || !strings.Contains(string(cmd), "PERSONA_HOME=") {
					t.Errorf("the handed-off command does not resume %s with the node's PERSONA_HOME", id)
				}
			}
			waitSavedResume(t, filepath.Dir(cfg), argv)
			restartHerdr(t, herdrBin, realSock, id)
			resumed := waitProcess(t, "claude.exe", "--resume", id, 3*time.Minute)
			ch := chain(winProcesses(t), resumed)
			t.Logf("after the restart: %s", ch)
			if !restoredUnder(ch, rc.exe) {
				t.Errorf("claude.exe is not under Git Bash in a pane of %q: %s", rc.exe, ch)
			}
			argvNow, err := windows.DecomposeCommandLine(resumed.CommandLine)
			if err != nil {
				t.Fatal(err)
			}
			checkClaudeArgs(t, n, argvNow, "--resume", id)
			second := "This is the same automated test after herdr restarted. Reply with the single word AGAIN and do nothing else."
			sendResumed(t, n, c, pane, id, second)
			waitTurn(t, n, id, second)
			if got := firstUserText(t, n, id); got != first {
				t.Errorf("the transcript's first message is %q, want %q", got, first)
			}
			t.Logf("restored pane after the second turn:\n%s", redact(readTail(c, pane)))
		})
	}
}

// waitTurn waits until id's transcript has a user message holding text and an assistant message after it.
func waitTurn(t *testing.T, n *Node, id, text string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		if p := n.transcriptPath(id); p != "" {
			if b, err := os.ReadFile(p); err == nil && answered(b, text) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no answered turn %q in %s's transcript", text, id)
		}
		time.Sleep(time.Second) // sleep-ok: the real Claude Code's transcript, polled
	}
}

// answered: a user line of transcript holds text and an assistant line follows it.
func answered(transcript []byte, text string) bool {
	asked := false
	for _, line := range bytes.Split(transcript, []byte("\n")) {
		var e struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		switch {
		case e.Type == "user" && bytes.Contains(line, []byte(text)):
			asked = true
		case e.Type == "assistant" && asked:
			return true
		}
	}
	return false
}

// restoredUnder: chain (chain's form, innermost first) is claude.exe under Git Bash (its binash.exe launcher and the
// bash.exe processes under it), under shellExe when that is not "", directly in herdr's pane.
func restoredUnder(chain, shellExe string) bool {
	parts := strings.Split(strings.ToLower(chain), " ← ")
	if len(parts) < 3 || parts[0] != "claude.exe" || parts[1] != "bash.exe" {
		return false
	}
	i := 1
	for i < len(parts) && parts[i] == "bash.exe" {
		i++
	}
	if shellExe != "" {
		if i >= len(parts) || parts[i] != strings.ToLower(shellExe) {
			return false
		}
		i++
	}
	return i < len(parts) && parts[i] == "herdr.exe"
}

// waitSavedResume waits until herdr's session state in dir (session.json) keeps argv as a pane's agent_resume: what it
// types into that pane after a restart.
func waitSavedResume(t *testing.T, dir string, argv []string) {
	t.Helper()
	path := filepath.Join(dir, "session.json")
	deadline := time.Now().Add(20 * time.Second)
	for {
		b, err := os.ReadFile(path)
		if err == nil {
			var state any
			if json.Unmarshal(b, &state) == nil && savedResume(state, argv) {
				t.Logf("herdr saved the resume_argv in %s", redact(path))
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("herdr's %s does not keep the reported resume_argv (%v)", redact(path), err)
		}
		time.Sleep(500 * time.Millisecond) // sleep-ok: herdr saves its session state a moment after a change
	}
}

func savedResume(v any, argv []string) bool {
	switch v := v.(type) {
	case map[string]any:
		if r, ok := v["agent_resume"].(map[string]any); ok {
			if got, ok := r["argv"].([]any); ok && len(got) == len(argv) {
				same := true
				for i := range argv {
					same = same && got[i] == argv[i]
				}
				if same {
					return true
				}
			}
		}
		for _, x := range v {
			if savedResume(x, argv) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if savedResume(x, argv) {
				return true
			}
		}
	}
	return false
}

// restartHerdr stops the test herdr's server, waits for the claude of id to end with it, starts the server again
// hidden, and attaches a client in a hidden console of its own, as a user opening herdr would. herdr restores its
// panes when its server starts and types each one's resume command into the shell it opens for it
// (src/app/agent_resume.rs, v0.9.5). The client is ended when the test ends; the server keeps running, as it was found.
func restartHerdr(t *testing.T, herdrBin, sock, id string) {
	t.Helper()
	env := liveHerdrEnv(sock)
	stop := exec.Command(herdrBin, "server", "stop")
	stop.Env = env
	if out, err := stop.CombinedOutput(); err != nil {
		t.Fatalf("herdr server stop: %v\n%s", err, out)
	}
	waitPipe(t, sock, false)
	deadline := time.Now().Add(30 * time.Second)
	for {
		left := false
		for _, p := range winProcesses(t) {
			left = left || strings.EqualFold(p.Name, "claude.exe") && strings.Contains(p.CommandLine, id)
		}
		if !left {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the claude of %s outlived its herdr server", id)
		}
		time.Sleep(500 * time.Millisecond) // sleep-ok: the real Windows process table, polled
	}
	t.Logf("herdr server stopped; the claude of %s ended with it", id)
	hidden := func(args ...string) *exec.Cmd {
		cmd := exec.Command(herdrBin, args...)
		cmd.Env = env
		cmd.Dir = os.Getenv("HOME")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NEW_CONSOLE}
		return cmd
	}
	server := hidden("server")
	if err := server.Start(); err != nil {
		t.Fatalf("herdr server: %v", err)
	}
	_ = server.Process.Release()
	waitPipe(t, sock, true)
	client := hidden()
	if err := client.Start(); err != nil {
		t.Fatalf("herdr client: %v", err)
	}
	t.Cleanup(func() {
		_ = client.Process.Kill()
		_, _ = client.Process.Wait()
	})
	t.Logf("herdr server started again; a client attached")
}

// liveHerdrEnv is this process's environment for the test herdr's own server and client: its socket instead of the
// recorder's, and none of the variables TestMain or the runner set for the node.
func liveHerdrEnv(sock string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case strings.EqualFold(k, "HERDR_SOCKET_PATH"), strings.HasPrefix(strings.ToUpper(k), "PERSONA_"),
			strings.HasPrefix(strings.ToUpper(k), "ORCA_"), strings.HasPrefix(strings.ToUpper(k), "HC_"),
			strings.EqualFold(k, "PASEO_HOME"), strings.EqualFold(k, "CINDY_HOME"), strings.EqualFold(k, "T3CODE_HOME"):
			continue
		}
		env = append(env, kv)
	}
	return append(env, "HERDR_SOCKET_PATH="+sock)
}

// waitPipe waits until herdr's named pipe for sock is up (or, with up false, gone).
func waitPipe(t *testing.T, sock string, up bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		conn, err := herdr.Dial(ctx, sock)
		cancel()
		if err == nil {
			_ = conn.Close()
		}
		if (err == nil) == up {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("herdr's pipe still up=%v after 20s", !up)
		}
		time.Sleep(200 * time.Millisecond) // sleep-ok: the real herdr server starting or stopping
	}
}

// waitProcess is the process named exe whose command line has flag and then id, under the test herdr.
func waitProcess(t *testing.T, exe, flag, id string, within time.Duration) winProcess {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		procs := winProcesses(t)
		for _, p := range procs {
			if strings.EqualFold(p.Name, exe) && strings.Contains(p.CommandLine, flag+" "+id) && descendsFromPane(procs, p) {
				return p
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s with %s %s under herdr after %s", exe, flag, id, within)
		}
		time.Sleep(time.Second) // sleep-ok: the real Windows process table, polled
	}
}

// sendResumed sends text to the resumed Agent the way the app does (session.send), once the node has listed the
// restored pane and the resumed Claude Code shows its input box.
func sendResumed(t *testing.T, n *Node, c *herdr.Client, pane, id, text string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		if _, err := request(t, n, "sessions.list", map[string]any{}); err != nil {
			t.Logf("sessions.list: %v", err)
		}
		_, running := n.agent(id)
		if running && strings.Contains(readTail(c, pane), "single word OK") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the node does not list %s running in the restored pane:\n%s", id, redact(readTail(c, pane)))
		}
		time.Sleep(2 * time.Second) // sleep-ok: the real node and herdr, polled between session lists
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": id, "text": text}); err != nil {
		t.Fatalf("session.send after the restart: %v\n%s", err, redact(readTail(c, pane)))
	}
}

// checkPowerShellStart checks a Claude start in a new PowerShell pane: the one line typed is the Git Bash handoff, the
// pane's shell is shellExe, claude's arguments arrived whole, and the start file is gone.
func checkPowerShellStart(t *testing.T, n *Node, c *herdr.Client, log *sendLog, bash, id, shellExe string) {
	t.Helper()
	pane := log.lastPane()
	checkTypedPowerShellLine(t, log, pane, bash, id)
	argv := claudeArgv(t, id, "claude.exe")
	checkClaudeArgs(t, n, argv, "--session-id", id)
	procs := winProcesses(t)
	for _, p := range procs {
		if strings.EqualFold(p.Name, "claude.exe") && strings.Contains(p.CommandLine, id) {
			ch := chain(procs, p)
			t.Logf("process chain: %s", ch)
			if !strings.Contains(strings.ToLower(ch), "bash.exe") || !strings.Contains(strings.ToLower(ch), strings.ToLower(shellExe)) {
				t.Errorf("claude.exe is not under %s → bash.exe: %s", shellExe, ch)
			}
		}
	}
	t.Logf("pane after the start:\n%s", redact(readTail(c, pane)))
	checkNoStartFiles(t, n.dir)
}

// checkTypedPowerShellLine: exactly one line went into pane, the Git Bash handoff (powerShellStartLine) with id last.
func checkTypedPowerShellLine(t *testing.T, log *sendLog, pane, bash, id string) {
	t.Helper()
	lines := log.sentTo(pane)
	if len(lines) != 1 {
		t.Fatalf("typed %d lines into %s: %q", len(lines), pane, lines)
	}
	line := lines[0]
	t.Logf("typed into the PowerShell pane (%d bytes): %s", len(line), redact(line))
	prefix := "& " + powerShellQuote(bash) + " -ic '. $''"
	suffix := ".sh'''; $null = " + powerShellQuote(id)
	if !strings.HasPrefix(line, prefix) || !strings.HasSuffix(line, suffix) || strings.Contains(line, "&&") {
		t.Errorf("not the Git Bash handoff line: want %s…%s", redact(prefix), suffix)
	}
}

// checkClaudeArgs checks claude's argv as Windows gave it to the process: the session flag, --mcp-config, every
// --plugin-dir and --settings, and --allowedTools exactly as the node meant them, and no piece of a split path.
func checkClaudeArgs(t *testing.T, n *Node, argv []string, flag, id string) {
	t.Helper()
	t.Logf("claude.exe argv (%d): %q", len(argv), redactAll(argv))
	value := func(f string) []string {
		var out []string
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == f {
				out = append(out, argv[i+1])
			}
		}
		return out
	}
	if got := value(flag); len(got) != 1 || got[0] != id {
		t.Errorf("%s %q, want %s", flag, got, id)
	}
	if got := value("--mcp-config"); len(got) != 1 || got[0] != n.agentMCPConfig() {
		t.Errorf("--mcp-config %q, want %q", redactAll(got), redact(n.agentMCPConfig()))
	} else if _, err := os.Stat(got[0]); err != nil {
		t.Errorf("--mcp-config names no file: %v", err)
	}
	plugin := ""
	dirs := value("--plugin-dir")
	if len(dirs) == 0 {
		t.Errorf("no --plugin-dir")
	}
	for _, d := range dirs {
		if st, err := os.Stat(d); err != nil || !st.IsDir() || !strings.HasPrefix(d, n.dir+string(filepath.Separator)) {
			t.Errorf("--plugin-dir %q is not a directory of the node's", redact(d))
		}
		if strings.HasPrefix(d, n.pluginRoot()+string(filepath.Separator)) {
			plugin = d
		}
	}
	if got := value("--allowedTools"); len(got) != 1 || got[0] != n.agentAllowedToolsWith(plugin) {
		t.Errorf("--allowedTools %q, want %q", redactAll(got), redact(n.agentAllowedToolsWith(plugin)))
	}
	for _, s := range value("--settings") {
		if _, err := os.Stat(s); err != nil {
			t.Errorf("--settings %q names no file", redact(s))
		}
	}
	for _, a := range argv[1:] {
		if a == "C:" || strings.HasPrefix(a, `\\`) || strings.Contains(a, `'\\'`) {
			t.Errorf("a split path in claude's arguments: %q", redact(a))
		}
	}
}

func checkNoStartFiles(t *testing.T, dir string) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(dir, startScriptPrefix+"*.sh"))
	if len(left) != 0 {
		t.Errorf("start files left in the node's directory: %q", redactAll(left))
	}
}

// claudeArgv is the argv of the process named exe whose command line holds id (the session flag), as Windows splits it.
func claudeArgv(t *testing.T, id, exe string) []string {
	t.Helper()
	if id == "" {
		t.Fatal("no session id to find the process by")
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		for _, p := range winProcesses(t) {
			if strings.EqualFold(p.Name, exe) && strings.Contains(p.CommandLine, id) {
				argv, err := windows.DecomposeCommandLine(p.CommandLine)
				if err != nil {
					t.Fatalf("split %q: %v", redact(p.CommandLine), err)
				}
				return argv
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %s with %s in its command line", exe, id)
		}
		time.Sleep(500 * time.Millisecond) // sleep-ok: the real Windows process table, polled
	}
}

// waitGone waits for the claude of id to exit after its session is closed, and ends it if it does not.
func waitGone(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var left []winProcess
		for _, p := range winProcesses(t) {
			if strings.EqualFold(p.Name, "claude.exe") && strings.Contains(p.CommandLine, id) {
				left = append(left, p)
			}
		}
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			for _, p := range left {
				t.Errorf("claude.exe %d of %s still runs after its session closed; ending it", p.ProcessID, id)
				_ = exec.Command("taskkill", "/PID", strconv.Itoa(p.ProcessID), "/T", "/F").Run()
			}
			return
		}
		time.Sleep(500 * time.Millisecond) // sleep-ok: the real Windows process table, polled
	}
}

type winProcess struct {
	ProcessID       int    `json:"ProcessId"`
	ParentProcessID int    `json:"ParentProcessId"`
	Name            string `json:"Name"`
	CommandLine     string `json:"CommandLine"`
}

// winProcesses lists every process with its command line, from Win32_Process (not the node's own PEB reader).
func winProcesses(t *testing.T) []winProcess {
	t.Helper()
	script := `[Console]::OutputEncoding = [Text.Encoding]::UTF8; ConvertTo-Json -Compress -InputObject @(Get-CimInstance Win32_Process | Select-Object ProcessId,ParentProcessId,Name,CommandLine)`
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePS(script)).Output()
	if err != nil {
		t.Fatalf("Win32_Process: %v", err)
	}
	var ps []winProcess
	if err := json.Unmarshal(bytes.TrimPrefix(out, []byte("\xef\xbb\xbf")), &ps); err != nil {
		t.Fatalf("Win32_Process: %v", err)
	}
	return ps
}

func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, r := range u {
		b[2*i], b[2*i+1] = byte(r), byte(r>>8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// chain is p and its parents, innermost first: claude.exe ← bash.exe ← powershell.exe ← herdr.exe.
func chain(procs []winProcess, p winProcess) string {
	by := map[int]winProcess{}
	for _, q := range procs {
		by[q.ProcessID] = q
	}
	names := []string{p.Name}
	for i, cur := 0, p; i < 8; i++ {
		parent, ok := by[cur.ParentProcessID]
		if !ok || parent.ProcessID == cur.ProcessID {
			break
		}
		names = append(names, parent.Name)
		cur = parent
	}
	return strings.Join(names, " ← ")
}

func descendsFromPane(procs []winProcess, p winProcess) bool {
	return strings.Contains(chain(procs, p), "herdr.exe")
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(strings.TrimRight(a, `\/`)), filepath.Clean(strings.TrimRight(b, `\/`)))
}

// agentCwd is the folder the node lists the Agent in, "" when it does not say.
func agentCwd(t *testing.T, n *Node, id string) string {
	t.Helper()
	if a, ok := n.agent(id); ok {
		return a.Cwd
	}
	return ""
}

// firstUserText is the text of the first user message in id's transcript.
func firstUserText(t *testing.T, n *Node, id string) string {
	t.Helper()
	p := n.transcriptPath(id)
	if p == "" {
		t.Fatalf("no transcript for %s", id)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var e struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Type != "user" {
			continue
		}
		var s string
		if json.Unmarshal(e.Message.Content, &s) == nil {
			return s
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(e.Message.Content, &parts) == nil {
			for _, p := range parts {
				if p.Type == "text" {
					return p.Text
				}
			}
		}
	}
	return ""
}

func readTail(c *herdr.Client, pane string) string {
	if pane == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s, err := c.PaneRead(ctx, pane, "recent-unwrapped", 60)
	if err != nil {
		return "(read: " + err.Error() + ")"
	}
	return s
}

func reloadHerdrConfig(t *testing.T, herdrBin, sock string) {
	t.Helper()
	cmd := exec.Command(herdrBin, "server", "reload-config")
	cmd.Env = append(os.Environ(), "HERDR_SOCKET_PATH="+sock)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("herdr server reload-config: %v\n%s", err, out)
	}
}

// closeLiveWorkspaces closes the workspaces this run left in the test herdr.
func closeLiveWorkspaces(t *testing.T, c *herdr.Client) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	spaces, err := c.Workspaces(ctx)
	if err != nil {
		t.Logf("workspaces at the end: %v", err)
		return
	}
	for _, w := range spaces {
		_ = c.WorkspaceClose(ctx, w.ID)
	}
}

// redact shows the user's profile directory as %USERPROFILE% in every spelling a log line can hold it in.
func redact(s string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return s
	}
	slash := filepath.ToSlash(home)
	msys := "/" + strings.ToLower(slash[:1]) + slash[2:]
	for _, h := range []string{home, slash, msys, strings.ReplaceAll(slash, "/", "//")} {
		s = strings.ReplaceAll(s, h, "%USERPROFILE%")
	}
	if u := os.Getenv("USERNAME"); u != "" {
		s = strings.ReplaceAll(s, u, "<user>")
	}
	return s
}

func redactAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = redact(s)
	}
	return out
}

// sendLog is a pipe in front of the test herdr's that records what the node sends it: every pane.send_input is a line
// the node typed (its text) into a pane.
type sendLog struct {
	path    string
	mu      sync.Mutex
	all     []sentCall
	dialErr error // the last failure to reach the real herdr
}

type sentCall struct {
	method, pane, text string
	session            string   // pane.report_agent_session's agent_session_id
	argv               []string // and its resume_argv
}

func newSendLog(t *testing.T, realSock, path string) *sendLog {
	t.Helper()
	l, err := herdr.Listen(path)
	if err != nil {
		t.Fatalf("listen %s: %v", path, err)
	}
	s := &sendLog{path: path}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go s.relay(conn, realSock)
		}
	}()
	return s
}

func (s *sendLog) relay(client net.Conn, realSock string) {
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	server, err := herdr.Dial(ctx, realSock)
	cancel()
	if err != nil {
		s.mu.Lock()
		s.dialErr = err
		s.mu.Unlock()
		return
	}
	defer server.Close()
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(client, server)
		close(done)
	}()
	// Bytes go through as they come; whole lines are also read off to the recorder.
	_, _ = io.Copy(server, io.TeeReader(client, &sendLineSink{note: s.note}))
	_ = server.Close()
	<-done
}

// sendLineSink hands each complete line written to it to note.
type sendLineSink struct {
	buf  []byte
	note func([]byte)
}

func (w *sendLineSink) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.note(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
}

func (s *sendLog) note(line []byte) {
	var req struct {
		Method string `json:"method"`
		Params struct {
			PaneID  string   `json:"pane_id"`
			Text    string   `json:"text"`
			Session string   `json:"agent_session_id"`
			Argv    []string `json:"resume_argv"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &req) != nil {
		return
	}
	s.mu.Lock()
	s.all = append(s.all, sentCall{req.Method, req.Params.PaneID, req.Params.Text, req.Params.Session, req.Params.Argv})
	s.mu.Unlock()
}

// resumeFor is the pane and resume_argv of the last pane.report_agent_session for session id since call i.
func (s *sendLog) resumeFor(i int, id string) (pane string, argv []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.all[i:] {
		if c.method == "pane.report_agent_session" && c.session == id && len(c.argv) > 0 {
			pane, argv = c.pane, c.argv
		}
	}
	return pane, argv
}

func (s *sendLog) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.all)
}

// sentTo is the text of every pane.send_input into pane that typed something (not a bare key).
func (s *sendLog) sentTo(pane string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.all {
		if c.method == "pane.send_input" && c.pane == pane && c.text != "" {
			out = append(out, c.text)
		}
	}
	return out
}

func (s *sendLog) sentSince(i int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, c := range s.all[i:] {
		if c.method == "pane.send_input" && c.text != "" {
			out = append(out, fmt.Sprintf("%s: %s", c.pane, c.text))
		}
	}
	return out
}

func (s *sendLog) calledSince(i int, method string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.all[i:] {
		if c.method == method {
			return true
		}
	}
	return false
}

// lastPane is the pane of the last pane.send_input, or of the last call naming a pane.
func (s *sendLog) lastPane() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.all) - 1; i >= 0; i-- {
		if s.all[i].method == "pane.send_input" && s.all[i].pane != "" {
			return s.all[i].pane
		}
	}
	return ""
}
