package channelpace_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

// askChat is one text channel with the hub's queue behind it, and the real memory of what ended.
type askChat struct {
	sync.Mutex
	channelpace.Ledger
	now      time.Time
	asks     []*channel.Ask
	pending  map[string]time.Time // the cards up, by when they were made
	away     map[string]bool      // the cards put away
	sent     int
	answered []string
	// meanwhile happens while an answer is on its way.
	meanwhile func()
	looked    func()          // happens once the cards up have been read
	sending   func()          // happens while a question's text is on its way
	lost      func()          // happens after an answer got through, whose receipt is lost
	over      map[string]bool // the cards that ended, by id
	unkept    error           // how saving fails
	owned     bool            // its channel has an owner
	buttons   bool            // it draws buttons
	refuses   error           // how sending buttons fails
	cards     []sentCard      // the messages with buttons it was sent
	edits     []string        // how they were changed
	texts     []string        // what it was sent without buttons
}

func (c *askChat) AskInChannel(ctx context.Context, id string, ix proto.Interaction) {
	channelpace.AskInChannel(ctx, c, id, ix)
}
func (c *askChat) LoadState(context.Context)             {}
func (c *askChat) StateLoaded() bool                     { return true }
func (c *askChat) Asks() []*channel.Ask                  { return c.asks }
func (c *askChat) SetAsks(asks []*channel.Ask)           { c.asks = asks }
func (c *askChat) NoteEndedLocked(a *channel.Ask)        { c.NoteEnded(a, c.now) }
func (c *askChat) SaveStateLocked(context.Context) error { return c.unkept }
func (c *askChat) OwnerGeneration() int64 {
	if c.owned {
		return 1
	}
	return 0
}
func (c *askChat) BindingCurrent(channelpace.Binding) bool  { return true }
func (c *askChat) EndedAsks(id string) []*channel.Ask       { return c.Ledger.EndedAsks(id, c.now) }
func (c *askChat) Now() time.Time                           { return c.now }
func (c *askChat) PutAwayIDs() map[string]bool              { return maps.Clone(c.away) }
func (c *askChat) BotLang(context.Context) i18n.Lang        { return i18n.En }
func (c *askChat) Runs(string) []channel.Run                { return nil }
func (c *askChat) GenerationLocked(string) uint64           { return 1 }
func (c *askChat) EndedForLocked(ix proto.Interaction) bool { return c.over[ix.ID] }
func (c *askChat) PendingIDs(context.Context) map[string]time.Time {
	up := maps.Clone(c.pending)
	if c.looked != nil {
		c.looked()
		c.looked = nil
	}
	return up
}
func (c *askChat) Send(_ context.Context, _, _, text, _, _ string) error {
	c.sent++
	c.texts = append(c.texts, text)
	if during := c.sending; during != nil {
		c.sending = nil
		during()
	}
	return nil
}

// The chat as a channel with buttons, when buttons is set.
func (c *askChat) DrawsButtons(context.Context, string) bool  { return c.buttons }
func (c *askChat) CardRules(proto.Interaction) (bool, string) { return false, "extension.ui" }
func (c *askChat) EditCard(_, messageID, text string)         { c.edits = append(c.edits, messageID+": "+text) }
func (c *askChat) SendCard(_ context.Context, _, ref, text, _ string, ask *wire.ChannelAsk) (string, error) {
	c.sent++
	if during := c.sending; during != nil {
		c.sending = nil
		during()
	}
	if c.refuses != nil {
		return "", c.refuses
	}
	c.cards = append(c.cards, sentCard{ref, text, ask})
	return fmt.Sprintf("m%d", len(c.cards)), nil
}

type sentCard struct {
	ref, text string
	ask       *wire.ChannelAsk
}

func (c *askChat) ResolveAt(_ context.Context, _, id string, r proto.Resolution, _ string, expected *time.Time) (assistantwire.InteractionResolveReceipt, error) {
	if c.meanwhile != nil {
		c.meanwhile()
		c.meanwhile = nil
	}
	if at, up := c.pending[id]; !up || expected == nil || !at.Equal(*expected) {
		if c.away[id] {
			return assistantwire.InteractionResolveReceipt{Status: "cancelled", Reason: assistantwire.InteractionResolveReasonUnreadable}, nil
		}
		return assistantwire.InteractionResolveReceipt{Status: "pending"}, nil
	}
	delete(c.pending, id)
	if r.Allow != nil {
		r.Option = map[bool]string{true: "allow", false: "deny"}[*r.Allow]
	}
	c.answered = append(c.answered, id+" "+r.Option)
	if after := c.lost; after != nil {
		c.lost = nil
		after()
		return assistantwire.InteractionResolveReceipt{}, errors.New("timeout")
	}
	return assistantwire.InteractionResolveReceipt{OK: true}, nil
}

