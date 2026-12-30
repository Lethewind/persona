package channelpace_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

// asking is one asking of a question in the model of TestRapidPresses.
type asking struct {
	ix      proto.Interaction
	token   string
	state   string // up, away, moved (away, and its terminal went on: nothing says so) or ended
	booked  bool   // the chat still has it
	step    int
	at      time.Time // its step was asked
	since   time.Time // it is away
	answers map[string]string
	message int    // the one with its buttons now
	given   bool   // an answer of the channel was taken
	typed   bool   // and it was typed
	last    string // the last answer typed, kept with its message and then not given: a stop there leaves it with the others
	unsaid  bool   // a stop came between its end and its message: what that says is left open
}

// shown is a message with buttons: whose, for which step, and whether it says how that ended.
type shown struct {
	owner int64
	of    *asking
	step  int
	over  bool
}

func (a *asking) String() string {
	return fmt.Sprintf("%s %s of %s (%s, step %d, in the book %v)", a.ix.Kind, a.ix.ID, a.ix.CreatedAt.Format(time.TimeOnly), a.state, a.step, a.booked)
}

func (a *asking) buttons() (ids []string) {
	switch a.ix.Kind {
	case proto.IxPermission:
		return []string{"allow", "deny", "always"}
	case proto.IxScreen:
		return []string{"o0", "o1"}
	}
	for _, id := range []string{"o0", "o1", "dismiss"} {
		if a.step > 0 {
			id = fmt.Sprintf("q%d_%s", a.step, id)
		}
		ids = append(ids, id)
	}
	return ids
}

// press is what a press of button does to a now, by what the owner can see: nothing is changed.
func (a *asking) press(button string, confirmed bool) string {
	switch {
	case a.state == "away" && a.booked:
		return "refused"
	case a.state != "up" || !slices.Contains(a.buttons(), button):
		return "over"
	case button == "always" && !confirmed:
		return "confirm"
	}
	return "answered"
}

// reads: text is one of the ways to answer a in words.
func (a *asking) reads(text string) bool {
	if a.ix.Kind == proto.IxPermission {
		return text == "allow"
	}
	return text == "1" || text == "2"
}

func notOwner(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeNotChannelOwner
}

// However presses, typed answers, endings elsewhere, terminals that cannot be read for a while, saves that fail and restarts
// follow each other or fall into one another, an asking of a question takes one answer at most, the one its owner gave last and
// whole; an old button, one of another card and one that wants confirming give none; and a message whose question is over, or
// whose step is, says so once and for good. A restart goes on from what was saved last.
//
// Half of the runs are of a channel that can change hands, and does. What comes from an owner before the one now, or is still on
// its way when its owner is asked for, is not given and is in no save, also not in one another channel makes next. A step that is
// not kept is not taken and can be answered again, with the answers before it still there.
func TestRapidPresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type virtualTB struct{ *testing.T } // rapid must not read T.Deadline inside the bubble
		for range 5 {                       // some of what falls into one another is rare
			rapid.Check(virtualTB{t}, func(rt *rapid.T) { rapidPresses(t, rt) })
		}
	})
}

