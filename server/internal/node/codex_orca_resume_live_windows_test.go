//go:build orcacodexlive && windows && (!node_shard || node_codex)

package node

// A live check of #17044 on a real Windows machine (#23155): the node's own resume of an exited Codex thread in a new
// terminal of the user's running Orca. The node runs in this test process against that Orca (as in
// codex_orca_multiline_live_test.go), with a home, data directory and CODEX_HOME of its own, given to Codex in the
// launcher's words: Codex's model provider there is the local stub of codex_start_live_windows_test.go, so no account,
// sign-in or real model is used, and the node's Codex scans see only this test's Codex. The test's terminals open in
// the worktree Orca shows (the scratch folder is no repository), as a start outside any worktree does.
//
// 1. session.start with a launcher and a first message: a disposable Codex in a new Orca terminal; it answers.
// 2. Codex is quit (Ctrl+C twice) and its terminal closed: the thread has exited and nothing holds its rollout.
// 3. session.start with resume_session_id: the request the hub makes for the phone's Resume. Checked: a new Orca
//    terminal whose shell is Git Bash, a codex.exe there running `resume <thread id>` in that pane, the same rollout.
// 4. session.send: the resumed thread takes the next message in the same rollout, and the stub model answers it.
// Every terminal the test opens is closed at the end, and no Codex it started is left running.
//
//	PERSONA_TEST_BIN    a personad.exe built from this checkout (the resume runs its codex-start)
//	PERSONA_TEST_CODEX  the Codex CLI: a packaged codex.exe (for npm's install, the one under its
//	                    node_modules\@openai\codex-win32-x64\vendor\…\bin), or npm's codex.cmd, with which the resume
//	                    fails until #23170 is fixed; it need not be on PATH
//	ORCA_LIVE_META      the running Orca's orca-runtime.json (default: the desktop app's)
//
// go test -tags orcacodexlive -run TestOrcaCodexResumeLiveWindows ./internal/node/ -v -timeout 15m

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOrcaCodexResumeLiveWindows(t *testing.T) {
	bin, launcher := os.Getenv("PERSONA_TEST_BIN"), os.Getenv("PERSONA_TEST_CODEX")
	if bin == "" || launcher == "" {
		t.Skip("PERSONA_TEST_BIN (personad.exe from this checkout) / PERSONA_TEST_CODEX (a Codex CLI) not set")
	}
	if !filepath.IsAbs(bin) || !filepath.IsAbs(launcher) {
		t.Fatal("PERSONA_TEST_BIN and PERSONA_TEST_CODEX must be absolute paths")
	}
	meta := orcaLiveMeta()
	if _, err := os.Stat(meta); err != nil {
		t.Skipf("Orca not running: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	version, _ := exec.Command(launcher, "--version").Output()

	// What TestMain and herdrNode stub for the fakes, put back for the real terminal.
	realPaneEnv := paneEnvOfPID
	firstWait, firstRecover, firstPoll := firstPromptWait, firstPromptRecover, firstPromptPoll
	oldPaste := codexWaitsForPaste
	n, _, home := herdrNode(t)
	paneEnvOfPID = realPaneEnv
	firstPromptWait, firstPromptRecover, firstPromptPoll = firstWait, firstRecover, firstPoll
	codexWaitsForPaste = keysPaste
	t.Cleanup(func() { codexWaitsForPaste = oldPaste })
	home = longPath(home)
	n.home, n.dir, n.bin = home, filepath.Join(home, ".persona"), bin
	n.shellSettled = false // a real shell: wait for it as a start does (shellsettle.go)
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	codexHome := filepath.Join(home, ".codex")
	model := newCodexStubModel(t, codexHome)
	appendFile(t, filepath.Join(codexHome, "config.toml"), "check_for_update_on_startup = false\n")
	// The real process scan (who holds which rollout), seeing only this test's Codex: the user's own Codex processes and
	// homes stay out of it. A resident node runs the discovery that maps a pane to its thread in runCodex: a process
	// scan every 30 seconds and the home's index every 5 (not its hooks or app-server attaches, which write to homes).
	ours := func(found []codexProcess) []codexProcess {
		return slices.DeleteFunc(found, func(p codexProcess) bool { return !sameDir(p.home, codexHome) })
	}
	n.codices = newCodexRegistry()
	n.codices.scan = func() []codexProcess { return ours(scanCodexProcesses()) }
	n.codices.checked = func() ([]codexProcess, bool) {
		found, complete := scanCodexProcessesChecked()
		return ours(found), complete
	}
	n.configureCodex(proto.CodexConfig{})
	discovery, stopDiscovery := context.WithCancel(ctx)
	discovered := make(chan struct{})
	go func() {
		defer close(discovered)
		var scanAt time.Time
		for {
			if time.Since(scanAt) >= 30*time.Second {
				n.discoverCodex()
				scanAt = time.Now()
			}
			n.indexCodexHome(codexHome, time.Now().Add(n.codexHomeListBudget()))
			if !sleepCtx(discovery, 5*time.Second) {
				return
			}
		}
	}()
	t.Cleanup(func() { stopDiscovery(); <-discovered })
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	// The launcher carries the scratch home in its own words, so the Codex never runs in the user's ~/.codex, and names
	// the CLI under test by its path. PERSONA_TEST_CODEX is npm's codex.cmd or a packaged codex.exe: with codex.cmd
	// the started codex.exe keeps "codex.cmd" as its argv[0] (#23170).
	words := []string{"CODEX_HOME=" + codexHome, filepath.ToSlash(launcher)}
	t.Logf("launcher words: %q", words)
	withCodexLaunchers(t, map[string][]string{"cxlive": words})

	oc := &orcart.Client{MetaPath: meta}
	st, err := oc.Probe(ctx)
	if err != nil {
		t.Fatalf("status.get: %v", err)
	}
	h := newOrcaHost(oc)
	n.hosts = host.NewRegistry(h)
	n.eng.name = proto.EngineOrca
	t.Logf("Orca %s, capabilities include shell selection: %v; codex %s", st.AppVersion,
		strings.Contains(strings.Join(st.Capabilities, " "), orcart.CapShellSelection), strings.TrimSpace(string(version)))

	var opened []string // every pane this test's node opened, closed at the end
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), time.Minute)
		defer ccancel()
		for _, p := range ours(scanCodexProcesses()) { // also a pane a failed request did not name
			if pane := (host.PaneRef{Kind: host.Orca, ID: p.orcaPane}).String(); p.orcaPane != "" && !slices.Contains(opened, pane) {
				opened = append(opened, pane)
			}
		}
		for _, pane := range opened {
			quitLiveCodex(cctx, t, n, pane, codexHome)
			closeLivePane(cctx, t, h, oc, pane)
		}
		for _, p := range scanCodexProcesses() {
			if sameDir(p.home, codexHome) {
				t.Errorf("a Codex of this test still runs: pid %d", p.pid)
			}
		}
	})

	// 1. A disposable Codex, started the phone's way.
	began := time.Now()
	res, err := requestCtx(t, ctx, n, "session.start", map[string]any{"cwd": work, "launcher": "cxlive",
		"prompt": "Reply with the single word OK."})
	if s, _ := res["session"].(map[string]any); s != nil {
		if pane, _ := s["pane_id"].(string); pane != "" {
			opened = append(opened, pane)
		}
	}
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	first := decodeSessions(t, []any{res["session"]})[0]
	id := first.SessionID
	t.Logf("started thread %s in %s after %s", id, first.PaneID, time.Since(began).Round(100*time.Millisecond))
	path := n.codexPath(id)
	if path == "" {
		t.Fatalf("no rollout for %s", id)
	}
	waitLiveReply(t, path, 0)
	t.Logf("first screen:\n%s", liveScreen(ctx, n, first.PaneID))

	// 2. Codex exits and its terminal closes: a thread nothing runs.
	quitLiveCodex(ctx, t, n, first.PaneID, codexHome)
	closeLivePane(ctx, t, h, oc, first.PaneID)
	opened = opened[:0]
	if err := waitLive(ctx, time.Minute, func() bool {
		_ = n.refreshHosts(ctx)
		_, live := n.agent(id)
		return !live && !n.codexHeldNow(path)
	}); err != nil {
		t.Fatalf("thread %s still runs or is held: %v", id, err)
	}
	if !n.codexResumable(ctx, id) {
		t.Errorf("the exited thread is not offered Resume")
	}
	before, _ := os.Stat(path)

	// 3. The phone's Resume.
	began = time.Now()
	probe, stopProbe := context.WithCancel(ctx)
	probed := make(chan struct{})
	go func() { defer close(probed); probeLiveResume(probe, t, n, h, id, ours) }()
	res, err = requestCtx(t, ctx, n, "session.start", map[string]any{"resume_session_id": id})
	stopProbe()
	<-probed
	if s, _ := res["session"].(map[string]any); s != nil {
		if pane, _ := s["pane_id"].(string); pane != "" {
			opened = append(opened, pane)
		}
	}
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	resumed := decodeSessions(t, []any{res["session"]})[0]
	t.Logf("resume answered %s in %s after %s", resumed.SessionID, resumed.PaneID, time.Since(began).Round(100*time.Millisecond))
	if resumed.SessionID != id {
		t.Errorf("resumed %s, asked for %s", resumed.SessionID, id)
	}
	if resumed.PaneID == first.PaneID || resumed.PaneID == "" {
		t.Errorf("not a new terminal: %q (the first was %q)", resumed.PaneID, first.PaneID)
	}
	pane := host.ParsePane(resumed.PaneID)
	if p, supported, err := h.Inspect(ctx, pane.ID); err != nil || !supported {
		t.Logf("Orca cannot say what runs in %s: %v (supported %v)", pane.ID, err, supported)
	} else {
		t.Logf("Orca says %q is in front in the new terminal", p.Foreground())
	}
	var proc codexProcess
	if err := waitLive(ctx, 30*time.Second, func() bool {
		for _, p := range scanCodexProcesses() {
			if sameDir(p.home, codexHome) {
				proc = p
				return true
			}
		}
		return false
	}); err != nil {
		t.Fatalf("no Codex of this test runs after the resume")
	}
	cmdline := processCommandLine(t, proc.pid)
	t.Logf("codex.exe pid %d, pane %q, command line: %s", proc.pid, proc.orcaPane, cmdline)
	chain := processChain(uint32(proc.pid))
	t.Logf("its process chain: %s", strings.Join(chain, " <- "))
	if len(chain) < 3 || chain[1] != "personad.exe" || chain[2] != "bash.exe" {
		t.Errorf("the resumed Codex does not run under codex-start in the terminal's Git Bash")
	}
	if !strings.Contains(cmdline, "resume "+id) {
		t.Errorf("the Codex in the new terminal does not run `resume %s`", id)
	}
	if proc.orcaPane != pane.ID {
		t.Errorf("the Codex runs in pane %q, the resume answered %q", proc.orcaPane, pane.ID)
	}
	if got := n.codexPath(id); got != path {
		t.Errorf("the thread's rollout moved: %s, was %s", got, path)
	}
	t.Logf("resumed screen:\n%s", liveScreen(ctx, n, resumed.PaneID))

	// 4. The thread goes on: the next message lands in the same rollout and is answered.
	off := before.Size()
	marker := "persona-23155-" + newUUID()[:8]
	msg := "Resume check " + marker + ": reply with the single word OK."
	if _, err := requestCtx(t, ctx, n, "session.send", map[string]any{"session_id": id, "text": msg, "client_msg_id": marker}); err != nil {
		t.Errorf("send to the resumed thread: %v", err)
	}
	if err := waitLive(ctx, 90*time.Second, func() bool { return rolloutHasUserText(path, marker) }); err != nil {
		t.Errorf("the resumed thread never took the message: %v\n%s", err, liveScreen(ctx, n, resumed.PaneID))
	}
	waitLiveReply(t, path, off)
	model.sawInput(t, msg)
	var threads []string
	for _, r := range rollouts(codexHome) {
		if sameDir(r.cwd, work) {
			threads = append(threads, r.id)
		}
	}
	if len(threads) != 1 || threads[0] != id {
		t.Errorf("threads in the work folder: %v, want only %s", threads, id)
	}
	t.Logf("after the message:\n%s", liveScreen(ctx, n, resumed.PaneID))
}

