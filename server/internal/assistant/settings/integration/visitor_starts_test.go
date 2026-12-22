package integration_test

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// oldNode is the fleet's devices where machine old runs a node from before nodeproto.StartSessionID: it does not say
// it takes the session id the hub gives a start; the others do.
type oldNode struct {
	*fleetTestDevices
	old string
}

func (d oldNode) NodeAnnounced(machine, capability string) bool {
	return capability == nodeproto.StartSessionID && machine != d.old
}

// closeTodos marks done every to-do whose origin or title is one of these.
func (w *visitorWorld) closeTodos(of ...string) {
	w.t.Helper()
	todos, err := w.db.ListTodos(w.t.Context())
	must(w.t, err)
	for _, row := range todos {
		if slices.Contains(of, row.Origin) || slices.Contains(of, row.Title) {
			done := true
			_, err := w.db.UpdateTodo(w.t.Context(), row.ID, nil, nil, &done, time.Now().UTC())
			must(w.t, err)
		}
	}
}

// picking makes the computers answer a start under an id of their own, not the one the hub gave (off: as asked).
func (w *visitorWorld) picking(on bool) {
	w.hub.vmu.Lock()
	defer w.hub.vmu.Unlock()
	w.hub.pick = nil
	if on {
		w.hub.pick = func(id string) string { return "picked-" + id }
	}
}

// A visitor's conversations and Agents start only where they run under the session id the hub gives them, kept as
// theirs before the computer is asked: not in Claude's desktop app, on a runtime's launcher or in a runtime engine,
// nor on a node that does not say it takes the id. One a node answers under another id is kept as theirs too, or
// stopped and not started; a conversation whose origin cannot be noted once it answers is not started. The owner's
// starts are not held to any of it.
func TestVisitorStartsRunOnlyUnderTheHubsID(t *testing.T) {
	w := newVisitorWorld(t)
	full, owner := w.on("full session", w.full, true), w.on("owner", "owner-main", true)
	w.hub.vmu.Lock()
	w.hub.extra = []assistantwire.ConfiguredLauncher{{Launcher: proto.Launcher{Name: models.ClaudeDesktopLauncher, Source: proto.SourceClaudeDesktop, Agent: "claude"}},
		{Launcher: proto.Launcher{Name: "paseo-claude", Source: "paseo", Agent: "claude"}}}
	w.hub.vmu.Unlock()
	w.restart(w.db) // the launchers the hub lists for server now
	refused := func(t *testing.T, machine, how string) {
		t.Helper()
		starts := len(w.hub.agentStarts())
		out, refused := full.Call("agent_start", `{"machine":"`+machine+`","cwd":"/home/u/work/elsewhere","prompt":"build it",`+how+`}`)
		if !refused || !strings.Contains(out, "picks its own") || len(w.hub.agentStarts()) != starts {
			t.Errorf("a visitor's Agent on %s with %s: %s", machine, how, out)
		}
		if out, _ := owner.Call("agent_start", `{"machine":"`+machine+`","cwd":"/home/u/work/elsewhere","prompt":"build it",`+how+`}`); strings.Contains(out, "picks its own") {
			t.Errorf("the owner's Agent on %s with %s: %s", machine, how, out)
		}
	}
	t.Run("where the id is not taken", func(t *testing.T) {
		for _, how := range []string{`"launcher":"claude-desktop"`, `"launcher":"paseo-claude"`, `"launcher":"claude","host":"paseo"`} {
			refused(t, "server", how)
		}
	})
	t.Run("on a node that does not say it takes it", func(t *testing.T) {
		w.devices = func() assistant.Devices { return oldNode{&fleetTestDevices{hub: w.hub.fleetTestHub}, "box"} }
		w.restart(w.db)
		defer func() { w.devices = nil; w.restart(w.db) }()
		refused(t, "box", `"launcher":"claude"`)
		w.open(w.full, "agent_start") // on server, whose node takes it
	})
	t.Run("an answer under another id", func(t *testing.T) {
		w.restart(noCustody{w.db})
		w.picking(true)
		agent, conversation := w.open(w.full, "agent_start"), w.open(w.full, "conversation_new")
		w.picking(false)
		if !strings.HasPrefix(agent, "picked-") || !strings.HasPrefix(conversation, "picked-") {
			t.Fatalf("the computers answered %s and %s", agent, conversation)
		}
		w.closeTodos(w.full)
		w.restart(w.db)
		for _, c := range []struct {
			id        string
			assistant bool
		}{{agent, false}, {conversation, true}} {
			if s := w.on("what answered under another id", c.id, c.assistant); !refusedMail(w, s) {
				t.Errorf("%s %s ran mail_list", s.Who, c.id)
			}
		}
	})
	t.Run("an answer under another id that cannot be kept", func(t *testing.T) {
		book := &toggled{DB: w.db, keys: []string{"assistant.larkx_dm_visitor_starts"}}
		w.restart(book)
		w.picking(true)
		w.hub.on(func(string, string) { book.unsaved.Store(true) }, nil)
		out, refused := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/stopped","prompt":"build it"}`)
		w.hub.on(nil, nil)
		w.picking(false)
		book.unsaved.Store(false)
		w.hub.vmu.Lock()
		stopped := slices.Clone(w.hub.stopped)
		w.hub.vmu.Unlock()
		if picked := w.hub.last("server"); !refused || !slices.Contains(stopped, picked) {
			t.Errorf("a visitor's Agent answered as %s, which could not be kept, was not stopped (refused %v, stopped %v): %s", picked, refused, stopped, out)
		}
		w.restart(w.db)
	})
	t.Run("a conversation whose origin cannot be noted once it answers", func(t *testing.T) {
		origins := &toggled{DB: w.db, keys: []string{"assistant.origins"}}
		w.restart(origins)
		w.picking(true)
		w.hub.on(func(method, _ string) {
			if method == assistant.DeviceAssistantSend {
				origins.unsaved.Store(true)
			}
		}, nil)
		out, refused := full.Call("conversation_new", `{"text":"look again"}`)
		w.hub.on(nil, nil)
		w.picking(false)
		origins.unsaved.Store(false)
		picked := w.hub.last("server")
		if !refused {
			t.Errorf("a visitor's conversation %s whose origin could not be noted was started: %s", picked, out)
		}
		w.restart(w.db)
		if c := w.on("that conversation after a restart", picked, true); !refusedMail(w, c) {
			t.Errorf("%s %s ran mail_list", c.Who, picked)
		}
	})
}

