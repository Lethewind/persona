package orcahost

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What people rely on with the messages that wait in an Orca chat, held against random sequences of what they, the agent
// and Orca do, also in the middle of one of the bridge's calls, and with answers that get lost:
//
//  1. A message reaches the agent at most once, also when the app sends it again.
//  2. None is lost: each waits or went to the agent until somebody took it back, and an edit that takes one back hands
//     its words and pictures to the app. When an edit answers that nothing was done, nothing was. Only a stop of the
//     person's own, or Orca going away, keeps a message from the agent, one it was still starting with; sending that one
//     again does not answer as if it went.
//  3. One that was taken back never reaches the agent, also when the app sends it again.
//  4. An edit takes out the messages the app named and no other, and leaves the rest in the order it asked for; one of
//     what is there works. Send now sends the next one. A turn is stopped only for an agent that takes no message into it.
//  5. After the next read the row lists what waits, in order, and nothing the chat shows already. Where the chat is Orca's
//     journal, each message is in the list or in the chat, once.
//  6. The chat never reads finished, or as a turn to mark as read, while Orca works in it or is about to.
//  7. A delayed edit made on an old row (without expected_queue while the new row is still in flight within
//     orcaQueueSettle, or with expected_queue at any age) never removes, moves or changes a message the person did not
//     choose.
func TestRapidOrcaChatQueue(t *testing.T) {
	pause := orcaSteerPoll
	orcaSteerPoll = 0 // no send waits by the clock
	t.Cleanup(func() { orcaSteerPoll = pause })
	for _, session := range []string{orcaisotest.CodexID, orcaisotest.ChatID} { // Orca's journal, and Claude's transcript
		t.Run(session, func(t *testing.T) {
			o := orcaisotest.NewChats(t)
			rapid.Check(t, func(rt *rapid.T) {
				m := newQueueMachine(rt, t, o, session)
				rt.Repeat(map[string]func(*rapid.T){
					"":                   m.keepsItsWord,
					"send":               m.send,
					"send again":         m.sendAgain,
					"edit":               m.edit,
					"edit old row":       m.editOld,
					"send now":           m.sendNow,
					"stop":               m.stop,
					"read":               m.read,
					"read under way":     m.readUnderWay,
					"glance":             m.glance,
					"time passes":        m.pass,
					"turn ends":          func(*rapid.T) { m.turnEnds() },
					"turn ends (2)":      func(*rapid.T) { m.turnEnds() },
					"agent reads":        func(*rapid.T) { m.q.Arrive() },
					"turn asks the user": m.asks,
					"someone at the computer": func(t *rapid.T) {
						if act := m.atTheComputer(t); act != nil {
							act()
						}
					},
					"mail":         m.mail,
					"Orca restart": m.restart,
				})
				if bad := o.Fake.Invalid(); len(bad) > 0 {
					rt.Fatalf("Orca's schema refused %v", bad)
				}
			})
		})
	}
}

// queueMachine is one chat of the fake Orca behind a bridge, what people wrote in it, and what became of that as far as
// they were told.
type queueMachine struct {
	*testing.T
	q      *orcarttest.Queue
	fake   *orcarttest.Fake
	b      *Bridge
	app    *appRows
	claude bool
	takes  bool // Orca says that the agent takes a message into its turn
	unseen bool // somebody changed the queue of the chat at rest in Orca's window, which nothing tells the bridge
	orca   string
	id     string

	clockMu sync.Mutex
	clock   time.Time

	written  int
	sends    []map[string]any
	texts    []string        // every message, by its words
	accepted map[string]bool // …that Orca is known to have got
	back     map[string]bool // …that somebody took back
	stopped  map[string]bool // …that the person's own stop kept from the agent, or Orca's end
	pictures map[string]string
}

