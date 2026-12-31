package schedule

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

// continuedLog is a conversation written one event at a time, beside what runTurns has to make of it. The expectation
// follows from the events alone: which of them was the run's input, the hub's Continue or somebody else's input.
type continuedLog struct {
	run            ScheduleRun
	items          []proto.Item
	earlier, last  []string // item IDs
	started, taken bool     // the run's input is in; another input followed it
}

func newContinuedLog(answered bool) *continuedLog {
	at := time.Date(2026, 1, 1, 8, 0, 0, 700_000_000, time.UTC)
	l := &continuedLog{run: ScheduleRun{ID: overtakenRunID, RefID: "fu_once", At: at, Of: at, MachineID: "mac", SessionID: "chat-once"}}
	if answered {
		l.run.WaitingAtExit = true
		l.run.OwnerAnswer = ownerAnswerReceipt{Card: "card", Asked: at.Add(time.Second), Delivery: ownerDelivery}
	}
	return l
}

func (l *continuedLog) write(it proto.Item) string {
	it.Seq = len(l.items) + 1
	it.ID = fmt.Sprintf("%d@a#0", it.Seq)
	if it.TS.IsZero() {
		it.TS = l.run.At.Truncate(time.Second).Add(time.Duration(it.Seq) * time.Second)
	}
	l.items = append(l.items, it)
	return it.ID
}

// input is a turn's first item. Only the hub's Continue right after the run's own work goes on with the run.
func (l *continuedLog) input(it proto.Item, hubs bool) {
	id := l.write(it)
	switch {
	case !l.started || l.taken:
	case !hubs:
		l.taken = true
	default:
		if len(l.earlier) > 0 {
			l.last = l.last[1:] // the hub's own words are no part of the run
		}
		l.earlier, l.last = append(l.earlier, l.last...), []string{id}
	}
}

func (l *continuedLog) start(it proto.Item) {
	l.last, l.started = []string{l.write(it)}, true
}

func (l *continuedLog) work(items ...proto.Item) {
	for _, it := range items {
		if id := l.write(it); l.started && !l.taken {
			l.last = append(l.last, id)
		}
	}
}

// fataler is a *testing.T or a *rapid.T.
type fataler interface {
	Helper()
	Fatalf(string, ...any)
}

func (l *continuedLog) check(t fataler) {
	t.Helper()
	before := slices.Clone(l.items)
	earlier, last, current := runTurns(l.items, l.run)
	if wantCurrent := l.started && !l.taken; !slices.Equal(itemIDs(earlier), l.earlier) || !slices.Equal(itemIDs(last), l.last) || current != wantCurrent {
		t.Fatalf("runTurns = %v, %v, current=%v\nwant %v, %v, current=%v\nitems %+v",
			itemIDs(earlier), itemIDs(last), current, l.earlier, l.last, wantCurrent, l.items)
	}
	if got, want := continuedRun(l.items, l.run), l.started && !l.taken && len(l.earlier) > 0; got != want {
		t.Fatalf("continuedRun = %v, want %v\nitems %+v", got, want, l.items)
	}
	if !reflect.DeepEqual(l.items, before) {
		t.Fatalf("reading the history changed it:\n%+v\nbefore %+v", l.items, before)
	}
}

func itemIDs(items []proto.Item) (ids []string) {
	for _, it := range items {
		ids = append(ids, it.ID)
	}
	return ids
}

func userText(text string, src *proto.MessageSource) proto.Item {
	return proto.Item{Role: "user", Kind: proto.KindText, Text: text, Source: src}
}

// ownInput is what starts l's run: its prompt, or the relay of the owner's answer.
func (l *continuedLog) ownInput() proto.Item {
	if l.run.OwnerAnswer.Card == "" {
		return userText("Check the build", &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: l.run.ID})
	}
	src := &proto.MessageSource{Kind: proto.SourceNotice, OwnerSubscribed: true}
	return userText(prompts.RelayMessageText("Go ahead", src, ownerDelivery), nil)
}

