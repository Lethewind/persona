package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func todoCard(tool, input string) proto.Interaction {
	return proto.Interaction{ID: "ix_todo", MachineID: "srv", SessionID: "owner-1", Kind: proto.IxPermission, ToolName: tool,
		Summary: "Delete \"Water the plants\"?", ToolInput: json.RawMessage(input), DecisionClass: proto.DecisionDirection}
}

type todoState struct{ private, active bool }

func guardOf(m map[string]todoState) TodoGuard {
	return func(id string) (bool, bool) {
		s, ok := m[id]
		if !ok {
			return true, true // a to-do that is gone, as the root's guard answers it
		}
		return s.private, s.active
	}
}

func TestEvaluateTodoManageMatrix(t *testing.T) {
	plain := guardOf(map[string]todoState{"t1": {}, "t2": {}, "live": {active: true}, "health": {private: true}})
	noBoundary := func() bool { return false }
	trusted := map[string]TrustDecision{
		"main":     EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false)),
		"owner":    EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "owner-1").WithOwnerConversation(true)),
		"schedule": EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "run-1").WithTrustedSchedule(true)),
	}

	// 1. guided and model_led: every to-do card stays on the phone, even from the main conversation.
	for _, policy := range []string{settings.OrchestrationGuided, settings.LegacyOrchestrationModelLed, ""} {
		caller := EvaluateCaller(NewCallerContext(policy, "srv", "main-1").WithRoles(true, false, false, false).WithOwnerConversation(true))
		for _, tool := range []string{"todo_delete", "todo_reopen", "todo_complete"} {
			if g := EvaluateTodoManage(caller, todoCard(tool, `{"id":"t1"}`), "t1", noBoundary, plain); g.Allowed() || g.Reason() != "policy_not_autonomous" {
				t.Fatalf("%s %s: allowed=%v reason=%q", policy, tool, g.Allowed(), g.Reason())
			}
		}
	}

	// 2. autonomous + trusted caller: delete (idle), reopen, and complete (idle or active) run cardless as todo_manage.
	for name, caller := range trusted {
		for _, tc := range []struct{ tool, input, id, target string }{
			{"todo_delete", `{"id":"t1"}`, "", "t1"},
			{"todo_delete", `{"ids":["t1","t2","t1"]}`, "", "t1, t2"},
			{"todo_reopen", `{"id":"t1"}`, "t1", "t1"},
			{"todo_reopen", `{"id":"live","resume":true}`, "live", "live"},
			{"todo_complete", `{"id":"t2"}`, "t2", "t2"},
			{"todo_complete", `{"id":"live"}`, "live", "live"},
			{"mcp__persona__todo_complete", `{"id":"t2"}`, "t2", "t2"},
		} {
			g := EvaluateTodoManage(caller, todoCard(tc.tool, tc.input), tc.id, noBoundary, plain)
			if !g.Allowed() || g.ActionKind() != assistantwire.AutonomousActionTodoManage || g.Target() != tc.target {
				t.Fatalf("%s %s %s: allowed=%v kind=%q target=%q reason=%q", name, tc.tool, tc.input, g.Allowed(), g.ActionKind(), g.Target(), g.Reason())
			}
		}
	}

	// 3. Refusals under autonomous for a trusted caller.
	main := trusted["main"]
	for _, tc := range []struct {
		name   string
		ix     proto.Interaction
		id     string
		priv   func() bool
		guard  TodoGuard
		reason string
	}{
		{"delete_live_agent", todoCard("todo_delete", `{"ids":["t1","live"]}`), "", noBoundary, plain, "todo_active_work_protected"},
		{"complete_unknown_todo", todoCard("todo_complete", `{"id":"gone"}`), "gone", noBoundary, plain, "privacy_space_outbound_protected"},
		{"delete_private_space_todo", todoCard("todo_delete", `{"id":"health"}`), "", noBoundary, plain, "privacy_space_outbound_protected"},
		{"reopen_private_space_todo", todoCard("todo_reopen", `{"id":"health"}`), "health", noBoundary, plain, "privacy_space_outbound_protected"},
		{"caller_privacy_space", todoCard("todo_delete", `{"id":"t1"}`), "", func() bool { return true }, plain, "privacy_space_outbound_protected"},
		{"no_target", todoCard("todo_delete", `{}`), "", noBoundary, plain, "unresolved_todo_target"},
		{"bad_input", todoCard("todo_delete", `{"ids":"t1"}`), "", noBoundary, plain, "unresolved_todo_target"},
		{"unparseable_input", todoCard("todo_delete", `not json`), "t1", noBoundary, plain, "unresolved_todo_target"},
		{"missing_guard", todoCard("todo_delete", `{"id":"t1"}`), "", noBoundary, nil, "missing_todo_guard"},
		{"missing_privacy_check", todoCard("todo_delete", `{"id":"t1"}`), "", nil, plain, "missing_todo_guard"},
		{"other_tool", todoCard("todo_update", `{"id":"t1"}`), "t1", noBoundary, plain, "not_todo_manage_tool"},
		{"secret_card", func() proto.Interaction { ix := todoCard("todo_delete", `{"id":"t1"}`); ix.Secret = true; return ix }(), "", noBoundary, plain, "physical_secret_or_form"},
		{"in_person", func() proto.Interaction {
			ix := todoCard("todo_delete", `{"id":"t1"}`)
			ix.DecisionClass = proto.DecisionInPerson
			return ix
		}(), "", noBoundary, plain, "physical_secret_or_form"},
		{"auth_link", func() proto.Interaction {
			ix := todoCard("todo_complete", `{"id":"t1"}`)
			ix.Summary = "Sign in at https://example.com/oauth/authorize first"
			return ix
		}(), "t1", noBoundary, plain, "login_or_auth_link_protected"},
		{"not_permission", func() proto.Interaction {
			ix := todoCard("todo_delete", `{"id":"t1"}`)
			ix.Kind = proto.IxQuestion
			return ix
		}(), "", noBoundary, plain, "not_permission_card"},
	} {
		if g := EvaluateTodoManage(main, tc.ix, tc.id, tc.priv, tc.guard); g.Allowed() || g.Reason() != tc.reason {
			t.Fatalf("%s: allowed=%v reason=%q, want %q", tc.name, g.Allowed(), g.Reason(), tc.reason)
		}
	}

	// 4. Tainted callers keep the card whatever the to-do.
	for name, cc := range map[string]CallerContext{
		"guest":               NewCallerContext(settings.OrchestrationAutonomous, "srv", "g").WithGuest(true).WithOwnerConversation(true),
		"external_origin":     NewCallerContext(settings.OrchestrationAutonomous, "srv", "i").WithExternalOrigin(true).WithOwnerConversation(true),
		"external_data_turn":  NewCallerContext(settings.OrchestrationAutonomous, "srv", "d").WithExternalDataTurn(true).WithTrustedSchedule(true),
		"external_watch_wake": NewCallerContext(settings.OrchestrationAutonomous, "srv", "w").WithExternalWatchWake(true).WithTrustedSchedule(true),
		"web_bundle_review":   NewCallerContext(settings.OrchestrationAutonomous, "srv", "r").WithWebBundleReview(true).WithOwnerConversation(true),
		"verification_error":  NewCallerContext(settings.OrchestrationAutonomous, "srv", "e").WithTrustVerificationError(true).WithOwnerConversation(true),
		"unregistered":        NewCallerContext(settings.OrchestrationAutonomous, "srv", "stranger"),
	} {
		if g := EvaluateTodoManage(EvaluateCaller(cc), todoCard("todo_delete", `{"id":"t1"}`), "", noBoundary, plain); g.Allowed() {
			t.Fatalf("%s: tainted caller allowed cardless todo_delete", name)
		}
	}
}

