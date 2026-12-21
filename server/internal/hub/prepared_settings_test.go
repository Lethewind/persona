package hub

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestPreparedSettingHandleIsOwnerBoundAndAppliedOnce(t *testing.T) {
	h := &Hub{}
	var applies atomic.Int32
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{ID: "ix_hub_once"}, func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "applied", nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.applyPreparedSetting(context.Background(), "manager-b", "ix_hub_once", proto.Resolution{}); err == nil {
		t.Fatal("another manager consumed the retained handle")
	}
	if text, err := h.applyPreparedSetting(context.Background(), "manager-a", "ix_hub_once", proto.Resolution{}); err != nil || text != "applied" {
		t.Fatalf("owner apply = %q, %v", text, err)
	}
	if _, err := h.applyPreparedSetting(context.Background(), "manager-a", "ix_hub_once", proto.Resolution{}); err == nil {
		t.Fatal("a duplicate apply consumed the handle twice")
	}
	if applies.Load() != 1 {
		t.Fatalf("apply count = %d, want one", applies.Load())
	}
}

func TestPreparedSettingDiscardIsOwnerBound(t *testing.T) {
	h := &Hub{}
	discard := func(manager string) {
		t.Helper()
		c := &busConn{ident: db.BusIdentity{ID: manager}}
		params := json.RawMessage(`{"interaction_id":"ix_hub_discard","status":"denied"}`)
		out, err := busMethods[assistantwire.MethodFleetApprovalDiscard](h, t.Context(), c, params)
		if raw, marshalErr := json.Marshal(out); err != nil || marshalErr != nil || string(raw) != `{"ok":true}` {
			t.Fatalf("discard reply = %s, %v, marshal error %v", raw, err, marshalErr)
		}
	}
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{ID: "ix_hub_discard"}, func(context.Context, proto.Resolution) (string, error) {
		return "unexpected", nil
	}); err != nil {
		t.Fatal(err)
	}
	discard("manager-b")
	if _, err := h.applyPreparedSetting(context.Background(), "manager-a", "ix_hub_discard", proto.Resolution{}); err != nil {
		t.Fatalf("another manager discarded the handle: %v", err)
	}
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{ID: "ix_hub_discard"}, func(context.Context, proto.Resolution) (string, error) {
		return "unexpected", nil
	}); err != nil {
		t.Fatal(err)
	}
	discard("manager-a")
	if _, err := h.applyPreparedSetting(context.Background(), "manager-a", "ix_hub_discard", proto.Resolution{}); err == nil {
		t.Fatal("a discarded handle still applied")
	}
}

func TestPreparedSettingBusInvalidParams(t *testing.T) {
	h := &Hub{}
	c := &busConn{ident: db.BusIdentity{ID: "manager-a"}}
	for _, tc := range []struct{ method, params, message string }{
		{assistantwire.MethodFleetApprovalApply, `[]`, "invalid prepared setting apply: json: cannot unmarshal array into Go value of type assistantwire.FleetApprovalApply"},
		{assistantwire.MethodFleetApprovalApply, `{}`, "invalid prepared setting apply: %!w(<nil>)"},
		{assistantwire.MethodFleetApprovalDiscard, `[]`, "invalid prepared setting discard: json: cannot unmarshal array into Go value of type assistantwire.FleetApprovalDiscard"},
		{assistantwire.MethodFleetApprovalDiscard, `{}`, "invalid prepared setting discard: %!w(<nil>)"},
	} {
		out, err := busMethods[tc.method](h, t.Context(), c, json.RawMessage(tc.params))
		if out != nil || err == nil || err.Error() != tc.message {
			t.Errorf("%s %s: reply %v, error %v, want %q", tc.method, tc.params, out, err, tc.message)
		}
	}
}

func TestPreparedSettingBusReturnsStructuredStaleAndConsumesHandle(t *testing.T) {
	h := &Hub{}
	var applies atomic.Int32
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{ID: "ix_hub_stale"}, func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "", approval.ErrStale
	}); err != nil {
		t.Fatal(err)
	}
	allow := true
	params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID("ix_hub_stale"), Resolution: proto.Resolution{Allow: &allow}})
	raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := raw.(assistantwire.FleetApprovalApplyResult)
	if !ok || !out.Stale || out.Text != "" {
		t.Fatalf("stale bus result = %#v", raw)
	}
	if applies.Load() != 1 {
		t.Fatalf("stale apply count = %d", applies.Load())
	}
	again, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params)
	if err != nil {
		t.Fatalf("duplicate apply did not get a structured definite-not-applied result: %v", err)
	}
	repeated, ok := again.(assistantwire.FleetApprovalApplyResult)
	if !ok || !repeated.Stale || repeated.Text != "" {
		t.Fatalf("duplicate apply result = %#v, want stale with no execution", again)
	}
	if applies.Load() != 1 {
		t.Fatalf("duplicate bus apply executed the setting again: apply count = %d, want one", applies.Load())
	}
}

