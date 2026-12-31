package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"cmp"
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Simulate Claude returning an unanswered prompt after Escape (#24231).
// Record both keystrokes and the resulting submissions to catch duplicates.

const withdrawID = "0d000000-0000-4000-8000-000000024231"

type withdrawSim struct {
	bareHost
	agent            string // "claude", "codex"
	status           string // the host's agent_status
	title            string // the terminal title, with Claude's mark (✳ resting, ◐ working)
	workLine         bool   // Claude's work line above the box ("✻ Thinking… (…)")
	escHint          bool   // "esc to interrupt" under the box
	box              string // the input box
	sent             []string
	unreadAfterClear bool
}

func newWithdrawSim(box string) *withdrawSim {
	return &withdrawSim{bareHost: bareHost{kind: host.Herdr}, agent: "claude", status: proto.StatusIdle, title: "✳ Weather app", box: box}
}

func (s *withdrawSim) Read(_ context.Context, _ host.PaneRef, o host.ReadOpts) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unreadAfterClear && len(s.keys) > 0 {
		return "", nil
	}
	rule := simLine
	if o.ANSI {
		rule = "\x1b[38;2;136;136;136m" + simLine + "\x1b[0m"
	}
	rows := []string{"❯ 一", "● 答一", ""}
	if s.workLine {
		rows = append(rows, "✻ Thinking… (3s · ↓ 120 tokens)", "")
	}
	rows = append(rows, rule, "❯ "+strings.ReplaceAll(s.box, "\n", "\n  "))
	foot := "  ⏵⏵ auto mode on (shift+tab to cycle) · 12% until auto-compact"
	if s.escHint {
		foot += " · esc to interrupt"
	}
	return strings.Join(append(rows, rule, foot), "\n"), nil
}

func (s *withdrawSim) pressed() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.keys, " ")
}

func (s *withdrawSim) set(f func(s *withdrawSim)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

func (s *withdrawSim) Agent(context.Context, host.PaneRef) (*host.Agent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &host.Agent{Agent: s.agent, AgentStatus: s.status, RawTitle: s.title, PaneID: "w1:p1"}, nil
}

func (s *withdrawSim) SendKeys(_ context.Context, _ host.PaneRef, keys ...string) error {
	s.set(func(s *withdrawSim) {
		for _, k := range keys {
			s.keys = append(s.keys, k)
			if k == "ctrl+c" || k == "ctrl+u" && !strings.Contains(s.box, "\n") {
				s.box = ""
			}
		}
	})
	return nil
}

func (s *withdrawSim) Prompt(_ context.Context, _ host.PaneRef, text string) error {
	s.set(func(s *withdrawSim) { s.sent = append(s.sent, s.box+text) })
	return nil
}

// An answered prompt, then an open turn with only its attachments.
func withdrawLines(at time.Time, more ...string) []string {
	ts := func(d time.Duration) string { return at.Add(d).UTC().Format(time.RFC3339Nano) }
	return append([]string{
		`{"type":"user","uuid":"u1","parentUuid":null,"timestamp":"` + ts(-time.Minute) + `","message":{"role":"user","content":"一"}}`,
		`{"type":"assistant","uuid":"a1","parentUuid":"u1","timestamp":"` + ts(-50*time.Second) + `","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"答一"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"t1","parentUuid":"a1","timestamp":"` + ts(-49*time.Second) + `","durationMs":1000}`,
		`{"type":"user","uuid":"u2","parentUuid":"t1","timestamp":"` + ts(0) + `","message":{"role":"user","content":"按这个做"}}`,
		`{"type":"attachment","uuid":"x2","parentUuid":"u2","timestamp":"` + ts(0) + `","attachment":{"type":"environment"}}`,
	}, more...)
}

// withdrawNode is a node with one Claude in a herdr pane (sim) and its transcript.
func withdrawNode(t *testing.T, sim *withdrawSim, lines []string) (*Node, string) {
	t.Helper()
	n := remoteTestNode(t)
	n.hosts, n.firstPromptParent = host.NewRegistry(sim), t.Context()
	t.Cleanup(n.firstWait.Wait)
	seedLiveAgents(n, map[string]host.Agent{withdrawID: {Agent: sim.agent, PaneID: "w1:p1", Cwd: "/work/repo", AgentStatus: sim.status, RawTitle: sim.title}})
	return n, writeRefusalTranscript(t, n, withdrawID, lines...)
}

func (n *Node) isWithdrawn(t *testing.T, line string) bool {
	t.Helper()
	f, err := n.file(withdrawID)
	if err != nil {
		t.Fatal(err)
	}
	return f.IsWithdrawn(line)
}

func TestWithdrawnWhenTranscriptAndTerminalSaySo(t *testing.T) {
	at := time.Now().Add(-2 * time.Second)
	sim := newWithdrawSim("按这个做")
	n, _ := withdrawNode(t, sim, withdrawLines(at))
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: withdrawID, ClientMsgID: "cid-1", Text: "按这个做", SentAt: at, Line: "u2", In: transcriptindex.EchoInTranscript})
	if !n.lookOnce(withdrawID, "w1:p1") || !n.isWithdrawn(t, "u2") || !n.withdraws.covers(withdrawID, at) {
		t.Fatal("missing withdrawal")
	}
	if r, _ := n.echoes.Record(withdrawID, "cid-1"); r.Withdrawn.IsZero() || sim.pressed() != "" {
		t.Fatal("expected an echo without keystrokes")
	}
	// A lost readback cannot authorize clearing another copy on retry.
	defer n.execution().Writes().Take(withdrawID)()
	opts := sendOpts{lockedSession: withdrawID}
	check := func() error { return n.checkPaneReady(t.Context(), "w1:p1", "claude", opts) }
	sim.unreadAfterClear = true
	if check() == nil || sim.box != "" {
		t.Fatal("send must wait for a verified empty input")
	}
	sim.unreadAfterClear, sim.box = false, "按这个做"
	if rewindCode(t, check()) != "input_draft" || sim.pressed() != "ctrl+k ctrl+u" {
		t.Fatal("cleared twice")
	}
}

