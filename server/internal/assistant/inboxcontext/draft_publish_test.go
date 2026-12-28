package inboxcontext

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestDraftPublishContextAndDecode(t *testing.T) {
	if pub, txt, by := DraftPublish(context.Background()); pub || txt != "" || by != "" {
		t.Fatalf("bare context = (%v, %q, %q), want (false, \"\", \"\")", pub, txt, by)
	}
	ctx := WithDraftPublish(context.Background(), "  I will check after lunch.  ", "work-context")
	if pub, txt, by := DraftPublish(ctx); !pub || txt != "I will check after lunch." || by != "work-context" {
		t.Fatalf("WithDraftPublish = (%v, %q, %q), want (true, trimmed, work-context)", pub, txt, by)
	}

	ins, txt, pub := DecodeDraftRequest(strings.NewReader(`{"instruction":"tell Alex later","text":"  After lunch  ","publish_suggestion":true}`))
	if ins != "tell Alex later" || txt != "After lunch" || !pub {
		t.Fatalf("DecodeDraftRequest = (%q, %q, %v)", ins, txt, pub)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/id/draft", strings.NewReader(`{"instruction":"later","text":"After lunch","publish_suggestion":true}`))
	req.Header.Set(assistantwire.RoleHeader, "extension")
	req.Header.Set(assistantwire.ExtensionHeader, "work-context")
	dctx, gotIns := DraftRequestContext(context.Background(), req)
	if gotIns != "later" {
		t.Fatalf("DraftRequestContext instruction = %q", gotIns)
	}
	if p, fb, by := DraftPublish(dctx); !p || fb != "After lunch" || by != "work-context" {
		t.Fatalf("DraftRequestContext publish = (%v, %q, %q)", p, fb, by)
	}

	// Extension callers without publish_suggestion still preserve extension attribution without enabling publish/fallback.
	callerCtx := WithDraftCaller(context.Background(), "  work-context  ")
	if p, fb, by := DraftPublish(callerCtx); p || fb != "" || by != "work-context" {
		t.Fatalf("WithDraftCaller = (%v, %q, %q), want (false, \"\", work-context)", p, fb, by)
	}
	if p, fb, by := DraftPublish(WithDraftCaller(context.Background(), "   ")); p || fb != "" || by != "" {
		t.Fatalf("blank WithDraftCaller = (%v, %q, %q), want (false, \"\", \"\")", p, fb, by)
	}

	reqOnDemandExt := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/id/draft", strings.NewReader(`{"instruction":"later","text":"Ignored fallback"}`))
	reqOnDemandExt.Header.Set(assistantwire.RoleHeader, "extension")
	reqOnDemandExt.Header.Set(assistantwire.ExtensionHeader, "work-context")
	dctx2, gotIns2 := DraftRequestContext(context.Background(), reqOnDemandExt)
	if gotIns2 != "later" {
		t.Fatalf("DraftRequestContext on-demand instruction = %q", gotIns2)
	}
	if p, fb, by := DraftPublish(dctx2); p || fb != "" || by != "work-context" {
		t.Fatalf("DraftRequestContext on-demand ext = (%v, %q, %q), want (false, \"\", work-context)", p, fb, by)
	}

	reqOnDemandOwner := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/id/draft", strings.NewReader(`{"instruction":"later"}`))
	reqOnDemandOwner.Header.Set(assistantwire.RoleHeader, "full")
	dctx3, _ := DraftRequestContext(context.Background(), reqOnDemandOwner)
	if p, fb, by := DraftPublish(dctx3); p || fb != "" || by != "" {
		t.Fatalf("DraftRequestContext on-demand owner = (%v, %q, %q), want (false, \"\", \"\")", p, fb, by)
	}
}

func TestCompleteOrFallbackDraftAndResponseHelpers(t *testing.T) {
	errUnconf := errors.New("unconfigured")
	isUnconf := func(err error) bool { return errors.Is(err, errUnconf) }

	// Direct fallback when no instruction is given and publish_suggestion=true.
	pctx := WithDraftPublish(context.Background(), "Will check by 2pm.", "work-context")
	got, err := CompleteOrFallbackDraft(pctx, "", false, func() (string, error) {
		t.Fatal("complete should not run when direct fallback applies")
		return "", nil
	}, isUnconf)
	if err != nil || got != "Will check by 2pm." {
		t.Fatalf("direct fallback = (%q, %v)", got, err)
	}

	// Model unconfigured falls back to supplied text when publish_suggestion=true.
	got, err = CompleteOrFallbackDraft(pctx, "tell them 2pm", false, func() (string, error) {
		return "", errUnconf
	}, isUnconf)
	if err != nil || got != "Will check by 2pm." {
		t.Fatalf("unconfigured fallback = (%q, %v)", got, err)
	}

	// WriteDraftSuccess encodes text + optional suggestion_version.
	rec := httptest.NewRecorder()
	WriteDraftSuccess(rec, "Hello", 3)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"suggestion_version":3`) {
		t.Fatalf("WriteDraftSuccess = %d %s", rec.Code, rec.Body.String())
	}

	// AIVisibleFilterConfig fails closed with 503 when config cannot be loaded.
	rec2 := httptest.NewRecorder()
	cfg, prov, ok := AIVisibleFilterConfig(rec2, context.Background(), true, func(context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		return nil, errors.New("db down")
	}, nil, errors.New("inbox unavailable"))
	if ok || cfg != nil || prov != nil || rec2.Code != http.StatusServiceUnavailable {
		t.Fatalf("AIVisibleFilterConfig failure = (%v, %v, %v, %d)", cfg, prov, ok, rec2.Code)
	}
}

func TestItemMentionedAndIsExtensionRequest(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   string
		lark   *assistantwire.InboxLark
		doc    *assistantwire.InboxDoc
		moment *assistantwire.InboxMoment
		want   bool
	}{
		{"lark_at_me", "mention", &assistantwire.InboxLark{AtMe: true}, nil, nil, true},
		{"lark_at_all_only", "mention", &assistantwire.InboxLark{AtAll: true, MentionPosition: "12"}, nil, nil, false},
		{"lark_at_all_and_at_me", "mention", &assistantwire.InboxLark{AtAll: true, AtMe: true, MentionPosition: "14"}, nil, nil, true},
		{"lark_mention_pos_without_at_all", "group", &assistantwire.InboxLark{MentionPosition: "15"}, nil, nil, true},
		{"lark_plain_group", "group", &assistantwire.InboxLark{IsGroup: true}, nil, nil, false},
		{"doc_mention", "doc", nil, &assistantwire.InboxDoc{Notice: "mention"}, nil, true},
		{"doc_comment", "doc", nil, &assistantwire.InboxDoc{Notice: "comment"}, nil, false},
		{"moment_at_in_comment", "moment", nil, nil, &assistantwire.InboxMoment{Notice: "atInComment"}, true},
		{"moment_comment", "moment", nil, nil, &assistantwire.InboxMoment{Notice: "comment"}, false},
		{"generic_connector_mention", "mention", nil, nil, nil, true},
		{"generic_connector_group", "group", nil, nil, nil, false},
	} {
		if got := ItemMentioned(tc.kind, tc.lark, tc.doc, tc.moment); got != tc.want {
			t.Errorf("%s: ItemMentioned() = %v, want %v", tc.name, got, tc.want)
		}
	}

	reqFull := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	reqFull.Header.Set(assistantwire.RoleHeader, "full")
	if IsExtensionRequest(reqFull) {
		t.Fatal("full-role request classified as extension")
	}
	reqExtRole := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	reqExtRole.Header.Set(assistantwire.RoleHeader, "extension")
	if !IsExtensionRequest(reqExtRole) {
		t.Fatal("extension-role request not classified as extension")
	}
	reqExtHeader := httptest.NewRequest(http.MethodGet, "/api/v1/inbox", nil)
	reqExtHeader.Header.Set(assistantwire.RoleHeader, "full")
	reqExtHeader.Header.Set(assistantwire.ExtensionHeader, "work-context")
	if !IsExtensionRequest(reqExtHeader) {
		t.Fatal("request with ExtensionHeader not classified as extension")
	}
}

func TestCheckExtensionSuggestionConfirmAndPartitionVisibleTargets(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/id/suggestion", nil)
	req.Header.Set(assistantwire.RoleHeader, "extension")
	rec := httptest.NewRecorder()
	if CheckExtensionSuggestionConfirm(rec, req, "confirm", "confirm") {
		t.Fatal("extension confirm should be refused")
	}
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), CodeExtensionConfirmForbidden) ||
		!strings.Contains(rec.Body.String(), "extensions cannot confirm inbox suggestions") {
		t.Fatalf("unexpected extension confirm refusal: %d %s", rec.Code, rec.Body.String())
	}

	kept, hidden, err := PartitionVisibleTargets([]string{"v1", "h1", "h1", "v2"}, func(s string) string { return s },
		func(id string) (bool, error) { return id != "h1", nil })
	if err != nil || len(kept) != 2 || kept[0] != "v1" || kept[1] != "v2" || len(hidden) != 1 || hidden[0] != "h1" {
		t.Fatalf("PartitionVisibleTargets = (%v, %v, %v)", kept, hidden, err)
	}

	visCfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}}
	ctx := WithBulkVisibility(context.Background(), visCfg, map[string]bool{"lark": true})
	gotCfg, gotAllowed, ok := BulkVisibility(ctx)
	if !ok || gotCfg != visCfg || !gotAllowed["lark"] {
		t.Fatalf("BulkVisibility = (%v, %v, %v)", gotCfg, gotAllowed, ok)
	}

	type skip struct{ id string }
	skips := []skip{{id: "missing-2"}, {id: "stale-3"}, {id: "hidden-1"}, {id: "hidden-4"}}
	OrderSkips(skips, func(s skip) string { return s.id }, map[string]int{
		"hidden-1": 0, "missing-2": 1, "stale-3": 2, "hidden-4": 3,
	})
	wantOrder := []string{"hidden-1", "missing-2", "stale-3", "hidden-4"}
	for i, w := range wantOrder {
		if skips[i].id != w {
			t.Fatalf("OrderSkips[%d] = %q, want %q (all=%v)", i, skips[i].id, w, skips)
		}
	}

	// ExtensionRuleVisible enforces chat-only rules under an active boundary and fails closed on DirectChats.
	boundCfg := &assistantwire.InboxVisibilityConfig{
		Sources:     []string{"lark", "extconn"},
		Chats:       []string{"chat-hidden"},
		DirectChats: true,
	}
	allowed := map[string]bool{"lark": true, "mail": true}
	isPubGroup := func(src, id string) bool { return src == "lark" && id == "chat-public" }
	if ExtensionRuleVisible("lark", "sender", "ou_1", boundCfg, allowed, isPubGroup) {
		t.Fatal("cross-chat sender rule must be hidden while visibility boundary applies")
	}
	if ExtensionRuleVisible("lark", "repo", "org/repo", boundCfg, allowed, isPubGroup) {
		t.Fatal("cross-chat repo rule must be hidden while visibility boundary applies")
	}
	if ExtensionRuleVisible("lark", "chat", "chat-hidden", boundCfg, allowed, isPubGroup) {
		t.Fatal("explicitly hidden chat rule must be hidden")
	}
	if ExtensionRuleVisible("lark", "chat", "dm-unknown", boundCfg, allowed, isPubGroup) {
		t.Fatal("unknown chat under DirectChats=true must fail closed")
	}
	if ExtensionRuleVisible("extconn", "chat", "extchat", boundCfg, allowed, isPubGroup) {
		t.Fatal("undeclared connector rule must be hidden")
	}
	if !ExtensionRuleVisible("lark", "chat", "chat-public", boundCfg, allowed, isPubGroup) {
		t.Fatal("visible group chat rule should be visible")
	}
	if !ExtensionRuleVisible("mail", "sender", "a@example.com", boundCfg, allowed, isPubGroup) {
		t.Fatal("unbounded source sender rule should stay visible")
	}
	// An unbounded source with no items in memory (absent from providerAllowed) must still be visible (N5-3).
	if !ExtensionRuleVisible("github", "repo", "org/repo", boundCfg, allowed, isPubGroup) {
		t.Fatal("unbounded empty source repo rule must not be over-filtered")
	}
	// English, zh-Hans, and ja localized errors must all resolve to their catalog translations (N5-5).
	for _, tc := range []struct {
		name string
		err  error
		key  string
	}{
		{"rule_forbidden", errExtensionRuleForbidden, "inbox-errors.extension_rule_forbidden"},
		{"confirm_forbidden", errExtensionConfirmForbidden, "inbox-errors.extension_confirm_forbidden"},
	} {
		en := i18n.Localize(tc.err, i18n.En)
		zh := i18n.Localize(tc.err, i18n.ZhHans)
		ja := i18n.Localize(tc.err, i18n.Ja)
		if en == "" || en != i18n.T(i18n.En, tc.key) {
			t.Fatalf("%s en = %q, want %q", tc.name, en, i18n.T(i18n.En, tc.key))
		}
		if zh == "" || zh != i18n.T(i18n.ZhHans, tc.key) || zh == en {
			t.Fatalf("%s zh-Hans = %q, want %q (distinct from en)", tc.name, zh, i18n.T(i18n.ZhHans, tc.key))
		}
		if ja == "" || ja != i18n.T(i18n.Ja, tc.key) || ja == en {
			t.Fatalf("%s ja = %q, want %q (distinct from en)", tc.name, ja, i18n.T(i18n.Ja, tc.key))
		}
	}
	// HTTP response honours zh-Hans writer language for extension confirm refusal.
	zhRec := httptest.NewRecorder()
	if CheckExtensionSuggestionConfirm(langRecorder{ResponseRecorder: zhRec, lang: i18n.ZhHans}, req, "confirm", "confirm") {
		t.Fatal("zh-Hans extension confirm should be refused")
	}
	if wantZh := i18n.T(i18n.ZhHans, "inbox-errors.extension_confirm_forbidden"); !strings.Contains(zhRec.Body.String(), wantZh) {
		t.Fatalf("zh-Hans confirm refusal body = %s, want %q", zhRec.Body.String(), wantZh)
	}
}

type langRecorder struct {
	*httptest.ResponseRecorder
	lang i18n.Lang
}

func (r langRecorder) Lang() i18n.Lang { return r.lang }

func TestCollectVisibleDoneAndTimesSignalTruncation(t *testing.T) {
	origMax := VisibleDoneMaxPages
	VisibleDoneMaxPages = 3
	t.Cleanup(func() { VisibleDoneMaxPages = origMax })

	baseTime := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	type row struct {
		id      string
		at      time.Time
		visible bool
	}
	// Unending full pages of 50 rows, 1 visible on the first -> hits the 3-page scan cap; a fourth one-row read finds
	// more history past it, so the scan is truncated.
	var pages int
	fetchFull := func(before time.Time, beforeID string, fetchLimit int) ([]row, time.Time, string, int, error) {
		pages++
		out := make([]row, fetchLimit)
		for i := range out {
			ts := baseTime.Add(-time.Duration(pages*1000+i) * time.Second)
			out[i] = row{id: "row", at: ts, visible: pages == 1 && i == 0}
		}
		last := out[len(out)-1]
		return out, last.at, last.id, len(out), nil
	}
	kept, _, _, hasNext, truncated, err := CollectVisibleDone(5, time.Time{}, "", fetchFull,
		func(r *row) bool { return r.visible },
		func(r *row) (time.Time, string) { return r.at, r.id })
	if err != nil || len(kept) != 1 || hasNext || !truncated || pages != 4 {
		t.Fatalf("CollectVisibleDone truncated = (len=%d, hasNext=%v, truncated=%v, pages=%d, err=%v), want (1, false, true, 4, nil)",
			len(kept), hasNext, truncated, pages, err)
	}

	pages = 0
	times, daysTrunc, err := CollectVisibleDoneTimes(fetchFull,
		func(r *row) bool { return r.visible },
		func(r *row) *time.Time { return &r.at })
	if err != nil || len(times) != 1 || !daysTrunc || pages != 4 {
		t.Fatalf("CollectVisibleDoneTimes truncated = (len=%d, truncated=%v, pages=%d, err=%v), want (1, true, 4, nil)",
			len(times), daysTrunc, pages, err)
	}

	// Exactly 3 full pages and nothing after them: the budget ends with the history, which is not truncated.
	exact := func(before time.Time, beforeID string, fetchLimit int) ([]row, time.Time, string, int, error) {
		rows, last, lastID, n, err := fetchFull(before, beforeID, fetchLimit)
		if pages > 3 {
			return nil, time.Time{}, "", 0, nil
		}
		return rows, last, lastID, n, err
	}
	pages = 0
	kept, _, _, hasNext, truncated, err = CollectVisibleDone(5, time.Time{}, "", exact,
		func(r *row) bool { return r.visible },
		func(r *row) (time.Time, string) { return r.at, r.id })
	if err != nil || len(kept) != 1 || hasNext || truncated || pages != 4 {
		t.Fatalf("CollectVisibleDone exact = (len=%d, hasNext=%v, truncated=%v, pages=%d, err=%v), want (1, false, false, 4, nil)",
			len(kept), hasNext, truncated, pages, err)
	}
	pages = 0
	times, daysTrunc, err = CollectVisibleDoneTimes(exact,
		func(r *row) bool { return r.visible },
		func(r *row) *time.Time { return &r.at })
	if err != nil || len(times) != 1 || daysTrunc || pages != 4 {
		t.Fatalf("CollectVisibleDoneTimes exact = (len=%d, truncated=%v, pages=%d, err=%v), want (1, false, 4, nil)",
			len(times), daysTrunc, pages, err)
	}

	// Exhausting history within the page budget reports truncated=false.
	fetchShort := func(before time.Time, beforeID string, fetchLimit int) ([]row, time.Time, string, int, error) {
		r := row{id: "only", at: baseTime, visible: true}
		return []row{r}, r.at, r.id, 1, nil
	}
	kept2, _, _, hasNext2, truncated2, err := CollectVisibleDone(5, time.Time{}, "", fetchShort,
		func(r *row) bool { return r.visible },
		func(r *row) (time.Time, string) { return r.at, r.id })
	if err != nil || len(kept2) != 1 || hasNext2 || truncated2 {
		t.Fatalf("CollectVisibleDone short = (len=%d, hasNext=%v, truncated=%v, err=%v), want (1, false, false, nil)",
			len(kept2), hasNext2, truncated2, err)
	}
}

func TestVisibleGroupChatsLinearLookupAndSuggestedReplyChainText(t *testing.T) {
	type item struct {
		src, chat string
		excluded  bool
	}
	items := map[string]item{
		"a": {src: "lark", chat: " pub-group ", excluded: false},
		"b": {src: "lark", chat: "mixed-1", excluded: false},
		"c": {src: "lark", chat: "mixed-1", excluded: true},
		"d": {src: "lark", chat: "dm-only", excluded: true},
	}
	vis := VisibleGroupChats(items,
		func(it item) (string, string, bool) { return it.src, it.chat, true },
		func(it item) bool { return it.excluded })
	if !vis("lark", "pub-group") {
		t.Fatal("visible group chat should be allowed")
	}
	if vis("lark", "mixed-1") || vis("lark", "dm-only") || vis("lark", "unknown") {
		t.Fatal("excluded, mixed, and unknown chats must be rejected")
	}
	if got := SuggestedReplyChainText(i18n.En, "", ""); got != i18n.T(i18n.En, "assistant-inbox_chain.suggested_reply") {
		t.Fatalf("assistant chain text = %q", got)
	}
	if got := SuggestedReplyChainText(i18n.En, "work-context", "Work Helper"); !strings.Contains(got, "Work Helper") || strings.Contains(got, "Assistant") {
		t.Fatalf("extension chain text = %q, want extension label without Assistant", got)
	}
	if got := SuggestedReplyChainText(i18n.ZhHans, "work-context", ""); !strings.Contains(got, "work-context") {
		t.Fatalf("zh-Hans fallback extension chain text = %q, want extension id", got)
	}
}

func TestExtensionLabelCapsAtRuneBoundary(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"short", "  Work Helper ", "Work Helper"},
		{"one line", "Work\n\tHelper", "Work Helper"},
		{"exactly 64", strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{"ascii cut", strings.Repeat("a", 65), strings.Repeat("a", 64) + "…"},
		{"multibyte cut", strings.Repeat("名", 200), strings.Repeat("名", 64) + "…"},
		{"emoji cut", strings.Repeat("🧩", 70), strings.Repeat("🧩", 64) + "…"},
	} {
		if got := ExtensionLabel(tc.in); got != tc.want || !utf8.ValidString(got) {
			t.Errorf("%s: ExtensionLabel = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := ExtensionLabel(ExtensionLabel(strings.Repeat("名", 200))); got != strings.Repeat("名", 64)+"…" {
		t.Fatalf("ExtensionLabel is not idempotent: %q", got)
	}
	long := strings.Repeat("名", 100)
	if got := SuggestedReplyChainText(i18n.En, "work-context", long); strings.Contains(got, strings.Repeat("名", 65)) ||
		!strings.Contains(got, strings.Repeat("名", 64)+"…") {
		t.Fatalf("chain text = %q, want the name cut to 64 runes", got)
	}
}

func TestFilterVisibleRulesShowsOnlyTheCallersCreator(t *testing.T) {
	type rule struct{ src, tag, val, by string }
	all := []rule{
		{"lark", "chat", "chat-a", "ext-a"},
		{"lark", "chat", "chat-b", "ext-b"},
		{"lark", "chat", "chat-o", ""},
		{"lark", "chat", "chat-hidden", "ext-a"},
	}
	keyOf := func(r *rule) (string, string, string) { return r.src, r.tag, r.val }
	creator := func(r *rule) *string { return &r.by }
	cfg := &assistantwire.InboxVisibilityConfig{Sources: []string{"lark"}, Chats: []string{"chat-hidden"}}
	filter := func(caller string) []rule {
		return FilterVisibleRules(slices.Clone(all), caller, nil, keyOf, creator, cfg, nil)
	}
	if got := filter(""); !slices.Equal(got, all) {
		t.Fatalf("owner rules = %v, want every rule as kept", got)
	}
	want := []rule{{"lark", "chat", "chat-a", "ext-a"}, {"lark", "chat", "chat-b", ""}, {"lark", "chat", "chat-o", ""}}
	if got := filter("ext-a"); !slices.Equal(got, want) {
		t.Fatalf("ext-a rules = %v, want %v", got, want)
	}
	if all[1].by != "ext-b" {
		t.Fatalf("filtering changed the caller's input: %v", all)
	}
	ctx := WithExtensionRuleContext(context.Background(), cfg, nil, "ext-a")
	if ShownCreator(ctx, "ext-b") != "" || ShownCreator(ctx, "ext-a") != "ext-a" || ShownCreator(context.Background(), "ext-b") != "ext-b" {
		t.Fatal("ShownCreator must name only the calling extension to an extension, and anyone to the owner")
	}
}