func TestPreparedSettingOneShotAdapterStillAppliesAndCleansUp(t *testing.T) {
	h := &Hub{}
	allow := true
	h.askVia = func(context.Context, proto.Interaction) (proto.Resolution, error) {
		return proto.Resolution{Allow: &allow}, nil
	}
	var applies atomic.Int32
	out, err := h.waitPreparedSetting(context.Background(), "manager-a", proto.Interaction{ID: "ix_hub_legacy"}, "", func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "applied", nil
	}, nil)
	if err != nil || out.Text != "applied" || applies.Load() != 1 {
		t.Fatalf("one-shot prepared setting = %+v, %v, applies=%d", out, err, applies.Load())
	}
	h.prepared.mu.Lock()
	left := len(h.prepared.byID)
	h.prepared.mu.Unlock()
	if left != 0 {
		t.Fatalf("one-shot approval retained %d handles", left)
	}
}

func TestPreparedSettingBusDoesNotExecuteForAnotherManager(t *testing.T) {
	h := &Hub{}
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{ID: "ix_hub_wrong_caller"}, func(context.Context, proto.Resolution) (string, error) {
		return "", errors.New("must not run")
	}); err != nil {
		t.Fatal(err)
	}
	allow := true
	params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID("ix_hub_wrong_caller"), Resolution: proto.Resolution{Allow: &allow}})
	if _, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-b"}}, params); err == nil {
		t.Fatal("the bus accepted another manager's apply")
	}
	h.prepared.mu.Lock()
	_, kept := h.prepared.byID["ix_hub_wrong_caller"]
	h.prepared.mu.Unlock()
	if !kept {
		t.Fatal("another manager's failed apply consumed the handle")
	}
}

func TestPreparedSettingBusRequiresFreshOwnerAllow(t *testing.T) {
	h := &Hub{}
	var applies atomic.Int32
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{ID: "ix_hub_owner"}, func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "applied", nil
	}); err != nil {
		t.Fatal(err)
	}
	allow := true
	for name, resolution := range map[string]proto.Resolution{
		"attributed": {Allow: &allow, AnsweredBy: proto.AnsweredByAssistant},
		"remembered": {Allow: &allow, Remembered: true},
	} {
		t.Run(name, func(t *testing.T) {
			params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID("ix_hub_owner"), Resolution: resolution})
			if _, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params); err == nil {
				t.Fatal("a non-owner answer consumed the prepared setting")
			}
			if applies.Load() != 0 {
				t.Fatal("a non-owner answer executed the prepared setting")
			}
		})
	}
	params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID("ix_hub_owner"), Resolution: proto.Resolution{Allow: &allow}})
	raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params)
	if err != nil || raw.(assistantwire.FleetApprovalApplyResult).Text != "applied" || applies.Load() != 1 {
		t.Fatalf("fresh owner Allow = %#v, %v, applies=%d", raw, err, applies.Load())
	}
}

func TestPreparedSettingHandleOutlivesPauseBudgetButNotItsGrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &Hub{}
		start := time.Now()
		var applies atomic.Int32
		ix := proto.Interaction{ID: "ix_hub_deadline", ExpiresAt: start.Add(15 * time.Minute)}
		if err := h.retainPreparedSetting("manager-a", ix, func(context.Context, proto.Resolution) (string, error) {
			applies.Add(1)
			return "unexpected", nil
		}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15*time.Minute + preparedSettingPauseBudget) // sleep-ok: virtual synctest time advances the bounded handle lifetime
		h.prepared.mu.Lock()
		_, kept := h.prepared.byID[ix.ID]
		h.prepared.mu.Unlock()
		if !kept {
			t.Fatal("the handle expired before the cumulative clarification budget plus decision time")
		}
		time.Sleep(cardAnswerGrace) // sleep-ok: virtual synctest time crosses the answer grace
		synctest.Wait()
		h.prepared.mu.Lock()
		_, kept = h.prepared.byID[ix.ID]
		h.prepared.mu.Unlock()
		if kept {
			t.Fatal("the handle survived its bounded clarification lifetime")
		}
		allow := true
		params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID(ix.ID), Resolution: proto.Resolution{Allow: &allow}})
		raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params)
		if err != nil || !raw.(assistantwire.FleetApprovalApplyResult).Stale || applies.Load() != 0 {
			t.Fatalf("expired handle apply = %#v, %v, applies=%d; want definite not applied", raw, err, applies.Load())
		}
	})
}

