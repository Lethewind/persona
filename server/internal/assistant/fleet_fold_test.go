//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func foldRow(id, state string, set func(*proto.Session)) proto.Session {
	s := proto.Session{SessionID: id, State: state}
	if set != nil {
		set(&s)
	}
	return s
}

func foldOf(list []proto.Session) map[string]string {
	f := fleetinventory.FoldSessions(list, nil)
	f.Apply(list)
	out := map[string]string{}
	for i := range list {
		if u := list[i].FoldedUnder(); u != "" {
			out[list[i].SessionID] = u
		}
	}
	return out
}

func rowNamed(list []proto.Session, id string) *proto.Session {
	for i := range list {
		if list[i].SessionID == id {
			return &list[i]
		}
	}
	return nil
}

// A row decorated on its own (a push of one session) keeps what the machine's last complete list folded it as, and a
// card sent to the apps names the session its agent folds under.
func TestFoldSubsetAndInteractions(t *testing.T) {
	s := withKnowledge(&Service{})
	list := []proto.Session{
		foldRow("lead", proto.StateIdle, nil),
		foldRow("kid", proto.StateWorking, func(s *proto.Session) { s.IsSubagent, s.ParentSessionID = true, "lead" }),
	}
	s.foldInventory("m1", list)
	one := []proto.Session{foldRow("kid", proto.StateNeedsYou, func(s *proto.Session) { s.IsSubagent, s.ParentSessionID = true, "lead" })}
	s.foldSubset("m1", one)
	if one[0].FoldedUnder() != "lead" {
		t.Fatalf("a row on its own lost its fold: %+v", one[0].Hierarchy)
	}
	parent := []proto.Session{foldRow("lead", proto.StateIdle, nil)}
	s.foldSubset("m1", parent)
	if parent[0].Children() != (proto.SessionChildren{Total: 1, Working: 1}) {
		t.Fatalf("a parent on its own lost its rollup: %+v", parent[0].Hierarchy)
	}
	other := []proto.Session{{SessionID: "kid"}}
	if s.foldSubset("m2", other); other[0].Hierarchy != nil {
		t.Fatal("another machine's fold applied")
	}
	if ix := s.withTask(proto.Interaction{MachineID: "m1", SessionID: "kid"}); ix.FoldedUnder != "lead" {
		t.Fatalf("card folded under %q", ix.FoldedUnder)
	}
	if ix := s.withTask(proto.Interaction{MachineID: "m1", SessionID: "lead"}); ix.FoldedUnder != "" {
		t.Fatalf("a parent's card folded under %q", ix.FoldedUnder)
	}
	// The next complete list says otherwise: the kid is gone.
	s.foldInventory("m1", []proto.Session{foldRow("lead", proto.StateIdle, nil)})
	if ix := s.withTask(proto.Interaction{MachineID: "m1", SessionID: "kid"}); ix.FoldedUnder != "" {
		t.Fatalf("a stale fold: %q", ix.FoldedUnder)
	}
}

// The list the hub is told carries the fold: the child names the session it folds under, its parent the rollup, and
// both say so again in the next list once the child's state changed (#5120).
func TestPublishedListFoldsChildren(t *testing.T) {
	ft := newFleetTestNoStore(t)
	lead := proto.Session{SessionID: "lead", Status: proto.StatusIdle, Cwd: "/w/app", Agent: "codex"}
	kid := proto.Session{SessionID: "kid", Status: proto.StatusWorking, Cwd: "/w/app", Agent: "codex", IsSubagent: true,
		ParentSessionID: "lead", RootSessionID: "lead"}
	ft.sessions("mac", lead, kid)
	var published []proto.Session
	waitFolded := func(want proto.SessionChildren) []proto.Session {
		t.Helper()
		waitFor(t, "the published fold", func() bool {
			published = ft.lastList("mac")
			l, k := rowNamed(published, "lead"), rowNamed(published, "kid")
			return l != nil && k != nil && k.FoldedUnder() == "lead" && l.Children() == want
		})
		return published
	}
	list := waitFolded(proto.SessionChildren{Total: 1, Working: 1})
	if l := rowNamed(list, "lead"); l.FoldedUnder() != "" || l.FoldedState() != proto.StateWorking {
		t.Fatalf("parent %+v shows %s", l.Hierarchy, l.FoldedState())
	}
	kid.Status = proto.StatusDone
	ft.sessions("mac", lead, kid)
	waitFolded(proto.SessionChildren{Total: 1})
}