// hubContinues are the forms in which a computer can echo the hub's own Continue.
func hubContinues() map[string]proto.Item {
	src := &proto.MessageSource{Kind: proto.SourceAutoContinue}
	block := userText(prompts.MessageSourceText("Continue", src), nil)
	blockAndID, retryID, segmentID := block, userText("Continue", nil), userText("Continue", nil)
	blockAndID.ClientMsgID = "limit-fallback:batch"
	retryID.ClientMsgID = "model-retry:chat-once:1:1"
	segmentID.ClientMsgID = proto.SegmentOnceIDPrefix + retryID.ClientMsgID
	return map[string]proto.Item{"source": userText("Continue", src), "block": block, "block and ID": blockAndID,
		"retry ID": retryID, "segment ID": segmentID}
}

// laterInputs start a turn that is not the run's, however much they look like the hub going on with it.
func laterInputs() map[string]proto.Item {
	manual, quoted := userText("Continue", nil), userText(prompts.ProtectUserMessage(prompts.MessageSourceText("Continue",
		&proto.MessageSource{Kind: proto.SourceAutoContinue})), nil)
	manual.ClientMsgID, quoted.ClientMsgID = "manual", "manual"
	forwarded := userText("Continue", nil)
	forwarded.From, forwarded.ClientMsgID = "another chat", "model-retry:chat-once:1:1"
	return map[string]proto.Item{
		"supervision": userText("How far is the task?", &proto.MessageSource{Kind: proto.SourceSupervision}),
		"another run": userText("Check the build", &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: "run_other"}),
		"owner":       manual, "owner quoting the hub": quoted, "another chat": forwarded,
		"owner's image": {Role: "user", Kind: proto.KindImage},
	}
}

// turnWork is what a turn can hold without another one starting.
func turnWork() map[string][]proto.Item {
	queued := userText("And the release?", nil)
	queuedContinue := userText("Continue", &proto.MessageSource{Kind: proto.SourceAutoContinue})
	queued.Queued, queuedContinue.Queued = true, true
	return map[string][]proto.Item{
		"tool call": {{Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "t"},
			{Role: "user", Kind: proto.KindToolResult, ToolUseID: "t", Text: "ok"}},
		"tool's image":    {{Role: "user", Kind: proto.KindImage, ToolUseID: "t"}},
		"queued message":  {queued},
		"queued image":    {{Role: "user", Kind: proto.KindImage, Queued: true}},
		"queued Continue": {queuedContinue},
		"reply":           {{Role: "assistant", Kind: proto.KindText, Text: overtakenAnswer}},
		"model error":     {{Role: "assistant", Kind: proto.KindText, Text: overtakenError}},
		"turn end":        {{Role: "system", Kind: TurnDurationKind, TurnDuration: &proto.TurnDuration{}}},
		"checkpoint":      {{Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice}},
	}
}

func drawNamed[T any](t *rapid.T, label string, from map[string]T) T {
	names := make([]string, 0, len(from))
	for name := range from {
		names = append(names, name)
	}
	slices.Sort(names)
	return from[rapid.SampledFrom(names).Draw(t, label)]
}

// step writes one event. A Continue before the run's input, or after another one, belongs to that other work.
func (l *continuedLog) step(t *rapid.T) {
	switch rapid.SampledFrom([]string{"work", "work", "continue", "continue", "input"}).Draw(t, "event") {
	case "work":
		l.work(drawNamed(t, "work", turnWork())...)
	case "continue":
		l.input(drawNamed(t, "continue", hubContinues()), true)
	case "input":
		l.input(drawNamed(t, "input", laterInputs()), false)
	}
}

func drawContinuedLog(t *rapid.T, check bool) *continuedLog {
	l := newContinuedLog(rapid.Bool().Draw(t, "owner answered"))
	step := func(events int, write func()) {
		for range events {
			write()
			if check {
				l.check(t)
			}
		}
	}
	if l.run.OwnerAnswer.Card != "" {
		l.write(userText("Check the build", &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: l.run.ID}))
	}
	step(rapid.IntRange(0, 4).Draw(t, "before"), func() { l.step(t) })
	step(1, func() { l.start(l.ownInput()) })
	step(rapid.IntRange(0, 12).Draw(t, "after"), func() { l.step(t) })
	return l
}

// Whatever the conversation holds, and however far it got: the run is its own input, its work and the hub's Continues of
// it, in order and complete, until the first other input. Nothing after that input is the run's again.
func TestRapidRunTurnsFollowTheRunUntilAnotherInput(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) { drawContinuedLog(t, true) })
}