func TestPreparedSettingWaitingCardOutlivesWaitingAndPauseBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		h.askVia = nil
		_ = playManagerRaw(t, h, func(context.Context, string, json.RawMessage) (any, error) {
			time.Sleep(15 * time.Minute) // sleep-ok: virtual synctest time covers the coordinator's first decision window
			return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
		})
		start := time.Now()
		var applies atomic.Int32
		ix := proto.Interaction{ID: "ix_hub_waiting_deadline", MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission,
			ExpiresAt: start.Add(15 * time.Minute)}
		out, err := h.waitPreparedSetting(context.Background(), assistantwire.AssistantID, ix, "",
			func(context.Context, proto.Resolution) (string, error) {
				applies.Add(1)
				return "unexpected", nil
			}, nil)
		if err != nil || !out.Clarifying || out.Text != approval.WaitingText || time.Since(start) != 15*time.Minute {
			t.Fatalf("waiting prepared setting = %+v, %v after %s", out, err, time.Since(start))
		}

		// The original pause-only deadline ends here. A waiting card must still
		// retain its handle for the clarification budget that can follow.
		time.Sleep(preparedSettingPauseBudget + cardAnswerGrace) // sleep-ok: virtual synctest time advances the bounded handle lifetime
		synctest.Wait()
		h.prepared.mu.Lock()
		_, kept := h.prepared.byID[ix.ID]
		h.prepared.mu.Unlock()
		if !kept {
			t.Fatal("the handle expired between the unanswered window and its clarification budget")
		}
		time.Sleep(preparedSettingPauseBudget) // sleep-ok: virtual synctest time spends the clarification budget
		synctest.Wait()
		h.prepared.mu.Lock()
		_, kept = h.prepared.byID[ix.ID]
		h.prepared.mu.Unlock()
		if kept {
			t.Fatal("the waiting plus clarification handle survived its bounded lifetime")
		}
		allow := true
		params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID(ix.ID), Resolution: proto.Resolution{Allow: &allow}})
		raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID}}, params)
		if err != nil || !raw.(assistantwire.FleetApprovalApplyResult).Stale || applies.Load() != 0 {
			t.Fatalf("expired waiting handle apply = %#v, %v, applies=%d; want definite not applied", raw, err, applies.Load())
		}
	})
}

func TestPreparedSettingRestartLosesExecutableHandle(t *testing.T) {
	oldHub := &Hub{}
	var applies atomic.Int32
	ix := proto.Interaction{ID: "ix_hub_restart", ExpiresAt: time.Now().Add(time.Hour)}
	if err := oldHub.retainPreparedSetting("manager-a", ix, func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "unexpected", nil
	}); err != nil {
		t.Fatal(err)
	}

	// Executable closures are process-local. The new hub has no handle to apply,
	// and its structured result must not turn that into an uncertain execution.
	restartedHub := &Hub{}
	allow := true
	params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID(ix.ID), Resolution: proto.Resolution{Allow: &allow}})
	raw, err := busMethods[assistantwire.MethodFleetApprovalApply](restartedHub, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params)
	if err != nil || !raw.(assistantwire.FleetApprovalApplyResult).Stale || applies.Load() != 0 {
		t.Fatalf("restart-lost handle apply = %#v, %v, applies=%d; want definite not applied", raw, err, applies.Load())
	}
}