// waitLiveReply waits for a completed turn with a reply written past off in the rollout at path.
func waitLiveReply(t *testing.T, path string, off int64) {
	t.Helper()
	var reply string
	waitWithin(t, 2*time.Minute, "Codex's reply", func() bool {
		b, err := os.ReadFile(path)
		if err != nil || int64(len(b)) <= off {
			return false
		}
		tail := filepath.Join(t.TempDir(), "tail.jsonl")
		if os.WriteFile(tail, b[off:], 0o600) != nil {
			return false
		}
		var done bool
		reply, done = rolloutReply(tail)
		return done && reply != ""
	})
	t.Logf("reply: %q", reply)
}

// quitLiveCodex quits the Codex in pane (Ctrl+C twice, as a person leaves it) and waits until no Codex of this test's
// home runs there.
func quitLiveCodex(ctx context.Context, t *testing.T, n *Node, pane, codexHome string) {
	ref := host.ParsePane(pane)
	running := func() bool {
		for _, p := range scanCodexProcesses() {
			if sameDir(p.home, codexHome) && p.orcaPane == ref.ID {
				return true
			}
		}
		return false
	}
	for i := 0; i < 3 && running(); i++ {
		_ = n.sendKeys(ctx, pane, "ctrl+c")
		sleepCtx(ctx, 500*time.Millisecond)
		_ = n.sendKeys(ctx, pane, "ctrl+c")
		_ = waitLive(ctx, 10*time.Second, func() bool { return !running() })
	}
	if running() {
		t.Errorf("the Codex in %s did not quit", pane)
		return
	}
	t.Logf("the Codex in %s quit", pane)
}

