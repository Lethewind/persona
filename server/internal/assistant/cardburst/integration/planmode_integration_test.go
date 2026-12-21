package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutonomousAndAnswerPreservePrePlanBypassAndGuardReadOnly(t *testing.T) {
	ctx := context.Background()
	runCase := func(name string, roReason string, ixPlanThen string, wantMode string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			hub := newSpyHub()
			store := &platformtest.MemStore{}
			rawCfg, _ := json.Marshal(map[string]any{
				"orchestration_policy": settings.OrchestrationAutonomous,
				"main":                 "main-1",
				"machine_id":           "host-a",
			})
			if err := store.PutSetting(ctx, settings.ProfileKey, json.RawMessage(rawCfg)); err != nil {
				t.Fatal(err)
			}
			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Devices: devices.New(devices.Options{}),
				Store:   func() assistant.Store { return store },
				Logf:    func(string, ...any) {},
			})

			pushSessions := func(mode, ro string) {
				b, _ := json.Marshal(map[string]any{
					"sessions": []proto.Session{
						{MachineID: "host-a", SessionID: "main-1", Title: "Main", Assistant: true, PermissionMode: mode, ReadOnlyReason: ro, Status: proto.StatusIdle},
					},
				})
				svc.NodeEvent("host-a", "sessions.changed", b)
			}
			pushSessions(proto.ModeBypass, roReason)
			pushSessions(proto.ModePlan, roReason)

			payload, _ := json.Marshal(map[string]any{
				"interaction": proto.Interaction{
					ID: "ix-" + name, MachineID: "host-a", SessionID: "main-1", Kind: proto.IxPlan,
					ToolName: "ExitPlanMode", Plan: "1. Verify\n2. Done", PlanThen: ixPlanThen,
					CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Minute).UTC(),
				},
			})
			resAny, handled, err := svc.NodeRequest(ctx, "host-a", "interaction.create", payload)
			if !handled || err != nil {
				t.Fatalf("NodeRequest(%s): handled=%v err=%v", name, handled, err)
			}
			res, ok := resAny.(proto.Resolution)
			if !ok {
				t.Fatalf("NodeRequest(%s) type = %T, want proto.Resolution", name, resAny)
			}
			if res.Approve == nil || !*res.Approve || res.Mode != wantMode {
				t.Fatalf("%s: resolution = %+v, want Approve=true Mode=%q", name, res, wantMode)
			}
		})
	}

	runCase("bypass_without_PlanThen", "", "", proto.ModeBypass)
	runCase("readonly_never_inherits_bypass", "dispatch_readonly", proto.ModeBypass, proto.ModeDefault)
}
