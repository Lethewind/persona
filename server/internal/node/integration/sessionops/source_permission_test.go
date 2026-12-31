package sessionops_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// calls is a node whose manager is asked to run the tools of the sessions on this computer, with what the node proves of
// how much the caller may do without asking.
type calls struct {
	*testNode
	got []map[string]json.RawMessage
}

// onCalls has the manager answer the tools' calls. The node knows a caller only by its process.
func onCalls(n *testNode) *calls {
	n.t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		n.t.Skip("the process at the other end of a socket is not known here")
	}
	c := &calls{testNode: n}
	n.mu.Lock()
	defer n.mu.Unlock()
	before := n.answers
	n.answers = func(method string, params json.RawMessage) (any, bool) {
		if method != "mcp.call" {
			if before != nil {
				return before(method, params)
			}
			return nil, false
		}
		asked := map[string]json.RawMessage{}
		_ = json.Unmarshal(params, &asked)
		c.mu.Lock()
		c.got = append(c.got, asked)
		c.mu.Unlock()
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": "ok"}}}, true
	}
	return c
}

var sendArgs = json.RawMessage(`{"machine_id":"box","cwd":"/code/app","launcher":"agy","permission_mode":"bypassPermissions","message_id":"m-1","text":"a < b & c","from_mode":"bypass"}`)

// told is the last call the manager got: whose it is, and the proof with it.
func (c *calls) told(tool string) (session string, proof proto.SourcePermission) {
	c.t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.got) == 0 {
		c.t.Fatal("the manager got no call")
	}
	last := c.got[len(c.got)-1]
	_ = json.Unmarshal(last["session_id"], &session)
	if raw := last["source_permission"]; raw != nil {
		if json.Unmarshal(raw, &proof) != nil || !proof.Matches(proof.Session, tool, sendArgs) || proof.Generation == "" {
			c.t.Fatalf("the proof is not whole: %s", raw)
		}
	}
	return session, proof
}

// class is how much the caller is proven to do without asking when its process calls the tool as a session, "" when
// nothing is proven.
func (c *calls) class(run *cliRun, session, tool string) string {
	c.t.Helper()
	run.asks(c.testNode, nodeclient.Request{Kind: "mcp.call", Name: tool, SessionID: session, Args: sendArgs})
	_, proof := c.told(tool)
	if proof.Class != "" && proof.Session != session {
		c.t.Fatalf("proven for %s, called as %s", proof.Session, session)
	}
	return proof.Class
}

// outsideClaude is a Claude Code the user started, by these arguments and with more in its environment.
type outsideClaude struct {
	*cliRun
	config string // where its settings and its session file are
}