// A terminal's question sent to a chat as text, while its card is put away and after: nobody is told that it was
// handled, it is not sent twice, its answer reaches no other question, and it takes that answer once the card is back.
func TestTextAskWhileItsCardIsPutAway(t *testing.T) {
	const ordinary, elsewhere = "(an ordinary message)", "This was already handled elsewhere."
	unreadable, notOpen := i18n.T(i18n.En, "assistant-answered.ended_unreadable"), i18n.T(i18n.En, "assistant-codex_delivery.gone")
	if unreadable == "" || unreadable == elsewhere || notOpen == "" || notOpen == elsewhere {
		t.Fatal("no words of their own")
	}
	// What the other question's chat hears of a reply that is late for the one after it.
	const otherAsks = "The terminal is asking:\nPick a colour\n1. red\n2. blue\n\nReply with a number."
	late := elsewhere + "\n\nAn earlier question still waits for you. Your next reply answers this one:\n\n" + otherAsks
	for _, c := range []struct {
		name  string
		steps []string // what happens to the card; a duration passes; anything else is a reply, followed by what it gets
		sent  int
		asks  int
	}{
		{"a reply meanwhile", []string{"away", "2", unreadable, "2", unreadable}, 1, 1},
		{"other words meanwhile", []string{"away", "how is the build?", ordinary}, 1, 1},
		{"a reply hours after", []string{"away", "11h", "2", unreadable}, 1, 1},
		{"a reply after its card is given up", []string{"away", "25h", "2", ordinary, "2", ordinary}, 1, 0},
		{"a reply once it is back", []string{"away", "3h", "back", "2", "answered"}, 1, 0},
		{"a reply in the moment it comes back", []string{"away", "up", "2", "answered", "noted"}, 1, 0},
		{"a reply in the moment it goes", []string{"goes", "2", unreadable, "2", unreadable, "back", "2", "answered"}, 1, 0},
		{"a reply before the chat is told", []string{"untold", "2", unreadable, "told", "back", "2", "answered"}, 1, 0},
		{"it goes as the reply looks", []string{"looks: goes", "2", unreadable, "back", "2", "answered"}, 1, 0},
		{"it comes back as the reply looks", []string{"away", "looks: up", "2", unreadable, "noted", "2", "answered"}, 1, 0},
		{"a reply before its end is kept", []string{"goes unsaid", "2", notOpen, "away", "back", "2", "answered"}, 1, 0},
		{"a reply before its real end is kept", []string{"goes unsaid", "2", notOpen, "end", "2", elsewhere}, 1, 0},
		{"away twice", []string{"away", "1h", "back", "1m", "away", "2", unreadable, "back", "2", "answered"}, 1, 0},
		{"the terminal went on", []string{"away", "1h", "over", "2", notOpen, "2", ordinary}, 1, 0},
		{"asked anew", []string{"away", "1h", "over", "anew", "2", "answered"}, 2, 0},
		{"the hub is back", []string{"away", "hub", "2", unreadable, "back", "hub", "2", "answered"}, 1, 0},
		{"it ended", []string{"end", "2", elsewhere}, 1, 0},
		{"it ended, and the hub is back", []string{"end unsaid", "hub", "2", elsewhere}, 1, 0},
		{"it ended once it was back", []string{"away", "back", "end", "2", elsewhere}, 1, 0},
		{"another question waits", []string{"earlier", "away", "2", unreadable, "back", "2", "answered", "1", "answered the other"}, 2, 0},
		{"another question waits, and the reply has a picture", []string{"earlier", "away", "2 and a picture", ordinary, "2", unreadable, "back", "2", "answered", "1", "answered the other"}, 2, 0},
		{"another question came after it, and the reply has a picture", []string{"away", "later", "1 and a picture", "answered the other"}, 2, 1},
		{"the later of two ended", []string{"earlier", "end", "2", late, "2", "answered the other"}, 2, 0},
		{"the later of two ended, and the reply has a picture", []string{"earlier", "end", "2 and a picture", ordinary}, 2, 1},
		{"the later of two ended long ago", []string{"earlier", "end", "11m", "2", "answered the other"}, 2, 0},
		{"the later one ended, and the earlier one is put away", []string{"earlier", "earlier away", "end", "2", elsewhere, "2", unreadable}, 2, 1},
		{"the earlier of two ended", []string{"later", "end", "2", "answered the other"}, 2, 0},
		{"another question came after it", []string{"away", "later", "1", "answered the other", "2", unreadable}, 2, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := t.Context()
			chat := &askChat{now: time.Unix(1000, 0), pending: map[string]time.Time{}, away: map[string]bool{}}
			dialog := &screen.Dialog{Rev: "rev", Question: "Pick a model", Options: []screen.Option{{Key: "1", Label: "gpt-6"}, {Key: "2", Label: "gpt-6-mini"}}}
			ix := proto.Interaction{ID: "scr_m_s_rev", MachineID: "m", SessionID: "s", Kind: proto.IxScreen, Dialog: dialog}
			other := proto.Interaction{ID: "scr_m_t_rev", MachineID: "m", SessionID: "t", Kind: proto.IxScreen,
				Dialog: &screen.Dialog{Rev: "rev", Question: "Pick a colour", Options: []screen.Option{{Key: "1", Label: "red"}, {Key: "2", Label: "blue"}}}}
			ask := func(ix *proto.Interaction) {
				ix.CreatedAt = chat.now
				chat.pending[ix.ID] = ix.CreatedAt
				delete(chat.away, ix.ID)
			}
			end := func(ix proto.Interaction) { channelpace.InteractionEnded(ctx, chat, ix, "", false) }
			away := func() {
				delete(chat.pending, ix.ID)
				chat.away[ix.ID] = true
			}
			if c.steps[0] == "earlier" {
				ask(&other)
				channelpace.AskInChannel(ctx, chat, "chat", other)
				chat.now = chat.now.Add(time.Second)
			}
			ask(&ix)
			channelpace.AskInChannel(ctx, chat, "chat", ix)
			for i := 0; i < len(c.steps); i++ {
				chat.now = chat.now.Add(time.Second)
				step := c.steps[i]
				if d, err := time.ParseDuration(step); err == nil {
					chat.now = chat.now.Add(d)
					continue
				}
				switch step {
				case "earlier":
				case "later":
					ask(&other)
					channelpace.AskInChannel(ctx, chat, "chat", other)
				case "away":
					away()
					channelpace.InteractionAway(ctx, chat, ix)
				case "untold":
					away()
				case "told":
					channelpace.InteractionAway(ctx, chat, ix)
				case "looks: goes": // just after the next reply looked at what is up
					chat.looked = func() {
						away()
						channelpace.InteractionAway(ctx, chat, ix)
					}
				case "looks: up":
					chat.looked = func() { ask(&ix) }
				case "goes": // while the next reply is on its way
					chat.meanwhile = func() {
						away()
						channelpace.InteractionAway(ctx, chat, ix)
					}
				case "goes unsaid": // and neither the history nor the chat knows of it yet
					chat.meanwhile = func() { delete(chat.pending, ix.ID) }
				case "up":
					ask(&ix)
				case "noted":
					channelpace.InteractionBack(ctx, chat, ix)
				case "back":
					ask(&ix)
					channelpace.InteractionBack(ctx, chat, ix)
				case "earlier away":
					delete(chat.pending, other.ID)
					chat.away[other.ID] = true
					channelpace.InteractionAway(ctx, chat, other)
				case "over":
					delete(chat.away, ix.ID)
				case "anew":
					ask(&ix)
					channelpace.AskInChannel(ctx, chat, "chat", ix)
				case "end", "end unsaid":
					if delete(chat.pending, ix.ID); step == "end" {
						end(ix)
					}
				case "hub":
					var up []proto.Interaction
					for id, at := range chat.pending {
						up = append(up, proto.Interaction{ID: id, CreatedAt: at})
					}
					gone := channelpace.ReconcileCatchUp(false, up, chat.asks, map[string]bool{}, map[string]time.Time{}, map[string]time.Time{}).Gone()
					channelpace.CatchUpDispatch(ctx, nil, gone, nil, nil, end)
				default:
					var heard []string
					before, m := len(chat.answered), channel.Message{}
					if text, with := strings.CutSuffix(step, " and a picture"); with {
						step, m.Images = text, []channel.Blob{{}}
					}
					m.Text = step
					handled, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding("chat", "", 0, 0, 0), m, step, "", func(text string) { heard = append(heard, text) }, nil)
					got := ordinary
					if len(heard) > 0 {
						got = heard[0]
					}
					if len(chat.answered) > before {
						got = map[string]string{ix.ID + " " + step: "answered", other.ID + " " + step: "answered the other"}[chat.answered[before]]
					}
					if i++; err != nil || got != c.steps[i] || handled != (got != ordinary) {
						t.Fatalf("step %d, reply %q: %q (handled %v, %v), want %q", i, step, heard, handled, err, c.steps[i])
					}
					if more := len(heard) == 2; len(heard) > 2 || more != (got == "answered" && chat.pending[other.ID] != time.Time{}) {
						t.Fatalf("step %d, reply %q: heard %q", i, step, heard)
					}
				}
			}
			if chat.sent != c.sent || len(chat.asks) != c.asks {
				t.Fatalf("sent %d times, %d still asked; want %d and %d", chat.sent, len(chat.asks), c.sent, c.asks)
			}
		})
	}
}