func newQueueMachine(rt *rapid.T, t *testing.T, o *orcaisotest.Chats, session string) *queueMachine {
	steering := rapid.SampledFrom([]string{orcart.SteerInject, orcart.SteerInject, orcart.SteerQueue, ""}).Draw(rt, "steering")
	m := &queueMachine{T: t, q: o.Queue(session, steering), fake: o.Fake, claude: session == orcaisotest.ChatID,
		takes: steering == orcart.SteerInject, orca: session, id: "p-" + session,
		clock:    time.UnixMilli(1795756224333),
		accepted: map[string]bool{}, back: map[string]bool{}, stopped: map[string]bool{},
		pictures: map[string]string{}}
	m.app = &appRows{now: m.now, id: m.id}
	o.Fake.Reset()
	o.ReadInOrca(rapid.Bool().Draw(rt, "read along in Orca"))
	if rapid.Bool().Draw(rt, "agent slow to read") {
		m.q.Slow()
	}
	if rapid.Bool().Draw(rt, "agent slow to start") {
		m.q.Hold()
	}
	if rapid.Bool().Draw(rt, "row behind") {
		m.q.Lag()
	}
	m.b = NewBridge(&orcart.Client{MetaPath: o.Fake.MetaPath}, nil, queueLocal{}, func(string, ...any) {})
	m.b.now = m.now
	m.b.peer = rpc.New("o", m.app)
	m.b.bots.at, m.b.tabsPoll, m.b.botsPoll = time.Now(), time.Hour, time.Hour // the chat alone, no bots
	m.read(rt)
	return m
}

func (m *queueMachine) now() time.Time {
	m.clockMu.Lock()
	defer m.clockMu.Unlock()
	return m.clock
}

func (m *queueMachine) advance(d time.Duration) {
	m.clockMu.Lock()
	m.clock = m.clock.Add(d)
	m.clockMu.Unlock()
}

func (m *queueMachine) pass(t *rapid.T) {
	d := rapid.SampledFrom([]time.Duration{
		250 * time.Millisecond,
		time.Second,
		orcaQueueSettle - time.Millisecond,
		orcaQueueSettle,
		orcaQueueRest,
	}).Draw(t, "passes")
	m.advance(d)
}

// queueLocal is as much of the node as the bridge needs for a chat's messages: a picture's data is its file here.
type queueLocal struct{ BridgeLocal }

func (queueLocal) StartPrefix() string                 { return "persona-" }
func (queueLocal) Preview(s string) string             { return s }
func (queueLocal) LauncherModelLimit() int             { return 10 }
func (queueLocal) PublishChats(map[string]string)      {}
func (queueLocal) PublishBotHomes(*BotHomes)           {}
func (queueLocal) BotsChanged(map[string]proto.BotRef) {}
func (queueLocal) BotQuestions() []orcawire.BotQuestion {
	return nil
}
func (queueLocal) KeepBotQuestions([]orcawire.BotQuestion) {}
func (queueLocal) NoteChat(e orcawire.BookEntry, _ time.Time) orcawire.BookEntry {
	e.Persona = "p-" + e.Orca
	return e
}
func (queueLocal) AppendClosed(rows []*orcawire.SessionRow, _ map[string]bool, _ map[string]string, _ map[string]bool, _ time.Time) []*orcawire.SessionRow {
	return rows
}
func (queueLocal) Images(images []proto.Image) (paths []string, err error) {
	for _, img := range images {
		paths = append(paths, img.Data)
	}
	return paths, nil
}
func (queueLocal) Pictures(paths []string) (images []proto.Image) {
	for _, p := range paths {
		images = append(images, proto.Image{Mime: "image/png", Data: p})
	}
	return images
}

// clientView is one waiting-list snapshot a client may hold: supersededAt is zero while it is still the latest row.
type clientView struct {
	queued       []string
	supersededAt time.Time
	outage       bool // true when this view ended because the chat disappeared (Orca restart)
}