// The turn stays open until a status check confirms a withdrawal.
func TestWithdrawnTurnIsOverForTheStatus(t *testing.T) {
	at := time.Now().Add(-2 * time.Second)
	sim := newWithdrawSim("按这个做")
	n, _ := withdrawNode(t, sim, withdrawLines(at))
	a := n.panes.View().Agent(withdrawID)
	if got := n.liveStatusIn(withdrawID, a, time.Now(), nil); got != proto.StatusWorking {
		t.Fatalf("before the look: %q", got)
	}
	eventually(t, "the status starts the look and it decides", func() bool { return n.isWithdrawn(t, "u2") })
	if got := n.liveStatusIn(withdrawID, a, time.Now(), nil); got != proto.StatusIdle {
		t.Fatalf("after the verdict: %q, want the host's idle", got)
	}
}

// One fact alone, or anything that says Claude went on or works, is no verdict: the message stays sent.
func TestNotWithdrawn(t *testing.T) {
	at := time.Now().Add(-2 * time.Second)
	reply := `{"type":"assistant","uuid":"a2","parentUuid":"x2","timestamp":"` + at.Add(time.Second).UTC().Format(time.RFC3339Nano) + `","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"1 2 3"}]}}`
	interrupt := func(parent string) string {
		return `{"type":"user","uuid":"i2","parentUuid":"` + parent + `","timestamp":"` + at.Add(2*time.Second).UTC().Format(time.RFC3339Nano) + `","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`
	}
	queued := `{"type":"user","uuid":"u3","parentUuid":"i2","timestamp":"` + at.Add(3*time.Second).UTC().Format(time.RFC3339Nano) + `","message":{"role":"user","content":"也看看测试"}}`
	cases := []struct {
		name  string
		lines []string
		sim   func(s *withdrawSim)
		hold  bool // a send holds the session's input lock
		again bool // the look ends undecided: later looks may still decide
	}{
		{name: "the box is empty (only the transcript says so)", lines: withdrawLines(at), sim: func(s *withdrawSim) { s.box = "" }, again: true},
		{name: "the reply began (only the box says so)", lines: withdrawLines(at, reply)},
		{name: "interrupted after the reply began", lines: withdrawLines(at, reply, interrupt("a2")), sim: func(s *withdrawSim) { s.box = "" }},
		// The queued message is the newest and unanswered now (Claude runs it next): looked at again, never u2.
		{name: "a message queued behind it", lines: withdrawLines(at, interrupt("x2"), queued), sim: func(s *withdrawSim) { s.box = "" }, again: true},
		{name: "words edited in the terminal", lines: withdrawLines(at), sim: func(s *withdrawSim) { s.box = "按这个做，先跑测试" }, again: true},
		{name: "the host says working", lines: withdrawLines(at), sim: func(s *withdrawSim) { s.status = proto.StatusWorking }, again: true},
		{name: "the title shows the spinner", lines: withdrawLines(at), sim: func(s *withdrawSim) { s.title = "◐ Weather app" }, again: true},
		{name: "a work line above the box", lines: withdrawLines(at), sim: func(s *withdrawSim) { s.workLine = true }, again: true},
		{name: "esc to interrupt under the box", lines: withdrawLines(at), sim: func(s *withdrawSim) { s.escHint = true }, again: true},
		{name: "a send is typing into the session", lines: withdrawLines(at), hold: true, again: true},
		{name: "not Claude in the pane", lines: withdrawLines(at), sim: func(s *withdrawSim) { s.agent = "codex" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sim := newWithdrawSim("按这个做")
			if c.sim != nil {
				sim.set(c.sim)
			}
			n, _ := withdrawNode(t, sim, c.lines)
			if c.hold {
				defer n.execution().Writes().Take(withdrawID)()
			}
			if decided := n.lookOnce(withdrawID, "w1:p1"); decided == c.again {
				t.Fatalf("look decided %v, want %v", decided, !c.again)
			}
			for _, line := range []string{"u2", "u3"} {
				if f := n.localTranscripts.Files().Get(withdrawID); f != nil && f.IsWithdrawn(line) {
					t.Fatalf("%s marked withdrawn", line)
				}
			}
			if n.withdraws.covers(withdrawID, at) || sim.pressed() != "" {
				t.Fatal("unexpected withdrawal or keystrokes")
			}
		})
	}
}