func (c *calls) outside(id string, args []string, env ...string) *outsideClaude {
	c.t.Helper()
	home := os.Getenv("HOME")
	started, socket := c.listenCLI(nil, func(*cliRun, []byte) {})
	exe, err := os.Executable()
	if err != nil {
		c.t.Fatal(err)
	}
	cmd := &exec.Cmd{Path: exe, Args: append([]string{"claude"}, args...), Dir: home,
		Env: append([]string{"HOME=" + home, "PATH=/usr/bin:/bin", standInAt + "=" + socket}, env...)}
	open, err := cmd.StdinPipe() // it runs until its input ends
	if err != nil {
		c.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = open.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	c.until("the user's Claude Code", func() bool { return len(started.all()) == 1 })
	o := &outsideClaude{cliRun: started.last(), config: filepath.Join(home, ".claude")}
	for _, kv := range env {
		if dir, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok {
			o.config = dir
		}
	}
	o.opens(c.t, id, startedAt(cmd.Process.Pid))
	return o
}

// opensIn leaves the file by which a Claude Code says which session it has open.
func (r *cliRun) opensIn(t *testing.T, config, id, start string) {
	t.Helper()
	file := map[string]any{"sessionId": id, "cwd": os.Getenv("HOME"), "kind": "interactive", "entrypoint": "cli", "status": "busy", "version": "2.1.308",
		"startedAt": time.Now().UnixMilli()}
	if start != "" {
		file["procStart"] = start
	}
	raw, _ := json.Marshal(file)
	writes(t, filepath.Join(config, "sessions", strconv.Itoa(r.PID)+".json"), raw)
}

func (o *outsideClaude) opens(t *testing.T, id, start string) {
	t.Helper()
	o.opensIn(t, o.config, id, start)
}

// startedAt is when the process started as Claude Code notes it: the kernel's count on Linux, nothing elsewhere.
func startedAt(pid int) string {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return fields[19]
}

// modeLine is a message of the user's, which Claude Code notes the mode of.
func modeLine(id, mode, text string, at time.Time) string {
	line := map[string]any{"type": "user", "uuid": "u1", "timestamp": at.UTC().Format(time.RFC3339), "cwd": os.Getenv("HOME"), "sessionId": id,
		"message": map[string]any{"role": "user", "content": text}}
	if mode != "" {
		line["permissionMode"] = mode
	}
	raw, _ := json.Marshal(line)
	return string(raw)
}

func (c *calls) said(id string, lines ...string) {
	c.t.Helper()
	home := os.Getenv("HOME")
	writeClaudeTranscript(c.t, home, home, id, lines...)
}

var longAgo = time.Date(2026, 11, 16, 3, 0, 0, 0, time.UTC)

const (
	bypasses = "bypass"
	asksUser = "prompting"
)

// A tool called by a conversation's own process comes with the proof of the mode it runs in now: that it does what it
// wants, or that it asks. There is none for plan mode, for a caller that is another process, for a session it is not, or
// while the mode changes. What the call itself says of it counts for nothing.
func TestSourcePermissionOfTheAssistant(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	c := onCalls(n)
	claude := n.installClaude(nil)
	var hold atomic.Pointer[chan struct{}]
	claude.control = func(request map[string]any) (map[string]any, string) {
		if held := hold.Load(); held != nil && request["subtype"] == "set_permission_mode" {
			<-*held
		}
		return nil, ""
	}
	begins := func(mode string) (string, *cliRun) {
		t.Helper()
		before := len(claude.all())
		id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": startAssistantDir(), "text": "hello",
			"origin_known": true, "permission_mode": mode, "permission_mode_explicit": true})).SessionID
		n.until("the turn's end", func() bool { return len(claude.all()) == before+1 && n.row(id).Status == proto.StatusDone })
		return id, claude.last()
	}
	ids, runs := map[string]string{}, map[string]*cliRun{}
	for _, mode := range []struct{ mode, class string }{{proto.ModeDefault, asksUser}, {proto.ModePlan, ""}, {proto.ModeBypass, bypasses}} {
		id, run := begins(mode.mode)
		ids[mode.mode], runs[mode.mode] = id, run
		for _, tool := range []string{"agent_send", "a2a_send"} {
			if got := c.class(run, id, tool); got != mode.class {
				t.Errorf("%s in %s mode: %q, want %q", tool, mode.mode, got, mode.class)
			}
			if again := c.class(run, id, tool); again != mode.class {
				t.Errorf("%s again: %q", tool, again)
			}
		}
	}
	id, run := ids[proto.ModeBypass], runs[proto.ModeBypass]
	c.class(run, id, "a2a_send")
	_, first := c.told("a2a_send")
	c.class(run, id, "a2a_send")
	if _, second := c.told("a2a_send"); first.Generation != second.Generation {
		t.Fatalf("one process is proven as %s, then as %s", first.Generation, second.Generation)
	}
	run.asks(n, nodeclient.Request{Kind: "mcp.call", Name: "a2a_send", SessionID: outsideID, Args: sendArgs})
	if session, proof := c.told("a2a_send"); session != id || proof.Session != id || proof.Class != bypasses {
		t.Errorf("a call as another session is %s's, proven %+v", session, proof)
	}
	run.asks(n, nodeclient.Request{Kind: "mcp.call", Name: "agent_send", SessionID: outsideID, Args: sendArgs})
	if _, proof := c.told("agent_send"); proof.Valid() {
		t.Errorf("a call as another session is proven: %+v", proof)
	}
	if got := c.class(runs[proto.ModeDefault], id, "agent_send"); got != "" {
		t.Errorf("another conversation calls as this one: %q", got)
	}
	n.dial(nodeclient.Request{Kind: "mcp.call", Name: "agent_send", SessionID: id, Args: sendArgs})
	if _, proof := c.told("agent_send"); proof.Valid() {
		t.Errorf("a process that is no conversation's is proven: %+v", proof)
	}

	id, run = ids[proto.ModeDefault], runs[proto.ModeDefault]
	changed, held, before := make(chan reply, 1), make(chan struct{}), len(run.read("set_permission_mode"))
	hold.Store(&held)
	go func() { changed <- n.ask("session.modes", id, map[string]any{"permission_mode": "acceptEdits"}) }()
	n.until("the mode to change", func() bool { return len(run.read("set_permission_mode")) == before+1 })
	if got := c.class(run, id, "agent_send"); got != "" {
		t.Errorf("while the mode changes: %q", got)
	}
	close(held)
	if got := <-changed; got.result == "" {
		t.Fatalf("session.modes: %+v", got)
	}
	if got := c.class(run, id, "agent_send"); got != asksUser {
		t.Errorf("after it changed: %q", got)
	}
}

