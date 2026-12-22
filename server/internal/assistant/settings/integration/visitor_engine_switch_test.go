package integration_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// switchedFrom is the session an engine switch of from made, as its computer lists it once it shows.
func (w *visitorWorld) switchedFrom(id, from string) proto.Session {
	s := w.agentRow(id)
	s.Agent = "codex"
	s.SetEngineHistory([]proto.EngineLeg{{SessionID: from, Agent: "claude", Until: w.at}})
	return s
}

// relist sets what server's node lists of session id (the switch it waits with), as a list sent anew says.
func (w *visitorWorld) relist(id string, ps *proto.PendingSwitch) {
	h := w.hub
	h.fleetTestHub.mu.Lock()
	h.trustSettingsTestHub.mu.Lock()
	defer h.fleetTestHub.mu.Unlock()
	defer h.trustSettingsTestHub.mu.Unlock()
	for i := range h.sessions["server"] {
		if h.sessions["server"][i].SessionID == id {
			h.sessions["server"][i].SetPendingChanges(ps, nil)
		}
	}
}

// whole says whether server's node sent its list whole since it connected (no: a restart or a reconnect since).
func (w *visitorWorld) whole(whole bool) {
	w.hub.fleetTestHub.mu.Lock()
	defer w.hub.fleetTestHub.mu.Unlock()
	w.hub.whole["server"] = whole
}

// aged makes the owner's starts larkx's book holds as under way sent ago, as the manager reads them once it restarts.
func (w *visitorWorld) aged(ago time.Duration) {
	var b map[string]any
	_, err := w.db.Setting(w.t.Context(), "assistant.larkx_dm_owner_starts", &b)
	must(w.t, err)
	for _, o := range b["owners"].(map[string]any) {
		o.(map[string]any)["at"] = time.Now().Add(-ago)
	}
	must(w.t, w.db.PutSetting(w.t.Context(), "assistant.larkx_dm_owner_starts", b))
	w.bus, w.devices = nil, nil
	w.restart(w.db)
}

// The owner's message carrying out the engine switch they picked for their Agent makes the other engine's session under
// an id its node picks, maybe before the computer's list shows the switch at all: the hub asks this manager
// agents.forks first, naming that start. Its answer names no session, so it is under way until it is refused, or for as
// long as a start waits for its computer: a visitor's start answered under that session's id while it goes, or once it
// went, is stopped and refused. Nothing of it is theirs, and the owner's keeps mail_list, also after a restart. A
// refused message ends it, and a visitor's start answered under an id of its node's then is kept as theirs.
func TestVisitorStartsAnsweredWhileAnOwnersSwitchMessageGoes(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "the message goes", true: "the message is refused"}[refused], func(t *testing.T) {
			w := newVisitorWorld(t)
			peer := w.overBus()
			var forks assistantwire.AgentForksResult
			must(t, peer.Call(t.Context(), assistantwire.MethodAgentForks, map[string]any{"machine_id": "server", "session_id": w.ownAgent,
				"start": "switch-1"}, &forks))
			if !forks.Forks {
				t.Fatalf("the owner's %q may not be switched", w.ownAgent)
			}
			if refused {
				w.told(peer, assistantwire.EventStartEnded, map[string]any{"machine_id": "server", "ok": false, "start": "switch-1", "result": map[string]any{}})
			}
			const id = "owner-switched"
			sentBefore := w.sentNow()
			w.answersUnder(id)
			out, stopped := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/sw","prompt":"build it"}`)
			w.answersUnder("")
			if refused {
				if stopped || w.keptStart(id) == "" {
					t.Errorf("a visitor's start after the owner's refused switch message was not kept as theirs (%q): %s", w.keptStart(id), out)
				}
				return
			}
			if !stopped || !slices.Contains(w.stoppedNow(), id) || !strings.Contains(out, "had not answered yet") {
				t.Errorf("a visitor's start answered under the owner's switch message's session: stopped %v: %s", w.stoppedNow(), out)
			}
			w.hub.list("server", w.switchedFrom(id, w.ownAgent))
			w.ownersApp(id, out, sentBefore)
		})
	}
}

