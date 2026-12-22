package larksync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/modules/lark/larkauth"
)

const testRedirect = "https://hub.example/lark-oauth"

// A new sync-only bot is registered by QR with the user scopes of its tier; the device code and the app's secret are
// sealed in top-level fields; adding the scopes to an existing app (the chat bot's) names that app.
func TestLarkSyncBotRegistersWithUserScopes(t *testing.T) {
	w := newServiceWorld(t)
	w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterPending},
		{Status: botcard.RegisterDone, AppID: "cli_new", AppSecret: "new-app-secret", Brand: "lark"}}
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots", `{"label":"Work","tier":"full_with_im"}`)
	if code != 200 {
		t.Fatalf("add bot: %d %v", code, out)
	}
	id, _ := out["bot_id"].(string)
	p, _ := out["prompt"].(map[string]any)
	if id == "" || p["step"] != stepRegister || p["kind"] != "qr" || p["qr"] == nil {
		t.Fatalf("add bot: %v", out)
	}
	opts := w.reg.lastBegin(t)
	if !slices.Equal(opts.UserScopes, larksyncwire.ScopesFor(larksyncwire.TierFull)) || opts.AppID != "" {
		t.Fatalf("registration options: %+v", opts)
	}
	raw := w.store.raw(botsKey)
	noSecretIn(t, "the answer", marshalJSON(t, out), "dc_sync_secret")
	noSecretIn(t, "bots.feishu.sync.bots", raw, "dc_sync_secret")
	if !strings.Contains(raw, `"registration_device_enc":"`) {
		t.Fatalf("the device code is not sealed at the top level: %s", raw)
	}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/"+id+"/register", `{"step":"register"}`); code != 200 || p["done"] != nil {
		t.Fatalf("pending: %d %v", code, p)
	}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/"+id+"/register", `{"step":"register"}`); code != 200 || p["done"] != true {
		t.Fatalf("done: %d %v", code, p)
	}
	raw = w.store.raw(botsKey)
	noSecretIn(t, "bots.feishu.sync.bots", raw, "new-app-secret", "dc_sync_secret")
	if strings.Contains(raw, "registration_device_enc") {
		t.Fatalf("the finished registration kept its device code: %s", raw)
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	bots, _ := view["bots"].([]any)
	if len(bots) != 2 {
		t.Fatalf("bots: %v", view)
	}
	if b := bots[1].(map[string]any); b["bot_id"] != id || b["app_id"] != "cli_new" || b["has_secret"] != true || b["domain"] != "lark" ||
		b["role"] != larksyncwire.RoleSyncOnly || b["tier"] != larksyncwire.TierFull || b["label"] != "Work" || b["approval"] != larksyncwire.ApprovalReady {
		t.Fatalf("sync bot: %v", b)
	}
	noSecretIn(t, "the view", marshalJSON(t, view), "new-app-secret")

	// The chat bot's app gets the user scopes added: the registration names it.
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/scopes", `{"tier":"full_with_im"}`); code != 200 || p["step"] != stepRegister {
		t.Fatalf("scopes: %d %v", code, p)
	}
	if opts := w.reg.lastBegin(t); opts.AppID != "cli_primary" || !slices.Equal(opts.UserScopes, larksyncwire.ScopesFor(larksyncwire.TierFull)) {
		t.Fatalf("adding scopes: %+v", opts)
	}
	w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterDone, AppID: "cli_primary"}}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/register", ""); code != 200 || p["done"] != true {
		t.Fatalf("scopes done: %d %v", code, p)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if b := view["bots"].([]any)[0].(map[string]any); b["primary"] != true || b["tier"] != larksyncwire.TierFull || b["app_id"] != "cli_primary" {
		t.Fatalf("primary: %v", b)
	}
	if raw := w.store.raw("bots.feishu"); raw != "" {
		t.Fatalf("bots.feishu written: %s", raw)
	}

	// Removing a sync bot drops it with its bindings; the chat bot cannot be removed here.
	if code, _ := w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bots/primary", ""); code != 409 {
		t.Fatalf("removing the chat bot: %d", code)
	}
	key, _ := w.adopt(t, id, "ou_w", "acc-w", "ref-w", time.Hour)
	if code, view := w.do(t, "DELETE", "/api/v1/bots/feishu/sync/bots/"+id, ""); code != 200 || len(view["bots"].([]any)) != 1 || len(view["bindings"].([]any)) != 0 {
		t.Fatalf("remove: %d %v", code, view)
	}
	if st, _ := w.svc.load(context.Background()); st.binding(key) != nil {
		t.Fatal("the bot's binding stayed")
	}
}

