//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The finished push's decision and the unified states (fleet_push.go, fleet.go), moved from the hub's tests.

// The question and the turn have independent lifetimes. Exercise the inventory used by
// both the assistant conversation snapshot and the published Agent lists.
func TestPendingCardUnseenResult(t *testing.T) {
	ft := newFleetTestNoStore(t)
	at := time.Now().UTC()
	ft.hold(proto.Interaction{ID: "question", MachineID: "m1", SessionID: "chat", Kind: proto.IxQuestion})
	for _, tc := range []struct {
		name, status, reply, failure string
		archived                     bool
		seen                         time.Time
		want                         bool
	}{
		{"finished after asking", proto.StatusDone, "The draft is ready.", "", false, time.Time{}, true},
		{"previously opened", proto.StatusDone, "The draft is ready.", "", false, at.Add(-3 * time.Second), true},
		{"seen within clock slack", proto.StatusDone, "The draft is ready.", "", false, at.Add(-2 * time.Second), false},
		{"archived finished reply", proto.StatusDone, "The draft is ready.", "", true, time.Time{}, false},
		{"still asking", proto.StatusWorking, "An earlier reply", "", false, time.Time{}, false},
		{"waiting for permission", proto.StatusBlocked, "An earlier reply", "", false, time.Time{}, false},
		{"seen on host", proto.StatusIdle, "The draft is ready.", "", false, time.Time{}, false},
		{"failed turn", proto.StatusDone, "An earlier reply", "model error", false, time.Time{}, false},
		{"no reply", proto.StatusDone, "", "", false, time.Time{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft.s.fleet.mu.Lock()
			ft.s.fleet.seen = map[[2]string]time.Time{{"m1", "chat"}: tc.seen}
			ft.s.fleet.mu.Unlock()
			raw := proto.Session{SessionID: "chat", Status: tc.status, Archived: tc.archived, UpdatedAt: at, LastText: tc.reply, TurnError: tc.failure}
			row := ft.s.decorateInventory("m1", []proto.Session{raw}, false)[0]
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Contains(string(data), `"unseen_result":true`)
			if got != tc.want || row.State != proto.StateNeedsYou || row.PendingInteractions != 1 {
				t.Errorf("unseen result %t, state %q, cards %d", got, row.State, row.PendingInteractions)
			}
		})
	}
}