// However a chat's questions come up, are put away, come back, are given up or end elsewhere, and whatever is written
// meanwhile, a reply answers the latest question it can be meant for or none: never an earlier one while a later one it reads
// as the answer to is put away, or ended just now and the owner was not told. Two are a terminal's, one is a permission, one
// has two steps; only a terminal's is put away. The model says what each reply does; that a late one reaches no earlier
// question is checked on its own, from everything that ended.
func TestRapidRepliesWhileCardsComeAndGo(t *testing.T) {
	const givenUp = 24 * time.Hour
	unreadable, notOpen := i18n.T(i18n.En, "assistant-answered.ended_unreadable"), i18n.T(i18n.En, "assistant-codex_delivery.gone")
	elsewhere := i18n.T(i18n.En, "assistant-channels_plugin.answered_elsewhere")
	dialog := &screen.Dialog{Rev: "rev", Question: "Pick a model", Options: []screen.Option{{Key: "1", Label: "gpt-6"}, {Key: "2", Label: "gpt-6-mini"}}}
	options := []proto.QuestionOption{{Label: "Nine"}, {Label: "Ten"}}
	type card struct {
		ix    proto.Interaction
		state string // up, away, over (the terminal went on, and the chat still has the question) or none
		step  int
		asked time.Time // its step
		since time.Time // it is put away
		told  bool      // the chat knows that
	}
	type late struct {
		c            *card
		asked, ended time.Time
		over         bool // the owner knows, or its card was answered here since
	}
	reads := func(c *card, text string) bool {
		if c.ix.Kind == proto.IxPermission {
			return text == "allow"
		}
		return text == "1" || text == "2"
	}
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		chat := &askChat{now: rapidEpoch, pending: map[string]time.Time{}, away: map[string]bool{}}
		cards := []*card{
			{ix: proto.Interaction{Kind: proto.IxScreen, Dialog: dialog}}, {ix: proto.Interaction{Kind: proto.IxPermission}}, {ix: proto.Interaction{Kind: proto.IxScreen, Dialog: dialog}},
			{ix: proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "When does it start?", Options: options}, {Question: "When does it end?", Options: options}}}},
		}
		for i, c := range cards {
			c.state, c.ix.ID, c.ix.MachineID, c.ix.SessionID, c.ix.SessionTitle = "none", fmt.Sprintf("ix_%d", i), "m", fmt.Sprintf("s%d", i), fmt.Sprintf("Task %d", i)
		}
		var asked []*card  // the latest one last
		var ended []late   // elsewhere, and still remembered: one of each card
		var history []late // everything that ended
		sent := 0
		tell := func(c *card) {
			if !c.told {
				channelpace.InteractionAway(ctx, chat, c.ix)
				c.told, c.since = true, chat.now
			}
		}
		over := func(which func(late) bool) {
			for i := range history {
				history[i].over = history[i].over || which(history[i])
			}
		}
		for range rapid.IntRange(30, 80).Draw(rt, "steps") { // rapid favours the low end, and a few steps reach little
			chat.now = chat.now.Add(rapid.SampledFrom([]time.Duration{time.Second, time.Second, 20 * time.Second, time.Minute, 5 * time.Minute, 5 * time.Minute, time.Hour, 11 * time.Hour, givenUp}).Draw(rt, "later"))
			c := cards[rapid.IntRange(0, len(cards)-1).Draw(rt, "card")]
			switch step := rapid.SampledFrom([]string{"up", "up", "up", "away", "tell", "over", "end", "end", "reply", "reply", "reply"}).Draw(rt, "step"); {
			case step == "up" && c.state != "up":
				back := c.state == "away" && (!c.told || chat.now.Sub(c.since) < givenUp)
				if back {
					tell(c)
				}
				c.ix.CreatedAt = chat.now
				chat.pending[c.ix.ID] = chat.now
				delete(chat.away, c.ix.ID)
				if back {
					channelpace.InteractionBack(ctx, chat, c.ix)
				} else {
					asked = slices.DeleteFunc(asked, func(x *card) bool { return x == c })
					channelpace.AskInChannel(ctx, chat, "chat", c.ix)
					asked, sent, c.asked, c.step = append(asked, c), sent+1, chat.now, 0
				}
				c.state, c.since = "up", time.Time{}
			case step == "away" && c.state == "up" && c.ix.Kind == proto.IxScreen:
				delete(chat.pending, c.ix.ID)
				chat.away[c.ix.ID] = true
				c.state, c.told = "away", false
			case step == "tell" && c.state == "away":
				tell(c)
			case step == "over" && c.state == "away":
				tell(c)
				delete(chat.away, c.ix.ID)
				c.state = "over"
			case step == "end" && c.state == "up":
				delete(chat.pending, c.ix.ID)
				inChat := rapid.Bool().Draw(rt, "the owner wrote there")
				channelpace.InteractionEnded(ctx, chat, c.ix, "", inChat)
				c.state = "none"
				asked = slices.DeleteFunc(asked, func(x *card) bool { return x == c })
				if !inChat || len(asked) > 0 {
					over(func(l late) bool { return l.c == c }) // the later occurrence stands for it
					l := late{c: c, asked: c.asked, ended: chat.now}
					ended, history = append(slices.DeleteFunc(ended, func(l late) bool { return l.c == c }), l), append(history, l)
				}
			case step == "reply":
				text, picture := rapid.SampledFrom([]string{"1", "2", "allow", "how is the build?"}).Draw(rt, "text"), rapid.IntRange(0, 3).Draw(rt, "with a picture") == 0
				var meant *card
				for _, x := range slices.Clone(asked) {
					switch {
					case x.state != "up" && !x.since.IsZero() && chat.now.Sub(x.since) >= givenUp:
						x.state, x.since = "none", time.Time{}
						asked = slices.DeleteFunc(asked, func(y *card) bool { return y == x })
						continue
					case x.state == "away" && x.since.IsZero(): // the reply looks, and finds it gone
						x.since = chat.now
					}
					if x.state == "up" || reads(x, text) {
						meant = x
					}
				}
				lateFor := func(waits *card) func(late) bool {
					return func(l late) bool {
						return chat.now.Sub(l.ended) < channelpace.EndedAskFor && reads(l.c, text) && (waits == nil || l.asked.After(waits.asked))
					}
				}
				isLate, latest := slices.ContainsFunc(ended, lateFor(meant)), late{}
				for _, l := range ended {
					if lateFor(meant)(l) && l.asked.After(latest.asked) {
						latest = l
					}
				}
				m := channel.Message{Text: text}
				if picture {
					m.Images = []channel.Blob{{}}
				}
				var heard []string
				before, up := len(chat.answered), meant != nil && meant.state == "up"
				handled, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding("chat", "", 0, 0, 0), m, text, "", func(text string) { heard = append(heard, text) }, nil)
				answered := chat.answered[before:]
				ok := len(answered) == 0
				taken := false // by meant, whole or a step of it
				switch {
				case picture && (isLate || !up): // an ordinary message
					ok = ok && !handled && len(heard) == 0
				case isLate:
					want := elsewhere
					if up {
						a := channel.NewAsk("chat", meant.ix, chat.now)
						question, _ := channel.AskText(i18n.En, meant.ix, a)
						if meant.step > 0 {
							question = channel.AskHead(i18n.En, a) + channel.QuestionText(i18n.En, a, meant.step)
						}
						want += "\n\n" + i18n.T(i18n.En, "assistant-channels_plugin.earlier_waits", i18n.Args{"question": i18n.Verbatim(question)})
						ended = nil
					} else if ended = slices.DeleteFunc(ended, func(l late) bool { return l == latest }); len(asked) == 0 {
						ended = nil
					}
					ok = ok && handled && slices.Equal(heard, []string{want})
				case meant == nil: // an ordinary message
					ok = ok && !handled && len(heard) == 0
				case !up:
					why := map[string]string{"away": unreadable, "over": notOpen}[meant.state]
					ok = ok && handled && slices.Equal(heard, []string{channel.AskHead(i18n.En, channel.NewAsk("chat", meant.ix, chat.now)) + why})
					if meant.state == "over" {
						meant.state, meant.since = "none", time.Time{}
						asked = slices.DeleteFunc(asked, func(x *card) bool { return x == meant })
					}
				case meant.ix.Kind == proto.IxQuestion && meant.step == 0:
					ok, taken = ok && handled && len(heard) == 1, true
				case reads(meant, text) || meant.ix.Kind == proto.IxQuestion:
					option := map[bool]string{true: "", false: text}[meant.ix.Kind == proto.IxQuestion]
					ok, taken = handled && slices.Equal(answered, []string{meant.ix.ID + " " + option}), true
				default: // asked again how to answer
					ok = ok && handled && len(heard) == 1
				}
				if err != nil || !ok {
					rt.Fatalf("reply %q (picture %v), meant for %+v, late %v: answered %q, heard %q, handled %v, %v", text, picture, meant, isLate, answered, heard, handled, err)
				}
				// On its own, whatever the code and the model remember: a late reply is taken by no question from before.
				if taken && slices.ContainsFunc(history, func(l late) bool { return !l.over && lateFor(meant)(l) }) {
					rt.Fatalf("reply %q was taken by %+v, though it is late for a question asked after it: %+v", text, meant, history)
				}
				switch {
				case len(heard) > 0 && strings.HasPrefix(heard[0], elsewhere):
					named := heard[0] != elsewhere
					over(func(l late) bool { return named || l == latest })
				case taken && len(answered) == 0:
					meant.step, meant.asked = 1, chat.now
				case taken:
					meant.state = "none"
					asked = slices.DeleteFunc(asked, func(x *card) bool { return x == meant })
					over(func(l late) bool { return l.c == meant })
					ended = slices.DeleteFunc(ended, func(l late) bool { return l.c == meant })
				}
				if len(asked) == 0 && (taken || meant == nil && !isLate) {
					ended = nil
				}
			}
			var kept, want []string
			for _, a := range chat.asks {
				kept = append(kept, a.ID)
			}
			for _, x := range asked {
				want = append(want, x.ix.ID)
			}
			if !slices.Equal(kept, want) || chat.sent != sent {
				rt.Fatalf("the chat waits for %q after %d asks, want %q after %d", kept, chat.sent, want, sent)
			}
		}
	})
}

