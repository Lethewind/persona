package larksync

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/larksyncwire"
)

func TestLarkSyncRoutesNeedFullAccess(t *testing.T) {
	w := newServiceWorld(t)
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-secret-token", "ref-secret-token", time.Hour)
	writes := []struct{ method, path, body string }{
		{"PUT", "/api/v1/bots/feishu/sync", `{"schedule_hour":4}`},
		{"POST", "/api/v1/bots/feishu/sync/bots", `{"label":"x"}`},
		{"POST", "/api/v1/bots/feishu/sync/bots/b1/register", `{}`},
		{"POST", "/api/v1/bots/feishu/sync/bots/primary/scopes", `{}`},
		{"DELETE", "/api/v1/bots/feishu/sync/bots/b1", ""},
		{"POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"` + testRedirect + `"}`},
		{"POST", "/api/v1/bots/feishu/sync/bots/primary/authorize/poll", ""},
		{"POST", "/api/v1/bots/feishu/sync/oauth", `{"state":"s","code":"c"}`},
		{"PUT", "/api/v1/bots/feishu/sync/bindings/" + key, `{"enabled":false}`},
		{"DELETE", "/api/v1/bots/feishu/sync/bindings/" + key, ""},
		{"POST", "/api/v1/bots/feishu/sync/bindings/" + key + "/run", ""},
	}
	for _, who := range []testPrincipal{{ID: "watch", Role: testRoleAnswer}, {ID: "ext", Role: testRoleFull, Extension: "someext"}} {
		if code, view := w.doWith(t, who, "GET", "/api/v1/bots/feishu/sync", ""); code != 200 || view["available"] != true {
			t.Fatalf("%+v reads: %d %v", who, code, view)
		}
		for _, r := range writes {
			if code, _ := w.doWith(t, who, r.method, r.path, r.body); code != http.StatusForbidden {
				t.Errorf("%+v %s %s: %d, want 403", who, r.method, r.path, code)
			}
		}
	}
	if b := w.binding(t, key); !b.Enabled || len(w.reg.begins) != 0 || len(w.ua.configured) != 0 {
		t.Fatalf("a refused request changed something: %+v", b)
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	noSecretIn(t, "the view", marshalJSON(t, view), "acc-secret-token", "ref-secret-token", "primary-secret", "_enc")
}

func TestLarkSyncRoutesChangeTheBindings(t *testing.T) {
	w := newServiceWorld(t)
	key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc", "ref", time.Hour)
	if code, _ := w.do(t, "PUT", "/api/v1/bots/feishu/sync", `{"schedule_hour":24}`); code != 400 {
		t.Fatalf("hour 24: %d", code)
	}
	_ = w.svc.runSync(context.Background(), key)
	code, view := w.do(t, "PUT", "/api/v1/bots/feishu/sync", `{"schedule_hour":5}`)
	if code != 200 || view["schedule_hour"] != float64(5) {
		t.Fatalf("schedule: %d %v", code, view)
	}
	if b := w.binding(t, key); b.NextRunAt.Hour() != 5 || !b.NextRunAt.After(w.now()) {
		t.Fatalf("next run: %v", b.NextRunAt)
	}
	if code, _ := w.do(t, "PUT", "/api/v1/bots/feishu/sync/bindings/"+key, `{"tier":"everything"}`); code != 400 {
		t.Fatalf("bad tier: %d", code)
	}
	if code, _ := w.do(t, "PUT", "/api/v1/bots/feishu/sync/bindings/nobody~0", `{"enabled":false}`); code != 404 {
		t.Fatalf("unknown binding: %d", code)
	}
	code, view = w.do(t, "PUT", "/api/v1/bots/feishu/sync/bindings/"+key, `{"enabled":false,"label":" Work ","tier":"full_with_im"}`)
	b := view["bindings"].([]any)[0].(map[string]any)
	if code != 200 || b["enabled"] != false || b["label"] != "Work" || b["tier"] != larksyncwire.TierFull {
		t.Fatalf("change: %d %v", code, view)
	}
	if isDue(w.binding(t, key), w.now().Add(72*time.Hour)) {
		t.Fatal("a switched-off binding is due")
	}

	ran := make(chan struct{})
	w.script(larksyncwire.PrimaryBot, acc, func(ctx context.Context, _ larksyncwire.Binding, token func(context.Context) (string, error), _ map[string]string, _ larksyncwire.Index) (larksyncwire.Result, error) {
		defer close(ran)
		if _, err := token(ctx); err != nil {
			return larksyncwire.Result{}, err
		}
		return larksyncwire.Result{Cursors: map[string]string{"drive": "9"}}, nil
	})
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bindings/"+key+"/run", ""); code != 200 {
		t.Fatalf("run: %d", code)
	}
	select {
	case <-ran:
	case <-time.After(10 * time.Second):
		t.Fatal("sync now did not run")
	}
	for deadline := time.Now().Add(10 * time.Second); w.svc.runtime(key).running.Load(); runtime.Gosched() {
		if time.Now().After(deadline) {
			t.Fatal("the background run did not finish")
		}
	}
	if w.store.cursorsOf(key)["drive"] != "9" {
		t.Fatalf("cursors: %v", w.store.cursorsOf(key))
	}

	code, view = w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bindings/"+key, "")
	if code != 200 || len(view["bindings"].([]any)) != 0 || len(w.store.cursorsOf(key)) != 0 {
		t.Fatalf("remove: %d %v %v", code, view, w.store.cursorsOf(key))
	}
	if raw := w.store.raw(bindingsKey); strings.Contains(raw, "refresh_token_enc") {
		t.Fatalf("the tokens stayed: %s", raw)
	}
	if code, _ := w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bindings/"+key, ""); code != 404 {
		t.Fatalf("removed twice: %d", code)
	}
}

