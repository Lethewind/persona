package channelpace_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

type askNextGateChat struct {
	*pressChat
	armPause  atomic.Bool
	entered   chan struct{}
	release   chan struct{}
	enterOnce sync.Once
}

func (c *askNextGateChat) BotLang(ctx context.Context) i18n.Lang {
	if c.armPause.CompareAndSwap(true, false) {
		c.enterOnce.Do(func() { close(c.entered) })
		<-c.release
	}
	return c.pressChat.BotLang(ctx)
}

func (c *askNextGateChat) SaveStateLocked(ctx context.Context) error {
	// Press calls SaveStateLocked right before unlocking and spawning askNext.
	if len(c.asks) > 0 && c.asks[0].Step == 1 {
		c.armPause.Store(true)
	}
	return c.pressChat.SaveStateLocked(ctx)
}

func TestAskNextSkipsAfterConcurrentCompletion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		base := newPressChat(choices("ix_1", "First?", "Second?"))
		chat := &askNextGateChat{
			pressChat: base,
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
		}
		chat.ask(t)
		res := channelpace.Press(ctx, chat, assistantwire.ChannelPress{
			Channel: buttonChat, MessageID: "m1", Token: chat.cards[0].ask.Token, Button: "o0", Action: "act",
		})
		want(t, "first step press", string(res.Status), "answered")
		<-chat.entered

		// Complete the final question before the step-1 askNext goroutine runs.
		taken, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0),
			channel.Message{Text: "2"}, "2", "act", func(string) {}, nil)
		if !taken || err != nil {
			t.Fatalf("final answer failed: taken=%v err=%v", taken, err)
		}
		close(chat.release)
		synctest.Wait()

		want(t, "resolved answers", chat.given[0].Answers, map[string]string{"First?": "Red", "Second?": "Blue"})
		want(t, "cards sent", len(chat.cards), 1)
		want(t, "card edits", len(chat.edits), 1)
	})
}

func TestAskNextDoesNotDoubleEditOrSendAfterEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		base := newPressChat(choices("ix_1", "First?", "Second?"))
		chat := &askNextGateChat{
			pressChat: base,
			entered:   make(chan struct{}),
			release:   make(chan struct{}),
		}
		chat.ask(t)
		ix := chat.up[0]
		res := channelpace.Press(ctx, chat, assistantwire.ChannelPress{
			Channel: buttonChat, MessageID: "m1", Token: chat.cards[0].ask.Token, Button: "o0", Action: "act",
		})
		want(t, "first step press", string(res.Status), "answered")
		<-chat.entered

		// Interaction ends before askNext runs.
		chat.up = nil
		channelpace.InteractionEnded(ctx, chat, ix, "Ended on phone", false)
		close(chat.release)
		synctest.Wait()

		want(t, "cards sent", len(chat.cards), 1)
		want(t, "card edits", len(chat.edits), 1)
		if !strings.HasPrefix(chat.edits[0], "m1: Your answer: Red") {
			t.Fatalf("unexpected edit: %q", chat.edits[0])
		}
	})
}

func TestRunSnapshotsDetachesMutableFields(t *testing.T) {
	r := &channel.Run{
		ID:            "r1",
		Channel:       "chat",
		MsgIDs:        []string{"m1"},
		Folded:        []channel.Folded{{ReplyTo: "f1", Ext: map[string]string{"fk": "fv1"}}},
		Ext:           map[string]string{"chat": "c1", "card": "om_1"},
		RelatedIDs:    []string{"rel1"},
		RelatedProbes: []string{"p1"},
	}
	snaps := channelpace.RunSnapshots([]*channel.Run{r}, "chat")
	if len(snaps) != 1 {
		t.Fatalf("len(snaps) = %d, want 1", len(snaps))
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		<-start
		for range 200 {
			r.Ext["card"] = "mutated"
			r.Ext["extra"] = "added"
			r.MsgIDs[0] = "mutated"
			r.Folded[0].ReplyTo = "mutated"
			r.Folded[0].Ext["fk"] = "mutated"
			r.RelatedIDs[0] = "mutated"
			r.RelatedProbes[0] = "mutated"
		}
	})
	wg.Go(func() {
		<-start
		for range 200 {
			if snaps[0].Ext["card"] != "om_1" || snaps[0].Ext["extra"] != "" ||
				snaps[0].MsgIDs[0] != "m1" || snaps[0].Folded[0].ReplyTo != "f1" || snaps[0].Folded[0].Ext["fk"] != "fv1" ||
				snaps[0].RelatedIDs[0] != "rel1" || snaps[0].RelatedProbes[0] != "p1" {
				t.Errorf("snapshot mutated through shared references: %+v", snaps[0])
				return
			}
		}
	})
	close(start)
	wg.Wait()
}

