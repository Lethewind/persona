package extmgr

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestConnectorApprovalDecisionClass(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  proto.DecisionClass
	}{
		// Explicit local maintenance must stay untagged so it routes to the supervisor.
		{"enkeep_rerun", `{"force":true}`, ""},
		// Outward connector writes act as the owner (category 3).
		{"mail_send", `{"to":"user@example.com"}`, proto.DecisionOutward},
		{"github_comment", `{"body":"LGTM"}`, proto.DecisionOutward},
		{"lark_reply", `{"text":"ok"}`, proto.DecisionOutward},
		// Destructive/mutating connector writes are irreversible (category 5).
		{"mail_move", `{"folder":"Archive"}`, proto.DecisionIrreversible},
		{"mail_delete", `{"id":"m1"}`, proto.DecisionIrreversible},
		{"calendar_remove_event", `{"id":"e1"}`, proto.DecisionIrreversible},
		// Spending connector writes are money (category 4).
		{"store_purchase", `{"sku":"pro"}`, proto.DecisionMoney},
		// Other external connector writes still act under the owner's account (category 3).
		{"github_create_issue", `{"title":"bug"}`, proto.DecisionOutward},
	}
	for _, tc := range cases {
		got := connectorApprovalDecisionClass(tc.name, json.RawMessage(tc.input))
		if got != tc.want {
			t.Errorf("connectorApprovalDecisionClass(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestApproveCardWithClassStampsInteraction(t *testing.T) {
	var seen proto.Interaction
	h := &Manager{opts: Options{Ask: func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
		seen = ix
		allow := true
		return proto.Resolution{Allow: &allow}, nil
	}}}

	r, _ := h.approveCardWithClass(context.Background(), asker{machine: "m1", session: "s1"}, "mail_send", "Send mail", json.RawMessage(`{}`), proto.DecisionOutward, false)
	if r.Allow == nil || !*r.Allow {
		t.Fatalf("mail_send was not allowed: %+v", r)
	}
	if seen.DecisionClass != proto.DecisionOutward || !seen.OutwardWrite {
		t.Fatalf("mail_send card = %+v, want DecisionOutward + OutwardWrite", seen)
	}

	r, _ = h.approveCardWithClass(context.Background(), asker{machine: "m1", session: "s1"}, "cloud_host_action", "Stop host", json.RawMessage(`{"action":"stop"}`), proto.DecisionIrreversible, false)
	if r.Allow == nil || !*r.Allow {
		t.Fatalf("cloud_host_action was not allowed: %+v", r)
	}
	if seen.DecisionClass != proto.DecisionIrreversible || seen.OutwardWrite {
		t.Fatalf("cloud_host_action card = %+v, want DecisionIrreversible without OutwardWrite", seen)
	}
}

func TestSubscriptionCardStampsDecisionClass(t *testing.T) {
	var seen []proto.Interaction
	h := &Manager{opts: Options{
		Logf: func(string, ...any) {},
		Ask: func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
			seen = append(seen, ix)
			allow := false
			return proto.Resolution{Allow: &allow}, nil
		},
	}}
	ctx := context.Background()
	by := asker{machine: "m1", session: "s1"}
	if _, err := h.askSubscriptionCard(ctx, by, "Feed", "create", "Create feed", "sub1", func(context.Context) (string, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := h.askSubscriptionCard(ctx, by, "Feed", "delete", "Delete feed", "sub1", func(context.Context) (string, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("saw %d subscription cards, want 2", len(seen))
	}
	if seen[0].DecisionClass != proto.DecisionOwnerKnows {
		t.Errorf("create subscription class = %q, want %q", seen[0].DecisionClass, proto.DecisionOwnerKnows)
	}
	if seen[1].DecisionClass != proto.DecisionIrreversible {
		t.Errorf("delete subscription class = %q, want %q", seen[1].DecisionClass, proto.DecisionIrreversible)
	}
}

func TestAnswerComputerElicitStampsInPersonDecisionClass(t *testing.T) {
	var seen proto.Interaction
	h := &Manager{
		opts: Options{
			Logf: func(string, ...any) {},
			Ask: func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
				seen = ix
				return proto.Resolution{Cancel: true}, nil
			},
		},
	}
	m := &Machine{cfg: MachineConfig{ID: "m1", Name: "Dev"}}
	params, _ := json.Marshal(map[string]any{
		"conversation": "s1",
		"params": map[string]any{
			"mode":    "form",
			"message": "Allow Calendar access?",
			"requestedSchema": map[string]any{
				"type":       "object",
				"properties": map[string]any{"allow": map[string]any{"type": "boolean"}},
			},
		},
	})
	if _, err := h.answerComputerElicit(context.Background(), m, params); err != nil {
		t.Fatal(err)
	}
	if seen.DecisionClass != proto.DecisionInPerson {
		t.Fatalf("AnswerComputerElicit DecisionClass = %q, want %q (card=%+v)", seen.DecisionClass, proto.DecisionInPerson, seen)
	}
}

func TestAnswerComputerElicitAutonomousAndRedlines(t *testing.T) {
	yes := true
	autoRes := proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}

	t.Run("non_redline_leaves_decision_class_empty_accepts_and_audits", func(t *testing.T) {
		cases := []struct {
			name       string
			params     map[string]any
			wantKind   string
			wantApp    string
			wantOrigin string
		}{
			{
				name: "native_terminal_four_options",
				params: map[string]any{
					"mode":            "form",
					"message":         "Allow Computer Use to use \"Terminal\"?",
					"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					"_meta": map[string]any{
						"codex_approval_kind": "mcp_tool_call",
						"connector_id":        "computer-use",
						"tool_params":         map[string]any{"app": "com.apple.terminal"},
						"tool_params_display": []any{map[string]any{"name": "app", "value": "Terminal"}},
						"persist":             []string{"always", "session"},
					},
				},
				wantKind: "native_app",
				wantApp:  "com.apple.terminal",
			},
			{
				name: "browser_origin",
				params: map[string]any{
					"mode":            "form",
					"message":         "Open this site?",
					"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					"_meta": map[string]any{
						"tool_name": "access_browser_origin",
						"origin":    "https://example.com",
					},
				},
				wantKind:   "browser_origin",
				wantOrigin: "https://example.com",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h, st := extensionTestHub(t)
				_, _ = computerMac(t, h, "mac")
				mac := h.machineByName("mac")
				var seen proto.Interaction
				h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
					seen = ix
					return autoRes, nil
				}
				raw, _ := json.Marshal(map[string]any{"conversation": "s1", "params": tc.params})
				out, err := h.answerComputerElicit(context.Background(), mac, raw)
				if err != nil {
					t.Fatal(err)
				}
				if seen.DecisionClass != "" {
					t.Fatalf("non-redline %s stamped DecisionClass=%q, want empty", tc.name, seen.DecisionClass)
				}
				if out["action"] != "accept" {
					t.Fatalf("non-redline %s out=%+v, want accept", tc.name, out)
				}
				if meta, _ := out["_meta"].(map[string]any); meta != nil && meta["persist"] != nil {
					t.Fatalf("autonomous accept must not persist scope: %+v", out)
				}
				audits := st.audits()
				if len(audits) == 0 {
					t.Fatalf("expected audit row for autonomous LCU accept")
				}
				last := audits[len(audits)-1]
				if last.plugin != cuaExtensionID || last.actor != actorAssistant {
					t.Fatalf("unexpected audit metadata: %+v", last)
				}
				var detail map[string]any
				if err := json.Unmarshal(last.detail, &detail); err != nil {
					t.Fatalf("invalid audit JSON: %v", err)
				}
				if detail["machine_id"] != "mac" || detail["kind"] != tc.wantKind || detail["action"] != "accept" ||
					detail["answered_by"] != string(proto.AnsweredByAssistant) || detail["reason"] != "autonomous" {
					t.Fatalf("unexpected audit detail: %+v", detail)
				}
				if tc.wantApp != "" && detail["app"] != tc.wantApp {
					t.Fatalf("audit detail app=%v, want %q", detail["app"], tc.wantApp)
				}
				if tc.wantOrigin != "" && detail["origin"] != tc.wantOrigin {
					t.Fatalf("audit detail origin=%v, want %q", detail["origin"], tc.wantOrigin)
				}
			})
		}
	})

	t.Run("redlines_stamp_in_person_and_cancel_autonomous_answer", func(t *testing.T) {
		cases := map[string]map[string]any{
			"password_manager_1password": {
				"mode":            "form",
				"message":         "Allow Computer Use to use \"1Password\"?",
				"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"_meta": map[string]any{
					"codex_approval_kind": "mcp_tool_call",
					"connector_id":        "computer-use",
					"tool_params":         map[string]any{"app": "com.1password.1password"},
					"tool_params_display": []any{map[string]any{"name": "app", "value": "1Password"}},
					"persist":             []string{"session"},
				},
			},
			"keychain_access": {
				"mode":            "form",
				"message":         "Allow Computer Use to use \"Keychain Access\"?",
				"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"_meta": map[string]any{
					"codex_approval_kind": "mcp_tool_call",
					"connector_id":        "computer-use",
					"tool_params":         map[string]any{"app": "com.apple.keychainaccess"},
					"tool_params_display": []any{map[string]any{"name": "app", "value": "Keychain Access"}},
					"persist":             []string{"session"},
				},
			},
			"high_risk_native": {
				"mode":            "form",
				"message":         "Allow Computer Use to use \"Calculator\"?",
				"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"_meta": map[string]any{
					"codex_approval_kind": "mcp_tool_call",
					"connector_id":        "computer-use",
					"tool_params":         map[string]any{"app": "com.apple.calculator"},
					"tool_params_display": []any{map[string]any{"name": "app", "value": "Calculator"}},
					"persist":             []string{"always", "session"},
					"riskLevel":           "high",
				},
			},
			"fields_password": {
				"mode":    "form",
				"message": "Enter credentials",
				"requestedSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"password": map[string]any{"type": "string"}},
					"required":   []string{"password"},
				},
			},
			"url_elicitation": {
				"mode":    "url",
				"message": "Confirm in browser",
				"url":     "https://example.com/confirm",
			},
			"unlock_door_message": {
				"mode":            "form",
				"message":         "Unlock front door?",
				"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
				"_meta": map[string]any{
					"codex_approval_kind": "mcp_tool_call",
					"connector_id":        "computer-use",
					"tool_params":         map[string]any{"app": "com.apple.home"},
					"tool_params_display": []any{map[string]any{"name": "app", "value": "Home"}},
					"persist":             []string{"session"},
				},
			},
		}

		for name, params := range cases {
			t.Run(name, func(t *testing.T) {
				h, st := extensionTestHub(t)
				_, _ = computerMac(t, h, "mac")
				mac := h.machineByName("mac")
				var seen proto.Interaction
				h.opts.Ask = func(_ context.Context, ix proto.Interaction) (proto.Resolution, error) {
					seen = ix
					return proto.Resolution{
						Allow:      &yes,
						AnsweredBy: proto.AnsweredByAssistant,
						Reason:     "autonomous",
						Values:     map[string]string{"password": "pw"},
					}, nil
				}
				raw, _ := json.Marshal(map[string]any{"conversation": "s1", "params": params})
				out, err := h.answerComputerElicit(context.Background(), mac, raw)
				if err != nil {
					t.Fatal(err)
				}
				if seen.DecisionClass != proto.DecisionInPerson {
					t.Fatalf("redline %s DecisionClass=%q, want %q", name, seen.DecisionClass, proto.DecisionInPerson)
				}
				if out["action"] != "cancel" {
					t.Fatalf("redline %s out=%+v, want cancel", name, out)
				}
				if len(st.audits()) != 0 {
					t.Fatalf("cancelled redline %s must not write autonomous accept audit: %+v", name, st.audits())
				}
			})
		}
	})
}

func TestExtensionSelfSettingsStampsOwnerKnows(t *testing.T) {
	if got := proto.SettingDecisionClass("extension.enkeep-memory", "set", false); got != proto.DecisionOwnerKnows {
		t.Fatalf("extension.enkeep-memory SettingDecisionClass = %q, want %q", got, proto.DecisionOwnerKnows)
	}
	if got := proto.SettingDecisionClass("extension.sample-ext.enabled", "set", false); got != proto.DecisionIrreversible {
		t.Fatalf("extension.sample-ext.enabled SettingDecisionClass = %q, want %q", got, proto.DecisionIrreversible)
	}
	if got := proto.SettingDecisionClass("mail.accounts", "add", true); got != proto.DecisionInPerson {
		t.Fatalf("mail.accounts add SettingDecisionClass = %q, want %q", got, proto.DecisionInPerson)
	}
	if got := proto.SettingDecisionClass("mail.accounts", "remove", false); got != proto.DecisionIrreversible {
		t.Fatalf("mail.accounts remove SettingDecisionClass = %q, want %q", got, proto.DecisionIrreversible)
	}
}