// The privacy check runs only once the caller and the card pass: a guided-mode caller never pays for it.
func TestEvaluateTodoManageAsksPrivacyLast(t *testing.T) {
	asked := 0
	priv := func() bool { asked++; return false }
	guided := EvaluateCaller(NewCallerContext(settings.OrchestrationGuided, "srv", "main-1").WithRoles(true, false, false, false))
	EvaluateTodoManage(guided, todoCard("todo_delete", `{"id":"t1"}`), "", priv, guardOf(map[string]todoState{"t1": {}}))
	if asked != 0 {
		t.Fatalf("privacy asked %d times for a guided caller", asked)
	}
}

func TestExecuteTodoManageAuditsBeforeRunning(t *testing.T) {
	ctx := context.Background()
	st := newMemSettingStore()
	eng := NewEngine().WithClock(func() time.Time { return time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC) })
	owner := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "owner-1").WithOwnerConversation(true))
	guard := guardOf(map[string]todoState{"t1": {}, "t2": {}})
	none := func() bool { return false }

	for _, tc := range []struct{ tool, input, id, after string }{
		{"todo_delete", `{"ids":["t1","t2"]}`, "", "executed_cardless (irreversible)"},
		{"todo_reopen", `{"id":"t1"}`, "t1", "executed_cardless (reversible with todo_complete)"},
		{"todo_complete", `{"id":"t2"}`, "t2", "executed_cardless (reversible with todo_reopen)"},
	} {
		if !ExecuteTodoManage(ctx, eng, st, owner, todoCard(tc.tool, tc.input), tc.id, none, guard) {
			t.Fatalf("%s: not executed cardless", tc.tool)
		}
		list, err := eng.List(ctx, st, NewListFilter(1).WithActionKind(assistantwire.AutonomousActionTodoManage))
		if err != nil || len(list.Entries) != 1 {
			t.Fatalf("%s: audit list %+v err=%v", tc.tool, list, err)
		}
		e := list.Entries[0]
		if e.ToolName != tc.tool || e.CallerRole != assistantwire.AutonomousCallerOwnerConversation || e.Tier != settings.OrchestrationAutonomous ||
			e.AfterSummary != tc.after || e.BeforeSummary != "pending_card" || e.Reversible || e.CallerSessionID != "owner-1" ||
			!strings.Contains(e.Summary, "Water the plants") || e.Target == "" {
			t.Fatalf("%s: unexpected audit entry %+v", tc.tool, e)
		}
	}
	if list, _ := eng.List(ctx, st, NewListFilter(10)); list.Total != 3 {
		t.Fatalf("want 3 audit entries, got %d", list.Total)
	}

	// A refused gate records nothing; a store that cannot save keeps the card (never unaudited).
	guided := EvaluateCaller(NewCallerContext(settings.OrchestrationGuided, "srv", "owner-1").WithOwnerConversation(true))
	if ExecuteTodoManage(ctx, eng, st, guided, todoCard("todo_delete", `{"id":"t1"}`), "", none, guard) {
		t.Fatal("guided caller executed cardless")
	}
	if ExecuteTodoManage(ctx, eng, failingStore{}, owner, todoCard("todo_delete", `{"id":"t1"}`), "", none, guard) {
		t.Fatal("unsaved audit still executed cardless")
	}
	if ExecuteTodoManage(ctx, eng, nil, owner, todoCard("todo_delete", `{"id":"t1"}`), "", none, guard) ||
		ExecuteTodoManage(ctx, nil, st, owner, todoCard("todo_delete", `{"id":"t1"}`), "", none, guard) {
		t.Fatal("missing engine or store still executed cardless")
	}
	if list, _ := eng.List(ctx, st, NewListFilter(10)); list.Total != 3 {
		t.Fatalf("refused cards were audited: %d entries", list.Total)
	}
}