func TestLarkSyncUnavailableWithoutItsStore(t *testing.T) {
	w := newServiceWorld(t)
	w.host.syncStore = nil
	code, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if code != 200 || view["available"] != false {
		t.Fatalf("view: %d %v", code, view)
	}
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots", `{"label":"x"}`); code != http.StatusServiceUnavailable {
		t.Fatalf("add bot: %d", code)
	}
	w.svc.Loop(context.Background()) // returns at once: nothing to schedule
}

func stringSliceField(t *testing.T, m map[string]any, key string) ([]string, bool) {
	t.Helper()
	raw, ok := m[key]
	if !ok {
		return nil, false
	}
	arr, ok := raw.([]any)
	if !ok {
		t.Fatalf("%s is %T, want []any", key, raw)
	}
	out := make([]string, len(arr))
	for i, x := range arr {
		out[i], _ = x.(string)
	}
	return out, true
}

func TestLarkSyncViewReportsExactMissingScopes(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	keyOK, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_ok", "acc-ok", "ref-ok", time.Hour)

	// Fully granted docs_standard binding omits missing_scopes on both binding and bot.
	code, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if code != 200 {
		t.Fatalf("view: %d %v", code, view)
	}
	if _, has := view["bindings"].([]any)[0].(map[string]any)["missing_scopes"]; has {
		t.Fatalf("fully granted binding should omit missing_scopes: %v", view["bindings"])
	}
	if _, has := view["bots"].([]any)[0].(map[string]any)["missing_scopes"]; has {
		t.Fatalf("bot with fully granted binding should omit missing_scopes: %v", view["bots"])
	}

	// Remove two docs_standard scopes from granted_scopes: view computes exact missing_scopes (no IM scopes).
	partialDocs := slices.DeleteFunc(larksyncwire.ScopesFor(larksyncwire.TierDocs), func(s string) bool {
		return s == "search:docs:read" || s == "minutes:minutes.search:read"
	})
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.prefs.PrimaryApproval = larksyncwire.ApprovalDegraded
		b := st.binding(keyOK)
		b.Tier = larksyncwire.TierDocs
		b.GrantedScopes = partialDocs
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	code, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if code != 200 {
		t.Fatalf("view partial: %d %v", code, view)
	}
	wantDocsMissing := []string{"search:docs:read", "minutes:minutes.search:read"}
	bView := view["bindings"].([]any)[0].(map[string]any)
	if got, ok := stringSliceField(t, bView, "missing_scopes"); !ok || !slices.Equal(got, wantDocsMissing) {
		t.Fatalf("binding missing_scopes = %v (present=%v), want %v", got, ok, wantDocsMissing)
	}
	botView := view["bots"].([]any)[0].(map[string]any)
	if got, ok := stringSliceField(t, botView, "missing_scopes"); !ok || !slices.Equal(got, wantDocsMissing) {
		t.Fatalf("bot missing_scopes = %v (present=%v), want %v", got, ok, wantDocsMissing)
	}

	// Legacy healthy binding without recorded GrantedScopes avoids false positives; HealthScopeMissing extracts
	// required scopes mentioned in LastError.
	w.addSyncBot(t, "bsync", "cli_sync", larksyncwire.TierDocs)
	keyLegacy, _ := w.adopt(t, "bsync", "ou_legacy", "acc-leg", "ref-leg", time.Hour)
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(keyLegacy)
		b.GrantedScopes = nil
		b.Health = larksyncwire.HealthOK
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	var legacyView, syncBotView map[string]any
	for _, raw := range view["bindings"].([]any) {
		if m := raw.(map[string]any); m["key"] == keyLegacy {
			legacyView = m
		}
	}
	for _, raw := range view["bots"].([]any) {
		if m := raw.(map[string]any); m["bot_id"] == "bsync" {
			syncBotView = m
		}
	}
	if _, has := legacyView["missing_scopes"]; has {
		t.Fatalf("healthy legacy binding without granted_scopes should omit missing_scopes: %v", legacyView)
	}
	if _, has := syncBotView["missing_scopes"]; has {
		t.Fatalf("bot with only healthy legacy binding should omit missing_scopes: %v", syncBotView)
	}

	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(keyLegacy)
		b.Health = larksyncwire.HealthScopeMissing
		b.LastError = "wiki scope Access denied. One of the following scopes is required: [wiki:node:retrieve]"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	for _, raw := range view["bindings"].([]any) {
		if m := raw.(map[string]any); m["key"] == keyLegacy {
			legacyView = m
		}
	}
	for _, raw := range view["bots"].([]any) {
		if m := raw.(map[string]any); m["bot_id"] == "bsync" {
			syncBotView = m
		}
	}
	if got, ok := stringSliceField(t, legacyView, "missing_scopes"); !ok || !slices.Equal(got, []string{"wiki:node:retrieve"}) {
		t.Fatalf("scope_missing legacy binding missing_scopes = %v (present=%v), want [wiki:node:retrieve]", got, ok)
	}
	if got, ok := stringSliceField(t, syncBotView, "missing_scopes"); !ok || !slices.Equal(got, []string{"wiki:node:retrieve"}) {
		t.Fatalf("bot union missing_scopes = %v (present=%v), want [wiki:node:retrieve]", got, ok)
	}
	noSecretIn(t, "view with missing_scopes", marshalJSON(t, view), "acc-ok", "ref-ok", "acc-leg", "ref-leg", "primary-secret", "cli_sync-secret", "_enc")
}

