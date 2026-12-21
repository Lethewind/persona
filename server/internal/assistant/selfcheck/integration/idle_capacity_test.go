package integration_test

import (
	"context"
	"encoding/json"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

type idleDevices struct {
	*receiptTestDevices
	now  time.Time
	root string
}

// A live fleet derives assistant identity from the manager directory and
// recomputes pending cards from the manager's records.
func (d *idleDevices) Summary(id string) (devices.Summary, bool) {
	summary, ok := d.receiptTestDevices.Summary(id)
	summary.Home, summary.DataDir = d.root, d.root
	return summary, ok
}

func (d *idleDevices) List() []devices.Summary {
	summary, _ := d.Summary(d.machineID)
	return []devices.Summary{summary}
}

func (d *idleDevices) UsageAccounts(context.Context) []proto.UsageAccount {
	return []proto.UsageAccount{{ID: "sample", Provider: "demo", SampledAt: d.now, Windows: []proto.UsageWindow{{Label: "hour", WindowMinutes: 60, UsedPercent: 1}}}}
}
func (*idleDevices) UsageGatewayAccounts() proto.GatewayAccounts    { return proto.GatewayAccounts{} }
func (*idleDevices) UsageGatewaySourceForURL(string) (string, bool) { return "", false }
func (*idleDevices) CapacitySnapshot(context.Context) proto.CapacitySnapshot {
	return proto.CapacitySnapshot{}
}

type idleStore struct {
	*blockedTodoStore
	queued  bool
	pending bool
}

func (st *idleStore) TaskPlans(_ context.Context, id string) ([]db.TaskPlanRow, error) {
	if st.pending {
		return []db.TaskPlanRow{{ID: "pending", State: "open", Conversation: id, Tasks: json.RawMessage("[]")}}, nil
	}
	if !st.queued {
		return nil, nil
	}
	return []db.TaskPlanRow{{ID: "queued", State: "started", Conversation: id, Tasks: json.RawMessage(`[{"title":"Queued","todo_id":"queued","queue":{"reason":"slot"}}]`)}}, nil
}

func TestIdleCapacityAdmissionAndDelivery(t *testing.T) {
	for _, tc := range []string{"open_plan", "pending_card", "ancestor", "policy", "direction_cap", "in_flight", "disabled", "priority_budget"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Second)
			row := db.TodoRow{ID: "todo-a", Title: "Add coverage", DirectionID: "dir-a", CreatedAt: now, UpdatedAt: now}
			root := t.TempDir()
			leader := proto.Session{Cwd: path.Join(root, identity.AssistantDirName("")), SessionID: "dir-a", MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle}
			dev := &idleDevices{root: root, receiptTestDevices: &receiptTestDevices{machineID: "m1", sessions: []proto.Session{leader}, connectedAt: now.Add(-time.Hour)}}
			st := &idleStore{blockedTodoStore: &blockedTodoStore{integrationStore: &integrationStore{MemStore: &platformtest.MemStore{}}, plans: map[string]db.TaskPlanRow{}}}
			dirs := []string{"dir-a"}
			switch tc {
			case "open_plan":
				row.PlanID = "approval"
				st.plans[row.PlanID] = db.TaskPlanRow{ID: row.PlanID, Conversation: "other", State: "open", Tasks: json.RawMessage("[]")}
			case "pending_card":
				st.pending = true
			case "ancestor":
				row.PartOf = "missing-parent"
			case "policy":
				row.Title = "Requires manual approval"
			case "direction_cap":
				st.queued = true
			case "in_flight":
				dev.sessions = append(dev.sessions, proto.Session{SessionID: "worker", MachineID: "m1", Status: proto.StatusWorking})
			case "priority_budget":
				high := row
				high.ID, high.DirectionID, high.Priority = "todo-b", "dir-b", "high"
				st.todoRows = append(st.todoRows, high)
				leader.SessionID = "dir-b"
				dirs = append(dirs, leader.SessionID)
				dev.sessions = append(dev.sessions, leader)
			}
			st.todoRows = append(st.todoRows, row)
			if err := st.PutSetting(ctx, "assistant", map[string]any{"machine_id": "m1", "main": "main", "launcher": "claude", "timezone": "UTC", "leaders": dirs, "orchestration_policy": "autonomous", "auto_supervision_mode": "all", "autopull_idle_directions": tc != "disabled"}); err != nil {
				t.Fatal(err)
			}
			var sent []string
			hub := &stubHub{hello: assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistantwire.Placement{MachineID: "m1"}}, deviceCall: func(_ context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
				var params map[string]any
				_ = json.Unmarshal(p.Params, &params)
				sid, _ := params["session_id"].(string)
				switch p.Method {
				case assistant.DeviceDevicesList:
					return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "m1", Reachable: true}}})
				case assistant.DeviceSessionsList:
					return json.Marshal(map[string]any{"sessions": dev.sessions})
				case assistant.DeviceSessionGet:
					s, ok := dev.Session("m1", sid)
					return json.Marshal(map[string]any{"ok": ok, "session": s})
				case assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce, assistant.DeviceAssistantSend:
					sent = append(sent, sid)
					return json.RawMessage(`{"ok":true,"queued":true,"queued_durable":true}`), nil
				}
				return json.RawMessage(`{"ok":true}`), nil
			}}
			var reason string
			var candidates, ready int
			svc := assistant.New(assistant.Options{Hub: hub, Devices: dev, Store: func() assistant.Store { return st }, Logf: func(format string, args ...any) {
				if strings.HasPrefix(format, "idle_capacity:") {
					reason, _ = args[0].(string)
					candidates, ready = args[1].(int), args[2].(int)
				}
			}})
			defer svc.Close()
			svc.SetAutopullNow(func() time.Time { return dev.now })
			for i := 0; i <= 7; i++ {
				dev.now = now.Add(time.Duration(i) * autopull.IdleCheckInterval)
				got := svc.IdleCapacityTick(ctx)
				if tc == "priority_budget" && i >= 5 && (candidates != 2 || ready != 2) {
					t.Fatalf("step=%d candidates=%d ready=%d reason=%s", i, candidates, ready, reason)
				}
				if tc == "priority_budget" && i == 7 {
					if got != 1 || len(sent) != 1 || sent[0] != "dir-b" || reason != "wake" {
						t.Fatalf("wakes=%d sent=%v reason=%s", got, sent, reason)
					}
				} else if got != 0 || len(sent) != 0 {
					t.Fatalf("unexpected delivery at %d: %v", i, sent)
				}
			}
			if (tc == "open_plan" || tc == "ancestor" || tc == "policy") && (candidates != 1 || ready != 0) {
				t.Fatalf("expected a blocked task on an eligible direction, candidates=%d ready=%d", candidates, ready)
			}
			if tc == "in_flight" && reason != "session_in_flight" {
				t.Fatalf("reason=%s", reason)
			}
			if tc != "priority_budget" && tc != "disabled" && tc != "in_flight" && reason != "no_ready_task" {
				t.Fatalf("reason=%s", reason)
			}
		})
	}
}