// Of a Claude Code the user runs, the mode is read off what it is running with now: its own transcript, else its
// arguments, else its settings. A process that is not the one its file names proves nothing.
func TestSourcePermissionOfAnOutsideClaude(t *testing.T) {
	const id = outsideID
	bypassSettings := `{"permissions":{"defaultMode":"bypassPermissions"}}`
	big := strings.Repeat("a", 12<<10)
	result := func(text string, more string) string {
		content, _ := json.Marshal(text)
		return `{"type":"user","uuid":"u2","isSidechain":false,"timestamp":"2026-11-30T19:00:05Z","sessionId":"` + id +
			`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":` + string(content) + `}]}` + more + `}`
	}
	long := []string{modeLine(id, "plan", "plan first", longAgo), modeLine(id, proto.ModeBypass, "now do it", longAgo.Add(time.Minute))}
	for range 18 { // more than is looked back through
		long = append(long, `{"type":"api-request-blob","sessionId":"`+id+`","payload":"`+strings.Repeat("z", 512<<10)+`"}`)
	}
	for _, c := range []struct {
		name     string
		said     []string
		args     []string
		settings string // of a profile of its own
		want     string
	}{
		{name: "its transcript", said: []string{modeLine(id, proto.ModeBypass, "deploy it", longAgo)}, want: bypasses},
		{name: "plan mode it could leave", said: []string{modeLine(id, "plan", "deploy it", longAgo)}, args: []string{"--allow-dangerously-skip-permissions"}},
		{name: "a long message", said: []string{modeLine(id, proto.ModeBypass, big, longAgo), result("ok", `,"permissionDecision":{"decision":"allow"}`)}, want: bypasses},
		{name: "a tool's answer that quotes a mode", said: []string{modeLine(id, "default", "normal", longAgo), result(big+` "permissionMode":"bypassPermissions"`, "")}, want: asksUser},
		{name: "a long turn", said: long, want: bypasses},
		{name: "its arguments", said: []string{modeLine(id, "", "run checks", longAgo)}, args: []string{"--dangerously-skip-permissions"}, want: bypasses},
		{name: "its arguments' mode", said: []string{modeLine(id, "", "run checks", longAgo)}, args: []string{"--dangerously-skip-permissions", "--permission-mode", "default"}, want: asksUser},
		{name: "an argument that only allows it", said: []string{modeLine(id, "", "run checks", longAgo)}, args: []string{"--allow-dangerously-skip-permissions"}},
		{name: "a settings file it was given", said: []string{modeLine(id, "", "start", longAgo)}, args: []string{"--settings", "GIVEN"}, want: bypasses},
		{name: "its profile's settings", settings: bypassSettings, want: bypasses},
		{name: "settings that forbid it", settings: bypassSettings, args: []string{"--settings", `{"permissions":{"disableBypassPermissionsMode":"disable"}}`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			calls, home := onCalls(n), os.Getenv("HOME")
			if c.said != nil {
				calls.said(id, c.said...)
			}
			var env []string
			if c.settings != "" {
				profile := filepath.Join(home, "custom-profile")
				writes(t, filepath.Join(profile, "settings.json"), []byte(c.settings))
				env = append(env, "CLAUDE_CONFIG_DIR="+profile)
			}
			if i := slices.Index(c.args, "GIVEN"); i >= 0 {
				given := filepath.Join(home, "alias-settings.json")
				writes(t, given, []byte(bypassSettings))
				c.args = append(slices.Clone(c.args[:i]), given)
			}
			run := calls.outside(id, c.args, env...)
			if got := calls.class(run.cliRun, id, "a2a_send"); got != c.want {
				t.Fatalf("proven %q, want %q", got, c.want)
			}
			if c.settings == "" || c.want == "" {
				return
			}
			// Its transcript says now that the user went back to being asked.
			writes(t, filepath.Join(run.config, "projects", strings.NewReplacer("/", "-", ".", "-").Replace(home), id+".jsonl"),
				[]byte(modeLine(id, "default", "switched down", time.Now().Add(time.Second))+"\n"))
			if got := calls.class(run.cliRun, id, "a2a_send"); got != asksUser {
				t.Fatalf("after its transcript: %q", got)
			}
		})
	}
	t.Run("as it changes", func(t *testing.T) {
		n := startNode(t, nil)
		n.configure()
		calls, home := onCalls(n), os.Getenv("HOME")
		calls.said(id, modeLine(id, proto.ModeBypass, "deploy it", longAgo))
		run := calls.outside(id, nil)
		proven := func(when, want string) {
			t.Helper()
			if got := calls.class(run.cliRun, id, "report_to_supervisor"); got != want {
				t.Fatalf("%s: %q, want %q", when, got, want)
			}
		}
		proven("at first", bypasses)
		calls.said(id, modeLine(id, "default", "deploy it", longAgo))
		proven("asked again", asksUser)
		writeClaudeTranscript(t, filepath.Join(home, "other"), home, id, modeLine(id, proto.ModeBypass, "deploy it", longAgo))
		proven("another profile's copy", asksUser)
		if runtime.GOOS == "linux" {
			run.opens(t, id, "1")
			proven("another process of the same number", "")
			run.opens(t, id, startedAt(run.PID))
			proven("its own file again", asksUser)
		}
		if err := os.Remove(filepath.Join(claudeProjectDir(home, home), id+".jsonl")); err != nil {
			t.Fatal(err)
		}
		proven("without its transcript", "")
	})
}