// appRows are the rows the app was last told, and the earlier waiting lists a delayed client may still hold.
type appRows struct {
	mu    sync.Mutex
	now   func() time.Time
	id    string
	rows  []orcawire.SessionRow
	views []clientView
}

func (a *appRows) Write(line []byte) (int, error) {
	var push struct {
		Event  string `json:"event"`
		Params struct {
			Sessions []orcawire.SessionRow `json:"sessions"`
		} `json:"params"`
	}
	if json.Unmarshal(line, &push) == nil && push.Event == "runtime.sessions" {
		a.mu.Lock()
		a.rows = push.Params.Sessions
		var cur *orcawire.SessionRow
		for i := range a.rows {
			if string(a.rows[i].SessionID) == a.id {
				cur = &a.rows[i]
				break
			}
		}
		var next []string
		if cur != nil {
			next = slices.Clone(cur.Queued)
		}
		switch {
		case cur == nil:
			if len(a.views) > 0 && a.views[len(a.views)-1].supersededAt.IsZero() {
				a.views[len(a.views)-1].supersededAt = a.now()
				a.views[len(a.views)-1].outage = true
			}
		case len(a.views) == 0:
			a.views = append(a.views, clientView{queued: next})
		default:
			last := &a.views[len(a.views)-1]
			if !last.supersededAt.IsZero() {
				a.views = append(a.views, clientView{queued: next})
			} else if !slices.Equal(last.queued, next) {
				last.supersededAt = a.now()
				a.views = append(a.views, clientView{queued: next})
			}
		}
		a.mu.Unlock()
	}
	return len(line), nil
}

func (a *appRows) of(id string) *orcawire.SessionRow {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, row := range a.rows {
		if string(row.SessionID) == id {
			cp := row
			return &cp
		}
	}
	return nil
}

// settled reports whether an edit on the current row without expected_queue is guaranteed not to be blocked by the
// settle window: stated from the pushed row history alone, independent of production fields.
func (a *appRows) settled(now time.Time, window time.Duration, keep []int, cur []string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.views) == 0 {
		return false
	}
	for _, v := range a.views {
		if v.supersededAt.IsZero() || now.Sub(v.supersededAt) >= window {
			continue
		}
		if v.outage {
			return false
		}
		// Any non-prefix recent view means an index shifted/shrank recently.
		if len(v.queued) >= len(cur) || !slices.Equal(v.queued, cur[:len(v.queued)]) {
			return false
		}
		// A recent non-empty prefix view means an edit that omits the newest tail index could come from that older row,
		// but for one that takes the newest back alone: on the older row it would change nothing.
		if len(v.queued) > 0 && !slices.Contains(keep, len(cur)-1) && !(len(keep) == len(cur)-1 && slices.IsSorted(keep)) {
			return false
		}
	}
	return true
}

// staleViews returns earlier non-empty rows replaced within maxAge (0: any age, for edits with expected_queue).
func (a *appRows) staleViews(now time.Time, maxAge time.Duration) [][]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out [][]string
	for _, v := range a.views {
		if v.supersededAt.IsZero() || len(v.queued) == 0 {
			continue
		}
		if maxAge == 0 || now.Sub(v.supersededAt) < maxAge {
			out = append(out, slices.Clone(v.queued))
		}
	}
	return out
}

// words are messages without their pictures.
func words(messages []string) []string {
	out := []string{}
	for _, m := range messages {
		text, _, _ := strings.Cut(m, " /")
		out = append(out, text)
	}
	return out
}

// typed are the waiting messages people wrote, in order; reached those that went to the agent or are on their way.
func (m *queueMachine) typed() []string {
	return slices.DeleteFunc(words(m.q.Waiting()), func(s string) bool { return strings.HasPrefix(s, "mail") })
}
func (m *queueMachine) reached() []string { return append(words(m.q.Got()), words(m.q.Coming())...) }
func (m *queueMachine) stops() int        { return m.fake.Count("agentSession.cancel") }

