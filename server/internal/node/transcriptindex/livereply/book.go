// Package livereply owns the live reply batches a CLI shows before its transcript has them, and their
// enable switches.
//
//persona:layer application
package livereply

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// displayInput is a MessageDisplay hook's raw JSON payload; the type is package-private so only the wire parser
// and the book see the exported JSON fields.
type displayInput struct {
	HookEventName string `json:"hook_event_name"`
	SessionID     string `json:"session_id"`
	PromptID      string `json:"prompt_id"`
	TurnID        string `json:"turn_id"`
	MessageID     string `json:"message_id"`
	Index         int    `json:"index"`
	Final         bool   `json:"final"`
	Delta         string `json:"delta"`
	AgentID       string `json:"agent_id"`
}

// DisplayEvent is the parsed MessageDisplay hook payload with no exported fields.
type DisplayEvent struct{ in displayInput }

// ParseDisplay parses a MessageDisplay hook payload.
func ParseDisplay(raw json.RawMessage) (DisplayEvent, bool) {
	var in displayInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return DisplayEvent{}, false
	}
	return DisplayEvent{in: in}, true
}

func (e DisplayEvent) HookEventName() string { return e.in.HookEventName }
func (e DisplayEvent) SessionID() string     { return e.in.SessionID }
func (e DisplayEvent) PromptID() string      { return e.in.PromptID }
func (e DisplayEvent) TurnID() string        { return e.in.TurnID }
func (e DisplayEvent) MessageID() string     { return e.in.MessageID }
func (e DisplayEvent) Index() int            { return e.in.Index }
func (e DisplayEvent) Final() bool           { return e.in.Final }
func (e DisplayEvent) Delta() string         { return e.in.Delta }
func (e DisplayEvent) AgentID() string       { return e.in.AgentID }

// Bounds of the live text.
var (
	// CheckEvery: how often a session with live text on the apps looks whether it should go (liveCheck).
	CheckEvery = 2 * time.Second
	// StopGrace: how long after a Stop the message it ended may stay live, for the transcript to be read.
	StopGrace = 2 * time.Second
	// liveQuietMost: a message with no batch for this long is not coming further (a claude killed mid-message that
	// the node cannot tell from one running a long tool).
	liveQuietMost = 30 * time.Minute
)

const (
	liveTextMost  = 1 << 20 // bytes of one message kept; batches past it are dropped
	liveAheadMost = 256     // batches held waiting for a missing one
	liveRemember  = 8       // replaced messages and ended turns remembered per session
	liveSessions  = 256     // sessions tracked; the quietest go first
)

// Book is each session's message on screen as its batches came, and what the hub was last told of it.
type Book struct {
	mu sync.Mutex
	m  map[string]*liveReply
	// off: the machine's setting is off (node.configure claude_live_replies false), so a start does not load the live
	// replies plugin; the zero value is on, as for an older hub that never says. Batches of a session started before
	// are still taken: its terminal pays for them anyway.
	off atomic.Bool
	// agyOff: the machine's live replies switch is off for Antigravity (node.configure live_replies {"agy": false},
	// #26900): its ACP stream is not forwarded and its rows carry no landed-step activity. The zero value is on, as for
	// an older hub that never says.
	agyOff atomic.Bool
}

type liveReply struct {
	// The message: its turn (Prompt, turn) and id, its text from the batches in order (next is the index of the next
	// one, last the index of the final one, -1 until it came), the batches that came ahead of a missing one, when its
	// first batch came (since: what the transcript writes after it is of its turn or later) and when the last came.
	Prompt, turn, msg string
	text              string
	next, last        int
	ahead             map[int]string
	since, at         time.Time
	// endedAt: a Stop ended the message's turn then (zero: it did not).
	endedAt time.Time
	// prev: the text of the message before it in the same turn (prevTurn), "" for none.
	prev, prevTurn string
	// gone: messages a newer one replaced or that ended; ended: turns a Stop ended. A batch of either is late and dropped.
	gone, ended []string
	shown       string      // what the hub Has (session.delta), "" for nothing
	check       *time.Timer // liveCheck while shown
}

// final: all of the message's batches were taken.
func (r *liveReply) final() bool { return r.last >= 0 && r.next > r.last }

