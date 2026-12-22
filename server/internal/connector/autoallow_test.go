package connector

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// autoTestConn is an extension-like connector "ext" with a plain write, a payment, a credential write and a delete.
type autoTestConn struct {
	*fake
	confirmAlways []string
	policies      []WritePolicy
}

func (c autoTestConn) Manifest() Manifest {
	m := c.fake.Manifest()
	m.ConfirmAlways = c.confirmAlways
	m.WritePolicies = c.policies
	return m
}

func (c autoTestConn) Actions() []proto.Tool {
	return []proto.Tool{
		{Name: "ext_update", InputSchema: json.RawMessage(`{"type":"object","properties":{"account_id":{"type":"string"},"text":{"type":"string"}}}`)},
		{Name: "ext_resolve", InputSchema: json.RawMessage(`{"type":"object","properties":{"always_allow":{}}}`)},
		{Name: "ext_pay"},
		{Name: "ext_set_password"},
		{Name: "ext_delete"},
	}
}

func (c autoTestConn) Describe(_ context.Context, name string, args json.RawMessage) (Action, string, error) {
	return Action{Name: name}, name + " " + string(args), nil
}

func (c autoTestConn) Do(_ context.Context, name string, _ json.RawMessage) (string, error) {
	return "done", nil
}

func ownerInConv(conversation string) context.Context {
	return WithCallContext(WithOwnerCaller(context.Background()), CallContext{ConversationID: conversation})
}

