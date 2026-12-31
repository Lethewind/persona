//go:build !node_shard || node_host

package node

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	termherdr "github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/secgate/readonlyreport"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// The process-wide no-real-herdr default for launchHerdr and herdr.ReportSeq lives in the untagged
// testkit_node_shard_test.go init so every shard binary gets it; tests of starting replace launchHerdr (withLaunchHerdr).

// Down, installed and allowed: the server is started once, from the login shell's herdr, and the call returns once
// its socket answers — eight requests at once (a burst from the phone) still start one server.
func TestEnsureHerdrStartsOneServer(t *testing.T) {
	n, sock := downHerdrNode(t)
	fl := &fakeLaunch{gate: make(chan struct{})}
	withLaunchHerdr(t, fl)
	t.Cleanup(func() {
		select {
		case <-fl.gate:
		default:
			close(fl.gate)
		}
	})
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = n.ensureHerdr(context.Background(), "test")
		}()
	}
	waitWithin(t, 5*time.Second, "the one server start shared by concurrent callers", func() bool {
		return fl.starts.Load() == 1
	})
	close(fl.gate)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if got := fl.starts.Load(); got != 1 {
		t.Fatalf("%d servers started, want 1", got)
	}
	if fl.bins[0] != "/opt/test/bin/herdr" || !herdrAlive(context.Background(), sock) {
		t.Fatalf("started %v; alive %v", fl.bins, herdrAlive(context.Background(), sock))
	}
	// Running now: the next request does not start another.
	if err := n.ensureHerdr(context.Background(), "test"); err != nil || fl.starts.Load() != 1 {
		t.Fatalf("again: %v, %d starts", err, fl.starts.Load())
	}
}

// A herdr that answers is left alone; so is a machine whose engine is not classic herdr (Herdr App's herdr-core has its
// own lifecycle), and one where the user turned starting off — then a `herdr server stop` stays stopped.
func TestEnsureHerdrLeavesItAlone(t *testing.T) {
	t.Run("running", func(t *testing.T) {
		n, sock := downHerdrNode(t)
		fl := &fakeLaunch{}
		withLaunchHerdr(t, fl)
		_ = os.MkdirAll(filepath.Dir(sock), 0o700)
		serveSocket(t, sock)
		if err := n.ensureHerdr(context.Background(), "test"); err != nil || fl.starts.Load() != 0 {
			t.Fatalf("%v, %d starts", err, fl.starts.Load())
		}
	})
	for _, engine := range []string{proto.EngineHerdrCore, proto.EngineOrca, proto.EngineRex, proto.EnginePaseo, proto.EngineCindy, proto.EngineT3Code} {
		t.Run(engine, func(t *testing.T) {
			n, _ := downHerdrNode(t)
			n.eng.name = engine
			fl := &fakeLaunch{}
			withLaunchHerdr(t, fl)
			if err := n.ensureHerdr(context.Background(), "test"); err != nil || fl.starts.Load() != 0 {
				t.Fatalf("%v, %d starts", err, fl.starts.Load())
			}
		})
	}
	t.Run("off", func(t *testing.T) {
		n, _ := downHerdrNode(t)
		fl := &fakeLaunch{}
		withLaunchHerdr(t, fl)
		if _, err := request(t, n, "node.configure", map[string]any{"herdr_autostart": false}); err != nil {
			t.Fatal(err)
		}
		if err := n.ensureHerdr(context.Background(), "test"); err != nil || fl.starts.Load() != 0 {
			t.Fatalf("%v, %d starts", err, fl.starts.Load())
		}
		// Turned on again (and a node.configure that does not mention it leaves it as it is).
		_, _ = request(t, n, "node.configure", map[string]any{"herdr_autostart": true})
		_, _ = request(t, n, "node.configure", map[string]any{"botmux": false})
		if err := n.ensureHerdr(context.Background(), "test"); err != nil || fl.starts.Load() != 1 {
			t.Fatalf("on again: %v, %d starts", err, fl.starts.Load())
		}
	})
}