// ask is a call of the app's. nothing: it failed and says that nothing was done.
func (m *queueMachine) ask(method string, params map[string]any, answer any) (nothing bool, err error) {
	raw, _ := json.Marshal(params)
	out, err := m.b.request(m.Context(), method, raw)
	m.q.Next(0, nil, false)
	if err != nil {
		var re *rpc.Error
		var data chatErrorData
		if errors.As(err, &re) {
			_ = json.Unmarshal(re.Data, &data)
		}
		return data.Delivered == "none" || re != nil && re.Code == "session_gone", err
	}
	raw, _ = json.Marshal(out)
	return false, json.Unmarshal(raw, answer)
}

// meanwhile has something happen in the middle of the next call, now and then: at the computer or with the agent right
// before one of the changes Orca is asked for, or to that change's answer.
func (m *queueMachine) meanwhile(t *rapid.T) (calm bool) {
	var act func()
	switch rapid.IntRange(0, 9).Draw(t, "meanwhile") {
	case 5:
		act = m.turnEnds
	case 6:
		act = m.q.Arrive
	case 7, 8:
		act = m.atTheComputer(t)
	case 9:
		act = func() { m.b.refresh(m.Context()) }
	}
	lost := rapid.IntRange(0, 7).Draw(t, "answer lost") == 7
	m.q.Next(rapid.IntRange(0, 2).Draw(t, "after so many changes"), act, lost)
	return act == nil && !lost
}

// keepsItsWord is what holds at any time: (1) to (3).
func (m *queueMachine) keepsItsWord(t *rapid.T) {
	reached, waits := m.reached(), words(m.q.Waiting())
	for _, text := range m.texts {
		went, wait := count(reached, text), count(waits, text)
		switch {
		case went+wait > 1:
			t.Fatalf("%q reached the agent %d times and waits %d times", text, went, wait)
		case (m.back[text] || m.stopped[text]) && went+wait > 0:
			t.Fatalf("%q was taken back or stopped, and is there", text)
		case m.accepted[text] && !m.back[text] && !m.stopped[text] && went+wait == 0:
			t.Fatalf("%q is lost", text)
		}
	}
}