// While the origins and larkx's book cannot be read, a start whose tree cannot be shown not to be a visitor's is made
// only if it runs under the id the hub gives it, kept as come from its to-do: the owner's Start of a visitor's planned
// task on Claude, the owner's own too, which are the visitor's and the owner's once they read. One on a runtime that
// picks its own id is refused with nothing started, the visitor's and the owner's alike; the owner's starts once they
// read again.
func TestVisitorPlansStartedDuringAnOutageAreKeptOrRefused(t *testing.T) {
	w := newVisitorWorld(t)
	plan := func(session, title, launcher string) string {
		out, refused := w.on(session, session, true).Call("task_plan", `{"tasks":[{"title":"`+title+`","prompt":"Read the `+title+` report","machine":"server",`+
			`"cwd":"/home/u/work/`+title+`","launcher":"`+launcher+`","role":"worker","why":"the repository is there","goal":"the `+title+` report is read",`+
			`"done_when":["the report is summarised"],"owner_step":"irreversible"}]}`)
		for _, word := range strings.Fields(out) {
			if word = strings.Trim(word, ".,;:()"); strings.HasPrefix(word, "plan_") && !refused {
				return word
			}
		}
		t.Fatalf("task_plan: %s", out)
		return ""
	}
	plans := map[string]string{"visitor-claude": plan(w.full, "visitor-claude", "claude"), "owner-claude": plan("owner-main", "owner-claude", "claude"),
		"visitor-codex": plan(w.child, "visitor-codex", "codex"), "owner-codex": plan(w.chat, "owner-codex", "codex")}
	down := outage{&toggled{DB: w.db, keys: []string{"assistant.origins", "assistant.larkx_dm_sessions"}}}
	w.restart(down)
	down.down.Store(true)
	agents, refusals := map[string]string{}, map[string]string{}
	started := func(title string) string {
		for _, p := range w.hub.agentStarts() { // the Agent its plan started, by its directory
			if cwd, _ := p["cwd"].(string); strings.HasSuffix(cwd, "/"+title) {
				id, _ := p["session_id"].(string)
				return cmp.Or(id, "under an id of its own")
			}
		}
		return ""
	}
	todo := func(title string) db.TodoRow {
		todos, err := w.db.ListTodos(t.Context())
		must(t, err)
		for _, row := range todos {
			if row.Title == title {
				return row
			}
		}
		return db.TodoRow{}
	}
	for title, id := range plans {
		w.serve("POST", "/api/v1/task-plans/"+id+"/start", nil)
		if !pollGuidedUntil(time.Minute, func() bool {
			agents[title], refusals[title] = started(title), todo(title).StartError
			return agents[title] != "" || refusals[title] != ""
		}) {
			t.Fatalf("the plan %s neither started nor was refused", title)
		}
	}
	for title := range plans {
		codex := strings.HasSuffix(title, "codex")
		if codex != (agents[title] == "") || codex && !strings.Contains(refusals[title], "try again") {
			t.Errorf("%s during the outage: started %q, refused %q", title, agents[title], refusals[title])
		}
	}
	down.down.Store(false)
	w.closeTodos(w.full)
	w.restart(w.db)
	if c := w.on("the visitor's Agent started during the outage", agents["visitor-claude"], false); agents["visitor-claude"] == "" || !refusedMail(w, c) {
		t.Errorf("%s %q ran mail_list", c.Who, agents["visitor-claude"])
	}
	if out, refused := w.on("the owner's Agent started during the outage", agents["owner-claude"], false).Call("mail_list", `{}`); refused {
		t.Errorf("the owner's Agent started during the outage: %s", out)
	}
	w.serve("POST", "/api/v1/todos/"+todo("owner-codex").ID+"/retry", nil)
	if !pollGuidedUntil(time.Minute, func() bool { return started("owner-codex") != "" }) {
		t.Errorf("the owner's codex task did not start once the books read: %q", todo("owner-codex").StartError)
	}
}

