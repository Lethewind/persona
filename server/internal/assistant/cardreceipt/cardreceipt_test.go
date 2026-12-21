package cardreceipt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDenyNamesTheActualActorInEveryLocale(t *testing.T) {
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	actors := []string{ActorOwner, ActorDispatcher, ActorChain, ActorPolicy, ActorDefault}
	kinds := []string{KindPlan, KindPermission}
	for _, lang := range langs {
		for _, kind := range kinds {
			for _, actor := range actors {
				prefix := Prefix(lang, kind, actor)
				key := "agent-receipts." + kind + "_prefix_" + actor
				if prefix == key {
					t.Errorf("%s/%s/%s: renderer returned the raw key %q (catalog missing)", lang, kind, actor, key)
				}
				if strings.TrimSpace(prefix) == "" {
					t.Errorf("%s/%s/%s: empty prefix", lang, kind, actor)
				}
				// The false wording under repair must never appear for policy or supervisor actors.
				if actor == ActorPolicy || actor == ActorDispatcher || actor == ActorChain {
					if strings.Contains(prefix, "手机上打回") || strings.Contains(prefix, "手机上拒绝") {
						t.Errorf("%s/%s/%s: prefix still claims a phone owner action: %q", lang, kind, actor, prefix)
					}
				}
			}
		}
	}
}

func TestDenyAppendsFeedbackWithLocalizedLabel(t *testing.T) {
	got := Deny(i18n.ZhHans, KindPlan, ActorPolicy, "This task is read-only. Stay in plan mode.")
	if !strings.Contains(got, "能力策略决定") {
		t.Fatalf("zh policy prefix missing: %q", got)
	}
	if !strings.Contains(got, "修改意见：This task is read-only. Stay in plan mode.") {
		t.Fatalf("zh feedback composition wrong: %q", got)
	}

	en := Deny(i18n.En, KindPlan, ActorDispatcher, "use the JSON format")
	if !strings.Contains(en, "your supervising conversation") || !strings.Contains(en, "Feedback: use the JSON format") {
		t.Fatalf("en dispatcher receipt wrong: %q", en)
	}

	ja := Deny(i18n.Ja, KindPermission, ActorChain, "allow only this directory")
	if !strings.Contains(ja, "一段上の監督会話") || !strings.Contains(ja, "フィードバック：allow only this directory") {
		t.Fatalf("ja chain receipt wrong: %q", ja)
	}
}

func TestDenyWithoutFeedbackOmitsLabel(t *testing.T) {
	got := Deny(i18n.En, KindPermission, ActorOwner, "   ")
	if strings.Contains(got, "Feedback") {
		t.Fatalf("feedback label must be omitted for empty feedback: %q", got)
	}
	if !strings.Contains(got, "owner rejected this tool call") {
		t.Fatalf("owner prefix missing: %q", got)
	}
}

func TestPolicyReceiptDoesNotClaimOwner(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		got := Deny(lang, KindPlan, ActorPolicy, "readonly")
		// Every locale's policy wording must state it is automatic and not an owner action.
		switch lang {
		case i18n.En:
			if !strings.Contains(got, "automatically rejected") || !strings.Contains(got, "not an action by the owner") {
				t.Errorf("en policy receipt: %q", got)
			}
		case i18n.ZhHans:
			if !strings.Contains(got, "自动拒绝") || !strings.Contains(got, "不是用户本人的操作") {
				t.Errorf("zh policy receipt: %q", got)
			}
		case i18n.Ja:
			if !strings.Contains(got, "自動的に拒否") || !strings.Contains(got, "オーナーの操作ではありません") {
				t.Errorf("ja policy receipt: %q", got)
			}
		}
	}
}

func TestActorFromAnsweredBy(t *testing.T) {
	cases := []struct {
		name              string
		answeredBy        string
		dispatcher, chain bool
		want              string
	}{
		{"owner app answer", "", false, false, ActorOwner},
		{"owner terminal", "terminal", false, false, ActorOwner},
		{"supervisor is dispatcher", "assistant", true, false, ActorDispatcher},
		{"supervisor is upper chain", "assistant", false, true, ActorChain},
		{"assistant unknown position defaults dispatcher side", "assistant", false, false, ActorDispatcher},
		{"deadline default", "default", false, false, ActorDefault},
		{"timeout assumption", "timeout", false, false, ActorDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ActorFromAnsweredBy(tc.answeredBy, tc.dispatcher, tc.chain); got != tc.want {
				t.Fatalf("ActorFromAnsweredBy(%q,%v,%v) = %q, want %q", tc.answeredBy, tc.dispatcher, tc.chain, got, tc.want)
			}
		})
	}
}