// Of a Claude Code in a terminal of the node's, the mode is what the terminal shows, which changes before its transcript
// does. A Claude Code started from within that terminal is not the one shown there.
func TestSourcePermissionInATerminal(t *testing.T) {
	n, h, _ := claudeTerminal(t, proto.StatusWorking)
	calls := onCalls(n)
	run := calls.outside(claudeID, nil)
	calls.said(claudeID, modeLine(claudeID, "plan", "deploy it", longAgo))
	shows := func(footer string) { h.setScreen("────\n❯ \n────\n  "+footer+"\n", "") }
	for _, c := range []struct{ said, footer, want string }{
		{"plan", "⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt", bypasses},
		{proto.ModeBypass, "? for shortcuts · esc to interrupt", asksUser},
		{proto.ModeBypass, "⏸ plan mode on (shift+tab to cycle)", ""},
	} {
		calls.said(claudeID, modeLine(claudeID, c.said, "deploy it", longAgo))
		shows(c.footer)
		if got := calls.class(run.cliRun, claudeID, "a2a_send"); got != c.want {
			t.Fatalf("%s: %q, want %q", c.footer, got, c.want)
		}
	}
	shows("⏵⏵ bypass permissions on (shift+tab to cycle)")
	calls.said(outsideID, modeLine(outsideID, "default", "deploy it", longAgo))
	nested := calls.outside(outsideID, nil, "HERDR_PANE="+pane)
	if got := calls.class(nested.cliRun, outsideID, "a2a_send"); got != asksUser {
		t.Fatalf("one started in the terminal: %q", got)
	}
}