// A review's reviewer is no row the apps are shown (publishList leaves it out): it is no parent, and it is not counted in
// a parent's children or the state the parent shows.
func TestFoldLeavesReviewersOut(t *testing.T) {
	list := []proto.Session{
		foldRow("lead", proto.StateIdle, nil),
		foldRow("kid", proto.StateWorking, func(s *proto.Session) { s.IsSubagent, s.ParentSessionID = true, "lead" }),
		foldRow("reviewer", proto.StateNeedsYou, func(s *proto.Session) { s.IsSubagent, s.ParentSessionID = true, "lead" }),
		foldRow("under-reviewer", proto.StateWorking, func(s *proto.Session) { s.IsSubagent, s.ParentSessionID = true, "reviewer" }),
	}
	f := fleetinventory.FoldSessions(list, map[string]bool{"reviewer": true})
	f.Apply(list)
	if got := rowNamed(list, "lead").Children(); got != (proto.SessionChildren{Total: 1, Working: 1}) {
		t.Fatalf("rollup %+v", got)
	}
	if lead := rowNamed(list, "lead"); lead.FoldedState() != proto.StateWorking {
		t.Fatalf("the parent shows %s", lead.FoldedState())
	}
	if r, u := rowNamed(list, "reviewer"), rowNamed(list, "under-reviewer"); r.Hierarchy != nil || u.FoldedUnder() != "" {
		t.Fatalf("reviewer %+v, its child under %q", r.Hierarchy, u.FoldedUnder())
	}

	// The manager reads its reviewers off the to-dos, for the machine it folds only.
	s := withKnowledge(&Service{})
	s.todos.todos = map[string]*Todo{"todo_r": {ID: "todo_r", Title: "x",
		Agents: []TodoAgent{{MachineID: "m1", SessionID: "reviewer", Source: sourceReview}}}}
	again := []proto.Session{
		foldRow("lead", proto.StateIdle, nil),
		foldRow("reviewer", proto.StateNeedsYou, func(s *proto.Session) { s.IsSubagent, s.ParentSessionID = true, "lead" }),
	}
	s.foldInventory("m1", again)
	if under, _, _ := s.foldedUnder("m1", "reviewer"); again[0].Hierarchy != nil || under != "" {
		t.Fatalf("a reviewer folded: %+v", again[0].Hierarchy)
	}
	other := []proto.Session{again[0], foldRow("reviewer", proto.StateNeedsYou, func(s *proto.Session) { s.IsSubagent, s.ParentSessionID = true, "lead" })}
	s.foldInventory("m2", other)
	if under, _, _ := s.foldedUnder("m2", "reviewer"); under != "lead" {
		t.Fatal("another machine's session of the reviewer's id was left out")
	}
}

// inTab places a row in pane n of a herdr tab (space, slot); a negative n leaves where it sits unsaid.
func inTab(space, slot string, n int, more ...func(*proto.Session)) func(*proto.Session) {
	return func(s *proto.Session) {
		s.SpaceKind, s.SpaceID, s.SlotID = "herdr", space, slot
		if n >= 0 {
			s.PaneIndex = &n
		}
		for _, f := range more {
			f(s)
		}
	}
}

