//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"testing"
)

func newClearPreflightFixture(t *testing.T, row proto.Session, turnState map[string]any) (*Service, *memClearSwitchStore, *devsOver) {
	t.Helper()
	base := &memStore{}
	st := &memClearSwitchStore{
		memLogicalStore: &memLogicalStore{
			Store: base,
			convs: map[[2]string]*db.LogicalConversation{
				{"server", "lead-chat"}: {
					MachineID: "server",
					SessionID: "lead-chat",
					Epoch:     1,
					Segments: []logwire.Segment{
						reloadSegment("seg-1", 1, "lead-chat", "agy", "agy", "active"),
					},
				},
			},
		},
	}
	devices := clearTestDevices(true)
	node := devices.add("server", "Fixture")
	row.SessionID = "lead-chat"
	row.Assistant = true
	if row.Cwd == "" {
		row.Cwd = "/home/u/.persona/assistant"
	}
	if row.Agent == "" {
		row.Agent = "agy"
	}
	if row.Launcher == "" {
		row.Launcher = "agy"
	}
	devices.setSessions("server", []proto.Session{row})
	node.call = func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case DeviceSessionGet:
			return map[string]any{"session": row, "ok": true}, nil
		case "assistant.segment.turn":
			return turnState, nil
		case "assistant.segment.check":
			return devicewire.SegmentTarget{Registered: true, Engine: "agy", SupervisionPolicy: true, Prepare: true}, nil
		default:
			return map[string]bool{"ok": true}, nil
		}
	}
	f := newFakeHub().withMachine()
	f.mu.Lock()
	f.known["lead-chat"] = true
	f.mu.Unlock()
	f.setSessions("server", row)
	s := newServiceOn(t, f, st)
	setSettings(t, s, func(cfg *Settings) {
		cfg.MachineID = "server"
		cfg.Main = "main-chat"
		cfg.Leaders = []string{"lead-chat"}
	})
	s.devs = logicalTestDevices(devices, s)
	return s, st, devices
}

func TestDirectionClearPreflightWithoutDB(t *testing.T) {
	t.Run("at-rest node statuses clear even with stale hub row or legacy unverified reason", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			rowStatus string
			turnState map[string]any
		}{
			{
				name:      "done node with unknown hub row and legacy unverified reason",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
			},
			{
				name:      "done node with stale working hub row and legacy unverified reason",
				rowStatus: proto.StatusWorking,
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
			},
			{
				name:      "interrupted node with unknown hub row",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusInterrupted},
			},
			{
				name:      "offline node with unknown hub row",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusOffline},
			},
			{
				name:      "idle node with stale working hub row",
				rowStatus: proto.StatusWorking,
				turnState: map[string]any{"status": proto.StatusIdle},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, st, _ := newClearPreflightFixture(t, proto.Session{Status: tc.rowStatus}, tc.turnState)
				status, out := clearTestPost(t, s, "lead-chat", "")
				if status != http.StatusOK || out["phase"] != "accepted" || st.begun != 1 {
					t.Fatalf("expected 200 accepted and switch begun, got HTTP %d begun=%d body=%v", status, st.begun, out)
				}
			})
		}
	})

	t.Run("running turn without turn ID still refuses with 409 segment_turn_unverified and never interrupts", func(t *testing.T) {
		s, st, devices := newClearPreflightFixture(
			t,
			proto.Session{Status: proto.StatusWorking},
			map[string]any{"status": proto.StatusWorking, "reason": "segment_turn_unverified"},
		)
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_turn_unverified" || st.begun != 0 {
			t.Fatalf("expected 409 segment_turn_unverified, got HTTP %d begun=%d body=%v", status, st.begun, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.interrupt"); len(calls) != 0 {
			t.Fatalf("must not call assistant.segment.interrupt: %s", calls)
		}
		if calls := devices.callsTo("server", "session.interrupt"); len(calls) != 0 {
			t.Fatalf("must not call session.interrupt: %s", calls)
		}
		if calls := devices.callsTo("server", "assistant.segment.prepare"); len(calls) != 0 {
			t.Fatalf("must not call assistant.segment.prepare: %s", calls)
		}
	})

	t.Run("unknown node status fails closed even when hub row says idle", func(t *testing.T) {
		s, st, _ := newClearPreflightFixture(
			t,
			proto.Session{Status: proto.StatusIdle},
			map[string]any{"status": proto.StatusUnknown, "reason": "segment_turn_unverified"},
		)
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_turn_unverified" || st.begun != 0 {
			t.Fatalf("expected fail-closed 409 segment_turn_unverified, got HTTP %d begun=%d body=%v", status, st.begun, out)
		}
	})

	t.Run("node and hub non-turn busy states report specific refusal codes instead of segment_turn_unverified", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			row       proto.Session
			turnState map[string]any
			want      string
		}{
			{
				name:      "hub background work",
				row:       proto.Session{Status: proto.StatusDone, Background: []proto.BackgroundTask{{ID: "bg-1", Kind: "monitor"}}},
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
				want:      "segment_background_work",
			},
			{
				name:      "hub queued input",
				row:       proto.Session{Status: proto.StatusDone, Queued: []string{"queued message"}},
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
				want:      "busy",
			},
			{
				name:      "hub compaction running",
				row:       proto.Session{Status: proto.StatusDone, Compaction: &proto.Compaction{State: proto.CompactionRunning}},
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
				want:      "busy",
			},
			{
				name:      "hub session starting",
				row:       proto.Session{Status: proto.StatusDone, Starting: true},
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
				want:      "busy",
			},
			{
				name:      "node reported background work on done status",
				row:       proto.Session{Status: proto.StatusDone},
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_background_work"},
				want:      "segment_background_work",
			},
			{
				name:      "node reported busy on done status",
				row:       proto.Session{Status: proto.StatusDone},
				turnState: map[string]any{"status": proto.StatusDone, "reason": "busy"},
				want:      "busy",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, st, _ := newClearPreflightFixture(t, tc.row, tc.turnState)
				status, out := clearTestPost(t, s, "lead-chat", "")
				if status != http.StatusConflict || out["code"] != tc.want || st.begun != 0 {
					t.Fatalf("expected 409 %s, got HTTP %d begun=%d body=%v", tc.want, status, st.begun, out)
				}
			})
		}
	})
}
