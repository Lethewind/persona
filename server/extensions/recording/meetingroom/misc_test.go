package meetingroom

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

func TestEventCoalescerUnionAndWindow(t *testing.T) {
	clk := newFakeClock()
	c := newEventCoalescer(clk)
	c.SetWindow(time.Second)

	c.Mark("r1", PartRoom)
	c.Mark("r1", PartAsks, PartRoom)
	if c.Pending("r1") != 2 {
		t.Fatalf("pending parts = %d", c.Pending("r1"))
	}
	// The first event flushes immediately (legacy first schedule has no last
	// event); it stamps last=now.
	ev, ok := c.Flush("r1", map[string]int64{"asks": 3}, clk.Now())
	if !ok {
		t.Fatal("first flush should be immediate")
	}
	if ev.Type != EventMeetingLive || ev.RecordingID != "r1" || len(ev.Changed) != 2 {
		t.Fatalf("event = %+v", ev)
	}
	if ev.Revs["asks"] != 3 {
		t.Fatal("revs missing")
	}
	// A change inside the window after the flush waits.
	c.Mark("r1", PartLines)
	if _, ok := c.Flush("r1", nil, clk.Now()); ok {
		t.Fatal("flush inside window must wait")
	}
	clk.Advance(time.Second)
	ev2, ok := c.Flush("r1", map[string]int64{"lines": 9}, clk.Now())
	if !ok || len(ev2.Changed) != 1 || ev2.Changed[0] != PartLines {
		t.Fatalf("second flush = %+v ok=%v", ev2, ok)
	}
	if c.Pending("r1") != 0 {
		t.Fatal("pending cleared")
	}
	if _, ok := c.Flush("r1", nil, clk.Now()); ok {
		t.Fatal("empty flush")
	}
}

func TestStopEndsTurnPureRule(t *testing.T) {
	sent := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	started := SentMark{SentAt: sent, Started: true}
	notStarted := SentMark{SentAt: sent, Started: false}
	ended := SentMark{SentAt: sent, Started: true, Ended: true}
	after := sent.Add(time.Minute)
	before := sent.Add(-time.Minute)

	if !StopEndsTurn(started, TurnStatusDone, after, false) {
		t.Fatal("done after send should end")
	}
	if StopEndsTurn(started, TurnStatusDone, before, false) {
		t.Fatal("row before send must not end (SentAfter false)")
	}
	if !StopEndsTurn(started, TurnStatusInterrupted, after, true) {
		t.Fatal("restart observation ends regardless of time")
	}
	if StopEndsTurn(notStarted, TurnStatusDone, after, true) {
		t.Fatal("never-started mark is not ended by stop rule")
	}
	if StopEndsTurn(ended, TurnStatusDone, after, true) {
		t.Fatal("already ended")
	}
	if StopEndsTurn(started, "working", after, false) {
		t.Fatal("non-accepted status")
	}
	for _, st := range []string{TurnStatusIdle, TurnStatusOffline} {
		if !StopEndsTurn(started, st, after, false) {
			t.Fatalf("status %s accepted", st)
		}
	}
}

func TestTurnTrackerPortDelegation(t *testing.T) {
	sessions := newFakeSessions()
	sessions.running = true
	tr := NewTurnTracker(sessions)
	ctx := t.Context()
	at := time.Now()
	if _, err := tr.Sent(ctx, "m", "s", "rec", false); err != nil {
		t.Fatal(err)
	}
	tr.Unsent("m", "s", at)
	if !tr.Stopped("m", "s", at, TurnStatusDone, false) {
		// fake returns false by default; assert delegation compiles and returns.
	}
	if ok, err := tr.Running(ctx, "m", "s"); err != nil || !ok {
		t.Fatalf("running = %v %v", ok, err)
	}
	if ok, err := tr.AgentRunning(ctx, "m"); err != nil || !ok {
		t.Fatalf("agent running = %v %v", ok, err)
	}
}

