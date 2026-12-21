package integration_test

import (
	"context"
	"encoding/json"
	"log"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestStallRecoveryRelayAndRadar(t *testing.T) {
	for _, tc := range []string{"guard", "role", "foreign", "ask_user", "AskUserQuestion", "main_held", "decision", "approval", "parked", "cancelled", "completed", "external", "pending", "busy", "active_tool", "progress", "reopened", "blocker", "switched", "off", "new_worker", "pending_plan"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Second)
			before, after := now.Add(-time.Hour), now.Add(time.Minute)
			root := t.TempDir()
			leader := proto.Session{Cwd: path.Join(root, identity.AssistantDirName("")), SessionID: "lead", MachineID: "m1", Assistant: true, Agent: "claude", Launcher: "claude", Status: proto.StatusIdle}
			main := leader
			main.SessionID = "main"
			worker := proto.Session{SessionID: "worker", MachineID: "m1", Status: proto.StatusIdle}
			row := db.TodoRow{ID: "sample-task", Origin: "lead", Title: "Review example", DirectionID: "lead", CreatedAt: before, UpdatedAt: before}
			v := db.TodoSupervisionRow{TodoID: row.ID, Supervisor: "lead", SupervisorSource: "plan", UpdatedAt: before}
			st := &idleStore{blockedTodoStore: &blockedTodoStore{integrationStore: &integrationStore{MemStore: &platformtest.MemStore{}}}}
			question := tc == "ask_user" || tc == "AskUserQuestion"
			guard := tc == "guard" || tc == "role" || tc == "foreign"
			escalates := question || tc == "guard" || tc == "role" || tc == "decision" || tc == "approval"
			at := now
			mode := "all"
			switch tc {
			case "foreign":
				row.Origin = "main"
			case "parked":
				v.State = "parked"
			case "cancelled":
				v.State = "cancelled"
			case "completed":
				row.DoneAt = &after
			case "external":
				row.WaitingKind = "external"
				row.WaitingOn = "reviewer"
			case "pending":
				at = time.Time{}
			case "pending_plan":
				st.pending = true
			case "busy":
				leader.Status = proto.StatusWorking
			case "active_tool":
				worker.Activity = "checking sample"
				worker.ActivityAt = &after
			case "progress":
				v.FollowedUpAt = &after
			case "reopened":
				row.ReopenedAt = &after
			case "blocker":
				st.blockers = map[string][]db.TodoBlockerRow{row.ID: {{State: "active"}}}
			case "switched":
				v.Supervisor = "other"
			case "off":
				mode = "off"
			}
			st.todoRows = []db.TodoRow{row}
			st.supRows = []db.TodoSupervisionRow{v}
			var store assistant.Store = st
			var database *db.DB
			if question {
				database = openEvidenceDB(t)
				if err := database.CreateTodo(ctx, row); err != nil {
					t.Fatal(err)
				}
				if err := database.PutTodoSupervision(ctx, v); err != nil {
					t.Fatal(err)
				}
				store = repositorystore.New(database)
			} else if tc == "role" {
				profile := models.ModelProfile{ID: "review", Name: "Review", Tiers: map[string]models.ModelTier{
					"guarded": {Launcher: "claude", Model: "example", Readonly: true},
				}}
				if err := st.PutSetting(ctx, models.ModelProfilesKey, models.ModelProfiles{Revision: 1, Profiles: []models.ModelProfile{profile}}); err != nil {
					t.Fatal(err)
				}
				if err := st.PutSetting(ctx, models.ModelProfileStateKey, models.ModelProfileState{Active: profile.ID}); err != nil {
					t.Fatal(err)
				}
			} else if guard {
				if err := st.PutSetting(ctx, db.TodoStagesKey, map[string]any{row.ID: map[string]any{"readonly": true, "readonly_at": before}}); err != nil {
					t.Fatal(err)
				}
			} else if tc == "approval" || tc == "new_worker" || tc == "active_tool" {
				linked := before
				if tc == "new_worker" {
					linked = after
				}
				st.agentRows = []db.TodoAgentRow{{TodoID: row.ID, MachineID: "m1", SessionID: "worker", LinkedAt: linked}}
			} else {
				if err := st.PutSetting(ctx, "assistant.acceptance", map[string]any{row.ID: map[string]any{"conclusion": true, "outcome": "decide", "asked_at": before, "accepted_at": at}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.PutSetting(ctx, "assistant", map[string]any{"main_background_holds_turn": tc == "main_held", "machine_id": "m1", "main": "main", "launcher": "claude", "timezone": "UTC", "leaders": []string{"lead"}, "auto_supervision_mode": mode}); err != nil {
				t.Fatal(err)
			}
			dev := &idleDevices{root: root, now: now, receiptTestDevices: &receiptTestDevices{machineID: "m1", sessions: []proto.Session{leader, main, worker}, connectedAt: before}}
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
					if guard && !strings.Contains(string(p.Params), "read-only to writable continuation refused") {
						t.Error("missing write boundary cause")
					}
					if !strings.Contains(string(p.Params), row.ID) {
						t.Errorf("missing task context")
					}
					return json.RawMessage(`{"ok":true,"queued":true,"queued_durable":true}`), nil
				}
				return json.RawMessage(`{"ok":true}`), nil
			}}
			// Publishing a decision schedules a direction sync that can outlive the subtest.
			svc := assistant.New(assistant.Options{Hub: hub, Devices: dev, Store: func() assistant.Store { return store }, Logf: log.Printf})
			defer svc.Close()
			svc.SetAutopullNow(func() time.Time { return dev.now })
			if guard {
				task := map[string]any{"role": "worker", "title": "Implement example", "prompt": "Update the example", "continues": row.ID, "continues_why": "Apply the review", "cwd": root, "machine": "m1"}
				if tc == "role" {
					task["tier"], task["permission"], task["continues"] = "guarded", "bypassPermissions", "  "+row.ID+"  "
				}
				args, _ := json.Marshal(map[string]any{"tasks": []any{task}})
				refuse := func(caller, evidence string) {
					t.Helper()
					result := svc.Tool(ctx, assistant.ToolCall{Name: "task_plan", MachineID: "m1", SessionID: caller, Arguments: args})
					if !result.IsError || !strings.Contains(resultText(result), evidence) {
						t.Fatalf("missing guard denial: %s", resultText(result))
					}
				}
				if tc == "role" {
					refuse("lead", "guarded")
				} else {
					refuse("lead", row.ID)
				}
				if tc == "foreign" {
					dev.now = now.Add(time.Minute)
					refuse("main", row.ID)
					escalates = true // The original supervisor's refusal must survive.
				}
			}
			if question {
				ix := proto.Interaction{Kind: proto.IxQuestion, ID: "bound", TodoID: "sample-task", CreatedAt: before,
					ToolName: tc, ToolInput: json.RawMessage(`{"why_owner":"priority"}`), MachineID: "m1", SessionID: "worker"}
				answer := proto.Resolution{Answers: map[string]string{"First": "A", "Second": "B"}}
				svc.InteractionResolved(ctx, assistant.InteractionResolved{Interaction: ix, Resolution: answer, Status: "resolved"})
				rows, err := database.ListTodoDecisions(ctx, row.ID, false)
				if err != nil || len(rows) != 2 || !rows[1].CreatedAt.After(rows[0].CreatedAt) {
					t.Fatalf("ordered decisions: %+v, %v", rows, err)
				}
				saved, err := database.GetTodo(ctx, row.ID)
				if err != nil || saved == nil || !saved.UpdatedAt.Equal(rows[1].CreatedAt) {
					t.Fatalf("last decision did not advance the task: %v", err)
				}
				now = saved.UpdatedAt
			}
			if tc == "pending" {
				svc.InteractionResolved(ctx, assistant.InteractionResolved{Interaction: proto.Interaction{ID: "older", Kind: proto.IxQuestion, TodoID: "sample-task", CreatedAt: before}, Status: "expired"})
			}
			if len(st.agentRows) > 0 {
				allow := true
				svc.InteractionResolved(ctx, assistant.InteractionResolved{Interaction: proto.Interaction{ID: "card", Kind: proto.IxPermission, MachineID: "m1", SessionID: "worker", CreatedAt: before}, Resolution: proto.Resolution{Allow: &allow}, Status: "resolved"})
			}
			for _, minutes := range []int{0, 20, 30, 60, 80, 90, 100, 110, 180} {
				dev.now = now.Add(time.Duration(minutes) * time.Minute)
				got := svc.IdleCapacityTick(ctx)
				want := 0
				if tc == "main_held" && (minutes == 90 || minutes == 100 || minutes == 110) {
					reason := fetchSelfCheck(t, svc).AutopullStatus.StallRecovery.Reason
					if minutes < 110 && reason != "relay_suppressed" || minutes == 110 && reason != "backoff" {
						t.Fatalf("minute %d: %s", minutes, reason)
					}
				}
				if escalates && (minutes == 30 || minutes == 90) || tc == "main_held" && minutes == 30 {
					want = 1
				}
				if got != want {
					rep := fetchSelfCheck(t, svc)
					t.Fatalf("minute %d got %d, want %d, sent=%v radar=%+v", minutes, got, want, sent, rep.AutopullStatus.StallRecovery)
				}
			}
			if escalates {
				if strings.Join(sent, ",") != "lead,main" {
					t.Fatalf("delivery order %v", sent)
				}
				rep := fetchSelfCheck(t, svc)
				if rep.AutopullStatus == nil || rep.AutopullStatus.StallRecovery == nil || rep.AutopullStatus.StallRecovery.LastEscalationAt.IsZero() {
					t.Fatal("missing recovery telemetry")
				}
			} else if tc == "main_held" {
				if strings.Join(sent, ",") != "lead" {
					t.Fatalf("held main received escalation: %v", sent)
				}
			} else if len(sent) != 0 {
				t.Fatalf("unexpected sends %v", sent)
			}
		})
	}
}