type occurrenceRaceChat struct {
	*askChat
	onResolve func(expected *time.Time) (assistantwire.InteractionResolveReceipt, error)
}

func (c *occurrenceRaceChat) ResolveAt(_ context.Context, _, _ string, _ proto.Resolution, _ string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	return c.onResolve(expected)
}

func TestAnswerAskSnapshotsOccurrenceUnderLock(t *testing.T) {
	ctx := t.Context()
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	dialog := &screen.Dialog{Rev: "rev", Question: "Pick", Options: []screen.Option{{Key: "1", Label: "A"}, {Key: "2", Label: "B"}}}
	ix1 := proto.Interaction{ID: "scr_1", MachineID: "m", SessionID: "s", Kind: proto.IxScreen, Dialog: dialog, CreatedAt: t1}
	base := &askChat{now: t1, pending: map[string]time.Time{ix1.ID: t1}, away: map[string]bool{}}
	channelpace.AskInChannel(ctx, base, "chat", ix1)

	var seenExpected time.Time
	chat := &occurrenceRaceChat{
		askChat: base,
		onResolve: func(expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
			ix2 := ix1
			ix2.CreatedAt = t2
			var wg sync.WaitGroup
			wg.Go(func() {
				channelpace.InteractionAway(ctx, base, ix1)
				channelpace.InteractionBack(ctx, base, ix2)
			})
			wg.Wait()
			if expected != nil {
				seenExpected = *expected
			}
			return assistantwire.InteractionResolveReceipt{Status: "resolved"}, nil
		},
	}

	handled, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding("chat", "", 0, 0, 0),
		channel.Message{Text: "1"}, "1", "act", func(string) {}, nil)
	if !handled || err != nil {
		t.Fatalf("AnswerAsk: handled=%v err=%v", handled, err)
	}
	if !seenExpected.Equal(t1) {
		t.Fatalf("ResolveAt expected = %v, want %v", seenExpected, t1)
	}
	if len(base.asks) != 1 || !base.asks[0].CreatedAt.Equal(t2) {
		t.Fatalf("newer occurrence was removed or corrupted: %+v", base.asks)
	}
}