// A worker pushed on its own keeps folded_as, its lead the workers count, and a card a worker asks names its lead and
// that it comes from a worker; the next complete list without the team drops both (#5180).
func TestFoldSubsetAndInteractionsTabTeam(t *testing.T) {
	s := withKnowledge(&Service{})
	team := []proto.Session{
		foldRow("lead", proto.StateIdle, inTab("w1", "t1", 0)),
		foldRow("worker", proto.StateWorking, inTab("w1", "t1", 1)),
	}
	s.foldInventory("m1", team)
	one := []proto.Session{foldRow("worker", proto.StateNeedsYou, inTab("w1", "t1", 1))}
	s.foldSubset("m1", one)
	if one[0].FoldedUnder() != "lead" || one[0].FoldedAs() != proto.FoldedAsWorker {
		t.Fatalf("a worker on its own lost its fold: %+v", one[0].Hierarchy)
	}
	lead := []proto.Session{foldRow("lead", proto.StateIdle, inTab("w1", "t1", 0))}
	if s.foldSubset("m1", lead); lead[0].Children() != (proto.SessionChildren{Total: 1, Working: 1, Workers: 1}) {
		t.Fatalf("a lead on its own lost its rollup: %+v", lead[0].Hierarchy)
	}
	if ix := s.withTask(proto.Interaction{MachineID: "m1", SessionID: "worker"}); ix.FoldedUnder != "lead" || ix.FoldedAs != proto.FoldedAsWorker {
		t.Fatalf("a worker's card: under %q as %q", ix.FoldedUnder, ix.FoldedAs)
	}
	if ix := s.withTask(proto.Interaction{MachineID: "m1", SessionID: "lead"}); ix.FoldedUnder != "" || ix.FoldedAs != "" {
		t.Fatalf("the lead's card: under %q as %q", ix.FoldedUnder, ix.FoldedAs)
	}
	s.foldInventory("m1", []proto.Session{
		foldRow("lead", proto.StateIdle, inTab("w1", "t1", 0)),
		foldRow("worker", proto.StateOffline, inTab("w1", "t1", 1)),
	})
	if ix := s.withTask(proto.Interaction{MachineID: "m1", SessionID: "worker"}); ix.FoldedUnder != "" || ix.FoldedAs != "" {
		t.Fatalf("a stopped worker's card: under %q as %q", ix.FoldedUnder, ix.FoldedAs)
	}
}

// The list the hub is told folds a tab's workers under its lead, from the rows the node sends (#5180).
func TestPublishedListFoldsTabTeam(t *testing.T) {
	ft := newFleetTestNoStore(t)
	zero, one := 0, 1
	lead := proto.Session{SessionID: "lead", Status: proto.StatusIdle, Cwd: "/w/app", Agent: "claude",
		SpaceKind: "herdr", SpaceID: "w1", SlotID: "t1", PaneIndex: &zero}
	worker := proto.Session{SessionID: "worker", Status: proto.StatusWorking, Cwd: "/w/app", Agent: "codex",
		SpaceKind: "herdr", SpaceID: "w1", SlotID: "t1", PaneIndex: &one}
	ft.sessions("mac", lead, worker)
	var l *proto.Session
	waitFor(t, "the team folded", func() bool {
		list := ft.lastList("mac")
		w := rowNamed(list, "worker")
		l = rowNamed(list, "lead")
		return l != nil && w != nil && w.FoldedUnder() == "lead" && w.FoldedAs() == proto.FoldedAsWorker &&
			l.Children() == (proto.SessionChildren{Total: 1, Working: 1, Workers: 1})
	})
	if l.FoldedState() != proto.StateWorking {
		t.Fatalf("the lead shows %s", l.FoldedState())
	}
}

// End-to-end fleet publishing: when an A2A subagent starts on box for a parent on mac,
// foldInventory folds box's child under mac/lead, updates mac's published parent rollup
// asynchronously, and stamps folded_under_machine_id on box's pending interactions.
func TestPublishedListFoldsCrossMachineSubagent(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.d.add("box", "Box")
	lead := proto.Session{SessionID: "lead", Status: proto.StatusIdle, Cwd: "/w/app", Agent: "claude"}
	ft.sessions("mac", lead)
	waitFor(t, "mac initial list", func() bool {
		return rowNamed(ft.lastList("mac"), "lead") != nil
	})

	// Register durable subagent link in manager index (as a2aStart / a2aLaunched does).
	ft.s.recordA2ASubagent(&a2aTask{
		A2ARow:   db.A2ARow{ID: "task-cross-1", SourceMachine: "mac", SourceSession: "lead", TargetMachine: "box", TargetSession: "sub-box"},
		TaskBody: a2aBody{Launch: &a2aLaunch{CWD: "/code/app", Subagent: true}},
	})
	child := proto.Session{SessionID: "sub-box", Status: proto.StatusWorking, Cwd: "/code/app", Agent: "codex"}
	ft.sessions("box", child)

	waitFor(t, "cross-machine child tagged and folded on box", func() bool {
		k := rowNamed(ft.lastList("box"), "sub-box")
		return k != nil && k.IsSubagent && k.ParentSessionID == "lead" && k.ParentMachineID() == "mac" &&
			k.A2ATaskID() == "task-cross-1" && k.SubagentOrigin() == proto.SubagentOriginA2A &&
			k.FoldedUnder() == "lead" && k.FoldedUnderMachineID() == "mac"
	})
	waitFor(t, "parent rollup updated on mac", func() bool {
		l := rowNamed(ft.lastList("mac"), "lead")
		return l != nil && l.Children() == (proto.SessionChildren{Total: 1, Working: 1}) && l.FoldedState() == proto.StateWorking
	})
	if ix := ft.s.withTask(proto.Interaction{MachineID: "box", SessionID: "sub-box"}); ix.FoldedUnder != "lead" || ix.FoldedUnderMachineID != "mac" {
		t.Fatalf("cross-machine interaction: under=%q underMachine=%q, want lead/mac", ix.FoldedUnder, ix.FoldedUnderMachineID)
	}

	// Child becomes blocked -> parent rollup flips to needs_you.
	child.Status = proto.StatusBlocked
	ft.sessions("box", child)
	waitFor(t, "parent rollup flips to needs_you", func() bool {
		l := rowNamed(ft.lastList("mac"), "lead")
		return l != nil && l.Children() == (proto.SessionChildren{Total: 1, NeedsYou: 1}) && l.FoldedState() == proto.StateNeedsYou
	})

	// Child disappears from box -> mac's parent rollup clears cleanly without leaving stale counts.
	ft.sessions("box")
	waitFor(t, "parent rollup clears when cross-machine child is gone", func() bool {
		l := rowNamed(ft.lastList("mac"), "lead")
		return l != nil && l.Children() == (proto.SessionChildren{}) && l.FoldedState() == proto.StateIdle
	})
}

