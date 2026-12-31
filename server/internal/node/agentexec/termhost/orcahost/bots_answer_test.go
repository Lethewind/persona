package orcahost

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// listLocal lists the chats it was told of, the ones Orca no longer has as closed, and keeps the bots' questions.
type listLocal struct {
	startLocal
	mu   sync.Mutex
	seen []string
	kept []orcawire.BotQuestion
	told int // how often the manager was to read the bots again
}

func personaOf(orca string) string { return "persona-of-" + orca }

func (l *listLocal) NoteChat(e orcawire.BookEntry, _ time.Time) orcawire.BookEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.seen, e.Orca) {
		l.seen = append(l.seen, e.Orca)
	}
	e.Persona = personaOf(e.Orca)
	return e
}

func (l *listLocal) AppendClosed(rows []*orcawire.SessionRow, open map[string]bool, taken map[string]string, closed map[string]bool, _ time.Time) []*orcawire.SessionRow {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, orca := range l.seen {
		if !open[orca] {
			taken[personaOf(orca)], closed[personaOf(orca)] = orca, true
		}
	}
	return rows
}

// forget drops the chats from the list, until they are seen open again.
func (l *listLocal) forget() {
	l.mu.Lock()
	l.seen = nil
	l.mu.Unlock()
}

func (l *listLocal) BotQuestions() []orcawire.BotQuestion {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.kept)
}

func (l *listLocal) KeepBotQuestions(kept []orcawire.BotQuestion) {
	l.mu.Lock()
	l.kept = kept
	l.mu.Unlock()
}

func (l *listLocal) BotsChanged(ofBots map[string]proto.BotRef) {
	if ofBots != nil {
		return // it has none as nobody's
	}
	l.mu.Lock()
	l.told++
	l.mu.Unlock()
}

func (*listLocal) Flush()                         {}
func (*listLocal) PublishChats(map[string]string) {}
func (*listLocal) PublishBotHomes(*BotHomes)      {}
func (*listLocal) Preview(text string) string     { return text }
func (*listLocal) LauncherModelLimit() int        { return 200 }

// itemHub is the other end of a bridge on the fake bots: it takes the bridge's cards and answers the n-th one (from 0)
// with answer.
type itemHub struct {
	t      *testing.T
	bots   *orcaisotest.Bots
	local  *listLocal
	answer func(n int, ix proto.Interaction) proto.Resolution
	mu     sync.Mutex
	cards  []proto.Interaction
	away   bool // the bridge found Orca stopped: it could not deliver an answer, or took a card down
}

// noticed: see away.
func (h *itemHub) noticed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.away
}

// frontEnd is the answer "Front end" to a card's first question.
func frontEnd(ix proto.Interaction) proto.Resolution {
	return proto.Resolution{Answers: map[string]string{ix.Questions[0].Question: "Front end"}}
}

// newItemHub is a hub with the fake bots of an Orca that takes no owner's comment from here, set up further by setup.
func newItemHub(t *testing.T, setup ...func(o *orcaisotest.Bots)) *itemHub {
	t.Helper()
	h := &itemHub{t: t, bots: orcaisotest.NewBots(t), local: &listLocal{},
		answer: func(_ int, ix proto.Interaction) proto.Resolution { return frontEnd(ix) }}
	for _, fn := range append([]func(o *orcaisotest.Bots){func(o *orcaisotest.Bots) { o.OwnerOnly = true }}, setup...) {
		h.bots.Set(fn)
	}
	return h
}

