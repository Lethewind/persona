package voice

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	proto "github.com/nwverse/persona-extensions/extensions/voice/internal/hubapi"
)

// fakeHub is the Persona hub's API as the voice extension uses it (docs/assistant/voice.md "Extension calls to hub"): the main conversation
// and its transcript, sends, the sessions list, the items pages and /full, the machines, and the extension event
// agent.changed telling the plugins' links what changes, as the hub does (nwverse/persona#17894: a conversation's
// state, its cards, its turn's end; never its lines). A message the main conversation takes is worked on for work,
// then answered with reply(text) and a turn_duration line, unless the test drives the conversation itself (manual).
type fakeHub struct {
	t  *testing.T
	mu sync.Mutex

	main      string // the main conversation ("" none yet: starting one makes main1)
	sessions  map[string]*fakeSession
	sent      []sentMsg
	delivered map[string]bool
	full      map[string]string // item id -> its whole text (a page cuts it)

	reply    func(text string) string       // the main conversation's answer (nil: a fixed Chinese line, "a meeting at 3 pm tomorrow")
	onSend   func(m sentMsg) (int, string)  // answers a send instead of taking it (status 0: take it)
	manual   bool                           // a message is put in the transcript and left there: the test answers it
	work     time.Duration                  // how long a turn works (0: 50 ms)
	delay    time.Duration                  // how long a send takes
	pageAt   int                            // items per after_seq page (0: all)
	noEvents bool                           // no agent.changed is sent (a hub before it, or the events lost)
	cut      bool                           // a send's connection is dropped before the hub answers
	toSeq    func(sid string, last int) int // what turns=1 says is the last line (nil: the last item's)
	// links are the plugins' links agent.changed goes to (testPlugin attaches them); told is the state of each
	// conversation the last event told of; events are the events sent.
	links  []*hubLink
	told   map[string]string
	events []map[string]any
	// others are the requests to any route but those above (method and path): a scoped token is refused them.
	others []string
	looks  int // GET /api/v1/sessions?machine_id= (a run's check, or a send's look first)
	// onLook runs as GET /api/v1/sessions?machine_id= is asked, onRead as an after_seq page is, before they answer
	// (unlocked).
	onLook, onRead func()
	onPageSent     func(string, []proto.Item) // observes the after_seq response snapshot; called with mu held

	cards      []proto.Interaction // GET /api/v1/interactions
	interrupts []string            // the sessions POST …/interrupt stopped
	offline    bool                // the machine is not connected
	// resolved are the cards POST /api/v1/interactions/{id}/resolve answered; onResolve answers one instead (status
	// 0: take it; below 0: the connection drops with no answer).
	resolved  []resolvedCard
	onResolve func(id string) (int, string)
	// onInterrupt runs as POST …/interrupt stops sid, before it answers (unlocked).
	onInterrupt func(sid string)
	// triage is the session triage's switches (GET /api/v1/agents/triage; nil: an older hub, 404); stopLag how long an
	// interrupted conversation is still listed as working (the hub answers once the agent got its Esc).
	triage  *triageSwitches
	stopLag time.Duration
	// style is what GET /api/v1/style/resolve answers (nil: an older hub, 404), styleStatus its failure instead (0:
	// none), styleReads the queries it was asked.
	style       *toneStyle
	styleStatus int
	styleReads  []string
	styleHold   chan struct{} // non-nil: a read waits until it is closed
}

type resolvedCard struct {
	ID  string
	Res proto.Resolution
}

type fakeSession struct {
	id         string
	assistant  bool
	status     string
	pending    int
	background int
	turnError  string
	items      []proto.Item
	look       func(s *proto.Session) // what else the list says of it (an agent's title, its activity…)
	// What the hub says of where its last turn stands (#3503): its error's kind and code, its triaged work state, its
	// activity, and when its state and the session last changed.
	errKind, errCode, activity string
	work                       *proto.WorkState
	updated, since             time.Time
}

type sentMsg struct {
	Session, Text, ID string
	ClearDraft        string
	Dismiss           bool
}

