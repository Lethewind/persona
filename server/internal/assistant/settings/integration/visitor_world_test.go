package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/larkxdm"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// visitorHub is the owner's hub for the visitor tests: the fleet's computers (fleetTestHub) whose nodes start a new
// conversation under the id asked for and an Agent under the id a Claude start asks for (else their own), list it
// from then on (one under an id the test makes them pick: once it has answered) and answer; the owner's notes and knowledge base in its hello; the apps' answers the tests give.
type visitorHub struct {
	*fleetTestHub
	vmu     sync.Mutex
	at      time.Time
	n       int
	apps    map[[2]string]func(json.RawMessage) (any, error)
	starts  []map[string]any // the Agents' session.start params
	stopped []string         // the sessions it was asked to stop
	sent    int              // answers to the visitor (channels.send)
	// during is what happens on a computer while a start (method) of session is under way, before it answers;
	// answer is its answer then (nil: the session); pick is the id it gives a start that asked for id.
	during func(method, session string)
	answer func(method, session string) error
	pick   func(id string) string
	// extra are launchers the hub's settings add to server's (Settings › Models).
	extra []assistantwire.ConfiguredLauncher
	// nodes answer the nodes' other methods the tests give; unlisted are sessions a start answered under an id of the
	// node's own (pick), which it lists only once the start has answered (last, listed), unless early: before.
	nodes    map[string]func(p map[string]any) (any, error)
	unlisted []proto.Session
	early    bool
	taken    func() // a credential's sign-out reached the devices (busDevices.Event): the hub's events before it were taken
}