// endLocked ends the message on screen: a late batch of it is dropped. keep: the turn goes on, and its text is the
// message before the next one's (prev); otherwise the turn is over and nothing of it is kept.
func (r *liveReply) endLocked(keep bool) {
	if r.msg != "" {
		r.gone = remember(r.gone, r.msg)
		if keep && r.text != "" {
			r.prev, r.prevTurn = r.text, r.turn
		}
	}
	if !keep {
		r.prev, r.prevTurn = "", ""
	}
	r.Prompt, r.turn, r.msg, r.text, r.next, r.last, r.ahead = "", "", "", "", 0, -1, nil
	r.since, r.endedAt = time.Time{}, time.Time{}
}

func (l *Book) entry(id string, now time.Time) *liveReply {
	if l.m == nil {
		l.m = map[string]*liveReply{}
	}
	r := l.m[id]
	if r == nil {
		if len(l.m) >= liveSessions {
			var quiet string
			for k, v := range l.m {
				if v.shown == "" && (quiet == "" || v.at.Before(l.m[quiet].at)) {
					quiet = k
				}
			}
			if quiet != "" {
				delete(l.m, quiet)
			}
		}
		r = &liveReply{at: now, last: -1}
		l.m[id] = r
	}
	return r
}

// remember appends v to a bounded list of ids.
func remember(list []string, v string) []string {
	if v == "" || slices.Contains(list, v) {
		return list
	}
	list = append(list, v)
	if len(list) > liveRemember {
		list = list[len(list)-liveRemember:]
	}
	return list
}

// Take adds a batch; it says whether the text changed (it grew, or a new message replaced one with words). A batch of
// a message that ended or of a turn a Stop ended, and one already taken, change nothing.
func (l *Book) Take(in DisplayEvent, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.entry(in.in.SessionID, now)
	if slices.Contains(r.gone, in.in.MessageID) || in.in.TurnID != "" && slices.Contains(r.ended, in.in.TurnID) {
		return false
	}
	replaced := false
	if r.msg != in.in.MessageID {
		replaced = r.text != ""
		r.endLocked(true)
		r.Prompt, r.turn, r.msg, r.since = in.in.PromptID, in.in.TurnID, in.in.MessageID, now
		if r.prevTurn != in.in.TurnID {
			r.prev, r.prevTurn = "", ""
		}
	}
	if _, seen := r.ahead[in.in.Index]; seen || in.in.Index < r.next || len(r.ahead) >= liveAheadMost {
		return replaced
	}
	if r.ahead == nil {
		r.ahead = map[int]string{}
	}
	r.ahead[in.in.Index] = in.in.Delta
	if in.in.Final {
		r.last = in.in.Index
	}
	r.at = now
	grew := false
	for {
		d, ok := r.ahead[r.next]
		if !ok {
			break
		}
		delete(r.ahead, r.next)
		r.next++
		if d != "" && len(r.text)+len(d) <= liveTextMost {
			r.text += d
			grew = true
		}
	}
	return grew || replaced
}

// LiveView is what showLive weighs of a session's message.
type LiveView struct {
	msg, text, prev string
	since           time.Time
	final           bool
}

// Msg is the displayed message id.
func (v LiveView) Msg() string { return v.msg }

// Text is the live text kept for the message.
func (v LiveView) Text() string { return v.text }

// Prev is the message text before this one in the turn.
func (v LiveView) Prev() string { return v.prev }

// Since is when the message's first batch arrived.
func (v LiveView) Since() time.Time { return v.since }

// Final reports whether the final batch arrived.
func (v LiveView) Final() bool { return v.final }

// View is the session's message, the zero value when there is none.
func (l *Book) View(id string) LiveView {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.m[id]; r != nil && r.msg != "" {
		return LiveView{msg: r.msg, text: r.text, prev: r.prev, since: r.since, final: r.final()}
	}
	return LiveView{}
}

// Has says whether the session Has a message, live text on the apps, or a turn under way that had one.
func (l *Book) Has(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	return r != nil && (r.msg != "" || r.shown != "" || r.prev != "")
}

// Show records want as what the hub Has, and says whether that is news.
func (l *Book) Show(id, want string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	if r == nil {
		if want == "" {
			return false
		}
		r = l.entry(id, time.Now())
	}
	if r.shown == want {
		return false
	}
	r.shown = want
	return true
}

// Drop ends the session's message msg ("" for whichever) as endLocked does.
func (l *Book) Drop(id, msg string, keep bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.m[id]; r != nil && (msg == "" || r.msg == msg) {
		r.endLocked(keep)
	}
}

// Prompt is a UserPromptSubmit: the turn before is over, and so is a message of it (not one of this Prompt's own,
// should its hook come late).
func (l *Book) Prompt(id, Prompt string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.m[id]; r != nil && (r.msg == "" || Prompt == "" || r.Prompt != Prompt) {
		r.endLocked(false)
	}
}