// herdr.server.status is what the hub asks when an app reads the Agents list's herdr row (#1916): it follows the
// socket, not what node.info said when the node connected.
func TestHerdrServerStatus(t *testing.T) {
	n, sock := downHerdrNode(t)
	status := func() map[string]any {
		t.Helper()
		out, err := request(t, n, "herdr.server.status", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := status(); got["running"] != false || got["known"] != true {
		t.Fatalf("down: %v", got)
	}
	_ = os.MkdirAll(filepath.Dir(sock), 0o700)
	serveSocket(t, sock)
	if got := status(); got["running"] != true || got["known"] != true {
		t.Fatalf("up: %v", got)
	}
	n.hosts = herdrHosts(nil) // Herdr App's herdr-core: no classic socket, nothing claimed
	if got := status(); got["known"] != false {
		t.Fatalf("no classic herdr: %v", got)
	}
}

// herdr + Herdr App: the classic herdr half is started like herdr alone.
func TestEnsureHerdrStartsTheCombinedEnginesHerdr(t *testing.T) {
	n, _ := downHerdrNode(t)
	n.eng.name = proto.EngineHerdrBoth
	fl := &fakeLaunch{}
	withLaunchHerdr(t, fl)
	if err := n.ensureHerdr(context.Background(), "test"); err != nil || fl.starts.Load() != 1 {
		t.Fatalf("%v, %d starts", err, fl.starts.Load())
	}
}

// Not installed: nothing started, and the start is refused as before (engine_missing, the install hint).
func TestEnsureHerdrNotInstalled(t *testing.T) {
	n, _ := downHerdrNode(t)
	fl := &fakeLaunch{}
	withLaunchHerdr(t, fl)
	findHerdr = func(context.Context, string) string { return "" }
	if err := n.ensureHerdr(context.Background(), "test"); !errors.Is(err, errHerdrNotInstalled) || fl.starts.Load() != 0 {
		t.Fatalf("%v, %d starts", err, fl.starts.Load())
	}
	_, err := request(t, n, "session.start", map[string]any{"cwd": n.home})
	if !isRefusal(err, engineMissing) || !strings.Contains(err.Error(), "没装") {
		t.Fatalf("err %v", err)
	}
}

// A server that exits right after starting: the start is refused in the app's words (engine_missing, said that it
// did not come up), with why in the detail, and nothing created.
func TestStartWhenHerdrWillNotStart(t *testing.T) {
	n, _ := downHerdrNode(t)
	fl := &fakeLaunch{fail: errors.New("exit status 1: config.toml: parse error")}
	withLaunchHerdr(t, fl)
	_, err := request(t, n, "session.start", map[string]any{"cwd": n.home})
	if !isRefusal(err, engineMissing) || !strings.Contains(err.Error(), "自动启动也没成功") {
		t.Fatalf("err %v", err)
	}
	if fl.starts.Load() != 1 {
		t.Fatalf("%d starts", fl.starts.Load())
	}
	if d := refusalData(t, err); !strings.Contains(d, "parse error") {
		t.Fatalf("detail %s", d)
	}
}

// A start finds herdr down: the node starts it, then goes on to make the workspace in it — also a start into a
// workspace it names (a task's worktree, #4754), which goes straight to the tab.
func TestStartStartsHerdrFirst(t *testing.T) {
	useSignedInClaudeProbe(t)
	for _, ws := range []string{"", "w1"} {
		n, f, home := herdrNode(t)
		real := f.sock
		dir, err := os.MkdirTemp("/tmp", "hs")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		down := filepath.Join(dir, "herdr.sock")
		h := n.hosts.Get(host.Herdr).(*herdrHost)
		h.Client().Socket = down // herdr is not running…
		fl := &fakeLaunch{}
		withLaunchHerdr(t, fl)
		launchHerdr = func(_ context.Context, _, sock string) (<-chan error, error) { // …until it is started: the fake
			fl.starts.Add(1)
			return make(chan error), os.Symlink(real, sock)
		}
		f.reply("workspace.list", map[string]any{"workspaces": []any{}})
		f.reply("workspace.create", herdrFail{Code: "internal", Message: "stop here"})
		f.reply("tab.create", herdrFail{Code: "internal", Message: "stop here"})
		began := time.Now()
		params := map[string]any{"cwd": home}
		next := "workspace.list"
		if ws != "" {
			params["workspace_id"], next = ws, "tab.create"
		}
		_, _ = request(t, n, "session.start", params)
		if fl.starts.Load() != 1 || len(f.trace(next)) != 1 || time.Since(began) > 2*time.Second {
			t.Fatalf("workspace %q: %d starts in %s; calls %v", ws, fl.starts.Load(), time.Since(began), f.trace())
		}
	}
}

// Two nodes on one account with different data directories do not share one herdr server (#6482): the node of a
// custom PERSONA_HOME talks to a herdr session of its own, and starts that server with the session in its environment,
// so the panes (and the personad launch in them) belong to that node. The node of the default data directory keeps the
// default server, and a server already running there — started by another data directory's node before this — is not
// the custom node's.
func TestHerdrServerOfACustomDataDirIsItsOwn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the session layout is not checked on Windows")
	}
	home := t.TempDir()
	short, err := os.MkdirTemp("/tmp", "hs") // a unix socket's path is short (104 bytes on macOS)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(short) })
	cfg := filepath.Join(short, "cfg")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HERDR_SOCKET_PATH", "")
	t.Setenv("HERDR_SESSION", "")
	clientOf := func(persona string) *herdr.Client {
		t.Setenv("PERSONA_HOME", persona)
		return engineHostsFor(proto.EngineChoice{Hosts: []string{proto.EngineHerdr}}, nil)[0].(*herdrHost).Client()
	}
	def, a, b := clientOf(""), clientOf(filepath.Join(home, "test-a")), clientOf(filepath.Join(home, "test-b"))
	if def.Session != "" || def.Socket != filepath.Join(cfg, "herdr", "herdr.sock") {
		t.Fatalf("the default data directory moved: session %q, socket %s", def.Session, def.Socket)
	}
	if a.Session == "" || b.Session == "" || a.Session == b.Session || a.Socket == def.Socket || a.Socket == b.Socket {
		t.Fatalf("nodes share a server: %q %s / %q %s / default %s", a.Session, a.Socket, b.Session, b.Socket, def.Socket)
	}
	// A server answering on the default socket (another data directory's) is not an answer for the custom node.
	if err = os.MkdirAll(filepath.Dir(def.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := herdr.Listen(def.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if !herdrAlive(context.Background(), def.Socket) || herdrAlive(context.Background(), a.Socket) {
		t.Fatalf("default alive %v, custom alive %v", herdrAlive(context.Background(), def.Socket), herdrAlive(context.Background(), a.Socket))
	}
	// What the server of the custom directory starts with.
	env := termherdr.WithSession(termherdr.ServerEnv(append(os.Environ(), "ANTHROPIC_API_KEY=sk-test"), "/bin/sh", nil), a.Session)
	if !slices.Contains(env, "HERDR_SESSION="+a.Session) || slices.Contains(env, "ANTHROPIC_API_KEY=sk-test") {
		t.Fatalf("server env %q", env)
	}
	if got := termherdr.WithSession([]string{"HOME=/h"}, ""); !slices.Equal(got, []string{"HOME=/h"}) {
		t.Fatalf("default server env changed: %q", got)
	}
	for _, own := range []string{"HERDR_SESSION=mine", "HERDR_SOCKET_PATH=/s/h.sock"} { // what the user set stands
		if got := termherdr.WithSession([]string{own}, a.Session); !slices.Equal(got, []string{own}) {
			t.Fatalf("%s overridden: %q", own, got)
		}
	}
}

// The node starting with herdr down starts it — after the hub said it may (node.configure), not before.
func TestHerdrAtNodeStartWaitsForTheHub(t *testing.T) {
	n, _ := downHerdrNode(t)
	fl := &fakeLaunch{}
	withLaunchHerdr(t, fl)
	prev := termherdr.StartWait
	termherdr.StartWait = time.Hour
	t.Cleanup(func() { termherdr.StartWait = prev })
	done := make(chan struct{})
	go func() { n.herdrAtStart(context.Background()); close(done) }()
	// A hub that never answers leaves the start blocked until its timeout; no fixed sleep is needed to check this.
	select {
	case <-done:
		t.Fatal("herdrAtStart returned before the hub answered")
	case <-time.After(time.Second):
	}
	if fl.starts.Load() != 0 {
		t.Fatal("started before the hub said")
	}
	n.hstart.SetAutostart(false)
	<-done
	if fl.starts.Load() != 0 {
		t.Fatal("started although turned off")
	}

	n2, _ := downHerdrNode(t)
	termherdr.StartWait = 10 * time.Millisecond // an older hub never says: on
	n2.herdrAtStart(context.Background())
	if fl.starts.Load() != 1 {
		t.Fatalf("%d starts", fl.starts.Load())
	}
}

// The resume command herdr runs for a Persona-started Claude: herdr told it is Claude (HERDR_AGENT, as at the start),
// the launcher and Persona's flags, quoted without apostrophes (herdr refuses them), never a bare `claude --resume`.
func TestClaudeResumeArgv(t *testing.T) {
	n, home := testNode(t)
	n.dir, n.bin = filepath.Join(home, ".persona"), "/Users/me/.persona/bin/personad"
	n.setManaged([]proto.ManagedLauncher{{Name: "work_gw", BaseURL: "https://gateway.example.com", Model: "m"}})
	argv, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "work_gw", Settings: "/Users/me/.persona/launcher-settings/work_gw.json",
		Model: "opus[1m]", Hooks: "/Users/me/my hooks"}, startID)
	want := inAgentEnv(n.dir, "HERDR_AGENT=claude /Users/me/.persona/bin/personad launch work_gw --resume "+startID+
		" --settings /Users/me/.persona/launcher-settings/work_gw.json --mcp-config "+filepath.Join(n.dir, "mcp.json")+
		" --allowedTools "+ownToolsRule+` --model "opus[1m]" --plugin-dir "/Users/me/my hooks"`, dquote)
	if !ok || len(argv) != 2 || argv[0] != "eval" || argv[1] != want {
		t.Fatalf("argv %q\nwant eval %q", argv, want)
	}
	if strings.Contains(argv[1], "'") {
		t.Fatal("an apostrophe in resume_argv")
	}
	for _, v := range []string{`a "b" $c \d` + "`e` ${HOME} $(id) !x", "plain/path-1.json", "opus[1m]", "中文 目录"} {
		out, err := exec.Command("/bin/sh", "-c", "printf %s "+dquote(v)).Output()
		if err != nil || string(out) != v {
			t.Errorf("dquote(%q) = %s: the shell read %q (%v)", v, dquote(v), out, err)
		}
	}
	// A path with an apostrophe cannot be said: no resume command (and the start is not failed for it).
	if _, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude", Settings: "/Users/me/it's/s.json"}, startID); ok {
		t.Fatal("apostrophe accepted")
	}
	// Neither can a control character (herdr: invalid_resume_argv) nor a command over herdr's 8 KiB.
	if _, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude", Settings: "/Users/me/a\nb/s.json"}, startID); ok {
		t.Fatal("control character accepted")
	}
	if _, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude", Model: strings.Repeat("m", termherdr.MaxResumeArgv)}, startID); ok {
		t.Fatal("over 8 KiB accepted")
	}
	// A shell-function launcher that passes its own --settings (a gateway's): the launcher, its flags and Persona's.
	if argv, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "super_relay", Settings: "/Users/me/.config/gw/super-relay.settings.json",
		Model: "opus"}, startID); !ok || argv[1] != inAgentEnv(n.dir, "HERDR_AGENT=claude super_relay --resume "+startID+
		" --settings /Users/me/.config/gw/super-relay.settings.json --mcp-config "+filepath.Join(n.dir, "mcp.json")+
		" --allowedTools "+ownToolsRule+" --model opus", dquote) {
		t.Fatalf("argv %q", argv)
	}
	// claude_start_dir (#1459) stays in the command: "$HOME" expands in the restored pane's shell.
	d := "~/.claude-work"
	n.claudeStartDir.Store(&d)
	if argv, _ := n.claudeResumeArgv(claudeLaunch{Launcher: "claude"}, startID); !strings.HasPrefix(argv[1],
		inAgentEnv(n.dir, `HERDR_AGENT=claude CLAUDE_CONFIG_DIR="$HOME"/.claude-work claude --resume `+startID, dquote)) {
		t.Fatalf("argv %q", argv)
	}
	// A Codex's resume says it is Codex; a compatible CLI and pi have no name in herdr: nothing in front.
	// Codex in a read-only mode reports through its grant again; a visitor's Pi stays behind the visitor's parent, as its
	// first start did.
	pi := "pi --approve --session " + startID
	for _, tc := range []struct {
		spec agentLaunch
		want string
	}{
		{agentLaunch{Agent: "codex", Launcher: "cx"}, dquote(n.bin) + " codex-start --herdr-resume --launcher cx resume " + startID},
		{agentLaunch{Agent: "codex", Launcher: "cx", Mode: proto.ModePlan}, dquote(n.bin) + " codex-start --herdr-resume " + readonlyreport.HerdrRestoreFlag + " --launcher cx resume " + startID},
		{agentLaunch{Agent: "codex", Launcher: "cx", DispatchReadonly: true}, dquote(n.bin) + " codex-start --herdr-resume " + readonlyreport.HerdrRestoreFlag + " --launcher cx resume " + startID},
		{agentLaunch{Agent: "codex", Launcher: "cx", Mode: proto.ModePlan, Visitor: true}, dquote(n.bin) + " codex-start --herdr-resume --launcher cx resume " + startID},
		{agentLaunch{Agent: traexAgent, Launcher: "tx"}, "tx resume " + startID},
		{agentLaunch{Agent: piAgent, Launcher: "pi"}, "HERDR_AGENT=pi " + pi},
		{agentLaunch{Agent: piAgent, Launcher: "pi", Visitor: true}, "HERDR_AGENT=pi " + nodekit.VisitorTyped(n.bin, startID, pi, "pi", dquote)},
	} {
		if argv, ok := n.agentResumeArgv(tc.spec, startID); !ok || argv[1] != inAgentEnv(n.dir, tc.want, dquote) {
			t.Errorf("%+v: argv %q, want eval %q", tc.spec, argv, tc.want)
		}
	}
}