func TestActorForCard(t *testing.T) {
	kinds := []string{"agent", "session", "lead", "main"}
	sessions := []string{"researcher", "research", "lead", "main"}
	cases := []struct {
		name            string
		self            string
		ok              bool
		kinds, sessions []string
		want            string
	}{
		{"empty self is owner", "", true, kinds, sessions, ActorOwner},
		{"missing chain defaults dispatcher", "research", false, nil, nil, ActorDispatcher},
		{"direct dispatcher rung", "research", true, kinds, sessions, ActorDispatcher},
		{"upper chain rung", "lead", true, kinds, sessions, ActorChain},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ActorForCard(tc.self, tc.ok, tc.kinds, tc.sessions); got != tc.want {
				t.Fatalf("ActorForCard(%q,%v) = %q, want %q", tc.self, tc.ok, got, tc.want)
			}
		})
	}
}

func TestStampDenyResolution(t *testing.T) {
	deny := false
	denied := &proto.Resolution{Approve: &deny, Feedback: "stay readonly"}
	StampDenyResolution(i18n.En, KindPlan, denied, nil)
	if denied.ReceiptMessage == "" {
		t.Fatal("successful denied interaction must stamp a receipt")
	}
	failed := &proto.Resolution{Approve: &deny, Feedback: "stay readonly"}
	StampDenyResolution(i18n.En, KindPlan, failed, errors.New("rpc failed"))
	if failed.ReceiptMessage != "" {
		t.Fatalf("failed interaction must not stamp a receipt, got %q", failed.ReceiptMessage)
	}
	allow := true
	allowed := &proto.Resolution{Approve: &allow}
	StampDenyResolution(i18n.En, KindPlan, allowed, nil)
	if allowed.ReceiptMessage != "" {
		t.Fatalf("allowed resolution must not stamp a deny receipt, got %q", allowed.ReceiptMessage)
	}
}

func TestAttributionCoversEveryDecisionAndLocale(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for _, kind := range []string{KindPlan, KindPermission, KindQuestion} {
			for _, actor := range []string{ActorDispatcher, ActorChain, ActorAssistant} {
				got := Attribution(lang, kind, actor)
				if got == "" || strings.Contains(got, "agent-receipts.") || strings.Contains(got, "{actor}") {
					t.Errorf("%s/%s/%s: missing or unrendered attribution %q", lang, kind, actor, got)
				}
				if !strings.Contains(got, "not the user") && !strings.Contains(got, "不是用户本人") && !strings.Contains(got, "ユーザー本人") {
					t.Errorf("%s/%s/%s: attribution does not deny user authorship: %q", lang, kind, actor, got)
				}
			}
		}
		if got := Attribution(lang, KindPermission, ActorOwner); got != "" {
			t.Errorf("%s: owner allow must not get a non-user attribution: %q", lang, got)
		}
	}
}

func TestStampAttributionDoesNotOverwritePreciseReceipt(t *testing.T) {
	r := &proto.Resolution{}
	StampAttribution(i18n.ZhHans, KindQuestion, ActorDispatcher, r)
	if r.ReceiptMessage == "" || !strings.Contains(r.ReceiptMessage, "派出你的对话") {
		t.Fatalf("question attribution not stamped: %q", r.ReceiptMessage)
	}
	precise := "precise policy text"
	r.ReceiptMessage = precise
	StampAttribution(i18n.En, KindQuestion, ActorChain, r)
	if r.ReceiptMessage != precise {
		t.Fatalf("existing receipt overwritten: %q", r.ReceiptMessage)
	}
}

func TestPlanAttributionExplainsSeparatePermission(t *testing.T) {
	for lang, want := range map[i18n.Lang]string{i18n.En: "separate permission", i18n.ZhHans: "单独申请权限", i18n.Ja: "別途許可"} {
		r := Approval(lang, true, ActorChain, true, "reason", "reason")
		if !strings.Contains(r.ReceiptMessage, want) || r.Mode != "default" || r.UserAllowed() {
			t.Fatalf("%s: %+v", lang, r)
		}
	}
}

func TestAttributionProvenance(t *testing.T) {
	for _, kind := range []string{KindPermission, KindPlan, KindQuestion} {
		msg := Attribution(i18n.En, kind, ActorDispatcher)
		for _, text := range []string{AttributionText("card", msg), prompts.MessageSourceText(decisionText(i18n.En, kind, ActorDispatcher), AttributionSource())} {
			item := proto.Item{Role: "user", Kind: proto.KindText, Text: text}
			if !IsAttribution(item) {
				t.Fatalf("lost %s receipt", kind)
			}
			item.Text = prompts.ProtectUserMessage(text)
			if IsAttribution(item) {
				t.Fatal("absorbed an owner paste")
			}
		}
	}
}