// closeLivePane closes the Orca terminal of pane and checks it is gone.
func closeLivePane(ctx context.Context, t *testing.T, h *orcaHost, oc *orcart.Client, pane string) {
	ref := host.ParsePane(pane)
	term, err := h.Terminal(ctx, ref.ID, true)
	if err != nil {
		t.Logf("terminal of %s: %v (already closed?)", pane, err)
		return
	}
	if err := oc.CloseVerified(ctx, term.Target()); err != nil {
		t.Errorf("closing the test terminal %s: %v", pane, err)
		return
	}
	t.Logf("closed the test terminal %s", pane)
}

// processCommandLine is pid's command line, as Windows has it.
func processCommandLine(t *testing.T, pid int) string {
	out, err := exec.Command("powershell.exe", "-NoProfile", "-Command",
		"(Get-CimInstance Win32_Process -Filter 'ProcessId="+strconv.Itoa(pid)+"').CommandLine").Output()
	if err != nil {
		t.Logf("command line of %d: %v", pid, err)
	}
	return strings.TrimSpace(string(out))
}

// processChain is pid's image name and its ancestors', innermost first.
func processChain(pid uint32) []string {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)
	type entry struct {
		parent uint32
		name   string
	}
	all := map[uint32]entry{}
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		all[e.ProcessID] = entry{e.ParentProcessID, windows.UTF16ToString(e.ExeFile[:])}
	}
	var out []string
	for i := 0; i < 12; i++ {
		x, ok := all[pid]
		if !ok {
			break
		}
		out = append(out, x.name)
		pid = x.parent
	}
	return out
}