// After a herdr restart, herdr resumes Persona's Claude with Persona's command (regression #1879: the restore ran a
// bare `claude --resume <id>` in each pane, which dropped the gateway, the MCP config and the hooks). The pane's
// Claude moving to another session (/clear) moves the command with it; a SessionStart of the same session, or in a
// pane Persona did not start (the user's own claude), reports nothing.
func TestPersonaClaudeIsNotResumedBare(t *testing.T) {
	n, f, home := herdrNode(t)
	launch := n.hosts.Get(host.Herdr).(*herdrHost)
	spec := claudeLaunch{Launcher: "work_claude", Settings: filepath.Join(personaDir(home), "claude-settings.json")}
	n.holdResume(context.Background(), launch, "w1:p2", startID, spec)
	cmd := func(id string) string { return resumeCmd("work_claude", "--resume "+id, personaDir(home)) }
	held := resumeHeld("w1:p2", startID, cmd(startID))
	assertTrace(t, f.trace(), held[:])
	for _, c := range f.calls() {
		if argv, ok := c.Params["resume_argv"].([]any); ok && strings.HasPrefix(argv[1].(string), "claude --resume") {
			t.Fatalf("bare resume: %v", argv)
		}
	}

	f.reset()
	n.resumeOnSessionStart("w1:p2", startID) // the same session: already said
	n.resumeOnSessionStart("w1:p9", sidB)    // a pane Persona did not start
	waitWithin(t, time.Second, "the unchanged resume state", func() bool {
		started, _ := n.launches.Of("w1:p2")
		_, other := n.launches.Of("w1:p9")
		return started.ID == startID && !other
	})
	assertTrace(t, f.trace(), nil)

	n.resumeOnSessionStart("w1:p2", sidB) // /clear: a new session in the same pane
	waitCalls(t, f, "pane.report_agent_session", 1)
	moved := resumeHeld("w1:p2", sidB, cmd(sidB))
	assertTrace(t, f.trace(), moved[:])
}