func TestPublishedStateMarksIgnoreReads(t *testing.T) {
	const machine = "mac"
	reads := []struct {
		name string
		read func(*testing.T, *Service) ([]proto.Session, error)
	}{
		{"decoratedInto", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			kept := map[string][]proto.Session{machine: make([]proto.Session, 0, 2)}
			s.fleetLive().FleetInputsInto(kept)
			return kept[machine], nil
		}},
		{"decorated", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			return s.decorated(machine), nil
		}},
		{"decoratedApart", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			shown, _, _ := s.decoratedApart(machine, s.archiveMark())
			return shown, nil
		}},
		{"listedSessions", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			return s.listedSessions(context.Background(), machine)
		}},
		{"listedSession", func(t *testing.T, s *Service) ([]proto.Session, error) {
			var rows []proto.Session
			for _, id := range []string{"changed", "new"} {
				row, ok := s.listedSession(machine, id)
				if !ok {
					t.Fatalf("missing %s", id)
				}
				rows = append(rows, row)
			}
			return rows, nil
		}},
		{"todoRunSessions", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			return s.todoRunSessions(context.Background(), machine, map[string]bool{"changed": true, "new": true, "absent": true})
		}},
		{"foldSeedMachine", func(t *testing.T, s *Service) ([]proto.Session, error) {
			want := fleetinventory.Entries([]proto.Session{{SessionID: "changed", State: proto.StateWorking}, {SessionID: "new", State: proto.StateIdle}}, nil)
			if entries := s.foldSeedMachine(machine); !slices.Equal(entries, want) {
				t.Fatalf("fold seed did not see the transient rows: %+v", entries)
			}
			return nil, nil // fold entries do not keep StateSince
		}},
		{"incompleteWithPublishOption", func(_ *testing.T, s *Service) ([]proto.Session, error) {
			rows, _ := s.nodeSessions(machine, nil, false)
			return s.decorateInventory(machine, rows, false, inventoryOption{publish: true}), nil
		}},
	}
	for _, tc := range reads {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			s := ft.s
			stable := []proto.Session{{SessionID: "changed", Status: proto.StatusIdle}, {SessionID: "absent", Status: proto.StatusOffline}}
			ft.d.setSessions(machine, stable)
			s.publishListAtArchiveMark(machine)
			first := ft.lastList(machine)
			if marks := s.fleet.stateMarks.Len(); len(first) != len(stable) || marks != len(stable) {
				t.Fatalf("first publish told %d rows and kept %d marks, want %d of each", len(first), marks, len(stable))
			}
			marks := make(map[string]fleetstate.Mark, len(stable))
			for _, row := range stable {
				mark, ok := s.fleet.stateMarks.Get(machine, row.SessionID)
				if !ok {
					t.Fatalf("first publish did not mark %s", row.SessionID)
				}
				marks[row.SessionID] = mark
			}
			s.fleet.hooked = map[[2]string]bool{{machine, "absent"}: true}
			ft.d.setSessions(machine, []proto.Session{{SessionID: "changed", Status: proto.StatusWorking}, {SessionID: "new", Status: proto.StatusIdle}})
			before := time.Now()
			rows, err := tc.read(t, s)
			after := time.Now()
			if err != nil {
				t.Fatal(err)
			}
			if tc.name != "foldSeedMachine" {
				if len(rows) != 2 || rows[0].SessionID != "changed" || rows[0].State != proto.StateWorking || rows[1].SessionID != "new" {
					t.Fatalf("read did not see the transient rows: %+v", rows)
				}
				if !rows[0].StateSince.Equal(first[0].StateSince) {
					t.Fatalf("read used %v for a marked row, want published %v", rows[0].StateSince, first[0].StateSince)
				}
				if got := rows[1].StateSince; got.Before(before) || got.After(after) {
					t.Fatalf("unmarked row's read time %v is outside [%v, %v]", got, before, after)
				}
			}
			for id, want := range marks {
				if got, ok := s.fleet.stateMarks.Get(machine, id); !ok || got != want {
					t.Errorf("read changed the published mark for %s: %+v, want %+v", id, got, want)
				}
			}
			if s.fleet.stateMarks.Len() != len(marks) || !s.hasHooks(machine, stable[1]) {
				t.Error("read changed the number of marks or lost a hook flag")
			}
			ft.d.setSessions(machine, stable)
			again, known := s.publishListAtArchiveMark(machine)
			if !known || !slices.EqualFunc(again, first, func(a, b proto.Session) bool {
				return a.SessionID == b.SessionID && a.State == b.State && a.StateSince.Equal(b.StateSince)
			}) {
				t.Errorf("unchanged publish after read: got %+v, want %+v", again, first)
			}
			if got := len(ft.toldOf(assistantwire.EventFleetSessions)); got != 1 {
				t.Errorf("read or unchanged publish sent another list: %d publishes, want 1", got)
			}
		})
	}
}

func TestPublishedStateMarksTrackPublish(t *testing.T) {
	for _, apart := range []bool{false, true} {
		t.Run(fmt.Sprintf("archivedApart=%t", apart), func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			ft.f.setHello(func(h *Hello) { h.ArchivedApart = apart })
			ft.d.setSessions("mac", []proto.Session{{SessionID: "changed", Status: proto.StatusIdle}, {SessionID: "gone", Status: proto.StatusOffline}})
			ft.s.publishListAtArchiveMark("mac")
			first := ft.lastList("mac")
			if len(first) != 2 || first[0].StateSince.IsZero() {
				t.Fatalf("first publish: %+v", first)
			}
			gone := [2]string{"mac", "gone"}
			ft.s.fleet.hooked = map[[2]string]bool{gone: true}
			if _, ok := ft.s.fleet.stateMarks.Get(gone[0], gone[1]); !ok {
				t.Fatal("first publish did not mark gone")
			}
			ft.d.setSessions("mac", []proto.Session{{SessionID: "changed", Status: proto.StatusWorking}})
			ft.s.publishListAtArchiveMark("mac")
			latest := ft.lastList("mac")
			if len(latest) != 1 || latest[0].State != proto.StateWorking || !latest[0].StateSince.After(first[0].StateSince) {
				t.Fatalf("state change after %v: %+v", first[0].StateSince, latest)
			}
			if _, ok := ft.s.fleet.stateMarks.Get(gone[0], gone[1]); ok || ft.s.hasHooks("mac", first[1]) {
				t.Fatal("publish kept a removed session's mark or hook flag")
			}
		})
	}
}