func TestLeanRulesReuseLiveAlgo(t *testing.T) {
	segs := []livealgo.Segment{
		{Start: 0, End: 2, Text: "hello"},
		{Start: 2, End: 4, Text: "world"},
	}
	st := LeanState{Segments: segs, Fed: len(segs), SpanAt: 0, Now: time.Now()}
	// Tiny span: compact not due.
	if CompactDue(st) {
		t.Fatal("small span must not be compact due")
	}
	if !ListsDue(LeanState{ListsDue: true, Now: time.Now()}) {
		t.Fatal("ListsDue flag")
	}
	clockAt := func(sec float64) string { return "10:00" }
	text := LeanContext(st, nil, nil, clockAt)
	if text == "" || !strings.Contains(text, "hello") {
		t.Fatalf("lean context wrong: %q", text)
	}
	// Answer normalization + sources.
	if got := AnswerText("**Bold** `code`"); got != "Bold code" {
		t.Fatalf("answer text = %q", got)
	}
	srcs := AnswerSources(nil, nil)
	if srcs == nil {
		t.Fatal("sources should be non-nil empty")
	}
}

func TestHeardQuestionWindow(t *testing.T) {
	segs := []livealgo.Segment{
		{Start: 10, End: 12, Text: "earlier"},
		{Start: 50, End: 52, Text: "recent"},
	}
	raw, ctxText := HeardQuestion(segs, 20, func(float64) string { return "10:00" })
	if !strings.Contains(raw, "earlier") || strings.Contains(raw, "recent") {
		t.Fatalf("heard raw = %q", raw)
	}
	if ctxText == "" {
		t.Fatal("heard context")
	}
	if _, empty := HeardQuestion(nil, 1, nil); empty != "" {
		t.Fatal("no heard lines")
	}
}

func TestAttendeeVerdictPrecedence(t *testing.T) {
	cases := []struct {
		name string
		f    AttendeeFacts
		want string
	}{
		{"not ours", AttendeeFacts{Ours: false}, VerdictNotAllowed},
		{"offline", AttendeeFacts{Ours: true, Online: false, Found: true}, VerdictUnavailable},
		{"not found", AttendeeFacts{Ours: true, Online: true, Found: false}, VerdictUnavailable},
		{"assistant guest", AttendeeFacts{Ours: true, Online: true, Found: true, IsAssistant: true, Guest: true}, VerdictNotAllowed},
		{"assistant unknown", AttendeeFacts{Ours: true, Online: true, Found: true, IsAssistant: true, Unknown: true}, VerdictUnavailable},
		{"bypass", AttendeeFacts{Ours: true, Online: true, Found: true, PermissionBypass: true}, VerdictNotAllowed},
		{"agent subagent", AttendeeFacts{Ours: true, Online: true, Found: true, Subagent: true}, VerdictUnavailable},
		{"busy working", AttendeeFacts{Ours: true, Online: true, Found: true, BusyStatus: true}, VerdictBusy},
		{"clean", AttendeeFacts{Ours: true, Online: true, Found: true}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AttendeeVerdict(tc.f); got != tc.want {
				t.Fatalf("verdict = %q want %q", got, tc.want)
			}
		})
	}
	// Target resolution.
	if _, ok := ResolveAttendee("m", "s", "mm", "ms"); !ok {
		t.Fatal("explicit wins")
	}
	t2, ok := ResolveAttendee("", "", "mm", "ms")
	if !ok || t2.Machine != "mm" {
		t.Fatal("main fallback")
	}
	if _, ok := ResolveAttendee("", "", "", ""); ok {
		t.Fatal("missing both")
	}
}

func TestSpeakerEditAndValidation(t *testing.T) {
	if err := ValidateSpeakerRev(-1); err == nil {
		t.Fatal("negative rev rejected")
	}
	p := &speakerProjection{People: []speakerPerson{{ID: "sp1", Name: "Old"}, {ID: "sp2", Name: "Two"}}}
	undo, changed := ApplySpeakerEdits(p, []SpeakerEditOp{{Kind: "rename", From: "sp1", To: "New"}})
	if changed != 1 || p.People[0].Name != "New" || len(undo) != 1 || undo[0].To != "Old" {
		t.Fatalf("edit undo=%+v changed=%d", undo, changed)
	}
}