// The browser authorization: the redirect URL and the scopes are configured on the app once (under review: approval
// awaiting), the PKCE verifier is sealed, and the return with state and code binds the account.
func TestLarkSyncBrowserAuthorization(t *testing.T) {
	w := newServiceWorld(t)
	w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true, Awaiting: true}
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"https://hub.example/elsewhere"}`); code != 400 {
		t.Fatalf("a redirect that is not /lark-oauth: %d", code)
	}
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`"}`)
	if code != 200 || out["mode"] != modeBrowser || !strings.Contains(out["url"].(string), "state=") {
		t.Fatalf("authorize: %d %v", code, out)
	}
	if len(w.ua.configured) != 1 || w.ua.configured[0] != "cli_primary "+testRedirect {
		t.Fatalf("configured: %v", w.ua.configured)
	}
	req := w.ua.authorized[0]
	if len(req.State) != 64 || len(req.Verifier) < 43 || req.RedirectURI != testRedirect || !slices.Equal(req.Scopes, larksyncwire.ScopesDocs) {
		t.Fatalf("auth request: %+v", req)
	}
	raw := w.store.raw(bindingsKey)
	noSecretIn(t, "bots.feishu.sync.bindings", raw, req.Verifier)
	noSecretIn(t, "the answer", marshalJSON(t, out), req.Verifier)
	if !strings.Contains(raw, `"auth_verifier_enc":"`) {
		t.Fatalf("the verifier is not sealed: %s", raw)
	}
	// Configured once: authorizing again goes straight to the browser.
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`"}`); code != 200 || len(w.ua.configured) != 1 {
		t.Fatalf("again: %d, configured %v", code, w.ua.configured)
	}
	req = w.ua.authorized[1]

	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/oauth", `{"state":"not-it","code":"c1"}`); code != 400 {
		t.Fatalf("an unknown state: %d", code)
	}
	w.ua.exchange["c1"] = larksyncwire.Token{AccessToken: "user-access-1", RefreshToken: "user-refresh-1", ExpiresAt: w.now().Add(2 * time.Hour),
		OpenID: "ou_me", TenantKey: "tk", Name: "Me", Scopes: larksyncwire.ScopesDocs}
	code, view := w.do(t, "POST", "/api/v1/bots/feishu/sync/oauth", `{"state":"`+req.State+`","code":"c1"}`)
	if code != 200 {
		t.Fatalf("oauth: %d %v", code, view)
	}
	if got := w.ua.exchanged[0]; got != "c1 "+testRedirect+" "+req.Verifier {
		t.Fatalf("exchanged %q", got)
	}
	bindings := view["bindings"].([]any)
	accounts := view["accounts"].([]any)
	if len(bindings) != 1 || len(accounts) != 1 {
		t.Fatalf("view: %v", view)
	}
	b := bindings[0].(map[string]any)
	if b["health"] != larksyncwire.HealthAwaiting || b["bot_id"] != larksyncwire.PrimaryBot || b["account_id"] != "feishu:tk:ou_me" ||
		b["enabled"] != true || b["reauth_due_days"] != float64(365) {
		t.Fatalf("binding: %v", b)
	}
	if a := accounts[0].(map[string]any); a["label"] != "Me" || a["brand"] != "feishu" {
		t.Fatalf("account: %v", a)
	}
	raw = w.store.raw(bindingsKey)
	noSecretIn(t, "bots.feishu.sync.bindings", raw, "user-access-1", "user-refresh-1", req.Verifier)
	noSecretIn(t, "the view", marshalJSON(t, view), "user-access-1", "user-refresh-1", "_enc")
	if strings.Contains(raw, "~pending") {
		t.Fatalf("the authorization under way stayed: %s", raw)
	}
	// The state is used once.
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/oauth", `{"state":"`+req.State+`","code":"c1"}`); code != 400 {
		t.Fatalf("the state was used again: %d", code)
	}
	// A state that ran out is refused.
	w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`"}`)
	w.advance(authFor + time.Second)
	if code, _ := w.do(t, "POST", "/api/v1/bots/feishu/sync/oauth", `{"state":"`+w.ua.authorized[2].State+`","code":"c1"}`); code != 400 {
		t.Fatalf("an expired state: %d", code)
	}
	// The tick drops it once it ran out.
	w.advance(2 * time.Minute)
	w.svc.remind(context.Background())
	if raw := w.store.raw(bindingsKey); strings.Contains(raw, "~pending") {
		t.Fatalf("an expired authorization stayed: %s", raw)
	}
}

// An app without the patch permission cannot get the redirect URL: the device flow (a QR code) authorizes instead;
// when that is not offered either, the owner is shown the redirect URL to paste and the app's settings page.
func TestLarkSyncAuthorizationFallsBack(t *testing.T) {
	w := newServiceWorld(t)
	w.addSyncBot(t, "bsync", "cli_sync", larksyncwire.TierDocs)
	w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true, ConsoleURL: "https://open.example.com/app/cli_sync/safe"}
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bsync/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"full_with_im"}`)
	p, _ := out["prompt"].(map[string]any)
	if code != 200 || out["mode"] != modeDevice || p["kind"] != "qr" || p["qr"] == nil || p["user_code"] != "UC-1" {
		t.Fatalf("device: %d %v", code, out)
	}
	noSecretIn(t, "the answer", marshalJSON(t, out), "device_secret")
	noSecretIn(t, "bots.feishu.sync.bindings", w.store.raw(bindingsKey), "device_secret")
	if !strings.Contains(w.store.raw(bindingsKey), `"auth_device_enc":"`) {
		t.Fatal("the device code is not sealed")
	}
	w.ua.devicePoll = []larksyncwire.DevicePoll{{Status: larksyncwire.DeviceSlowDown}, {Status: larksyncwire.DevicePending},
		{Status: larksyncwire.DeviceDone, Token: larksyncwire.Token{AccessToken: "dev-access", RefreshToken: "dev-refresh",
			ExpiresAt: w.now().Add(2 * time.Hour), OpenID: "ou_dev", TenantKey: "tk2"}}}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bsync/authorize/poll", ""); code != 200 || p["interval"] != float64(10) || p["done"] != nil {
		t.Fatalf("slow down: %d %v", code, p)
	}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bsync/authorize/poll", ""); code != 200 || p["done"] != nil {
		t.Fatalf("pending: %d %v", code, p)
	}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bsync/authorize/poll", ""); code != 200 || p["done"] != true || p["account"] != i18n.T(w.host.UserLang(), "hub-larksync.account_n", i18n.Args{"n": 1}) {
		t.Fatalf("done: %d %v", code, p)
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	b := view["bindings"].([]any)[0].(map[string]any)
	if b["bot_id"] != "bsync" || b["health"] != larksyncwire.HealthOK || b["tier"] != larksyncwire.TierFull {
		t.Fatalf("device binding: %v", b)
	}
	if bot := view["bots"].([]any)[1].(map[string]any); bot["approval"] != larksyncwire.ApprovalDegraded {
		t.Fatalf("the bot's app: %v", bot)
	}
	noSecretIn(t, "bots.feishu.sync.bindings", w.store.raw(bindingsKey), "dev-access", "dev-refresh", "device_secret")

	// No device flow either: the owner pastes the redirect URL; the browser URL works once they did.
	w.ua.deviceErr = errors.New("device flow not offered")
	code, out = w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`"}`)
	if code != 200 || out["mode"] != modeManual || out["redirect_uri"] != testRedirect || out["console_url"] == "" ||
		!strings.Contains(out["url"].(string), "client_id=cli_primary") {
		t.Fatalf("manual: %d %v", code, out)
	}
}