// Every question that ended just now is remembered, however many did, in whatever order and of whatever kind: a late reply to
// one of them answers no question from before it. It is forgotten once the owner was told, or nothing is left to protect.
func TestLateRepliesToSeveralEndedQuestions(t *testing.T) {
	dialog := &screen.Dialog{Rev: "rev", Question: "Pick one", Options: []screen.Option{{Key: "1", Label: "a"}, {Key: "2", Label: "b"}}}
	for _, c := range []struct {
		name  string
		kinds [3]string // first, second and third asked
		steps []string  // "2 ends" and "2 withdrawn" are the second, as "1 away" and "1 back" are the first; "11m" passes; anything else is a reply and what it answers ("-": an ordinary message)
	}{
		{"the older one ends last", [3]string{proto.IxScreen, proto.IxScreen, proto.IxScreen}, []string{"3 ends", "11m", "2 ends", "2", "", "2", "ix_1 2"}},
		{"of another kind", [3]string{proto.IxPermission, proto.IxPermission, proto.IxScreen}, []string{"2 ends", "3 ends", "allow", "", "allow", "ix_1 allow"}},
		{"the newest was answered in between", [3]string{proto.IxScreen, proto.IxScreen, proto.IxScreen}, []string{"2 ends", "1", "ix_3 1", "2", "", "2", "ix_1 2"}},
		{"the earlier one asks its next step", [3]string{proto.IxQuestion, proto.IxScreen}, []string{"2 ends", "Monday", "", "1", "ix_1 "}},
		{"another one asked its next step in between", [3]string{proto.IxPermission, proto.IxPermission, proto.IxQuestion}, []string{"2 ends", "Monday", "", "1", "ix_3 ", "allow", "", "allow", "ix_1 allow"}},
		{"the earlier one is put away in between", [3]string{proto.IxScreen, proto.IxScreen, proto.IxPermission}, []string{"1 away", "2 ends", "allow", "ix_3 allow", "1 back", "2", "", "2", "ix_1 2"}},
		{"two ended while the earlier one is put away", [3]string{proto.IxScreen, proto.IxScreen, proto.IxScreen}, []string{"1 away", "2 ends", "3 ends", "2", "", "1 back", "2", "", "2", "ix_1 2"}},
		{"taken back as the owner wrote there", [3]string{proto.IxScreen, proto.IxScreen}, []string{"2 withdrawn", "1", "", "1", "ix_1 1"}},
		{"the only one is taken back", [3]string{proto.IxScreen}, []string{"1 withdrawn", "2", "-"}},
		{"an ordinary message in between", [3]string{"unwaited", proto.IxScreen}, []string{"2 ends", "how is the build?", "-", "1", "", "1", "ix_1 "}},
		{"told of one, and no question named", [3]string{"unwaited", proto.IxPermission, proto.IxScreen}, []string{"2 ends", "3 ends", "allow", "", "1", "", "1", "ix_1 "}},
		{"nothing waits after an answer", [3]string{proto.IxPermission, proto.IxScreen}, []string{"1 ends", "2", "ix_2 2", "ok", "-"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			chat := &askChat{now: rapidEpoch, pending: map[string]time.Time{}, away: map[string]bool{}}
			var ix [3]proto.Interaction
			for i, kind := range c.kinds {
				chat.now = chat.now.Add(time.Second)
				ix[i] = proto.Interaction{ID: fmt.Sprintf("ix_%d", i+1), Kind: kind, CreatedAt: chat.now}
				switch kind {
				case "":
					continue
				case proto.IxScreen:
					ix[i].Dialog = dialog
				case "unwaited": // the assistant's question that no turn waits on
					ix[i].Kind, ix[i].ToolName, ix[i].Resumable = proto.IxQuestion, "ask_user", true
					ix[i].Questions = []proto.Question{{Question: "Which hour?", Options: []proto.QuestionOption{{Label: "Nine"}, {Label: "Ten"}}}}
				case proto.IxQuestion:
					ix[i].Questions = []proto.Question{{Question: "Which day?"}, {Question: "Which hour?", Options: []proto.QuestionOption{{Label: "Nine"}, {Label: "Ten"}}}}
				}
				chat.pending[ix[i].ID] = chat.now
				channelpace.AskInChannel(t.Context(), chat, "chat", ix[i])
			}
			for i := 0; i < len(c.steps); i++ {
				chat.now = chat.now.Add(time.Second)
				if d, err := time.ParseDuration(c.steps[i]); err == nil {
					chat.now = chat.now.Add(d)
				} else if n, what, event := strings.Cut(c.steps[i], " "); event && len(n) == 1 {
					card := &ix[n[0]-'1']
					delete(chat.pending, card.ID)
					switch what {
					case "ends", "withdrawn":
						channelpace.InteractionEnded(t.Context(), chat, *card, "", what == "withdrawn")
					case "away":
						chat.away[card.ID] = true
						channelpace.InteractionAway(t.Context(), chat, *card)
					case "back":
						delete(chat.away, card.ID)
						card.CreatedAt = chat.now
						chat.pending[card.ID] = chat.now
						channelpace.InteractionBack(t.Context(), chat, *card)
					}
				} else {
					before := len(chat.answered)
					handled, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("chat", "", 0, 0, 0), channel.Message{Text: c.steps[i]}, c.steps[i], "", func(string) {}, nil)
					got := strings.Join(chat.answered[before:], ", ")
					if !handled {
						got = "-"
					}
					if i++; err != nil || got != c.steps[i] {
						t.Fatalf("reply %q (step %d) answered %q, want %q (handled %v, %v)", c.steps[i-1], i, got, c.steps[i], handled, err)
					}
				}
			}
		})
	}
}

