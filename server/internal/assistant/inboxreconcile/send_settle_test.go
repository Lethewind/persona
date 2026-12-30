package inboxreconcile

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func TestExtractInboxMessageIDsDeduplicatesStringsAndObjects(t *testing.T) {
	meta := json.RawMessage(`{"messages":["om_1",{"id":"om_2","pos":"om_3"},"om_1",{"id":" om_4 "}]}`)
	got := ExtractInboxMessageIDs("om_last", "om_alias", "om_lark", meta)
	want := []string{"om_last", "om_alias", "om_lark", "om_1", "om_2", "om_3", "om_4"}
	if !slices.Equal(got, want) {
		t.Fatalf("ExtractInboxMessageIDs = %v, want %v", got, want)
	}
}

func TestPrependSendFactNoteIdempotentAndBounded(t *testing.T) {
	at := time.Date(2026, 12, 19, 14, 25, 0, 0, time.UTC)
	note := FormatInboxSendFactNote(at, connectorwire.OutboundIdentityUser, connectorwire.SentOriginLeader, time.UTC)
	if note != "[14:25 user/leader sent a message to this chat]" {
		t.Fatalf("FormatInboxSendFactNote = %q", note)
	}

	updated, changed := PrependSendFactNote("Original rationale", note, 600)
	if !changed || !strings.HasPrefix(updated, note+"\nOriginal rationale") {
		t.Fatalf("first prepend: updated=%q changed=%v", updated, changed)
	}
	again, changed := PrependSendFactNote(updated, note, 600)
	if changed || again != updated {
		t.Fatalf("second prepend should be idempotent: again=%q changed=%v", again, changed)
	}
	clipped, changed := PrependSendFactNote(strings.Repeat("x", 100), note, 40)
	if !changed || !strings.HasSuffix(clipped, "…") || len([]rune(clipped)) > 41 {
		t.Fatalf("bounded clip failed: len=%d text=%q", len([]rune(clipped)), clipped)
	}
}

func TestExtractInboxTargetScopeCoversMentionGroupDMAndBot(t *testing.T) {
	larkFeed := func(thread string) (string, bool) {
		if strings.HasPrefix(thread, "lark:") {
			return strings.TrimPrefix(thread, "lark:"), true
		}
		return "", false
	}

	// Non-IM items fail closed.
	if _, _, _, _, _, ok := ExtractInboxTargetScope(true, "mail", "mail", false, "", 0, false, false, "", "", false, "", nil, "lark", "", false, larkFeed); ok {
		t.Fatal("non-IM item must fail closed")
	}

	// Lark group with explicit account ID.
	acct, kind, conn, tgt, thr, ok := ExtractInboxTargetScope(false, "lark", "group", true, "feed_1", 7, true, true, "topic", "om_root", false, "", nil, "lark", "", false, larkFeed)
	if !ok || acct != "7" || kind != connectorwire.TargetKindGroup || conn != "lark" || tgt != "feed_1" || thr != "om_root" {
		t.Fatalf("lark group scope = (%q,%q,%q,%q,%q,%v)", acct, kind, conn, tgt, thr, ok)
	}

	// P0-1 #4: Legacy Lark row with AccountID==0 maps to primary account "1" (never "default").
	acct, kind, conn, tgt, thr, ok = ExtractInboxTargetScope(false, "lark", "dm", true, "feed_legacy", 0, false, false, "", "", false, "", nil, "lark", "", false, larkFeed)
	if !ok || acct != "1" || kind != connectorwire.TargetKindUserP2P || conn != "lark" || tgt != "feed_legacy" || thr != "" {
		t.Fatalf("legacy lark account 0 scope = (%q,%q,%q,%q,%q,%v), want acct=1", acct, kind, conn, tgt, thr, ok)
	}

	// Connector mention item maps to TargetKindGroup (not dropped!).
	acct, kind, conn, tgt, thr, ok = ExtractInboxTargetScope(false, "larkcli", "mention", false, "", 0, false, false, "", "", true, "chat:oc_mention", nil, "lark", "oc_mention", true, larkFeed)
	if !ok || acct != "default" || kind != connectorwire.TargetKindGroup || conn != "larkcli" || tgt != "oc_mention" || thr != "" {
		t.Fatalf("larkcli mention scope = (%q,%q,%q,%q,%q,%v)", acct, kind, conn, tgt, thr, ok)
	}

	// P1-4: Connector thread extracts structured topic segment from connThread (never localized ReplyTo prose).
	acct, kind, conn, tgt, thr, ok = ExtractInboxTargetScope(false, "larkcli", "group", false, "", 0, false, false, "", "", true, "chat:oc_topic:thread:omt_42:handoff:om_99", nil, "lark", "oc_topic", true, larkFeed)
	if !ok || acct != "default" || kind != connectorwire.TargetKindGroup || conn != "larkcli" || tgt != "oc_topic" || thr != "omt_42" {
		t.Fatalf("larkcli thread scope = (%q,%q,%q,%q,%q,%v), want thr=omt_42", acct, kind, conn, tgt, thr, ok)
	}

	// Bot item maps to TargetKindBotP2P.
	_, kind, _, _, _, ok = ExtractInboxTargetScope(false, "lark", "bot", true, "feed_bot", 1, false, false, "", "", false, "", nil, "lark", "", false, larkFeed)
	if !ok || kind != connectorwire.TargetKindBotP2P {
		t.Fatalf("bot item scope kind=%q ok=%v, want bot_p2p", kind, ok)
	}

	// Unknown connector tag fallback.
	_, kind, conn, tgt, _, ok = ExtractInboxTargetScope(false, "slack", "dm", false, "", 0, false, false, "", "", true, "opaque", []connector.Tag{{Key: connector.TagChat, Value: "D123"}}, "lark", "", false, larkFeed)
	if !ok || kind != connectorwire.TargetKindUserP2P || conn != "slack" || tgt != "D123" {
		t.Fatalf("connector tag fallback = (%q,%q,%q,%v)", kind, conn, tgt, ok)
	}

	// A source rule that owns the thread format but cannot verify a target fails closed: no raw-thread fallback.
	_, _, _, brokenTarget, _, ok := ExtractInboxTargetScope(false, "larkcli", "mention", false, "", 0, false, false, "", "", true, "larkcli:chat:oc_broken", nil, "lark", "", true, larkFeed)
	if ok || brokenTarget != "" {
		t.Fatalf("an unverified ruled thread must not yield a target: target=%q ok=%v", brokenTarget, ok)
	}

	// A different source reusing the same Lark-shaped thread has no rule target; the core must not derive the Lark
	// chat id from the prefix. Its generic thread coordinate is source-owned, and reply eligibility is tested separately.
	_, _, conn, otherTarget, _, ok := ExtractInboxTargetScope(false, "other", "mention", false, "", 0, false, false, "", "", true, "larkcli:chat:oc_mention", nil, "lark", "", false, larkFeed)
	if !ok || conn != "other" || otherTarget == "oc_mention" {
		t.Fatalf("unruled source must not parse a Lark chat id: conn=%q target=%q ok=%v", conn, otherTarget, ok)
	}
}