// Stop is a Stop of the turn of Prompt ("" for whichever): the message on screen gets no more batches, and goes once
// StopGrace Has passed (liveCheck), by when the transcript Has it.
func (l *Book) Stop(id, Prompt string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	if r != nil && r.msg == "" {
		r.prev, r.prevTurn = "", "" // the turn is over: its messages are no next one's
	}
	if r == nil || r.msg == "" || Prompt != "" && r.Prompt != "" && r.Prompt != Prompt {
		return
	}
	r.ended = remember(r.ended, r.turn)
	if r.endedAt.IsZero() {
		r.endedAt = now
	}
}

// Due says whether the session's message should go now: its turn ended StopGrace ago, it Has been quiet for
// liveQuietMost, or its claude is gone.
func (l *Book) Due(id string, now time.Time, agentGone bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	if r == nil || r.msg == "" {
		return false
	}
	return agentGone || !r.endedAt.IsZero() && now.Sub(r.endedAt) >= StopGrace || now.Sub(r.at) >= liveQuietMost
}

// Arm starts the session's liveCheck unless it runs; Disarm says it ran.
func (l *Book) Arm(id string, f func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.m[id]; r != nil && r.check == nil {
		r.check = time.AfterFunc(CheckEvery, f)
	}
}

func (l *Book) Disarm(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.m[id]; r != nil {
		r.check = nil
	}
}

// Forget drops what the session Has once there is nothing on the apps, no message and no turn under way that had one.
func (l *Book) Forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.m[id]; r != nil && r.msg == "" && r.shown == "" && r.prev == "" && r.check == nil {
		delete(l.m, id)
	}
}

// Idle: nothing on the apps and no Stop to clear after: liveCheck can Stop.
func (l *Book) Idle(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.m[id]
	return r == nil || r.shown == "" && r.endedAt.IsZero()
}

// Exchange is the transcript's items from the message that opened the Exchange under way on (a Prompt of the user's,
// or a background task waking the agent), as the node Has read them; without that message when it is further back than
// a page.
func Exchange(f *transcript.File) []proto.Item {
	items, _, _ := f.PageTurns(0, 1, 400)
	for i := len(items) - 1; i >= 0; i-- {
		if opensExchange(items[i]) {
			return items[i:]
		}
	}
	return items
}

func opensExchange(it proto.Item) bool {
	return it.Wake || it.Role == "user" && it.Kind == proto.KindText && !it.Queued
}

// TurnOver: the transcript shows the turn a message belongs to over, written after its first batch came (since): the
// Exchange opened after it, or a turn ended in it since (turn_duration, an interrupt: Esc fires no Stop, a model error
// that ended the turn: StopFailure, not Stop). What came before since is the turn before's (a new Prompt's line can be
// read after its first batch).
func TurnOver(ex []proto.Item, since time.Time) bool {
	for _, it := range ex {
		if it.TS.After(since) && (opensExchange(it) || endsTurn(it)) {
			return true
		}
	}
	return false
}

func endsTurn(it proto.Item) bool {
	switch {
	case it.TurnDuration != nil:
		return true
	case it.Role == "assistant" && it.Kind == proto.KindText:
		return assistantwire.CutOff(it.Text) // "API Error: …", Claude Code's answer when the model call failed
	case it.Role == "system" && it.Kind == proto.KindNotice:
		t := strings.TrimSpace(it.Text)
		return t == transcript.InterruptedNotice || strings.HasPrefix(t, transcript.APIErrorPrefix) && !strings.HasSuffix(t, transcript.APIRetrying)
	}
	return false
}

// Landed is an agent's words as the transcript Has them. size: a cut item's whole length in bytes (pages and pushes
// carry long text cut, text holding only its start), 0 for a whole one.
type Landed struct {
	text string
	size int
}

// NewLanded builds a transcript word run; size is the cut item's whole length in bytes (0 for a whole item).
func NewLanded(text string, size int) Landed { return Landed{text: text, size: size} }

// Text is the words as the transcript has them.
func (w Landed) Text() string { return w.text }

// Size is the cut item's whole length in bytes.
func (w Landed) Size() int { return w.size }

// MessageWords are the agent's words in an Exchange, one list per API message, oldest first: the text items of each run
// of the agent's lines. A message's lines are written together; what comes between two (a tool's result, a message
// typed meanwhile, a compaction) is not the agent's.
func MessageWords(ex []proto.Item) [][]Landed {
	var out [][]Landed
	open := false
	for _, it := range ex {
		switch {
		case it.Role != "assistant":
			open = false
		case it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "":
			if !open {
				out, open = append(out, nil), true
			}
			out[len(out)-1] = append(out[len(out)-1], landedItem(it))
		}
	}
	return out
}