// What a chat is asked comes in the order it gets the texts, however long each took, and a question that ends while its text is
// on its way counts as one that ended: a reply to it reaches no question from before it.
func TestLateReplyToAQuestionThatOvertookItsText(t *testing.T) {
	first := proto.Interaction{ID: "ix_1", Kind: proto.IxPermission}
	second := proto.Interaction{ID: "ix_2", Kind: proto.IxPermission}
	for name, during := range map[string]func(*askChat){
		"the first one's text arrives meanwhile": func(chat *askChat) { channelpace.AskInChannel(t.Context(), chat, "chat", first) },
		"it ends meanwhile": func(chat *askChat) {
			delete(chat.pending, second.ID)
			chat.over[second.ID] = true
			channelpace.InteractionEnded(t.Context(), chat, second, "", false)
		},
	} {
		t.Run(name, func(t *testing.T) {
			chat := &askChat{now: rapidEpoch, away: map[string]bool{}, over: map[string]bool{}}
			first.CreatedAt, second.CreatedAt = chat.now, chat.now
			chat.pending = map[string]time.Time{first.ID: chat.now, second.ID: chat.now}
			overtaken := name == "the first one's text arrives meanwhile"
			if !overtaken {
				channelpace.AskInChannel(t.Context(), chat, "chat", first)
			}
			chat.now = chat.now.Add(time.Second)
			chat.sending = func() {
				chat.now = chat.now.Add(time.Second)
				during(chat)
				chat.now = chat.now.Add(time.Second)
			}
			channelpace.AskInChannel(t.Context(), chat, "chat", second)
			if overtaken {
				delete(chat.pending, second.ID)
				channelpace.InteractionEnded(t.Context(), chat, second, "", false)
			}
			for i, want := range [][]string{nil, {"ix_1 allow"}} {
				chat.now = chat.now.Add(time.Second)
				if handled, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("chat", "", 0, 0, 0), channel.Message{Text: "allow"}, "allow", "", func(string) {}, nil); !handled || err != nil || !slices.Equal(chat.answered, want) {
					t.Fatalf("reply %d answered %q, want %q (handled %v, %v)", i+1, chat.answered, want, handled, err)
				}
			}
		})
	}
}