// A switch to another engine listed on the computer before a visitor's start is sent may make its session after the
// list shows it no more: its node drops the switch while a late Codex thread is looked for, or once it has made its
// session, which the list shows only later. A visitor's start answered there under an id its node picks is stopped and
// refused, though the switch is gone from the list by then; nothing of it is theirs, and the owner's keeps mail_list.
func TestVisitorStartsAnsweredOnceAnOwnersListedSwitchIsGone(t *testing.T) {
	w := newVisitorWorld(t)
	ps := &proto.PendingSwitch{Launcher: "codex", Agent: "codex", At: w.at}
	w.relist(w.ownAgent, ps)
	w.hub.on(func(string, string) { w.relist(w.ownAgent, nil) }, nil) // gone while the visitor's start is under way
	const id = "owner-switched-late"
	sentBefore := w.sentNow()
	w.answersUnder(id)
	out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/sw","prompt":"build it"}`)
	w.hub.on(nil, nil)
	w.answersUnder("")
	if !refused || !slices.Contains(w.stoppedNow(), id) || !strings.Contains(out, "had not answered yet") {
		t.Errorf("a visitor's start answered once the owner's listed switch was gone: stopped %v: %s", w.stoppedNow(), out)
	}
	w.hub.list("server", w.switchedFrom(id, w.ownAgent))
	w.ownersApp(id, out, sentBefore)
}

// Until the computer's node has sent its list whole since it connected (after a restart of the hub or the manager, or a
// reconnect), the list may leave out a session already there or a switch waiting: a visitor's start is not sent there
// then, and one whose answer comes while the list is not whole is stopped and refused. Nothing of either is theirs.
func TestVisitorStartsWhileAComputersListIsNotWhole(t *testing.T) {
	for _, before := range []bool{true, false} {
		t.Run(map[bool]string{true: "before it is sent", false: "at its answer"}[before], func(t *testing.T) {
			w := newVisitorWorld(t)
			const id = "owner-switched-unlisted"
			if before {
				w.whole(false)
			} else {
				w.hub.on(func(string, string) { w.whole(false) }, nil)
			}
			starts, sentBefore := len(w.hub.agentStarts()), w.sentNow()
			w.answersUnder(id)
			out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/sw","prompt":"build it"}`)
			w.hub.on(nil, nil)
			w.answersUnder("")
			if !refused || before != (len(w.hub.agentStarts()) == starts) || !before && !slices.Contains(w.stoppedNow(), id) {
				t.Errorf("a visitor's start while server's list was not whole: sent %d, stopped %v: %s", len(w.hub.agentStarts())-starts, w.stoppedNow(), out)
			}
			w.whole(true)
			w.hub.list("server", w.switchedFrom(id, w.ownAgent))
			w.ownersApp(id, out, sentBefore)
		})
	}
}

// The message carrying out the owner's switch to the other engine may make its session up to eighteen and a half
// minutes after it is sent: the hub waits up to eight for it, the switch has five and a half from its first Ctrl+C
// however late that came, and the node then looks five more for a Codex thread that did not show in time. Its start
// stays under way for twenty-one, though an older node lists no switch meanwhile, or lists in its place a launcher of
// the same engine picked for the session since; past that, a node lists the switch while it looks, however long ago it
// was picked (and a launcher picked since does not hide it, node/sessions.go). A visitor's start answered under that thread's id is stopped and refused
// every way; nothing of it is theirs, and the owner's keeps mail_list, also after a restart.
func TestVisitorStartsAnsweredWhileAnOwnersSwitchIsLookedForLate(t *testing.T) {
	for name, listed := range map[string]*proto.PendingSwitch{"an older node": nil, "a node listing a launcher picked since": {Launcher: "claude-b"},
		"a node listing its look": {Launcher: "codex", Agent: "codex"}} {
		t.Run(name, func(t *testing.T) {
			w := newVisitorWorld(t)
			var forks assistantwire.AgentForksResult
			must(t, w.overBus().Call(t.Context(), assistantwire.MethodAgentForks, map[string]any{"machine_id": "server", "session_id": w.ownAgent,
				"start": "switch-late"}, &forks))
			if !forks.Forks {
				t.Fatalf("the owner's %q may not be switched", w.ownAgent)
			}
			ago := 20*time.Minute + 30*time.Second // just under ownerStartingFor, past the chain
			if listed != nil && listed.Agent != "" {
				ago = 22 * time.Minute // past it
			}
			w.aged(ago)
			if listed != nil {
				w.relist(w.ownAgent, &proto.PendingSwitch{Launcher: listed.Launcher, Agent: listed.Agent, At: w.at.Add(-25 * time.Hour)})
			}
			const id = "owner-late-codex"
			sentBefore := w.sentNow()
			w.answersUnder(id)
			out, refused := w.on("full session", w.full, true).Call("agent_start", `{"machine":"server","cwd":"/home/u/work/sw","prompt":"build it"}`)
			w.answersUnder("")
			if !refused || !slices.Contains(w.stoppedNow(), id) || !strings.Contains(out, "had not answered yet") {
				t.Errorf("a visitor's start answered under the owner's late Codex thread: stopped %v: %s", w.stoppedNow(), out)
			}
			w.relist(w.ownAgent, nil)
			w.hub.list("server", w.switchedFrom(id, w.ownAgent))
			w.ownersApp(id, out, sentBefore)
		})
	}
}