// A history that does not hold the run's input exactly once, in the form it was sent, proves nothing about the run.
func TestRapidRunTurnsNeedTheRunsInputOnce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		l := drawContinuedLog(t, false)
		own := slices.IndexFunc(l.items, func(it proto.Item) bool {
			return it.ID == slices.Concat(l.earlier, l.last)[0]
		})
		how := rapid.SampledFrom([]string{"missing", "twice", "queued", "from another chat", "too early", "no ID"}).Draw(t, "how")
		switch how {
		case "missing":
			l.items = slices.Delete(l.items, own, own+1)
		case "twice":
			again := l.ownInput()
			again.ID, again.TS = "again", l.items[len(l.items)-1].TS
			l.items = slices.Insert(l.items, rapid.IntRange(own+1, len(l.items)).Draw(t, "where"), again)
		case "queued":
			l.items[own].Queued = true
		case "from another chat":
			l.items[own].From = "another chat"
		case "too early":
			l.items[own].TS = l.run.At.Truncate(time.Second).Add(-time.Nanosecond)
		case "no ID":
			l.items[own].ID = ""
		}
		earlier, last, current := runTurns(l.items, l.run)
		if len(earlier) != 0 || len(last) != 0 || current || continuedRun(l.items, l.run) {
			t.Fatalf("%s: runTurns = %v, %v, current=%v\nitems %+v", how, itemIDs(earlier), itemIDs(last), current, l.items)
		}
	})
}

// overtakenPlay is a one-off run's own work: the model errors the hub went on after, then the attempt that ended it.
type overtakenPlay struct {
	attempts []overtakenAttempt
	whole    bool
}

type overtakenAttempt struct {
	worked  bool // it called a tool before its reply
	flagged bool // the runtime marked the reply as an error
	reply   string
}

func (p overtakenPlay) items(start time.Time) (items []proto.Item) {
	for i, a := range p.attempts {
		at := start.Add(time.Duration(i) * 5 * time.Second)
		src, ask := &proto.MessageSource{Kind: proto.SourceFollowup, ScheduleRunID: overtakenRunID}, "Check the build"
		if i > 0 {
			src, ask = &proto.MessageSource{Kind: proto.SourceAutoContinue}, "Continue"
		}
		turn := overtakenTurnItems(1+2*i, src, ask, a.reply, at, at.Add(4*time.Second))
		if a.flagged {
			turn = overtakenFlagged(turn)
		}
		if a.worked {
			turn = overtakenWorked(turn)
		}
		items = append(items, turn...)
	}
	return items
}

// want is how the run ended: by its last attempt's reply and nothing else.
func (p overtakenPlay) want() assistantwire.ScheduleRunPhase {
	switch end := p.attempts[len(p.attempts)-1]; {
	case end.reply == overtakenError:
		return assistantwire.ScheduleFailed
	case end.flagged:
		return assistantwire.ScheduleUnconfirmed
	}
	return assistantwire.ScheduleSucceeded
}

// check follows the run through the live watch and both checks after it, and once through those checks alone.
func (p overtakenPlay) check(t *testing.T, rt fataler) {
	rt.Helper()
	want := p.want()
	var host *continuedHost
	var again, receipt ScheduleRun
	res := overtakenWatch{whole: p.whole, own: p.items, after: overtakenIdle,
		wrap: func(h *transientTestHost) Host { host = newContinuedHost(h); return host },
		later: func(start time.Time) []proto.Item {
			return overtakenSupervision(1+2*len(p.attempts), start, "Noted.")
		},
		settled: func(c *Component, run ScheduleRun, _ Task) {
			look := func() ScheduleRun {
				c.ReconcileRun(context.Background(), run.MachineID, run.SessionID)
				c.ReconcileMachineRuns(context.Background(), run.MachineID)
				c.sched.Mu.Lock()
				defer c.sched.Mu.Unlock()
				return c.sched.Runs[0]
			}
			again = look()
			c.sched.Mu.Lock()
			run.Phase, run.Status = assistantwire.ScheduleUnconfirmed, RunFailed
			c.sched.Runs[0] = run
			c.sched.Mu.Unlock()
			receipt = look()
		},
	}.follow(t)
	if res.run.Phase != want || again.Phase != want || receipt.Phase != want {
		rt.Fatalf("%+v: watch %s, checked again %s, receipt alone %s, want %s", p, res.run.Phase, again.Phase, receipt.Phase, want)
	}
	if res.sends != 0 {
		rt.Fatalf("%+v: sent again %d times", p, res.sends)
	}
	if _, _, kept, _ := host.snapshot(); want == assistantwire.ScheduleSucceeded && len(kept) != 1 ||
		want == assistantwire.ScheduleUnconfirmed && len(kept) != 0 {
		rt.Fatalf("%+v: %s, relayed %+v", p, want, kept)
	}
}