// run runs a new bridge until the returned function (or the test's end) stops it.
func (h *itemHub) run() (stop func()) {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	hubEnd, bridgeEnd := net.Pipe()
	peer := rpc.New("h", hubEnd)
	peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method != "interaction.create" {
			return map[string]any{}, nil
		}
		var p interactionParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		h.mu.Lock()
		n := len(h.cards)
		h.cards = append(h.cards, *p.Interaction)
		h.mu.Unlock()
		return h.answer(n, *p.Interaction), nil
	}
	away := func(is bool) {
		h.mu.Lock()
		h.away = h.away || is
		h.mu.Unlock()
	}
	peer.OnEvent = func(event string, _ json.RawMessage) { away(event == "interaction.cancel") }
	logf := func(format string, args ...any) {
		away(strings.Contains(fmt.Sprintf(format, args...), orcart.ErrNotRunning.Error()))
	}
	ended := make(chan struct{})
	go func() { _ = peer.Serve(ctx, hubEnd) }()
	go func() {
		defer close(ended)
		b := NewBridge(&orcart.Client{MetaPath: h.bots.Fake.MetaPath}, bridgeEnd, h.local, logf)
		_ = b.Run(ctx, "test", "instance", 20*time.Millisecond, 20*time.Millisecond, 30*time.Millisecond)
	}()
	stop = sync.OnceFunc(func() { cancel(); _ = hubEnd.Close(); <-ended })
	h.t.Cleanup(stop)
	return stop
}

func (h *itemHub) asked() []proto.Interaction {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.cards)
}

// eventually waits for ok.
func (h *itemHub) eventually(what string, ok func() bool) {
	h.t.Helper()
	tick, late := time.NewTicker(5*time.Millisecond), time.After(10*time.Second)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-late:
			h.t.Fatalf("timed out waiting for %s: %d cards, messages %+v", what, len(h.asked()), h.bots.Took())
		}
	}
}

// settled waits until the bridge has read the items three times more, so whatever it would do next it has done.
func (h *itemHub) settled() {
	h.t.Helper()
	reads := h.bots.Fake.Count("bots.items.list")
	h.eventually("three more reads of the items", func() bool { return h.bots.Fake.Count("bots.items.list") >= reads+3 })
}

// closedChat waits until the bridge lists the chat closed.
func (h *itemHub) closedChat(orca string) {
	h.t.Helper()
	h.eventually(orca+" closed", func() bool {
		open := false
		for _, tree := range h.trees() {
			for _, a := range tree.Agents {
				id, _ := orcart.SessionOf(a.PaneKey)
				open = open || id == orca
			}
		}
		return !open
	})
	h.settled()
}

func (h *itemHub) trees() []orcart.Worktree {
	trees, err := (&orcart.Client{MetaPath: h.bots.Fake.MetaPath}).AllWorktrees(context.Background())
	if err != nil {
		h.t.Fatal(err)
	}
	return trees
}

func (h *itemHub) delivered(n int) {
	h.t.Helper()
	h.eventually("the answer in a chat", func() bool { return len(h.bots.Took()) >= n })
	h.settled()
	if got := h.bots.Took(); len(got) != n {
		h.t.Fatalf("messages %+v, want %d", got, n)
	}
}

// The answer goes into the chat the item was raised in as the owner's message, once, with every decision answered, and
// the question is not asked again.
func TestOrcaItemAnswerGoesIntoTheChatThatAsked(t *testing.T) {
	const home, other = orcaisotest.BotHome, orcaisotest.BotNewHome
	for _, tc := range []struct {
		name, chat string
		answers    []string // to the card's questions, in order; two of them: the ask has two decisions
		want       string
	}{
		{"one picked", home, []string{"Front end"}, "Which first? → Front end"},
		{"several picked, in another open chat", other, []string{"Front end, Not now"}, "Which first? → Front end, Not now"},
		{"own words", home, []string{"The back end, after lunch."}, "Which first? → The back end, after lunch."},
		{"two decisions", home, []string{"Front end", "No"}, "Which first? → Front end\nShip it today? → No"},
		{"one of two decisions", home, []string{"", "No"}, "Ship it today? → No"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newItemHub(t, func(o *orcaisotest.Bots) { o.Raised, o.TwoAsks = tc.chat, len(tc.answers) == 2 })
			h.answer = func(_ int, ix proto.Interaction) proto.Resolution {
				answers := map[string]string{}
				for i, q := range ix.Questions {
					answers[q.Question] = tc.answers[i]
				}
				return proto.Resolution{Answers: answers}
			}
			h.run()
			h.delivered(1)
			if got := h.bots.Took()[0]; got.Chat != tc.chat || got.Text != "Item 1 “Find latency wins”:\n"+tc.want {
				t.Fatalf("message %+v, want %q in %s", got, tc.want, tc.chat)
			}
			if n := len(h.asked()); n != 1 {
				t.Fatalf("%d cards, want 1", n)
			}
			if bad := h.bots.Fake.Invalid(); len(bad) > 0 {
				t.Fatalf("Orca's schema refused %v", bad)
			}
		})
	}
}