func TestPreparedSettingWithoutExpiryGetsBoundedAfterClarification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newTestHub(t)
		h.askVia = nil
		_ = playManagerRaw(t, h, func(context.Context, string, json.RawMessage) (any, error) {
			return approval.Outcome{Clarifying: true, Text: approval.ClarifyingText}, nil
		})
		out, err := h.waitPreparedSetting(context.Background(), assistantwire.AssistantID,
			proto.Interaction{ID: "ix_hub_no_expiry", MachineID: "m1", SessionID: "s1", Kind: proto.IxPermission}, "",
			func(context.Context, proto.Resolution) (string, error) { return "unexpected", nil }, nil)
		if err != nil || !out.Clarifying {
			t.Fatalf("clarifying no-expiry card = %+v, %v", out, err)
		}
		time.Sleep(preparedSettingPauseBudget + cardAnswerGrace) // sleep-ok: virtual synctest time advances the bounded handle lifetime
		synctest.Wait()
		h.prepared.mu.Lock()
		_, kept := h.prepared.byID["ix_hub_no_expiry"]
		h.prepared.mu.Unlock()
		if kept {
			t.Fatal("a clarified card without its own expiry retained the handle forever")
		}
	})
}

func TestHubSelfSettingRechecksCurrentProposalAfterClarification(t *testing.T) {
	for _, externalChange := range []bool{false, true} {
		name := "fresh proposal applies"
		if externalChange {
			name = "stale proposal is refused"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newTestHub(t)
				h.push.store = newGradingStore()
				if err := h.push.setPushGrading(context.Background(), false); err != nil {
					t.Fatal(err)
				}
				h.askVia = nil
				shown := make(chan proto.Interaction, 1)
				_ = playManagerRaw(t, h, func(_ context.Context, method string, params json.RawMessage) (any, error) {
					if method != assistantwire.MethodFleetAskPrepared {
						return map[string]any{}, nil
					}
					var in struct {
						Interaction proto.Interaction `json:"interaction"`
					}
					if err := json.Unmarshal(params, &in); err != nil {
						return nil, err
					}
					shown <- in.Interaction
					return approval.Outcome{Clarifying: true, Text: approval.ClarifyingText}, nil
				})
				m := &Machine{cfg: MachineConfig{ID: "m1"}, hub: h}
				toolDone := make(chan struct {
					text string
					err  error
				}, 1)
				go func() {
					text, err := h.toolPersonaSettings(context.Background(), assistantwire.AssistantID, m, "s1",
						json.RawMessage(`{"action":"set","key":"notifications.low_distraction","value":true}`), nil)
					toolDone <- struct {
						text string
						err  error
					}{text, err}
				}()
				var ix proto.Interaction
				select {
				case ix = <-shown:
				case <-time.After(5 * time.Second):
					t.Fatal("the prepared setting card was not shown")
				}
				select {
				case got := <-toolDone:
					if got.err != nil || got.text != approval.ClarifyingText {
						t.Fatalf("clarified Hub tool = %q, %v", got.text, got.err)
					}
				case <-time.After(5 * time.Second):
					t.Fatal("the Hub tool did not return for clarification")
				}
				if externalChange {
					// Another path turns the switch on after the off→on card was prepared.
					if err := h.push.setPushGrading(context.Background(), true); err != nil {
						t.Fatal(err)
					}
				}
				allow := true
				params, _ := json.Marshal(assistantwire.FleetApprovalApply{InteractionID: wireids.InteractionID(ix.ID), Resolution: proto.Resolution{Allow: &allow}})
				raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: assistantwire.AssistantID}}, params)
				if err != nil {
					t.Fatal(err)
				}
				out, ok := raw.(assistantwire.FleetApprovalApplyResult)
				if !ok {
					t.Fatalf("apply bus result = %#v", raw)
				}
				if externalChange {
					if !out.Stale || out.Text != "" || !h.push.pushGradingOn() {
						t.Fatalf("stale Hub setting result = %+v, switch=%v", out, h.push.pushGradingOn())
					}
				} else if out.Stale || !strings.Contains(out.Text, "true") || !h.push.pushGradingOn() {
					t.Fatalf("fresh Hub setting result = %+v, switch=%v", out, h.push.pushGradingOn())
				}
			})
		})
	}
}