// A visitor's task leader whose only record is the one its start kept (its custody unwritten, its to-do done) is the
// visitor's when its worker starts, the books readable or not: the worker is handed none of the owner's notes or
// projects, has none of the owner's tools while it starts, and is the visitor's once they read, after a restart.
func TestVisitorLeadersKeptByTheirStartHandNothingOn(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(map[bool]string{false: "the books read", true: "the worker starts while they cannot be read"}[dark], func(t *testing.T) {
			w := newVisitorWorld(t)
			w.hub.app(assistant.AppPlugins, assistant.PluginsProjectContext, func(json.RawMessage) (any, error) {
				return assistantwire.ExtensionContextResult{Blocks: []assistantwire.ExtensionContextBlock{{Project: "visitor-proj", Name: "notes",
					Text: "EXT-PROJECT-SECRET"}}}, nil
			})
			w.restart(noCustody{w.db})
			leader := w.planned(w.full, true, `{"tasks":[{"title":"Lead the visitor's review","prompt":"Coordinate the review","machine":"server",`+
				`"cwd":"/home/u/work/review","role":"leader","readonly":true,"why":"the repository is there","goal":"the review is done"}]}`, func(string) {})
			// Its worker's first start is held at the computer; it is started again below, as the owner's Retry does.
			w.hub.on(nil, func(method, _ string) error {
				if method == assistant.DeviceSessionStart {
					return &rpc.Error{Code: "bad_request", Message: "held"}
				}
				return nil
			})
			out, refused := w.on("the leader", leader, false).Call("task_plan", `{"tasks":[{"title":"Inspect the visitor's files","prompt":"List the files",`+
				`"machine":"server","cwd":"/home/u/work/files","role":"worker","readonly":true,"why":"the files are there","goal":"the files are listed"}]}`)
			if refused {
				t.Fatalf("the leader's task_plan: %s", out)
			}
			held := db.TodoRow{}
			if !pollGuidedUntil(time.Minute, func() bool {
				todos, err := w.db.ListTodos(t.Context())
				must(t, err)
				for _, row := range todos {
					if row.Title == "Inspect the visitor's files" && row.StartError != "" {
						held = row
					}
				}
				return held.ID != ""
			}) {
				t.Fatalf("the worker's first start was not held: %s", out)
			}
			w.hub.on(nil, nil)
			w.closeTodos("Lead the visitor's review")
			down := outage{&toggled{DB: w.db, keys: []string{"assistant.origins", "assistant.larkx_dm_sessions"}}}
			w.restart(down)
			down.down.Store(dark)
			type start struct {
				id     string
				closed bool
			}
			made := make(chan start, 1)
			w.hub.on(func(method, id string) {
				if method == assistant.DeviceSessionStart {
					c := w.on("the worker starting", id, false)
					select { // the first start's
					case made <- start{id, !slices.Contains(c.Tools(), "mail_list") && refusedMail(w, c)}:
					default:
					}
				}
			}, nil)
			w.serve("POST", "/api/v1/todos/"+held.ID+"/retry", nil)
			wait, stop := context.WithTimeout(t.Context(), time.Minute)
			defer stop()
			var started start
			select {
			case started = <-made:
			case <-wait.Done():
				t.Fatal("the worker never started")
			}
			worker, closed := started.id, started.closed
			if !pollGuidedUntil(time.Minute, func() bool {
				agents, err := w.db.ListAllTodoAgents(t.Context())
				return err == nil && slices.ContainsFunc(agents, func(a db.TodoAgentRow) bool { return a.SessionID == worker })
			}) {
				t.Fatalf("the worker %s was never linked", worker)
			}
			w.hub.on(nil, nil)
			if prompt := w.agentPrompt(); strings.Contains(prompt, "AGENT-NOTE-PRIVATE") || strings.Contains(prompt, "EXT-PROJECT-SECRET") || !closed {
				t.Errorf("the leader's worker had the owner's (tools closed while starting: %v):\n%s", closed, prompt)
			}
			down.down.Store(false)
			w.closeTodos("Inspect the visitor's files")
			w.restart(w.db)
			if c := w.on("the worker after a restart", worker, false); !refusedMail(w, c) {
				t.Errorf("%s %s ran mail_list", c.Who, worker)
			}
		})
	}
}