func newVisitorHub(at time.Time) *visitorHub {
	h := &visitorHub{fleetTestHub: newFleetTestHub(false,
		assistant.Device{ID: "server", Name: "server", Home: "/home/u", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
		assistant.Device{ID: "box", Name: "box", Home: "/home/u", Online: true, Reachable: true, ClaudeVersion: "2.1.0"}),
		at: at, apps: map[[2]string]func(json.RawMessage) (any, error){}}
	h.whole = map[string]bool{"server": true, "box": true} // their nodes sent their lists whole since they connected
	h.list("server", proto.Session{SessionID: "agent-1", MachineID: "server", Title: "Agent", Agent: "claude", Cwd: "/home/u/work", Status: proto.StatusIdle})
	h.list("box")
	for _, a := range platformtest.VisitorApps() {
		h.apps[[2]string{a.App, a.Method}] = a.Answer
	}
	h.apps[[2]string{assistant.AppChannels, assistant.ChannelsSend}] = func(json.RawMessage) (any, error) {
		h.vmu.Lock()
		defer h.vmu.Unlock()
		h.sent++
		return map[string]any{"ok": true}, nil
	}
	h.apps[[2]string{assistant.AppConnectors, assistant.ConnectorsSnapshots}] = func(json.RawMessage) (any, error) {
		return map[string]any{"snapshots": []any{platformtest.VisitorLiveState(at)}}, nil
	}
	return h
}

// list adds sessions to what machine's node lists (under both of the fakes' locks: either reads it).
func (h *visitorHub) list(machine string, sessions ...proto.Session) {
	h.fleetTestHub.mu.Lock()
	h.trustSettingsTestHub.mu.Lock()
	h.sessions[machine] = append(h.sessions[machine], sessions...)
	h.trustSettingsTestHub.mu.Unlock()
	h.fleetTestHub.mu.Unlock()
}

// app answers the hub's app call app.method with answer from now on.
func (h *visitorHub) app(app, method string, answer func(json.RawMessage) (any, error)) {
	h.vmu.Lock()
	defer h.vmu.Unlock()
	h.apps[[2]string{app, method}] = answer
}

// node answers the nodes' method with answer from now on.
func (h *visitorHub) node(method string, answer func(p map[string]any) (any, error)) {
	h.vmu.Lock()
	defer h.vmu.Unlock()
	if h.nodes == nil {
		h.nodes = map[string]func(map[string]any) (any, error){}
	}
	h.nodes[method] = answer
}

// on sets what the nodes do while a start is under way, and how it answers (nil: as usual).
func (h *visitorHub) on(during func(method, session string), answer func(method, session string) error) {
	h.vmu.Lock()
	defer h.vmu.Unlock()
	h.during, h.answer = during, answer
}

func (h *visitorHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.fleetTestHub.Hello(ctx)
	dispatch := true // Agents may hand work to another computer
	hello.KB, hello.OwnerNotes, hello.Agents.Dispatch.Enabled = &assistant.KBSettings{RemoteFolders: []assistantwire.KBRemoteFolder{{Name: "notes",
		Machine: "server", KnowledgeFolder: devicewire.KnowledgeFolder{Path: "/home/u/notes"}}}}, "OWNER-NOTES-PRIVATE", &dispatch // a folder of the owner's
	h.vmu.Lock()
	if len(h.extra) > 0 {
		hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{"server": slices.Clone(h.extra)}
	}
	h.vmu.Unlock()
	return hello, err
}

func (h *visitorHub) AppCall(ctx context.Context, c assistant.AppCall) (json.RawMessage, error) {
	h.vmu.Lock()
	answer := h.apps[[2]string{c.AppID, c.Method}]
	h.vmu.Unlock()
	if answer == nil {
		return h.fleetTestHub.AppCall(ctx, c)
	}
	out, err := answer(c.Params)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func (h *visitorHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	var p map[string]any
	_ = json.Unmarshal(call.Params, &p)
	asked, _ := p["new_session_id"].(string)
	switch {
	case call.Method == assistant.DeviceAssistantSend && p["session_id"] == nil:
	case call.Method == assistant.DeviceSessionStart:
		asked, _ = p["session_id"].(string)
	case call.Method == assistant.DeviceSessionItems: // and a new message asking for what is started next
		h.vmu.Lock()
		ask := proto.Item{ID: fmt.Sprint("ask-", h.n), Seq: 10 + h.n, Role: "user", Kind: proto.KindText, Text: "Please see to it.", TS: h.at}
		h.vmu.Unlock()
		return json.Marshal(map[string]any{"items": append(platformtest.VisitorTranscript(h.at), ask)})
	case call.Method == assistantwire.DeviceAssistantGuestPrepare:
		return json.RawMessage(`{"cwd":"/home/u/.persona/guest"}`), nil
	case call.Method == devicewire.KnowledgeRead: // what the owner's folder has
		return json.Marshal(devicewire.KnowledgeReadResult{Text: "FOLDER-PRIVATE plans"})
	case call.Method == "session.stop":
		h.vmu.Lock()
		h.stopped = append(h.stopped, fmt.Sprint(p["session_id"]))
		h.vmu.Unlock()
		return json.RawMessage(`{}`), nil
	default:
		h.vmu.Lock()
		node := h.nodes[call.Method]
		h.vmu.Unlock()
		if node == nil {
			return h.fleetTestHub.DeviceCall(ctx, call)
		}
		out, err := node(p)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}
	h.vmu.Lock()
	h.n++
	id := cmp.Or(asked, fmt.Sprint("s", h.n))
	picked := h.pick != nil && h.pick(id) != id
	if picked {
		id = h.pick(id)
	}
	conversation, during, answer, early := call.Method == assistant.DeviceAssistantSend, h.during, h.answer, h.early
	if !conversation {
		h.starts = append(h.starts, p)
	}
	h.vmu.Unlock()
	cwd, _ := p["cwd"].(string)
	sess := proto.Session{SessionID: id, MachineID: call.Device, Cwd: cmp.Or(cwd, "/home/u/.persona/assistant"), Assistant: conversation,
		Agent: map[bool]string{false: "claude"}[conversation], Launcher: map[bool]string{false: "claude"}[conversation], Status: proto.StatusIdle, UpdatedAt: h.at}
	h.vmu.Lock()
	if picked && !early {
		h.unlisted = append(h.unlisted, sess)
	}
	h.vmu.Unlock()
	if !picked || early {
		h.list(call.Device, sess)
	}
	if during != nil {
		during(call.Method, id)
	}
	if answer != nil {
		if err := answer(call.Method, id); err != nil {
			return nil, err
		}
	}
	if conversation {
		return json.Marshal(map[string]any{"session_id": id})
	}
	return json.Marshal(map[string]any{"session": sess})
}

// agentStarts are the Agents' session.start params so far.
func (h *visitorHub) agentStarts() []map[string]any {
	h.vmu.Lock()
	defer h.vmu.Unlock()
	return slices.Clone(h.starts)
}

// listed says whether the node on machine lists session (once the starts under way have answered).
func (h *visitorHub) listed(machine, session string) bool {
	h.settle()
	h.fleetTestHub.mu.Lock()
	defer h.fleetTestHub.mu.Unlock()
	return slices.ContainsFunc(h.sessions[machine], func(s proto.Session) bool { return s.SessionID == session })
}

// last is the session the node on machine listed last (once the starts under way have answered).
func (h *visitorHub) last(machine string) string {
	h.settle()
	h.fleetTestHub.mu.Lock()
	defer h.fleetTestHub.mu.Unlock()
	return h.sessions[machine][len(h.sessions[machine])-1].SessionID
}

// settle lists the sessions starts answered under ids of the nodes' own, but for one the node lists already.
func (h *visitorHub) settle() {
	h.vmu.Lock()
	unlisted := h.unlisted
	h.unlisted = nil
	h.vmu.Unlock()
	for _, sess := range unlisted {
		h.fleetTestHub.mu.Lock()
		known := slices.ContainsFunc(h.sessions[sess.MachineID], func(s proto.Session) bool { return s.SessionID == sess.SessionID })
		h.fleetTestHub.mu.Unlock()
		if !known {
			h.list(sess.MachineID, sess)
		}
	}
}

// visitorWorld is the owner's assistant over real Postgres with their private data seeded (platformtest): their main
// conversation, their Lark chat and an Agent of theirs, a Lark /agent conversation and what it opened, an Inbox one,
// and a private-DM visitor's full session, what it opened and the Agent it started, and a guest of the read-only tier,
// each started as larkx starts them (the visitor's record in larkx's book, then the start).
type visitorWorld struct {
	t                                                                    *testing.T
	hub                                                                  *visitorHub
	db                                                                   *db.DB
	ext                                                                  *platformtest.VisitorExt
	at                                                                   time.Time
	s                                                                    *assistant.Service
	full, readOnly, child, lark, larkChild, inbox, chat, agent, ownAgent string
	// devices are the manager's connections to the computers when not the fleet's own (nil: fleetTestDevices); bus is
	// the hub when the assistant reaches it over the bus (nil: hub).
	devices func() assistant.Devices
	bus     assistant.Hub
}

func newVisitorWorld(t *testing.T) *visitorWorld {
	ctx, at := t.Context(), time.Now().UTC().Truncate(time.Second)
	w := &visitorWorld{t: t, hub: newVisitorHub(at), db: moduleSettingsStore(t), ext: &platformtest.VisitorExt{}, at: at}
	platformtest.SeedVisitorStore(t, w.db, at)
	notes, book := true, map[string]map[string]any{}
	must(t, w.db.PutSetting(ctx, settings.ProfileKey, assistant.Settings{MachineID: "server", Main: "owner-main", AgentNotesDispatch: &notes,
		Rulebooks: []assistantwire.RulebookConfig{{Slug: "private-rules", Title: "Rules"}}}))
	for _, sender := range []string{"ou_full", "ou_ro"} { // what larkx's book says of the DMs from them
		book[sender+"/oc_"+sender] = map[string]any{"key": sender + "/oc_" + sender, "chat_id": "oc_" + sender, "sender_id": sender,
			"machine_id": "server", "session_id": "visit-" + sender, "request_id": "req_" + sender, "state": "asked", "started": true, "mode": "auto",
			"review": "rules", "full_session": sender == "ou_full", "readonly_tools": sender == "ou_ro", "at": at, "expires_at": at.Add(time.Hour)}
	}
	must(t, w.db.PutSetting(ctx, "assistant.larkx_dm_sessions", book))
	w.s = w.service(w.db)
	w.serve(http.MethodPost, "/api/v1/tasks/todo_visitor/links", assistantwire.TaskLinkInput{Kind: "doc", ExternalRef: "d1", Role: "reference",
		Label: "LINK-PRIVATE", URL: "https://example.com/private"})
	start := func(p assistant.StartParams) string {
		p.Text, p.MachineID = "hi", "server"
		sess, err := w.s.Start(ctx, p)
		must(t, err)
		return sess.SessionID
	}
	start(assistant.StartParams{NewSessionID: "owner-main", Main: true, Origin: assistant.OriginUser})
	w.lark = start(assistant.StartParams{NewSessionID: "lark-agent", Origin: assistant.OriginLarkAgent, OriginRef: "oc_group"})
	w.inbox = start(assistant.StartParams{NewSessionID: "inbox-twin", Origin: assistant.OriginInbox, OriginRef: "ibx_1"})
	w.chat = start(assistant.StartParams{NewSessionID: "owner-lark-chat", Origin: assistant.OriginChannel, OriginRef: "larkx"})
	w.full, w.readOnly = w.visit("ou_full", true), w.visit("ou_ro", false)
	if out, refused := w.on("owner", "owner-main", true).Call("notify_user", `{"title":"NOTIF-PRIVATE","body":"for the owner"}`); refused {
		t.Fatalf("notify_user: %s", out)
	}
	w.ownAgent, w.larkChild = w.open("owner-main", "agent_start"), w.open(w.lark, "conversation_new")
	w.child, w.agent = w.open(w.full, "conversation_new"), w.open(w.full, "agent_start")
	return w
}

// visit is the conversation a DM from allowlisted sender starts, as larkx starts it once its book notes it: its full
// session (full), or its guest of the read-only tier.
func (w *visitorWorld) visit(sender string, full bool) string {
	id, key := "visit-"+sender, sender+"/oc_"+sender
	p := assistant.StartParams{Text: "How is the project?", MachineID: "server", NewSessionID: id, Origin: assistant.OriginChannel, OriginRef: "larkx"}
	if full {
		p.Visitor, p.DMVisitor = true, id
	} else {
		p.GuestTools, p.GuestLarkxDM, p.Purpose = larkxdm.StartToolNames(true, nil), key, models.PurposeLarkxGuest
	}
	sess, err := w.s.Start(w.t.Context(), p)
	must(w.t, err)
	return sess.SessionID
}

// open is what session's call of tool (conversation_new or agent_start) started.
func (w *visitorWorld) open(session, tool string) string {
	w.hub.vmu.Lock()
	w.hub.n++
	args := fmt.Sprintf(`{"text":"look into part %d of the project"}`, w.hub.n)
	if tool == "agent_start" {
		args = fmt.Sprintf(`{"machine":"server","cwd":"/home/u/work/part%d","prompt":"build part %d of the project"}`, w.hub.n, w.hub.n)
	}
	w.hub.vmu.Unlock()
	if out, refused := w.on(session, session, true).Call(tool, args); refused {
		w.t.Fatalf("%s %s: %s", session, tool, out)
	}
	return w.hub.last("server")
}

// service is the assistant over store, with the owner's knowledge base: a second one on the same store is a restart.
func (w *visitorWorld) service(store assistant.Store) *assistant.Service {
	if database, ok := store.(*db.DB); ok {
		store = repositorystore.New(database)
	}
	dir := w.t.TempDir()
	st, err := kb.NewStore(dir)
	must(w.t, err)
	platformtest.SeedVisitorKB(w.t, &kb.Engine{Store: st}, w.at)
	platformtest.SeedVisitorAgentNotes(w.t, dir)
	must(w.t, st.PutProject(&kb.Project{Slug: "visitor-proj", Name: "Visitor project", Status: "active", Dirs: []string{"server:/home/u/work"}}))
	var ended atomic.Bool // its background work may log once the test is over
	var hub assistant.Hub = w.hub
	var devices assistant.Devices = &fleetTestDevices{hub: w.hub.fleetTestHub}
	if w.bus != nil {
		hub = w.bus
	}
	if w.devices != nil {
		devices = w.devices()
	}
	s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, KB: &knowledge.Options{Dir: dir},
		Devices: devices, Trust: &fleetTestTrust{}, Logf: func(format string, args ...any) {
			if !ended.Load() {
				w.t.Logf(format, args...)
			}
		}})
	s.SetExtensions(w.ext)
	w.t.Cleanup(func() { ended.Store(true); s.Close() })
	return s
}