// Removing a machine hosting cross-machine subagents prunes foldMeta and clears stale rollups on remaining parents.
func TestFoldInventoryPrunesRemovedMachine(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.d.add("box", "Box")
	ft.sessions("mac", proto.Session{SessionID: "lead", Status: proto.StatusIdle, Cwd: "/w/app", Agent: "claude"})
	ft.s.recordA2ASubagent(&a2aTask{
		A2ARow:   db.A2ARow{ID: "task-rm-1", SourceMachine: "mac", SourceSession: "lead", TargetMachine: "box", TargetSession: "sub-box"},
		TaskBody: a2aBody{Launch: &a2aLaunch{CWD: "/code/app", Subagent: true}},
	})
	ft.sessions("box", proto.Session{SessionID: "sub-box", Status: proto.StatusWorking, Cwd: "/code/app", Agent: "codex"})
	waitFor(t, "mac parent rolls up box subagent", func() bool {
		l := rowNamed(ft.lastList("mac"), "lead")
		return l != nil && l.Children() == (proto.SessionChildren{Total: 1, Working: 1})
	})

	// Remove "box" from devices and prune removed fold state.
	ft.d.mu.Lock()
	delete(ft.d.machines, "box")
	ft.d.order = slices.DeleteFunc(ft.d.order, func(id string) bool { return id == "box" })
	ft.d.mu.Unlock()
	ft.s.pruneRemovedFoldMachines()

	waitFor(t, "mac parent rollup clears after box removed", func() bool {
		l := rowNamed(ft.lastList("mac"), "lead")
		return l != nil && l.Children() == (proto.SessionChildren{}) && l.FoldedState() == proto.StateIdle
	})
	ft.s.fleet.foldMu.Lock()
	_, boxKept := ft.s.fleet.foldMeta["box"]
	ft.s.fleet.foldMu.Unlock()
	if boxKept {
		t.Fatal("removed machine stayed in foldMeta")
	}
}