// A stage of a visitor's to-do's role pipeline starts its Agent as the visitor's: under the id the hub gives it, kept
// as theirs before its computer is asked, with none of the owner's tools while it starts and after a restart, its
// custody unwritten and its to-do done. A stage whose role runs where the id is not taken is not started.
func TestVisitorRoleStagesAreTheirs(t *testing.T) {
	w := newVisitorWorld(t)
	ctx := t.Context()
	var cfg assistant.Settings
	_, err := w.db.Setting(ctx, settings.ProfileKey, &cfg)
	must(t, err)
	on := true
	cfg.CollaborationRoles = &on
	must(t, w.db.PutSetting(ctx, settings.ProfileKey, cfg))
	roles := map[string]assistantwire.ModelTier{"codeinsight": {Launcher: "claude", DisplayName: "Code Insight"},
		"review": {Launcher: "claude", DisplayName: "Reviewer"}, "fast": {Launcher: "codex", DisplayName: "Fast Fixer"}}
	must(t, w.db.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{Revision: 1, Profiles: []assistantwire.ModelProfile{{ID: "test", Name: "Test", Tiers: roles}}}))
	must(t, w.db.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: "test"}))
	w.restart(noCustody{w.db})
	todoOf := func(agent string) string {
		agents, err := w.db.ListAllTodoAgents(ctx)
		must(t, err)
		for _, a := range agents {
			if a.SessionID == agent {
				return a.TodoID
			}
		}
		t.Fatalf("no to-do for %s", agent)
		return ""
	}
	review := ""
	for _, role := range []string{"@review", "@fast"} {
		todo := todoOf(w.open(w.full, "agent_start")) // the visitor's to-do, its Agent at work
		type stage struct {
			id, given string
			closed    bool
		}
		made, starts := make(chan stage, 1), len(w.hub.agentStarts())
		w.hub.on(func(method, id string) {
			if method == assistant.DeviceSessionStart {
				starts := w.hub.agentStarts()
				given, _ := starts[len(starts)-1]["session_id"].(string)
				c := w.on("the stage starting", id, false)
				select {
				case made <- stage{id, given, !slices.Contains(c.Tools(), "mail_list") && refusedMail(w, c)}:
				default:
				}
			}
		}, nil)
		w.serve("POST", "/api/v1/todos/"+todo+"/pipeline", assistantwire.RolePipelineStartRequest{Stages: []assistantwire.RolePipelineStage{
			{ID: "check", Kind: assistantwire.RolePipelineStageKindReview, Role: assistantwire.CollaborationRoleSlug(role), Prompt: "check the change", ReadOnly: true}}})
		if role == "@fast" {
			var pipeline string
			if !pollGuidedUntil(time.Minute, func() bool {
				pipeline = string(w.serve("GET", "/api/v1/todos/"+todo+"/pipeline", nil))
				return strings.Contains(pipeline, "picks its own")
			}) || len(w.hub.agentStarts()) != starts {
				t.Errorf("a visitor's stage on codex was started (%d starts): %s", len(w.hub.agentStarts())-starts, pipeline)
			}
			w.hub.on(nil, nil)
			continue
		}
		wait, stop := context.WithTimeout(ctx, time.Minute)
		select {
		case got := <-made:
			if review = got.id; got.given != got.id || !got.closed {
				t.Errorf("the visitor's %s stage %s: given the id %q, tools closed while starting %v", role, got.id, got.given, got.closed)
			}
		case <-wait.Done():
			t.Fatalf("the visitor's %s stage never started", role)
		}
		stop()
		w.hub.on(nil, nil)
	}
	w.closeTodos(w.full)
	w.restart(w.db)
	if c := w.on("the review stage after a restart", review, false); !refusedMail(w, c) {
		t.Errorf("%s %s ran mail_list", c.Who, review)
	}
}