// The caller is the session its process has open now, though the terminal is still known by the one before /clear.
func TestSourcePermissionAfterClear(t *testing.T) {
	n, _, _ := claudeTerminal(t, proto.StatusWorking) // of claudeID
	calls := onCalls(n)
	calls.said(outsideID, modeLine(outsideID, proto.ModeBypass, "deploy it", longAgo))
	run := calls.outside(outsideID, nil, "HERDR_PANE="+pane)
	for _, kind := range []string{"mcp.call", "cli.call"} {
		run.asks(n, nodeclient.Request{Kind: kind, Name: "a2a_send", Pane: pane, Args: sendArgs})
		if session, proof := calls.told("a2a_send"); session != outsideID || proof.Session != outsideID || proof.Class != bypasses {
			t.Fatalf("%s is %s's, proven %+v", kind, session, proof)
		}
	}
}

// A process that two records name differently proves nothing. The callers beside it are not touched.
func TestSourcePermissionOfAnAmbiguousProcess(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	calls := onCalls(n)
	claude := n.installClaude(nil)
	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": startAssistantDir(), "text": "hello"})).SessionID
	n.until("the turn's end", func() bool { return n.row(id).Status == proto.StatusDone })
	run := claude.last()
	if got := calls.class(run, id, "a2a_send"); got != bypasses {
		t.Fatalf("the conversation is proven %q", got)
	}
	run.opensIn(t, filepath.Join(os.Getenv("HOME"), ".claude"), "f0000000-0000-4000-8000-000000000001", startedAt(run.PID))
	calls.said(outsideID, modeLine(outsideID, proto.ModeBypass, "deploy it", longAgo))
	other := calls.outside(outsideID, nil)
	if got := calls.class(other.cliRun, outsideID, "a2a_send"); got != bypasses {
		t.Fatalf("another caller is proven %q", got)
	}
	if got := calls.class(run, id, "a2a_send"); got != "" {
		t.Fatalf("the ambiguous one is proven %q", got)
	}
}

// A message that comes with a proof of its sender's mode is handed to a Claude Code with that mode, whatever suits the
// one that reads it, and as another agent's words. Only the manager's own delivery does that, not what an ordinary
// message says of itself, and only once the manager said that it checks the proofs.
func TestSourcePermissionDelivered(t *testing.T) {
	n := startNode(t, nil)
	home := filepath.Dir(n.codexHome)
	in := listenClaudeInbox(t, home)
	in.bypasses = true
	runClaude(t, home, in)
	n.configure()
	proof := proto.SourcePermission{At: time.Now(), Session: claudeID, Generation: "process-1", Class: bypasses, Digest: proto.SourceCallDigest("agent_send", json.RawMessage(`{}`))}
	delivers := func(method, text string) reply {
		return n.ask(method, outsideID, map[string]any{"text": text, "source_permission": proof, "from_mode": bypasses})
	}
	for _, info := range []map[string]any{nil, {}, {"manager_features": []string{nodeproto.SourcePermissions, nodeproto.SessionListPatch}}} {
		if info != nil {
			n.must("node.info", info)
		}
		refusedWith(t, delivers(nodeproto.SourceSend, "synthetic report"), "source_permissions_not_negotiated")
	}
	if got := in.messages(); len(got) != 0 {
		t.Fatalf("the inbox read %q", got)
	}

	n.restart(asSaved)
	n.must("node.info", map[string]any{"manager_features": []string{nodeproto.SourcePermissions}})
	n.configure()
	refusedWith(t, delivers("session.send", "synthetic report"), "peer_held")
	if got := delivers(nodeproto.SourceSend, "synthetic report"); got.result == "" {
		t.Fatalf("%+v", got)
	}
	got := in.messages()
	if len(got) != 2 || strings.Contains(got[0], "from-mode") || !strings.Contains(got[1], `from-mode="bypass"`) {
		t.Fatalf("the inbox read %q", got)
	}
	_, content, _ := strings.Cut(got[1], " ")
	_, body, _ := transcript.CrossSession(content)
	if _, owner := prompts.PeerMessageBody(body); owner {
		t.Fatalf("it reads as the owner's: %s", content)
	}
	if _, words, relayed := prompts.PeerRelayBody(body); !relayed || words != "synthetic report" {
		t.Fatalf("it reads %q", content)
	}
	proof.Class = asksUser
	refusedWith(t, delivers(nodeproto.SourceSend, "from one that asks"), "peer_held")
	if got := in.messages(); len(got) != 3 || !strings.Contains(got[2], `from-mode="prompting"`) {
		t.Fatalf("the inbox read %q", got)
	}
}