func TestPublishedStateMarksKeepUnlistedOnIncompleteList(t *testing.T) {
	full := []proto.Session{{SessionID: "keep", Status: proto.StatusIdle}, {SessionID: "changed", Status: proto.StatusIdle}, {SessionID: "missing", Status: proto.StatusOffline}}
	partial := []proto.Session{{SessionID: "keep", Status: proto.StatusIdle}, {SessionID: "changed", Status: proto.StatusWorking}}
	mutate := func(d *fleetDevs, fn func(*fleetNode)) { d.mu.Lock(); fn(d.machines["mac"]); d.mu.Unlock() }
	for _, tc := range []struct {
		name         string
		apply, clear func(*fleetNode)
	}{
		{"reconnecting_unlisted", func(n *fleetNode) { n.unlisted = true }, func(n *fleetNode) { n.unlisted = false }},
		{"offline", func(n *fleetNode) { n.away = true }, func(n *fleetNode) { n.away = false }},
		{"grace_window", func(n *fleetNode) { n.shownUntil = time.Now().Add(time.Minute) }, func(n *fleetNode) { n.shownUntil = time.Time{} }},
		{"node_incomplete", func(n *fleetNode) { n.incomplete = true }, func(n *fleetNode) { n.incomplete = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			ft.d.setSessions("mac", full)
			ft.s.publishListAtArchiveMark("mac")
			ft.s.fleet.hooked = map[[2]string]bool{{"mac", "missing"}: true}
			wantMissing, ok := ft.s.fleet.stateMarks.Get("mac", "missing")
			mutate(ft.d, tc.apply)
			ft.d.setSessions("mac", partial)
			ft.s.publishListAtArchiveMark("mac")
			if got, gok := ft.s.fleet.stateMarks.Get("mac", "changed"); !ok || !gok || got.State() != proto.StateWorking {
				t.Fatalf("listed session mark not updated during %s: %+v ok=%v", tc.name, got, gok)
			}
			if got, ok := ft.s.fleet.stateMarks.Get("mac", "missing"); !ok || got != wantMissing || !ft.s.hasHooks("mac", proto.Session{SessionID: "missing"}) {
				t.Fatalf("incomplete publish during %s pruned unlisted session: mark=%+v ok=%v want=%+v", tc.name, got, ok, wantMissing)
			}
			mutate(ft.d, tc.clear)
			ft.d.setSessions("mac", full)
			ft.s.publishListAtArchiveMark("mac")
			if got, ok := ft.s.fleet.stateMarks.Get("mac", "missing"); !ok || got != wantMissing {
				t.Fatalf("recovery reset unlisted session mark: got=%+v ok=%v want=%+v", got, ok, wantMissing)
			}
			ft.d.setSessions("mac", full[:1])
			ft.s.publishListAtArchiveMark("mac")
			if _, ok := ft.s.fleet.stateMarks.Get("mac", "missing"); ok || ft.s.hasHooks("mac", proto.Session{SessionID: "missing"}) {
				t.Fatal("complete publish after recovery did not prune removed session")
			}
		})
	}
	t.Run("atomic_snapshot_ignores_later_complete_flip", func(t *testing.T) {
		ft := newFleetTestNoStore(t)
		ft.d.setSessions("mac", full)
		ft.s.publishListAtArchiveMark("mac")
		want, ok := ft.s.fleet.stateMarks.Get("mac", "missing")
		mutate(ft.d, func(n *fleetNode) { n.incomplete = true })
		ft.d.setSessions("mac", partial)
		ft.s.devs = &toctouHeldDevs{ft.d, func() { mutate(ft.d, func(n *fleetNode) { n.incomplete, n.sessions = false, full }) }}
		ft.s.publishListAtArchiveMark("mac")
		if got, still := ft.s.fleet.stateMarks.Get("mac", "missing"); !ok || !still || got != want {
			t.Fatalf("stale incomplete snapshot pruned mark: got=%+v ok=%v want=%+v", got, still, want)
		}
	})
	t.Run("logical_index_node_incomplete", func(t *testing.T) {
		ft, _ := newLogicalIndexFleet(t, false)
		ft.s.publishListAtArchiveMark("mac")
		want, ok := ft.s.fleet.stateMarks.Get("mac", "offline")
		mutate(ft.d, func(n *fleetNode) { n.incomplete = true })
		ft.d.setSessions("mac", partial)
		ft.s.publishListAtArchiveMark("mac")
		if got, still := ft.s.fleet.stateMarks.Get("mac", "offline"); !ok || !still || got != want {
			t.Fatalf("logical index incomplete publish pruned mark: got=%+v ok=%v want=%+v", got, still, want)
		}
	})
}