func TestExtractInboxOutboundSpecRejectsUnruledSource(t *testing.T) {
	thread := "larkcli:chat:oc_mention"
	// The registered Lark rule verifies the target: the connector can answer.
	channel, target, replyTo, inThread, account, outThread, ok := ExtractInboxOutboundSpec(
		false, "larkcli", false, "", 0, "", false, "", "", true, true, thread, "om_1", "oc_mention")
	if !ok || channel != "larkcli" || target != "oc_mention" || replyTo != "om_1" || inThread || account != "" || outThread != thread {
		t.Fatalf("ruled connector spec = (%q,%q,%q,%v,%q,%q,%v)", channel, target, replyTo, inThread, account, outThread, ok)
	}
	// Another source reusing the same thread format has no verified target and gains no reply route.
	if _, _, _, _, _, _, ok = ExtractInboxOutboundSpec(
		false, "other", false, "", 0, "", false, "", "", true, true, thread, "om_1", ""); ok {
		t.Fatal("an unruled source with a look-alike Lark thread gained a reply route")
	}
	// The legacy Lark gateway keeps its own feed branch.
	channel, target, _, _, _, _, ok = ExtractInboxOutboundSpec(
		false, "lark", true, "feed_1", 1, "om_root", true, "topic", "", false, false, "", "", "")
	if !ok || channel != "lark" || target != "feed_1" {
		t.Fatalf("legacy lark gateway spec = (%q,%q,%v)", channel, target, ok)
	}
}

func TestDecideGroupRepliedActionDelegatesToSendSettlesItem(t *testing.T) {
	// Replaceable reply draft with waiting on owner -> ClearSuggestion + SynthesizeFollow + AdvanceState.
	act := DecideGroupRepliedAction(true, true, false, false, false)
	if !act.ClearSuggestion() || !act.SynthesizeFollow() || act.KeepAgent() || act.DisarmAutoStart() {
		t.Fatalf("replaceable reply action = %+v", act)
	}
	// Non-replaceable suggestion with agent handling -> DisarmAutoStart + KeepAgent, no clear.
	act = DecideGroupRepliedAction(true, false, false, false, true)
	if act.ClearSuggestion() || !act.DisarmAutoStart() || !act.KeepAgent() {
		t.Fatalf("non-replaceable action = %+v", act)
	}
	// EvaluateSendFactSettlement checks newerInboundAfterSend from UpdatedAt/ArrivedAt.
	tSend := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	fv := supervisepure.NewSendFactView(true, connectorwire.OutboundIdentityUser, true, connectorwire.TargetKindGroup, 12, tSend, "om_1", "", 0, false)
	dec := EvaluateSendFactSettlement(fv, "it_1", true, connectorwire.TargetKindGroup, true, "reply", 1, true, false, 10, true, tSend.Add(-time.Minute), false, true, tSend.Add(time.Minute), tSend.Add(-2*time.Minute), "om_1", false, []string{"om_1"})
	if !dec.ClearDraft() || dec.AdvanceState() {
		t.Fatalf("newer inbound must clear draft without advancing state: %+v", dec)
	}
}

func TestComputeMailTargetVersion(t *testing.T) {
	if _, _, ok := ComputeMailTargetVersion(struct{}{}, nil); ok {
		t.Fatal("empty uids must not produce a mail target")
	}
	payload := struct {
		Account string   `json:"account"`
		UIDs    []uint32 `json:"uids"`
	}{Account: "acc1", UIDs: []uint32{10, 42}}
	uid, v1, ok := ComputeMailTargetVersion(payload, payload.UIDs)
	if !ok || uid != 42 || len(v1) != 64 {
		t.Fatalf("ComputeMailTargetVersion() = (%d, %q, %v), want uid=42, 64-hex version", uid, v1, ok)
	}
	payload.UIDs = []uint32{10, 43}
	uid2, v2, ok := ComputeMailTargetVersion(payload, payload.UIDs)
	if !ok || uid2 != 43 || v2 == v1 {
		t.Fatalf("changed UIDs produced (%d, %q, %v), want uid=43 and distinct version", uid2, v2, ok)
	}
}
