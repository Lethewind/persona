package inboxcontext

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSoftMatchHelpers(t *testing.T) {
	if got := SoftNormalize("  Example   Review\t"); got != "example review" {
		t.Fatalf("SoftNormalize = %q", got)
	}
	if !SoftPhrase("Ask Alice Example to check", "alice example") || SoftPhrase("AliceExample", "alice") {
		t.Fatal("SoftPhrase boundary mismatch")
	}
	if !SoftGroupPhrase("Example Review: check issue", "Example Review") || SoftGroupPhrase("Example Review Extended", "Example Review") {
		t.Fatal("SoftGroupPhrase delimiter mismatch")
	}
	if !SoftSharedURL("see https://example.com/issues/7", "https://example.com/issues/7") || SoftSharedURL("https://example.com/", "https://example.com/") {
		t.Fatal("SoftSharedURL mismatch")
	}
	if SoftDistinct("short text") || !SoftDistinct("Please investigate the upload retry regression in release candidate seven") {
		t.Fatal("SoftDistinct mismatch")
	}
}

func TestReplyPolicyJSONAndCompileHelpers(t *testing.T) {
	if !ValidReplyPolicyRoute(assistantwire.ReplyRouteOwnerDraft) || ValidReplyPolicyRoute("invalid") {
		t.Fatal("ValidReplyPolicyRoute mismatch")
	}
	if got := ReplyPolicySourceUnion([]string{"b", "a"}, []string{"a", "c"}); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("ReplyPolicySourceUnion = %v", got)
	}
	if cat, err := StrictReplyPolicyCategory(`{"category":"  general  "}`); err != nil || cat != "general" {
		t.Fatalf("StrictReplyPolicyCategory = (%q, %v)", cat, err)
	}
	if _, err := StrictReplyPolicyCategory(`{"category":"a","category":"b"}`); err == nil {
		t.Fatal("expected duplicate key error")
	}
	if cat, reason, err := StrictReplyPolicyClassifierOutput(`{"category":"ops","reason":"ok"}`); err != nil || cat != "ops" || reason != "ok" {
		t.Fatalf("StrictReplyPolicyClassifierOutput = (%q, %q, %v)", cat, reason, err)
	}
	if cat, _, err := StrictReplyPolicyClassifierOutput(`{"category":"ops","route":"owner_draft"}`); err == nil || cat != "ops" {
		t.Fatalf("expected route rejection preserving category, got (%q, %v)", cat, err)
	}
	rev, cats, names, sources, rules, timeout := CompileReplyPolicyFields(
		assistantwire.InboxReplyPolicyConfig{
			Enabled:        true,
			Revision:       "v1",
			Categories:     map[string]string{" Ops ": "owner_draft"},
			Sources:        []string{" lark "},
			Rules:          " be careful ",
			TimeoutSeconds: 15,
		},
		map[string]string{"default": "owner_only"},
		30*time.Second,
	)
	if rev == "" || cats["ops"] != "owner_draft" || !slices.Equal(names, []string{"ops"}) || !sources["lark"] || rules != "be careful" || timeout != 15*time.Second {
		t.Fatalf("CompileReplyPolicyFields unexpected: %q %v %v %v %q %v", rev, cats, names, sources, rules, timeout)
	}
}

func TestSettleMessageHelpers(t *testing.T) {
	got := ParseSettleMessages(`{"more":true,"messages":[{"id":"a","pos":"1","mine":true},{"id":"b","pos":"2","text":"trunc`)
	if len(got) != 1 || got[0].ID() != "a" || !got[0].Mine() {
		t.Fatalf("ParseSettleMessages = %+v", got)
	}
	if !PositionAfter("1000", "999") || PositionAfter("999", "1000") || PositionAfter("x", "1") {
		t.Fatal("PositionAfter mismatch")
	}
	if id := ExtractLastContextID("[10:00] A: hi (id=m1)\n[10:01] B: ok (id=m2, reply)"); id != "m2" {
		t.Fatalf("ExtractLastContextID = %q", id)
	}
	if floor := SettleFloor("10", "5"); floor != "10" {
		t.Fatalf("SettleFloor = %q", floor)
	}
	msgs := []SettleMessage{NewSettleMessage("m2", "1056", "", "Me", "done", "m1", "", true)}
	how, at, newest := EvalSettleVerdict("m1", "(id=m1)", "1050", "", "", false, nil, msgs)
	if how != SettledReplied || at != "1056" || newest != "1056" {
		t.Fatalf("EvalSettleVerdict = (%q, %q, %q)", how, at, newest)
	}
}