type toctouHeldDevs struct {
	*fleetDevs
	onHeld func()
}

func (d *toctouHeldDevs) HeldMessages(m string, lang i18n.Lang) map[string][]proto.UndeliveredMessage {
	if d.onHeld != nil {
		d.onHeld()
		d.onHeld = nil
	}
	return d.fleetDevs.HeldMessages(m, lang)
}

func TestWaitKeyUsesPublishedStateMarks(t *testing.T) {
	s := newFleetTestNoStore(t).s
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	row := proto.Session{MachineID: "mac", SessionID: "run", State: proto.StateNeedsYou, StateSince: at.Add(time.Second)}
	if got := s.waitKey("mac", "run", row); got != "" {
		t.Fatalf("unpublished wait got key %q", got)
	}
	s.fleet.interactions = map[string]*pending{"card": {ix: proto.Interaction{MachineID: "mac", SessionID: "run"}}}
	if got := s.waitKey("mac", "run", row); got != "run|card" {
		t.Fatalf("wait on an unpublished card got key %q, want run|card", got)
	}
	delete(s.fleet.interactions, "card")
	s.fillStateMarks("mac", []proto.Session{{SessionID: "run", State: proto.StateWorking}}, at, fleetstate.FillPublishComplete())
	if got := s.waitKey("mac", "run", row); got != "" {
		t.Fatalf("wait read ahead of the published state got key %q", got)
	}
	s.fillStateMarks("mac", []proto.Session{row}, at.Add(time.Minute), fleetstate.FillPublishComplete())
	want := "run|" + row.State + "@" + at.Add(time.Minute).Format(time.RFC3339Nano)
	if got := s.waitKey("old-mac", "run", row); got != want {
		t.Fatalf("published wait got key %q, want %q", got, want)
	}
	legacy := &Service{}
	want = "run|" + row.State + "@" + row.StateSince.Format(time.RFC3339Nano)
	if got := legacy.waitKey("mac", "run", row); got != want {
		t.Fatalf("hub wait got key %q, want %q", got, want)
	}
}

// The history keeps that a secret field was filled in, not what with; the answer itself is not changed.
func TestSnapshotPartsTheFleetReads(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s
	ref := func(sid string) SessionRef { return SessionRef{MachineID: "mac", SessionID: sid} }
	s.fleetTakeSnapshot(Snapshot{Partial: true, Sessions: []SessionView{{MachineID: "mac", SessionID: "provisional"}}})
	if _, ok := s.fleet.rep.sessions["provisional"]; !ok || s.fleet.rep.got {
		t.Fatal("first partial snapshot did not provide provisional session views")
	}
	s.fleetTakeSnapshot(Snapshot{
		Sessions: []SessionView{{MachineID: "mac", SessionID: "t1", Title: "Saved title", OpenedBy: "example"}},
		Inbox:    &assistantwire.InboxReport{Agents: []SessionRef{ref("in1")}},
		Todos: &TodoReport{Links: []TodoLink{{MachineID: "mac", SessionID: "t1", TodoID: "td1", Title: "发版", Task: true}},
			Quiet: []SessionRef{ref("q1")}},
		Channels: &ChannelsReport{Turns: []ChannelTurn{{MachineID: "mac", SessionID: "c1"}}},
	})
	if !s.isInboxAgent("in1") || s.isInboxAgent("t1") || s.fleet.rep.sessions["provisional"].SessionID != "" {
		t.Fatal("isInboxAgent, or the complete report kept the seeded cache's provisional view")
	}
	if !s.quietSession("mac", "q1") || s.quietSession("mac", "t1") {
		t.Fatal("quietSession")
	}
	if got := s.withTask(proto.Interaction{MachineID: "mac", SessionID: "t1"}); got.TaskTitle != "发版" {
		t.Fatalf("withTask %+v", got)
	}
	if !s.channelAnsweredPush("c1") || s.channelAnsweredPush("t1") {
		t.Fatal("channelAnsweredPush")
	}
	s.fleetTakeSnapshot(Snapshot{Partial: true, Sessions: []SessionView{{MachineID: "mac", SessionID: "t1"}}})
	if got := s.fleet.rep.sessions["t1"]; got.Title != "Saved title" || got.OpenedBy != "example" {
		t.Fatalf("partial snapshot lost the previous view: %+v", got)
	}
	if !s.isInboxAgent("in1") || !s.quietSession("mac", "q1") {
		t.Fatal("a snapshot without the parts forgot them")
	}
	s.fleetTakeSnapshot(Snapshot{Inbox: &assistantwire.InboxReport{}, Todos: &TodoReport{}})
	if s.isInboxAgent("in1") || s.quietSession("mac", "q1") || len(s.fleet.rep.sessions) != 0 {
		t.Fatal("what the snapshot no longer has")
	}
}