// An overtaken run is done only when its last attempt ended on a real reply. An error, known by its wording or only by
// the item's flag, is never a result, whatever tools ran and whatever an earlier attempt said.
func TestRapidOvertakenRunEndsAsItsLastReplySays(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		p := overtakenPlay{whole: rapid.Bool().Draw(rt, "whole seconds")}
		for range rapid.IntRange(1, 4).Draw(rt, "attempts") {
			p.attempts = append(p.attempts, overtakenAttempt{
				worked:  rapid.Bool().Draw(rt, "worked"),
				flagged: rapid.Bool().Draw(rt, "flagged"),
				reply:   rapid.SampledFrom([]string{overtakenAnswer, overtakenError, overtakenFlaggedError}).Draw(rt, "reply"),
			})
		}
		p.check(t, rt)
	})
}

// Minimized failing examples of the properties above. #51535 recorded the first run as done; asking for output anywhere
// in the run, not in its last reply, still did so for the second and third.
func TestOvertakenRunMinimizedExamples(t *testing.T) {
	flagged := overtakenAttempt{flagged: true, reply: overtakenAnswer}
	worked := overtakenAttempt{worked: true, flagged: true, reply: overtakenAnswer}
	for name, attempts := range map[string][]overtakenAttempt{
		"a flagged reply":                    {flagged},
		"a flagged reply after a tool call":  {worked},
		"a flagged reply after an attempt":   {{reply: overtakenAnswer}, flagged},
		"a reply after a flagged attempt":    {flagged, {reply: overtakenAnswer}},
		"a known error, flagged, after work": {{worked: true, flagged: true, reply: overtakenError}},
	} {
		t.Run(name, func(t *testing.T) { overtakenPlay{attempts: attempts}.check(t, t) })
	}
}

// Each of these fails when one rule of runTurns or continuedRun is dropped.
func TestRunTurnsMinimizedExamples(t *testing.T) {
	work, other, hub := turnWork(), laterInputs(), hubContinues()["source"]
	for _, tc := range []struct {
		name          string
		after         func(*continuedLog)
		earlier, last []string
		current       bool
	}{
		{"a queued message is no turn", func(l *continuedLog) { l.work(work["queued message"]...) }, nil, []string{"1@a#0", "2@a#0"}, true},
		{"a tool's image is no turn", func(l *continuedLog) { l.work(work["tool's image"]...) }, nil, []string{"1@a#0", "2@a#0"}, true},
		{"the owner's image is one", func(l *continuedLog) { l.input(other["owner's image"], false) }, nil, []string{"1@a#0"}, false},
		{"two Continues", func(l *continuedLog) {
			l.work(work["model error"]...)
			l.input(hub, true)
			l.work(work["model error"]...)
			l.input(hub, true)
		}, []string{"1@a#0", "2@a#0", "4@a#0"}, []string{"5@a#0"}, true},
		{"overtaken after a Continue", func(l *continuedLog) {
			l.input(hub, true)
			l.input(other["supervision"], false)
		}, []string{"1@a#0"}, []string{"2@a#0"}, false},
		{"a Continue of the later turn", func(l *continuedLog) {
			l.input(other["supervision"], false)
			l.input(hub, true)
		}, nil, []string{"1@a#0"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newContinuedLog(false)
			l.start(l.ownInput())
			tc.after(l)
			l.check(t)
			earlier, last, current := runTurns(l.items, l.run)
			if !slices.Equal(itemIDs(earlier), tc.earlier) || !slices.Equal(itemIDs(last), tc.last) || current != tc.current {
				t.Errorf("runTurns = %v, %v, current=%v, want %v, %v, current=%v",
					itemIDs(earlier), itemIDs(last), current, tc.earlier, tc.last, tc.current)
			}
			if got, want := continuedRun(l.items, l.run), tc.current && len(tc.earlier) > 0; got != want {
				t.Errorf("continuedRun = %v, want %v", got, want)
			}
		})
	}
}