// probeLiveResume logs, every 5 seconds while a resume waits, what the node can see of the resumed Codex: its process
// and pane, the Orca host's agent there, the node's binding and its pane identity read.
func probeLiveResume(ctx context.Context, t *testing.T, n *Node, h *orcaHost, id string, ours func([]codexProcess) []codexProcess) {
	for sleepCtx(ctx, 5*time.Second) {
		procs := ours(scanCodexProcesses())
		if len(procs) == 0 {
			t.Logf("probe: no Codex of this test yet")
			continue
		}
		p := procs[0]
		pane := host.PaneRef{Kind: host.Orca, ID: p.orcaPane}
		a, err := h.Agent(ctx, pane)
		if err != nil {
			t.Logf("probe: pid %d pane %q: Orca host: %v", p.pid, p.orcaPane, err)
			continue
		}
		n.mu.Lock()
		bound := n.panes[pane.String()]
		n.mu.Unlock()
		live, ok := n.agent(id)
		look, lookOK := n.codexPaneIdentity(*a, bound, false, map[string]host.Agent{}, time.Now().Add(2*time.Second))
		src, srcOK := n.codexSource(id)
		t.Logf("probe: pid %d pane %q: host agent %q status %q reported %q; bound %q; node agent %v (%q); identity %+v ok %v; source %v home %q thread %q path %q",
			p.pid, p.orcaPane, a.Agent, a.AgentStatus, a.SessionID(), bound, ok, live.PaneID, look, lookOK, srcOK, src.home, src.thread, src.path)
		scanned, scanErr := scanOrcaProcsOS()
		var keys []string
		for k := range scanned {
			keys = append(keys, k)
		}
		raw, _, _ := listWinProcs(func(name string) bool { return name == "codex" }, orcaPaneEnv, orcaLegacyPaneEnv, herdrPaneEnv, herdrCorePaneEnv)
		for _, w := range raw {
			t.Logf("probe: codex.exe pid %d ppid %d argv0 %q agent %q env %v", w.pid, w.ppid, w.argv[0], agentOfCmd(w.argv), w.env)
		}
		t.Logf("probe: Orca scan err %v; its panes %v; this pane %v", scanErr, keys, scanned[p.orcaPane])
	}
}

// rolloutHasUserText: the rollout at path has a user message with text in it (the thread took that message).
func rolloutHasUserText(path, text string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, text) && (strings.Contains(l, `"user_message"`) || strings.Contains(l, `"role":"user"`)) {
			return true
		}
	}
	return false
}