func TestAnswerAskFailedResolveSkipsRewindAfterRemovalAndNegativeStep(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	ix := choices("ix_q", "First?", "Second?")
	ix.CreatedAt = t0
	base := &askChat{now: t0, pending: map[string]time.Time{ix.ID: t0}, away: map[string]bool{}}
	channelpace.AskInChannel(ctx, base, "chat", ix)
	// Answer the first question.
	if handled, err := channelpace.AnswerAsk(ctx, base, channelpace.NewBinding("chat", "", 0, 0, 0),
		channel.Message{Text: "1"}, "1", "act", func(string) {}, nil); !handled || err != nil {
		t.Fatalf("first answer failed: handled=%v err=%v", handled, err)
	}
	askPtr := base.asks[0]

	chat := &occurrenceRaceChat{
		askChat: base,
		onResolve: func(*time.Time) (assistantwire.InteractionResolveReceipt, error) {
			// Interaction ends elsewhere while this resolve is in flight and fails.
			delete(base.pending, ix.ID)
			channelpace.InteractionEnded(ctx, base, ix, "Ended", false)
			return assistantwire.InteractionResolveReceipt{}, errors.New("network timeout")
		},
	}

	if _, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding("chat", "", 0, 0, 0),
		channel.Message{Text: "2"}, "2", "act", func(string) {}, nil); err == nil {
		t.Fatal("expected resolve error")
	}
	if askPtr.Step != 2 || askPtr.Answers["Second?"] != "Blue" {
		t.Fatalf("removed ask was rewound after InteractionEnded: step=%d answers=%+v", askPtr.Step, askPtr.Answers)
	}

	// Negative corrupted step must never panic on RewindLastAnswer or AnswerAsk.
	corrupt := &channel.Ask{Kind: proto.IxQuestion, Questions: ix.Questions, Step: -1}
	channelpace.RewindLastAnswer(corrupt)
	if corrupt.Step != -1 {
		t.Fatalf("negative step modified: %d", corrupt.Step)
	}
	negChat := &askChat{now: t0, pending: map[string]time.Time{ix.ID: t0}, away: map[string]bool{}}
	channelpace.AskInChannel(ctx, negChat, "chat", ix)
	negChat.asks[0].Step = -1
	if handled, err := channelpace.AnswerAsk(ctx, negChat, channelpace.NewBinding("chat", "", 0, 0, 0),
		channel.Message{Text: "1"}, "1", "act", func(string) {}, nil); !handled || err != nil {
		t.Fatalf("negative step AnswerAsk failed: handled=%v err=%v", handled, err)
	}
	if negChat.asks[0].Step != 1 || negChat.asks[0].Answers["First?"] != "Red" {
		t.Fatalf("negative step did not heal to first question: step=%d answers=%+v", negChat.asks[0].Step, negChat.asks[0].Answers)
	}
}

func TestAnswerAskPreservesCardAskedAfterPendingSnapshot(t *testing.T) {
	ctx := t.Context()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	ixA := proto.Interaction{ID: "ix_a", Kind: proto.IxPermission, ToolName: "Read", Summary: "read file", CreatedAt: t0}
	ixB := proto.Interaction{ID: "ix_b", Kind: proto.IxPermission, ToolName: "Bash", Summary: "rm -rf /tmp/x", CreatedAt: t0.Add(time.Second)}

	chat := &askChat{now: t0, pending: map[string]time.Time{ixA.ID: t0}, away: map[string]bool{}}
	channelpace.AskInChannel(ctx, chat, "chat", ixA)

	// After PendingIDs takes its snapshot containing only ixA, ixB arrives and is posted.
	chat.looked = func() {
		chat.now = ixB.CreatedAt
		chat.pending[ixB.ID] = ixB.CreatedAt
		channelpace.AskInChannel(ctx, chat, "chat", ixB)
	}

	var heard []string
	handled, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding("chat", "", 0, 0, 0),
		channel.Message{Text: "allow"}, "allow", "act", func(s string) { heard = append(heard, s) }, nil)
	if !handled || err != nil {
		t.Fatalf("AnswerAsk: handled=%v err=%v", handled, err)
	}
	if !slices.Equal(chat.answered, []string{"ix_a allow"}) {
		t.Fatalf("answered = %v, want [ix_a allow] (heard=%q)", chat.answered, heard)
	}
	if len(chat.asks) != 1 || chat.asks[0].ID != ixB.ID {
		t.Fatalf("live card ix_b was dropped: asks=%+v", chat.asks)
	}

	// Same-ID newer occurrence replacing a stale pending entry after PendingIDs must also survive.
	t1 := t0.Add(time.Minute)
	t2 := t1.Add(time.Second)
	ixOld := proto.Interaction{ID: "ix_same", Kind: proto.IxPermission, ToolName: "Read", Summary: "old", CreatedAt: t1}
	ixNew := proto.Interaction{ID: "ix_same", Kind: proto.IxPermission, ToolName: "Bash", Summary: "new", CreatedAt: t2}
	chat2 := &askChat{now: t1, pending: map[string]time.Time{ixOld.ID: t1}, away: map[string]bool{}}
	channelpace.AskInChannel(ctx, chat2, "chat", ixOld)
	chat2.looked = func() {
		chat2.now = t2
		chat2.pending[ixNew.ID] = t2
		channelpace.InteractionEnded(ctx, chat2, ixOld, "", false)
		channelpace.AskInChannel(ctx, chat2, "chat", ixNew)
	}
	if _, err := channelpace.AnswerAsk(ctx, chat2, channelpace.NewBinding("chat", "", 0, 0, 0),
		channel.Message{Text: "allow"}, "allow", "act", func(string) {}, nil); err != nil {
		t.Fatalf("AnswerAsk same-ID replacement: %v", err)
	}
	if len(chat2.answered) != 0 {
		t.Fatalf("earlier reply answered newer replacement occurrence: %v", chat2.answered)
	}
	if len(chat2.asks) != 1 || !chat2.asks[0].CreatedAt.Equal(t2) {
		t.Fatalf("newer replacement occurrence dropped: %+v", chat2.asks)
	}
}

