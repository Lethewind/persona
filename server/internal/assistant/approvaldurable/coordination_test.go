package approvaldurable

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSendFactAndEventGetters(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 30, 0, 0, time.UTC)
	row := db.SentAsUser{
		ID:              42,
		SettledSeq:      42,
		At:              at,
		Connector:       "lark",
		Text:            "Top secret body text",
		OriginKind:      connectorwire.SentOriginLeader,
		MessageRef:      "om_sent_42",
		OutboundEventID: "obe_00000000000000000000000000000042",
		Target:          json.RawMessage(`{"chat":"feed_9","resolved_target":"oc_9","reply_to":"om_in_1","account_scope":"1","target_kind":"group"}`),
		Origin:          json.RawMessage(`{"machine_id":"m1","session_id":"s1"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent","identity":"user","inbox_item_id":"item_9","suggestion_version":3,"interaction_id":"ix_42","draft_payload_hash":"h_draft","approved_payload_hash":"h_appr","sent_payload_hash":"h_sent"}`),
	}
	f := SendFactFromRow(row)
	if f.ReplyTo() != "om_in_1" || f.Identity() != connectorwire.OutboundIdentityUser || f.OriginKind() != connectorwire.SentOriginLeader ||
		f.SuggestionVersion() != 3 || f.ApprovalID() != "ix_42" ||
		f.DraftPayloadHash() != "h_draft" || f.ApprovedPayloadHash() != "h_appr" || f.SentPayloadHash() != "h_sent" {
		t.Fatalf("unexpected SendFact getters: %+v", f)
	}
	lm, ls := f.LogicalConversation()
	if lm != "m1" || ls != "s1" {
		t.Fatalf("LogicalConversation = (%q, %q), want (m1, s1)", lm, ls)
	}
	ev := SendFactEventFromRow(row, 42)
	if ev.ReplyTo() != "om_in_1" || ev.Identity() != connectorwire.OutboundIdentityUser || ev.OriginKind() != connectorwire.SentOriginLeader ||
		ev.SuggestionVersion() != 3 || ev.ApprovalID() != "ix_42" ||
		ev.DraftPayloadHash() != "h_draft" || ev.ApprovedPayloadHash() != "h_appr" || ev.SentPayloadHash() != "h_sent" ||
		!ev.Delivered() || ev.ChatTargetKey() != NewTargetKey("1", connectorwire.TargetKindGroup, "lark", "feed_9", "") {
		t.Fatalf("unexpected SendFactEvent getters: %+v", ev)
	}
	em, es := ev.LogicalConversation()
	if em != "m1" || es != "s1" {
		t.Fatalf("event LogicalConversation = (%q, %q), want (m1, s1)", em, es)
	}
}