// busDevices are the manager's own connections to the computers over the bus, whose nodes answer as w.hub's do.
type busDevices struct {
	stale410Devices
	hub *visitorHub
}

func (d busDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}

// Event is one of the hub's events offered to the devices: a credential's sign-out comes in the line of the hub's
// events, which the manager takes one at a time in order (bus_events.go), so it says those before it were taken.
func (d busDevices) Event(name string, _ json.RawMessage) bool {
	d.hub.vmu.Lock()
	taken := d.hub.taken
	d.hub.vmu.Unlock()
	if taken != nil && name == bus.EventCredentialRevoked {
		taken()
	}
	return false
}

// overBus serves w's assistant over the bus as the hub does (w.hub answers what it asks of the hub), and is the hub's
// end of it, through which the extension manager's larkx.guest turns come.
func (w *visitorWorld) overBus() *rpc.Peer {
	w.t.Helper()
	ready := make(chan *rpc.Peer, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(rw, r, nil)
		if err != nil {
			return
		}
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("hub", conn)
		peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			switch method {
			case assistantwire.MethodHello:
				select {
				case ready <- peer:
				default:
				}
				return w.hub.Hello(ctx)
			case assistantwire.MethodApp:
				var c assistant.AppCall
				if err := json.Unmarshal(params, &c); err != nil {
					return nil, err
				}
				return w.hub.AppCall(ctx, c)
			case assistantwire.MethodDevice:
				var c assistant.DeviceCall
				if err := json.Unmarshal(params, &c); err != nil {
					return nil, err
				}
				return w.hub.DeviceCall(ctx, c)
			}
			return map[string]any{"ok": true}, nil
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	devices := busDevices{stale410Devices{menuDevices{&fleetTestDevices{hub: w.hub.fleetTestHub}}}, w.hub}
	bh := assistant.NewBusHub(assistant.BusOptions{ID: "assistant", Hub: srv.URL, Token: "test-token", Devices: devices, Logf: safeBatchLogf(w.t)})
	w.bus, w.devices = bh, func() assistant.Devices { return devices }
	w.restart(w.db)
	ctx, cancel := context.WithCancel(w.t.Context())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = bh.Serve(ctx, w.s)
	}()
	w.t.Cleanup(func() {
		cancel()
		srv.Close()
		<-served
	})
	wait, stop := context.WithTimeout(w.t.Context(), time.Minute)
	defer stop()
	select {
	case peer := <-ready:
		return peer
	case <-wait.Done():
		w.t.Fatal("the assistant never reached the hub over the bus")
	}
	return nil
}

