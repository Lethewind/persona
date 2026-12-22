package integration_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// keptStart is what larkx's book of visitor starts keeps session as ("" none).
func (w *visitorWorld) keptStart(session string) string {
	var b map[string]string
	_, err := w.db.Setting(w.t.Context(), "assistant.larkx_dm_visitor_starts", &b)
	must(w.t, err)
	return b[session]
}

// boundToVisitor says whether session is an Agent of one of the visitor's to-dos.
func (w *visitorWorld) boundToVisitor(session string) bool {
	agents, err := w.db.ListAllTodoAgents(w.t.Context())
	must(w.t, err)
	todos, err := w.db.ListTodos(w.t.Context())
	must(w.t, err)
	return slices.ContainsFunc(agents, func(a db.TodoAgentRow) bool {
		return a.SessionID == session && slices.ContainsFunc(todos, func(r db.TodoRow) bool { return r.ID == a.TodoID && r.Origin == w.full })
	})
}

// visitorNames says whether anything the visitor's conversation holds names session: one of their to-dos (its title,
// notes or start error, as its card shows them), or what was sent to the visitor (how many answers, since sentBefore).
func (w *visitorWorld) visitorNames(session string, sentBefore int) bool {
	todos, err := w.db.ListTodos(w.t.Context())
	must(w.t, err)
	w.hub.vmu.Lock()
	sent := w.hub.sent
	w.hub.vmu.Unlock()
	return sent != sentBefore || slices.ContainsFunc(todos, func(r db.TodoRow) bool {
		return r.Origin == w.full && strings.Contains(r.Title+r.Notes+r.StartError, session)
	})
}

// stoppedNow is what the computers were asked to stop so far.
func (w *visitorWorld) stoppedNow() []string {
	w.hub.vmu.Lock()
	defer w.hub.vmu.Unlock()
	return slices.Clone(w.hub.stopped)
}

// told tells the manager one of the hub's events over the bus (peer: overBus), and waits until it was taken: the
// manager takes the hub's events one at a time in their order, so a credential's sign-out told after it reaches the
// devices once it was (busDevices.Event).
func (w *visitorWorld) told(peer *rpc.Peer, event string, params any) {
	w.t.Helper()
	taken := make(chan struct{}, 1)
	w.hub.vmu.Lock()
	w.hub.taken = func() { taken <- struct{}{} }
	w.hub.vmu.Unlock()
	must(w.t, peer.Notify(event, params))
	must(w.t, peer.Notify(bus.EventCredentialRevoked, bus.DeviceCredential{ID: "cred_told"}))
	wait, stop := context.WithTimeout(w.t.Context(), time.Minute)
	defer stop()
	select {
	case <-taken:
	case <-wait.Done():
		w.t.Fatalf("the manager never took %s", event)
	}
}

// answersUnder makes the nodes answer a start that asks for an id under id ("": under the one it asked for).
func (w *visitorWorld) answersUnder(id string) {
	w.hub.vmu.Lock()
	defer w.hub.vmu.Unlock()
	w.hub.pick = map[bool]func(string) string{true: func(string) string { return id }}[id != ""]
}

// ownersApp checks that nothing of the owner's session id is the visitor's (out: what their start answered; sentBefore:
// as visitorNames) and that it keeps the owner's mail_list, now and after a restart.
func (w *visitorWorld) ownersApp(id, out string, sentBefore int) {
	w.t.Helper()
	if strings.Contains(out, id) || w.keptStart(id) != "" || w.boundToVisitor(id) || w.visitorNames(id, sentBefore) {
		w.t.Errorf("the owner's %s is the visitor's: kept %q, bound %v, named to them %v: %s", id, w.keptStart(id), w.boundToVisitor(id),
			w.visitorNames(id, sentBefore), out)
	}
	if !ranMail(w.on("owner", id, false)) {
		w.t.Errorf("the owner lost mail_list on %s", id)
	}
	w.bus, w.devices = nil, nil
	w.restart(w.db)
	if !ranMail(w.on("owner after a restart", id, false)) || w.keptStart(id) != "" {
		w.t.Errorf("after a restart the owner lost mail_list on %s, kept %q", id, w.keptStart(id))
	}
}

