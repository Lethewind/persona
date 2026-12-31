//go:build !node_shard || node_host

package node

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/herdr/classic"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// herdr-core as the machine's engine (hostherdrcore.go, engine.go), driven through the node's requests against a fake
// herdr-core socket.

// The claude terminals are live sessions, each named by its foreground claude's sessions/<pid>.json; other programs,
// another machine's terminals and finished ones are not; places come from the Herdr app's labels and document.
func TestHerdrCoreListsClaudeTerminals(t *testing.T) {
	n, f, hc, home := hcNode(t)
	for _, id := range []string{sidA, sidB, sidC} {
		writeTranscript(t, home, hcCwd, id, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	}
	writeClaudePID(t, home, 4242, sidA)
	writeClaudePID(t, home, 4343, sidB)
	writeClaudePID(t, home, 4444, sidC)
	writeClaudePID(t, home, 4545, "0d000000-0000-4000-8000-0000000000ff") // another machine's: never asked about
	finished := hcTerminal("t6", "claude-code", "done", 4646, "claude", hcCwd, "", "", "")
	finished["state"] = "finished"
	hc.setTerminals(
		hcTerminal("t1", "claude-code", "working", 4242, "claude", hcCwd, "S1", "T1", "proj / 1"),
		hcTerminal("t2", "grok-build", "idle", 5000, "grok", hcCwd, "S1", "T2", "proj / 2"),
		hcTerminal("t1b", "", "", 4343, "/usr/local/bin/claude", hcCwd, "", "", ""), // has not reported yet
		hcTerminal("t3", "claude-code", "error", 4444, "claude", hcCwd, "S1", "T2", "proj / 2"),
		hcTerminal("m/t7", "claude-code", "working", 4545, "claude", hcCwd, "", "", ""),
		finished,
	)
	hc.doc = map[string]any{"spaces": []any{map[string]any{"id": "S1", "name": "", "folder": hcCwd,
		"tabs": []any{map[string]any{"id": "T1", "name": ""}, map[string]any{"id": "T2", "name": "review"}}}}}

	m := byID(listSessions(t, n))
	if len(m) != 3 {
		t.Fatalf("listed %v", ids(listSessions(t, n)))
	}
	a, b, c := m[sidA], m[sidB], m[sidC]
	if a.PaneID != "herdr-core:t1" || a.Status != proto.StatusWorking || a.SpaceKind != host.HerdrCore ||
		a.SpaceID != "S1" || a.SpaceName != "proj" || a.SpaceIndex != 1 || a.SlotID != "T1" || a.SlotName != "1" || a.SlotIndex != 1 {
		t.Errorf("t1: %+v", a)
	}
	if b.PaneID != "herdr-core:t1b" || b.Status != proto.StatusUnknown || b.SpaceID != dirSpace+hcCwd || b.SpaceName != "hcproj" || b.SlotID != "" {
		t.Errorf("t1b: %+v", b)
	}
	if c.PaneID != "herdr-core:t3" || c.Status != proto.StatusUnknown || c.SlotName != "review" || c.SlotIndex != 2 {
		t.Errorf("t3: %+v", c)
	}
	// Only the terminals that could be claude's are asked about, and only for their processes; herdr is not asked.
	for _, call := range hc.trace() {
		if !strings.HasPrefix(call, "terminal.get ") || strings.Contains(call, "m/t7") || strings.Contains(call, `"t6"`) {
			t.Errorf("herdr-core call %s", call)
		}
	}
	if tr := f.trace(); len(tr) != 0 {
		t.Errorf("herdr called: %v", tr)
	}
}

// A terminal another terminal started is a side session under the session of its nearest listed ancestor terminal
// (terminal.parent): it keeps its own state, and the manager draws it under that row.
func TestHerdrCoreLinksStartedTerminals(t *testing.T) {
	n, _, hc, home := hcNode(t)
	for _, id := range []string{sidA, sidB, sidC} {
		writeTranscript(t, home, hcCwd, id, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	}
	writeClaudePID(t, home, 4242, sidA)
	writeClaudePID(t, home, 4343, sidB)
	writeClaudePID(t, home, 4444, sidC)
	lead := hcTerminal("t1", "claude-code", "idle", 4242, "claude", hcCwd, "", "", "")
	shell := hcTerminal("t2", "", "", 5000, "zsh", hcCwd, "", "", "")
	shell["parent"] = "t1"
	child := hcTerminal("t3", "claude-code", "working", 4343, "claude", hcCwd, "", "", "")
	child["parent"] = "t2"
	grandchild := hcTerminal("t4", "claude-code", "done", 4444, "claude", hcCwd, "", "", "")
	grandchild["parent"] = "t3"
	hc.setTerminals(lead, shell, child, grandchild)

	m := byID(listSessions(t, n))
	leadRow, childRow, grandchildRow := m[sidA], m[sidB], m[sidC]
	if got := childRow.ParentAgentID(); got != sidA {
		t.Errorf("child parent_agent_id = %q, want %q", got, sidA)
	}
	if got := grandchildRow.ParentAgentID(); got != sidB {
		t.Errorf("grandchild parent_agent_id = %q, want %q", got, sidB)
	}
	if got := leadRow.ParentAgentID(); got != "" {
		t.Errorf("lead parent_agent_id = %q", got)
	}
}

// Pure status/OSC-7501/foreground white-box tests live in
// agentexec/termhost/herdr/hostherdrcore_test.go.

// A send reads the plain screen once (no colors: only a dialog refuses it, a draft cannot be told from the
// placeholder), looks that the agent still runs there, and pastes and submits in one terminal.send; nothing is pressed
// after it.
func TestHerdrCoreSendChecksForADialogThenSends(t *testing.T) {
	n, hc := hcSession(t)
	n.claudeTiming.Grace = 50 * time.Millisecond
	hc.setScreen("t1", screenFixture(t, "claude-2.1.312-typed-162.txt"))
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond) // past the grace: claude.Confirm has nothing colored to read
	assertTrace(t, hc.trace(), []string{
		call("terminal.read", map[string]any{"terminal": "t1", "lines": 0}),
		call("terminal.get", map[string]any{"terminal": "t1"}),
		call("terminal.send", map[string]any{"terminal": "t1", "text": "hello"}),
	})

	hc.reset()
	hc.setScreen("t1", "Do you want to proceed?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n")
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, _ := refusalOf(t, err); code != "dialog_open" {
		t.Fatalf("send into a dialog: %v", err)
	}
	assertTrace(t, hc.trace(), []string{call("terminal.read", map[string]any{"terminal": "t1", "lines": 0})})
}

// terminal.send pastes the text: an escape in it that would end the paste and press keys after it goes in inert, from a
// send and from any other prompt.
func TestHerdrCoreSendCannotEndItsPaste(t *testing.T) {
	n, hc := hcSession(t)
	n.claudeTiming.Grace = 50 * time.Millisecond
	hc.setScreen("t1", screenFixture(t, "claude-2.1.312-typed-162.txt"))
	if _, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello\x1b[201~\x1b[Z"}); err != nil {
		t.Fatal(err)
	}
	if err := n.prompt(context.Background(), "herdr-core:t1", "go on\x1b[201~\x1b[Z\u009b"); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, hc.trace("terminal.send"), []string{
		call("terminal.send", map[string]any{"terminal": "t1", "text": "hello<ESC>[201~<ESC>[Z"}),
		call("terminal.send", map[string]any{"terminal": "t1", "text": "go on<ESC>[201~<ESC>[Z<U+009B>"}),
	})
}

// herdr-core refusing the text (nothing typed) is a refusal the app can retry: a dialog for blocked, else not_delivered.
func TestHerdrCoreSendRefusedByHerdrCore(t *testing.T) {
	n, hc := hcSession(t)
	for kind, code := range map[string]string{"blocked": "dialog_open", "unavailable": "not_delivered",
		"status_mismatch": "not_delivered", "finished": "not_delivered"} {
		hc.handle("terminal.send", func(map[string]any) any { return hcFail{kind} })
		_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
		if got, data := refusalOf(t, err); got != code || data["delivered"] != "none" {
			t.Errorf("%s: %v %v", kind, got, data)
		}
	}
}

// The claude exited and the terminal is back at its shell, its last state still on it: the shell does not get the
// message as a command — refused before anything is typed.
func TestHerdrCoreSendAfterTheAgentExited(t *testing.T) {
	pid, exit := idleTerminalTestProcess(t)
	n, hc := hcSessionWithPID(t, pid)
	exit()
	exited := hcTerminal("t1", "claude-code", "done", pid, "claude", hcCwd, "", "", "")
	exited["foreground"] = map[string]any{"pid": pid - 1, "name": "zsh", "argv": []string{"-zsh"}, "cwd": hcCwd}
	hc.setTerminals(exited)
	_, err := request(t, n, "session.send", map[string]any{"session_id": sidA, "text": "rm -rf build"})
	if code, _ := refusalOf(t, err); code != "not_delivered" {
		t.Fatalf("send to an exited agent: %v", err)
	}
	if _, data := refusalOf(t, err); data["reason"] != "terminal_finished" {
		t.Fatalf("send to an exited agent data = %v, want reason=terminal_finished", data)
	}
	if tr := hc.trace("terminal.send"); len(tr) != 0 {
		t.Errorf("typed: %v", tr)
	}
	if m := byID(listSessions(t, n)); m[sidA].PaneID != "" {
		t.Errorf("an exited agent still listed live: %+v", m[sidA])
	}

	// A live terminal running an unrecognized foreground app (not exited/shell) is still refused with delivered=none,
	// but uses the generic terminal_refused reason rather than claiming the terminal ended.
	n2, hc2 := hcSession(t)
	other := hcTerminal("t1", "grok-build", "idle", 5000, "grok", hcCwd, "", "", "")
	hc2.setTerminals(other)
	_, err = request(t, n2, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, data := refusalOf(t, err); code != "not_delivered" || data["delivered"] != "none" || data["reason"] != "terminal_refused" {
		t.Fatalf("send to live unrecognized foreground: code=%q data=%v", code, data)
	}

	// A live terminal with missing foreground metadata must also stay terminal_refused (not terminal_finished).
	n3, hc3 := hcSession(t)
	missingFg := hcTerminal("t1", "claude-code", "idle", 5000, "claude", hcCwd, "", "", "")
	delete(missingFg, "foreground")
	hc3.setTerminals(missingFg)
	_, err = request(t, n3, "session.send", map[string]any{"session_id": sidA, "text": "hello"})
	if code, data := refusalOf(t, err); code != "not_delivered" || data["delivered"] != "none" || data["reason"] != "terminal_refused" {
		t.Fatalf("send to live missing foreground: code=%q data=%v", code, data)
	}
}

// Keys go through as named; text and enter go as a prompt; any other text is refused before a key is pressed —
// including a free-text dialog answer, whose keys would open the field first.
func TestHerdrCoreKeysAndText(t *testing.T) {
	n, hc := hcSession(t)
	if _, err := request(t, n, "session.keys", map[string]any{"session_id": sidA, "keys": []string{"esc", "shift+tab"}}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, hc.trace(), []string{call("terminal.keys", map[string]any{"terminal": "t1", "keys": []any{"esc", "shift+tab"}})})
	hc.reset()
	if _, err := request(t, n, "session.keys", map[string]any{"session_id": sidA, "text": "yes please", "keys": []string{"enter"}}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, hc.trace(), []string{
		call("terminal.get", map[string]any{"terminal": "t1"}),
		call("terminal.send", map[string]any{"terminal": "t1", "text": "yes please"}),
	})
	for _, params := range []map[string]any{
		{"session_id": sidA, "text": "/effort"},
		{"session_id": sidA, "text": "use the other one", "keys": []string{"enter"}, "pre_keys": []string{"3"}},
	} {
		hc.reset()
		_, err := request(t, n, "session.keys", params)
		if code, _ := refusalOf(t, err); code != "cannot_type" {
			t.Errorf("%v: %v", params, err)
		}
		if tr := hc.trace(); len(tr) != 0 {
			t.Errorf("%v pressed %v", params, tr)
		}
	}
}

// A herdr-core work-agent session (agy) converts herdr-core delivery refusals (blocked, unavailable, finished,
// status_mismatch) into structured dialog_open / not_delivered refusals with delivered=none instead of uncoded 502s,
// and never passes force on ordinary session.send calls.
func TestHerdrCoreWorkAgentSendRefusals(t *testing.T) {
	n, _, hc, _ := hcNode(t)
	blocked := hcTerminal("t13", "antigravity", "blocked", 5151, "agy", hcCwd, "", "", "")
	hc.setTerminals(blocked)
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	id := otherSession(host.Agent{Agent: agyAgent, PaneID: "herdr-core:t13"})
	if _, ok := n.agent(id); !ok {
		t.Fatalf("agy herdr-core session %q not listed", id)
	}

	for _, tc := range []struct {
		name       string
		kind       string
		screen     string
		wantCode   string
		wantReason string
		wantDialog string
	}{
		{name: "blocked bare screen", kind: "blocked", screen: " Antigravity CLI\n", wantCode: "dialog_open"},
		{name: "blocked with dialog", kind: "blocked", screen: "Allow command?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n", wantCode: "dialog_open", wantDialog: "Allow command?"},
		{name: "unavailable", kind: "unavailable", wantCode: "not_delivered", wantReason: "terminal_refused"},
		{name: "finished", kind: "finished", wantCode: "not_delivered", wantReason: "terminal_finished"},
		{name: "status_mismatch", kind: "status_mismatch", wantCode: "not_delivered", wantReason: "terminal_refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc.reset()
			hc.setScreen("t13", tc.screen)
			var sawForce any
			hc.handle("terminal.send", func(p map[string]any) any {
				sawForce = p["force"]
				return hcFail{tc.kind}
			})
			_, err := request(t, n, "session.send", map[string]any{"session_id": id, "text": "hello"})
			code, data := refusalOf(t, err)
			if code != tc.wantCode || data["delivered"] != "none" {
				t.Fatalf("%s: code=%q data=%v, want code=%q delivered=none", tc.name, code, data, tc.wantCode)
			}
			if tc.wantReason != "" && data["reason"] != tc.wantReason {
				t.Fatalf("%s: data=%v, want reason=%q", tc.name, data, tc.wantReason)
			}
			if sawForce != nil {
				t.Fatalf("ordinary session.send must never pass force, got %v", sawForce)
			}
			if tc.wantDialog != "" {
				if data["dialog"] != tc.wantDialog || data["notice"] != false {
					t.Fatalf("dialog data = %v, want dialog=%q notice=false", data, tc.wantDialog)
				}
			} else if _, has := data["dialog"]; has {
				t.Fatalf("unexpected dialog headline in data: %v", data)
			}
		})
	}

	// After terminal.send confirms a blocked refusal, workAgentCalls never issues a post-failure terminal.read
	// (reusing only the screen already captured before sending) so refusal latency cannot turn into a caller timeout.
	t.Run("blocked refusal does not issue post-send screen read", func(t *testing.T) {
		var afterSend atomic.Bool
		postReads := 0
		hc.reset()
		hc.handle("terminal.send", func(map[string]any) any {
			afterSend.Store(true)
			return hcFail{"blocked"}
		})
		hc.handle("terminal.read", func(map[string]any) any {
			if afterSend.Load() {
				postReads++
			}
			return map[string]any{"text": "Allow command?\n❯ 1. Yes\n  2. No\n\nEsc to cancel\n", "complete": true, "how": "screen"}
		})
		_, err := request(t, n, "session.send", map[string]any{"session_id": id, "text": "hello"})
		code, data := refusalOf(t, err)
		if code != "dialog_open" || data["delivered"] != "none" || data["dialog"] != "Allow command?" {
			t.Fatalf("code=%q data=%v, want dialog_open delivered=none dialog=Allow command?", code, data)
		}
		if postReads != 0 {
			t.Fatalf("post-send terminal.read called %d times, want 0", postReads)
		}
	})
}

// A colored screen read gets the plain rows (CRLF-ended like colored ones); "recent" reads the screen too (asking for
// history would scroll a full-screen program).
func TestHerdrCoreScreenIsPlain(t *testing.T) {
	n, hc := hcSession(t)
	hc.setScreen("t1", "line one\nline two\n")
	res, err := request(t, n, "session.screen", map[string]any{"session_id": sidA, "format": "ansi"})
	if err != nil {
		t.Fatal(err)
	}
	if res["text"] != "line one\r\nline two\r\n" || res["status"] != proto.StatusIdle {
		t.Errorf("screen = %q", res)
	}
	if _, err := request(t, n, "session.screen", map[string]any{"session_id": sidA, "source": "recent", "lines": 500}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, hc.trace(), []string{
		call("terminal.read", map[string]any{"terminal": "t1", "lines": 0}),
		call("terminal.read", map[string]any{"terminal": "t1", "lines": 0}),
	})
}

// An older core without size notifications falls back to screen reads.
func TestHerdrCoreOldCoreHasNoTerminalStream(t *testing.T) {
	n, _ := hcSession(t)
	watchHerdrCore(t, n.hosts.Get(host.HerdrCore).(host.Watcher))
	// herdr can stream here (the default-binary cache terminal tests use): only herdr-core cannot.
	classic.ObserveSupport.Set("", true)
	_, err := request(t, n, "terminal.watch", map[string]any{"session_id": sidA})
	if err == nil || !strings.HasPrefix(err.Error(), "unsupported") {
		t.Fatalf("terminal.watch = %v", err)
	}
}

// Events from herdr-core take a snapshot at once: the subscription's start, then each change but size / keep and
// another machine's.
func TestHerdrCoreEventsKickARefresh(t *testing.T) {
	n, _, hc, _ := hcNode(t)
	sig := newWatcherSignals()
	n.hostSig = map[string]*watcherSignals{host.HerdrCore: sig}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go n.watchHost(ctx, n.hosts.Get(host.HerdrCore).(host.Watcher), sig)
	select {
	case <-hc.subbed:
	case <-time.After(3 * time.Second):
		t.Fatal("never subscribed")
	}
	kicked := func() bool {
		select {
		case <-sig.KickChan():
			return true
		case <-time.After(300 * time.Millisecond):
			return false
		}
	}
	if !kicked() {
		t.Fatal("no snapshot once the stream started")
	}
	hc.push("event", map[string]any{"type": "size", "terminal": "t1", "seq": 1, "data": map[string]any{}})
	hc.push("event", map[string]any{"type": "status", "terminal": "m/t1", "seq": 2, "data": map[string]any{}})
	hc.push("heartbeat", map[string]any{"seq": 2})
	if kicked() {
		t.Fatal("a size / another machine's / heartbeat event took a snapshot")
	}
	hc.push("event", map[string]any{"type": "status", "terminal": "t1", "seq": 3, "data": map[string]any{}})
	if !kicked() {
		t.Fatal("a status event took no snapshot")
	}
	hc.push("missed", map[string]any{"seq": 9, "terminals": []any{}})
	if !kicked() {
		t.Fatal("missed events took no snapshot")
	}
	// A status into or out of blocked is a card's: urgent (#751); working → done is not.
	sig.ClearUrgent()
	status := func(seq int, terminal, state string) bool {
		hc.push("event", map[string]any{"type": "status", "terminal": terminal, "seq": seq,
			"data": map[string]any{"status": map[string]any{"app": "claude-code", "state": state}}})
		if !kicked() {
			t.Fatalf("status %s took no snapshot", state)
		}
		wasUrgent := sig.Urgent()
		sig.ClearUrgent()
		return wasUrgent
	}
	// t1 said a status (none) above; t2 is new.
	if status(10, "t1", "working") || status(11, "t1", "done") || !status(12, "t1", "blocked") || status(13, "t1", "blocked") ||
		!status(14, "t1", "working") || !status(15, "t2", "idle") {
		t.Fatal("urgent only into or out of blocked, and on a terminal's first status")
	}
}

// herdr-core not running: no sessions, at once, nothing logged (and the refresh succeeds: nothing runs there); one
// that went away takes its sessions with it.
func TestHerdrCoreAbsentOrGone(t *testing.T) {
	n, _, hc, home := hcNode(t)
	writeClaudePID(t, home, 4242, sidB)
	writeTranscript(t, home, hcCwd, sidB, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	hc.setTerminals(hcTerminal("t1", "claude-code", "idle", 4242, "claude", hcCwd, "", "", ""))
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agent(sidB); !ok {
		t.Fatal("herdr-core's session not found")
	}
	if err := hc.stop(); err != nil {
		t.Fatal(err)
	}
	if err := n.refreshHosts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.agent(sidB); ok {
		t.Error("herdr-core stopped, its session is still live")
	}

	var logged []string
	var mu sync.Mutex
	c := &herdrcore.Client{Socket: "/tmp/persona-no-such-dir/c.sock", Log: func(format string, args ...any) {
		mu.Lock()
		logged = append(logged, fmt.Sprintf(format, args...))
		mu.Unlock()
	}}
	n.hosts.Set(newHerdrCoreHost(c))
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

// With herdr-core as the engine, a terminal running classic herdr's client is not claude's, whatever state passes
// through it.
func TestHerdrCoreSkipsANestedHerdr(t *testing.T) {
	n, _, hc, home := hcNode(t)
	writeClaudePID(t, home, 4242, sidA)
	writeTranscript(t, home, hcCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"x"}`)
	nested := hcTerminal("t1", "claude-code", "working", 4242, "/usr/local/bin/herdr", hcCwd, "", "", "")
	hc.setTerminals(nested)
	if list := listSessions(t, n); len(byID(list)) != 0 && byID(list)[sidA].Status != proto.StatusOffline {
		t.Errorf("a nested herdr became a session: %+v", byID(list)[sidA])
	}
	if _, ok := n.agent(sidA); ok {
		t.Error("a nested herdr is an agent")
	}
}

// End-to-end through herdrCoreHost + Node: a claude session launched via a non-exec bash wrapper is bound to its
// herdr-core pane and workspace, PaneProcesses returns claude's pid first, and Prompt succeeds (#18630).
func TestHerdrCoreHostBindsWrappedClaudeSession(t *testing.T) {
	n, _, hc, home := hcNode(t)
	const shellPID, wrapperPID, agentPID = 255517, 260927, 261033
	wrapped := func(cmd string) *herdrCoreHost {
		procs := map[int]proc{
			shellPID: {cmd: "bash"}, wrapperPID: {ppid: shellPID, cmd: "bash"},
			wrapperPID + 1: {ppid: wrapperPID, cmd: "bwrap"},
			agentPID:       {ppid: wrapperPID + 1, cmd: cmd},
		}
		lister := func(context.Context) (map[int]hostproc.Proc, error) {
			out := make(map[int]hostproc.Proc, len(procs))
			for pid, p := range procs {
				out[pid] = hostproc.NewProc(p.ppid, p.tty, p.cmd)
			}
			return out, nil
		}
		return herdr.NewCoreHost(&herdrcore.Client{Socket: hc.sock}, herdr.WithProcLister(lister))
	}
	hch := wrapped("claude")
	n.hosts = host.NewRegistry(hch)
	writeClaudePID(t, home, agentPID, sidA)
	writeTranscript(t, home, hcCwd, sidA, time.Now().Add(-time.Minute), `{"type":"custom-title","customTitle":"Wrapped session"}`)
	term := hcTerminal("t15", "claude-code", "done", wrapperPID, "bash", hcCwd, "S1", "T1", "proj / 1")
	term["pid"] = shellPID
	term["foreground"] = map[string]any{
		"pid":  wrapperPID,
		"name": "bash",
		"argv": []string{"bash", "/usr/local/bin/claude-wrapper"},
		"cwd":  hcCwd,
	}
	hc.setTerminals(term)
	hc.doc = map[string]any{"spaces": []any{map[string]any{"id": "S1", "name": "proj", "folder": hcCwd,
		"tabs": []any{map[string]any{"id": "T1", "name": "tab-1"}}}}}

	sessions := byID(listSessions(t, n))
	s, found := sessions[sidA]
	if !found {
		t.Fatalf("wrapped session %s not listed; sessions=%v", sidA, sessions)
	}
	if s.Host != host.HerdrCore || s.PaneID != "herdr-core:t15" || s.SpaceName != "proj" {
		t.Errorf("wrapped session = host:%q pane:%q space:%q, want herdr-core / herdr-core:t15 / proj", s.Host, s.PaneID, s.SpaceName)
	}
	pane := host.PaneRef{Kind: host.HerdrCore, ID: "t15"}
	if err := hch.Prompt(context.Background(), pane, "continue"); err != nil {
		t.Errorf("Prompt on wrapped terminal failed: %v", err)
	}
	for _, cmd := range []string{"claude", "agy", "codex", "traex", "omp", "2.1.330"} {
		pids, err := wrapped(cmd).PaneProcesses(context.Background(), pane)
		if err != nil || len(pids) != 2 || pids[0] != agentPID || pids[1] != shellPID {
			t.Errorf("%s: PaneProcesses = %v, %v, want [%d %d]", cmd, pids, err, agentPID, shellPID)
		}
	}
}

// session.close: ctrl+c twice, then terminal.kill — what closing a pane in the Herdr app does (the app then drops the
// pane). A terminal already finished or gone counts as closed; one still live after the kill is an error.
func TestHerdrCoreClose(t *testing.T) {
	n, hc := hcSession(t)
	hc.handle("terminal.kill", func(p map[string]any) any {
		k := hcTerminal("t1", "", "", 0, "", hcCwd, "", "", "")
		k["state"] = "finished"
		return k
	})
	if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, hc.trace(), []string{
		call("terminal.keys", map[string]any{"terminal": "t1", "keys": []any{"ctrl+c"}}),
		call("terminal.keys", map[string]any{"terminal": "t1", "keys": []any{"ctrl+c"}}),
		call("terminal.kill", map[string]any{"terminal": "t1"}),
	})

	// Already gone: the keys fail, the kill finds nothing; closed all the same.
	for _, kind := range []string{"finished", "not_found"} {
		n, hc := hcSession(t)
		hc.handle("terminal.keys", func(map[string]any) any { return hcFail{"finished"} })
		if kind == "not_found" {
			hc.handle("terminal.kill", func(map[string]any) any { return hcFail{"not_found"} })
		} else {
			hc.handle("terminal.kill", func(map[string]any) any {
				k := hcTerminal("t1", "", "", 0, "", hcCwd, "", "", "")
				k["state"] = "finished"
				return k
			})
		}
		if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
		if tr := hc.trace("terminal.kill"); len(tr) != 1 {
			t.Errorf("%s: kills %v", kind, tr)
		}
	}

	// Still live after the kill (the core did not end it): not closed.
	n, hc = hcSession(t)
	hc.handle("terminal.kill", func(map[string]any) any { return hcTerminal("t1", "", "", 0, "", hcCwd, "", "", "") })
	if _, err := request(t, n, "session.close", map[string]any{"session_id": sidA}); err == nil {
		t.Error("closed a terminal that still runs")
	}
}

// A session herdr-core never had cannot be closed; the refusal does not name an engine.
func TestHerdrCoreCloseUnknown(t *testing.T) {
	n, hc := hcSession(t)
	_, err := request(t, n, "session.close", map[string]any{"session_id": "0d000000-0000-4000-8000-0000000000ff"})
	if err == nil || strings.Contains(err.Error(), "herdr") {
		t.Fatalf("close of an unknown session: %v", err)
	}
	if tr := hc.trace(); len(tr) != 0 {
		t.Errorf("herdr-core called: %v", tr)
	}
}