// A private-DM visitor whose full session was archived is rebound to a new one on their next message (#34997), and
// the new session is theirs before it can call a tool: kept so before its computer is asked, closed to the owner's
// tools while it starts, as is the archived one, now and after a restart.
func TestVisitorRebindIsTheirsBeforeItRuns(t *testing.T) {
	w := newVisitorWorld(t)
	peer := w.overBus()
	ctx := t.Context()
	turn := func(request string) string {
		t.Helper()
		var out map[string]any
		must(t, peer.Call(ctx, assistantwire.MethodLarkxDMGuest, assistantwire.LarkxDMGuestTurn{RequestID: assistantwire.LarkxDMRequestID(request),
			MessageID: assistantwire.LarkxDMRequestID(request), ChatID: "oc_rb", SenderID: "ou_rb", Question: "How is the project?", Mode: "auto",
			Review: "rules", FullSession: true, ExpiresAt: time.Now().Add(time.Hour)}, &out))
		var book map[string]struct {
			SessionID string `json:"session_id"`
		}
		_, err := w.db.Setting(ctx, "assistant.larkx_dm_sessions", &book)
		must(t, err)
		return book["ou_rb/oc_rb"].SessionID
	}
	first := turn("req_rb_1")
	if first == "" || !w.hub.listed("server", first) {
		t.Fatalf("the visitor's first message started %q", first)
	}
	w.serve("POST", "/api/v1/assistant/conversations/"+first+"/archive", nil)
	type start struct {
		id     string
		closed bool
	}
	made := make(chan start, 1)
	w.hub.on(func(method, id string) {
		if method == assistant.DeviceAssistantSend {
			c := w.on("the rebound session starting", id, true)
			select { // the new conversation's start
			case made <- start{id, !slices.Contains(c.Tools(), "mail_list") && refusedMail(w, c)}:
			default:
			}
		}
	}, nil)
	second := turn("req_rb_2")
	w.hub.on(nil, nil)
	var rebound start
	select {
	case rebound = <-made:
	default:
	}
	if closed := rebound.closed; second == first || second != rebound.id || !closed {
		t.Fatalf("the archived session %s was rebound to %q (started %q), closed while starting: %v", first, second, rebound.id, closed)
	}
	var starts map[string]string
	_, err := w.db.Setting(ctx, "assistant.larkx_dm_visitor_starts", &starts)
	must(t, err)
	if starts[second] != second {
		t.Errorf("the rebound session is kept as %q", starts[second])
	}
	check := func(phase string) {
		for _, id := range []string{first, second} {
			if c := w.on(phase, id, true); !refusedMail(w, c) {
				t.Errorf("%s: %s ran mail_list", phase, id)
			}
		}
	}
	check("now")
	w.bus, w.devices = nil, nil
	w.restart(w.db)
	check("after a restart")
}
