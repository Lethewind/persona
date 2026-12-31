package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGuidedTier1Trust(t *testing.T) {
	c := NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false)
	d := EvaluateCallerTrust(c)
	if !d.CanAudit() || d.Allowed() || Authorize(d, "guided", Tier2OwnerSixClassSoft) != DispositionRequireOwnerOrGrant {
		t.Fatal(d)
	}
	for _, bad := range []CallerContext{c.WithGuest(true), c.WithWebBundleReview(true), c.WithExternalWatchWake(true), c.WithExternalOrigin(true), c.WithExternalDataTurn(true), c.WithUnauthenticated(true), c.WithTrustVerificationError(true)} {
		if EvaluateCallerTrust(bad).CanAudit() {
			t.Fatal("tainted caller")
		}
	}
}

func TestTier3HardRedLine(t *testing.T) {
	for _, policy := range []string{"guided", "autonomous"} {
		d := EvaluateCallerTrust(NewCallerContext(policy, "machine", "session").WithRoles(true, false, false, false))
		if Authorize(d, policy, Tier3HardRedLine) != DispositionRequireOwnerHard {
			t.Fatal(policy)
		}
		for _, ix := range []proto.Interaction{
			{ToolName: "secret_run"},
			{ToolName: "secret_handoff"},
			{ToolName: "ask_user"},
			{ToolName: "secret_store"},
			{ToolName: "persona_settings", DecisionClass: proto.DecisionInPerson, ToolInput: []byte(`{"key":"assistant.delivery_gate","action":"set"}`)},
			{ToolName: "persona_settings", ToolInput: []byte(`{"key":"assistant.cross_space_borrow_enabled","action":"set","value":true}`)},
			{ToolName: "persona_settings", ToolInput: []byte(`{"key":"assistant.orchestration_policy","action":"set","value":"autonomous"}`)},
			{ToolName: "persona_settings", ToolInput: []byte(`{"key":"extension.mcptest.skip_write_approval","action":"set","value":true}`)},
			{ToolName: "persona_settings", ToolInput: []byte(`{"key":"extension.mcptest.skip_write_approval","action":"set","value":false}`)},
			{ToolName: "persona_settings", DecisionClass: proto.DecisionInPerson, ToolInput: []byte(`{"key":"extension.mcptest.skip_write_approval","action":"set","value":true}`)},
			{ToolName: "persona_settings", ToolInput: []byte(`{"action":"batch","changes":[{"key":"assistant.main_background_folded","action":"set","value":true},{"key":"extension.mcptest.skip_write_approval","action":"set","value":true}]}`)},
			{ToolName: "schedule_routine", Private: true},
		} {
			ix.Kind = proto.IxPermission
			if EvaluatePreparedCard(d, ix, privacy(false), nil).Allowed() || EvaluateHubCard(d, ix, false, privacy(false)).Allowed() {
				t.Errorf("%s allowed %s %s", policy, ix.ToolName, ix.ToolInput)
			}
		}
		if EvaluateTaskPlan(d, false, "irreversible", false).Allowed() || EvaluateTaskPlan(d, false, "money", false).Allowed() || EvaluateTaskPlan(d, true, "", false).Allowed() || EvaluateParkWatch(d, "forbidden", "machine", "").Allowed() {
			t.Fatal(policy)
		}
	}
}