func count(list []string, s string) (n int) {
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

func (m *queueMachine) write() (text string) {
	m.written++
	text = fmt.Sprintf("message %d", m.written)
	m.texts = append(m.texts, text)
	return text
}

func (m *queueMachine) send(t *rapid.T) {
	text := m.write()
	p := map[string]any{"session_id": m.id, "text": text, "client_msg_id": "c-" + text, "steer": rapid.Bool().Draw(t, "steer")}
	if rapid.IntRange(0, 2).Draw(t, "picture") == 0 {
		m.pictures[text] = "/pictures/" + strings.ReplaceAll(text, " ", "-") + ".png"
		p["images"] = []proto.Image{{Mime: "image/png", Data: m.pictures[text]}}
	}
	m.sends = append(m.sends, p)
	m.post(t, p)
}

func (m *queueMachine) sendAgain(t *rapid.T) {
	if len(m.sends) == 0 {
		t.Skip("nothing was sent")
	}
	m.post(t, rapid.SampledFrom(m.sends).Draw(t, "which"))
}

func (m *queueMachine) post(t *rapid.T, p map[string]any) {
	text, stops := p["text"].(string), m.stops()
	first := !slices.Contains(m.reached(), text) && !slices.Contains(m.typed(), text)
	mayWait := m.q.Asking() || !m.takes && len(m.q.Unread()) > 0 // what a message for the running turn waits for
	calm := m.meanwhile(t)
	var answer okResult
	if _, err := m.ask("session.send", p, &answer); err != nil {
		if calm && !first {
			t.Fatalf("%q is there, and sent again it answers %v", text, err)
		}
		return // the app says so, and may send it again
	}
	if m.accepted[text] = true; m.stopped[text] {
		t.Fatalf("%q, which a stop kept from the agent, answers as if it went", text)
	}
	if !calm {
		return
	}
	if waits := slices.Contains(m.typed(), text); answer.Queued != waits {
		t.Fatalf("%q answers queued %v, and waits: %v", text, answer.Queued, waits)
	}
	if first && !m.back[text] && p["steer"] == true && answer.Queued && !mayWait {
		t.Fatalf("%q, meant for the running turn, waits", text)
	}
	if m.stops() > stops && (m.takes || p["steer"] != true) {
		t.Fatalf("%q stopped the turn", text)
	}
}

func (m *queueMachine) edit(t *rapid.T) {
	row := m.app.of(m.id)
	list, order := row.Queued, []int{}
	for i := range list {
		order = append(order, i)
	}
	keep := []int{}
	if len(order) > 0 {
		keep = rapid.Permutation(order).Draw(t, "order")
		keep = keep[:rapid.IntRange(0, len(keep)).Draw(t, "kept")]
	}
	sense := rapid.IntRange(0, 9).Draw(t, "nonsense") > 0
	if !sense {
		keep = append(slices.Clone(keep), rapid.SampledFrom([]int{-1, 0, len(list)}).Draw(t, "index"))
		sense = len(slices.Compact(slices.Sorted(slices.Values(keep)))) == len(keep) && slices.Min(keep) >= 0 && slices.Max(keep) < len(list)
	}
	p := map[string]any{"session_id": m.id, "keep": keep}
	named := rapid.Bool().Draw(t, "names what it shows")
	if named {
		p["expected_queue"] = append([]string{}, list...)
	}
	fresh, settled, unread, before := m.fits(list), named || m.app.settled(m.now(), orcaQueueSettle, keep, list), words(m.q.Unread()), m.q.Waiting()
	calm := m.meanwhile(t)
	var was proto.QueueEdit
	nothing, err := m.ask("session.queue.edit", p, &was)
	late := false // it asks for one back that the agent was given
	for i, text := range list {
		late = late || !slices.Contains(keep, i) && slices.Contains(unread, text)
	}
	switch {
	case err != nil && calm && nothing && !slices.Equal(before, m.q.Waiting()):
		t.Fatalf("keep %v of %q answers that nothing was done (%v), and %q became %q", keep, list, err, before, m.q.Waiting())
	case err != nil && calm && fresh && settled && sense && !late && len(list) > 0:
		t.Fatalf("keep %v of %q, which is what is there, answers %v", keep, list, err)
	case err != nil:
		return // whatever it asked for is still there (keepsItsWord)
	case !sense || !slices.Equal(was.Queue, list):
		t.Fatalf("keep %v of %q answers %q", keep, list, was.Queue)
	}
	kept := []string{}
	for i, text := range list {
		if slices.Contains(keep, i) {
			continue
		}
		if slices.Contains(m.typed(), text) {
			t.Fatalf("keep %v of %q leaves %q waiting", keep, list, text)
		}
		if !slices.Contains(m.reached(), text) {
			m.back[text] = true
		}
		var got []proto.Image
		if was.Images != nil {
			got = was.Images[i]
		}
		if want := m.pictures[text]; want == "" && len(got) != 0 || want != "" && (len(got) != 1 || got[0].Data != want) {
			t.Fatalf("%q comes back with the pictures %v, not %q", text, got, want)
		}
	}
	for _, i := range keep {
		if slices.Contains(m.typed(), list[i]) {
			kept = append(kept, list[i])
		}
	}
	left := slices.DeleteFunc(m.typed(), func(s string) bool { return !slices.Contains(kept, s) })
	if calm && !slices.Equal(left, kept) {
		t.Fatalf("keep %v of %q leaves %q", keep, list, left)
	}
}

// editOld models a delayed client that still holds an earlier row and acts on its indexes: without expected_queue while
// the replacement row is still in flight (< settle window), or with expected_queue at any age. An edit made on an old
// row must never remove, move or change a message the person did not choose.
func (m *queueMachine) editOld(t *rapid.T) {
	withExpected := rapid.Bool().Draw(t, "stale names what it shows")
	maxAge := orcaQueueSettle
	if withExpected {
		maxAge = 0
	}
	views := m.app.staleViews(m.now(), maxAge)
	if len(views) == 0 {
		t.Skip("no stale row in flight")
	}
	old := rapid.SampledFrom(views).Draw(t, "old row")
	order := make([]int, len(old))
	for i := range old {
		order[i] = i
	}
	keep := rapid.Permutation(order).Draw(t, "stale order")
	keep = keep[:rapid.IntRange(0, len(keep)).Draw(t, "stale kept")]
	if slices.Equal(keep, order) {
		t.Skip("no app sends an edit that changes nothing")
	}
	p := map[string]any{"session_id": m.id, "keep": keep}
	if withExpected {
		p["expected_queue"] = append([]string{}, old...)
	}
	before := m.q.Waiting()
	calm := m.meanwhile(t)
	var was proto.QueueEdit
	nothing, err := m.ask("session.queue.edit", p, &was)
	if err != nil {
		if calm && nothing && !slices.Equal(before, m.q.Waiting()) {
			t.Fatalf("stale keep %v of %q answered nothing done (%v), and %q became %q", keep, old, err, before, m.q.Waiting())
		}
		return
	}
	// If the edit was accepted, the queue it acted on MUST have been the exact list the delayed client showed.
	if !slices.Equal(was.Queue, old) {
		t.Fatalf("stale edit keep %v of old row %q acted on different queue %q (expected_queue=%v)", keep, old, was.Queue, withExpected)
	}
	kept := []string{}
	for i, text := range old {
		if slices.Contains(keep, i) {
			continue
		}
		if slices.Contains(m.typed(), text) {
			t.Fatalf("stale keep %v of %q leaves %q waiting", keep, old, text)
		}
		if !slices.Contains(m.reached(), text) {
			m.back[text] = true
		}
	}
	for _, i := range keep {
		if slices.Contains(m.typed(), old[i]) {
			kept = append(kept, old[i])
		}
	}
	left := slices.DeleteFunc(m.typed(), func(s string) bool { return !slices.Contains(kept, s) })
	if calm && !slices.Equal(left, kept) {
		t.Fatalf("stale keep %v of %q leaves %q", keep, old, left)
	}
}

func (m *queueMachine) sendNow(t *rapid.T) {
	before, coming, asking, stops := m.typed(), len(m.q.Coming()), m.q.Asking(), m.stops()
	free := len(m.q.Unread()) == 0 // no message is on its way that a stop would keep from the agent
	calm := m.meanwhile(t)
	var answer queueReply
	_, err := m.ask("session.queue.send_now", map[string]any{"session_id": m.id}, &answer)
	if !calm {
		return
	}
	switch {
	case len(before) == 0 && (err == nil) != (coming > 0):
		t.Fatalf("with nothing waiting and %d on their way it answers %v", coming, err)
	case len(before) > 0 && (err == nil) == asking:
		t.Fatalf("with %q waiting, the user being asked: %v, it answers %v", before, asking, err)
	case err == nil && len(before) > 0 && (slices.Contains(m.typed(), before[0]) || !slices.Contains(m.reached(), before[0])):
		t.Fatalf("%q was next, and did not go", before[0])
	case err == nil && len(before) > 0 && free && slices.Contains(words(m.q.Behind()), before[0]):
		t.Fatalf("%q still waits for the turn to end", before[0])
	case err == nil && len(before) > 0 && !slices.Equal(m.typed(), before[1:]):
		t.Fatalf("%q was behind the next, and became %q", before[1:], m.typed())
	case m.stops() > stops && (m.takes || len(before) == 0):
		t.Fatal("it stopped the turn")
	}
}

func (m *queueMachine) stop(*rapid.T) {
	_, _ = m.ask("session.interrupt", map[string]any{"session_id": m.id}, &okResult{})
	m.wasStopped()
}

// wasStopped notes the messages that a stop of the person's own, or Orca's end, just kept from the agent.
func (m *queueMachine) wasStopped() {
	for _, text := range words(m.q.Cut()) {
		m.stopped[text] = true
	}
}

func (m *queueMachine) turnEnds() {
	if m.q.Working() {
		m.q.End()
	}
}

func (m *queueMachine) asks(t *rapid.T) {
	if !m.q.Working() || len(m.q.Coming()) > 0 {
		t.Skip("no turn to ask in")
	}
	m.q.Ask("request")
}

func (m *queueMachine) mail(t *rapid.T) {
	if !m.q.Working() {
		t.Skip("nothing to wait behind")
	}
	m.written++
	m.q.Mail(fmt.Sprintf("mail-%d", m.written), fmt.Sprintf("mail %d", m.written))
}

// atTheComputer is something a person does with the queue in Orca's own window (nil: nothing they could).
func (m *queueMachine) atTheComputer(t *rapid.T) func() {
	ids := m.q.IDs()
	switch act := rapid.IntRange(0, 2).Draw(t, "in Orca's window"); {
	case act == 0 && m.q.Working():
		text := m.write()
		return func() {
			m.q.Type("o-"+text, text)
			m.accepted[text] = true
		}
	case act == 1 && len(ids) > 0:
		i := rapid.IntRange(0, len(ids)-1).Draw(t, "takes out")
		id, text := ids[i], m.typed()[i]
		return func() {
			m.unseen = m.unseen || !m.q.Working()
			m.back[text] = m.q.Withdraw(id) || m.back[text]
		}
	case act == 2 && len(ids) > 1:
		i := rapid.IntRange(1, len(ids)-1).Draw(t, "puts first")
		id, first := ids[i], ids[0]
		return func() {
			m.unseen = m.unseen || !m.q.Working()
			m.q.Move(id, first)
		}
	}
	return nil
}

func (m *queueMachine) read(t *rapid.T) {
	var was []string
	if row := m.app.of(m.id); row != nil {
		was = row.Queued
	}
	if m.unseen {
		m.later()
	}
	m.b.refresh(m.Context())
	m.shows(t, was)
}

// later is orcaQueueRest later, when the queue of a chat at rest is read again.
func (m *queueMachine) later() {
	if q := m.b.queues[m.orca]; q != nil {
		q.readAt = q.readAt.Add(-orcaQueueRest)
	}
}

// glance is what the bridge does between two refreshes: at once after a change made in Persona, and now and then while a
// working chat holds messages.
func (m *queueMachine) glance(t *rapid.T) {
	row := m.app.of(m.id)
	was, holds := row.Queued, row.Status == proto.StatusWorking && len(row.Queued) > 0
	woken := false
	select {
	case <-m.b.wake:
		woken = true
	default:
	}
	if woken || m.b.queuesMoved(m.Context()) {
		m.b.refresh(m.Context())
		if !m.unseen {
			m.shows(t, was)
		}
	} else if holds && !m.fits(row.Queued) {
		t.Fatalf("it saw no change: the row lists %q, and %q wait", row.Queued, m.typed())
	}
}

// readUnderWay has the bridge read the chat while something is done with it in Persona: the read's answer, from before,
// comes in after. The row then says what is so all the same.
func (m *queueMachine) readUnderWay(t *rapid.T) {
	m.later()
	ready, release := m.fake.Hold("agentSession.history")
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.b.refresh(m.Context())
	}()
	select {
	case <-ready:
	case <-done: // it had nothing to read
		release()
		return
	}
	switch rapid.IntRange(0, 2).Draw(t, "meanwhile in Persona") {
	case 0:
		m.send(t)
	case 1:
		m.edit(t)
	case 2:
		m.sendNow(t)
	}
	release()
	<-done
	m.glance(t)
}