// landedItem is an item's words, without the line a cut one ends in.
func landedItem(it proto.Item) Landed {
	if it.FullSize == 0 {
		return Landed{text: it.Text}
	}
	t := it.Text
	if i := strings.LastIndex(t, "\n…"); i >= 0 {
		t = t[:i]
	}
	return Landed{text: t, size: it.FullSize}
}

const liveSpace = " \t\r\n"

// Unlanded is what of a live message the transcript does not have yet ("" for nothing), and over: a later message's
// words came after its own, so it is done. The live text is the message's lines as Claude showed them, the transcript's
// items its text blocks, word for word the same (measured). Its words are the newest message's (words) that begin like
// it, unless prev (the turn's message before it) Begins alike and Has no earlier words of its own: that one lands
// first. What is left after them is as it came (as it came while nothing Landed): the apps match it to the item that
// replaces it by its start (iOS ChatStore, Android ChatRealtimeState, web lib/live-text.ts).
func Unlanded(text string, words [][]Landed, prev string) (rest string, over bool) {
	mine := -1
	for i := len(words) - 1; i >= 0 && mine < 0; i-- {
		if Begins(words[i], text) {
			mine = i
		}
	}
	if mine >= 0 && prev != "" && Begins(words[mine], prev) &&
		!slices.ContainsFunc(words[:mine], func(w []Landed) bool { return Begins(w, prev) }) {
		mine = -1 // the message before Begins alike and lands first: these are its words
	}
	switch {
	case mine < 0:
		return liveRest(text), false
	case mine < len(words)-1:
		return "", true
	}
	return trimLanded(text, words[mine]), false
}

// Begins: a message's words begin like s, which is their start, or they are its.
func Begins(words []Landed, s string) bool {
	if len(words) == 0 {
		return false
	}
	t := strings.TrimSpace(words[0].text)
	body := strings.TrimLeft(s, liveSpace)
	if t == "" || strings.TrimSpace(body) == "" {
		return false
	}
	return strings.HasPrefix(t, strings.TrimRight(body, liveSpace)) || strings.HasPrefix(body, t) && (words[0].size > 0 || wordEnd(body, t))
}

// wordEnd: t, a start of body, ends where a word does: body goes on with a space or nothing, or t ends in punctuation
// ("OK" is not the start of "OK, the tests pass", "Done." is the first block of "Done.Next block").
func wordEnd(body, t string) bool {
	if len(body) == len(t) {
		return true
	}
	next, _ := utf8.DecodeRuneInString(body[len(t):])
	last, _ := utf8.DecodeLastRuneInString(t)
	return unicode.IsSpace(next) || unicode.IsPunct(last)
}

// trimLanded takes a message's Landed words off the start of its live text, block by block.
func trimLanded(text string, words []Landed) string {
	s := text
	for _, w := range words {
		t := strings.TrimSpace(w.text)
		if t == "" {
			continue
		}
		body := strings.TrimLeft(s, liveSpace)
		if strings.HasPrefix(t, strings.TrimRight(body, liveSpace)) {
			return ""
		}
		if !strings.HasPrefix(body, t) {
			break
		}
		n := len(t)
		if w.size > 0 { // a cut item holds all of its block: size bytes, less the space it Begins with
			n = w.size - (len(w.text) - len(strings.TrimLeft(w.text, liveSpace)))
			for n < len(body) && !utf8.RuneStart(body[n]) {
				n++
			}
			if n >= len(body) {
				return ""
			}
		} else if !wordEnd(body, t) {
			break
		}
		s = strings.TrimLeft(body[n:], liveSpace)
	}
	return liveRest(s)
}

// liveRest is s, or "" when nothing but space is left of it.
func liveRest(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return s
}

// Off reports whether Claude Code live replies are disabled by the machine setting.
func (b *Book) Off() bool { return b.off.Load() }

// SetOff sets the Claude Code live-replies switch and returns its previous value.
func (b *Book) SetOff(on bool) bool { return b.off.Swap(on) }

// AgyOff reports whether Antigravity live activity forwarding is disabled.
func (b *Book) AgyOff() bool { return b.agyOff.Load() }

// SetAgyOff sets the Antigravity live-replies switch and returns its previous value.
func (b *Book) SetAgyOff(on bool) bool { return b.agyOff.Swap(on) }