func TestAutonomousTaskPlanGateAllowsOnlyOutward(t *testing.T) {
	autonomous := EvaluateCallerTrust(NewCallerContext("autonomous", "machine", "session").WithRoles(true, false, false, false))
	guided := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	for _, tc := range []struct {
		name   string
		caller TrustDecision
		step   string
		want   bool
		reason string
	}{
		{"autonomous_outward", autonomous, "outward", true, "autonomous_task_plan"},
		{"autonomous_outward_normalized", autonomous, " Outward ", true, "autonomous_task_plan"},
		{"autonomous_money", autonomous, "money", false, "money_plan_owner_start_required"},
		{"autonomous_money_normalized", autonomous, " MONEY ", false, "money_plan_owner_start_required"},
		{"autonomous_irreversible", autonomous, "irreversible", false, "irreversible_plan_owner_start_required"},
		{"autonomous_irreversible_normalized", autonomous, " Irreversible ", false, "irreversible_plan_owner_start_required"},
		{"autonomous_unknown", autonomous, "bribe", false, "unknown_owner_step_owner_start_required"},
		{"autonomous_blank", autonomous, "   ", true, "autonomous_task_plan"},
		{"autonomous_plain", autonomous, "", true, "autonomous_task_plan"},
		{"guided_outward", guided, "outward", false, guided.Reason()},
		{"guided_money", guided, "money", false, guided.Reason()},
		{"guided_irreversible", guided, "irreversible", false, guided.Reason()},
		{"guided_unknown", guided, "bribe", false, guided.Reason()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateTaskPlan(tc.caller, false, tc.step, false)
			if got.Allowed() != tc.want || got.Reason() != tc.reason {
				t.Fatalf("EvaluateTaskPlan(%q) allowed=%v reason=%q, want allowed=%v reason=%q", tc.step, got.Allowed(), got.Reason(), tc.want, tc.reason)
			}
		})
	}
}

func TestGuidedTier1AuditFailure(t *testing.T) {
	d := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: []byte(`{"action":"set","key":"assistant.main_background_folded"}`)}
	gate := EvaluatePreparedCard(d, ix, privacy(false), nil)
	_, err := ExecutePreparedCard(context.Background(), NewEngine(), failingStore{}, d, gate, ix, approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) { t.Fatal("executed"); return "", nil }}, CaptureHooks{})
	if !gate.Allowed() || err == nil {
		t.Fatal("audit failure ignored")
	}
}

func TestGuidedTier1GateBoundaries(t *testing.T) {
	caller := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	display := proto.Interaction{Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: []byte(`{"action":"set","key":"assistant.main_background_folded","value":true}`)}
	if !EvaluateHubCard(caller, display, false, privacy(false)).Allowed() || !EvaluatePreparedCard(caller, display, privacy(false), nil).Allowed() {
		t.Fatal("display preference held")
	}
	if EvaluateHubCard(caller, display, true, privacy(false)).Allowed() || EvaluatePreparedCard(caller, display, privacy(true), nil).Allowed() {
		t.Fatal("protected card released")
	}
	for _, raw := range []string{`{"action":"set","key":"extension.example.enabled"}`, `{"action":"set","key":"assistant.delivery_gate","key":"assistant.main_background_folded"}`, `{"action":"set","key":"model_profiles.tiers"}`} {
		display.ToolInput = []byte(raw)
		if EvaluateHubCard(caller, display, false, privacy(false)).Allowed() || EvaluatePreparedCard(caller, display, privacy(false), nil).Allowed() {
			t.Fatal(raw)
		}
	}
	for _, tool := range []string{"todo_reopen", "todo_complete", "todo_delete"} {
		card := todoCard(tool, `{"id":"item"}`)
		for _, private := range []bool{true, false} {
			got := EvaluateTodoManage(caller, card, "item", privacy(false), func(string) (bool, bool, bool) { return private, true, false })
			if got.Allowed() != (tool == "todo_reopen" && !private) {
				t.Fatalf("%s private=%t", tool, private)
			}
		}
	}
	for _, risk := range []string{"low", "high", "forbidden", "unknown"} {
		want := risk == "low"
		if EvaluateRoutineCheck(caller, "pwd", func(string) string { return risk }).Allowed() != want || EvaluateParkWatch(caller, risk, "machine", "pwd").Allowed() != want {
			t.Fatal(risk)
		}
	}
	for _, step := range []string{"money", "irreversible", "outward"} {
		if EvaluateTaskPlan(caller, false, step, false).Allowed() {
			t.Fatal(step)
		}
	}
}