// The owner's Start in an app (of their to-do, or of an Agent through a manager that carries no computers, which takes
// no agent_start_results): the hub asks this manager for its params, its computer answers under an id of its own, and
// the hub reports the start's end without that id, then links the to-do to it. A visitor's start answered under that id
// meanwhile, whether its snapshot came before the report or after, is stopped and refused; nothing of it is theirs, and
// the owner's Agent keeps mail_list, also after a restart.
func TestVisitorStartsAnsweredUnderAnAppsStartReportedWithoutItsID(t *testing.T) {
	for _, c := range []struct {
		name, todo    string
		reportedFirst bool
	}{{"to-do, reported before the visitor's start", "todo_visitor", true}, {"to-do, reported while the visitor's start is under way", "todo_visitor", false},
		{"no to-do, no results", "", true}} {
		t.Run(c.name, func(t *testing.T) {
			w := newVisitorWorld(t)
			peer := w.overBus()
			ctx := t.Context()
			const id = "app-picked"
			params := map[string]any{"launcher": "claude", "cwd": "/home/u/work/app"}
			if c.todo != "" {
				params["todo_id"] = c.todo
			}
			var startParams map[string]any
			must(t, peer.Call(ctx, assistantwire.MethodAgentStartParams, assistant.AgentStartParams{MachineID: "server", Start: "app", Params: params}, &startParams))
			ended := func(string, string) {
				w.told(peer, assistantwire.EventStartEnded, assistantwire.StartEnded{MachineID: "server", Launcher: "claude", OK: true, Start: "app"})
			}
			if c.reportedFirst {
				ended("", "")
			} else {
				w.hub.on(ended, nil)
			}
			w.hub.vmu.Lock()
			sentBefore := w.hub.sent
			w.hub.vmu.Unlock()
			w.answersUnder(id)
			out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/app","prompt":"build it"}`)
			w.hub.on(nil, nil)
			w.answersUnder("")
			if c.todo != "" {
				var linked assistantwire.TodoLinkResult
				must(t, peer.Call(ctx, assistantwire.MethodTodoLink, assistantwire.TodoLinkParams{TodoID: c.todo, MachineID: "server", SessionID: id,
					Started: true, Start: "app"}, &linked))
			}
			if !refused || !slices.Contains(w.stoppedNow(), id) {
				t.Errorf("a visitor's start answered under an app's start's id before its link: stopped %v: %s", w.stoppedNow(), out)
			}
			w.ownersApp(id, out, sentBefore)
		})
	}
}

// The owner's branch or side chat of their own Agent in an app: the hub asks this manager agents.forks, naming the start
// it makes, and the computer makes it under an id of its own, which the hub's start_ended of that start then names. A visitor's start answered
// under that id before the report is stopped and refused, one answered after it is refused with nothing stopped;
// nothing of it is theirs, and the owner's keeps mail_list, also after a restart.
func TestVisitorStartsAnsweredUnderAnOwnersFork(t *testing.T) {
	for _, c := range []struct {
		kind     string
		reported bool
	}{{"branch", false}, {"branch", true}, {"side chat", false}} {
		t.Run(fmt.Sprintf("%s, reported %v", c.kind, c.reported), func(t *testing.T) {
			w := newVisitorWorld(t)
			peer := w.overBus()
			id := "owner-" + strings.ReplaceAll(c.kind, " ", "-")
			var forks assistantwire.AgentForksResult
			must(t, peer.Call(t.Context(), assistantwire.MethodAgentForks, map[string]any{"machine_id": "server", "session_id": w.ownAgent,
				"start": "fork-1"}, &forks))
			if !forks.Forks {
				t.Fatalf("the owner's %s may not be carried into a new session", w.ownAgent)
			}
			ended := func() {
				w.told(peer, assistantwire.EventStartEnded, assistantwire.StartEnded{MachineID: "server", OK: true, Start: "fork-1",
					Result: &assistantwire.AgentStartResult{SessionID: wireids.SessionID(id)}})
			}
			if c.reported {
				ended()
			}
			w.hub.vmu.Lock()
			sentBefore := w.hub.sent
			w.hub.vmu.Unlock()
			w.answersUnder(id)
			out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/fork","prompt":"build it"}`)
			w.answersUnder("")
			made := proto.Session{SessionID: id, MachineID: "server", Cwd: "/home/u/work", Agent: "claude", Launcher: "claude",
				Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true}
			if c.kind == "side chat" {
				made.SetParentAgentID(w.ownAgent)
				made.SetFold(w.ownAgent, "side", "", nil)
			}
			w.hub.list("server", made)
			if !c.reported {
				ended()
			}
			if stopped := slices.Contains(w.stoppedNow(), id); !refused || stopped == c.reported {
				t.Errorf("a visitor's start answered under the owner's %s (reported first %v): stopped %v: %s", c.kind, c.reported, stopped, out)
			}
			w.ownersApp(id, out, sentBefore)
		})
	}
}