func mustAutoRule(t *testing.T, scope, conversation, field, value, duration string) UserRule {
	t.Helper()
	u, err := AutoAllowRule("ext", "ext_update", scope, conversation, field, value, duration, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func autoRegistry(t *testing.T, hand []Rule, confirmAlways []string, user ...UserRule) *Registry {
	t.Helper()
	r := NewRegistry(hand)
	if err := r.Add(autoTestConn{fake: &fake{id: "ext", status: Status{State: StateOK}}, confirmAlways: confirmAlways}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetUserRules(user); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAutoAllowRuleShapes(t *testing.T) {
	for _, tc := range []struct {
		name                                            string
		connector, action, scope, conv, field, val, dur string
		ok                                              bool
	}{
		{"conversation", "ext", "ext_update", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, true},
		{"tool target forever", "ext", "ext_update", AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowForever, true},
		{"conversation without id", "ext", "ext_update", AutoAllowConversation, "", "", "", AutoAllowWhileConversation, false},
		{"conversation id with a pattern", "ext", "ext_update", AutoAllowConversation, "conv*", "", "", AutoAllowWhileConversation, false},
		{"tool target pattern value", "ext", "ext_update", AutoAllowToolTarget, "", "account_id", "acc_*", AutoAllowForever, false},
		{"tool target secret field", "ext", "ext_update", AutoAllowToolTarget, "", "token", "x", AutoAllowForever, false},
		{"tool target for a conversation", "ext", "ext_update", AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowWhileConversation, false},
		{"unknown scope", "ext", "ext_update", "everything", "", "", "", AutoAllowForever, false},
		{"action pattern", "ext", "ext_*", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"another connector's action", "ext", "other_update", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"money", "ext", "ext_pay", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"payment word", "ext", "ext_payment_create", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"credential", "ext", "ext_set_password", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"irreversible", "ext", "ext_delete", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"mail non-sensitive draft", "mail", "mail_draft", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, true},
		{"mail non-sensitive label", "mail", "mail_label", AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowDay, true},
		{"mail outward send scoped", "mail", "mail_send", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, true},
		{"mail irreversible archive", "mail", "mail_archive", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"mail irreversible delete", "mail", "mail_delete", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"mail irreversible move", "mail", "mail_move", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"lark non-sensitive doc update", "lark", "lark_doc_update", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, true},
		{"lark target doc update", "lark", "lark_doc_update", AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowWeek, true},
		{"lark credential secret", "lark", "lark_secret_set", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"lark irreversible revoke", "lark", "lark_revoke", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"club non-sensitive follow", "club", "club_follow", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, true},
		{"club money pay", "club", "club_pay", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"club credential token", "club", "club_token_rotate", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"club irreversible cancel", "club", "club_cancel", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, false},
		{"conversation for 7d", "ext", "ext_update", AutoAllowConversation, "conv_1", "", "", AutoAllowWeek, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := AutoAllowRule(tc.connector, tc.action, tc.scope, tc.conv, tc.field, tc.val, tc.dur, time.Now())
			if (err == nil) != tc.ok {
				t.Fatalf("AutoAllowRule err = %v, want ok %v", err, tc.ok)
			}
		})
	}
	u := mustAutoRule(t, AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowForever)
	if u.ID() != "auto:tool_target:ext_update:account_id=acc_1" || u.Chat() != "account_id=acc_1" || !u.AutoAllow() {
		t.Fatalf("id %q chat %q", u.ID(), u.Chat())
	}
	// A per-chat rule cannot smuggle an auto-allow rule's fields.
	chat, _ := ClubAccountRule("acc_1")
	chat.Conversation = "conv_1"
	if chat.Validate() == nil {
		t.Fatal("a per-chat rule with a conversation passed Validate")
	}
	// A 24h rule keeps its expiry; one without is not an auto-allow rule.
	day := mustAutoRule(t, AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowDay)
	if !day.ExpiresAt.Equal(day.At.Add(24 * time.Hour)) {
		t.Fatalf("24h rule expires at %v", day.ExpiresAt)
	}
	day.ExpiresAt = time.Time{}
	if day.Validate() == nil {
		t.Fatal("a 24h rule without an expiry passed Validate")
	}
	// A turn limit is not an auto-allow rule's.
	u.MaxUses = 3
	if u.Validate() == nil {
		t.Fatal("an auto-allow rule with max_uses passed Validate")
	}
}

func TestConversationAutoAllowHoldsOnlyInItsConversation(t *testing.T) {
	rule := mustAutoRule(t, AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation)
	r := autoRegistry(t, nil, nil, rule)
	var hits []string
	r.SetAutoAllowed(func(_ context.Context, id, connector, action string) {
		hits = append(hits, id+"|"+connector+"|"+action)
	})
	var sent []Sent
	r.SetSent(func(_ context.Context, s Sent) { sent = append(sent, s) })
	args := `{"account_id":"acc_1","text":"hi"}`
	for _, tc := range []struct {
		name string
		ctx  context.Context
		args string
		want string
	}{
		{"its conversation", ownerInConv("conv_1"), args, "ran"},
		{"another conversation", ownerInConv("conv_2"), args, "ran after a card"},
		{"no conversation", WithOwnerCaller(context.Background()), args, "ran after a card"},
		{"not the owner's assistant", WithCallContext(context.Background(), CallContext{ConversationID: "conv_1"}), args, "ran after a card"},
		{"confirm-each conversation", ConfirmEach(ownerInConv("conv_1")), args, "ran after a card"},
		{"credential-like argument", ownerInConv("conv_1"), `{"text":"hi","password":"x"}`, "ran after a card"},
		{"payment-like argument", ownerInConv("conv_1"), `{"text":"hi","card_number":"4111"}`, "ran after a card"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := outcome(tc.ctx, r, "ext_update", tc.args, true); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	if len(hits) != 1 || hits[0] != rule.ID()+"|ext|ext_update" {
		t.Fatalf("auto-allowed hook told %v, want one hit for %s", hits, rule.ID())
	}
	if len(sent) == 0 || sent[0].Through.Kind != ThroughRule || !sent[0].Through.UserRule || sent[0].Through.Rule.UserRuleID() != rule.ID() {
		t.Fatalf("the ledger does not name the rule: %+v", sent)
	}
	for _, s := range sent[1:] {
		if s.Through.Kind != ThroughCard || s.Through.Rule.UserRuleID() != "" {
			t.Fatalf("a carded write names a rule: %+v", s.Through)
		}
	}
}

func TestToolTargetAutoAllowHoldsAcrossConversationsForOneTarget(t *testing.T) {
	rule := mustAutoRule(t, AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowDay)
	r := autoRegistry(t, nil, nil, rule)
	for _, tc := range []struct{ name, conv, args, want string }{
		{"first conversation", "conv_1", `{"account_id":"acc_1","text":"a"}`, "ran"},
		{"second conversation", "conv_9", `{"account_id":"acc_1","text":"b"}`, "ran"},
		{"another account", "conv_1", `{"account_id":"acc_2","text":"a"}`, "ran after a card"},
		{"account with other capitals", "conv_1", `{"ACCOUNT_ID":"acc_1","text":"a"}`, "ran after a card"},
		{"account given twice", "conv_1", `{"account_id":"acc_1","Account_Id":"acc_2"}`, "refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := outcome(ownerInConv(tc.conv), r, "ext_update", tc.args, true); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	// Expired: asks again.
	expired := rule
	expired.At = time.Now().Add(-48 * time.Hour)
	expired.ExpiresAt = time.Now().Add(-time.Hour)
	r = autoRegistry(t, nil, nil, expired)
	if got := outcome(ownerInConv("conv_1"), r, "ext_update", `{"account_id":"acc_1"}`, true); got != "ran after a card" {
		t.Fatalf("expired rule: got %q", got)
	}
}

func TestAutoAllowNeverBeatsHandWrittenRulesOrConfirmAlways(t *testing.T) {
	rule := mustAutoRule(t, AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation)
	args := `{"account_id":"acc_1"}`
	r := autoRegistry(t, []Rule{{Connector: "ext", Action: "ext_update", Decision: Confirm}}, nil, rule)
	if got := outcome(ownerInConv("conv_1"), r, "ext_update", args, true); got != "ran after a card" {
		t.Fatalf("hand-written confirm: got %q", got)
	}
	r = autoRegistry(t, []Rule{{Connector: "ext", Action: "*", Decision: Deny}}, nil, rule)
	if got := outcome(ownerInConv("conv_1"), r, "ext_update", args, true); got != "refused" {
		t.Fatalf("hand-written deny: got %q", got)
	}
	r = autoRegistry(t, nil, []string{"ext_update"}, rule)
	if got := outcome(ownerInConv("conv_1"), r, "ext_update", args, true); got != "ran after a card" {
		t.Fatalf("confirm_always: got %q", got)
	}
	// Revoking (SetUserRules without it) asks again at once.
	r = autoRegistry(t, nil, nil, rule)
	if err := r.SetUserRules(nil); err != nil {
		t.Fatal(err)
	}
	if got := outcome(ownerInConv("conv_1"), r, "ext_update", args, true); got != "ran after a card" {
		t.Fatalf("after revoke: got %q", got)
	}
}

func TestAutoAllowRulesStayOutOfTheNodesGates(t *testing.T) {
	extRule := mustAutoRule(t, AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation)
	larkRule, err := AutoAllowRule("lark", "lark_doc_update", AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, time.Now())
	if err != nil {
		t.Fatalf("lark AutoAllowRule: %v", err)
	}
	r := autoRegistry(t, nil, nil, extRule, larkRule)
	if got := GateRules(r.UserRules(), "ext"); len(got) != 0 {
		t.Fatalf("GateRules gave an auto-allow rule to a command gate: %+v", got)
	}
	if got := GateRules(r.UserRules(), "lark"); len(got) != 0 {
		t.Fatalf("GateRules gave a lark auto-allow rule to a command gate: %+v", got)
	}
	if got := LarkRules(r.UserRules(), nil); len(got) != 0 {
		t.Fatalf("LarkRules exported a lark auto-allow rule to the node's Lark gate: %+v", got)
	}
	if Decide(r.UserRules(), Manifest{}, "ext", "ext_update", json.RawMessage(`{}`)) != Confirm {
		t.Fatal("Decide without a caller let an auto-allow rule through")
	}
	if Decide(r.UserRules(), Manifest{}, "lark", "lark_doc_update", json.RawMessage(`{}`)) != Confirm {
		t.Fatal("Decide without a caller let a lark auto-allow rule through")
	}
}

func TestAutoAllowTargetAndDelegation(t *testing.T) {
	m := Manifest{WritePolicies: []WritePolicy{{Action: "ext_update", ResourceArg: "board"}}}
	if f, v, ok := AutoAllowTarget(m, "ext_update", json.RawMessage(`{"board":"b1","account_id":"acc_1"}`)); !ok || f != "board" || v != "b1" {
		t.Fatalf("resource_arg first: %q %q %v", f, v, ok)
	}
	if f, v, ok := AutoAllowTarget(Manifest{}, "ext_update", json.RawMessage(`{"account_id":"acc_1"}`)); !ok || f != "account_id" || v != "acc_1" {
		t.Fatalf("account_id: %q %q %v", f, v, ok)
	}
	for _, args := range []string{`{"text":"x"}`, `{"account_id":"a b"}`, `{"account_id":7}`, `{"account_id":"` + strings.Repeat("a", 201) + `"}`} {
		if _, _, ok := AutoAllowTarget(Manifest{}, "ext_update", json.RawMessage(args)); ok {
			t.Fatalf("target from %s", args)
		}
	}
	r := autoRegistry(t, nil, nil)
	if !r.ActionTakesArg("ext_resolve", AutoAllowDelegateArg) || r.ActionTakesArg("ext_update", AutoAllowDelegateArg) || r.ActionTakesArg("nope_x", AutoAllowDelegateArg) {
		t.Fatal("ActionTakesArg reads the schema wrong")
	}
}

func TestAutoAllowSensitiveArgsNullAndNested(t *testing.T) {
	for _, tc := range []struct {
		name string
		args string
		want bool
	}{
		{"null literal fails closed", `null`, true},
		{"nested password object", `{"payload":{"password":"x"}}`, true},
		{"nested card number", `{"details":{"card_number":"4111"}}`, true},
		{"nested cvv inside array", `{"items":[{"cvv":"123"}]}`, true},
		{"deeply nested api key", `{"meta":{"auth":{"api_key":"k"}}}`, true},
		{"benign nested payload", `{"payload":{"title":"hello","items":[{"id":"1"}]}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AutoAllowSensitiveArgs(json.RawMessage(tc.args)); got != tc.want {
				t.Fatalf("AutoAllowSensitiveArgs(%s) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}

	rule := mustAutoRule(t, AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation)
	r := autoRegistry(t, nil, nil, rule)
	for _, args := range []string{`null`, `{"payload":{"password":"x"}}`, `{"items":[{"cvv":"123"}]}`} {
		if got := outcome(ownerInConv("conv_1"), r, "ext_update", args, true); got != "ran after a card" {
			t.Fatalf("conversation auto-allow let %s through: got %q, want ran after a card", args, got)
		}
	}
}

func TestAutoAllowTargetRejectsRepeatedAndSensitiveFields(t *testing.T) {
	for _, args := range []string{
		`{"account_id":"safe","account_id":"evil"}`,
		`{"account_id":"safe","ACCOUNT_ID":"evil"}`,
	} {
		if f, v, ok := AutoAllowTarget(Manifest{}, "ext_update", json.RawMessage(args)); ok {
			t.Fatalf("AutoAllowTarget accepted repeated key %s: %q=%q", args, f, v)
		}
	}
	m := Manifest{WritePolicies: []WritePolicy{{Action: "ext_update", ResourceArg: "token"}}}
	if f, v, ok := AutoAllowTarget(m, "ext_update", json.RawMessage(`{"token":"secret"}`)); ok {
		t.Fatalf("AutoAllowTarget accepted sensitive ResourceArg token: %q=%q", f, v)
	}
}

type describeSpyConn struct {
	*fake
	describeCalls int
	doCalls       int
}

func (c *describeSpyConn) Actions() []proto.Tool {
	return []proto.Tool{
		{Name: "ext_resolve", InputSchema: json.RawMessage(`{"type":"object","properties":{"account_id":{"type":"string"},"always_allow":{}}}`)},
	}
}

func (c *describeSpyConn) Describe(_ context.Context, name string, args json.RawMessage) (Action, string, error) {
	c.describeCalls++
	return Action{Name: name}, name + " " + string(args), nil
}

func (c *describeSpyConn) Do(_ context.Context, _ string, _ json.RawMessage) (string, error) {
	c.doCalls++
	return "done", nil
}

func TestApplyDelegatedAlwaysAllowHardening(t *testing.T) {
	always, ok := DelegatedAlwaysAllow(AutoAllowConversation, AutoAllowWhileConversation)
	if !ok {
		t.Fatal("DelegatedAlwaysAllow failed")
	}

	t.Run("nil registry fails closed without panic", func(t *testing.T) {
		var nilReg *Registry
		if _, err := nilReg.ApplyDelegatedAlwaysAllow(context.Background(), "ext", "ext_resolve", json.RawMessage(`{"account_id":"a"}`), always); !errors.Is(err, ErrPrecheckFailed) {
			t.Fatalf("nil registry err = %v, want ErrPrecheckFailed", err)
		}
	})

	newSpy := func(t *testing.T, status Status, hand []Rule) (*Registry, *describeSpyConn) {
		t.Helper()
		spy := &describeSpyConn{fake: &fake{id: "ext", status: status}}
		r := NewRegistry(hand)
		if err := r.Add(spy); err != nil {
			t.Fatal(err)
		}
		return r, spy
	}

	for _, tc := range []struct {
		name string
		args string
	}{
		{"duplicate key", `{"account_id":"safe","account_id":"evil"}`},
		{"case-variant duplicate key", `{"account_id":"safe","Account_ID":"evil"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, spy := newSpy(t, Status{State: StateOK}, nil)
			if _, err := r.ApplyDelegatedAlwaysAllow(context.Background(), "ext", "ext_resolve", json.RawMessage(tc.args), always); !errors.Is(err, ErrPrecheckFailed) {
				t.Fatalf("err = %v, want ErrPrecheckFailed", err)
			}
			if spy.describeCalls != 0 || spy.doCalls != 0 {
				t.Fatalf("Describe/Do ran on duplicate-key payload: describe=%d do=%d", spy.describeCalls, spy.doCalls)
			}
		})
	}

	t.Run("disabled connector does not run Describe", func(t *testing.T) {
		r, spy := newSpy(t, Status{State: StateOK}, nil)
		if err := r.SetEnabled("ext", false); err != nil {
			t.Fatal(err)
		}
		if _, err := r.ApplyDelegatedAlwaysAllow(context.Background(), "ext", "ext_resolve", json.RawMessage(`{"account_id":"a"}`), always); !errors.Is(err, ErrPrecheckFailed) {
			t.Fatalf("err = %v, want ErrPrecheckFailed", err)
		}
		if spy.describeCalls != 0 || spy.doCalls != 0 {
			t.Fatalf("Describe/Do ran on disabled connector: describe=%d do=%d", spy.describeCalls, spy.doCalls)
		}
	})

	t.Run("not signed in connector does not run Describe", func(t *testing.T) {
		r, spy := newSpy(t, Status{State: StateNotSignedIn}, nil)
		if _, err := r.ApplyDelegatedAlwaysAllow(context.Background(), "ext", "ext_resolve", json.RawMessage(`{"account_id":"a"}`), always); !errors.Is(err, ErrPrecheckFailed) {
			t.Fatalf("err = %v, want ErrPrecheckFailed", err)
		}
		if spy.describeCalls != 0 || spy.doCalls != 0 {
			t.Fatalf("Describe/Do ran on non-OK connector: describe=%d do=%d", spy.describeCalls, spy.doCalls)
		}
	})

	t.Run("gate-denied action does not run Describe", func(t *testing.T) {
		r, spy := newSpy(t, Status{State: StateOK}, []Rule{{Connector: "ext", Action: "ext_resolve", Decision: Deny}})
		if _, err := r.ApplyDelegatedAlwaysAllow(context.Background(), "ext", "ext_resolve", json.RawMessage(`{"account_id":"a"}`), always); !errors.Is(err, ErrPrecheckFailed) {
			t.Fatalf("err = %v, want ErrPrecheckFailed", err)
		}
		if spy.describeCalls != 0 || spy.doCalls != 0 {
			t.Fatalf("Describe/Do ran on gate-denied action: describe=%d do=%d", spy.describeCalls, spy.doCalls)
		}
	})

	t.Run("unknown action does not run Describe", func(t *testing.T) {
		r, spy := newSpy(t, Status{State: StateOK}, nil)
		if _, err := r.ApplyDelegatedAlwaysAllow(context.Background(), "ext", "ext_missing", json.RawMessage(`{"account_id":"a"}`), always); !errors.Is(err, ErrPrecheckFailed) {
			t.Fatalf("err = %v, want ErrPrecheckFailed", err)
		}
		if spy.describeCalls != 0 || spy.doCalls != 0 {
			t.Fatalf("Describe/Do ran on unknown action: describe=%d do=%d", spy.describeCalls, spy.doCalls)
		}
	})

	t.Run("payload hash I1 tamper fails closed before Describe or Do", func(t *testing.T) {
		r, spy := newSpy(t, Status{State: StateOK}, nil)
		approvedHash := PayloadHash("ext", "ext_resolve", json.RawMessage(`{"account_id":"a"}`))
		if _, err := r.ApplyDelegatedAlwaysAllowVerified(context.Background(), "ext", "ext_resolve", json.RawMessage(`{"account_id":"tampered"}`), approvedHash, always); !errors.Is(err, ErrPrecheckFailed) {
			t.Fatalf("tampered payload err = %v, want ErrPrecheckFailed", err)
		}
		if spy.describeCalls != 0 || spy.doCalls != 0 {
			t.Fatalf("Describe/Do ran on tampered payload: describe=%d do=%d", spy.describeCalls, spy.doCalls)
		}
	})
}

type unblockedTestConn struct {
	*fake
	actions       []string
	confirmAlways []string
}

func (c unblockedTestConn) Manifest() Manifest {
	m := c.fake.Manifest()
	m.ConfirmAlways = c.confirmAlways
	return m
}

func (c unblockedTestConn) Actions() []proto.Tool {
	out := make([]proto.Tool, len(c.actions))
	for i, name := range c.actions {
		out[i] = proto.Tool{Name: name}
	}
	return out
}

func (c unblockedTestConn) Describe(_ context.Context, name string, args json.RawMessage) (Action, string, error) {
	return Action{Name: name}, name + " " + string(args), nil
}

func (c unblockedTestConn) Do(_ context.Context, _ string, _ json.RawMessage) (string, error) {
	return "done", nil
}

func TestAutoAllowUnblockedConnectorsEnforceRedLines(t *testing.T) {
	for _, tc := range []struct {
		connector string
		action    string
	}{
		{"lark", "lark_doc_update"},
		{"mail", "mail_label"},
		{"club", "club_follow"},
	} {
		t.Run(tc.connector+"/"+tc.action, func(t *testing.T) {
			convRule, err := AutoAllowRule(tc.connector, tc.action, AutoAllowConversation, "conv_1", "", "", AutoAllowWhileConversation, time.Now())
			if err != nil {
				t.Fatalf("AutoAllowRule: %v", err)
			}
			targetRule, err := AutoAllowRule(tc.connector, tc.action, AutoAllowToolTarget, "", "account_id", "acc_1", AutoAllowDay, time.Now())
			if err != nil {
				t.Fatalf("AutoAllowRule target: %v", err)
			}
			r := NewRegistry(nil)
			if err := r.Add(unblockedTestConn{
				fake:    &fake{id: tc.connector, status: Status{State: StateOK}},
				actions: []string{tc.action},
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.SetUserRules([]UserRule{convRule, targetRule}); err != nil {
				t.Fatal(err)
			}
			if got := outcome(ownerInConv("conv_1"), r, tc.action, `{"account_id":"acc_other"}`, true); got != "ran" {
				t.Fatalf("owner in conv_1 got %q, want ran", got)
			}
			if got := outcome(ownerInConv("conv_2"), r, tc.action, `{"account_id":"acc_1"}`, true); got != "ran" {
				t.Fatalf("owner tool_target in conv_2 got %q, want ran", got)
			}
			// Red lines that must always fail closed even for unblocked connectors.
			guestCtx := WithCallContext(context.Background(), CallContext{ConversationID: "conv_1"})
			if got := outcome(guestCtx, r, tc.action, `{"account_id":"acc_1"}`, true); got != "ran after a card" {
				t.Fatalf("guest caller got %q, want ran after a card", got)
			}
			if got := outcome(ConfirmEach(ownerInConv("conv_1")), r, tc.action, `{"account_id":"acc_1"}`, true); got != "ran after a card" {
				t.Fatalf("ConfirmEach got %q, want ran after a card", got)
			}
			privacyCtx := WithOutboundPrivacy(ownerInConv("conv_1"), func(context.Context) bool { return true })
			if got := outcome(privacyCtx, r, tc.action, `{"account_id":"acc_1"}`, true); got != "ran after a card" {
				t.Fatalf("outbound privacy review got %q, want ran after a card", got)
			}
			if got := outcome(ownerInConv("conv_1"), r, tc.action, `{"account_id":"acc_1","nested":{"api_key":"secret"}}`, true); got != "ran after a card" {
				t.Fatalf("nested sensitive arg got %q, want ran after a card", got)
			}
			if got := outcome(ownerInConv("conv_1"), r, tc.action, `{"account_id":"acc_1","Account_ID":"acc_2"}`, true); got != "refused" {
				t.Fatalf("repeated field got %q, want refused", got)
			}
			// ConfirmAlways and hand-written Confirm/Deny beat auto-allow.
			rConfirmAlways := NewRegistry(nil)
			if err := rConfirmAlways.Add(unblockedTestConn{
				fake:          &fake{id: tc.connector, status: Status{State: StateOK}},
				actions:       []string{tc.action},
				confirmAlways: []string{tc.action},
			}); err != nil {
				t.Fatal(err)
			}
			_ = rConfirmAlways.SetUserRules([]UserRule{convRule})
			if got := outcome(ownerInConv("conv_1"), rConfirmAlways, tc.action, `{"account_id":"acc_1"}`, true); got != "ran after a card" {
				t.Fatalf("ConfirmAlways got %q, want ran after a card", got)
			}
			rDeny := NewRegistry([]Rule{{Connector: tc.connector, Action: tc.action, Decision: Deny}})
			if err := rDeny.Add(unblockedTestConn{
				fake:    &fake{id: tc.connector, status: Status{State: StateOK}},
				actions: []string{tc.action},
			}); err != nil {
				t.Fatal(err)
			}
			_ = rDeny.SetUserRules([]UserRule{convRule})
			if got := outcome(ownerInConv("conv_1"), rDeny, tc.action, `{"account_id":"acc_1"}`, true); got != "refused" {
				t.Fatalf("hand-written Deny got %q, want refused", got)
			}
		})
	}
}
