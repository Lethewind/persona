//go:build !node_shard || node_assistant

package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// A meeting room conversation (a Claude Code guest of kind meeting) starts cleanly when its launcher is a
// hub-managed launcher (`personad launch <name>` -> node.sock `launcher.env`) or a shell wrapper that invokes
// `personad launch <name>`, while keeping guest isolation flags and denying post-start launcher.env calls.
func TestMeetingRoomStartsWithManagedLauncher(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX Unix socket peer PID and shell launcher test")
	}

	const (
		gwSecret  = "sk-test-meeting-room-gateway"
		gwBaseURL = "https://gw.example.com"
	)

	startRoom := func(t *testing.T, launcher string, setupWrapper bool) {
		t.Helper()
		fakeClaudeHomeBash(t, fakeClaudeSignedIn+`{
  printf 'KEY=%s\nBASE=%s\nARGS=' "$ANTHROPIC_API_KEY" "$ANTHROPIC_BASE_URL"
  for a in "$@"; do printf ' [%s]' "$a"; done
  printf '\n'
} > "$HOME/started-$$"
read line
echo '{"type":"system","subtype":"init"}'
cat >/dev/null
`)
		clearPersonaHome(t)
		home := os.Getenv("HOME")
		dataDir := filepath.Join(home, ".persona")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if setupWrapper {
			wrap := filepath.Join(home, "bin", launcher)
			body := fmt.Sprintf("#!/bin/sh\nexec %s launch gw \"$@\"\n", shellQuote(os.Args[0]))
			if err := os.WriteFile(wrap, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
		}

		n := codexTestNode(t)
		n.home = home
		n.dir = dataDir
		n.bin = os.Args[0]
		withFakeHub(t, n)
		n.setManaged([]proto.ManagedLauncher{
			{Name: "gw", BaseURL: gwBaseURL, Model: "claude-sonnet-4-6", APIKey: gwSecret},
			{Name: "other-gw", BaseURL: "https://other.example.com", Model: "claude-sonnet-4-6", APIKey: "sk-test-other"},
		})

		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ln, err := n.listenOnce(ctx)
		if err != nil {
			t.Fatalf("listenOnce: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		t.Setenv("NODE_TEST_LAUNCH", "1")

		const recID = "11111111-2222-4333-8444-555555555555"
		const roomID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		prepRaw, err := n.guestPaths(nil).Prepare(json.RawMessage(fmt.Sprintf(
			`{"dir":".persona/guest-meeting/%s","claude_md":"# meeting","kind":%q}`, recID, sessionassistant.GuestMeeting,
		)))
		if err != nil {
			t.Fatalf("assistantGuestPrepare: %v", err)
		}
		roomDir := prepRaw.(map[string]any)["cwd"].(string)

		sendCtx := sessionassistant.WithNewID(nodekit.WithGuestSpec(context.Background(), []string{"meeting_lines", "meeting_earlier"}, sessionassistant.GuestMeeting, nil), roomID)
		gotID, err := n.admitAssistant(sendCtx, assistantMessage{cwd: roomDir, launcher: launcher, text: "Meeting started"})
		if setupWrapper {
			if err == nil || !strings.Contains(err.Error(), "probe did not answer") {
				t.Fatalf("unobservable wrapper must refuse the start: %v", err)
			}
			return
		}
		if err != nil {
			t.Fatalf("meeting room start with launcher %q failed: %v", launcher, err)
		}
		t.Cleanup(func() { n.stopAssistant(gotID) })
		if gotID != roomID {
			t.Fatalf("room id = %q, want %q", gotID, roomID)
		}

		var captured string
		files, _ := filepath.Glob(filepath.Join(home, "started-*"))
		for _, f := range files {
			if raw, _ := os.ReadFile(f); strings.Contains(string(raw), "["+roomID+"]") {
				captured = string(raw)
			}
		}
		for _, want := range []string{
			"KEY=" + gwSecret,
			"BASE=" + gwBaseURL,
			"[--tools] [WebSearch]",
			"[--strict-mcp-config]",
			"[--session-id] [" + roomID + "]",
		} {
			if !strings.Contains(captured, want) {
				t.Fatalf("started meeting room missing %q:\n%s", want, captured)
			}
		}
		if strings.Contains(captured, "WebFetch") {
			t.Fatalf("started meeting room exposed WebFetch without web_read=true:\n%s", captured)
		}

		n.mu.Lock()
		p := n.processes.Session(roomID)
		n.mu.Unlock()
		if p == nil || !p.StartedWith().Guest || !p.HasStarted() {
			t.Fatalf("room proc state unexpected: p=%v", p)
		}
	}

	t.Run("managed launcher directly", func(t *testing.T) {
		startRoom(t, "gw", false)
	})
	t.Run("shell wrapper calling personad launch", func(t *testing.T) {
		startRoom(t, "gw_wrap", true)
	})
	t.Run("extension guest with managed launcher", func(t *testing.T) {
		fakeClaudeHomeBash(t, fakeClaudeSignedIn+`{
  printf 'KEY=%s\nBASE=%s\nARGS=' "$ANTHROPIC_API_KEY" "$ANTHROPIC_BASE_URL"
  for a in "$@"; do printf ' [%s]' "$a"; done
  printf '\n'
} > "$HOME/ext-started-$$"
read line
echo '{"type":"system","subtype":"init"}'
cat >/dev/null
`)
		clearPersonaHome(t)
		home := os.Getenv("HOME")
		dataDir := filepath.Join(home, ".persona")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		n := codexTestNode(t)
		n.home = home
		n.dir = dataDir
		n.bin = os.Args[0]
		withFakeHub(t, n)
		n.setManaged([]proto.ManagedLauncher{
			{Name: "gw", BaseURL: gwBaseURL, Model: "claude-sonnet-4-6", APIKey: gwSecret},
		})
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ln, err := n.listenOnce(ctx)
		if err != nil {
			t.Fatalf("listenOnce: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		t.Setenv("NODE_TEST_LAUNCH", "1")

		prepRaw, err := n.guestPaths(nil).Prepare(json.RawMessage(`{"dir":".persona/guest","claude_md":"# guest"}`))
		if err != nil {
			t.Fatalf("assistantGuestPrepare: %v", err)
		}
		guestDir := prepRaw.(map[string]any)["cwd"].(string)
		gotID, err := n.admitAssistant(nodekit.WithGuestSpec(context.Background(), []string{"lark_agent_reply"}, "", nil), assistantMessage{cwd: guestDir, launcher: "gw", text: "hello guest"})
		if err != nil {
			t.Fatalf("extension guest start with managed launcher failed: %v", err)
		}
		t.Cleanup(func() { n.stopAssistant(gotID) })

		var captured string
		files, _ := filepath.Glob(filepath.Join(home, "ext-started-*"))
		for _, f := range files {
			if raw, _ := os.ReadFile(f); strings.Contains(string(raw), "["+gotID+"]") {
				captured = string(raw)
			}
		}
		for _, want := range []string{"KEY=" + gwSecret, "BASE=" + gwBaseURL, "[--tools] []", "[--strict-mcp-config]"} {
			if !strings.Contains(captured, want) {
				t.Fatalf("started extension guest missing %q:\n%s", want, captured)
			}
		}
	})
}

// Local Claude guest launcher.env bootstrap is strictly one-shot, pre-start, launch-key-authenticated,
// locked to the guest's managed launcher, and never opens launcher.pi, secret.env, net.*, or state writes.
func TestGuestSocketGuardsAroundLauncherBootstrap(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX Unix socket peer PID test")
	}

	home := launchKeyHome(t)
	n, _ := testNode(t)
	n.home = home
	n.dir = filepath.Dir(nodeclient.SocketPath())
	n.runtimes = newRuntimeRegistry()
	n.setManaged([]proto.ManagedLauncher{
		{Name: "gw", BaseURL: "https://gw.example.com", Model: "m1", APIKey: "sk-test-gw"},
		{Name: "other-gw", BaseURL: "https://other.example.com", Model: "m1", APIKey: "sk-test-other"},
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln, err := n.listenOnce(ctx)
	if err != nil {
		t.Fatalf("listenOnce: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	key, err := readLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		t.Fatalf("readLaunchKey: %v", err)
	}

	const guestID = "22222222-3333-4444-8555-666666666666"
	roomDir := filepath.Join(n.dir, "guest-meeting", "33333333-4444-4555-8666-777777777777")
	recordtest.Put(n.state, guestID, recordtest.Row{
		Launcher:  "gw",
		Cwd:       roomDir,
		Guest:     []string{"meeting_lines"},
		GuestKind: sessionassistant.GuestMeeting,
	})
	selfProc := &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}
	p := testProc(agentexec.ProcessStart{ID: guestID, Agent: "claude", Launcher: "gw", Cwd: roomDir, Cmd: selfProc, Guest: true, PIDStart: assistantPIDStart(selfProc)}, func(p *nodeassistant.Process) { p.WatchedOn(nil, nil, false) })
	n.mu.Lock()
	n.processes.Register(guestID, "", p)
	n.mu.Unlock()

	dialRaw := func(payload string) map[string]any {
		t.Helper()
		c, err := net.Dial("unix", nodeclient.SocketPath())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = c.Write([]byte(payload + "\n"))
		var out map[string]any
		if err := json.NewDecoder(c).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", payload, err)
		}
		return out
	}

	// Pre-start: requesting another managed launcher is refused and does not consume bootstrap.
	otherOut := dialRaw(fmt.Sprintf(`{"kind":"launcher.env","name":"other-gw","launch_key":%q}`, key))
	if otherOut["error"] != asideScriptRefusal || otherOut["env"] != nil {
		t.Fatalf("other managed launcher during bootstrap = %v, want %q", otherOut, asideScriptRefusal)
	}

	// Pre-start: missing/wrong launch key is refused by launchKeyRefusal and does not consume bootstrap.
	noKeyOut := dialRaw(`{"kind":"launcher.env","name":"gw"}`)
	if noKeyOut["error"] == nil || noKeyOut["env"] != nil {
		t.Fatalf("launcher.env without key = %v, want refusal", noKeyOut)
	}

	// Pre-start: matching managed launcher with valid launch key succeeds once.
	okOut := dialRaw(fmt.Sprintf(`{"kind":"launcher.env","name":"gw","launch_key":%q}`, key))
	envList, _ := okOut["env"].([]any)
	if okOut["error"] != nil || !slices.Contains(envList, any("ANTHROPIC_API_KEY=sk-test-gw")) {
		t.Fatalf("first bootstrap launcher.env = %v, want gw env", okOut)
	}

	// Pre-start second attempt: one-shot bootstrap already consumed -> refused.
	secondOut := dialRaw(fmt.Sprintf(`{"kind":"launcher.env","name":"gw","launch_key":%q}`, key))
	if secondOut["error"] != asideScriptRefusal || secondOut["env"] != nil {
		t.Fatalf("second bootstrap launcher.env = %v, want %q", secondOut, asideScriptRefusal)
	}

	// Post-start (even with a fresh proc that never called launcher.env): refused once p.started() closed ready.
	p2 := testProc(agentexec.ProcessStart{ID: guestID, Agent: "claude", Launcher: "gw", Cwd: roomDir, Cmd: selfProc, Guest: true, PIDStart: assistantPIDStart(selfProc)}, func(p *nodeassistant.Process) { p.WatchedOn(nil, nil, false) })
	p2.Started()
	n.mu.Lock()
	n.processes.Register(guestID, "", p2)
	n.mu.Unlock()
	postStartOut := dialRaw(fmt.Sprintf(`{"kind":"launcher.env","name":"gw","launch_key":%q}`, key))
	if postStartOut["error"] != asideScriptRefusal || postStartOut["env"] != nil {
		t.Fatalf("post-start launcher.env = %v, want %q", postStartOut, asideScriptRefusal)
	}

	// All other sensitive socket endpoints remain refused for a local Claude guest (pre-start included).
	p3 := testProc(agentexec.ProcessStart{ID: guestID, Agent: "claude", Launcher: "gw", Cwd: roomDir, Cmd: selfProc, Guest: true, PIDStart: assistantPIDStart(selfProc)}, func(p *nodeassistant.Process) { p.WatchedOn(nil, nil, false) })
	n.mu.Lock()
	n.processes.Register(guestID, "", p3)
	n.mu.Unlock()
	for _, kind := range []string{
		"launcher.pi",
		"secret.env",
		"ask",
		"notify",
		"direction.create",
		"direction.progress",
		"conversation.quiet_send", "conversation.daemon_alert",
		nodeclient.DirectionFileKind,
		nodeclient.DirectionFilingKind,
		assistantwire.MethodDecisionRaise,
		assistantwire.MethodDecisionGet,
		assistantwire.MethodDecisionWithdraw,
		assistantwire.MethodKBSearch,
		assistantwire.MethodKBList,
		assistantwire.MethodKBGet,
		nodeclient.KBPutDocKind,
		"bundle_update.prepare",
	} {
		out := dialRaw(fmt.Sprintf(`{"kind":%q,"launch_key":%q}`, kind, key))
		if out["error"] != asideScriptRefusal {
			t.Fatalf("%s from guest = %v, want error=%q", kind, out, asideScriptRefusal)
		}
	}
	netOut := dialRaw(`{"kind":"net.list"}`)
	netErr, _ := netOut["error"].(map[string]any)
	if netOut["ok"] != false || netErr["message"] != asideScriptRefusal {
		t.Fatalf("net.list from guest = %v, want ok=false error.message=%q", netOut, asideScriptRefusal)
	}

	// Plain claude guest never gets launcher.env bootstrap even pre-start.
	pPlain := testProc(agentexec.ProcessStart{ID: guestID, Agent: "claude", Launcher: "claude", Cwd: roomDir, Cmd: selfProc, Guest: true, PIDStart: assistantPIDStart(selfProc)}, func(p *nodeassistant.Process) { p.WatchedOn(nil, nil, false) })
	n.mu.Lock()
	n.processes.Register(guestID, "", pPlain)
	n.mu.Unlock()
	plainOut := dialRaw(fmt.Sprintf(`{"kind":"launcher.env","name":"gw","launch_key":%q}`, key))
	if plainOut["error"] != asideScriptRefusal || plainOut["env"] != nil {
		t.Fatalf("launcher.env from plain claude guest = %v, want %q", plainOut, asideScriptRefusal)
	}

	// Revoked guest is refused even pre-start before bootstrap was consumed.
	pRev := testProc(agentexec.ProcessStart{ID: guestID, Agent: "claude", Launcher: "gw", Cwd: roomDir, Cmd: selfProc, Guest: true, PIDStart: assistantPIDStart(selfProc)}, func(p *nodeassistant.Process) { p.WatchedOn(nil, nil, false) })
	n.mu.Lock()
	n.processes.Register(guestID, "", pRev)
	n.mu.Unlock()
	n.state.RevokeGuest(guestID, sessionassistant.GuestMeeting, "")
	revokedOut := dialRaw(fmt.Sprintf(`{"kind":"launcher.env","name":"gw","launch_key":%q}`, key))
	if revokedOut["error"] != asideScriptRefusal || revokedOut["env"] != nil {
		t.Fatalf("launcher.env from revoked guest = %v, want %q", revokedOut, asideScriptRefusal)
	}
}

// A read-only side chat (originAside) can use launcher.env (`personad launch`) and the net tunnel (`net.list`,
// `net.dial`), plus read-only `decision.get`, while ask, notify, direction writes, decision raise/withdraw,
// kb writes, and bundle updates remain refused with asideScriptRefusal.
func TestSideChatAllowsLaunchAndNetTunnelRefusesWrites(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX Unix socket peer PID test")
	}

	rig := newNetTunnelRig(t, true)
	// Point launch.key at rig.dir so launcher.env reads the key inside the isolated rig directory.
	t.Setenv("PERSONA_HOME", rig.dir)
	key, err := ensureLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		t.Fatalf("ensureLaunchKey: %v", err)
	}
	rig.n.setManaged([]proto.ManagedLauncher{
		{Name: "gw", BaseURL: "https://gw.example.com", Model: "m1", APIKey: "sk-test-aside-gw"},
	})

	var dialed bool
	rig.setAnswer(func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case nodeproto.MethodNetList:
			return nodeproto.NetList{Computers: []nodeproto.NetComputer{{ID: "peer-1", Online: true, Ports: []int{8080}}}}, nil
		case nodeproto.MethodNetDial:
			var d nodeproto.NetDial
			if err := json.Unmarshal(params, &d); err != nil {
				return nil, err
			}
			dialed = true
			if err := rig.managerMux.Open(string(d.ID)); err != nil {
				return nil, err
			}
			// Immediately close the remote side so the tunnel finishes cleanly after the OK reply.
			rig.managerMux.Abort(string(d.ID), nil)
			return nodeproto.NetDialReply{Tunnel: "tun-aside", StreamVersion: nodeproto.NetStreamVersion}, nil
		case assistantwire.MethodDecisionGet:
			return assistantwire.OutsideDecisionReply{Code: "not_found", Error: "no such decision"}, nil
		default:
			return nil, fmt.Errorf("unexpected manager call %q", method)
		}
	})

	const sideID = "44444444-5555-4666-8777-888888888888"
	recordtest.Put(rig.n.state, sideID, recordtest.Row{
		Launcher:    "gw",
		Origin:      originAside,
		OriginKnown: true,
	})
	selfProc := &exec.Cmd{Process: &os.Process{Pid: os.Getpid()}}
	rig.n.mu.Lock()
	rig.n.processes.Register(sideID, "", testProc(agentexec.ProcessStart{ID: sideID, Agent: "claude", Launcher: "gw", Cmd: selfProc, Origin: originAside, PIDStart: assistantPIDStart(selfProc)}))
	rig.n.mu.Unlock()

	dialRaw := func(payload string) map[string]any {
		t.Helper()
		c, err := net.Dial("unix", rig.sockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = c.Write([]byte(payload + "\n"))
		var out map[string]any
		if err := json.NewDecoder(bufio.NewReader(c)).Decode(&out); err != nil {
			t.Fatalf("decode %s: %v", payload, err)
		}
		return out
	}

	// launcher.env succeeds from a side chat.
	launchOut := dialRaw(fmt.Sprintf(`{"kind":"launcher.env","name":"gw","launch_key":%q}`, key))
	envList, _ := launchOut["env"].([]any)
	if launchOut["error"] != nil || !slices.Contains(envList, any("ANTHROPIC_API_KEY=sk-test-aside-gw")) {
		t.Fatalf("launcher.env from side chat = %v, want gw env", launchOut)
	}

	// net.list succeeds from a side chat.
	listOut := dialRaw(`{"kind":"net.list"}`)
	if listOut["ok"] != true {
		t.Fatalf("net.list from side chat = %v, want ok=true", listOut)
	}

	// net.dial succeeds from a side chat.
	dialOut := dialRaw(`{"kind":"net.dial","machine":"peer-1","port":8080,"via":"forward"}`)
	if dialOut["ok"] != true || !dialed {
		t.Fatalf("net.dial from side chat = %v (dialed=%v), want ok=true", dialOut, dialed)
	}

	// Read-only decision.get is not blocked by asideScriptRefusal.
	decGetOut := dialRaw(fmt.Sprintf(`{"kind":%q,"input":{"id":"dec-1"}}`, assistantwire.MethodDecisionGet))
	if decGetOut["error"] == asideScriptRefusal {
		t.Fatalf("decision.get from side chat was refused as read-only: %v", decGetOut)
	}

	// Side callers now reach the ordinary permission checks rather than the obsolete read-only refusal.
	for _, kind := range []string{
		"ask",
		"notify",
		"direction.create",
		"direction.progress",
		"conversation.quiet_send", "conversation.daemon_alert",
		nodeclient.DirectionFileKind,
		nodeclient.DirectionFilingKind,
		assistantwire.MethodDecisionRaise,
		assistantwire.MethodDecisionWithdraw,
		assistantwire.MethodKBSearch,
		assistantwire.MethodKBList,
		assistantwire.MethodKBGet,
		nodeclient.KBPutDocKind,
		"bundle_update.prepare",
	} {
		out := dialRaw(fmt.Sprintf(`{"kind":%q}`, kind))
		if out["error"] == asideScriptRefusal {
			t.Fatalf("%s from side chat retained the obsolete refusal: %v", kind, out)
		}
	}
}

// A side chat (originAside) starts cleanly with a managed launcher (`personad launch <name>`)
// with the same built-in tools as an ordinary Assistant conversation.
func TestSideChatStartsWithManagedLauncher(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("POSIX Unix socket peer PID and shell launcher test")
	}

	const gwSecret = "sk-test-side-chat-gateway"
	fakeClaudeHomeBash(t, fakeClaudeSignedIn+`{
  printf 'KEY=%s\nARGS=' "$ANTHROPIC_API_KEY"
  for a in "$@"; do printf ' [%s]' "$a"; done
  printf '\n'
} > "$HOME/side-started-$$"
read line
echo '{"type":"system","subtype":"init"}'
cat >/dev/null
`)
	clearPersonaHome(t)
	home := os.Getenv("HOME")
	dataDir := filepath.Join(home, ".persona")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}

	n := codexTestNode(t)
	n.home = home
	n.dir = dataDir
	n.bin = os.Args[0]
	withFakeHub(t, n)
	n.setManaged([]proto.ManagedLauncher{
		{Name: "gw", BaseURL: "https://gw.example.com", Model: "claude-sonnet-4-6", APIKey: gwSecret},
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ln, err := n.listenOnce(ctx)
	if err != nil {
		t.Fatalf("listenOnce: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	t.Setenv("NODE_TEST_LAUNCH", "1")

	const sideID = "55555555-6666-4777-8888-999999999999"
	cwd := t.TempDir()
	recordtest.Put(n.state, sideID, recordtest.Row{Origin: originAside, OriginKnown: true, Cwd: cwd})
	gotID, err := n.admitAssistant(sessionassistant.WithNewID(context.Background(), sideID), assistantMessage{cwd: cwd, launcher: "gw", text: "Quick side question"}, modelExecution{
		Origin:      originAside,
		OriginKnown: true,
	})
	if err != nil {
		t.Fatalf("side chat start with managed launcher failed: %v", err)
	}
	t.Cleanup(func() { n.stopAssistant(gotID) })
	if gotID != sideID {
		t.Fatalf("side id = %q, want %q", gotID, sideID)
	}

	var captured string
	files, _ := filepath.Glob(filepath.Join(home, "side-started-*"))
	for _, f := range files {
		if raw, _ := os.ReadFile(f); strings.Contains(string(raw), "["+sideID+"]") {
			captured = string(raw)
		}
	}
	for _, want := range []string{
		"KEY=" + gwSecret,
		"[--tools] [" + assistantBuiltinTools + "]",
	} {
		if !strings.Contains(captured, want) {
			t.Fatalf("started side chat missing %q:\n%s", want, captured)
		}
	}
}

// assistantPIDStart is procStartMark of cmd's process ("" without one).
func assistantPIDStart(cmd *exec.Cmd) string {
	if cmd == nil || cmd.Process == nil {
		return ""
	}
	return procStartMark(cmd.Process.Pid)
}