// restart is the hub's restart over store (the origins, larkx's books, the custody and to-dos are read back from it).
func (w *visitorWorld) restart(store assistant.Store) {
	w.s.Close()
	w.s = w.service(store)
}

// on is session (a conversation's, assistant, or an Agent's) as its computer reaches the hub: mcp.call and mcp.tools.
func (w *visitorWorld) on(who, session string, assistant bool) platformtest.VisitorConversation {
	return platformtest.On(w.t, func(ctx context.Context, m, method string, p json.RawMessage) (any, bool, error) {
		return w.s.NodeRequest(ctx, m, method, p)
	}, who, session, assistant)
}

// context is what session's turns and its recovery after compaction get.
func (w *visitorWorld) context(session string) string {
	got := w.s.Context(w.t.Context(), assistant.ContextParams{MachineID: "server", SessionID: session, RecoveryID: "r1", Query: "everything"})
	return got.Text + got.Recovery
}

// serve is the answer to the owner's app's request (a full device's).
func (w *visitorWorld) serve(method, path string, body any) []byte {
	w.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequestWithContext(w.t.Context(), method, path, strings.NewReader(string(raw)))
	r.Header.Set(assistant.RoleHeader, "full")
	r.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
	rec := httptest.NewRecorder()
	w.s.ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		w.t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

// run runs scheduled task id now, as the app's Run now does: the conversation the run started.
func (w *visitorWorld) run(id string) string {
	w.t.Helper()
	var run struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(w.serve(http.MethodPost, "/api/v1/assistant/tasks/"+id+"/run", nil), &run); err != nil || run.SessionID == "" {
		w.t.Fatalf("run %s: %+v %v", id, run, err)
	}
	return run.SessionID
}

// followUp is the id of the follow-up session scheduled with args (a new conversation's, an hour on, by default).
func (w *visitorWorld) followUp(session, args string) (string, string) {
	w.t.Helper()
	at := time.Now().Add(time.Hour).Format(time.RFC3339)
	out, refused := w.on(session, session, true).Call("schedule_followup", strings.Replace(args, "{", `{"at":"`+at+`","new_conversation":true,`, 1))
	for _, word := range strings.Fields(out) {
		if strings.HasPrefix(word, "fu_") && !refused {
			return strings.TrimRight(word, ".,;:"), out
		}
	}
	return "", out
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// A private-DM visitor's conversations and Agents read like outward ones and have only what they keep: none of the
// owner's surfaces or own life in their context, also after a restart and when where they came from is lost in part or
// cannot be read. The owner, Lark /agent (and what it opened) and the Inbox keep what they had.
func TestVisitorConversationsReadLikeOutwardOnes(t *testing.T) {
	w := newVisitorWorld(t)
	check := func(t *testing.T) {
		platformtest.VisitorBoundary{Ext: w.ext, Visitors: []platformtest.VisitorConversation{w.on("full session", w.full, true), w.on("its child", w.child, true)},
			Agents: []platformtest.VisitorConversation{w.on("its Agent", w.agent, false)}, OwnerAgent: w.on("owner's Agent", w.ownAgent, false),
			Guest: w.on("read-only guest", w.readOnly, true), Owner: w.on("owner", "owner-main", true), Lark: w.on("Lark /agent", w.lark, true),
			LarkChild: w.on("what Lark /agent opened", w.larkChild, true), Inbox: w.on("Inbox", w.inbox, true), Chat: w.on("owner's Lark chat", w.chat, true)}.Check(t)
		platformtest.CheckVisitorContext(t, w.context, "owner-main", w.full, w.child)
	}
	t.Run("before restart", check)
	t.Run("visitor keeps", func(t *testing.T) {
		platformtest.CheckVisitorKeeps(t, w.on("full session", w.full, true), larkxdm.ReplyTool, func() int {
			w.hub.vmu.Lock()
			defer w.hub.vmu.Unlock()
			return w.hub.sent
		})
		if p := w.hub.agentStarts(); len(p) != 2 || !strings.Contains(fmt.Sprint(p[0]["prompt"]), "AGENT-NOTE-PRIVATE") || strings.Contains(fmt.Sprint(p[1]["prompt"]), "AGENT-NOTE-PRIVATE") {
			t.Errorf("the owner's Agent notes reach the visitor's Agent, or not the owner's:\n%v", p)
		}
		if id, out := w.followUp(w.full, `{"prompt":"check again"}`); id == "" {
			t.Errorf("the visitor's follow-up: %s", out)
		} else {
			w.on("its scheduled run", w.run(id), true).CheckClosed(t, w.ext)
		}
	})
	w.restart(w.db)
	t.Run("after restart", check)
	t.Run("where it came from lost or unreadable", func(t *testing.T) {
		platformtest.LoseVisitorMarks(t, w.db, "assistant.origins", w.child)
		w.restart(w.db)
		w.on("its child, its marks lost", w.child, true).CheckClosed(t, w.ext)
		w.restart(&platformtest.FailingSettings{DB: w.db, Unreadable: []string{"assistant.origins", "assistant.larkx_dm_sessions"}})
		for _, c := range []platformtest.VisitorConversation{w.on("full session, books unreadable", w.full, true), w.on("its Agent, books unreadable", w.agent, false)} {
			if out, refused := c.Call("mail_list", `{}`); !refused {
				t.Errorf("%s ran mail_list: %s", c.Who, out)
			}
		}
		w.restart(&platformtest.FailingSettings{DB: w.db, Unwritable: []string{"assistant.origins"}})
		last := w.hub.last("server")
		if out, refused := w.on("full session", w.full, true).Call("conversation_new", `{"text":"again"}`); !refused || w.hub.last("server") != last {
			t.Errorf("a conversation the visitor's opened started without its origin noted: %s", out)
		}
	})
}