func TestBuildCoordinationViewWindowCapAliasesAndHashEquality(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)
	ctx := context.Background()

	kLark := NewTargetKey("1", connectorwire.TargetKindGroup, "lark", "feed_1", "")
	kCLI := NewTargetKey("1", connectorwire.TargetKindGroup, "larkcli", "oc_1", "")
	edge, err := NewTargetAliasEdge(kLark, kCLI, connectorwire.AliasEvidencePrepareCanonical)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := comp.RecordTargetAlias(ctx, edge); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	// Insert 1 stale send (>2h ago) and 7 recent sends (to verify newest-5 cap, not oldest-5).
	_, _ = st.RecordSentAsUser(ctx, db.SentAsUser{
		At:              now.Add(-3 * time.Hour),
		Connector:       "lark",
		Text:            "old body",
		OriginKind:      connectorwire.SentOriginInboxAgent,
		Target:          json.RawMessage(`{"chat":"feed_1","account_scope":"1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: "obe_00000000000000000000000000000300",
	})
	for i := 1; i <= 7; i++ {
		conn := "lark"
		chat := "feed_1"
		acct := "1"
		if i%2 == 0 {
			conn, chat, acct = "larkcli", "oc_1", "default"
		}
		hash := fmt.Sprintf("hash_%d", i)
		_, _ = st.RecordSentAsUser(ctx, db.SentAsUser{
			At:              now.Add(-time.Duration(70-i*8) * time.Minute),
			Connector:       conn,
			Text:            "OTHER_SESSION_SECRET_BODY",
			OriginKind:      connectorwire.SentOriginLeader,
			Target:          json.RawMessage(fmt.Sprintf(`{"chat":%q,"account_scope":%q,"target_kind":"group"}`, chat, acct)),
			LetThrough:      json.RawMessage(fmt.Sprintf(`{"outcome":"sent","sent_payload_hash":%q}`, hash)),
			OutboundEventID: connectorwire.OutboundEventID(fmt.Sprintf("obe_0000000000000000000000000000030%d", i)),
		})
	}
	// Cross-account send must NEVER appear.
	_, _ = st.RecordSentAsUser(ctx, db.SentAsUser{
		At:              now.Add(-5 * time.Minute),
		Connector:       "lark",
		Text:            "acct 2 body",
		OriginKind:      connectorwire.SentOriginLeader,
		Target:          json.RawMessage(`{"chat":"feed_1","account_scope":"2","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent","sent_payload_hash":"hash_7"}`),
		OutboundEventID: "obe_00000000000000000000000000000399",
	})

	pending := []PendingCardMeta{
		// Caller card itself: must be excluded from count.
		NewPendingCardMeta("ix_self", "m1", "s1", "lark", "feed_1", nil, "1", connectorwire.TargetKindGroup, "hash_7", "hash_7", now, true, false),
		// Another pending card on aliased larkcli target with identical hash.
		NewPendingCardMeta("ix_other_1", "m1", "s2", "larkcli", "oc_1", nil, "default", connectorwire.TargetKindGroup, "hash_7", "", now, true, false),
		// Another pending card on lark target with different hash.
		NewPendingCardMeta("ix_other_2", "m1", "s3", "lark", "feed_1", nil, "1", connectorwire.TargetKindGroup, "hash_other", "", now, true, false),
		// Different account scope: must be excluded.
		NewPendingCardMeta("ix_acct2", "m1", "s4", "lark", "feed_1", nil, "2", connectorwire.TargetKindGroup, "hash_7", "", now, true, false),
	}
	bindings := BindingsFromPairs([][2]string{{"direction", "Release"}, {"direction", "Release"}, {"todo", "Ship v2"}})

	view := comp.BuildCoordinationView(ctx, kLark, "ix_self", "hash_7", pending, bindings, now)
	if len(view.RecentSends()) != CoordinationMaxRecentSends {
		t.Fatalf("recent sends count = %d, want %d", len(view.RecentSends()), CoordinationMaxRecentSends)
	}
	// Newest send (i=7, now-14m) must be the last element (i.e., newest 5 were kept, not oldest 5).
	if got := view.RecentSends()[4].At(); !got.Equal(now.Add(-14 * time.Minute)) {
		t.Fatalf("newest recent send At = %v, want %v", got, now.Add(-14*time.Minute))
	}
	if !view.SamePayloadRecentlySent() {
		t.Fatal("expected SamePayloadRecentlySent=true for hash_7")
	}
	if view.PendingApprovalCount() != 2 || !view.SamePayloadPending() {
		t.Fatalf("pending count=%d samePayloadPending=%v, want 2/true", view.PendingApprovalCount(), view.SamePayloadPending())
	}
	if len(view.Bindings()) != 2 {
		t.Fatalf("bindings should be deduplicated to 2, got %d", len(view.Bindings()))
	}
}

func TestCardNoticesWakeDedupAndApplySendFactToPendingCards(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)

	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	kLark := NewTargetKey("1", connectorwire.TargetKindGroup, "lark", "feed_1", "")
	kCLI := NewTargetKey("1", connectorwire.TargetKindGroup, "larkcli", "oc_1", "")
	peers := []TargetKey{kLark, kCLI}

	// Canonical wake key is identical regardless of peer order.
	ck1 := CanonicalTargetKeyForWake([]TargetKey{kLark, kCLI})
	ck2 := CanonicalTargetKeyForWake([]TargetKey{kCLI, kLark})
	if ck1 == "" || ck1 != ck2 {
		t.Fatalf("CanonicalTargetKeyForWake mismatch: %q vs %q", ck1, ck2)
	}

	// Set / read / clear card notice.
	comp.SetCardNotice("ix_1", now, "notice A")
	if got := comp.CardNotice("ix_1", now); got != "notice A" {
		t.Fatalf("CardNotice = %q, want notice A", got)
	}
	comp.ClearCardNotice("ix_1", now)
	if got := comp.CardNotice("ix_1", now); got != "" {
		t.Fatalf("CardNotice after clear = %q, want empty", got)
	}

	// Cross-logical-conv wake dedup: first fires, second within 10m suppressed, after 10m fires again.
	if !comp.ShouldWakeOrigin("m1/s2", ck1, now) {
		t.Fatal("first wake must be allowed")
	}
	if comp.ShouldWakeOrigin("m1/s2", ck1, now.Add(9*time.Minute)) {
		t.Fatal("second wake within 10m must be deduped")
	}
	if !comp.ShouldWakeOrigin("m1/s2", ck1, now.Add(OriginWakeDedupTTL+time.Second)) {
		t.Fatal("wake after 10m TTL must be allowed again")
	}

	// ApplySendFactToPendingCards:
	// - ix_self (same approvalID) -> skipped
	// - ix_same_conv (same logical conversation as sender) -> annotated, NO wake
	// - ix_other_waiting (different logical conv, waiting) -> annotated + wake (1st send only)
	// - ix_other_not_waiting (different logical conv, not waiting) -> annotated, NO wake
	ev := SendFactEventFromRow(db.SentAsUser{
		ID:         10,
		SettledSeq: 10,
		At:         now,
		Connector:  "larkcli",
		OriginKind: connectorwire.SentOriginLeader,
		Target:     json.RawMessage(`{"chat":"oc_1","account_scope":"default","target_kind":"group"}`),
		Origin:     json.RawMessage(`{"machine_id":"m1","session_id":"s_leader"}`),
		LetThrough: json.RawMessage(`{"outcome":"sent","interaction_id":"ix_self","sent_payload_hash":"h_same"}`),
	}, 10)
	cards := []PendingCardMeta{
		NewPendingCardMeta("ix_self", "m1", "s_leader", "larkcli", "oc_1", nil, "default", connectorwire.TargetKindGroup, "h_same", "", now, true, false),
		NewPendingCardMeta("ix_same_conv", "m1", "s_leader", "lark", "feed_1", nil, "1", connectorwire.TargetKindGroup, "h_other", "", now, true, false),
		NewPendingCardMeta("ix_other_waiting", "m1", "s_other", "lark", "feed_1", nil, "1", connectorwire.TargetKindGroup, "h_same", "", now, true, true),
		NewPendingCardMeta("ix_other_not_waiting", "m1", "s_other2", "lark", "feed_1", nil, "1", connectorwire.TargetKindGroup, "h_other", "", now, false, false),
	}
	logicalKeyFn := func(m, s string) string { return m + "/" + s }
	formatFn := func(_ time.Time, _ connectorwire.OutboundIdentity, _ connectorwire.SentOriginKind, same bool, _ i18n.Lang, _ *time.Location) string {
		if same {
			return "sent same"
		}
		return "sent other"
	}

	actions := comp.ApplySendFactToPendingCards(ev, peers, "m1/s_leader", cards, i18n.En, time.UTC, now, logicalKeyFn, formatFn, nil)
	if len(actions) != 3 {
		t.Fatalf("expected 3 affected cards (skipping ix_self), got %d: %+v", len(actions), actions)
	}
	byID := map[string]CardSendFactAction{}
	for _, a := range actions {
		byID[a.InteractionID()] = a
	}
	if _, selfIncluded := byID["ix_self"]; selfIncluded {
		t.Fatal("self approval card must be skipped")
	}
	if byID["ix_same_conv"].ShouldWake() || comp.CardNotice("ix_same_conv", now) != "sent other" {
		t.Fatalf("ix_same_conv unexpected: act=%+v notice=%q", byID["ix_same_conv"], comp.CardNotice("ix_same_conv", now))
	}
	if !byID["ix_other_waiting"].ShouldWake() || !byID["ix_other_waiting"].Private() || comp.CardNotice("ix_other_waiting", now) != "sent same" {
		t.Fatalf("ix_other_waiting unexpected: act=%+v notice=%q", byID["ix_other_waiting"], comp.CardNotice("ix_other_waiting", now))
	}
	if byID["ix_other_not_waiting"].ShouldWake() {
		t.Fatal("non-waiting card must not trigger origin wake")
	}

	// Second send 2 minutes later still updates notice, but origin wake for m1/s_other is deduped!
	actions2 := comp.ApplySendFactToPendingCards(ev, peers, "m1/s_leader", cards, i18n.En, time.UTC, now.Add(2*time.Minute), logicalKeyFn, formatFn, nil)
	for _, a := range actions2 {
		if a.InteractionID() == "ix_other_waiting" && a.ShouldWake() {
			t.Fatal("second wake within 10m must be suppressed")
		}
	}
}

func TestQueryConfirmSendFactsWatermarkShortCircuit(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)
	ctx := context.Background()

	k := NewTargetKey("1", connectorwire.TargetKindGroup, "lark", "feed_1", "")
	id1, _ := st.RecordSentAsUser(ctx, db.SentAsUser{
		Connector:       "lark",
		Text:            "first send",
		Target:          json.RawMessage(`{"chat":"feed_1","account_scope":"1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: "obe_00000000000000000000000000000401",
	})
	// When draftSeq >= watermark, QueryConfirmSendFacts short-circuits with zero facts.
	facts, _ := comp.QueryConfirmSendFacts(ctx, k, id1)
	if len(facts) != 0 {
		t.Fatalf("draftSeq >= watermark must return 0 facts, got %d", len(facts))
	}
	// When draftSeq < watermark, it returns facts after draftSeq.
	facts, peers := comp.QueryConfirmSendFacts(ctx, k, 0)
	if len(facts) != 1 || facts[0].SettledSeq() != id1 || len(peers) == 0 {
		t.Fatalf("draftSeq < watermark: facts=%+v peers=%+v", facts, peers)
	}
	// TargetKindFromInboxKind covers "mention".
	if got := TargetKindFromInboxKind("mention"); got != connectorwire.TargetKindGroup {
		t.Fatalf("TargetKindFromInboxKind(mention) = %q, want group", got)
	}
	// Ensure no secret body strings ever appear in CoordinationView getters.
	view := comp.BuildCoordinationView(ctx, k, "", "", nil, nil, time.Now().UTC())
	if len(view.RecentSends()) != 1 || strings.Contains(fmt.Sprintf("%+v", view.RecentSends()), "first send") {
		t.Fatalf("CoordinationView leaked raw body: %+v", view.RecentSends())
	}
}

func TestSendFactEmptyAccountScopeNormalizationAndStrictCardPeerMatching(t *testing.T) {
	// P0-1: Empty/omitted account_scope normalizes to "default" so ChatTargetKey().Valid() is true.
	ev := SendFactEventFromRow(db.SentAsUser{
		ID:         7,
		SettledSeq: 7,
		Connector:  "larkcli",
		Target:     json.RawMessage(`{"chat":"oc_omitted","target_kind":"group"}`),
		LetThrough: json.RawMessage(`{"outcome":"sent"}`),
	}, 7)
	if ev.AccountScope() != "default" || !ev.ChatTargetKey().Valid() {
		t.Fatalf("omitted account_scope should normalize to default: acct=%q valid=%v", ev.AccountScope(), ev.ChatTargetKey().Valid())
	}

	now := time.Now().UTC()

	// P1-6 (a): Zero-alias same raw target ID "12345" on slack (acct-B) vs discord (default) NEVER matches!
	discordCard := NewPendingCardMeta("ix_discord", "m1", "s1", "discord", "12345", nil, "default", connectorwire.TargetKindGroup, "", "", now, true, false)
	slackPeers := []TargetKey{NewTargetKey("acct-B", connectorwire.TargetKindGroup, "slack", "12345", "")}
	if discordCard.MatchesTargetPeers("slack", "acct-B", connectorwire.TargetKindGroup, slackPeers) {
		t.Fatal("zero-alias same target ID across slack(acct-B) and discord(default) must NEVER match")
	}

	// P1-6 (b): lark Account "2" NEVER matches a larkcli("default") card whose PrepOptions reference Account "1"
	// (nor a disabled option for Account "2")!
	rawArgs, _ := json.Marshal(map[string]any{"channel": "larkcli", "target": "oc_shared", "source_account": ""})
	d, err := approvalops.NewDurable(approvalops.FamilyMessageSend, "message_send", rawArgs)
	if err != nil {
		t.Fatal(err)
	}
	d, err = d.WithMeta(map[string]any{
		"default_sender": "larkcli:user",
		"prep_options": []assistantwire.InboxOutboundOption{
			{
				Key:            "larkcli:user",
				Connector:      "larkcli",
				OptionKey:      "user",
				ChatScope:      connectorwire.OutboundChatScopeGroup,
				DispatchTarget: "oc_shared",
				ResolvedTarget: "oc_shared",
			},
			{
				Key:            "lark:1",
				Connector:      "lark",
				OptionKey:      "1",
				ChatScope:      connectorwire.OutboundChatScopeGroup,
				DispatchTarget: "feed_1",
				ResolvedTarget: "feed_1",
			},
			{
				Key:            "lark:2",
				Connector:      "lark",
				OptionKey:      "2",
				ChatScope:      connectorwire.OutboundChatScopeGroup,
				DispatchTarget: "feed_2",
				ResolvedTarget: "feed_2",
				Disabled:       true,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, ok := PendingMessageSendMeta(proto.Interaction{ID: "ix_cli", ToolName: "message_send", CreatedAt: now}, &d, true)
	if !ok {
		t.Fatal("PendingMessageSendMeta returned false")
	}
	for _, st := range meta.ScopedTargets() {
		if st.AccountScope() == "2" {
			t.Fatalf("disabled option account 2 leaked into ScopedTargets: %+v", meta.ScopedTargets())
		}
	}
	acct2Peers := []TargetKey{
		NewTargetKey("2", connectorwire.TargetKindGroup, "lark", "feed_2", ""),
		NewTargetKey("2", connectorwire.TargetKindGroup, "larkcli", "oc_shared", ""),
	}
	if meta.MatchesTargetPeers("lark", "2", connectorwire.TargetKindGroup, acct2Peers) {
		t.Fatal("lark Account 2 must NEVER match a larkcli(default) card whose PrepOptions reference Account 1")
	}
	// Account "1" DOES match!
	acct1Peers := []TargetKey{
		NewTargetKey("1", connectorwire.TargetKindGroup, "lark", "feed_1", ""),
		NewTargetKey("1", connectorwire.TargetKindGroup, "larkcli", "oc_shared", ""),
	}
	if !meta.MatchesTargetPeers("lark", "1", connectorwire.TargetKindGroup, acct1Peers) {
		t.Fatal("lark Account 1 should match card referencing Account 1")
	}

	// P1-7: CanonicalTargetKeyForWake stays identical across non-default ("work") vs symmetric ("default" + "work") peers!
	workLark := NewTargetKey("work", connectorwire.TargetKindGroup, "lark", "feed_w", "")
	workCLI := NewTargetKey("work", connectorwire.TargetKindGroup, "larkcli", "oc_w", "")
	defaultCLI := NewTargetKey("default", connectorwire.TargetKindGroup, "larkcli", "oc_w", "")
	kFromWork := CanonicalTargetKeyForWake([]TargetKey{workLark, workCLI})
	kFromDefault := CanonicalTargetKeyForWake([]TargetKey{defaultCLI, workLark, workCLI})
	if kFromWork == "" || kFromWork != kFromDefault {
		t.Fatalf("CanonicalTargetKeyForWake drifted across work vs default: %q vs %q", kFromWork, kFromDefault)
	}

	// P1-2: Symmetric expansion succeeds for single unambiguous non-default account and fails closed on 2 conflicting accounts.
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)
	ctx := context.Background()
	e1, _ := NewTargetAliasEdge(workLark, workCLI, connectorwire.AliasEvidencePrepareCanonical)
	if _, _, err := comp.RecordTargetAlias(ctx, e1); err != nil {
		t.Fatal(err)
	}
	symPeers, err := comp.ExpandTargetAliasesSymmetric(ctx, defaultCLI)
	if err != nil || len(symPeers) != 3 {
		t.Fatalf("unambiguous symmetric expansion = %+v (err=%v), want 3 peers", symPeers, err)
	}
	// Add second distinct account claiming the same (larkcli, oc_w) endpoint -> MUST fail closed!
	otherLark := NewTargetKey("personal", connectorwire.TargetKindGroup, "lark", "feed_p", "")
	otherCLI := NewTargetKey("personal", connectorwire.TargetKindGroup, "larkcli", "oc_w", "")
	e2, _ := NewTargetAliasEdge(otherLark, otherCLI, connectorwire.AliasEvidencePrepareCanonical)
	if _, _, err := comp.RecordTargetAlias(ctx, e2); err != nil {
		t.Fatal(err)
	}
	ambigPeers, err := comp.ExpandTargetAliasesSymmetric(ctx, defaultCLI)
	if err != nil || len(ambigPeers) != 1 || ambigPeers[0] != defaultCLI {
		t.Fatalf("multi-account ambiguous symmetric expansion must fail closed: got %+v (err=%v)", ambigPeers, err)
	}

	// P2-2: onLive returning false clears stale notice, emits 0 actions, and does NOT consume the 10m wake bucket!
	comp.SetCardNotice("ix_live", now, "stale notice")
	cardLive := NewPendingCardMeta("ix_live", "m1", "s_origin", "larkcli", "oc_w", nil, "default", connectorwire.TargetKindGroup, "", "", now, true, false)
	evWake := SendFactEventFromRow(db.SentAsUser{
		ID: 99, SettledSeq: 99, At: now, Connector: "lark",
		Target:     json.RawMessage(`{"chat":"feed_w","account_scope":"work","target_kind":"group"}`),
		Origin:     json.RawMessage(`{"machine_id":"m1","session_id":"s_leader"}`),
		LetThrough: json.RawMessage(`{"outcome":"sent"}`),
	}, 99)
	formatNotice := func(_ time.Time, _ connectorwire.OutboundIdentity, _ connectorwire.SentOriginKind, _ bool, _ i18n.Lang, _ *time.Location) string {
		return "live notice"
	}
	deadActions := comp.ApplySendFactToPendingCards(evWake, []TargetKey{workLark, workCLI}, "m1/s_leader", []PendingCardMeta{cardLive}, i18n.En, time.UTC, now, nil, formatNotice,
		func(_ string, _ time.Time, _ func()) bool { return false })
	if len(deadActions) != 0 || comp.CardNotice("ix_live", now) != "" {
		t.Fatalf("terminal card must produce 0 actions and clear notice: actions=%+v notice=%q", deadActions, comp.CardNotice("ix_live", now))
	}
	// Wake bucket must still be unconsumed because the dead card was skipped!
	if !comp.ShouldWakeOrigin("m1/s_origin", kFromWork, now) {
		t.Fatal("skipped terminal card must not consume the 10m origin wake bucket")
	}
}

func TestQueryConfirmSendFactsMultiPagePaginationAndTieSafety(t *testing.T) {
	h := newFakeHost(t)
	st := newSendFactMemStore()
	h.SetStore(st)
	comp := New(h)
	ctx := context.Background()

	kLark := NewTargetKey("1", connectorwire.TargetKindGroup, "lark", "feed_pag", "")
	kCLI := NewTargetKey("1", connectorwire.TargetKindGroup, "larkcli", "oc_pag", "")
	edge, err := NewTargetAliasEdge(kLark, kCLI, connectorwire.AliasEvidencePrepareCanonical)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := comp.RecordTargetAlias(ctx, edge); err != nil {
		t.Fatal(err)
	}

	// Baseline send captured at draftSeq.
	draftSeq, err := st.RecordSentAsUser(ctx, db.SentAsUser{
		Connector:       "lark",
		Text:            "baseline before draft",
		Target:          json.RawMessage(`{"chat":"feed_pag","account_scope":"1","target_kind":"group"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: "obe_00000000000000000000000000001000",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Earliest attributable reply right after draftSeq (index 0 of returned facts).
	earlyID, err := st.RecordSentAsUser(ctx, db.SentAsUser{
		Connector:       "larkcli",
		Text:            "early attributable reply",
		Target:          json.RawMessage(`{"chat":"oc_pag","account_scope":"default","target_kind":"group","reply_to":"om_early"}`),
		LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
		OutboundEventID: "obe_00000000000000000000000000001001",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Insert 260 additional intervening sends (> confirmSendFactsPageSize=200) and tie row #200 & #201
	// on the exact page boundary with identical SettledSeq and distinct IDs!
	const extraCount = 260
	var lastID int64
	for i := 1; i <= extraCount; i++ {
		conn, chat, acct := "larkcli", "oc_pag", "default"
		if i%2 == 0 {
			conn, chat, acct = "lark", "feed_pag", "1"
		}
		id, err := st.RecordSentAsUser(ctx, db.SentAsUser{
			Connector:       conn,
			Text:            fmt.Sprintf("root send %d", i),
			Target:          json.RawMessage(fmt.Sprintf(`{"chat":%q,"account_scope":%q,"target_kind":"group"}`, chat, acct)),
			LetThrough:      json.RawMessage(`{"outcome":"sent"}`),
			OutboundEventID: connectorwire.OutboundEventID(fmt.Sprintf("obe_%032d", 2000+i)),
		})
		if err != nil {
			t.Fatal(err)
		}
		lastID = id
	}
	// Tie row #200 (index 200 in st.rows: 1 baseline + 1 early + 198 extra) and row #201 on the same SettledSeq
	// so the page break at confirmSendFactsPageSize=200 splits two rows sharing SettledSeq!
	st.mu.Lock()
	boundarySeq := st.rows[confirmSendFactsPageSize].SettledSeq
	st.rows[confirmSendFactsPageSize+1].SettledSeq = boundarySeq
	tiedSecondID := st.rows[confirmSendFactsPageSize+1].ID
	st.queryFactCalls = 0
	st.mu.Unlock()

	facts, peers := comp.QueryConfirmSendFacts(ctx, kLark, draftSeq)
	wantCount := 1 + extraCount
	if len(facts) != wantCount {
		t.Fatalf("QueryConfirmSendFacts returned %d facts, want %d (no truncation, no skipped tied row)", len(facts), wantCount)
	}
	if len(peers) != 2 {
		t.Fatalf("expected 2 aliased peers, got %+v", peers)
	}
	if facts[0].ID() != earlyID || facts[0].ReplyTo() != "om_early" {
		t.Fatalf("earliest attributable reply lost/reordered: got id=%d reply_to=%q, want id=%d reply_to=om_early",
			facts[0].ID(), facts[0].ReplyTo(), earlyID)
	}
	if facts[confirmSendFactsPageSize-1].SettledSeq() != boundarySeq ||
		facts[confirmSendFactsPageSize].SettledSeq() != boundarySeq ||
		facts[confirmSendFactsPageSize].ID() != tiedSecondID {
		t.Fatalf("page-boundary tied rows broken: [%d]=(seq=%d,id=%d) [%d]=(seq=%d,id=%d), want boundarySeq=%d tiedSecondID=%d",
			confirmSendFactsPageSize-1, facts[confirmSendFactsPageSize-1].SettledSeq(), facts[confirmSendFactsPageSize-1].ID(),
			confirmSendFactsPageSize, facts[confirmSendFactsPageSize].SettledSeq(), facts[confirmSendFactsPageSize].ID(),
			boundarySeq, tiedSecondID)
	}
	if facts[len(facts)-1].ID() != lastID {
		t.Fatalf("last fact id = %d, want %d", facts[len(facts)-1].ID(), lastID)
	}
	st.mu.Lock()
	calls := st.queryFactCalls
	st.mu.Unlock()
	// 1 call from SentAsUserWatermark (in memStore) + 2 page queries (200 + 61 rows) = 3.
	if calls != 3 {
		t.Fatalf("memStore QuerySendFacts calls = %d, want 3 (1 watermark + 2 ascending pages)", calls)
	}

	// Verify WithAfterCursor directly respects (seq, rowID) tie-breaking.
	afterTie, err := comp.QuerySendFacts(ctx, NewSendFactQuery(kLark).
		WithIncludeChatAliases(true).
		WithDeliveredOnly(true).
		WithAfterCursor(boundarySeq, facts[confirmSendFactsPageSize-1].ID()).
		WithLimit(2))
	if err != nil || len(afterTie) != 2 || afterTie[0].ID() != tiedSecondID {
		t.Fatalf("WithAfterCursor across tie = %+v (err=%v), want first id=%d", afterTie, err, tiedSecondID)
	}

	// Verify stalled-cursor guard terminates cleanly without infinite looping if a store misbehaves.
	st.mu.Lock()
	st.forceStallOnce = true
	st.mu.Unlock()
	stalledFacts, _ := comp.QueryConfirmSendFacts(ctx, kLark, draftSeq)
	if len(stalledFacts) != confirmSendFactsPageSize {
		t.Fatalf("stalled cursor should break after first page (%d rows), got %d", confirmSendFactsPageSize, len(stalledFacts))
	}
}