func TestPreparedSettingBusAutonomousGuard(t *testing.T) {
	h := &Hub{}
	var applies atomic.Int32
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{
		ID: "ix_hub_auto_ok", ToolName: "persona_settings",
	}, func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "applied", nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.retainPreparedSetting("manager-a", proto.Interaction{
		ID: "ix_hub_auto_secret", ToolName: "persona_settings", Secret: true,
	}, func(context.Context, proto.Resolution) (string, error) {
		applies.Add(1)
		return "applied", nil
	}); err != nil {
		t.Fatal(err)
	}
	allow := true
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	// Secret setting MUST be rejected even with Autonomous: true.
	badParams, _ := json.Marshal(assistantwire.FleetApprovalApply{
		InteractionID: wireids.InteractionID("ix_hub_auto_secret"),
		Resolution:    autoRes,
		Autonomous:    true,
	})
	if _, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, badParams); err == nil {
		t.Fatal("secret hub setting must not accept autonomous apply")
	}
	// Non-secret, field-free persona_settings accepts Autonomous: true.
	okParams, _ := json.Marshal(assistantwire.FleetApprovalApply{
		InteractionID: wireids.InteractionID("ix_hub_auto_ok"),
		Resolution:    autoRes,
		Autonomous:    true,
	})
	raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, okParams)
	if err != nil || raw.(assistantwire.FleetApprovalApplyResult).Text != "applied" || applies.Load() != 1 {
		t.Fatalf("autonomous hub setting apply = %#v, %v, applies=%d", raw, err, applies.Load())
	}
}