// An answer got through and its receipt was lost: sent again, as the owner is asked to, it is no message to the conversation.
func TestAnswerSentAgainAfterItsReceiptWasLost(t *testing.T) {
	ix := proto.Interaction{ID: "ix_1", Kind: proto.IxPermission, CreatedAt: rapidEpoch}
	chat := &askChat{now: rapidEpoch, pending: map[string]time.Time{ix.ID: rapidEpoch}, away: map[string]bool{}}
	channelpace.AskInChannel(t.Context(), chat, "chat", ix)
	chat.lost = func() { channelpace.InteractionEnded(t.Context(), chat, ix, "", false) }
	for i, lost := range []bool{true, false} {
		chat.now = chat.now.Add(time.Second)
		handled, err := channelpace.AnswerAsk(t.Context(), chat, channelpace.NewBinding("chat", "", 0, 0, 0), channel.Message{Text: "allow"}, "allow", "", func(string) {}, nil)
		if !handled || (err != nil) != lost || len(chat.answered) != 1 {
			t.Fatalf("reply %d: handled %v, %v, answered %q", i+1, handled, err, chat.answered)
		}
	}
}

// What a channel's status counts as waiting is what can be answered.
func TestAwayAskIsNotCountedAsWaiting(t *testing.T) {
	asks := []*channel.Ask{{Channel: "chat"}, {Channel: "chat", AwayAt: time.Unix(1000, 0)}, {Channel: "other"}}
	if got := channelpace.WaitingFor(nil, asks, "chat").Asks; got != 1 {
		t.Fatalf("%d asks wait, want 1", got)
	}
}