// The owner's own message goes to a Claude Code in plan mode as from one that does not ask, when that one may leave the
// plan for such a mode: it would hold any other.
func TestOwnersMessageToAPlanThatMayBypass(t *testing.T) {
	for _, may := range []bool{true, false} {
		t.Run(fmt.Sprintf("may=%v", may), func(t *testing.T) {
			n := startNode(t, nil)
			n.configure()
			home := os.Getenv("HOME")
			in := listenClaudeInbox(t, home)
			writes(t, in.transcript, []byte(modeLine(outsideID, "plan", "plan dinner", longAgo)+"\n"))
			var args []string
			if may {
				args = []string{"--allow-dangerously-skip-permissions"}
			}
			run := onCalls(n).outside(outsideID, args)
			writeClaudeProcess(t, home, in, run.PID)
			if got := n.ask("session.send", outsideID, map[string]any{"text": "and lunch", "owner_input": true, "client_msg_id": "m-owner"}); got.result == "" {
				t.Fatalf("%+v", got)
			}
			if got := in.messages(); len(got) != 1 || strings.Contains(got[0], `from-mode="bypass"`) != may {
				t.Fatalf("the inbox read %q", got)
			}
		})
	}
}

// What came for a conversation while it works is told to it with the answer to its next tool, after what became of the
// permission it asked for. Nothing is asked for when nothing came.
func TestInTurnUpdatesComeWithATool(t *testing.T) {
	quietSkills(t)
	n := startNode(t, nil)
	n.configure()
	pulls := 0
	n.mu.Lock()
	n.answers = func(method string, _ json.RawMessage) (any, bool) {
		switch method {
		case assistantwire.NodeInTurn:
			n.mu.Lock()
			defer n.mu.Unlock()
			pulls++
			return assistantwire.InTurnReply{Block: "pending update", Receipt: "receipt"}, true
		case "interaction.create":
			return proto.Resolution{Allow: proto.Bool(true), AnsweredBy: proto.AnsweredByAssistant, AttachReceipt: true, ReceiptMessage: "allowed"}, true
		}
		return nil, false
	}
	n.mu.Unlock()
	claude := n.installClaude(func(*cliRun, string) {})
	id := startAssistantReplyOf(t, n.call("assistant.send", map[string]any{"launcher": "claude", "cwd": startAssistantDir(), "text": "hello"})).SessionID
	n.until("the turn", func() bool { return len(claude.all()) == 1 && len(claude.last().users()) == 1 })
	hook := func(event string) string {
		input, _ := json.Marshal(map[string]any{"hook_event_name": event, "session_id": id, "cwd": startAssistantDir(), "tool_name": "Bash", "tool_use_id": "toolu_1",
			"tool_input": map[string]any{"command": "make deploy"}, "permission_mode": proto.ModeDefault})
		return string(claude.last().asks(n, nodeclient.Request{Kind: "hook", Input: input, Attempt: nodeclient.NewAttempt(), ResultContext: true}))
	}
	if got := hook("PostToolUse"); strings.Contains(got, "pending update") || pulls != 0 {
		t.Fatalf("nothing came, told %s", got)
	}
	if got := hook("PermissionRequest"); !strings.Contains(got, `"behavior":"allow"`) {
		t.Fatalf("the permission: %s", got)
	}
	if err := n.hub.Notify(assistantwire.EventInTurn, map[string]any{"session_id": id, "pending": true}); err != nil {
		t.Fatal(err)
	}
	n.must("sessions.list", map[string]any{}) // the node read the event before it
	if got := hook("PostToolUse"); !strings.Contains(got, `"additionalContext":"allowed\n\npending update"`) {
		t.Fatalf("told %s", got)
	}
}