// An app's start is under way when the manager restarts (an update, a crash), and its computer answers after: a
// visitor's start answered there under its id is stopped and refused, nothing of it theirs, and the owner's Agent keeps
// mail_list. On a computer no owner's start was sent to, a visitor's start answered under an id of its node's own is
// theirs as before, also one its computer listed before the start answered.
func TestVisitorStartsAnsweredUnderAnAppsStartAcrossARestart(t *testing.T) {
	w := newVisitorWorld(t)
	if _, err := w.s.AgentStartParams(t.Context(), assistant.AgentStartParams{MachineID: "server", Params: map[string]any{"launcher": "claude"}}); err != nil {
		t.Fatal(err)
	}
	w.restart(w.db)
	const id = "app-across"
	w.answersUnder(id)
	out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/app","prompt":"build it"}`)
	if !refused || !slices.Contains(w.stoppedNow(), id) {
		t.Errorf("a visitor's start answered under an app's start's id after a restart: stopped %v: %s", w.stoppedNow(), out)
	}
	w.hub.vmu.Lock()
	w.hub.early = true
	w.hub.vmu.Unlock()
	w.answersUnder("box-picked")
	if out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"box","cwd":"/home/u/work/box","prompt":"build it"}`); refused ||
		w.keptStart("box-picked") != w.full {
		t.Errorf("a visitor's start on a computer no owner's start was sent to, after a restart: kept %q: %s", w.keptStart("box-picked"), out)
	}
	w.answersUnder("")
	w.hub.list("server", proto.Session{SessionID: id, MachineID: "server", Cwd: "/home/u/work/app", Agent: "claude", Launcher: "claude",
		Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true})
	w.ownersApp(id, out, 0)
}

// A computer answers a visitor's agent_start and an owner's own agent_start, made at the same moment on it, under one
// id of its own. Answered for the owner first, the visitor's start is refused: nothing kept, bound or stopped, and the
// owner's Agent keeps mail_list, also after a restart. Answered for the visitor first, while the owner's start had not
// answered yet, the visitor's is stopped and refused with nothing kept or bound, and the owner's is refused too (its
// session stopped: start it again); nothing of it is the visitor's. Either way nothing the visitor's conversation holds
// names that session: no to-do card of theirs, and nothing sent to the visitor.
func TestVisitorStartsAnsweredUnderAnOwnersConcurrentStart(t *testing.T) {
	for _, first := range []string{"the owner's", "the visitor's"} {
		t.Run(first+" answered first", func(t *testing.T) {
			w := newVisitorWorld(t)
			full, owner := w.on("full session", w.full, true), w.on("owner", "owner-main", true)
			const id = "picked-for-both"
			w.hub.vmu.Lock()
			w.hub.pick = func(string) string { return id }
			w.hub.vmu.Unlock()
			visitorStart := func() (string, bool) {
				return full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/race","prompt":"build it"}`)
			}
			ownerStart := func() (string, bool) {
				return owner.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/race","prompt":"the owner's own work"}`)
			}
			outer, inner := visitorStart, ownerStart // the inner one starts and answers while the outer one is under way
			if first == "the visitor's" {
				outer, inner = ownerStart, visitorStart
			}
			w.hub.vmu.Lock()
			sentBefore := w.hub.sent
			w.hub.vmu.Unlock()
			var innerOut string
			var innerRefused, nested bool
			w.hub.on(func(string, string) {
				if !nested {
					nested = true
					innerOut, innerRefused = inner()
				}
			}, nil)
			outerOut, outerRefused := outer()
			w.hub.on(nil, nil)
			vOut, vRefused, oOut, oRefused := outerOut, outerRefused, innerOut, innerRefused
			if first == "the visitor's" {
				vOut, vRefused, oOut, oRefused = innerOut, innerRefused, outerOut, outerRefused
			}
			if !nested || !vRefused || strings.Contains(vOut, id) || w.keptStart(id) != "" || w.boundToVisitor(id) || w.visitorNames(id, sentBefore) {
				t.Errorf("the visitor's start answered under %s: refused %v, kept %q, bound %v, named to the visitor %v: %s", id, vRefused,
					w.keptStart(id), w.boundToVisitor(id), w.visitorNames(id, sentBefore), vOut)
			}
			if stopped := slices.Contains(w.stoppedNow(), id); first == "the owner's" && (stopped || oRefused || !strings.Contains(oOut, id)) {
				t.Errorf("answered for the owner first: stopped %v, the owner's start refused %v: %s", stopped, oRefused, oOut)
			} else if first == "the visitor's" && (!stopped || !strings.Contains(vOut, "not answered yet") || !oRefused || !strings.Contains(oOut, "start it again")) {
				t.Errorf("answered for the visitor first: stopped %v; the visitor's: %s; the owner's (refused %v): %s", stopped, vOut, oRefused, oOut)
			}
			if !ranMail(w.on("owner", id, false)) || !ranMail(owner) {
				t.Errorf("the owner lost mail_list on %s or main", id)
			}
			w.restart(w.db)
			if !ranMail(w.on("owner after a restart", id, false)) || w.keptStart(id) != "" {
				t.Errorf("after a restart the owner lost mail_list on %s, kept %q", id, w.keptStart(id))
			}
		})
	}
}