type unlockHookChat struct {
	*pressChat
	onUnlock func()
}

func (c *unlockHookChat) Unlock() {
	c.pressChat.Unlock()
	if f := c.onUnlock; f != nil {
		c.onUnlock = nil
		f()
	}
}

func TestInteractionBackAtomicallyReasksOnceAndRejectsStale(t *testing.T) {
	ctx := t.Context()
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Hour)
	dialog := &screen.Dialog{Rev: "rev", Question: "Go on?", Options: []screen.Option{{Key: "k1", Label: "Yes"}, {Key: "k2", Label: "No"}}}
	ix := proto.Interaction{ID: "scr_1", Kind: proto.IxScreen, Dialog: dialog, CreatedAt: t1}

	// Part A: concurrent InteractionEnded must not cause InteractionBack to double-edit the taken-down card.
	base := newPressChat(ix)
	base.ask(t)
	ix = base.up[0]
	base.up, base.away = nil, map[string]bool{ix.ID: true}
	channelpace.InteractionAway(ctx, base, ix)
	ixBack := ix
	ixBack.CreatedAt = t2
	base.up, base.away = []proto.Interaction{ixBack}, nil

	hooked := &unlockHookChat{pressChat: base}
	hooked.onUnlock = func() {
		channelpace.InteractionEnded(ctx, base, ix, "Ended meanwhile", false)
	}
	channelpace.InteractionBack(ctx, hooked, ixBack)
	if len(base.edits) != 1 {
		t.Fatalf("edits = %d (%q), want exactly 1", len(base.edits), base.edits)
	}

	// Part B: stale InteractionBack with older CreatedAt must not downgrade a newer away text ask.
	textChat := &askChat{now: t2, pending: map[string]time.Time{ix.ID: t2}, away: map[string]bool{}}
	ixNew := ix
	ixNew.CreatedAt = t2
	channelpace.AskInChannel(ctx, textChat, "chat", ixNew)
	delete(textChat.pending, ix.ID)
	textChat.away[ix.ID] = true
	channelpace.InteractionAway(ctx, textChat, ixNew)

	ixOld := ix
	ixOld.CreatedAt = t1
	channelpace.InteractionBack(ctx, textChat, ixOld)
	if len(textChat.asks) != 1 || textChat.asks[0].AwayAt.IsZero() || !textChat.asks[0].CreatedAt.Equal(t2) {
		t.Fatalf("stale InteractionBack corrupted ask: %+v", textChat.asks[0])
	}
}