func TestFleetKeepSnapshotPartialDoesNotSkipSeed(t *testing.T) {
	ctx, ft := t.Context(), newFleetTest(t)
	if err := ft.st.PutSetting(ctx, originsKey, map[string]*convOrigin{"conv-1": {MachineID: "mac", Origin: OriginUser}}); err != nil {
		t.Fatal(err)
	}
	s := ft.s
	s.fleetKeepSnapshot(Snapshot{Partial: true, Sessions: []SessionView{{MachineID: "mac", SessionID: "provisional"}}})
	if s.fleet.rep.got || s.fleet.rep.sessions["provisional"].SessionID == "" {
		t.Fatal("the initial partial snapshot did not stay provisional")
	}
	s.viewConversations(withRequestDevices(ctx, Device{ID: "mac"}), Settings{MachineID: "mac"}, false, "")
	if got := s.fleet.rep.sessions["conv-1"]; got.Origin != OriginUser || !s.fleet.rep.seedComplete || s.fleet.rep.sessions["provisional"].SessionID == "" {
		t.Fatalf("seed after partial snapshot kept no provisional view or missed the book: complete=%t view=%+v", s.fleet.rep.seedComplete, got)
	}
}

// A live terminal row whose node kept StatusBlocked (for example, a generic dialog or approval overlay confirmed by
// the node's screen read, or before an approval card reaches the manager) must remain StateNeedsYou in the assistant
// even when PendingInteractions is 0 and ActivityAt keeps advancing.
func TestDecorateInventoryPreservesNodeBlockedStatus(t *testing.T) {
	ft := newFleetTestNoStore(t)
	s := ft.s

	makeRaw := func(status string, activityAt time.Time) proto.Session {
		at := activityAt
		return proto.Session{
			SessionID: "s1", Agent: "codex", CodexRoute: "terminal", AsksRead: true,
			Status: status, AttentionReason: "waiting",
			Activity: "Running command", ActivityAt: &at,
			UpdatedAt: activityAt,
		}
	}

	// Simulate the session already being in StateNeedsYou for 20s while ActivityAt advances.
	s.fleet.mu.Lock()
	s.fleet.stateMarks.Set("m1", "s1", proto.StateNeedsYou, time.Now().Add(-20*time.Second))
	s.fleet.mu.Unlock()

	for pass := 1; pass <= 2; pass++ {
		out := s.decorateInventory("m1", []proto.Session{makeRaw(proto.StatusBlocked, time.Now().Add(-time.Second))}, true)
		if len(out) != 1 || out[0].State != proto.StateNeedsYou || out[0].Status != proto.StatusBlocked {
			t.Fatalf("pass %d: got state=%s status=%s, want needs_you/blocked", pass, out[0].State, out[0].Status)
		}
	}

	// Once the node clears stale StatusBlocked after a fresh screen read and reports StatusWorking, the row becomes working.
	outWorking := s.decorateInventory("m1", []proto.Session{makeRaw(proto.StatusWorking, time.Now().Add(-time.Second))}, true)
	if len(outWorking) != 1 || outWorking[0].State != proto.StateWorking || outWorking[0].Status != proto.StatusWorking {
		t.Fatalf("node-validated working: got state=%s status=%s, want working", outWorking[0].State, outWorking[0].Status)
	}
}