// A run that only had to pass one kind of document over for a missing scope (a sheet gap) keeps the binding healthy
// with its real counts and no raw error; the view lists the refused scope among the missing ones, authorizing again
// asks for it by name, and a run without the gap clears it. A gap naming no scope of the tier stays an error.
func TestLarkSyncSheetScopeGapKeepsHealthAndCounts(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "example-access", "example-refresh", 24*time.Hour)
	// A legacy grant: drive:drive:readonly stands in for the sheets scope, yet the tenant refused the sheet.
	granted := slices.DeleteFunc(larksyncwire.ScopesFor(larksyncwire.TierDocs), func(sc string) bool { return sc == "sheets:spreadsheet:read" })
	granted = append(granted, "drive:drive:readonly")
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(key)
		b.Tier, b.GrantedScopes = larksyncwire.TierDocs, granted
		b.Health, b.LastError = larksyncwire.HealthScopeMissing, "drive scope lark list sheets: "+sheetsScopeRefused
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	gap := larksyncwire.ResourceError{Resource: scopeGapResource + "sheet", Kind: larksyncwire.ErrKindScope,
		Detail: "unreadable: list sheets (" + sheetsScopeRefused + ", code 99991679)"}
	result := larksyncwire.Result{
		Docs:    []larksyncwire.Doc{{Key: larksyncwire.KeyDoc + "dox000000000004xxxxxxxxxxxx", Kind: "docs", ObjToken: "dox000000000004xxxxxxxxxxxx", ObjType: "docx", Title: "Plan", Revision: 1, Body: "# Plan", BodyHash: "h1"}},
		Cursors: map[string]string{"drive": "100"},
		Errors:  []larksyncwire.ResourceError{gap},
	}
	w.script(larksyncwire.PrimaryBot, acc, func(context.Context, larksyncwire.Binding, func(context.Context) (string, error), map[string]string, larksyncwire.Index) (larksyncwire.Result, error) {
		return result, nil
	})

	if err := w.svc.runMode(ctx, key, larksyncwire.ModeFull); err != nil {
		t.Fatal(err)
	}
	b := w.binding(t, key)
	if b.Health != larksyncwire.HealthOK || b.LastError != "" || b.Failures != 0 || b.LastDocs != 1 {
		t.Fatalf("health %q error %q failures %d docs %d, want ok, none, 0, 1", b.Health, b.LastError, b.Failures, b.LastDocs)
	}
	if !slices.Equal(b.SkippedScopes, []string{"sheets:spreadsheet:read"}) {
		t.Fatalf("skipped scopes = %v", b.SkippedScopes)
	}
	if w.store.cursorsOf(key)["drive"] != "100" {
		t.Fatalf("cursors = %v, want the Drive cursor kept", w.store.cursorsOf(key))
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	bView := view["bindings"].([]any)[0].(map[string]any)
	if bView["health"] != larksyncwire.HealthOK || bView["error"] != nil || bView["last_docs"] != float64(1) {
		t.Fatalf("binding view = %v", bView)
	}
	if got, ok := stringSliceField(t, bView, "missing_scopes"); !ok || !slices.Equal(got, []string{"sheets:spreadsheet:read"}) {
		t.Fatalf("binding missing_scopes = %v (present=%v)", got, ok)
	}

	w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
	if _, err := w.svc.change(ctx, func(st *syncState) error { st.prefs.PrimaryRedirect = testRedirect; return nil }); err != nil {
		t.Fatal(err)
	}
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"docs_standard"}`)
	if code != 200 || out["mode"] != modeBrowser {
		t.Fatalf("authorize: status=%d out=%v", code, out)
	}
	if len(w.ua.configured) != 1 || len(w.ua.authorized) != 1 || !slices.Contains(w.ua.authorized[0].Scopes, "sheets:spreadsheet:read") {
		t.Fatalf("authorizing again configured %v and asked for %v, want the skipped sheets scope by name", w.ua.configured, w.ua.authorized)
	}

	// A refusal that names no scope of the tier is not dropped: it stays the binding's missing-scope error.
	result.Errors = []larksyncwire.ResourceError{{Resource: scopeGapResource + "sheet", Kind: larksyncwire.ErrKindScope, Detail: "missing sheets scope"}}
	if err := w.svc.runMode(ctx, key, larksyncwire.ModeFull); err != nil {
		t.Fatal(err)
	}
	if b := w.binding(t, key); b.Health != larksyncwire.HealthScopeMissing || b.LastError == "" || len(b.SkippedScopes) != 0 {
		t.Fatalf("unnamed gap: health %q error %q skipped %v", b.Health, b.LastError, b.SkippedScopes)
	}

	// A run without the gap clears it.
	result.Errors = nil
	if err := w.svc.runMode(ctx, key, larksyncwire.ModeFull); err != nil {
		t.Fatal(err)
	}
	if b := w.binding(t, key); b.Health != larksyncwire.HealthOK || len(b.SkippedScopes) != 0 {
		t.Fatalf("after a clean run: health %q skipped %v", b.Health, b.SkippedScopes)
	}
}

// A binding granted the new sheets scope name (sheets:spreadsheet:read, with sheets:spreadsheet.meta:read) and not the
// legacy sheets:spreadsheet:readonly, which tenants on fine-grained scopes no longer offer, misses nothing: neither the
// binding nor its bot lists a missing scope, and a bot left degraded by an earlier authorization reads as ready.
func TestLarkSyncNewSheetsScopeNameSatisfiesTheSheetsReaders(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "example-access", "example-refresh", 24*time.Hour)
	granted := append(slices.DeleteFunc(larksyncwire.ScopesFor(larksyncwire.TierFull), func(sc string) bool {
		return strings.HasPrefix(sc, "sheets:")
	}), "sheets:spreadsheet:read", "sheets:spreadsheet.meta:read")
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.prefs.PrimaryTier, st.prefs.PrimaryApproval = larksyncwire.TierFull, larksyncwire.ApprovalDegraded
		b := st.binding(key)
		b.Tier, b.GrantedScopes, b.Health = larksyncwire.TierFull, granted, larksyncwire.HealthOK
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	bView := view["bindings"].([]any)[0].(map[string]any)
	if _, has := bView["missing_scopes"]; has || bView["health"] != larksyncwire.HealthOK {
		t.Fatalf("binding view = %v, want healthy without missing scopes", bView)
	}
	bot := view["bots"].([]any)[0].(map[string]any)
	if _, has := bot["missing_scopes"]; has || bot["approval"] != larksyncwire.ApprovalReady {
		t.Fatalf("bot view = %v, want ready without missing scopes", bot)
	}
}

// A restricted group (it forbids copying and forwarding messages) that the run passed over as unreadable leaves the
// binding healthy, with its real counts and no error, and the view lists the chat by name. An IM run that does not
// reach the chat keeps it listed; a run that reads it again (the restricted mode was turned off) drops it.
func TestLarkSyncRestrictedChatKeepsHealthAndIsListed(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "example-access", "example-refresh", 24*time.Hour)
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.prefs.PrimaryTier = larksyncwire.TierFull
		b := st.binding(key)
		b.Tier, b.GrantedScopes = larksyncwire.TierFull, larksyncwire.ScopesFor(larksyncwire.TierFull)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	restricted := larksyncwire.ResourceError{Resource: "im:oc_restricted", Kind: larksyncwire.ErrKindUnreadable, Name: "Restricted group",
		Detail: "lark list messages: unreadable The chat type is not supported, ext=Chat open Restricted Mode, don't allow copying or forwarding messages"}
	result := larksyncwire.Result{
		Messages: []larksyncwire.Message{{ID: "om_g1", ChatID: "oc_good", Text: "fine", At: w.now()}},
		Docs:     []larksyncwire.Doc{{Key: larksyncwire.KeyDoc + "dox000000000004xxxxxxxxxxxx", Kind: "docs", ObjToken: "dox000000000004xxxxxxxxxxxx", ObjType: "docx", Title: "Plan", Revision: 1, Body: "# Plan", BodyHash: "h1"}},
		Cursors:  map[string]string{"im:oc_good": "100", "drive": "100"},
		Errors:   []larksyncwire.ResourceError{restricted},
	}
	w.script(larksyncwire.PrimaryBot, acc, func(context.Context, larksyncwire.Binding, func(context.Context) (string, error), map[string]string, larksyncwire.Index) (larksyncwire.Result, error) {
		return result, nil
	})

	if err := w.svc.runMode(ctx, key, larksyncwire.ModeFull); err != nil {
		t.Fatal(err)
	}
	b := w.binding(t, key)
	if b.Health != larksyncwire.HealthOK || b.LastError != "" || b.Failures != 0 || b.LastMessages != 1 || b.LastDocs != 1 {
		t.Fatalf("health %q error %q failures %d messages %d docs %d, want ok, none, 0, 1, 1",
			b.Health, b.LastError, b.Failures, b.LastMessages, b.LastDocs)
	}
	want := []unreadableChat{{ChatID: "oc_restricted", Name: "Restricted group"}}
	if !slices.Equal(b.UnreadableChats, want) {
		t.Fatalf("unreadable chats = %+v, want %+v", b.UnreadableChats, want)
	}
	if got := w.store.cursorsOf(key); got["drive"] != "100" || got["im:oc_restricted"] != "" {
		t.Fatalf("cursors = %v, want Drive's kept and none for the restricted chat", got)
	}
	if !slices.ContainsFunc(w.host.logged(), func(l string) bool { return strings.Contains(l, "im:oc_restricted skipped (unreadable)") }) {
		t.Errorf("log = %v, want the skipped chat", w.host.logged())
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	bView := view["bindings"].([]any)[0].(map[string]any)
	if bView["health"] != larksyncwire.HealthOK || bView["error"] != nil || bView["last_messages"] != float64(1) || bView["last_docs"] != float64(1) {
		t.Fatalf("binding view = %v", bView)
	}
	chats, _ := bView["unreadable_chats"].([]any)
	if len(chats) != 1 || chats[0].(map[string]any)["chat_id"] != "oc_restricted" || chats[0].(map[string]any)["name"] != "Restricted group" {
		t.Fatalf("view unreadable_chats = %v", bView["unreadable_chats"])
	}

	// An IM run that does not reach the chat keeps it listed.
	result = larksyncwire.Result{Cursors: map[string]string{"im:oc_good": "200"}}
	if err := w.svc.runMode(ctx, key, larksyncwire.ModeIM); err != nil {
		t.Fatal(err)
	}
	if b := w.binding(t, key); !slices.Equal(b.UnreadableChats, want) || b.Health != larksyncwire.HealthOK {
		t.Fatalf("after an IM run: unreadable chats %+v health %q", b.UnreadableChats, b.Health)
	}

	// A run that reads the chat drops it.
	result = larksyncwire.Result{Cursors: map[string]string{"im:oc_restricted": "300"}}
	if err := w.svc.runMode(ctx, key, larksyncwire.ModeFull); err != nil {
		t.Fatal(err)
	}
	if b := w.binding(t, key); len(b.UnreadableChats) != 0 {
		t.Fatalf("after the chat was read: unreadable chats %+v", b.UnreadableChats)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if _, has := view["bindings"].([]any)[0].(map[string]any)["unreadable_chats"]; has {
		t.Fatalf("view still lists unreadable chats: %v", view["bindings"])
	}
}

func TestLarkSyncAddScopesCurrentTierDocsStandardAndValidation(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_docs", "acc-1", "ref-1", time.Hour)
	partialDocs := slices.DeleteFunc(larksyncwire.ScopesFor(larksyncwire.TierDocs), func(s string) bool {
		return s == "search:docs:read"
	})
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.prefs.PrimaryTier = larksyncwire.TierDocs
		st.prefs.PrimaryApproval = larksyncwire.ApprovalDegraded
		st.prefs.PrimaryRedirect = testRedirect
		b := st.binding(key)
		b.Tier = larksyncwire.TierDocs
		b.GrantedScopes = partialDocs
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Reject explicitly invalid tier with 400.
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/scopes", `{"tier":"invalid"}`); code != http.StatusBadRequest {
		t.Fatalf("invalid tier: %d, want 400", code)
	}

	// Request docs_standard scope repair for existing app: must NOT request full_with_im scopes.
	code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/scopes", `{"tier":"docs_standard"}`)
	if code != 200 || p["step"] != stepRegister || p["kind"] != "qr" || p["link"] == "" {
		t.Fatalf("docs_standard scopes begin: %d %v", code, p)
	}
	opts := w.reg.lastBegin(t)
	if opts.AppID != "cli_primary" || !slices.Equal(opts.UserScopes, larksyncwire.ScopesFor(larksyncwire.TierDocs)) {
		t.Fatalf("docs_standard scopes opts = %+v, want AppID=cli_primary with ScopesDocs only", opts)
	}
	if slices.Contains(opts.UserScopes, "im:message.group_msg:get_as_user") {
		t.Fatalf("docs_standard scope repair unexpectedly included chat scope: %v", opts.UserScopes)
	}

	w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterDone, AppID: "cli_primary"}}
	if code, p = w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/register", `{"step":"register"}`); code != 200 || p["done"] != true {
		t.Fatalf("docs_standard scopes poll: %d %v", code, p)
	}

	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	primaryBot := view["bots"].([]any)[0].(map[string]any)
	if primaryBot["tier"] != larksyncwire.TierDocs || primaryBot["approval"] != larksyncwire.ApprovalReady {
		t.Fatalf("after docs_standard scopes repair: primary = %v", primaryBot)
	}

	// Re-authorizing with docs_standard clears missing_scopes once all docs scopes are granted.
	w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"docs_standard"}`)
	if code != 200 || out["mode"] != modeBrowser {
		t.Fatalf("authorize after docs repair: %d %v", code, out)
	}
	req := w.ua.authorized[len(w.ua.authorized)-1]
	if !slices.Equal(req.Scopes, larksyncwire.ScopesFor(larksyncwire.TierDocs)) {
		t.Fatalf("reauth scopes = %v, want TierDocs", req.Scopes)
	}
	w.ua.exchange["c-docs"] = larksyncwire.Token{
		AccessToken: "acc-docs-2", RefreshToken: "ref-docs-2", ExpiresAt: w.now().Add(2 * time.Hour),
		OpenID: "ou_docs", TenantKey: "t1", Name: "Account ou_docs", Scopes: larksyncwire.ScopesFor(larksyncwire.TierDocs),
	}
	code, view = w.do(t, "POST", "/api/v1/bots/feishu/sync/oauth", `{"state":"`+req.State+`","code":"c-docs"}`)
	if code != 200 {
		t.Fatalf("oauth callback: %d %v", code, view)
	}
	if _, has := view["bindings"].([]any)[0].(map[string]any)["missing_scopes"]; has {
		t.Fatalf("binding missing_scopes should clear after reauth: %v", view["bindings"])
	}
	if _, has := view["bots"].([]any)[0].(map[string]any)["missing_scopes"]; has {
		t.Fatalf("bot missing_scopes should clear after reauth: %v", view["bots"])
	}

	// Omitted tier defaults to bot's current tier (full_with_im), and repairing docs_standard on a full_with_im bot
	// never downgrades the bot's stored tier.
	w.addSyncBot(t, "bfull", "cli_full", larksyncwire.TierFull)
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bfull/scopes", `{}`); code != 200 {
		t.Fatalf("omitted tier on full bot: %d", code)
	}
	if opts := w.reg.lastBegin(t); opts.AppID != "cli_full" || !slices.Equal(opts.UserScopes, larksyncwire.ScopesFor(larksyncwire.TierFull)) {
		t.Fatalf("omitted tier opts = %+v, want TierFull", opts)
	}
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bfull/scopes", `{"tier":"docs_standard"}`); code != 200 {
		t.Fatalf("docs_standard repair on full bot: %d", code)
	}
	if opts := w.reg.lastBegin(t); opts.AppID != "cli_full" || !slices.Equal(opts.UserScopes, larksyncwire.ScopesFor(larksyncwire.TierDocs)) {
		t.Fatalf("docs_standard on full bot opts = %+v, want ScopesDocs", opts)
	}
	w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterDone, AppID: "cli_full"}}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bfull/register", `{"step":"register"}`); code != 200 || p["done"] != true {
		t.Fatalf("poll docs_standard on full bot: %d %v", code, p)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	for _, raw := range view["bots"].([]any) {
		if m := raw.(map[string]any); m["bot_id"] == "bfull" && m["tier"] != larksyncwire.TierFull {
			t.Fatalf("full bot tier was downgraded after docs_standard repair: %v", m)
		}
	}
}

