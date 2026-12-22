package integration_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The hub's messages here are written as its wire carries them (maps): what this manager reads of them is what counts.

// agentRow is an Agent session on server as its computer lists it.
func (w *visitorWorld) agentRow(id string) proto.Session {
	return proto.Session{SessionID: id, MachineID: "server", Cwd: "/home/u/work", Agent: "claude", Launcher: "claude",
		Status: proto.StatusIdle, UpdatedAt: w.at, StartedByPersona: true}
}

// sentNow is how many answers were sent to the visitors so far (visitorNames).
func (w *visitorWorld) sentNow() int {
	w.hub.vmu.Lock()
	defer w.hub.vmu.Unlock()
	return w.hub.sent
}

// The owner starts two Agents in an app on one computer at once: one for a to-do in Claude's desktop app, whose end the
// hub reports with its session (started) and then names again in the to-do's link, and another that has not answered
// yet. Each report ends its own start alone, and once (the hub names each start; an older hub's reports name none, and
// end neither while two are under way), so a visitor's start answered under the second one's id is stopped and
// refused: nothing of it is theirs, and the owner's Agent keeps mail_list, also after a restart.
func TestVisitorStartsAnsweredUnderAnAppsStartWhileAnotherIsReportedTwice(t *testing.T) {
	for _, named := range []bool{true, false} {
		t.Run(map[bool]string{true: "the hub names its starts", false: "an older hub"}[named], func(t *testing.T) {
			w := newVisitorWorld(t)
			peer, ctx := w.overBus(), t.Context()
			key := func(start string) string { return map[bool]string{true: start}[named] }
			var params map[string]any
			for start, cwd := range map[string]string{"desk": "/home/u/work/desk", "codex": "/home/u/work/codex"} {
				p := map[string]any{"launcher": "claude", "cwd": cwd}
				if start == "desk" {
					p["todo_id"] = "todo_visitor"
				}
				must(t, peer.Call(ctx, assistantwire.MethodAgentStartParams, map[string]any{"machine_id": "server", "start": key(start), "params": p}, &params))
			}
			w.told(peer, assistantwire.EventStartEnded, map[string]any{"machine_id": "server", "ok": true, "start": key("desk"),
				"started": map[string]any{"session_id": "desk-1", "title": "Desktop"}})
			var linked assistantwire.TodoLinkResult
			must(t, peer.Call(ctx, assistantwire.MethodTodoLink, map[string]any{"todo_id": "todo_visitor", "machine_id": "server",
				"session_id": "desk-1", "started": true, "start": key("desk")}, &linked))
			const id = "owner-codex-2" // the second start's, not answered yet
			sentBefore := w.sentNow()
			w.answersUnder(id)
			out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/race","prompt":"build it"}`)
			w.answersUnder("")
			if !refused || !slices.Contains(w.stoppedNow(), id) {
				t.Errorf("a visitor's start answered under an app's start's id, once another was reported twice: stopped %v: %s", w.stoppedNow(), out)
			}
			w.told(peer, assistantwire.EventStartEnded, map[string]any{"machine_id": "server", "ok": true, "start": key("codex"),
				"result": map[string]any{"session_id": id}})
			w.hub.list("server", w.agentRow(id))
			w.ownersApp(id, out, sentBefore)
		})
	}
}

// The owner clears their own Agent in an app (its conversation goes on in a new session under an id its computer
// picks, which takes up to minutes), or runs an Agent in one of their terminal panes: the hub asks this manager
// agents.forks first, naming that start, and reports its end under the name. A visitor's start answered under the new
// session's id meanwhile is stopped and refused; nothing of it is theirs, and the owner's keeps mail_list, also after
// a restart.
func TestVisitorStartsAnsweredUnderAnOwnersClearOrPaneAgent(t *testing.T) {
	for _, pane := range []bool{false, true} {
		t.Run(map[bool]string{false: "cleared session", true: "agent in a pane"}[pane], func(t *testing.T) {
			w := newVisitorWorld(t)
			peer := w.overBus()
			from, id := map[bool]string{false: w.ownAgent}[pane], map[bool]string{false: "owner-cleared", true: "owner-pane-agent"}[pane]
			var forks assistantwire.AgentForksResult
			must(t, peer.Call(t.Context(), assistantwire.MethodAgentForks, map[string]any{"machine_id": "server", "session_id": from, "start": "made-1"}, &forks))
			if !forks.Forks {
				t.Fatalf("the owner's %q may not be carried into a new session", from)
			}
			sentBefore := w.sentNow()
			w.answersUnder(id)
			out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/made","prompt":"build it"}`)
			w.answersUnder("")
			if !refused || !slices.Contains(w.stoppedNow(), id) {
				t.Errorf("a visitor's start answered under the owner's new session: stopped %v: %s", w.stoppedNow(), out)
			}
			w.told(peer, assistantwire.EventStartEnded, map[string]any{"machine_id": "server", "ok": true, "start": "made-1",
				"result": map[string]any{"session_id": id}})
			w.hub.list("server", w.agentRow(id))
			w.ownersApp(id, out, sentBefore)
		})
	}
}