type failingStore struct{}

func (failingStore) Setting(context.Context, string, any) (bool, error) { return false, nil }
func (failingStore) PutSetting(context.Context, string, any) error      { return errors.New("disk full") }

func TestTodoCompleteActiveWorkAutonomousAllowedAndRedlinesPreserved(t *testing.T) {
	ctx := context.Background()
	plain := guardOf(map[string]todoState{
		"live":        {active: true},
		"privateLive": {private: true, active: true},
	})
	noBoundary := func() bool { return false }

	trustedMain := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	trustedOwner := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "owner-1").WithOwnerConversation(true))
	guidedEval := EvaluateCaller(NewCallerContext(settings.OrchestrationGuided, "srv", "main-1").WithRoles(true, false, false, false))
	guidedTrust := EvaluateCallerTrust(NewCallerContext(settings.OrchestrationGuided, "srv", "main-1").WithRoles(true, false, false, false))
	guestCaller := EvaluateCaller(NewCallerContext(settings.OrchestrationAutonomous, "srv", "guest-1").WithGuest(true).WithRoles(true, false, false, false))

	// Autonomous trusted callers may complete a to-do with active work (100% reversible via todo_reopen).
	for name, caller := range map[string]TrustDecision{"main": trustedMain, "owner": trustedOwner} {
		g := EvaluateTodoManage(caller, todoCard("todo_complete", `{"id":"live"}`), "live", noBoundary, plain)
		if !g.Allowed() || g.ActionKind() != assistantwire.AutonomousActionTodoManage || g.Target() != "live" || g.Reason() != "autonomous_todo_complete" {
			t.Fatalf("%s todo_complete active: allowed=%v kind=%q target=%q reason=%q", name, g.Allowed(), g.ActionKind(), g.Target(), g.Reason())
		}
	}

	// ExecuteTodoManage records autonomous_audit_v1 with before/after before running cardless.
	st := newMemSettingStore()
	eng := NewEngine().WithClock(func() time.Time { return time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC) })
	if !ExecuteTodoManage(ctx, eng, st, trustedMain, todoCard("todo_complete", `{"id":"live"}`), "live", noBoundary, plain) {
		t.Fatal("ExecuteTodoManage did not allow autonomous active todo_complete")
	}
	list, err := eng.List(ctx, st, NewListFilter(1).WithActionKind(assistantwire.AutonomousActionTodoManage))
	if err != nil || len(list.Entries) != 1 {
		t.Fatalf("audit list = %+v err=%v", list, err)
	}
	e := list.Entries[0]
	if e.ToolName != "todo_complete" || e.Target != "live" || e.BeforeSummary != "pending_card" ||
		e.AfterSummary != "executed_cardless (reversible with todo_reopen)" || e.Tier != settings.OrchestrationAutonomous {
		t.Fatalf("unexpected audit entry: %+v", e)
	}
	if ExecuteTodoManage(ctx, eng, failingStore{}, trustedMain, todoCard("todo_complete", `{"id":"live"}`), "live", noBoundary, plain) {
		t.Fatal("audit-first guarantee broken: failing store still executed cardless")
	}

	// Redlines MUST remain denied.
	if g := EvaluateTodoManage(trustedMain, todoCard("todo_delete", `{"id":"live"}`), "live", noBoundary, plain); g.Allowed() || g.Reason() != "todo_active_work_protected" {
		t.Fatalf("todo_delete active work: allowed=%v reason=%q, want todo_active_work_protected", g.Allowed(), g.Reason())
	}
	if !guidedTrust.CanAudit() || guidedTrust.Allowed() {
		t.Fatalf("expected guidedTrust.CanAudit()=true and Allowed()=false, got %+v", guidedTrust)
	}
	for name, caller := range map[string]TrustDecision{"guided_eval": guidedEval, "guided_trust": guidedTrust, "guest": guestCaller} {
		if g := EvaluateTodoManage(caller, todoCard("todo_complete", `{"id":"live"}`), "live", noBoundary, plain); g.Allowed() {
			t.Fatalf("%s unexpectedly allowed cardless todo_complete: %+v", name, g)
		}
	}
	if g := EvaluateTodoManage(trustedMain, todoCard("todo_complete", `{"id":"privateLive"}`), "privateLive", noBoundary, plain); g.Allowed() || g.Reason() != "privacy_space_outbound_protected" {
		t.Fatalf("private active todo_complete: allowed=%v reason=%q, want privacy_space_outbound_protected", g.Allowed(), g.Reason())
	}
	if g := EvaluateTodoManage(trustedMain, todoCard("todo_complete", `{"id":"live"}`), "live", func() bool { return true }, plain); g.Allowed() || g.Reason() != "privacy_space_outbound_protected" {
		t.Fatalf("privacy space outbound todo_complete: allowed=%v reason=%q, want privacy_space_outbound_protected", g.Allowed(), g.Reason())
	}
	secretIx := todoCard("todo_complete", `{"id":"live"}`)
	secretIx.Secret = true
	if g := EvaluateTodoManage(trustedMain, secretIx, "live", noBoundary, plain); g.Allowed() || g.Reason() != "physical_secret_or_form" {
		t.Fatalf("secret todo_complete: allowed=%v reason=%q, want physical_secret_or_form", g.Allowed(), g.Reason())
	}
	if g := EvaluateTodoManage(trustedMain, todoCard("todo_complete", `{}`), "", noBoundary, plain); g.Allowed() || g.Reason() != "unresolved_todo_target" {
		t.Fatalf("unresolved target todo_complete: allowed=%v reason=%q, want unresolved_todo_target", g.Allowed(), g.Reason())
	}
}