// The chat that asked was closed while the card was up (a reset): the answer goes to the bot's open Home Chat.
func TestOrcaItemAnswerFollowsTheHomeChat(t *testing.T) {
	h, answer := newItemHub(t), make(chan struct{})
	h.answer = func(_ int, ix proto.Interaction) proto.Resolution { <-answer; return frontEnd(ix) }
	h.run()
	h.eventually("the card", func() bool { return len(h.asked()) == 1 })
	h.bots.Set(func(o *orcaisotest.Bots) { o.Home, o.Closed = orcaisotest.BotNewHome, true })
	h.closedChat(orcaisotest.BotHome)
	close(answer)
	h.delivered(1)
	if got := h.bots.Took()[0].Chat; got != orcaisotest.BotNewHome {
		t.Fatalf("sent to %s, want the open Home Chat", got)
	}
}

// An Orca that refused one comment is not tried again while it runs; one started again is, and gets the comment.
func TestOrcaItemCommentIsTriedOncePerRuntime(t *testing.T) {
	h := newItemHub(t)
	h.run()
	h.delivered(1)
	h.bots.Set(func(o *orcaisotest.Bots) { o.Question = "e5" }) // the bot asks something else
	h.delivered(2)
	if n := h.bots.Fake.Count("bots.items.owner.comment"); n != 1 {
		t.Fatalf("%d comments tried on one runtime, want 1", n)
	}
	if err := h.bots.Fake.Restart("test-token-2"); err != nil {
		t.Fatal(err)
	}
	h.settled()
	h.bots.Set(func(o *orcaisotest.Bots) { o.Question, o.OwnerOnly = "e6", false })
	h.eventually("the comment", func() bool { return h.bots.Fake.Count("bots.items.owner.comment") == 2 })
	h.delivered(2) // the last answer was a comment, not a message
}

// The bridge starts again before the bot dealt with the answer. The next one knows that the bot has it: the chat gets it
// once, and nobody is asked again. Without what was kept it asks under the same card id, and the same answer lands once.
func TestOrcaItemAnswerIsSentOnceAcrossARestart(t *testing.T) {
	h := newItemHub(t)
	stop := h.run()
	h.delivered(1)
	stop()
	stop = h.run()
	h.delivered(1)
	if n := len(h.asked()); n != 1 {
		t.Fatalf("%d cards, want 1", n)
	}
	stop()
	h.local.KeepBotQuestions(nil)
	h.run()
	h.eventually("the card asked again", func() bool { return len(h.asked()) == 2 })
	h.delivered(1)
	if cards := h.asked(); cards[0].ID != cards[1].ID {
		t.Fatalf("card ids %q, %q, want the same", cards[0].ID, cards[1].ID)
	}
}

// Orca took the message but its reply got lost: the same operation is sent again, and nobody is asked again.
func TestOrcaItemAnswerWithALostReplyIsSentOnce(t *testing.T) {
	h := newItemHub(t, func(o *orcaisotest.Bots) { o.LostSends = 1 })
	h.run()
	h.delivered(1)
	if n := len(h.asked()); n != 1 {
		t.Fatalf("%d cards, want 1", n)
	}
}