// Persona's Claudes already running when this node came up (started by an older node, or before it restarted) get
// their resume command once the node sees them; the user's own claude in the next pane does not.
func TestRunningPersonaClaudeGetsItsResumeCommand(t *testing.T) {
	n, f, home := herdrNode(t)
	recordtest.Put(n.state, startID, recordtest.Row{Pane: "w1:p2", Launcher: "work_claude", Cwd: home, StartedAt: time.Now()})
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		claudeAgent(startID, proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, ""),
		claudeAgent(sidB, proto.StatusIdle, "w1:p3", "w1:t3", "w1", home, ""), // the user's own
	}, nil))
	listSessions(t, n)
	waitCalls(t, f, "pane.report_agent_session", 1)
	waitReports(n, "w1:p2")
	reports := f.trace("pane.report_agent_session")
	if len(reports) != 1 || !strings.Contains(reports[0], `"pane_id":"w1:p2"`) ||
		!strings.Contains(reports[0], `"eval",`+jsonPrefix(inAgentEnv(n.dir, "HERDR_AGENT=claude work_claude --resume "+startID, dquote))) {
		t.Fatalf("reports %v", reports)
	}
	// Once: the next refresh reports nothing again.
	listSessions(t, n)
	waitReports(n, "w1:p2")
	if got := f.trace("pane.report_agent_session"); len(got) != 1 {
		t.Fatalf("reported again: %v", got)
	}
}