func TestEndedOccurrenceNotReannouncedByReplayOrCatchUp(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t1.Add(time.Minute)
	ix1 := proto.Interaction{ID: "ix_end", Kind: proto.IxPermission, CreatedAt: t1}
	ix2 := proto.Interaction{ID: "ix_end", Kind: proto.IxPermission, CreatedAt: t2}

	var l channelpace.Ledger
	l.CatchUp(nil, nil) // establish connected baseline
	l.ApplyEnded(ix2, t2.Add(time.Second))

	// Replayed announcement for the exact already-ended occurrence must be rejected.
	if l.AcceptAnnouncement(ix2) {
		t.Fatal("AcceptAnnouncement re-announced an already-ended occurrence")
	}
	if l.Announced(ix2.ID) {
		t.Fatal("replayed ended occurrence polluted announced map")
	}

	// Stale catch-up containing the already-ended occurrence (or an older one) must not
	// re-announce it or fabricate a pending entry that blocks closing stale asks.
	survivingAsk := channel.NewAsk("ch", ix2, t2)
	for _, snap := range []proto.Interaction{ix2, ix1} {
		res := l.CatchUp([]proto.Interaction{snap}, []*channel.Ask{survivingAsk})
		if len(res.Missed()) != 0 {
			t.Fatalf("catch-up for %v re-announced ended card: %+v", snap.CreatedAt, res.Missed())
		}
		if _, ok := res.Pending()[ix2.ID]; ok {
			t.Fatalf("catch-up for %v fabricated pending entry for ended card", snap.CreatedAt)
		}
		if len(res.Gone()) != 1 || res.Gone()[0] != survivingAsk {
			t.Fatalf("catch-up for %v failed to close surviving ask: %+v", snap.CreatedAt, res.Gone())
		}
	}

	// Zero-timestamp ReopenScreenEnd must not wipe a newer timestamped ended marker.
	l.ReopenScreenEnd(proto.Interaction{ID: ix2.ID})
	if !l.Ended(ix2.ID) || !l.EndedAt(ix2.ID).Equal(t2) {
		t.Fatalf("zero-timestamp ReopenScreenEnd cleared timestamped ended marker: ended=%v at=%v", l.Ended(ix2.ID), l.EndedAt(ix2.ID))
	}
}

type unavailablePluginReceiveBook struct {
	channelpace.ReceiveBook
	interrupts int
}

func (*unavailablePluginReceiveBook) ThreadBindingCurrent(channelpace.Binding) bool { return true }
func (*unavailablePluginReceiveBook) BotLang(context.Context) i18n.Lang             { return i18n.En }
func (*unavailablePluginReceiveBook) PluginView(context.Context, string) (channel.View, bool, error) {
	return channel.View{}, false, nil
}
func (*unavailablePluginReceiveBook) PrefTarget(context.Context, string) (channel.Target, bool) {
	return channel.Target{}, false
}
func (*unavailablePluginReceiveBook) MainTarget(context.Context) (channelpace.Target, error) {
	return channelpace.NewTarget("mac", "Mac", "Main", proto.Session{MachineID: "mac", SessionID: "main"}, true, false), nil
}
func (*unavailablePluginReceiveBook) Waiting(string) channel.Waiting { return channel.Waiting{} }
func (b *unavailablePluginReceiveBook) InterruptSession(context.Context, string, string) error {
	b.interrupts++
	return nil
}
func (*unavailablePluginReceiveBook) StopMatchingRun(context.Context, channelpace.Binding, string, string) error {
	return nil
}
func (*unavailablePluginReceiveBook) ChannelsChanged()                     {}
func (*unavailablePluginReceiveBook) Typing(context.Context, string, bool) {}

// oneComputer is a core with a computer to start agents on. Starting one panics.
type oneComputer struct{ botcard.CommandData }

func (oneComputer) Devices(context.Context) []assistantwire.Device {
	return []assistantwire.Device{{ID: "mac", Name: "Mac", Online: true}}
}
func (oneComputer) MainChat(context.Context) (string, string) { return "", "" }
func (oneComputer) Device(context.Context, string) (assistantwire.Device, bool) {
	return assistantwire.Device{}, false
}