// When ConfigureRedirect falls back to device flow (MissingPatch -> ApprovalDegraded) and device login
// completes with a token whose GrantedScopes satisfy the tier, adopt() clears ApprovalDegraded to
// ApprovalReady so the UI does not permanently display "Some permissions missing". Incomplete tokens keep
// ApprovalDegraded alongside exact missing_scopes, and stale persisted ApprovalDegraded on an existing hub
// is normalized to ApprovalReady in GET /sync once bindings prove complete scopes.
func TestLarkSyncDeviceFlowClearsApprovalDegradedWhenScopesSatisfied(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	w.ua.configure = larksyncwire.RedirectReport{MissingPatch: true, ConsoleURL: "https://open.example.com/app/cli_primary/safe"}

	// 1. Device flow on primary bot with complete fine-grained docs_standard scopes clears ApprovalDegraded.
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"docs_standard"}`)
	if code != 200 || out["mode"] != modeDevice {
		t.Fatalf("primary device authorize: %d %v", code, out)
	}
	// Before device poll completes, ApprovalDegraded is recorded while no authorized binding proves scopes.
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if bot := view["bots"].([]any)[0].(map[string]any); bot["approval"] != larksyncwire.ApprovalDegraded {
		t.Fatalf("before device poll: approval = %v, want degraded", bot["approval"])
	}
	w.ua.devicePoll = []larksyncwire.DevicePoll{{
		Status: larksyncwire.DeviceDone,
		Token: larksyncwire.Token{
			AccessToken: "dev-ok-acc", RefreshToken: "dev-ok-ref", ExpiresAt: w.now().Add(2 * time.Hour),
			OpenID: "ou_dev_ok", TenantKey: "tk_ok", Name: "Dev OK",
			Scopes: larksyncwire.ScopesFor(larksyncwire.TierDocs),
		},
	}}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize/poll", ""); code != 200 || p["done"] != true {
		t.Fatalf("device poll done: %d %v", code, p)
	}
	if st, err := w.svc.load(ctx); err != nil || st.prefs.PrimaryApproval != larksyncwire.ApprovalReady {
		t.Fatalf("persisted primary approval = %q (err=%v), want ready", st.prefs.PrimaryApproval, err)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	primaryBot := view["bots"].([]any)[0].(map[string]any)
	if primaryBot["approval"] != larksyncwire.ApprovalReady {
		t.Fatalf("primary bot view after complete device login: %v, want approval=ready", primaryBot)
	}
	if _, has := primaryBot["missing_scopes"]; has {
		t.Fatalf("primary bot view should omit missing_scopes: %v", primaryBot)
	}

	// 2. Device flow on a sync bot with incomplete scopes retains ApprovalDegraded and reports exact missing_scopes.
	w.addSyncBot(t, "bsync", "cli_sync", larksyncwire.TierDocs)
	code, out = w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bsync/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"docs_standard"}`)
	if code != 200 || out["mode"] != modeDevice {
		t.Fatalf("bsync device authorize: %d %v", code, out)
	}
	partialDocs := slices.DeleteFunc(larksyncwire.ScopesFor(larksyncwire.TierDocs), func(s string) bool {
		return s == "wiki:node:read"
	})
	w.ua.devicePoll = []larksyncwire.DevicePoll{{
		Status: larksyncwire.DeviceDone,
		Token: larksyncwire.Token{
			AccessToken: "dev-part-acc", RefreshToken: "dev-part-ref", ExpiresAt: w.now().Add(2 * time.Hour),
			OpenID: "ou_dev_part", TenantKey: "tk_part", Name: "Dev Partial",
			Scopes: partialDocs,
		},
	}}
	if code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/bsync/authorize/poll", ""); code != 200 || p["done"] != true {
		t.Fatalf("bsync device poll done: %d %v", code, p)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	syncBot := view["bots"].([]any)[1].(map[string]any)
	if syncBot["approval"] != larksyncwire.ApprovalDegraded {
		t.Fatalf("incomplete device login should keep approval=degraded: %v", syncBot)
	}
	if got, ok := stringSliceField(t, syncBot, "missing_scopes"); !ok || !slices.Equal(got, []string{"wiki:node:read"}) {
		t.Fatalf("incomplete device login missing_scopes = %v (present=%v), want [wiki:node:read]", got, ok)
	}

	// 3. Stale persisted ApprovalDegraded on an already-authorized binding (e.g. upgraded hub with legacy coarse
	// scopes) is normalized to ApprovalReady in GET /sync without requiring re-authorization, while ApprovalAwaiting
	// is never cleared.
	legacyCoarseDocs := []string{
		"offline_access", "search:message", "drive:drive:readonly", "drive:drive.metadata:readonly",
		"docx:document:readonly", "docs:document.content:read", "bitable:app:readonly", "wiki:wiki:readonly",
		"minutes:minutes:readonly", "minutes:minutes.transcript:export", "search:docs:read", "minutes:minutes.search:read",
	}
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.prefs.PrimaryApproval = larksyncwire.ApprovalDegraded
		for i := range st.bindings {
			if st.bindings[i].BotID == larksyncwire.PrimaryBot {
				st.bindings[i].GrantedScopes = legacyCoarseDocs
			}
		}
		if b := st.bot("bsync"); b != nil {
			b.Approval = larksyncwire.ApprovalAwaiting
		}
		for i := range st.bindings {
			if st.bindings[i].BotID == "bsync" {
				st.bindings[i].GrantedScopes = larksyncwire.ScopesFor(larksyncwire.TierDocs)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if bot := view["bots"].([]any)[0].(map[string]any); bot["approval"] != larksyncwire.ApprovalReady {
		t.Fatalf("stale degraded primary with legacy coarse scopes: got %v, want approval=ready", bot)
	}
	if bot := view["bots"].([]any)[1].(map[string]any); bot["approval"] != larksyncwire.ApprovalAwaiting {
		t.Fatalf("awaiting approval must stay awaiting: got %v", bot)
	}
}

// End-to-end through the real larkauth -> feishubot client: when the platform answers 99991672 (missing
// application:application:patch) or 99991676 (token no permission) on PATCH .../config, authorization tries the
// device flow first instead of jumping straight to manual redirect pasting, and falls back to manual only when
// the device endpoint itself is unavailable.
func TestLarkSyncAuthorizeMissingPatchScopeFallsBackToDeviceFlow(t *testing.T) {
	for _, errCode := range []int{99991672, 99991676} {
		t.Run(strconv.Itoa(errCode), func(t *testing.T) {
			var deviceOK atomic.Bool
			deviceOK.Store(true)
			var deviceHits, publishHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/open-apis/auth/v3/tenant_access_token/internal":
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "t-1", "expire": 7200})
				case "/open-apis/application/v7/applications/cli_primary/config":
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code": errCode,
						"msg":  "Access denied. One of the following scopes is required: [application:application:patch]",
					})
				case "/open-apis/application/v7/applications/cli_primary/publish":
					publishHits.Add(1)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
				case "/oauth/v1/device_authorization":
					deviceHits.Add(1)
					if !deviceOK.Load() {
						w.WriteHeader(http.StatusNotFound)
						_ = json.NewEncoder(w).Encode(map[string]any{"code": 404, "msg": "not found"})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"device_code":               "dc_1",
						"user_code":                 "UC-PATCH",
						"verification_uri_complete": "https://accounts.example.com/device?user_code=UC-PATCH",
						"expires_in":                600,
						"interval":                  5,
					})
				default:
					t.Errorf("unexpected platform request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			w := newServiceWorld(t)
			w.svc.userAuth = larkauth.NewUserAuth(srv.URL, srv.URL, srv.Client())

			code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`"}`)
			p, _ := out["prompt"].(map[string]any)
			if code != 200 || out["mode"] != modeDevice || p["user_code"] != "UC-PATCH" {
				t.Fatalf("code %d: got %d %v, want mode=%s with device prompt", errCode, code, out, modeDevice)
			}
			if deviceHits.Load() != 1 || publishHits.Load() != 0 {
				t.Fatalf("code %d: deviceHits=%d publishHits=%d, want 1 and 0", errCode, deviceHits.Load(), publishHits.Load())
			}

			// When device authorization is not offered, it degrades to manual redirect setup.
			deviceOK.Store(false)
			code, out = w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`"}`)
			if code != 200 || out["mode"] != modeManual || out["redirect_uri"] != testRedirect ||
				out["console_url"] != botcard.DomainFeishu+"/app/cli_primary/safe" {
				t.Fatalf("code %d manual fallback: got %d %v", errCode, code, out)
			}
			if deviceHits.Load() != 2 || publishHits.Load() != 0 {
				t.Fatalf("code %d manual fallback: deviceHits=%d publishHits=%d, want 2 and 0", errCode, deviceHits.Load(), publishHits.Load())
			}
		})
	}
}

