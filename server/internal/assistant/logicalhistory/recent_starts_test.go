package logicalhistory

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
)

type recentStartStubDevices struct {
	ports.Devices
	sessions map[string][]proto.Session
	onCall   func(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error)
}

func (s *recentStartStubDevices) Has(machine string) bool         { return machine == "devbox" }
func (s *recentStartStubDevices) Canonical(machine string) string { return machine }
func (s *recentStartStubDevices) Summary(machine string) (devices.Summary, bool) {
	if machine != "devbox" {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: "devbox", Online: true, Reachable: true}, true
}
func (s *recentStartStubDevices) Shown(machine string) (devices.Shown, bool) {
	return devices.Shown{Listed: true}, machine == "devbox"
}
func (s *recentStartStubDevices) Session(machine, id string) (proto.Session, bool) {
	for _, row := range s.sessions[machine] {
		if row.SessionID == id {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (s *recentStartStubDevices) Sessions(machine string) ([]proto.Session, bool) {
	return append([]proto.Session(nil), s.sessions[machine]...), machine == "devbox"
}
func (s *recentStartStubDevices) AppendSessions(dst []proto.Session, machine string) ([]proto.Session, bool) {
	return append(dst, s.sessions[machine]...), machine == "devbox"
}
func (s *recentStartStubDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if s.onCall != nil {
		return s.onCall(ctx, machine, method, raw)
	}
	return nil, nil
}
func (s *recentStartStubDevices) Request(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall && method != devicewire.MethodRetireCall {
		return nil, false, nil
	}
	var p devicewire.NodeCall
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, true, err
	}
	out, err := s.CallNode(ctx, p.MachineID, p.Method, p.Params)
	return out, true, err
}

type recentStartWiring struct {
	DeviceServices
	devLayer ports.Devices
}

func (w recentStartWiring) DeviceLayer() ports.Devices            { return w.devLayer }
func (recentStartWiring) PhysicalAliases(machine string) []string { return []string{machine} }
func (recentStartWiring) PhysicalLogicalIndex(map[[2]string]*db.LogicalConversation, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (recentStartWiring) LogicalCall(context.Context, string, string, json.RawMessage) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (recentStartWiring) ForgetSearchRefusals() {}

func TestLogicalDevicesObservesAssistantStartUntilNodeListsIt(t *testing.T) {
	devs := &recentStartStubDevices{
		sessions: map[string][]proto.Session{"devbox": {}},
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != "assistant.send" {
				return json.RawMessage(`{}`), nil
			}
			return json.RawMessage(`{"session_id":"0cc1bb7d-8fef-45bf-a645-ea48416b0aa5","permission_mode":"bypassPermissions"}`), nil
		},
	}
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	ld := NewLogicalDevices(devs, c)
	c.devices = recentStartWiring{devLayer: ld}

	reqRaw, _ := json.Marshal(map[string]any{
		"cwd":      "/home/user/.persona/assistant",
		"launcher": "claude",
		"model":    "claude-opus",
		"text":     "Check the source code",
	})
	if _, err := ld.CallNode(context.Background(), "devbox", "assistant.send", reqRaw); err != nil {
		t.Fatalf("CallNode(assistant.send): %v", err)
	}

	// 1. Before node lists it, ReadSession and ReadSessionsSnapshot both return the newly started row.
	row, ok, err := ld.ReadSession("devbox", "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5", false)
	if err != nil || !ok || !row.Assistant || row.Status != proto.StatusWorking || row.Launcher != "claude" {
		t.Fatalf("ReadSession before node list = (%+v, ok=%v, err=%v)", row, ok, err)
	}
	list, found, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || !found || len(list) != 1 || list[0].SessionID != "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5" {
		t.Fatalf("ReadSessionsSnapshot before node list = (%+v, found=%v, err=%v)", list, found, err)
	}

	// 2. Follow-up sends (with non-empty session_id) do not fabricate new recent-start entries.
	followRaw, _ := json.Marshal(map[string]any{"session_id": "existing-chat", "text": "hello"})
	if _, err := ld.CallNode(context.Background(), "devbox", "assistant.send", followRaw); err != nil {
		t.Fatalf("follow-up CallNode: %v", err)
	}

	// 3. Once the node reports the real row, the real row replaces and clears the fallback.
	devs.sessions["devbox"] = []proto.Session{{
		MachineID: "devbox",
		SessionID: "0cc1bb7d-8fef-45bf-a645-ea48416b0aa5",
		Assistant: true,
		Title:     "Real node title",
		Status:    proto.StatusIdle,
		State:     proto.StateIdle,
	}}
	list, found, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || !found || len(list) != 1 || list[0].Title != "Real node title" || list[0].Status != proto.StatusIdle {
		t.Fatalf("ReadSessionsSnapshot after node list = (%+v, found=%v, err=%v)", list, found, err)
	}
	devs.sessions["devbox"] = nil
	list, _, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
	if err != nil || len(list) != 0 {
		t.Fatalf("ReadSessionsSnapshot after reconciliation = (%+v, err=%v), want empty", list, err)
	}
}

func TestLogicalDevicesObservesWorkSessionStartAndClose(t *testing.T) {
	for _, startMethod := range []string{"session.start", devicewire.MethodStartWorkSession} {
		t.Run(startMethod, func(t *testing.T) {
			const sid = "1aa2bb3c-4dd5-4678-9abc-def012345678"
			devs := &recentStartStubDevices{
				sessions: map[string][]proto.Session{"devbox": {}},
				onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
					if method == startMethod {
						return json.Marshal(map[string]any{
							"session": proto.Session{
								SessionID:        sid,
								Agent:            "claude",
								Cwd:              "/workspace/repo",
								Status:           proto.StatusIdle,
								Starting:         true,
								StartedByPersona: true,
							},
						})
					}
					return json.RawMessage(`{"ok":true}`), nil
				},
			}
			base := platformtest.NewBase(t)
			c := New(fakeHost{base})
			c.devices = recentStartWiring{}
			ld := NewLogicalDevices(devs, c)

			if _, err := ld.CallNode(context.Background(), "devbox", startMethod, json.RawMessage(`{"cwd":"/workspace/repo"}`)); err != nil {
				t.Fatalf("CallNode(%s): %v", startMethod, err)
			}

			// Immediately visible before sessions.list catches up.
			row, ok, err := ld.ReadSession("devbox", sid, false)
			if err != nil || !ok || row.Assistant || row.Agent != "claude" || !row.Starting {
				t.Fatalf("ReadSession after %s = (%+v, ok=%v, err=%v)", startMethod, row, ok, err)
			}
			list, found, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
			if err != nil || !found || len(list) != 1 || list[0].SessionID != sid {
				t.Fatalf("ReadSessionsSnapshot after %s = (%+v, found=%v, err=%v)", startMethod, list, found, err)
			}

			// Explicit close clears the temporary recent-start entry immediately.
			closeRaw, _ := json.Marshal(map[string]any{"session_id": sid})
			if _, err := ld.CallNode(context.Background(), "devbox", "session.close", closeRaw); err != nil {
				t.Fatalf("CallNode(session.close): %v", err)
			}
			list, _, _, _, err = ld.ReadSessionsSnapshot(nil, "devbox", false, nil)
			if err != nil || len(list) != 0 {
				t.Fatalf("ReadSessionsSnapshot after session.close = (%+v, err=%v), want empty", list, err)
			}
		})
	}
}

type completenessStubDevices struct {
	recentStartStubDevices
	listed   bool
	complete bool
}

var _ fleetinventory.AtomicSessionStateSnapshotter = (*completenessStubDevices)(nil)

func (d *completenessStubDevices) AtomicSessionsSnapshotState(dst []proto.Session, machine string) ([]proto.Session, bool, bool, bool) {
	if machine != "devbox" {
		return dst, false, false, false
	}
	return append(dst, d.sessions[machine]...), true, d.listed, d.complete
}

func TestPhysicalSessionUnlistedFailsClosedOnIncompleteSnapshot(t *testing.T) {
	devs := &completenessStubDevices{
		recentStartStubDevices: recentStartStubDevices{
			sessions: map[string][]proto.Session{"devbox": {{SessionID: "other-live", Agent: "claude"}}},
		},
		listed:   true,
		complete: false,
	}
	if PhysicalSessionUnlisted(devs, "devbox", "active-worker") {
		t.Fatal("PhysicalSessionUnlisted returned true for an incomplete live snapshot")
	}

	devs.complete = true
	if !PhysicalSessionUnlisted(devs, "devbox", "active-worker") {
		t.Fatal("PhysicalSessionUnlisted returned false when complete snapshot omitted session")
	}

	aliased := proto.Session{SessionID: "canon-worker", Agent: "claude"}
	aliased.SetAliases([]string{"active-worker"})
	devs.sessions["devbox"] = []proto.Session{aliased}
	if PhysicalSessionUnlisted(devs, "devbox", "active-worker") {
		t.Fatal("PhysicalSessionUnlisted returned true for an aliased session")
	}
	if PhysicalSessionUnlisted(devs, "devbox", "   ") {
		t.Fatal("PhysicalSessionUnlisted returned true for a blank session ID")
	}
}

func TestLogicalDevicesRequestObservesStartStopRetireAndConversationDeleted(t *testing.T) {
	const sid = "2bb3cc4d-5ee6-4789-abcd-ef0123456789"
	const aliasID = "alias-worker-2bb3"

	makeSession := func() proto.Session {
		s := proto.Session{
			SessionID:        sid,
			Agent:            "claude",
			Cwd:              "/workspace/repo",
			Status:           proto.StatusWorking,
			Starting:         true,
			StartedByPersona: true,
		}
		s.SetAliases([]string{aliasID})
		return s
	}

	stopReply := json.RawMessage(`{"stopped":true}`)
	devs := &recentStartStubDevices{
		sessions: map[string][]proto.Session{"devbox": {}},
		onCall: func(_ context.Context, _ string, method string, _ json.RawMessage) (json.RawMessage, error) {
			if method == "session.start" || method == devicewire.MethodStartWorkSession {
				return json.Marshal(map[string]any{"session": makeSession()})
			}
			return stopReply, nil
		},
	}
	base := platformtest.NewBase(t)
	c := New(fakeHost{base})
	ld := NewLogicalDevices(devs, c)
	c.devices = recentStartWiring{devLayer: ld}

	callReq := func(rpcMethod, nodeMethod string, params any) {
		t.Helper()
		pRaw, _ := json.Marshal(params)
		env, _ := json.Marshal(devicewire.NodeCall{MachineID: "devbox", Method: nodeMethod, Params: pRaw})
		if _, handled, err := ld.Request(context.Background(), rpcMethod, env); !handled || err != nil {
			t.Fatalf("Request(%s/%s): handled=%v err=%v", rpcMethod, nodeMethod, handled, err)
		}
	}

	// 1. Start via devices.call -> retained and readable by both primary ID and alias.
	callReq(devicewire.MethodCall, "session.start", map[string]any{"cwd": "/workspace/repo"})
	if row, ok, err := ld.ReadSession("devbox", aliasID, false); err != nil || !ok || row.SessionID != sid {
		t.Fatalf("ReadSession(alias) after Request(session.start) = (%+v, ok=%v, err=%v)", row, ok, err)
	}

	// 2. Guarded stop returning stopped=false (still busy) keeps the recent-start entry.
	stopReply = json.RawMessage(`{"stopped":false,"closed":false}`)
	callReq(devicewire.MethodRetireCall, nodeproto.RetireGuarded, map[string]any{"session_id": aliasID})
	if list, _, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil); err != nil || len(list) != 1 {
		t.Fatalf("ReadSessionsSnapshot after refused retire_guarded = (%+v, err=%v), want retained row", list, err)
	}

	// 3. Guarded stop confirming stopped=true via alias clears the recent-start entry.
	stopReply = json.RawMessage(`{"stopped":true}`)
	callReq(devicewire.MethodRetireCall, nodeproto.RetireGuarded, map[string]any{"session_id": aliasID})
	if list, _, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil); err != nil || len(list) != 0 {
		t.Fatalf("ReadSessionsSnapshot after confirmed retire_guarded = (%+v, err=%v), want empty", list, err)
	}

	// 4. session.stop and session.retire via devices.call also clear retained entries.
	for _, stopMethod := range []string{"session.stop", "session.retire"} {
		callReq(devicewire.MethodCall, devicewire.MethodStartWorkSession, map[string]any{"cwd": "/workspace/repo"})
		callReq(devicewire.MethodCall, stopMethod, map[string]any{"session_id": aliasID})
		if list, _, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil); err != nil || len(list) != 0 {
			t.Fatalf("ReadSessionsSnapshot after %s = (%+v, err=%v), want empty", stopMethod, list, err)
		}
	}

	// 5. Component.ConversationDeleted clears retained entries (including by alias).
	callReq(devicewire.MethodCall, "session.start", map[string]any{"cwd": "/workspace/repo"})
	c.ConversationDeleted("devbox", aliasID)
	if list, _, _, _, err := ld.ReadSessionsSnapshot(nil, "devbox", false, nil); err != nil || len(list) != 0 {
		t.Fatalf("ReadSessionsSnapshot after ConversationDeleted = (%+v, err=%v), want empty", list, err)
	}
}