func rapidPresses(t *testing.T, rt *rapid.T) {
	ctx := t.Context()
	chat := &bookChat{pressChat: newPressChat(), id: buttonChat, owner: 1, at: map[string]func(){}}
	if chat.owned = rapid.Bool().Draw(rt, "the channel can change hands"); chat.owned {
		chat.id = channel.Feishu
	}
	chat.start(ctx)
	defer func() { chat.manager.stop() }()
	var book, all []*asking // the latest one last
	var messages []*shown
	type event struct {
		ix  proto.Interaction
		how string
	}
	var events []event // endings the chat has not been told
	var taken []string // the answers the hub should have
	yes, no := true, false

	drop := func(a *asking) { // the chat is done with a: its message says how it ended
		if a.booked {
			a.booked, messages[a.message].over = false, true
			book = slices.DeleteFunc(book, func(x *asking) bool { return x == a })
		}
	}
	drawn := func(a *asking) { // a message with the buttons of a's step was sent
		messages = append(messages, &shown{of: a, step: a.step, owner: chat.owner})
		a.message = len(messages) - 1
	}
	advance := func(a *asking, answer string) {
		a.answers[a.ix.Questions[a.step].Question] = answer
		messages[a.message].over = true
		a.step, a.at = a.step+1, chat.now
		drawn(a)
	}
	accept := func(a *asking, r proto.Resolution) {
		raw, _ := json.Marshal(r)
		taken = append(taken, a.ix.ID+a.ix.CreatedAt.String()+string(raw))
		a.state, a.given = "ended", true
		if chat.quiet {
			events = append(events, event{a.ix, "Done here"})
		} else {
			drop(a)
		}
	}
	last := func(a *asking) bool { return a.step == len(a.ix.Questions)-1 }
	give := func(a *asking, button string) { // the press counts
		answer, dismiss := map[string]string{"o0": "Red", "o1": "Blue"}[button[strings.LastIndexByte(button, '_')+1:]], strings.HasSuffix(button, "dismiss")
		switch {
		case button == "allow":
			accept(a, proto.Resolution{Allow: &yes})
		case button == "deny":
			accept(a, proto.Resolution{Allow: &no})
		case button == "always":
			accept(a, proto.Resolution{Allow: &yes, Always: true})
		case a.ix.Kind == proto.IxScreen:
			accept(a, proto.Resolution{Option: map[string]string{"o0": "k1", "o1": "k2"}[button]})
		case dismiss:
			accept(a, proto.Resolution{Dismiss: true})
		case !last(a):
			advance(a, answer)
		default:
			a.answers[a.ix.Questions[a.step].Question] = answer
			accept(a, proto.Resolution{Answers: a.answers})
		}
	}
	tell := func(e event) { chat.manager.book.CardEnded(ctx, chat.manager, e.ix, e.how, false) }
	told := func(ix proto.Interaction) {
		for _, a := range slices.Clone(book) {
			if a.ix.ID == ix.ID && a.ix.CreatedAt.Equal(ix.CreatedAt) {
				drop(a)
			}
		}
	}
	gone := func(ix proto.Interaction) { // the hub has it no more
		chat.mu.Lock()
		chat.up = slices.DeleteFunc(chat.up, func(x proto.Interaction) bool {
			return x.ID == ix.ID && x.CreatedAt.Equal(ix.CreatedAt)
		})
		chat.mu.Unlock()
	}
	// endDuring ends a elsewhere while an answer to it is being read, and returns the rest of it, for after the answer.
	endDuring := func(a *asking, quiet bool) {
		gone(a.ix)
		if e := (event{a.ix, "On the phone"}); quiet {
			events = append(events, e)
		} else {
			tell(e)
		}
	}

	// from is the owner generation of the program that brings an answer: at times one from before.
	from := func() int64 {
		if chat.owned && rapid.IntRange(0, 7).Draw(rt, "a program from before") == 0 {
			return chat.owner - 1
		}
		return chat.owner
	}
	// restart goes on from what the database has. The chat does not say again how a question ended when the manager stopped
	// between the save and the message, and it learns once more of an end that an owner from before could not save.
	restart := func() {
		if !chat.manager.dead {
			chat.manager.die()
		}
		chat.at = map[string]func(){}
		kept := chat.kept()
		for _, a := range all {
			if has := hasAsk(kept, a.ix); has != a.booked {
				if a.booked && a.state == "up" {
					rt.Fatalf("the database has nothing of %v", a)
				}
				a.booked, a.unsaid = has, true
			}
		}
		book = nil
		for _, k := range kept {
			book = append(book, all[slices.IndexFunc(all, func(a *asking) bool { return sameAsk(k, a.ix) })])
		}
		chat.start(ctx)
		synctest.Wait()
	}
	// meanwhile has one of the things in what happen at one of the moments in places, and tells which did once it has.
	meanwhile := func(places []string, what map[string][]string, before func()) (place, did *string) {
		place, did = new(string), new(string)
		at := rapid.SampledFrom(places).Draw(rt, "moment")
		do := rapid.SampledFrom(what[at]).Draw(rt, "and then")
		chat.at[at] = func() {
			*place, *did = at, do
			if before != nil {
				before()
			}
			switch do {
			case "handover":
				chat.owner++
			case "handover, and another channel saves":
				chat.owner++
				chat.manager.book.Save()
			case "restart":
				chat.manager.die()
			case "failure":
				if chat.unkept = at != atTaken; !chat.unkept {
					chat.broken = errOutage
				}
			}
		}
		return place, did
	}
	const handover, saves = "handover", "handover, and another channel saves"
	happens := func(at string, locked bool) (out []string) {
		if chat.owned && at != atTaken || chat.owned && rapid.Bool().Draw(rt, "too late to matter") {
			if out = append(out, handover); !locked {
				out = append(out, saves)
			}
		}
		if at == atKept || at == atPinned || at == atTaken {
			out = append(out, "failure")
		}
		return append(out, "restart")
	}

	var press func(nested bool)
	var typed func(nested bool)
	press = func(nested bool) {
		if len(messages) == 0 {
			return
		}
		m := messages[rapid.IntRange(0, len(messages)-1).Draw(rt, "message")]
		if rapid.Bool().Draw(rt, "the latest message") {
			m = messages[len(messages)-1]
		}
		a := m.of
		ids := []string{"allow", "always", "dismiss", "o0", "q1_o0", "q1_o1", "q2_o1", "nothing"}
		if rapid.IntRange(0, 3).Draw(rt, "a button of another") > 0 {
			ids = (&asking{ix: a.ix, step: m.step}).buttons()
		}
		button, confirmed := rapid.SampledFrom(ids).Draw(rt, "button"), rapid.Bool().Draw(rt, "confirmed")
		in := assistantwire.ChannelPress{Channel: chat.id, MessageID: "m", Token: a.token, Button: button, Confirmed: confirmed, Action: "act", OwnerGeneration: from()}
		first := a.press(button, confirmed)
		if chat.owned {
			n := slices.Index(messages, m)
			in.MessageID = assistantwire.ChannelMessageID(fmt.Sprintf("m%d", n+1))
			if n != a.message || m.owner != chat.owner || !a.booked {
				first = "over"
			}
		}
		if rapid.IntRange(0, 9).Draw(rt, "the token of another chat") == 0 {
			in.Token, first = channel.AskToken("otherchat", a.ix.ID, a.ix.CreatedAt), "over"
		}
		if chat.owned && in.OwnerGeneration != chat.owner {
			if out, err := chat.manager.book.Press(ctx, chat.manager, in); !notOwner(err) {
				rt.Fatalf("a press from before is %+v, %v", out, err)
			}
			return
		}
		step := a.ix.Kind == proto.IxQuestion && !last(a) && !strings.HasSuffix(button, "dismiss") // not the last of several
		during, place, did := "", new(string), new(string)
		if !nested {
			during = rapid.SampledFrom([]string{"", "", "", "press", "typed", "end", "end unsaid", "more", "more", "more", "more"}).Draw(rt, "meanwhile")
		}
		if during == "more" {
			during = ""
			places := []string{atRead, atTaken}
			if step {
				places = []string{atRead, atKept, atKept}
			} else if chat.owned {
				places = append(places, atGiven)
			}
			what := map[string][]string{}
			for _, at := range places {
				if what[at] == nil {
					what[at] = happens(at, at == atKept)
				}
			}
			place, did = meanwhile(places, what, nil)
		}
		ran, tries := false, chat.tries
		if during != "" {
			chat.between = func() {
				ran = true
				switch during {
				case "press":
					press(true)
				case "typed":
					typed(true)
				default:
					if a.state == "up" {
						endDuring(a, during == "end unsaid")
					}
				}
				synctest.Wait()
			}
		}
		if f := chat.at[atGiven]; f != nil { // not as the press is let in
			chat.at[atGiven] = func() { chat.at[atGiven] = f }
		}
		out, err := chat.manager.book.Press(ctx, chat.manager, in)
		if err != nil {
			rt.Fatalf("press of %s: %v", button, err)
		}
		got := string(out.Status)
		chat.between = nil
		synctest.Wait()
		broken := chat.broken != nil
		if !nested {
			chat.broken, chat.unkept, chat.at = nil, false, map[string]func(){}
		}
		if chat.manager.dead { // before anything was saved or given
			restart()
			return
		}
		if ran && strings.HasPrefix(during, "end") && a.state == "up" {
			if a.state = "ended"; during == "end" {
				drop(a)
			}
		}
		want := first
		if first == "answered" {
			dismiss := strings.HasSuffix(button, "dismiss")
			switch want = a.press(button, confirmed); {
			case want == "answered":
			case dismiss && a.state == "up": // the step went on meanwhile, and this is for the whole question
				want = "answered"
			case ran && a.state == "ended" && a.booked && a.ix.Kind == proto.IxQuestion && !last(a) && !dismiss && slices.Contains(a.buttons(), button):
				want = "answered" // the chat has not been told of the end: a step between counts, and the end follows
			}
			switch {
			case want != "answered":
			case strings.HasPrefix(*did, handover) && *place != atTaken, broken && !step, *did == "failure" && *place == atKept && chat.owned:
				want = "refused" // and it is as it was
			default:
				give(a, button)
			}
		}
		if got != want {
			rt.Fatalf("press of %s (confirmed %v, meanwhile %q, as %s %q) on %v at step %d: %s, want %s", button, confirmed, during, *place, *did, a, m.step, got, want)
		}
		if !ran && want != "answered" && chat.tries != tries {
			rt.Fatalf("press of %s on %v is %s and sent an answer in", button, a, want)
		}
	}
	typed = func(nested bool) {
		chat.now = chat.now.Add(11 * time.Minute) // what ended before is no longer what a reply can be late for
		text := rapid.SampledFrom([]string{"1", "2", "allow", "green"}).Draw(rt, "text")
		by := from()
		if chat.owned && by != chat.owner {
			if _, err := chat.say(ctx, text, "act", by); !errors.Is(err, capabilitywire.ErrNotOwner) {
				rt.Fatalf("typed under an owner from before: %v", err)
			}
			return
		}
		var lost []*asking // the chat finds that these ended
		look := func() {
			lost = nil
			for _, a := range book {
				if a.state == "ended" || (a.state == "away" || a.state == "moved") && chat.now.Sub(a.since) >= 24*time.Hour {
					lost = append(lost, a)
				}
			}
		}
		look()
		var to *asking // the question the words are for
		choose := func() {
			to = nil
			for _, a := range slices.Backward(book) {
				if slices.Contains(lost, a) {
					continue
				}
				away := a.state == "away" || a.state == "moved"
				if a.reads(text) || a.ix.Kind == proto.IxQuestion {
					to = a
					break
				}
				if !away {
					break // the owner saw this one last, and it takes its buttons only
				}
			}
		}
		during, place, did := "", new(string), new(string)
		if !nested && len(book) > 0 {
			during = rapid.SampledFrom([]string{"", "", "press", "end", "end unsaid", "more", "more", "more", "more"}).Draw(rt, "meanwhile")
		}
		if during == "more" {
			during = ""
			places := []string{atRead, atPinned}
			if choose(); to != nil && to.ix.Kind == proto.IxQuestion && last(to) {
				if places = append(places, atTaken, atTaken, atTaken, atTaken); chat.owned {
					places = append(places, atGiven)
				}
			}
			what := map[string][]string{}
			for _, at := range places {
				if what[at] == nil {
					what[at] = happens(at, at == atPinned)
				}
			}
			what[atTaken] = append(what[atTaken], "press", "press", "press, and neither gets in", "press, and neither gets in")
			place, did = meanwhile(places, what, func() {
				if *place != atGiven && *place != atTaken {
					return
				}
				choose()
				if strings.HasPrefix(*did, "press") {
					if *did != "press" {
						chat.broken = errOutage
					}
					press(true)
					synctest.Wait()
				}
			})
		}
		ran := false
		var ending *asking
		if during != "" {
			chat.looked = func() {
				if ran = true; during == "press" {
					press(true)
				} else if a := book[len(book)-1]; a.state == "up" {
					ending = a
					endDuring(a, during == "end unsaid")
				}
				synctest.Wait()
			}
		}
		state, err := chat.say(ctx, text, "act", by)
		if err != nil {
			rt.Fatalf("typed %q: %v", text, err)
		}
		chat.looked = nil
		synctest.Wait()
		broken := chat.broken != nil
		if !nested {
			chat.broken, chat.unkept, chat.at = nil, false, map[string]func(){}
		}
		ends := func(want assistantwire.ChannelAdmissionState) {
			if got := state(); got != want {
				rt.Fatalf("typed %q for %v, as %s %q: the message is %s, want %s", text, to, *place, *did, got, want)
			}
		}
		answer := map[string]string{"1": "Red", "2": "Blue", "allow": "allow", "green": "green"}[text]
		if chat.manager.dead {
			restart() // what was not kept is taken up again
			if *place == atGiven || *place == atTaken {
				to.last = answer
				ends(assistantwire.ChannelFailed)
				return
			}
			look()
		}
		if ending != nil && during == "end" {
			ending.state = "ended"
			lost = append(lost, ending)
		}
		if !ran && len(book) == 0 {
			ends(assistantwire.ChannelDelivered)
			return
		}
		var late []*asking
		for _, a := range lost {
			if a.state == "ended" && a.reads(text) {
				late = append(late, a)
			}
			drop(a)
		}
		if *place != atGiven && *place != atTaken {
			lost = nil
			choose()
		}
		refused := strings.HasPrefix(*did, handover) && *place != atTaken
		how := assistantwire.ChannelDelivered
		if to != nil && !slices.ContainsFunc(late, func(l *asking) bool { return l.at.After(to.at) }) {
			switch {
			case to.state == "moved":
				drop(to)
			case to.state == "away":
			case refused || broken && *place == atTaken:
				if how = assistantwire.ChannelFailed; *place == atGiven {
					to.last = answer
				}
			case to.ix.Kind != proto.IxQuestion:
			case !last(to):
				advance(to, answer)
			case to.state == "ended" || to == ending:
				drop(to) // too late: it did not count
			default:
				to.answers[to.ix.Questions[to.step].Question] = answer
				accept(to, proto.Resolution{Answers: to.answers})
				to.typed = true
				drop(to)
			}
		}
		ends(how)
		if ending != nil {
			ending.state = "ended"
		}
	}
	ask := func() {
		n := rapid.SampledFrom([]int{0, 1, 2, 3, 4, 4, 5, 5, 5}).Draw(rt, "number") // asked again under it, a question is of the same kind
		id := fmt.Sprintf("ix_%d", n)
		if slices.ContainsFunc(all, func(a *asking) bool { return a.ix.ID == id && (a.state == "up" || a.state == "away") }) {
			return
		}
		ix := permission(id)
		switch n {
		case 1, 2:
			ix = proto.Interaction{ID: id, Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Go on?", Options: []screen.Option{{Key: "k1", Label: "Yes"}, {Key: "k2", Label: "No"}}}}
		case 3:
			ix = choices(id, "A?")
		case 4:
			ix = choices(id, "A?", "B?", "C?")
		case 5:
			ix = choices(id, "A?", "B?")
		}
		ix.CreatedAt = chat.now
		for _, a := range slices.Clone(book) { // asked anew: what is left of it is past
			if a.ix.ID == id && a.state == "moved" {
				drop(a)
			}
		}
		chat.up = append(chat.up, ix)
		channelpace.InteractionFanout(ctx, chat.manager, ix)
		a := &asking{ix: ix, state: "up", booked: true, at: chat.now, answers: map[string]string{}}
		book, all = append(book, a), append(all, a)
		drawn(a)
	}
	pick := func(state string) *asking {
		of := slices.DeleteFunc(slices.Clone(all), func(a *asking) bool { return a.state != state || !a.booked })
		if len(of) == 0 {
			return nil
		}
		return of[rapid.IntRange(0, len(of)-1).Draw(rt, "of those "+state)]
	}
	var check func(after string)
	steps := map[string]func(){
		"ask": ask, "press": func() { press(false) },
		"typed": func() {
			typed(false)
			for range 2 { // one of several was answered: the next one is often answered right away
				if len(book) == 0 || book[len(book)-1].step == 0 || rapid.IntRange(0, 3).Draw(rt, "later") == 0 {
					break
				}
				check("typed")
				typed(false)
			}
		},
		"end": func() {
			if a := pick("up"); a != nil {
				quiet := rapid.Bool().Draw(rt, "said later")
				endDuring(a, quiet)
				if a.state = "ended"; !quiet {
					drop(a)
				}
			}
		},
		"say": func() {
			if len(events) > 0 {
				e := events[0]
				events = events[1:]
				tell(e)
				told(e.ix)
			}
		},
		"away": func() {
			// Not while the chat still has an asking before it under its number: that one passes for away too until its end is told.
			if a := pick("up"); a != nil && a.ix.Kind == proto.IxScreen && !slices.ContainsFunc(chat.kept(), func(k *channel.Ask) bool { return k.ID == a.ix.ID && !sameAsk(k, a.ix) }) {
				gone(a.ix)
				if a.state, a.since = "away", chat.now; chat.away == nil {
					chat.away = map[string]bool{}
				}
				chat.away[a.ix.ID] = true
				chat.manager.book.CardAway(ctx, a.ix)
			}
		},
		"back": func() {
			if a := pick("away"); a != nil {
				again := &asking{ix: a.ix, state: "up", booked: true, at: chat.now, answers: map[string]string{}}
				again.ix.CreatedAt = chat.now
				chat.up = append(chat.up, again.ix)
				delete(chat.away, a.ix.ID)
				chat.manager.book.CardBack(ctx, chat.manager, again.ix)
				a.state = "ended"
				drop(a)
				book, all = append(book, again), append(all, again)
				drawn(again)
			}
		},
		"move on": func() {
			if a := pick("away"); a != nil {
				delete(chat.away, a.ix.ID)
				a.state = "moved"
			}
		},
		"a day":   func() { chat.now = chat.now.Add(24 * time.Hour) },
		"restart": restart,
		"handover": func() {
			if chat.owned {
				chat.owner++
			}
		},
		"another channel saves": func() { chat.manager.book.Save() },
	}
	check = func(after string) {
		synctest.Wait()
		var got []string
		for i, r := range chat.given {
			raw, _ := json.Marshal(r)
			got = append(got, chat.givenTo[i].ID+chat.givenTo[i].CreatedAt.String()+string(raw))
		}
		if !slices.Equal(got, taken) {
			rt.Fatalf("after %s the hub took %q, want %q", after, got, taken)
		}
		if len(chat.cards) != len(messages) || len(chat.texts)+len(chat.told) != 0 {
			rt.Fatalf("after %s: %d messages with buttons and %d without, want %d", after, len(chat.cards), len(chat.texts)+len(chat.told), len(messages))
		}
		for i, m := range messages {
			card := chat.cards[i]
			if m.of.token == "" {
				if m.of.token = card.ask.Token; slices.ContainsFunc(all, func(a *asking) bool { return a != m.of && a.token == card.ask.Token }) {
					rt.Fatalf("two askings have the token of %v", m.of)
				}
			}
			var ids []string
			for _, b := range card.ask.Actions {
				ids = append(ids, b.ID)
			}
			if want := (&asking{ix: m.of.ix, step: m.step}).buttons(); card.ask.Token != m.of.token || !slices.Equal(ids, want) {
				rt.Fatalf("message %d has buttons %q, want %q", i+1, ids, want)
			}
			var says []string
			for _, e := range chat.edits {
				if text, ok := strings.CutPrefix(e, fmt.Sprintf("m%d: ", i+1)); ok {
					says = append(says, text)
				}
			}
			if len(says) != map[bool]int{true: 1}[m.over] && !m.of.unsaid {
				rt.Fatalf("after %s message %d of %v says %q, over %v", after, i+1, m.of, says, m.over)
			}
			if len(says) > 0 && (strings.HasPrefix(says[0], "Answered.") && !m.of.typed || strings.HasPrefix(says[0], "Done here") && !m.of.given) {
				rt.Fatalf("message %d of %v says %q, and no such answer was taken", i+1, m.of, says[0])
			}
		}
		waiting, kept := 0, chat.kept()
		for _, a := range book {
			if a.state == "up" || a.state == "ended" {
				waiting++
			}
			if !hasAsk(kept, a.ix) {
				rt.Fatalf("after %s the database has nothing of %v", after, a)
			}
		}
		if got := chat.manager.book.Waiting(chat.id).Asks; got != waiting {
			rt.Fatalf("after %s the chat has %d asks, want %d", after, got, waiting)
		}
		// What the database has of an asking is what was answered, and nothing that was refused.
		for _, k := range kept {
			a := all[slices.IndexFunc(all, func(a *asking) bool { return sameAsk(k, a.ix) })]
			if at := k.Step; a.booked && at != a.step && (at != a.step+1 || !last(a) || a.last == "" && !a.given) {
				rt.Fatalf("after %s the database has %v at step %d", after, a, at)
			}
			for i, q := range a.ix.Questions {
				got, has := k.Answers[q.Question]
				if want, given := a.answers[q.Question]; has && !(given && got == want) && !(i == a.step && got == a.last && got != "") || !has && i < a.step && a.booked {
					rt.Fatalf("after %s the database has %v answered %q, want %q", after, a, k.Answers, a.answers)
				}
			}
		}
	}
	names := []string{"ask", "ask", "ask", "press", "press", "press", "press", "press", "press", "typed", "typed", "typed", "typed", "typed", "typed", "end", "say", "away", "away", "back", "move on", "a day", "restart", "handover", "another channel saves"}
	for range rapid.IntRange(15, 50).Draw(rt, "steps") {
		chat.now = chat.now.Add(time.Second)
		chat.quiet = rapid.Bool().Draw(rt, "endings are said later")
		name := rapid.SampledFrom(names).Draw(rt, "step")
		steps[name]()
		check(name)
	}
	chat.quiet = false
	for len(events) > 0 {
		steps["say"]()
	}
	for _, a := range slices.Clone(book) {
		if a.state == "up" {
			endDuring(a, false)
			a.state = "ended"
			drop(a)
		}
	}
	check("the end")
	for _, m := range messages {
		if m.of.state == "away" {
			continue
		}
		for _, button := range (&asking{ix: m.of.ix, step: m.step}).buttons() {
			out, err := chat.manager.book.Press(ctx, chat.manager, assistantwire.ChannelPress{Channel: chat.id, MessageID: "m", Token: m.of.token, Button: button, Confirmed: true, Action: "act", OwnerGeneration: chat.owner})
			if got := out.Status; err != nil || got != "over" {
				rt.Fatalf("%s of %v once it is over: %s", button, m.of, got)
			}
		}
	}
	check("presses once all is over")
}

func TestRapidGroupAdmissionsCannotAnswerPrivateCard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		c := &bookChat{pressChat: newPressChat(permission("private")), id: channel.Feishu, owner: 2, owned: true}
		c.start(ctx)
		defer c.manager.stop()
		c.manager.AskInChannel(ctx, c.id, c.up[0])
		if !hasAsk(c.kept(), c.up[0]) {
			rt.Fatal("missing private card")
		}
		targets := map[string]string{}
		for seq := 1; seq <= 20; seq++ {
			who := rapid.IntRange(0, 3).Draw(rt, "chat")
			m := channel.Message{ID: fmt.Sprint(seq), ChatID: fmt.Sprint(who), ChatKind: channel.ChatKindGroup, Text: rapid.SampledFrom([]string{"yes", "/approve", "/new", "/stop", "1"}).Draw(rt, "message")}
			if who == 0 {
				m.ChatKind = channel.ChatKindDirect
				m.Text = "hello"
			} else if rapid.Bool().Draw(rt, "topic") {
				m.ChatKind = channel.ChatKindTopic
				m.TopicID = "same-topic-id"
			}
			a, err := c.manager.book.Admit(ctx, c.id, m, "", c.owner)
			if err != nil {
				rt.Fatal(err)
			}
			row, err := c.data.ChannelAdmission(ctx, int64(seq))
			if err != nil {
				rt.Fatal(err)
			}
			target := m.ChatID + "/" + m.TopicID
			if other, ok := targets[row.Topic]; ok && other != target {
				rt.Fatalf("%s crossed into %s", target, other)
			}
			if (who == 0) != (row.Topic == "") {
				rt.Fatalf("wrong private route %v %q", m, row.Topic)
			}
			targets[row.Topic] = target
			a.Deliver()
			if !hasAsk(c.kept(), c.up[0]) {
				rt.Fatal("group answered private card")
			}
		}
	})
}