func TestGuidedTier1ReopenDoesNotResume(t *testing.T) {
	d := EvaluateCallerTrust(NewCallerContext("guided", "srv", "owner").WithRoles(true, false, false, false))
	guard := guardOf(map[string]todoState{"item": {}})
	for _, raw := range []string{`{"id":"item","resume":true}`, `{"id":"item","session_id":"old"}`, `{"id":"item","machine":"computer"}`, `{"id":"item","resume":true,"resume":false}`} {
		if EvaluateTodoManage(d, todoCard("todo_reopen", raw), "item", privacy(false), guard).Allowed() {
			t.Fatal(raw)
		}
	}
}

type failedConfigCommit struct{ calls int }

func (*failedConfigCommit) Snapshot() (string, string, json.RawMessage, json.RawMessage) {
	return "example", "base", json.RawMessage(`{"limit":1}`), json.RawMessage(`{"limit":2}`)
}

func (op *failedConfigCommit) Commit(context.Context) (string, error) {
	op.calls++
	return "", approvalops.ErrStale
}

func TestGuidedTier1PreparedFailureFinalizesAudit(t *testing.T) {
	d := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	for _, runtime := range []bool{false, true} {
		engine, store := NewEngine(), newMemSettingStore()
		ix := proto.Interaction{Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: []byte(`{"action":"set","key":"assistant.main_background_folded"}`)}
		gate := EvaluatePreparedCard(d, ix, privacy(false), nil)
		op := approvalops.Operation{Apply: func(context.Context, proto.Resolution) (string, error) { return "", approvalops.ErrStale }}
		if runtime {
			patch := &failedConfigCommit{}
			op.ExtensionConfig = patch
			ix.ToolInput = []byte(`{"action":"set","key":"extension.other","key":"extension.example"}`)
			if EvaluatePreparedCard(d, ix, privacy(false), nil, op).Allowed() {
				t.Fatal("duplicate key accepted")
			}
			ix.ToolInput = []byte(`{"action":"set","key":"extension.example"}`)
			gate = EvaluatePreparedCard(d, ix, privacy(false), nil, op)
			if _, err := ExecutePreparedCard(t.Context(), engine, failingStore{}, d, gate, ix, op, CaptureHooks{}); err == nil || patch.calls != 0 {
				t.Fatal("commit attempted without audit")
			}
		}
		if !gate.Allowed() {
			t.Fatal(gate.Reason())
		}
		if _, err := ExecutePreparedCard(t.Context(), engine, store, d, gate, ix, op, CaptureHooks{}); !errors.Is(err, approvalops.ErrStale) {
			t.Fatal(err)
		}
		list, err := engine.List(t.Context(), store, NewListFilter(2))
		if err != nil || len(list.Entries) != 1 || list.Entries[0].AfterSummary != "failed" || list.Entries[0].Reversible {
			t.Fatalf("runtime=%v audit=%+v err=%v", runtime, list, err)
		}
	}
}

func TestGuidedTier1NormalizedRiskAndProtectedTools(t *testing.T) {
	d := EvaluateCallerTrust(NewCallerContext("guided", "machine", "session").WithRoles(true, false, false, false))
	if !EvaluateParkWatch(d, " LOW ", "machine", "pwd").Allowed() || !EvaluateRoutineCheck(d, "pwd", func(string) string { return " Low " }).Allowed() {
		t.Fatal("low risk was not normalized")
	}
	for _, name := range []string{"phone_home_control", "phone_health_request_access", "mail_send", "message_send"} {
		ix := proto.Interaction{Kind: proto.IxPermission, ToolName: name}
		if EvaluatePreparedCard(d, ix, privacy(false), nil).Allowed() || EvaluateHubCard(d, ix, false, privacy(false)).Allowed() {
			t.Fatal(name)
		}
	}
}