func TestPreparedSettingAutonomousSecondarySecurityMatrix(t *testing.T) {
	allow := true
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}

	allowedCases := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "non_secret_setting",
			ix:   proto.Interaction{ID: "ix_allow_1", Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`)},
		},
		{
			name: "downgrade_policy_setting",
			ix:   proto.Interaction{ID: "ix_allow_2", Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"model_led"}`)},
		},
		{
			name: "outbound_message_send",
			ix:   proto.Interaction{ID: "ix_allow_3", Kind: proto.IxPermission, ToolName: "message_send", OutwardWrite: true, ToolInput: json.RawMessage(`{"channel":"feishu","target":"oc_123"}`)},
		},
		{
			name: "outbound_mail_send",
			ix:   proto.Interaction{ID: "ix_allow_4", Kind: proto.IxPermission, ToolName: "mail_send", OutwardWrite: true, ToolInput: json.RawMessage(`{"to":"colleague@example.com"}`)},
		},
		{
			name: "extension_write",
			ix:   proto.Interaction{ID: "ix_allow_5", Kind: proto.IxPermission, ToolName: "mcp__github__create_comment", OutwardWrite: true},
		},
		{
			name: "device_write",
			ix:   proto.Interaction{ID: "ix_allow_6", Kind: proto.IxPermission, ToolName: "computer_run"},
		},
	}
	for _, tc := range allowedCases {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			h := &Hub{}
			var applies atomic.Int32
			if err := h.retainPreparedSetting("manager-a", tc.ix, func(context.Context, proto.Resolution) (string, error) {
				applies.Add(1)
				return "ok", nil
			}); err != nil {
				t.Fatal(err)
			}
			params, _ := json.Marshal(assistantwire.FleetApprovalApply{
				InteractionID: wireids.InteractionID(tc.ix.ID),
				Resolution:    autoRes,
				Autonomous:    true,
			})
			raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params)
			if err != nil || raw.(assistantwire.FleetApprovalApplyResult).Text != "ok" || applies.Load() != 1 {
				t.Fatalf("allowed case %s failed: raw=%#v err=%v applies=%d", tc.name, raw, err, applies.Load())
			}
		})
	}

	deniedCases := []struct {
		name string
		ix   proto.Interaction
	}{
		{"elicitation_kind", proto.Interaction{ID: "ix_deny_1", Kind: proto.IxElicitation, ToolName: "mcp__ext__write"}},
		{"question_kind", proto.Interaction{ID: "ix_deny_2", Kind: proto.IxQuestion, ToolName: "ask_user"}},
		{"plan_kind", proto.Interaction{ID: "ix_deny_3", Kind: proto.IxPlan, ToolName: "plan"}},
		{"secret_flag", proto.Interaction{ID: "ix_deny_4", Kind: proto.IxPermission, ToolName: "mail_send", Secret: true}},
		{"fields_form", proto.Interaction{ID: "ix_deny_5", Kind: proto.IxPermission, ToolName: "persona_settings", Fields: []proto.Field{{Key: "password", Secret: true}}}},
		{"elicitation_payload", proto.Interaction{ID: "ix_deny_6", Kind: proto.IxPermission, ToolName: "mcp__ext__write", Elicitation: &proto.Elicitation{}}},
		{"private_flag", proto.Interaction{ID: "ix_deny_7", Kind: proto.IxPermission, ToolName: "message_send", Private: true}},
		{"owner_proposal", proto.Interaction{ID: "ix_deny_8", Kind: proto.IxPermission, ToolName: "confirm_outbound", OwnerProposal: true}},
		{"decision_in_person", proto.Interaction{ID: "ix_deny_9", Kind: proto.IxPermission, ToolName: "computer_run", DecisionClass: proto.DecisionInPerson}},
		{"privacy_space_private_flag", proto.Interaction{ID: "ix_deny_10", Kind: proto.IxPermission, ToolName: "mail_send", Cwd: "/home/dev/.persona/health", Private: true}},
		{"secret_run", proto.Interaction{ID: "ix_deny_11", Kind: proto.IxPermission, ToolName: proto.SecretRunTool}},
		{"mcp_secret_run", proto.Interaction{ID: "ix_deny_12", Kind: proto.IxPermission, ToolName: "mcp__persona__secret_run"}},
		{"secret_handoff", proto.Interaction{ID: "ix_deny_13", Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}},
		{"secret_store", proto.Interaction{ID: "ix_deny_14", Kind: proto.IxPermission, ToolName: "secret_store"}},
		{"command_input", proto.Interaction{ID: "ix_deny_15", Kind: proto.IxPermission, ToolName: proto.CommandInputTool}},
		{"personal_unlock", proto.Interaction{ID: "ix_deny_16", Kind: proto.IxPermission, ToolName: "personal_unlock"}},
		{"auth_relay", proto.Interaction{ID: "ix_deny_17", Kind: proto.IxPermission, ToolName: "auth_relay"}},
		{"ask_user", proto.Interaction{ID: "ix_deny_18", Kind: proto.IxPermission, ToolName: "ask_user"}},
		{"oauth_link", proto.Interaction{ID: "ix_deny_19", Kind: proto.IxPermission, ToolName: "mcp__ext__write", Summary: "Authorize at https://auth.example.com/oauth/authorize?client_id=1"}},
		{"owner_action_personal_unlock", proto.Interaction{ID: "ix_deny_20", Kind: proto.IxPermission, ToolName: "custom_tool", ToolInput: json.RawMessage(`{"owner_action":"personal_unlock"}`)}},
		{"sensitive_mail_accounts", proto.Interaction{ID: "ix_deny_21", Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: json.RawMessage(`{"action":"add","key":"mail.accounts","redacted":true}`)}},
		{"sensitive_api_key", proto.Interaction{ID: "ix_deny_22", Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: json.RawMessage(`{"action":"set","key":"ext.api_key","value":"x"}`)}},
		{"self_escalation_single", proto.Interaction{ID: "ix_deny_23", Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: json.RawMessage(`{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}`)}},
		{"self_escalation_batch", proto.Interaction{ID: "ix_deny_24", Kind: proto.IxPermission, ToolName: "persona_settings", ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}]}`)}},
	}
	for _, tc := range deniedCases {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			h := &Hub{}
			var applies atomic.Int32
			if err := h.retainPreparedSetting("manager-a", tc.ix, func(context.Context, proto.Resolution) (string, error) {
				applies.Add(1)
				return "must not apply", nil
			}); err != nil {
				t.Fatal(err)
			}
			params, _ := json.Marshal(assistantwire.FleetApprovalApply{
				InteractionID: wireids.InteractionID(tc.ix.ID),
				Resolution:    autoRes,
				Autonomous:    true,
			})
			if _, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params); err == nil {
				t.Fatalf("hub must reject autonomous apply for %s", tc.name)
			}
			if applies.Load() != 0 {
				t.Fatalf("hub executed callback for denied case %s", tc.name)
			}
		})
	}
}

func TestPhoneToolAutonomousEligibleAndWireForwarding(t *testing.T) {
	// 1. Hub secondary check unit matrix.
	for _, tc := range []struct {
		name string
		tool string
		args string
		want bool
	}{
		{"calendar_create", "phone_calendar_create_event", `{"title":"Standup"}`, true},
		{"reminders_create", "phone_reminders_create", `{"title":"Buy milk"}`, true},
		{"clipboard_plain_text", "phone_clipboard_set", `{"text":"hello"}`, true},
		{"clipboard_secret_file_blocked", "phone_clipboard_set", `{"file":"/tmp/secret.key"}`, false},
		{"clipboard_bad_json_blocked", "phone_clipboard_set", `{bad`, false},
		{"home_light_allowed", "phone_home_control", `{"accessory_id":"lamp1","control":"power","value":true}`, true},
		{"home_lock_blocked", "phone_home_control", `{"accessory_id":"front","control":"lock","value":false}`, false},
		{"home_door_blocked", "phone_home_control", `{"accessory_id":"front","control":"door"}`, false},
		{"home_garage_blocked", "phone_home_control", `{"accessory_id":"g1","control":"garage_door"}`, false},
		{"home_security_blocked", "phone_home_control", `{"accessory_id":"sec1","control":"security_system"}`, false},
		{"health_os_permission_blocked", "phone_health_request_access", `{}`, false},
		{"read_only_not_confirmed", "phone_contacts_search", `{"query":"Alice"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := phoneToolAutonomousEligible(tc.tool, json.RawMessage(tc.args)); got != tc.want {
				t.Fatalf("phoneToolAutonomousEligible(%s, %s) = %v, want %v", tc.tool, tc.args, got, tc.want)
			}
		})
	}

	// 2. Wire payload forwarding: eligible autonomous call adds "autonomous":true and skips MCPWaitApproval;
	// ineligible lock call strips "autonomous" and still reports MCPWaitApproval.
	for _, tc := range []struct {
		name       string
		tool       string
		args       string
		autonomous bool
		wantAuto   bool
		wantWait   bool
	}{
		{"eligible_autonomous", "phone_reminders_create", `{"title":"x"}`, true, true, false},
		{"non_autonomous_default", "phone_reminders_create", `{"title":"x"}`, false, false, true},
		{"lock_strips_autonomous", "phone_home_control", `{"accessory_id":"front","control":"lock"}`, true, false, true},
	} {
		t.Run("wire_"+tc.name, func(t *testing.T) {
			h := newTestHub(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			phone := &client{hub: h, device: "credential-ios", role: roleFull, out: make(chan []byte, 2)}
			addTestClient(h, phone)
			h.onClientMessage(ctx, phone, []byte(`{"type":"register_phone","tools":[{"name":"phone_reminders_create"},{"name":"phone_home_control"}]}`))
			kinds := make(chan proto.MCPWaitKind, 4)
			done := make(chan proto.ToolResult, 1)
			go func() {
				done <- h.callPhoneWithWaitAutonomous(ctx, tc.tool, json.RawMessage(tc.args), func(k proto.MCPWaitKind) { kinds <- k }, tc.autonomous)
			}()
			var rawMsg []byte
			select {
			case rawMsg = <-phone.out:
			case <-ctx.Done():
				t.Fatal("phone call was not sent")
			}
			var payload map[string]any
			if err := json.Unmarshal(rawMsg, &payload); err != nil {
				t.Fatal(err)
			}
			gotAuto, hasAuto := payload["autonomous"].(bool)
			if tc.wantAuto && (!hasAuto || !gotAuto) {
				t.Fatalf("expected autonomous=true in payload, got %s", string(rawMsg))
			}
			if !tc.wantAuto && hasAuto {
				t.Fatalf("expected autonomous omitted from payload, got %s", string(rawMsg))
			}
			callID, _ := payload["call_id"].(string)
			reply, _ := json.Marshal(map[string]any{
				"type": "tool_result", "call_id": callID,
				"content": []proto.Content{{Type: "text", Text: "ok"}},
			})
			h.onClientMessage(ctx, phone, reply)
			select {
			case res := <-done:
				if res.IsError {
					t.Fatalf("unexpected error result: %+v", res)
				}
			case <-ctx.Done():
				t.Fatal("phone result timed out")
			}
			sawApproval := false
			for len(kinds) > 0 {
				if <-kinds == proto.MCPWaitApproval {
					sawApproval = true
				}
			}
			if sawApproval != tc.wantWait {
				t.Fatalf("sawApproval = %v, want %v", sawApproval, tc.wantWait)
			}
		})
	}
}