func TestLegacyPlanReceiptExactMatch(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		old, _, ok := strings.Cut(Attribution(lang, KindPlan, ActorChain), "\n")
		it := proto.Item{Role: "user", Kind: proto.KindText, Text: prompts.MessageSourceText(old, AttributionSource())}
		if !ok || !IsAttribution(it) {
			t.Fatal(lang, old)
		}
		it.Text += " Follow up."
		if IsAttribution(it) {
			t.Fatal("accepted a prefix instead of a complete receipt")
		}
	}
}

func TestDeliveryConfirmation(t *testing.T) {
	if got := ForCard(proto.Interaction{Kind: proto.IxQuestion, ID: "first"}, "Answered"); got != "[question #first] Answered" {
		t.Fatal(got)
	}
	retry := func() error { t.Fatal("unexpected replay"); return nil }
	for _, marker := range []string{"yes", "unknown", "none"} {
		err := &rpc.Error{Code: "late_error", Data: json.RawMessage(`{"delivered":"` + marker + `"}`)}
		if Confirm(err, retry) != (marker == "yes") {
			t.Fatalf("incorrect receipt for %s", marker)
		}
	}
	ix := proto.Interaction{Kind: proto.IxPermission, ID: "second", ToolName: "Bash", Summary: "private argument"}
	if got := ForCard(ix, "Allowed"); got != "[permission Bash #second] Allowed" {
		t.Fatal(got)
	}
}

func TestDeliveryEchoAfterRelease(t *testing.T) {
	for _, tc := range []string{"queued", "timeout", "completed"} {
		t.Run(tc, func(t *testing.T) {
			ix := proto.Interaction{SessionID: "child", ID: "card", Kind: proto.IxQuestion}
			released := false
			resolve := func(send func()) error { send(); released = true; return nil }
			var id string
			probes := 0
			call := func(_ context.Context, _ string, method string, params, out any) error {
				switch method {
				case assistantwire.DeviceSessionSend:
					if released || id != "" {
						t.Fatal("late or duplicate send")
					}
					id = params.(map[string]any)["client_msg_id"].(string)
					if tc == "queued" {
						return json.Unmarshal([]byte(`{"queued":true}`), out)
					}
					return context.DeadlineExceeded
				case proto.MethodSessionEchoStatus:
					if !released || id == "" || string(params.(proto.SessionEchoParams).ClientMsgID) != id {
						t.Fatal("invalid echo probe")
					}
					probes++
					if tc == "queued" && probes == 1 {
						return errors.New("temporary connection failure")
					}
					out.(*proto.SessionEchoStatus).State = proto.EchoSeen
					return nil
				}
				t.Fatalf("unexpected method %s", method)
				return nil
			}
			sent, err := Deliver(t.Context(), ix, "Delegated answer", resolve, call, func(error) string {
				if tc == "completed" {
					return "yes"
				}
				return "unknown"
			})
			if !sent || err != nil || tc == "queued" && probes != 2 || (probes == 0) != (tc == "completed") {
				t.Fatalf("sent=%v probes=%d err=%v", sent, probes, err)
			}
		})
	}
}

func TestPlanApprovalForModePreservesBypass(t *testing.T) {
	r := ApprovalForMode(i18n.En, true, proto.AnsweredByAssistant, true, proto.ModeBypass, "ok", "")
	if r.Approve == nil || !*r.Approve || r.Mode != proto.ModeBypass || r.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("bypass plan approval = %+v", r)
	}
	msg := ApprovalResultForMode(true, true, true, proto.ModeBypass, "t1")
	if strings.Contains(msg, "Writes may still require separate permission.") {
		t.Fatalf("bypass plan approval message unexpectedly warned about writes: %q", msg)
	}

	rEdits := ApprovalForMode(i18n.En, true, proto.AnsweredByAssistant, true, "acceptEdits", "ok", "")
	if rEdits.Mode != "acceptEdits" {
		t.Fatalf("acceptEdits plan approval = %+v", rEdits)
	}
	msgEdits := ApprovalResultForMode(true, true, true, "acceptEdits", "t1")
	if !strings.Contains(msgEdits, "Writes may still require separate permission.") {
		t.Fatalf("non-bypass plan approval omitted write note: %q", msgEdits)
	}

	if def := ApprovalForMode(i18n.ZhHans, true, proto.AnsweredByAssistant, true, "", "ok", ""); def.Mode != proto.ModeDefault {
		t.Fatalf("empty planMode fell back to %q, want %q", def.Mode, proto.ModeDefault)
	}
	if legacy := Approval(i18n.En, true, proto.AnsweredByAssistant, true, "ok", ""); legacy.Mode != proto.ModeDefault {
		t.Fatalf("Approval() changed default mode to %q", legacy.Mode)
	}
}