// An answer that cannot be delivered is never dropped: the question comes back as a card of its own that says why, and
// the answer to that one is delivered.
func TestOrcaItemAnswerNotDeliveredComesBackSayingWhy(t *testing.T) {
	const unknown = "agent_session_operation_unknown"
	for _, tc := range []struct {
		name string
		// meanwhile happens while the first card is up, mended while the second one is.
		meanwhile, mended func(h *itemHub)
		why               string
	}{
		{"refused", func(h *itemHub) {
			h.bots.Set(func(o *orcaisotest.Bots) { o.SendCodes = []string{"agent_session_conflict"} })
		}, nil, "Orca turned it down: Orca's words for agent_session_conflict"},
		{"outcome unknown", func(h *itemHub) {
			h.bots.Set(func(o *orcaisotest.Bots) { o.SendCodes = []string{unknown, unknown, unknown} })
		}, nil, "It’s not clear whether the bot got your last answer."},
		{"no open chat", func(h *itemHub) {
			h.bots.Set(func(o *orcaisotest.Bots) { o.Closed, o.NoHome = true, true })
			h.closedChat(orcaisotest.BotHome)
		}, func(h *itemHub) {
			h.bots.Set(func(o *orcaisotest.Bots) { o.Home, o.NoHome = orcaisotest.BotNewHome, false })
		}, "couldn’t find an open chat of the bot"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, first, second := newItemHub(t), make(chan struct{}), make(chan struct{})
			h.answer = func(n int, ix proto.Interaction) proto.Resolution {
				<-[]chan struct{}{first, second}[min(n, 1)]
				return frontEnd(ix)
			}
			h.run()
			h.eventually("the card", func() bool { return len(h.asked()) == 1 })
			tc.meanwhile(h)
			close(first)
			h.eventually("the card back", func() bool { return len(h.asked()) == 2 })
			cards := h.asked()
			if q := cards[1].Questions[0].Question; !strings.Contains(q, tc.why) || !strings.Contains(q, "**Find latency wins**") || cards[1].ID == cards[0].ID {
				t.Fatalf("the card back (%s, after %s) asks %q, want why: %q", cards[1].ID, cards[0].ID, q, tc.why)
			}
			if got := h.bots.Took(); len(got) != 0 {
				t.Fatalf("messages %+v before the second answer", got)
			}
			if tc.mended != nil {
				tc.mended(h)
			}
			close(second)
			h.delivered(1)
			if n := len(h.asked()); n != 2 {
				t.Fatalf("%d cards, want 2", n)
			}
		})
	}
}

// The message names the item and the question it answers, in the item's language, and carries the answer as given.
func TestOrcaItemWords(t *testing.T) {
	item := func(title, text string, questions ...string) proto.OrcaBotItem {
		q := &proto.OrcaItemQuestion{EventID: "e4", Text: text}
		for _, line := range questions {
			q.Decisions = append(q.Decisions, proto.OrcaItemDecision{Question: line})
		}
		return proto.OrcaBotItem{ItemID: "item-1", Number: 12, Title: title, Question: q}
	}
	latency := "Find latency wins"
	for _, tc := range []struct {
		name, answer, want string
		it                 proto.OrcaBotItem
	}{
		{"one decision, several labels", "Front end, Not now", "Item 12 “Find latency wins”:\nWhich first? → Front end, Not now",
			item(latency, "Context.\n\nWhich first?", "**Which first?**\nMore words.")},
		{"several decisions", "Which first? → Front end\nShip it today? → No", "Item 12 “Find latency wins”:\nWhich first? → Front end\nShip it today? → No",
			item(latency, "1. Which first?\n\n2. Ship it today?", "Which first?", "Ship it today?")},
		{"words for several decisions", "Ask me tomorrow", "Item 12 “Find latency wins”:\nAsk me tomorrow",
			item(latency, "1. Which first?\n\n2. Ship it today?", "Which first?", "Ship it today?")},
		{"no decisions", "The staging one.", "Item 12 “Find latency wins”:\nWhich database should I use? → The staging one.",
			item(latency, "## Which database should I use?\n\nI found two.")},
		{"Chinese", "前端", "事项 12「找出可以优化的延迟」：\n先做哪一个？ → 前端", item("找出可以优化的延迟", "先做哪一个？", "先做哪一个？")},
		{"Japanese", "フロントエンド", "項目 12「遅延を減らせる箇所を探す」：\nどれから始めますか？ → フロントエンド",
			item("遅延を減らせる箇所を探す", "どれから始めますか？", "どれから始めますか？")},
	} {
		if got := orcaItemWords(orcaItemLang(tc.it, tc.answer), tc.it, tc.answer); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	long := orcaItemWords(i18n.En, item(latency, strings.Repeat("word ", 400)), "Yes")
	if len(long) > orcaItemQuestionMax+100 || !strings.HasSuffix(long, " → Yes") {
		t.Errorf("a paragraph for a question makes %d bytes: %q", len(long), long)
	}
}

// answerBridge is a bridge on the fake bots with nothing listed, and one question waiting for its answer to go out.
func answerBridge(t *testing.T, o *orcaisotest.Bots) (*Bridge, *orcaItemAsk, proto.OrcaBotItem) {
	t.Helper()
	b := NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, nil, startLocal{}, t.Logf)
	a := &orcaItemAsk{bot: orcaisotest.BotID}
	b.bots.asks = map[string]*orcaItemAsk{"q": a}
	return b, a, proto.OrcaBotItem{ItemID: orcaisotest.BotItemUID, Number: 1, Title: "Find latency wins",
		Question: &proto.OrcaItemQuestion{EventID: "e4", Text: orcaisotest.BotQuestion}}
}