// Codex and the other runtimes keep their own behaviour: claudeStatus is not theirs, and the look never starts.
func TestWithdrawnOnlyForClaude(t *testing.T) {
	at := time.Now().Add(-2 * time.Second)
	sim := newWithdrawSim("按这个做")
	sim.agent = "codex"
	n, _ := withdrawNode(t, sim, withdrawLines(at))
	a := n.panes.View().Agent(withdrawID)
	if n.liveStatusIn(withdrawID, a, time.Now(), nil) != a.AgentStatus || !n.withdraws.first(withdrawID, at) ||
		n.withdraws.covers(withdrawID, at) || sim.pressed() != "" {
		t.Fatal("a Codex session was touched")
	}
}

// Restore the verdict after restart, but require fresh evidence before clearing.
func TestWithdrawnRecordAfterRestart(t *testing.T) {
	at := time.Now().Add(-2 * time.Second)
	sim := newWithdrawSim("")
	n, _ := withdrawNode(t, sim, withdrawLines(at))
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: withdrawID, ClientMsgID: "cid-1", Text: "按这个做", SentAt: at, Line: "u2", In: transcriptindex.EchoInTranscript, Withdrawn: at.Add(time.Second)})
	if !n.lookOnce(withdrawID, "w1:p1") || !n.isWithdrawn(t, "u2") || n.withdraws.latest(withdrawID).pane != "" || sim.pressed() != "" {
		t.Fatal("expected a restored verdict without pane access")
	}
	sim.box = "按这个做"
	defer n.execution().Writes().Take(withdrawID)()
	if err := n.checkPaneReady(t.Context(), "w1:p1", "claude", sendOpts{lockedSession: withdrawID}); err != nil || sim.box != "" {
		t.Fatalf("recheck after restart: %v", err)
	}
}

// Recovery belongs to a locked send. Preserve edited drafts and never let
// a stale verdict authorize clearing a different turn or session.
func TestSendAfterWithdrawnEmptiesTheBox(t *testing.T) {
	wide := strings.Repeat("界", 58)
	const paste = "\n\n<pasted_content>\noriginal\n</pasted_content>\n"
	for _, tc := range []struct{ name, raw, box, edit, keys string }{
		{"one row", "go", "go", "", "ctrl+k ctrl+u"},
		{"wrapped", wide + "end", wide + "\nend", "", "ctrl+c"},
		{"multiline", "blue\nsky", "blue\nsky", "", "ctrl+c"},
		{"paste replaced before first look", paste, "[Pasted text #3]", "", ""},
		{"paste changed", paste, "[Pasted text #2]", "[Pasted text #3]", ""},
		{"unseen paste", paste, "[Pasted text #2]", "", ""},
		{"edited", "go", "go", "go now", ""},
		{"space", "go", "go", "g o", ""},
		{"attachment", "go", "go", "go [Image #1]", ""},
		{"working", "go", "go", "", ""},
		{"new reply", "go", "go", "", ""},
		{"new identical turn", "go", "go", "", ""},
		{"rebound", "go", "go", "", ""},
		{"unlocked", "go", "go", "", ""},
		{"draft", "go", "mine", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sim := newWithdrawSim(tc.box)
			at := time.Now().Add(-time.Second)
			lines := withdrawLines(at)
			lines[3] = userLine("u2", at, tc.raw)
			n, path := withdrawNode(t, sim, lines)
			observe := tc.name != "draft" && tc.name != "unseen paste" && tc.name != "unlocked"
			if observe && (!n.lookOnce(withdrawID, "w1:p1") || !n.isWithdrawn(t, "u2")) {
				t.Fatal("no verdict")
			}
			switch tc.name {
			case "working":
				sim.workLine, sim.escHint = true, true
			case "new reply":
				appendEchoTestLine(t, path, `{"type":"assistant","uuid":"a2","parentUuid":"u2","message":{"role":"assistant","content":[{"type":"text","text":"reply"}]}}`)
			case "new identical turn":
				appendEchoTestLine(t, path, userLine("u3", time.Now(), "go"))
			case "rebound":
				deleteLiveAgent(n, withdrawID)
			default:
				sim.box = cmp.Or(tc.edit, sim.box)
			}
			var opts sendOpts
			if tc.name != "unlocked" {
				defer n.execution().Writes().Take(withdrawID)()
				opts.lockedSession = withdrawID
			}
			before := sim.box
			check := func() error { return n.checkPaneReady(t.Context(), "w1:p1", "claude", opts) }
			err := check()
			if tc.keys != "" {
				if err != nil || sim.box != "" || check() != nil {
					t.Fatalf("send refused: %v, box %q", err, sim.box)
				}
			} else if rewindCode(t, err) != "input_draft" || sim.box != before {
				t.Fatalf("lost draft %q: %v", before, err)
			}
			if sim.pressed() != tc.keys {
				t.Fatalf("keys %q, want %q", sim.pressed(), tc.keys)
			}
		})
	}
}