func TestLarkSyncViewAndAuthLegacyCoarseAndFineGrainedScopes(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_compat", "acc-c", "ref-c", time.Hour)

	legacyCoarseDocs := []string{
		"offline_access",
		"search:message",
		"drive:drive:readonly",
		"drive:drive.metadata:readonly",
		"docx:document:readonly",
		"docs:document.content:read",
		"bitable:app:readonly",
		"wiki:wiki:readonly",
		"minutes:minutes:readonly",
		"minutes:minutes.transcript:export",
		"search:docs:read",
		"minutes:minutes.search:read",
	}
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.prefs.PrimaryTier = larksyncwire.TierDocs
		st.prefs.PrimaryRedirect = testRedirect
		b := st.binding(key)
		b.Tier = larksyncwire.TierDocs
		b.Health = larksyncwire.HealthOK
		b.GrantedScopes = legacyCoarseDocs
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Legacy coarse-grained token reports no missing scopes and does not trigger unnecessary reconfigure on authorize;
	// OAuth authorize preserves already-granted legacy coarse scopes to avoid 20027 on legacy apps.
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if _, has := view["bindings"].([]any)[0].(map[string]any)["missing_scopes"]; has {
		t.Fatalf("legacy coarse docs binding unexpectedly reported missing_scopes: %v", view["bindings"])
	}
	if _, has := view["bots"].([]any)[0].(map[string]any)["missing_scopes"]; has {
		t.Fatalf("legacy coarse docs bot unexpectedly reported missing_scopes: %v", view["bots"])
	}
	w.ua.configured = nil
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"docs_standard"}`)
	if code != 200 || out["mode"] != modeBrowser {
		t.Fatalf("legacy reauth: %d %v", code, out)
	}
	if len(w.ua.configured) != 0 {
		t.Fatalf("legacy coarse binding triggered unexpected reconfigure (%v)", w.ua.configured)
	}
	req := w.ua.authorized[len(w.ua.authorized)-1]
	if !slices.Equal(req.Scopes, legacyCoarseDocs) {
		t.Fatalf("legacy reauth scopes = %v, want preserved legacy %v", req.Scopes, legacyCoarseDocs)
	}

	// 2. Enterprise fine-grained read-only token (without any replaceable legacy coarse scopes) also reports no missing scopes.
	fineDocs := []string{
		"offline_access",
		"search:message",
		"space:document:retrieve",
		"drive:file:readonly",
		"drive:drive.metadata:readonly",
		"docx:document:readonly",
		"docs:document.content:read",
		"sheets:spreadsheet:read",
		"base:table:read",
		"base:record:retrieve",
		"wiki:node:read",
		"wiki:node:retrieve",
		"wiki:space:retrieve",
		"minutes:minutes.basic:read",
		"minutes:minute:download",
		"search:docs:read",
		"minutes:minutes.search:read",
	}
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(key)
		b.GrantedScopes = fineDocs
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if _, has := view["bindings"].([]any)[0].(map[string]any)["missing_scopes"]; has {
		t.Fatalf("fine-grained docs binding unexpectedly reported missing_scopes: %v", view["bindings"])
	}

	// 3. Partial fine-grained token reports only the exact missing preferred fine-grained scope(s), and add-scopes
	// requests preferred fine-grained scopes without requesting banned legacy coarse scopes.
	partialFine := slices.DeleteFunc(slices.Clone(fineDocs), func(s string) bool {
		return s == "base:record:retrieve" || s == "wiki:node:read"
	})
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(key)
		b.GrantedScopes = partialFine
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	wantPartial := []string{"base:record:retrieve", "wiki:node:read"}
	if got, ok := stringSliceField(t, view["bindings"].([]any)[0].(map[string]any), "missing_scopes"); !ok || !slices.Equal(got, wantPartial) {
		t.Fatalf("partial fine-grained binding missing_scopes = %v (present=%v), want %v", got, ok, wantPartial)
	}
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/scopes", `{"tier":"docs_standard"}`); code != 200 {
		t.Fatalf("add scopes for partial fine-grained binding: %d", code)
	}
	opts := w.reg.lastBegin(t)
	for _, banned := range []string{"drive:drive:readonly", "bitable:app:readonly", "wiki:wiki:readonly", "minutes:minutes:readonly", "sheets:spreadsheet:readonly"} {
		if slices.Contains(opts.UserScopes, banned) {
			t.Fatalf("add-scopes requested replaceable legacy coarse scope %s: %v", banned, opts.UserScopes)
		}
	}

	// 4. HealthScopeMissing with legacy coarse error maps cleanly without blaming unrelated readers.
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(key)
		b.GrantedScopes = nil
		b.Health = larksyncwire.HealthScopeMissing
		b.LastError = "lark sheet values: scope Access denied. One of the following scopes is required: [drive:drive, drive:drive:readonly, sheets:spreadsheet, sheets:spreadsheet:readonly]"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if got, ok := stringSliceField(t, view["bindings"].([]any)[0].(map[string]any), "missing_scopes"); !ok || !slices.Equal(got, []string{"sheets:spreadsheet:read"}) {
		t.Fatalf("sheets 99991672 error missing_scopes = %v (present=%v), want [sheets:spreadsheet:read]", got, ok)
	}
}

func TestDeleteBindingDuringRunPreventsOverlapAndStaleCursorCommit(t *testing.T) {
	w := newServiceWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-1", "ref-1", 2*time.Hour)

	started1 := make(chan struct{})
	canceled1 := make(chan struct{})
	release1 := make(chan struct{})
	var closeRelease1 sync.Once
	unlock1 := func() { closeRelease1.Do(func() { close(release1) }) }
	t.Cleanup(unlock1)
	w.script(larksyncwire.PrimaryBot, acc, func(runCtx context.Context, _ larksyncwire.Binding, _ func(context.Context) (string, error), _ map[string]string, _ larksyncwire.Index) (larksyncwire.Result, error) {
		close(started1)
		go func() {
			<-runCtx.Done()
			close(canceled1)
		}()
		<-release1
		return larksyncwire.Result{
			Messages: []larksyncwire.Message{{ID: "om_stale", ChatID: "oc_stale", Text: "stale", At: w.now()}},
			Cursors:  map[string]string{"drive": "stale-from-run1"},
		}, nil
	})

	run1Err := make(chan error, 1)
	go func() {
		run1Err <- w.svc.runSync(ctx, key)
	}()
	select {
	case <-started1:
	case <-time.After(2 * time.Second):
		t.Fatal("first run did not start")
	}

	if code, _ := w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bindings/"+key, ""); code != http.StatusOK {
		t.Fatalf("delete binding: %d", code)
	}
	select {
	case <-canceled1:
	case <-time.After(200 * time.Millisecond):
		t.Errorf("deleting binding did not cancel in-flight run context")
	}

	// Re-authorize the same account/bot while run 1 has not finished unwinding.
	w.advance(time.Minute)
	key2, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-2", "ref-2", 2*time.Hour)
	if key2 != key {
		t.Fatalf("re-authorized key = %q, want %q", key2, key)
	}

	var run2SeenCursors map[string]string
	w.script(larksyncwire.PrimaryBot, acc, func(_ context.Context, _ larksyncwire.Binding, _ func(context.Context) (string, error), cursors map[string]string, _ larksyncwire.Index) (larksyncwire.Result, error) {
		run2SeenCursors = cursors
		return larksyncwire.Result{Cursors: map[string]string{"drive": "fresh-run2"}}, nil
	})

	// While run 1 is still active, a second run for the same key must not overlap it.
	if err := w.svc.runSync(ctx, key); !errors.Is(err, errRunning) {
		t.Errorf("concurrent run while deleted run is still active: err = %v, want errRunning", err)
	}

	unlock1()
	select {
	case err := <-run1Err:
		if !errors.Is(err, errNoBinding) {
			t.Errorf("revoked run err = %v, want errNoBinding", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("revoked run did not finish")
	}

	if got := w.store.cursorsOf(key); len(got) != 0 {
		t.Fatalf("revoked run corrupted re-authorized binding cursors: %v", got)
	}
	if len(w.kicks()) != 0 {
		t.Fatalf("revoked run triggered KB kicks: %v", w.kicks())
	}

	if err := w.svc.runSync(ctx, key); err != nil {
		t.Fatalf("fresh run after revoked run exited: %v", err)
	}
	if len(run2SeenCursors) != 0 {
		t.Fatalf("fresh run saw stale cursors: %v", run2SeenCursors)
	}
	if got := w.store.cursorsOf(key); got["drive"] != "fresh-run2" {
		t.Fatalf("fresh run cursors = %v, want drive=fresh-run2", got)
	}
}

func TestDeleteAndReauthDuringTokenRefreshDoesNotClobberNewTokens(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_refresh", "acc-old", "ref-old", 5*time.Minute)

	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})
	w.ua.refresh = func(_ larksyncwire.App, _ string) (larksyncwire.Token, error) {
		close(refreshStarted)
		<-releaseRefresh
		return larksyncwire.Token{
			AccessToken:  "acc-stale-rotated",
			RefreshToken: "ref-stale-rotated",
			ExpiresAt:    w.now().Add(2 * time.Hour),
		}, nil
	}

	refreshErr := make(chan error, 1)
	go func() {
		_, err := w.svc.accessToken(ctx, key, "")
		refreshErr <- err
	}()
	select {
	case <-refreshStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("token refresh did not start")
	}

	if code, _ := w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bindings/"+key, ""); code != http.StatusOK {
		t.Fatalf("delete binding: %d", code)
	}

	adoptDone := make(chan struct{})
	go func() {
		defer close(adoptDone)
		w.adopt(t, larksyncwire.PrimaryBot, "ou_refresh", "acc-new", "ref-new", 2*time.Hour)
	}()

	wait := time.NewTimer(50 * time.Millisecond)
	defer wait.Stop()
	select {
	case <-adoptDone:
		close(releaseRefresh)
		<-refreshErr
		b := w.binding(t, key)
		gotAccess, _ := w.svc.open(b.AccessTokenEnc)
		t.Fatalf("adopt bypassed in-flight refresh lock (stored access token = %q, want acc-new)", gotAccess)
	case <-wait.C:
	}

	close(releaseRefresh)
	select {
	case err := <-refreshErr:
		if !errors.Is(err, errNoBinding) {
			t.Fatalf("deleted binding refresh err = %v, want errNoBinding", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stale refresh did not finish")
	}
	select {
	case <-adoptDone:
	case <-time.After(2 * time.Second):
		t.Fatal("adopt did not finish after stale refresh released lock")
	}

	b := w.binding(t, key)
	gotAccess, err := w.svc.open(b.AccessTokenEnc)
	if err != nil {
		t.Fatal(err)
	}
	gotRefresh, err := w.svc.open(b.RefreshTokenEnc)
	if err != nil {
		t.Fatal(err)
	}
	if gotAccess != "acc-new" || gotRefresh != "ref-new" {
		t.Fatalf("tokens = (%q, %q), want (acc-new, ref-new)", gotAccess, gotRefresh)
	}
	tok, err := w.svc.accessToken(ctx, key, "")
	if err != nil || tok != "acc-new" {
		t.Fatalf("accessToken after reauth = (%q, %v), want (acc-new, nil)", tok, err)
	}
}

func TestDeleteSyncBotDuringRunRevokesBindingAndDropsCursors(t *testing.T) {
	w := newServiceWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.addSyncBot(t, "bsync", "cli_sync", larksyncwire.TierDocs)
	key, acc := w.adopt(t, "bsync", "ou_b", "acc-b", "ref-b", 2*time.Hour)

	started := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	var closeRelease sync.Once
	unlock := func() { closeRelease.Do(func() { close(release) }) }
	t.Cleanup(unlock)
	w.script("bsync", acc, func(runCtx context.Context, _ larksyncwire.Binding, _ func(context.Context) (string, error), _ map[string]string, _ larksyncwire.Index) (larksyncwire.Result, error) {
		close(started)
		go func() {
			<-runCtx.Done()
			close(canceled)
		}()
		<-release
		return larksyncwire.Result{Cursors: map[string]string{"drive": "bot-stale"}}, nil
	})

	runErr := make(chan error, 1)
	go func() {
		runErr <- w.svc.runSync(ctx, key)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("bot run did not start")
	}

	if code, _ := w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bots/bsync", ""); code != http.StatusOK {
		t.Fatalf("delete sync bot: %d", code)
	}
	select {
	case <-canceled:
	case <-time.After(200 * time.Millisecond):
		t.Errorf("deleting sync bot did not cancel in-flight run")
	}

	unlock()
	select {
	case err := <-runErr:
		if !errors.Is(err, errNoBinding) {
			t.Fatalf("revoked bot run err = %v, want errNoBinding", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("revoked bot run did not finish")
	}
	if got := w.store.cursorsOf(key); len(got) != 0 {
		t.Fatalf("revoked bot run left cursors behind: %v", got)
	}
}