func TestReceiveCommandsRetryWhenPluginUnavailable(t *testing.T) {
	yes := true
	for _, cmd := range []string{"/stop", "/status", "/tasks", "/start fix the build"} {
		t.Run(cmd, func(t *testing.T) {
			book := &unavailablePluginReceiveBook{}
			var replied []string
			hooks := channelpace.NewReceiveHooks(true, nil, func(s string) { replied = append(replied, s) }, nil, nil, nil)
			m := channel.Message{ID: "m1", Owner: &yes, Text: cmd}
			_, handled, err := channelpace.Receive(t.Context(), book, oneComputer{}, channelpace.NewBinding("mention-ch", "", 1, 1, 0), m, "act", hooks)
			var retry *channelpace.Retry
			if !errors.As(err, &retry) {
				t.Fatalf("%s: err = %v (handled=%v replied=%q interrupts=%d), want *Retry", cmd, err, handled, replied, book.interrupts)
			}
			if handled || book.interrupts != 0 || len(replied) != 0 {
				t.Fatalf("%s: side effects occurred while plugin unavailable: handled=%v interrupts=%d replied=%q", cmd, handled, book.interrupts, replied)
			}
		})
	}
}

func TestWindowClockSkewAndEmptyReplyRef(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	t.Run("pushed_lately_missing_and_clock_skew", func(t *testing.T) {
		if channelpace.PushedLately(nil, [3]string{"ch", "m", "s"}, time.Time{}) {
			t.Fatal("PushedLately reported true for missing key at zero time")
		}
		var l channelpace.Ledger
		l.MarkPushed("ch", "m", "s", now)
		if l.PushedLately("ch", "m", "s", now.Add(-time.Minute)) {
			t.Fatal("PushedLately reported true across backward clock jump")
		}
	})

	t.Run("answered_within_nonpositive_and_clock_skew", func(t *testing.T) {
		var l channelpace.Ledger
		l.MarkAnswered("m", "s", now)
		if l.AnsweredWithin("m", "s", time.Minute, now.Add(-time.Minute)) {
			t.Fatal("AnsweredWithin reported true across backward clock jump")
		}
		if l.AnsweredWithin("m", "s", 0, now.Add(-time.Minute)) {
			t.Fatal("AnsweredWithin reported true for zero window across backward clock jump")
		}
		if l.AnsweredWithin("m", "s", -time.Second, now) {
			t.Fatal("AnsweredWithin reported true for negative window")
		}
	})

	t.Run("settling_resets_across_clock_skew", func(t *testing.T) {
		since := now
		jumped := now.Add(-5 * time.Minute)
		if !channelpace.Settling(true, jumped, &since) {
			t.Fatal("Settling should start a fresh settle window after backward clock jump")
		}
		if channelpace.Settling(true, jumped.Add(channel.AnswerSettle), &since) {
			t.Fatal("Settling stayed stuck after AnswerSettle elapsed post clock jump")
		}
	})

	t.Run("empty_reply_ref_does_not_poison_unrelated_runs", func(t *testing.T) {
		var l channelpace.Ledger
		l.NoteReplied("ch", "", now)
		if l.Replied(&channel.Run{Channel: "ch", ReplyTo: ""}) {
			t.Fatal("empty reply ref poisoned unrelated run with empty ReplyTo")
		}
		if l.Replied(&channel.Run{Channel: "ch", ReplyTo: "r1", Folded: []channel.Folded{{ReplyTo: ""}}}) {
			t.Fatal("empty reply ref poisoned run with empty folded ReplyTo")
		}
	})

	for _, tc := range []struct {
		name      string
		questions []string
		button    string
		wantAns   map[string]string
	}{
		{"single_question", []string{"A?"}, "o0", map[string]string{"A?": "Red"}},
		{"multi_question", []string{"A?", "B?"}, "q1_o1", map[string]string{"A?": "Red", "B?": "Blue"}},
	} {
		t.Run("post_crash_press/"+tc.name, func(t *testing.T) {
			c := newPressChat(choices("ix_1", tc.questions...))
			c.ask(t)
			c.asks[0].Answers = map[string]string{"A?": "Red"}
			if len(tc.questions) == 2 {
				c.asks[0].Answers["B?"] = "Red"
			}
			c.asks[0].Step = len(tc.questions) // crashed between SaveStateLocked and ResolveAt
			want(t, "press", c.press(t, 0, tc.button, false), "answered")
			want(t, "answers", c.given[0].Answers, tc.wantAns)
		})
	}
}