// An app's start through the hub (its params asked of the manager first) is under way on its computer until the hub
// reports its end: a visitor's start answered meanwhile under an id nothing knows is stopped and refused, one answered
// under the id the app's start answered (linked to a to-do) is refused with nothing stopped, and one answered under the
// id it was given is theirs.
func TestVisitorStartsAnsweredUnderAnAppsStart(t *testing.T) {
	w := newVisitorWorld(t)
	ctx := t.Context()
	full := w.on("full session", w.full, true)
	answering := func(id string) { // "": under the id it was given
		w.hub.vmu.Lock()
		defer w.hub.vmu.Unlock()
		w.hub.pick = map[bool]func(string) string{true: func(string) string { return id }}[id != ""]
	}
	if _, err := w.s.AgentStartParams(ctx, assistant.AgentStartParams{MachineID: "server", Params: map[string]any{"launcher": "claude"}}); err != nil {
		t.Fatal(err)
	}
	answering("app-picked")
	out, refused := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/app","prompt":"build it"}`)
	if !refused || !slices.Contains(w.stoppedNow(), "app-picked") || w.keptStart("app-picked") != "" {
		t.Errorf("a visitor's start answered while an app's start was under way: stopped %v, kept %q: %s", w.stoppedNow(), w.keptStart("app-picked"), out)
	}
	if _, err := w.s.TodoLink(ctx, assistant.TodoLinkParams{TodoID: "todo_visitor", MachineID: "server", SessionID: "app-answered", Started: true}); err != nil {
		t.Fatal(err)
	}
	stopped := len(w.stoppedNow())
	answering("app-answered")
	out, refused = full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/app","prompt":"build it again"}`)
	if !refused || !strings.Contains(out, "already known") || len(w.stoppedNow()) != stopped || w.keptStart("app-answered") != "" {
		t.Errorf("a visitor's start answered under the app's start's session: stopped %v, kept %q: %s", w.stoppedNow(), w.keptStart("app-answered"), out)
	}
	answering("") // the visitor's own, under the hub's id: theirs, whatever is under way
	if out, refused := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/app","prompt":"and once more"}`); refused {
		t.Errorf("a visitor's start answered under the id it was given: %s", out)
	}
}