// When a cross-machine parent arrives while its child already holds a pending interaction, foldInventory
// refreshes the pending interaction on the hub with the newly resolved folded_under / folded_under_machine_id.
func TestFoldInventoryRefreshesPendingInteractionOnFoldChange(t *testing.T) {
	ft := newFleetTestNoStore(t)
	ft.d.add("box", "Box")
	ft.s.recordA2ASubagent(&a2aTask{
		A2ARow:   db.A2ARow{ID: "task-ix-1", SourceMachine: "mac", SourceSession: "lead", TargetMachine: "box", TargetSession: "sub-box"},
		TaskBody: a2aBody{Launch: &a2aLaunch{CWD: "/code/app", Subagent: true}},
	})
	// Child arrives BEFORE parent is listed, with an active pending interaction.
	ft.sessions("box", proto.Session{SessionID: "sub-box", Status: proto.StatusBlocked, Cwd: "/code/app", Agent: "codex"})
	ft.s.fleet.mu.Lock()
	ft.s.ixMapLocked()["ix-cross"] = &pending{
		ix:   proto.Interaction{ID: "ix-cross", MachineID: "box", SessionID: "sub-box", Kind: proto.IxPermission, ToolName: "Bash"},
		done: make(chan proto.Resolution, 1),
	}
	ft.s.fleet.mu.Unlock()

	// Parent arrives on mac -> fold changes for box/sub-box -> pending card is republished with folded_under_machine_id="mac".
	ft.sessions("mac", proto.Session{SessionID: "lead", Status: proto.StatusIdle, Cwd: "/w/app", Agent: "claude"})
	waitFor(t, "pending interaction refreshed with cross-machine fold", func() bool {
		for _, raw := range ft.toldOf(assistantwire.EventFleetInteraction) {
			var p assistantwire.FleetInteraction
			if json.Unmarshal(raw, &p) == nil && p.Interaction.ID == "ix-cross" && p.Interaction.FoldedUnder == "lead" && p.Interaction.FoldedUnderMachineID == "mac" {
				return true
			}
		}
		return false
	})
}

// Adding an outgoing cross-machine edge to an already-cached parent machine is never treated as a
// cache hit even when foldMeta[machine] was already pre-populated with identical entries (e.g. seeded).
func TestFoldInventoryAddedOutgoingEdgeIsCacheMiss(t *testing.T) {
	s := withKnowledge(&Service{})
	macList := []proto.Session{foldRow("lead", proto.StateIdle, func(r *proto.Session) { r.MachineID = "mac" })}
	relayList := []proto.Session{foldRow("mid", proto.StateWorking, func(r *proto.Session) {
		r.MachineID, r.IsSubagent, r.ParentSessionID = "relay", true, "lead"
		r.SetParentMachineID("mac")
	})}
	// Simulate both machines already cached in foldMeta (e.g. via seeding) without the relay -> mac edge recorded yet.
	s.fleet.foldMu.Lock()
	s.fleet.foldMeta = map[string][]fleetinventory.Entry{
		"mac":   fleetinventory.Entries(macList, nil),
		"relay": fleetinventory.Entries(relayList, nil),
	}
	s.fleet.folds = map[string]fleetinventory.Fold{}
	s.fleet.foldMu.Unlock()

	s.foldInventory("relay", relayList)
	if relayList[0].FoldedUnder() != "lead" || relayList[0].FoldedUnderMachineID() != "mac" {
		t.Fatalf("added outgoing edge was short-circuited: folded=%q machine=%q", relayList[0].FoldedUnder(), relayList[0].FoldedUnderMachineID())
	}
	s.fleet.foldMu.Lock()
	macFold := s.fleet.folds["mac"]
	s.fleet.foldMu.Unlock()
	macFold.Apply(macList)
	if got := macList[0].Children(); got != (proto.SessionChildren{Total: 1, Working: 1}) {
		t.Fatalf("parent rollup not computed after added outgoing edge: %+v", got)
	}
}

// Concurrent local parent folding and cross-machine child arrival must never overwrite the parent's
// cross-machine rollup when rechecking cross-machine membership under foldMu.
func TestFoldInventoryLocalRecheckDoesNotClobberConcurrentCrossChild(t *testing.T) {
	for range 32 {
		s := withKnowledge(&Service{})
		macRows := func() []proto.Session {
			return []proto.Session{foldRow("lead", proto.StateIdle, func(r *proto.Session) { r.MachineID = "mac" })}
		}
		boxRows := func() []proto.Session {
			return []proto.Session{foldRow("sub", proto.StateWorking, func(r *proto.Session) {
				r.MachineID, r.IsSubagent, r.ParentSessionID = "box", true, "lead"
				r.SetParentMachineID("mac")
			})}
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.foldInventory("box", boxRows())
		}()
		s.foldInventory("mac", macRows())
		<-done

		// Final settled fold for mac (after both goroutines finish, regardless of arrival order) MUST include box/sub.
		s.foldInventory("mac", macRows())
		s.fleet.foldMu.Lock()
		fold := s.fleet.folds["mac"]
		s.fleet.foldMu.Unlock()
		list := macRows()
		fold.Apply(list)
		if got := list[0].Children(); got != (proto.SessionChildren{Total: 1, Working: 1}) {
			t.Fatalf("concurrent local fold clobbered cross-machine rollup: %+v", got)
		}
	}
}