// herdr keeps a reported resume command only while the server that took it runs, and herdr before 0.9.2 took none at
// all: on a user's machine an upgrade from 0.9.0 by live handoff left every Persona Agent with herdr's bare
// `claude --resume`. A pane whose server is a new one (its socket bound anew) gets its full command again, once.
func TestPersonaClaudeResumeFollowsANewHerdrServer(t *testing.T) {
	n, f, home := herdrNode(t)
	launch := n.hosts.Get(host.Herdr).(*herdrHost)
	spec := claudeLaunch{Launcher: "work_claude", Settings: filepath.Join(personaDir(home), "claude-settings.json")}
	n.holdResume(context.Background(), launch, "w1:p2", startID, spec)
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(startID, proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, "")}, nil))
	f.reset()
	listSessions(t, n) // the same server: nothing to say
	waitReports(n, "w1:p2")
	if got := f.trace("pane.report_agent_session"); len(got) != 0 {
		t.Fatalf("reported to the same server: %v", got)
	}

	later := time.Now().Add(time.Minute) // a new server: the socket bound anew
	if err := os.Chtimes(f.sock, later, later); err != nil {
		t.Fatal(err)
	}
	listSessions(t, n)
	waitCalls(t, f, "pane.report_agent_session", 1)
	reports := f.trace("pane.report_agent_session")
	if len(reports) != 1 || !strings.Contains(reports[0], `"pane_id":"w1:p2"`) ||
		!strings.Contains(reports[0], `"eval",`+jsonPrefix(resumeCmd("work_claude", "--resume "+startID, personaDir(home)))) {
		t.Fatalf("reports %v", reports)
	}
	listSessions(t, n) // reported to this server: once
	waitReports(n, "w1:p2")
	if got := f.trace("pane.report_agent_session"); len(got) != 1 {
		t.Fatalf("reported again: %v", got)
	}
}