// An engine switch carries an Agent's conversation on in a session under an id the other engine picks, which its
// computer lists with the one it came from (EngineHistory), or lists a conversation under another of its ids
// (Aliases). Carried from a visitor's Agent it is theirs (no mail_list, nor carried into a new session), also once
// their to-do is done and after a restart; carried from the owner's it is the owner's.
func TestVisitorAgentCarriedOnUnderAnotherIDStaysTheirs(t *testing.T) {
	w := newVisitorWorld(t)
	agents, err := w.db.ListAllTodoAgents(t.Context())
	must(t, err)
	for _, a := range agents { // their Agent's to-do done: its link stays where it was
		if a.SessionID == w.agent {
			w.serve(http.MethodPatch, "/api/v1/todos/"+a.TodoID, map[string]any{"done": true})
		}
	}
	switched, aliased, owners := w.agentRow("switched-from-theirs"), w.agentRow("aliased-theirs"), w.agentRow("switched-from-the-owners")
	switched.Agent, owners.Agent = "codex", "codex"
	switched.SetEngineHistory([]proto.EngineLeg{{SessionID: w.agent, Agent: "claude", Until: w.at}})
	owners.SetEngineHistory([]proto.EngineLeg{{SessionID: w.ownAgent, Agent: "claude", Until: w.at}})
	aliased.SetAliases([]string{w.agent})
	w.hub.list("server", switched, aliased, owners)
	for _, restarted := range []bool{false, true} {
		if restarted {
			w.restart(w.db)
		}
		for id, theirs := range map[string]bool{switched.SessionID: true, aliased.SessionID: true, owners.SessionID: false} {
			if _, forks := w.s.Forks(t.Context(), "server", id); ranMail(w.on(id, id, false)) == theirs || forks == theirs {
				t.Errorf("%s (theirs %v, restarted %v): mail_list or carried on", id, theirs, restarted)
			}
		}
	}
}

// While the owner's switch to another engine waits on a computer for the message that carries it out (or is being
// carried out), a session made there under an id its node picks could be that switch's: a visitor's start answered
// there under such an id is stopped and refused. One answered under the id of a session the computer lists as carrying
// on another conversation (an engine switch's) is refused with nothing stopped; nothing of either is theirs.
func TestVisitorStartsAnsweredWhileAnOwnersEngineSwitchWaits(t *testing.T) {
	t.Run("a switch waits", func(t *testing.T) {
		w := newVisitorWorld(t)
		waiting := w.agentRow("owner-switching")
		waiting.SetPendingChanges(&proto.PendingSwitch{Launcher: "codex", Agent: "codex", At: w.at}, nil)
		w.hub.list("server", waiting)
		const id = "picked-while-switching"
		sentBefore := w.sentNow()
		w.answersUnder(id)
		out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/sw","prompt":"build it"}`)
		w.answersUnder("")
		if !refused || !slices.Contains(w.stoppedNow(), id) || !strings.Contains(out, "had not answered yet") {
			t.Errorf("a visitor's start answered while the owner's engine switch waited: stopped %v: %s", w.stoppedNow(), out)
		}
		w.hub.list("server", w.agentRow(id))
		w.ownersApp(id, out, sentBefore)
	})
	t.Run("a switch carried out", func(t *testing.T) {
		w := newVisitorWorld(t)
		carried := w.agentRow("owner-switched")
		carried.Agent = "codex"
		carried.SetEngineHistory([]proto.EngineLeg{{SessionID: w.ownAgent, Agent: "claude", Until: w.at}})
		w.hub.on(func(string, string) { w.hub.list("server", carried) }, nil) // listed while the visitor's start is under way
		sentBefore := w.sentNow()
		w.answersUnder(carried.SessionID)
		out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/sw","prompt":"build it"}`)
		w.hub.on(nil, nil)
		w.answersUnder("")
		if !refused || slices.Contains(w.stoppedNow(), carried.SessionID) || !strings.Contains(out, "already known") {
			t.Errorf("a visitor's start answered under the owner's switched session: stopped %v: %s", w.stoppedNow(), out)
		}
		w.ownersApp(carried.SessionID, out, sentBefore)
	})
}