// A refusal can arrive after a read retired the question. Its answer must not start a new send into the chat.
func TestOrcaItemAnswerStopsWhenTheQuestionChanges(t *testing.T) {
	o := orcaisotest.NewBots(t)
	o.Set(func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	b, a, it := answerBridge(t, o)
	ready, release := o.Fake.Hold(itemCommentMethod)
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.answerItem(t.Context(), "q", a, it, "orcaitem_1", "Yes")
	}()
	select {
	case <-ready:
		b.settleItemCards(nil, map[string]bool{orcaisotest.BotID: true})
	case <-done:
		release()
		t.Fatal("answer ended before the comment reached Orca")
	}
	release()
	<-done
	if sent := o.Fake.Count(itemMessageMethod); sent != 0 || len(b.bots.asks) != 0 {
		t.Fatalf("retired question: %d chat sends, asks %v", sent, b.bots.asks)
	}
}

type pausedItemStore struct {
	listLocal
	resume chan struct{}
}

func (l *pausedItemStore) KeepBotQuestions(kept []orcawire.BotQuestion) {
	<-l.resume
	l.listLocal.KeepBotQuestions(kept)
}

// A retry saving the pending answer must finish before Run returns and a new bridge takes over the store.
func TestOrcaItemAnswerSendIsAwaited(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local := &pausedItemStore{resume: make(chan struct{})}
		b := NewBridge(&orcart.Client{MetaPath: t.TempDir() + "/absent"}, nil, local, t.Logf)
		answer := &orcawire.BotAnswer{Chat: orcaisotest.BotHome, Words: "Yes", Card: "orcaitem_1"}
		b.bots.asks = map[string]*orcaItemAsk{"q": {retryAt: b.now(), answer: answer}}
		ctx, cancel := context.WithCancel(t.Context())
		b.offerItem(ctx, "q", itemPlace{session: "p", bot: proto.BotRef{ID: orcaisotest.BotID}}, proto.OrcaBotItem{})
		synctest.Wait()
		cancel()
		stopped := make(chan struct{})
		go func() {
			b.bots.wg.Wait()
			close(stopped)
		}()
		synctest.Wait()
		select {
		case <-stopped:
			t.Error("bridge stopped while the old answer could still overwrite the next bridge's questions")
		default:
		}
		close(local.resume)
		<-stopped
		if kept := local.BotQuestions(); len(kept) != 1 || kept[0].Answer == nil || kept[0].Answer.Card != answer.Card {
			t.Fatalf("pending answer at shutdown: %+v", kept)
		}
	})
}