// herdr before 0.9.2 answers ok to a resume command and keeps none (#11792: a power cut restarted a 0.9.1 server,
// which resumed four Persona Agents with its bare `claude --resume <id>`, off their launcher, while the node took
// every report as held and said nothing). On such a server the node reports nothing, says once per server why, and
// gives the command once the pane's server is a new one that keeps it (an upgrade).
func TestResumeCommandOnAHerdrThatDropsIt(t *testing.T) {
	n, f, home := herdrNode(t)
	var logs syncBuffer
	n.logger = log.New(&logs, "", 0)
	f.reply("ping", map[string]any{"version": "0.9.1"})
	launch := n.hosts.Get(host.Herdr).(*herdrHost)
	spec := claudeLaunch{Launcher: "work_claude", Settings: filepath.Join(personaDir(home), "claude-settings.json")}
	n.holdResume(context.Background(), launch, "w1:p2", startID, spec)
	n.holdResume(context.Background(), launch, "w1:p3", sidB, spec)
	if got := f.trace("pane.report_agent_session", "pane.clear_agent_authority", "pane.report_agent"); len(got) != 0 {
		t.Fatalf("reported to a herdr that drops it: %v", got)
	}
	if got := strings.Count(logs.String(), "0.9.1"); got != 1 { // lines naming this herdr, in whatever words
		t.Fatalf("warned %d times, want once for the server:\n%s", got, logs.String())
	}
	held, _ := n.launches.Of("w1:p2")
	server := held.Server
	if server == "" || server != launch.Client().ServerID() {
		t.Fatalf("not settled against this server: %q", server)
	}

	// The upgrade (a live handoff, a restart on the new binary): a new server that keeps the command.
	f.reply("ping", map[string]any{"version": "0.9.5"})
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(f.sock, later, later); err != nil {
		t.Fatal(err)
	}
	f.reply("session.snapshot", snapshot(nil, nil, []any{claudeAgent(startID, proto.StatusIdle, "w1:p2", "w1:t2", "w1", home, "")}, nil))
	listSessions(t, n)
	waitCalls(t, f, "pane.report_agent_session", 1)
	waitReports(n, "w1:p2")
	reports := f.trace("pane.report_agent_session")
	if len(reports) != 1 || !strings.Contains(reports[0], `"pane_id":"w1:p2"`) ||
		!strings.Contains(reports[0], `"eval",`+jsonPrefix(resumeCmd("work_claude", "--resume "+startID, personaDir(home)))) {
		t.Fatalf("reports %v", reports)
	}
}