// #38633: once all the scheduled looks miss, the next send holds the very lock
// that prevented a background look. It must decide for itself before typing.
func TestWithdrawnOnSend(t *testing.T) {
	for _, name := range []string{"locked", "too early"} {
		t.Run(name, func(t *testing.T) {
			at := time.Now().Add(-2 * time.Second)
			sim := newWithdrawSim("")
			n, _ := withdrawNode(t, sim, withdrawLines(at))
			n.claudeTiming.Grace = 0
			n.echoes.Expect(transcriptindex.EchoRecord{SessionID: withdrawID, ClientMsgID: "cid", Text: "按这个做", SentAt: at, Line: "u2", In: transcriptindex.EchoInTranscript})
			n.withdraws.first(withdrawID, at)
			next := "按这个做" // an intentional resend
			release := func() {}
			if name == "locked" {
				release = n.execution().Writes().Take(withdrawID)
				sim.box, next = next, "next"
			}
			synctest.Test(t, func(t *testing.T) { n.lookForWithdrawn(t.Context(), withdrawID, "w1:p1") })
			release()
			sim.box = "按这个做"
			if n.isWithdrawn(t, "u2") || n.withdraws.first(withdrawID, at) {
				t.Fatal("expected missed checks")
			}
			if err := n.send(t.Context(), withdrawID, next, nil, sendOpts{}); err != nil {
				t.Fatal(err)
			}
			r, _ := n.echoes.Record(withdrawID, "cid")
			if !n.isWithdrawn(t, "u2") || r.Withdrawn.IsZero() || sim.pressed() != "ctrl+k ctrl+u" || len(sim.sent) != 1 || sim.sent[0] != next {
				t.Fatalf("keys %q, sent %q, withdrawal %v", sim.pressed(), sim.sent, r.Withdrawn)
			}
		})
	}
}

// A Stop looks for the returned prompt again. While the host still says idle, only the Stop itself can bring that about:
// reading a working status does it too.
func TestWithdrawnAfterStop(t *testing.T) {
	for _, status := range []string{proto.StatusWorking, proto.StatusIdle} {
		t.Run(status, func(t *testing.T) {
			at := time.Now().Add(-time.Second)
			sim := newWithdrawSim("")
			sim.status = status
			n, _ := withdrawNode(t, sim, withdrawLines(at))
			n.withdraws.first(withdrawID, at)
			if _, err := request(t, n, "session.interrupt", map[string]any{"session_id": withdrawID}); err != nil {
				t.Fatal(err)
			}
			sim.set(func(s *withdrawSim) { s.status, s.box = proto.StatusIdle, "按这个做" })
			a, _ := sim.Agent(t.Context(), host.PaneRef{})
			n.liveStatusIn(withdrawID, *a, time.Now(), nil)
			eventually(t, "Stop detects the returned prompt", func() bool { return n.isWithdrawn(t, "u2") })
			if sim.pressed() != "esc" || len(sim.sent) != 0 || sim.box == "" {
				t.Fatal("Stop resubmitted or cleared the prompt")
			}
		})
	}
}