// Orca stops as the owner answers: once it runs again and the item still waits, the question is back as a new card (the
// hub refuses an id it has ended), and the answer to that one is delivered.
func TestOrcaItemAnswerWhileOrcaIsStoppedComesBack(t *testing.T) {
	h := newItemHub(t)
	h.answer = func(n int, ix proto.Interaction) proto.Resolution {
		if n == 0 {
			h.bots.Fake.Stop()
		}
		return frontEnd(ix)
	}
	h.run()
	h.eventually("the bridge to notice", h.noticed)
	if got := h.bots.Took(); len(got) != 0 {
		t.Fatalf("messages %+v from a stopped Orca", got)
	}
	if err := h.bots.Fake.Start(); err != nil {
		t.Fatal(err)
	}
	h.delivered(1)
	if cards := h.asked(); len(cards) != 2 || cards[1].ID == cards[0].ID {
		t.Fatalf("cards %+v, want a second one under its own id", cards)
	}
}

// An answer is one operation however late it is sent again: its id comes from the card's alone, with no time of the
// sending in it. Another card's answer is another message, in the same words too.
func TestOrcaItemMessageIsOneOperationPerCard(t *testing.T) {
	o := orcaisotest.NewBots(t)
	m := orcawire.BotAnswer{Chat: orcaisotest.BotHome, Words: "Item 1 “Find latency wins”:\nYes"}
	for _, card := range []string{"orcaitem_1", "orcaitem_1", "orcaitem_2"} {
		b, _, _ := answerBridge(t, o) // a bridge just started: it remembers nothing of the message before
		m.Card = card
		if err := b.postItemMessage(t.Context(), m); err != nil {
			t.Fatalf("card %s: %v", card, err)
		}
	}
	var ids []string
	for _, got := range o.Took() {
		ids = append(ids, got.OperationID)
	}
	if want := []string{orcart.OperationID(time.UnixMilli(0), "orcaitem_1"), orcart.OperationID(time.UnixMilli(0), "orcaitem_2")}; !slices.Equal(ids, want) {
		t.Fatalf("operations %q, want one a card: %q", ids, want)
	}
}

// What the owner is told when the answer did not arrive, and what is kept of it.
func TestOrcaItemAnswerNotDelivered(t *testing.T) {
	o := orcaisotest.NewBots(t)
	o.Set(func(o *orcaisotest.Bots) { o.OwnerOnly = true })
	b, a, it := answerBridge(t, o)
	b.answerItem(t.Context(), "q", a, it, "orcaitem_1", "Yes") // teaches the bridge that this Orca takes no comment
	if !a.done || a.failed != "" || len(o.Took()) != 1 {
		t.Fatalf("delivered: %+v, messages %+v", a, o.Took())
	}

	// The same card's answer in other words, as an earlier life of the bridge would have sent it: Orca knows the
	// operation, so nothing is sent and the owner is told it is not clear.
	b.bots.asks["q"], a = &orcaItemAsk{bot: orcaisotest.BotID}, nil
	a = b.bots.asks["q"]
	b.answerItem(t.Context(), "q", a, it, "orcaitem_1", "No")
	if a.done || a.attempt != 1 || !strings.HasPrefix(a.failed, "It’s not clear whether the bot got your last answer.") || len(o.Took()) != 1 {
		t.Fatalf("a taken operation: %+v, messages %+v", a, o.Took())
	}

	o.Fake.Stop()
	b.bots.asks["q"] = &orcaItemAsk{bot: orcaisotest.BotID}
	a = b.bots.asks["q"]
	b.answerItem(t.Context(), "q", a, it, "orcaitem_3", "Yes")
	if a.done || a.attempt != 1 || a.failed != "The bot didn’t get your last answer, because Orca wasn’t running on that computer." {
		t.Fatalf("Orca stopped: %+v", a)
	}
	b.settleItemCards(nil, nil) // the bots cannot be read: what is known of the question stays for when they can
	if b.bots.asks["q"] != a {
		t.Fatal("the undelivered answer's question was forgotten while Orca is stopped")
	}
	b.settleItemCards(map[string]bool{}, map[string]bool{orcaisotest.BotID: true}) // back, and no longer waiting
	if len(b.bots.asks) != 0 {
		t.Fatalf("asks %v, want none", b.bots.asks)
	}
}