// Upgrading an existing docs_standard binding to full_with_im.
func TestLarkSyncUpgradeExistingBindingToFullWithIM(t *testing.T) {
	for _, tc := range []struct {
		name  string
		botID string
		appID string
		sync  bool
	}{
		{name: "primary", botID: larksyncwire.PrimaryBot, appID: "cli_primary"},
		{name: "sync_only", botID: "bsync", appID: "cli_sync", sync: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newServiceWorld(t)
			if tc.sync {
				w.addSyncBot(t, tc.botID, tc.appID, larksyncwire.TierDocs)
			}
			if _, err := w.svc.change(context.Background(), func(st *syncState) error {
				if tc.botID == larksyncwire.PrimaryBot {
					st.prefs.PrimaryRedirect = testRedirect
				} else {
					st.bot(tc.botID).Redirect = testRedirect
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			key, _ := w.adopt(t, tc.botID, "ou_up", "acc-docs", "ref-docs", 2*time.Hour)
			_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
			if got := view["bindings"].([]any)[0].(map[string]any)["tier"]; got != larksyncwire.TierDocs {
				t.Fatalf("before upgrade: binding tier = %v, want %s", got, larksyncwire.TierDocs)
			}

			// Step 1: add full_with_im scopes to the existing app via QR registration.
			code, p := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/"+tc.botID+"/scopes", `{"tier":"full_with_im"}`)
			if code != 200 || p["step"] != stepRegister || p["kind"] != "qr" {
				t.Fatalf("scopes begin: %d %v", code, p)
			}
			opts := w.reg.lastBegin(t)
			if opts.AppID != tc.appID || !slices.Equal(opts.UserScopes, larksyncwire.ScopesFor(larksyncwire.TierFull)) {
				t.Fatalf("scopes begin opts = %+v, want app %s with TierFull scopes", opts, tc.appID)
			}
			w.reg.polls = []botcard.RegisterTicket{{Status: botcard.RegisterDone, AppID: tc.appID}}
			if code, p = w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/"+tc.botID+"/register", `{"step":"register"}`); code != 200 || p["done"] != true {
				t.Fatalf("scopes poll: %d %v", code, p)
			}

			// Bot is now full_with_im, but the existing binding stays docs_standard until re-authorized.
			_, view = w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
			if got := view["bindings"].([]any)[0].(map[string]any)["tier"]; got != larksyncwire.TierDocs {
				t.Fatalf("after scopes before reauth: binding tier = %v, want %s", got, larksyncwire.TierDocs)
			}

			// Step 2: authorize again with full_with_im -> re-configures redirect/scopes and upgrades the binding.
			w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
			code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/"+tc.botID+"/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"full_with_im"}`)
			if code != 200 || out["mode"] != modeBrowser {
				t.Fatalf("authorize: %d %v", code, out)
			}
			if len(w.ua.configured) != 1 || w.ua.configured[0] != tc.appID+" "+testRedirect {
				t.Fatalf("configured after scopes upgrade = %v, want [%s %s]", w.ua.configured, tc.appID, testRedirect)
			}
			req := w.ua.authorized[len(w.ua.authorized)-1]
			if !slices.Equal(req.Scopes, larksyncwire.ScopesFor(larksyncwire.TierFull)) {
				t.Fatalf("authorize scopes = %v, want TierFull", req.Scopes)
			}

			w.ua.exchange["c-full"] = larksyncwire.Token{
				AccessToken: "acc-full", RefreshToken: "ref-full", ExpiresAt: w.now().Add(2 * time.Hour),
				OpenID: "ou_up", TenantKey: "t1", Name: "Account ou_up", Scopes: larksyncwire.ScopesFor(larksyncwire.TierFull),
			}
			code, view = w.do(t, "POST", "/api/v1/bots/feishu/sync/oauth", `{"state":"`+req.State+`","code":"c-full"}`)
			if code != 200 {
				t.Fatalf("oauth: %d %v", code, view)
			}
			b := view["bindings"].([]any)[0].(map[string]any)
			if b["key"] != key || b["tier"] != larksyncwire.TierFull || b["health"] != larksyncwire.HealthOK {
				t.Fatalf("upgraded binding: %v", b)
			}
			if got := w.binding(t, key).Tier; got != larksyncwire.TierFull {
				t.Fatalf("stored binding tier = %q, want %s", got, larksyncwire.TierFull)
			}
		})
	}
}

// Twenty callers asking a binding's token while it ends soon: one refresh, every caller gets the new token, and it was
// saved (sealed) before any of them got it.
func TestLarkSyncRefreshIsSingleFlight(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-1", "ref-1", 5*time.Minute)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.ua.refresh = func(_ larksyncwire.App, rt string) (larksyncwire.Token, error) {
		once.Do(func() { close(entered) })
		<-release
		return larksyncwire.Token{AccessToken: "acc-2", RefreshToken: "ref-2", ExpiresAt: w.now().Add(2 * time.Hour)}, nil
	}
	shared, _ := w.svc.tokenFunc(key)
	var wg sync.WaitGroup
	errs := make(chan string, 20)
	for i := range 20 {
		token := shared
		if i%2 == 1 {
			token, _ = w.svc.tokenFunc(key)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, err := token(ctx)
			if err != nil || tok != "acc-2" {
				errs <- "token: " + tok
				return
			}
			b := w.binding(t, key)
			if got, _ := w.svc.open(b.AccessTokenEnc); got != "acc-2" {
				errs <- "not saved yet: " + got
			}
		}()
	}
	<-entered
	close(release)
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if n := w.ua.refreshes.Load(); n != 1 {
		t.Fatalf("refreshes: %d", n)
	}
	b := w.binding(t, key)
	access, _ := w.svc.open(b.AccessTokenEnc)
	refresh, _ := w.svc.open(b.RefreshTokenEnc)
	if access != "acc-2" || refresh != "ref-2" || !b.TokenExpiresAt.Equal(w.now().Add(2*time.Hour)) {
		t.Fatalf("saved: %s %s %v", access, refresh, b.TokenExpiresAt)
	}
	noSecretIn(t, "bots.feishu.sync.bindings", w.store.raw(bindingsKey), "acc-2", "ref-2")

	for range 50 {
		if tok, err := shared(ctx); err != nil || tok != "acc-2" {
			t.Fatalf("asked again: %q %v", tok, err)
		}
	}
	if n := w.ua.refreshes.Load(); n != 1 {
		t.Fatalf("a good token was refreshed: %d refreshes", n)
	}
}

// A refused refresh token leaves the binding needs_reauth: it is not refreshed again, not run, and the view says so,
// until the owner authorizes again.
func TestLarkSyncInvalidGrantNeedsReauth(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-1", "ref-1", time.Minute)
	w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
		return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "refresh", Code: 20037, Msg: "expired"}
	}
	token, _ := w.svc.tokenFunc(key)
	for range 3 {
		if _, err := token(ctx); errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
			t.Fatalf("token: %v", err)
		}
	}
	if n := w.ua.refreshes.Load(); n != 1 {
		t.Fatalf("refreshes: %d, want 1 (no retry storm)", n)
	}
	b := w.binding(t, key)
	if b.Health != larksyncwire.HealthNeedsReauth || isDue(b, w.now().Add(72*time.Hour)) {
		t.Fatalf("binding: %+v", b)
	}
	_, view := w.do(t, "GET", "/api/v1/bots/feishu/sync", "")
	if h := view["bindings"].([]any)[0].(map[string]any)["health"]; h != larksyncwire.HealthNeedsReauth {
		t.Fatalf("view health %v", h)
	}
	// Authorizing again heals it.
	w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-3", "ref-3", 2*time.Hour)
	if b := w.binding(t, key); b.Health != larksyncwire.HealthOK || !isDue(b, w.now()) {
		t.Fatalf("authorized again: %+v", b)
	}
}

// A token refused part way through a run (revoked before it ran out): the run refreshes once and reads again; refused
// again, the binding needs authorizing again.
func TestLarkSyncRunRefreshesOnARefusedToken(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, acc := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "acc-1", "ref-1", 2*time.Hour)
	var seen []string
	refuse := "acc-1"
	w.script(larksyncwire.PrimaryBot, acc, func(ctx context.Context, _ larksyncwire.Binding, token func(context.Context) (string, error), _ map[string]string, _ larksyncwire.Index) (larksyncwire.Result, error) {
		tok, err := token(ctx)
		if err != nil {
			return larksyncwire.Result{}, err
		}
		seen = append(seen, tok)
		if tok == refuse {
			return larksyncwire.Result{Cursors: map[string]string{"drive": "1"}}, &larksyncwire.Error{Kind: larksyncwire.ErrKindAuth, Op: "drive", Code: 99991663}
		}
		return larksyncwire.Result{Cursors: map[string]string{"drive": "2"}}, nil
	})
	if err := w.svc.runSync(ctx, key); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 || seen[1] != "acc-ref-1+" || w.ua.refreshes.Load() != 1 {
		t.Fatalf("tokens %v, refreshes %d", seen, w.ua.refreshes.Load())
	}
	if b := w.binding(t, key); b.Health != larksyncwire.HealthOK || w.store.cursorsOf(key)["drive"] != "2" {
		t.Fatalf("after the refresh: %+v %v", b, w.store.cursorsOf(key))
	}
	// Refused even after a good refresh: authorize again.
	w.script(larksyncwire.PrimaryBot, acc, func(ctx context.Context, _ larksyncwire.Binding, token func(context.Context) (string, error), _ map[string]string, _ larksyncwire.Index) (larksyncwire.Result, error) {
		if _, err := token(ctx); err != nil {
			return larksyncwire.Result{}, err
		}
		return larksyncwire.Result{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindAuth, Op: "im", Code: 99991663}
	})
	if err := w.svc.runSync(ctx, key); errorKindOf(err) != larksyncwire.ErrKindAuth {
		t.Fatalf("run: %v", err)
	}
	if b := w.binding(t, key); b.Health != larksyncwire.HealthNeedsReauth || w.ua.refreshes.Load() != 2 || w.store.cursorsOf(key)["drive"] != "2" {
		t.Fatalf("refused twice: %+v, %d refreshes", b, w.ua.refreshes.Load())
	}
}

// The return page is the web app's /lark-oauth, at the root or under a reverse proxy's path prefix; nothing else.
func TestLarkSyncRedirectRule(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://hub.example/lark-oauth":         true,
		"http://192.0.2.1:8080/lark-oauth":       true,
		"https://hub.example/persona/lark-oauth": true,
		"https://hub.example/lark-oauth/":        false,
		"https://hub.example/elsewhere":          false,
		"https://hub.example/lark-oauth?x=1":     false,
		"https://hub.example/lark-oauth#x":       false,
		"https://user@hub.example/lark-oauth":    false,
		"https://hub.example/a/../lark-oauth":    false,
		"ftp://hub.example/lark-oauth":           false,
		"/lark-oauth":                            false,
	} {
		if got := validRedirect(raw); got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
}

func TestLarkSyncReauthorizationReconfiguresMissingScopesWithSameRedirect(t *testing.T) {
	w := newServiceWorld(t)
	ctx := context.Background()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_owner", "example-access", "example-refresh", 24*time.Hour)
	w.ua.configure = larksyncwire.RedirectReport{Configured: true, Published: true}
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		st.prefs.PrimaryRedirect = testRedirect
		b := st.binding(key)
		b.Health, b.Tier = larksyncwire.HealthScopeMissing, larksyncwire.TierFull
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	code, out := w.do(t, "POST", "/api/v1/bots/feishu/sync/bots/primary/authorize", `{"redirect_uri":"`+testRedirect+`","tier":"full_with_im"}`)
	if code != 200 || out["mode"] != modeBrowser {
		t.Fatalf("authorize: status=%d mode=%v", code, out["mode"])
	}
	if !slices.Equal(w.ua.configured, []string{"cli_primary " + testRedirect}) {
		t.Fatal("missing scopes did not reconfigure an already known redirect")
	}
	if !slices.Equal(w.ua.authorized[0].Scopes, larksyncwire.ScopesFor(larksyncwire.TierFull)) {
		t.Fatal("reauthorization did not request the expanded full scope pack")
	}
}

// Exercise the real OAuth adapter on a binding created before it was installed.
// A shared refresh must rotate that same sealed grant, and a refusal must retire it.
func TestLarkSyncOAuthInheritsAndRevokesGrant(t *testing.T) {
	w := newServiceWorld(t)
	w.clock = time.Now()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_a", "old-access", "old-refresh", -time.Minute)
	var requests atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /open-apis/authen/v2/oauth/token", func(rw http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body["grant_type"] != "refresh_token" || body["client_id"] != "cli_primary" {
			t.Error("refresh used the wrong binding")
		}
		switch requests.Add(1) {
		case 1:
			if body["refresh_token"] != "old-refresh" {
				t.Error("lost the saved refresh token")
			}
			_, _ = rw.Write([]byte(`{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":7200}`))
		case 2:
			if body["refresh_token"] != "rotated-refresh" {
				t.Error("reused a spent refresh token")
			}
			_, _ = rw.Write([]byte(`{"code":20064,"msg":"revoked rotated-refresh"}`))
		default:
			t.Error("retried a revoked grant")
		}
	})
	mux.HandleFunc("GET /open-apis/authen/v1/user_info", func(rw http.ResponseWriter, r *http.Request) {
		_, _ = rw.Write([]byte(`{"data":{"open_id":"ou_a","tenant_key":"t1"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	w.svc.userAuth = larkauth.NewUserAuth(srv.URL, srv.URL, srv.Client())
	ctx := t.Context()
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if got, err := w.svc.accessToken(ctx, key, ""); err != nil || got != "rotated-access" {
				t.Errorf("shared refresh failed: %v", err)
			}
		})
	}
	wg.Wait()
	if requests.Load() != 1 {
		t.Fatalf("refresh requests = %d, want 1", requests.Load())
	}
	for _, refused := range []string{"rotated-access", ""} {
		if got, err := w.svc.accessToken(ctx, key, refused); got != "" || errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
			t.Fatalf("revoked grant remained usable: %v", err)
		}
	}
	if requests.Load() != 2 || w.binding(t, key).Health != larksyncwire.HealthNeedsReauth {
		t.Fatal("revocation did not stop refreshes")
	}
	noSecretIn(t, "saved binding", w.store.raw(bindingsKey), "old-access", "old-refresh", "rotated-access", "rotated-refresh")
}

// A mid-flight parent cancellation plus a transient settings write timeout must not strand or lose
// a newly rotated refresh token: both ua.Refresh and saveToken detach via context.WithoutCancel and
// saveToken retries before falling back to rt.unsaved.
func TestLarkSyncRefreshPersistsRotatedTokenOnParentCancelAndTransientWrite(t *testing.T) {
	w := newServiceWorld(t)
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_durable", "acc-old", "ref-old", 5*time.Minute)

	runCtx, cancelRun := context.WithCancel(t.Context())
	w.ua.refreshCtx = func(rctx context.Context, _ larksyncwire.App, refreshToken string) (larksyncwire.Token, error) {
		if refreshToken != "ref-old" {
			t.Errorf("refresh token = %q, want ref-old", refreshToken)
		}
		cancelRun()
		if rctx.Err() != nil {
			return larksyncwire.Token{}, rctx.Err()
		}
		if _, ok := rctx.Deadline(); !ok {
			return larksyncwire.Token{}, errors.New("detached refresh context missing deadline")
		}
		return larksyncwire.Token{
			AccessToken:  "acc-rotated",
			RefreshToken: "ref-rotated",
			ExpiresAt:    w.now().Add(2 * time.Hour),
		}, nil
	}

	w.store.mu.Lock()
	w.store.checkCtx = true
	w.store.failPutRemaining = 1
	w.store.putAttempts = 0
	w.store.mu.Unlock()

	gotAccess, err := w.svc.accessToken(runCtx, key, "")
	if err != nil || gotAccess != "acc-rotated" {
		t.Fatalf("accessToken = (%q, %v), want (acc-rotated, nil)", gotAccess, err)
	}
	w.store.mu.Lock()
	attempts := w.store.putAttempts
	w.store.checkCtx = false
	w.store.mu.Unlock()
	if attempts != 2 {
		t.Fatalf("PutSetting attempts = %d, want 2 (1 transient failure + 1 retry success)", attempts)
	}
	b := w.binding(t, key)
	savedAccess, err := w.svc.open(b.AccessTokenEnc)
	if err != nil {
		t.Fatal(err)
	}
	savedRefresh, err := w.svc.open(b.RefreshTokenEnc)
	if err != nil {
		t.Fatal(err)
	}
	if savedAccess != "acc-rotated" || savedRefresh != "ref-rotated" {
		t.Fatalf("persisted tokens = (%q, %q), want (acc-rotated, ref-rotated)", savedAccess, savedRefresh)
	}
	if rt := w.svc.runtime(key); rt.unsaved != nil {
		t.Fatalf("rt.unsaved = %+v, want nil after durable persistence", rt.unsaved)
	}
	noSecretIn(t, "saved binding", w.store.raw(bindingsKey), "acc-old", "ref-old", "acc-rotated", "ref-rotated")
}

// When all saveToken retries fail, the rotated pair stays in rt.unsaved with a redacted warning log
// and is flushed on the next call without re-invoking ua.Refresh.
func TestLarkSyncRefreshSaveExhaustionFallsBackToUnsavedWithRedactedLog(t *testing.T) {
	w := newServiceWorld(t)
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_exhaust", "acc-old-secret", "ref-old-secret", 5*time.Minute)
	w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
		return larksyncwire.Token{
			AccessToken:  "acc-rotated-secret",
			RefreshToken: "ref-rotated-secret",
			ExpiresAt:    w.now().Add(2 * time.Hour),
		}, nil
	}

	w.store.mu.Lock()
	w.store.failPutRemaining = 10
	w.store.putAttempts = 0
	w.store.mu.Unlock()

	if _, err := w.svc.accessToken(t.Context(), key, ""); err == nil {
		t.Fatal("expected error when all persistence retries fail")
	}
	w.store.mu.Lock()
	attempts := w.store.putAttempts
	w.store.failPutRemaining = 0
	w.store.checkCtx = true
	w.store.mu.Unlock()
	if attempts != 3 {
		t.Fatalf("PutSetting attempts = %d, want 3", attempts)
	}
	if rt := w.svc.runtime(key); rt.unsaved == nil || rt.unsaved.RefreshToken != "ref-rotated-secret" {
		t.Fatalf("rt.unsaved = %+v, want rotated pair kept in memory", rt.unsaved)
	}
	joinedLogs := strings.Join(w.host.logged(), "\n")
	if !strings.Contains(joinedLogs, "persist rotated token failed") {
		t.Fatalf("missing redacted persistence failure warning in logs: %q", joinedLogs)
	}
	for _, secret := range []string{"acc-old-secret", "ref-old-secret", "acc-rotated-secret", "ref-rotated-secret", "primary-secret"} {
		if strings.Contains(joinedLogs, secret) {
			t.Fatalf("logs leaked secret %q: %q", secret, joinedLogs)
		}
	}

	// Once storage recovers, even a canceled caller flushes rt.unsaved without calling ua.Refresh again.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _ = w.svc.accessToken(canceledCtx, key, "")
	w.store.mu.Lock()
	w.store.checkCtx = false
	w.store.mu.Unlock()
	if w.ua.refreshes.Load() != 1 {
		t.Fatalf("refreshes = %d, want 1 (must not refresh again while flushing unsaved pair)", w.ua.refreshes.Load())
	}
	if rt := w.svc.runtime(key); rt.unsaved != nil {
		t.Fatalf("rt.unsaved not cleared after recovery flush: %+v", rt.unsaved)
	}
	b := w.binding(t, key)
	if got, _ := w.svc.open(b.RefreshTokenEnc); got != "ref-rotated-secret" {
		t.Fatalf("flushed refresh token = %q, want ref-rotated-secret", got)
	}
}

// When accessToken refresh fails with invalid_grant, the numeric Feishu error code is preserved in
// LastError and logs (strictly redacted) and FullSync.LastAttemptAt is not falsely advanced.
func TestLarkSyncInvalidGrantPreservesNumericCodeWithoutAdvancingFullSyncAttempt(t *testing.T) {
	w := newServiceWorld(t)
	ctx := t.Context()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_code", "acc-1", "ref-secret-1", -time.Minute)

	prevAttempt := w.now().Add(-6 * time.Hour)
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(key)
		b.LastRunAt = prevAttempt
		b.FullSync = b.FullSync.Observe(prevAttempt, 0, "")
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /open-apis/authen/v2/oauth/token", func(rw http.ResponseWriter, r *http.Request) {
		rw.WriteHeader(http.StatusBadRequest)
		_, _ = rw.Write([]byte(`{"code":20073,"error":"invalid_grant","error_description":"already used ref-secret-1 ou_code"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	w.svc.userAuth = larkauth.NewUserAuth(srv.URL, srv.URL, srv.Client())

	_, err := w.svc.accessToken(ctx, key, "")
	var le *larksyncwire.Error
	if !errors.As(err, &le) || le.Kind != larksyncwire.ErrKindInvalidGrant || le.Code != 20073 {
		t.Fatalf("accessToken err = %v, want invalid_grant with code 20073", err)
	}
	b := w.binding(t, key)
	if b.Health != larksyncwire.HealthNeedsReauth {
		t.Fatalf("health = %q, want %q", b.Health, larksyncwire.HealthNeedsReauth)
	}
	if !strings.Contains(b.LastError, "code 20073") || !strings.Contains(b.LastError, "invalid_grant") {
		t.Fatalf("LastError = %q, want invalid_grant with code 20073", b.LastError)
	}
	if !b.FullSync.LastAttemptAt.Equal(prevAttempt) {
		t.Fatalf("FullSync.LastAttemptAt = %v, want unchanged %v", b.FullSync.LastAttemptAt, prevAttempt)
	}
	joinedLogs := strings.Join(w.host.logged(), "\n")
	if !strings.Contains(joinedLogs, "code 20073") {
		t.Fatalf("logs missing numeric code 20073: %q", joinedLogs)
	}
	for _, secret := range []string{"ref-secret-1", "ou_code", "primary-secret"} {
		if strings.Contains(b.LastError, secret) || strings.Contains(joinedLogs, secret) {
			t.Fatalf("leaked %q in LastError=%q or logs=%q", secret, b.LastError, joinedLogs)
		}
	}
	// Connector incidents still project a reconnect outage via HealthNeedsReauth without touching FullSync.LastAttemptAt.
	incidents, err := syncConnector{w.svc}.SourceSyncIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(incidents) == 0 || incidents[0].Health.State != connectorwire.SyncReconnect || incidents[0].Health.Code != connectorwire.SyncReadLoginRefused {
		t.Fatalf("incidents = %+v, want reconnect / login_refused", incidents)
	}
}

// When accessToken transitions a binding to HealthNeedsReauth outside a full run (e.g. OwnerToken
// or ArchiveMedia) after an earlier P1 notice was recorded after LastRunAt, AuthFailedAt anchors
// FailureSince/OutageSince to the new auth failure so SyncNotices emits a P1 reconnect notice instead
// of suppressing it; re-authorizing clears AuthFailedAt.
func TestLarkSyncAuthFailedAtTriggersP1NoticeWhenLastP1AfterLastRun(t *testing.T) {
	w := newServiceWorld(t)
	ctx := t.Context()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_p1", "acc-1", "ref-1", -time.Minute)

	t1 := w.now()
	t2 := t1.Add(2 * time.Hour)
	t3 := t2.Add(14 * time.Hour)
	t4 := t3.Add(2 * time.Hour)
	if _, err := w.svc.change(ctx, func(st *syncState) error {
		b := st.binding(key)
		b.LastRunAt = t1
		b.FullSync = b.FullSync.Observe(t1, 0, "")
		b.FullSync.LastP1At = t2
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w.advance(t3.Sub(t1))

	w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
		return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "refresh", Code: 20073, Msg: "invalid_grant (code 20073)"}
	}
	if _, err := w.svc.accessToken(ctx, key, ""); errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
		t.Fatalf("accessToken err = %v, want invalid_grant", err)
	}
	b := w.binding(t, key)
	if !b.AuthFailedAt.Equal(t3) {
		t.Fatalf("AuthFailedAt = %v, want %v", b.AuthFailedAt, t3)
	}
	if !b.FullSync.LastAttemptAt.Equal(t1) {
		t.Fatalf("FullSync.LastAttemptAt = %v, want unchanged %v", b.FullSync.LastAttemptAt, t1)
	}
	if !b.OutageSince.Equal(t3) {
		t.Fatalf("OutageSince = %v, want %v", b.OutageSince, t3)
	}

	incidents, err := syncConnector{w.svc}.SourceSyncIncidents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(incidents) != 1 || !incidents[0].Health.FailureSince.Equal(t3) {
		t.Fatalf("incidents = %+v, want 1 incident with FailureSince=%v", incidents, t3)
	}
	notices := connectorwire.SyncNotices(incidents, t4, true)
	if len(notices) != 1 || notices[0].Level != connectorwire.SyncNoticeImportant {
		t.Fatalf("SyncNotices = %+v, want 1 P1 important reconnect notice", notices)
	}

	// Re-authorizing clears AuthFailedAt back to zero.
	w.ua.refresh = nil
	w.adopt(t, larksyncwire.PrimaryBot, "ou_p1", "acc-2", "ref-2", 2*time.Hour)
	if got := w.binding(t, key).AuthFailedAt; !got.IsZero() {
		t.Fatalf("AuthFailedAt after reauth = %v, want zero", got)
	}
}

// End-to-end through larksync.Service: when the caller context is already canceled before refresh,
// accessToken makes zero refresh calls and leaves rt.unsaved nil.
func TestLarkSyncAccessTokenPreCanceledSkipsRefreshAndUnsaved(t *testing.T) {
	w := newServiceWorld(t)
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_precancel", "acc-old", "ref-old", -time.Minute)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := w.svc.accessToken(ctx, key, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("accessToken err = %v, want context.Canceled", err)
	}
	if w.ua.refreshes.Load() != 0 {
		t.Fatalf("ua.Refresh calls = %d, want 0", w.ua.refreshes.Load())
	}
	if rt := w.svc.runtime(key); rt.unsaved != nil {
		t.Fatalf("rt.unsaved = %+v, want nil", rt.unsaved)
	}
}

// End-to-end through larksync.Service: if a binding is deleted while ua.Refresh is in flight,
// saveToken halts on the first errNoBinding attempt without retrying and without caching rt.unsaved.
func TestLarkSyncRefreshBindingRemovedHaltsSaveOnFirstAttempt(t *testing.T) {
	w := newServiceWorld(t)
	ctx := t.Context()
	key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_removed", "acc-old", "ref-old", -time.Minute)

	var readsBeforeSave int
	w.ua.refreshCtx = func(_ context.Context, _ larksyncwire.App, _ string) (larksyncwire.Token, error) {
		if _, err := w.svc.change(ctx, func(st *syncState) error {
			st.bindings = nil
			return nil
		}); err != nil {
			t.Errorf("remove binding mid-refresh: %v", err)
		}
		w.store.mu.Lock()
		readsBeforeSave = w.store.bindingsReads
		w.store.putAttempts = 0
		w.store.mu.Unlock()
		return larksyncwire.Token{
			AccessToken:      "acc-rotated",
			RefreshToken:     "ref-rotated",
			ExpiresAt:        w.now().Add(time.Hour),
			RefreshExpiresAt: w.now().Add(30 * 24 * time.Hour),
		}, nil
	}

	_, err := w.svc.accessToken(ctx, key, "")
	if !errors.Is(err, errNoBinding) {
		t.Fatalf("accessToken err = %v, want errNoBinding", err)
	}
	w.store.mu.Lock()
	saveReads := w.store.bindingsReads - readsBeforeSave
	putAttempts := w.store.putAttempts
	w.store.mu.Unlock()
	if saveReads != 1 {
		t.Fatalf("saveToken binding reads = %d, want 1 (must halt on first errNoBinding without retrying)", saveReads)
	}
	if putAttempts != 0 {
		t.Fatalf("PutSetting attempts = %d, want 0", putAttempts)
	}
	if rt := w.svc.runtime(key); rt.unsaved != nil {
		t.Fatalf("rt.unsaved = %+v, want nil when binding was removed", rt.unsaved)
	}
}

// When a binding is already in HealthNeedsReauth with a numeric Feishu error code and finishRun
// records a context cancellation error, the prior reauth diagnostic is preserved instead of being
// overwritten with "context canceled".
func TestLarkSyncFinishRunPreservesReauthCodeOnContextCancellation(t *testing.T) {
	for _, cancelErr := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cancelErr.Error(), func(t *testing.T) {
			w := newServiceWorld(t)
			ctx := t.Context()
			key, _ := w.adopt(t, larksyncwire.PrimaryBot, "ou_fin", "acc-1", "ref-1", -time.Minute)
			authAt := w.binding(t, key).AuthorizedAt

			const wantErr = "invalid_grant: invalid_grant (code 20073)"
			w.ua.refresh = func(larksyncwire.App, string) (larksyncwire.Token, error) {
				return larksyncwire.Token{}, &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "refresh", Code: 20073, Msg: "invalid_grant (code 20073)"}
			}
			if _, err := w.svc.accessToken(ctx, key, ""); errorKindOf(err) != larksyncwire.ErrKindInvalidGrant {
				t.Fatalf("accessToken err = %v, want invalid_grant", err)
			}

			gone := w.svc.finishRun(ctx, key, larksyncwire.ModeFull, larksyncwire.Result{}, cancelErr, nil, false, 0, 0, authAt, namesRound{})
			if gone {
				t.Fatal("finishRun reported binding gone")
			}
			b := w.binding(t, key)
			if b.Health != larksyncwire.HealthNeedsReauth {
				t.Fatalf("Health = %q, want %q", b.Health, larksyncwire.HealthNeedsReauth)
			}
			if b.LastError != wantErr {
				t.Fatalf("LastError = %q, want preserved %q", b.LastError, wantErr)
			}
		})
	}
}