// away are the messages on their way to the agent that the chat does not show yet: Orca holds them, or, in Claude's own
// record, Claude has yet to read them.
func (m *queueMachine) away() []string {
	if m.claude {
		return words(m.q.Unread())
	}
	return words(m.q.Held())
}

// fits reports whether list is what a row should say now: some of those on their way that the chat does not show, then what
// waits.
func (m *queueMachine) fits(list []string) bool {
	waits, away := m.typed(), m.away()
	n := len(list) - len(waits)
	return n >= 0 && slices.Equal(list[n:], waits) && !slices.ContainsFunc(list[:n], func(s string) bool { return !slices.Contains(away, s) })
}

// once holds what the row lists against the chat, Orca's journal: each message is in one of them, once. In neither is one
// Orca holds that the row, listing was before, never had, and what nobody was told to be there.
func (m *queueMachine) once(t *rapid.T, listed, was []string) {
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if _, err := m.ask("session.items", map[string]any{"session_id": m.id, "turns": 1000}, &page); err != nil {
		t.Fatal(err)
	}
	shown := []string{}
	for _, it := range page.Items {
		shown = append(shown, it.Text)
	}
	away := m.away()
	for _, text := range m.texts {
		n := count(listed, text) + count(shown, text)
		if n > 1 || n == 0 && m.accepted[text] && !m.back[text] && (slices.Contains(was, text) || !slices.Contains(away, text)) {
			t.Fatalf("%q is there %d times: the row lists %q, the chat shows %q, Orca holds %q", text, n, listed, shown, away)
		}
	}
}