// Persona's Codex and other agents (a compatible CLI, pi) also get resume commands through their launcher,
// instead of herdr falling back to bare builtin resume.
func TestPersonaOtherAgentsResumeWithLauncher(t *testing.T) {
	n, f, home := herdrNode(t)
	launch := n.hosts.Get(host.Herdr).(*herdrHost)

	// 1. Direct holdResume on codex
	spec := agentLaunch{Agent: "codex", Launcher: "work_codex", ID: startID}
	n.holdResume(context.Background(), launch, "w1:p4", startID, spec)
	held := resumeHeldAgent("codex", "w1:p4", startID, inAgentEnv(n.dir, dquote(n.bin)+" codex-start --herdr-resume --launcher work_codex resume "+startID, dquote))
	assertTrace(t, f.trace(), held[:])

	// 2. Backfill for running Codex agent
	f.reset()
	recordtest.Put(n.state, sidB, recordtest.Row{Pane: "w1:p5", Launcher: "custom_traex", Cwd: home, StartedAt: time.Now()})
	f.reply("session.snapshot", snapshot(nil, nil, []any{
		agentOf("traex", sidB, proto.StatusIdle, "w1:p5", "w1:t5", "w1", home, ""),
		agentOf("codex", "00000000-0000-4000-8000-000000000099", proto.StatusIdle, "w1:p6", "w1:t6", "w1", home, ""), // user's own
	}, nil))
	listSessions(t, n)
	waitCalls(t, f, "pane.report_agent_session", 1)
	waitReports(n, "w1:p2")
	reports := f.trace("pane.report_agent_session")
	if len(reports) != 1 || !strings.Contains(reports[0], `"pane_id":"w1:p5"`) ||
		!strings.Contains(reports[0], `"agent":"traex"`) ||
		!strings.Contains(reports[0], `"eval",`+jsonPrefix(inAgentEnv(n.dir, "custom_traex resume "+sidB, dquote))) {
		t.Fatalf("reports %v", reports)
	}
}

func TestHerdrServerStatusChecksStartWithoutLaunching(t *testing.T) {
	n, sock := downHerdrNode(t)
	fl := &fakeLaunch{}
	withLaunchHerdr(t, fl)
	check := func(want bool) {
		t.Helper()
		got, err := request(t, n, "herdr.server.status", map[string]any{"check_start": true})
		if err != nil || got["start_blocked"] != want || fl.starts.Load() != 0 {
			t.Fatalf("status = %v, err = %v, starts = %d; want blocked=%v without launching", got, err, fl.starts.Load(), want)
		}
	}
	check(false) // stopped but installed and allowed to start
	findHerdr = func(context.Context, string) string { return "" }
	check(true)
	if _, err := request(t, n, "node.configure", map[string]any{"herdr_autoinstall": true}); err != nil {
		t.Fatal(err)
	}
	check(false)
	n.hstart.SetAutostart(false)
	check(true)
	_ = os.MkdirAll(filepath.Dir(sock), 0o700)
	serveSocket(t, sock)
	check(false) // a live server needs neither a binary nor autostart
	if got, err := request(t, n, "herdr.server.status", nil); err != nil || got["start_blocked"] != nil {
		t.Fatalf("ordinary status changed: %v, %v", got, err)
	}
}