// A visitor's agent_start whose answer is lost, its session not listed yet, while the owner starts an Agent by hand in
// the same folder: the owner's is not taken for the visitor's (it is looked for by the id the hub gave it alone), so it
// is bound to none of their to-dos and keeps mail_list, also after a restart.
func TestVisitorStartsWhoseAnswerIsLostTakeNoOtherSession(t *testing.T) {
	w := newVisitorWorld(t)
	full := w.on("full session", w.full, true)
	const hand = "owner-by-hand"
	w.hub.vmu.Lock()
	w.hub.pick = func(id string) string { return "slow-" + id } // listed only later
	w.hub.vmu.Unlock()
	w.hub.on(func(string, string) {
		w.hub.list("server", proto.Session{SessionID: hand, MachineID: "server", Cwd: "/home/u/work/lost", Agent: "claude", Launcher: "claude",
			Status: proto.StatusWorking, UpdatedAt: time.Now(), StartedByPersona: true})
	}, func(string, string) error { return context.DeadlineExceeded })
	out, _ := full.Call("agent_start", `{"machine":"server","cwd":"/home/u/work/lost","prompt":"build it"}`)
	w.hub.on(nil, nil)
	if strings.Contains(out, hand) || w.boundToVisitor(hand) || w.keptStart(hand) != "" {
		t.Errorf("a visitor's lost start took the owner's %s: bound %v, kept %q: %s", hand, w.boundToVisitor(hand), w.keptStart(hand), out)
	}
	if !ranMail(w.on("owner", hand, false)) {
		t.Errorf("the owner's %s lost mail_list", hand)
	}
	w.restart(w.db)
	if !ranMail(w.on("owner after a restart", hand, false)) {
		t.Errorf("the owner's %s lost mail_list after a restart", hand)
	}
}

// The hub asks whether a new session may carry a session's conversation (a branch, a side chat or its promotion,
// Continue in new chat): not one of a visitor's (their full session, what it opened, their Agent, or a side chat its
// computer draws under that Agent, which reads as theirs: no mail_list, also after a restart); the owner's may.
func TestVisitorSessionsAreNotCarriedIntoNewOnes(t *testing.T) {
	w := newVisitorWorld(t)
	ctx := t.Context()
	side := func(id, of string) proto.Session {
		s := proto.Session{SessionID: id, MachineID: "server", Cwd: "/home/u/work", Agent: "claude", Launcher: "claude",
			Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true}
		s.SetParentAgentID(of)
		s.SetFold(of, "side", "", nil)
		return s
	}
	w.hub.list("server", side("side-of-theirs", w.agent), side("side-of-the-owners", w.ownAgent))
	for _, restarted := range []bool{false, true} {
		if restarted {
			w.restart(w.db)
		}
		for id, forks := range map[string]bool{w.full: false, w.child: false, w.agent: false, "side-of-theirs": false,
			"owner-main": true, w.ownAgent: true, w.chat: true, "side-of-the-owners": true} {
			if _, got := w.s.Forks(ctx, "server", id); got != forks {
				t.Errorf("Forks(%s) = %v, want %v (restarted %v)", id, got, forks, restarted)
			}
		}
		if ranMail(w.on("side chat of theirs", "side-of-theirs", false)) || !ranMail(w.on("side chat of the owner's", "side-of-the-owners", false)) {
			t.Errorf("a side chat reads as its Agent does not (restarted %v)", restarted)
		}
	}
}