func TestPreparedSettingAutonomousProjectSpaceAndRedlines(t *testing.T) {
	allow := true
	autoRes := proto.Resolution{Allow: &allow, AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}

	// Ordinary project space cwd (Private == false) and direction prompt/auto_review_policy keys
	// whose direction IDs contain secret-like words must be eligible for autonomous apply.
	allowed := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "ordinary_project_space_cwd",
			ix: proto.Interaction{
				ID:        "ix_proj_space_1",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				Cwd:       "/home/dev/.persona/tracks/project-alpha",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.task_lessons","value":true}`),
			},
		},
		{
			name: "non_private_space_cwd_mail_send",
			ix: proto.Interaction{
				ID:           "ix_proj_space_2",
				Kind:         proto.IxPermission,
				ToolName:     "mail_send",
				OutwardWrite: true,
				Cwd:          "/home/dev/.persona/tracks/work-repo",
				ToolInput:    json.RawMessage(`{"to":"team@example.com"}`),
			},
		},
		{
			name: "direction_prompt_with_token_segment",
			ix: proto.Interaction{
				ID:        "ix_dir_prompt_1",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"direction.token_refresh.prompt","value":"Check expiry"}`),
			},
		},
		{
			name: "direction_auto_review_policy_with_key_segment",
			ix: proto.Interaction{
				ID:        "ix_dir_policy_1",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"direction.api_key_migration.auto_review_policy","value":"strict"}`),
			},
		},
	}
	for _, tc := range allowed {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if !preparedSettingAutonomousEligible(tc.ix) {
				t.Fatalf("preparedSettingAutonomousEligible(%s) = false, want true", tc.name)
			}
			h := &Hub{}
			var applies atomic.Int32
			if err := h.retainPreparedSetting("manager-a", tc.ix, func(context.Context, proto.Resolution) (string, error) {
				applies.Add(1)
				return "ok", nil
			}); err != nil {
				t.Fatal(err)
			}
			params, _ := json.Marshal(assistantwire.FleetApprovalApply{
				InteractionID: wireids.InteractionID(tc.ix.ID),
				Resolution:    autoRes,
				Autonomous:    true,
			})
			raw, err := busMethods[assistantwire.MethodFleetApprovalApply](h, context.Background(), &busConn{ident: db.BusIdentity{ID: "manager-a"}}, params)
			if err != nil || raw.(assistantwire.FleetApprovalApplyResult).Text != "ok" || applies.Load() != 1 {
				t.Fatalf("bus apply %s failed: raw=%#v err=%v applies=%d", tc.name, raw, err, applies.Load())
			}
		})
	}

	// Hard redlines MUST stay blocked at the Hub layer.
	denied := []struct {
		name string
		ix   proto.Interaction
	}{
		{
			name: "private_space_card",
			ix: proto.Interaction{
				ID:       "ix_redline_priv",
				Kind:     proto.IxPermission,
				ToolName: "mail_send",
				Cwd:      "/home/dev/.persona/health",
				Private:  true,
			},
		},
		{
			name: "cross_space_borrow_enabled_single",
			ix: proto.Interaction{
				ID:        "ix_redline_borrow_1",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.cross_space_borrow_enabled","value":true}`),
			},
		},
		{
			name: "cross_space_borrow_short_key",
			ix: proto.Interaction{
				ID:        "ix_redline_borrow_2",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"assistant.cross_space_borrow","value":true}`),
			},
		},
		{
			name: "cross_space_borrow_batch",
			ix: proto.Interaction{
				ID:        "ix_redline_borrow_3",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"Assistant.Cross_Space_Borrow_Enabled","value":true}]}`),
			},
		},
		{
			name: "cross_space_borrow_omitted_action_batch",
			ix: proto.Interaction{
				ID:        "ix_redline_borrow_4",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"changes":[{"action":"set","key":"assistant.cross_space_borrow_enabled","value":true}]}`),
			},
		},
		{
			name: "orchestration_policy_case_escalation",
			ix: proto.Interaction{
				ID:        "ix_redline_esc_1",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"Assistant.Orchestration_Policy","value":" AUTONOMOUS "}`),
			},
		},
		{
			name: "sensitive_secret_key",
			ix: proto.Interaction{
				ID:        "ix_redline_sec_1",
				Kind:      proto.IxPermission,
				ToolName:  "persona_settings",
				ToolInput: json.RawMessage(`{"action":"set","key":"direction.token_refresh.secret","value":"x"}`),
			},
		},
	}
	for _, tc := range denied {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			if preparedSettingAutonomousEligible(tc.ix) {
				t.Fatalf("preparedSettingAutonomousEligible(%s) = true, want false", tc.name)
			}
		})
	}
}