func newFakeHub(t *testing.T) *fakeHub {
	return &fakeHub{t: t, main: "main1", sessions: map[string]*fakeSession{"main1": {id: "main1", assistant: true, status: "idle"}},
		delivered: map[string]bool{}, full: map[string]string{}, told: map[string]string{}}
}

// fakeHubs are the fake hubs by their server's address: testPlugin attaches a plugin's link to its hub's events.
var fakeHubs sync.Map

// attach has the hub tell l of what changes (agent.changed).
func (h *fakeHub) attach(l *hubLink) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.links = append(h.links, l)
}

func (h *fakeHub) server(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/kb-search", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"hits": []map[string]string{{"path": "people/x.md", "line": "x likes " + r.URL.Query().Get("q")}}})
	})
	mux.HandleFunc("GET /api/v1/assistant", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"machine_id": "m", "main": h.main})
	})
	mux.HandleFunc("POST /api/v1/assistant/conversations", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Prompt string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		h.mu.Lock()
		h.main = "main1"
		h.sessions["main1"] = &fakeSession{id: "main1", assistant: true, status: "working"}
		h.mu.Unlock()
		h.take(sentMsg{Session: "main1", Text: in.Prompt})
		_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{"machine_id": "m", "session_id": "main1", "assistant": true}})
	})
	mux.HandleFunc("POST /api/v1/sessions/m/{sid}/messages", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text          string `json:"text"`
			ClientMsgID   string `json:"client_msg_id"`
			ClearDraft    string `json:"clear_draft"`
			DismissNotice bool   `json:"dismiss_notice"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		m := sentMsg{Session: r.PathValue("sid"), Text: in.Text, ID: in.ClientMsgID, ClearDraft: in.ClearDraft, Dismiss: in.DismissNotice}
		h.mu.Lock()
		delay, onSend, cut := h.delay, h.onSend, h.cut
		h.mu.Unlock()
		time.Sleep(delay)
		if cut { // it got there, and the connection dropped before the answer (a redeploy)
			h.mu.Lock()
			h.sent = append(h.sent, m)
			h.mu.Unlock()
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		if onSend != nil {
			if status, body := onSend(m); status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
				return
			}
		}
		h.mu.Lock()
		again := h.delivered[m.ID]
		h.delivered[m.ID] = true
		h.mu.Unlock()
		if !again { // the hub sends an id once: the same one again answers 200 and does nothing
			h.take(m)
		}
		_, _ = io.WriteString(w, `{}`)
	})
	mux.HandleFunc("GET /api/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("machine_id") {
			h.mu.Lock()
			h.looks++
			onLook := h.onLook
			h.mu.Unlock()
			if onLook != nil {
				onLook()
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": h.list()})
	})
	mux.HandleFunc("GET /api/v1/machines", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		online := !h.offline
		h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"machines": []proto.Machine{{ID: "m", Name: "工作站", Online: online}}})
	})
	mux.HandleFunc("GET /api/v1/interactions", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"interactions": append([]proto.Interaction{}, h.cards...)})
	})
	mux.HandleFunc("POST /api/v1/interactions/{id}/resolve", func(w http.ResponseWriter, r *http.Request) {
		var res proto.Resolution
		_ = json.NewDecoder(r.Body).Decode(&res)
		id := r.PathValue("id")
		h.mu.Lock()
		onResolve := h.onResolve
		h.mu.Unlock()
		if onResolve != nil {
			if status, body := onResolve(id); status < 0 {
				if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
					_ = conn.Close()
				}
				return
			} else if status != 0 {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
				return
			}
		}
		h.mu.Lock()
		sid, ok := h.takeCardLocked(id)
		if !ok {
			h.mu.Unlock()
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, `{"error":"no longer pending"}`)
			return
		}
		h.resolved = append(h.resolved, resolvedCard{ID: id, Res: res})
		h.notifyLocked(sid, false)
		h.mu.Unlock()
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	mux.HandleFunc("POST /api/v1/sessions/m/{sid}/interrupt", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.interrupts = append(h.interrupts, r.PathValue("sid"))
		onInterrupt, lag := h.onInterrupt, h.stopLag
		h.mu.Unlock()
		sid := r.PathValue("sid")
		if onInterrupt != nil {
			onInterrupt(sid)
		}
		if lag == 0 {
			h.status(sid, "idle")
		} else {
			time.AfterFunc(lag, func() { h.status(sid, "idle") })
		}
		_, _ = io.WriteString(w, `{}`)
	})
	mux.HandleFunc("GET /api/v1/style/resolve", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.styleReads = append(h.styleReads, r.URL.RawQuery)
		style, status, hold := h.style, h.styleStatus, h.styleHold
		h.mu.Unlock()
		if hold != nil {
			<-hold
			h.mu.Lock()
			style = h.style
			h.mu.Unlock()
		}
		switch {
		case status != 0:
			http.Error(w, `{"error":"tone cards are unavailable"}`, status)
		case style == nil:
			http.NotFound(w, r)
		default:
			_ = json.NewEncoder(w).Encode(style)
		}
	})
	mux.HandleFunc("GET /api/v1/agents/triage", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		sw := h.triage
		h.mu.Unlock()
		if sw == nil {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(sw)
	})
	mux.HandleFunc("GET /api/v1/sessions/m/{sid}/items", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		onRead := h.onRead
		h.mu.Unlock()
		if onRead != nil && r.URL.Query().Has("after_seq") {
			onRead()
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		s := h.sessions[r.PathValue("sid")]
		if s == nil {
			http.Error(w, `{"error":"no such session"}`, http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		last := 0
		if n := len(s.items); n > 0 {
			last = s.items[n-1].Seq
		}
		if !q.Has("after_seq") { // turns=n: the last n exchanges
			to := last
			if h.toSeq != nil {
				to = h.toSeq(s.id, last)
			}
			turns, _ := strconv.Atoi(q.Get("turns"))
			from := len(s.items)
			for n := 0; from > 0 && n < turns; {
				from--
				if it := s.items[from]; it.Role == "user" && it.Kind == proto.KindText {
					n++
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": append([]proto.Item{}, s.items[from:]...), "to_seq": to})
			return
		}
		after, _ := strconv.Atoi(q.Get("after_seq"))
		var page []proto.Item
		more := false
		for _, it := range s.items {
			if it.Seq <= after {
				continue
			}
			if h.pageAt > 0 && len(page) == h.pageAt {
				more = true
				break
			}
			page = append(page, it)
		}
		to := max(last, after)
		if more {
			to = page[len(page)-1].Seq
		}
		err := json.NewEncoder(w).Encode(map[string]any{"items": page, "more_after": more, "to_seq": to})
		if err == nil && h.onPageSent != nil {
			h.onPageSent(s.id, page)
		}
	})
	mux.HandleFunc("GET /api/v1/sessions/m/{sid}/items/{iid}/full", func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, it := range h.sessions[r.PathValue("sid")].items {
			if it.ID == r.PathValue("iid") {
				if full, ok := h.full[it.ID]; ok {
					it.Text, it.FullSize = full, 0
				}
				_ = json.NewEncoder(w).Encode(it)
				return
			}
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		// None of the routes the program calls: the package's token opens no other (TestRoutesClosedToExtensionTokens in
		// the hub), so it is noted for the tests to fail on. Not a Persona node's probe of a new local port (GET /,
		// User-Agent persona-ports, server/internal/node/ports.go) on a machine that runs one: the program sends none.
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.UserAgent() == "persona-ports" {
			http.NotFound(w, r)
			return
		}
		h.mu.Lock()
		h.others = append(h.others, r.Method+" "+r.URL.Path)
		h.mu.Unlock()
		http.Error(w, `{"error":"permission denied","code":"permission_denied"}`, http.StatusForbidden)
	})
	srv := httptest.NewServer(mux)
	fakeHubs.Store(srv.URL, h)
	t.Cleanup(func() {
		srv.Close()
		fakeHubs.Delete(srv.URL)
	})
	return srv
}

func (h *fakeHub) list() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.listLocked()
}

func (h *fakeHub) listLocked() []proto.Session {
	out := []proto.Session{}
	ids := make([]string, 0, len(h.sessions))
	for id := range h.sessions {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := h.sessions[id]
		ps := proto.Session{MachineID: "m", SessionID: s.id, Assistant: s.assistant, Status: s.status, State: s.status,
			PendingInteractions: s.pending, TurnError: s.turnError, Rev: int64(len(s.items)), TurnErrorKind: s.errKind,
			TurnErrorCode: s.errCode, Work: s.work, Activity: s.activity, UpdatedAt: s.updated, StateSince: s.since}
		for range s.background {
			ps.Background = append(ps.Background, proto.BackgroundTask{})
		}
		if n := len(s.items); n > 0 {
			ps.LastText = clipRunes(s.items[n-1].Text, 200)
		}
		if s.look != nil {
			s.look(&ps)
		}
		out = append(out, ps)
	}
	return out
}

// take puts a message into its conversation and, unless manual, works on it and answers in the background. The
// message is in the transcript before it counts as sent (waitSent): a test that answers it by hand cannot get its
// answer in ahead of it, which no hub does (#6068).
func (h *fakeHub) take(m sentMsg) {
	h.add(m.Session, proto.Item{Role: "user", Kind: proto.KindText, Text: m.Text, ClientMsgID: m.ID})
	h.mu.Lock()
	h.sent = append(h.sent, m)
	manual := h.manual
	h.mu.Unlock()
	if !manual {
		go h.answer(m)
	}
}

// answer works on a message taken and answers it.
func (h *fakeHub) answer(m sentMsg) {
	h.mu.Lock()
	work, reply := h.work, h.reply
	h.mu.Unlock()
	if work == 0 {
		work = 50 * time.Millisecond
	}
	answer := "明天下午三点有会"
	if reply != nil {
		answer = reply(m.Text)
	}
	h.status(m.Session, "working")
	time.Sleep(work)
	h.add(m.Session, proto.Item{Role: "assistant", Kind: proto.KindText, Text: answer})
	h.end(m.Session)
}

// add appends items to a conversation's transcript. Its lines are not told of (agent.changed carries none); a
// turn_duration line is the turn's end, which the hub tells of (its Stop hook: ended).
func (h *fakeHub) add(sid string, items ...proto.Item) {
	h.mu.Lock()
	s := h.sessions[sid]
	for i := range items {
		n := len(s.items) + 1
		if len(s.items) > 0 {
			n = s.items[len(s.items)-1].Seq + 1
		}
		items[i].Seq = n
		if items[i].ID == "" {
			items[i].ID = fmt.Sprintf("%s#%d", sid, n)
		}
		s.items = append(s.items, items[i])
	}
	if slices.ContainsFunc(items, func(it proto.Item) bool { return it.TurnDuration != nil }) {
		h.notifyLocked(sid, true)
	}
	h.mu.Unlock()
}

// end ends a turn: its turn_duration line, and the conversation idle.
func (h *fakeHub) end(sid string) {
	h.add(sid, proto.Item{Role: "system", Kind: "turn_duration", TurnDuration: &proto.TurnDuration{DurationMS: 50, Source: "claude_turn_duration"}})
	h.status(sid, "idle")
}

func (h *fakeHub) status(sid, status string) {
	h.edit(sid, func(s *fakeSession) { s.status = status })
}

// edit changes a conversation; the hub tells of every conversation whose state changed (ended when it left working).
func (h *fakeHub) edit(sid string, f func(s *fakeSession)) {
	h.mu.Lock()
	f(h.sessions[sid])
	for _, s := range h.listLocked() {
		state := agentState(&s)
		was, seen := h.told[s.SessionID]
		if seen && was == state {
			continue
		}
		h.told[s.SessionID] = state
		h.notifyLocked(s.SessionID, seen && strings.HasPrefix(was, `["working"`) && s.Status != "working")
	}
	h.mu.Unlock()
}

// agentState is what of a conversation's state the hub tells a change of (nwverse/persona#17894's broadcastSessions:
// its status, state, starting, cards waiting, turn error, the triage's phase and its background tasks).
func agentState(s *proto.Session) string {
	phase := ""
	if s.Work != nil {
		phase = string(s.Work.Phase)
	}
	b, _ := json.Marshal([]any{s.Status, s.State, s.Starting, s.PendingInteractions, s.TurnError, phase, len(s.Background)})
	return string(b)
}

// notifyLocked tells the plugins' links that conversation sid changed (agent.changed), as the hub's extension event
// does: its computer, its id, ended when its turn ended. Nothing with noEvents.
func (h *fakeHub) notifyLocked(sid string, ended bool) {
	ev := map[string]any{"machine_id": "m", "session_id": sid}
	if ended {
		ev["ended"] = true
	}
	h.events = append(h.events, ev)
	if h.noEvents {
		return
	}
	b, _ := json.Marshal(ev)
	for _, l := range h.links {
		l.agentChanged(b)
	}
}

// takeCardLocked takes card id down, and says whose conversation it was.
func (h *fakeHub) takeCardLocked(id string) (sid string, ok bool) {
	i := slices.IndexFunc(h.cards, func(ix proto.Interaction) bool { return ix.ID == id })
	if i < 0 {
		return "", false
	}
	sid = h.cards[i].SessionID
	h.cards = slices.Delete(h.cards, i, i+1)
	return sid, true
}

// eventsOf are the agent.changed events of sid sent so far.
func (h *fakeHub) eventsOf(sid string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, ev := range h.events {
		if ev["session_id"] == sid {
			out = append(out, ev)
		}
	}
	return out
}

// raise puts a card up, and the hub tells of its conversation.
func (h *fakeHub) raise(ix proto.Interaction) {
	if ix.CreatedAt.IsZero() {
		ix.CreatedAt = time.Now()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.cards = append(h.cards, ix)
	h.notifyLocked(ix.SessionID, false)
}

// answerOnScreen takes a card down as the app's answer does, and the hub tells of its conversation.
func (h *fakeHub) answerOnScreen(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sid, ok := h.takeCardLocked(id); ok {
		h.notifyLocked(sid, false)
	}
}

// resolutions are the cards answered through the hub so far.
func (h *fakeHub) resolutions() []resolvedCard {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.resolved)
}

// lookCount is how many times a conversation was looked up.
func (h *fakeHub) lookCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.looks
}

func (h *fakeHub) messages() []sentMsg {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]sentMsg(nil), h.sent...)
}

// waitSent waits for the n-th message the conversations got.
func (h *fakeHub) waitSent(n int) sentMsg {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if msgs := h.messages(); len(msgs) >= n {
			return msgs[n-1]
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("the hub never got message %d (it has %d)", n, len(h.messages()))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// subscribed waits until a plugin's link follows sid (a conversation of the call watches it).
func (h *fakeHub) subscribed(sid string) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.mu.Lock()
		links := slices.Clone(h.links)
		h.mu.Unlock()
		ok := false
		for _, l := range links {
			ok = ok || l.watched(linkKey{"m", sid})
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("nobody subscribed to %s", sid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func isVoiceID(id string) bool {
	rest, ok := strings.CutPrefix(id, "voice-")
	return ok && len(rest) == 16 && strings.Trim(rest, "0123456789abcdef") == ""
}

// otherRoutes are the requests to routes the voice program does not call (others).
func (h *fakeHub) otherRoutes() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.others)
}

// following says whether a plugin's link follows sid now.
func (h *fakeHub) following(sid string) bool {
	h.mu.Lock()
	links := slices.Clone(h.links)
	h.mu.Unlock()
	for _, l := range links {
		if l.watched(linkKey{"m", sid}) {
			return true
		}
	}
	return false
}