// shows is what holds right after a read (5, 6); was is what the row listed before.
func (m *queueMachine) shows(t *rapid.T, was []string) {
	row := m.app.of(m.id)
	if row == nil {
		t.Fatal("the chat is not listed")
	}
	m.unseen = false
	if !m.fits(row.Queued) {
		t.Fatalf("the row lists %q; %q wait, %q are on their way, %q the agent has", row.Queued, m.typed(), m.q.Coming(), m.q.Got())
	}
	for _, text := range was {
		if slices.Contains(m.away(), text) && !slices.Contains(row.Queued, text) {
			t.Fatalf("%q is neither listed nor in the chat", text)
		}
	}
	if !m.claude {
		m.once(t, row.Queued, was)
	}
	if works := m.q.Working(); works != (row.Status == proto.StatusWorking) || works && row.RuntimeReadTurn != "" {
		t.Fatalf("the row says %s, its turn to read is %q, and Orca works: %v", row.Status, row.RuntimeReadTurn, works)
	}
}

// restart is Orca going away and coming back: meanwhile the chat is not listed and nothing works, and afterwards its
// messages are where they were.
func (m *queueMachine) restart(t *rapid.T) {
	m.fake.Stop()
	back := false
	defer func() {
		if !back { // it failed meanwhile: the next check needs the fake again
			_ = m.fake.Start()
		}
	}()
	if rapid.Bool().Draw(t, "noticed") {
		m.b.refresh(m.Context())
		if m.app.of(m.id) != nil {
			t.Fatal("the chat is listed while Orca is away")
		}
	}
	text := m.write()
	p := map[string]any{"session_id": m.id, "text": text, "client_msg_id": "c-" + text, "keep": []int{}}
	for _, method := range []string{"session.queue.send_now", "session.queue.edit", "session.send"} {
		if _, err := m.ask(method, p, &struct{}{}); err == nil {
			t.Fatalf("%s works while Orca is away", method)
		}
	}
	m.sends = append(m.sends, p) // the app may send it again once Orca is back
	m.q.Restart()
	m.wasStopped()
	back = true
	if err := m.fake.Start(); err != nil {
		t.Fatal(err)
	}
	m.b.refresh(m.Context())
	m.shows(t, nil)
}
