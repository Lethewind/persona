//go:build !hub_shard || hub_artifacts

package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/pageruntime"
)

// Page storage and owner sign-in on the publishing origin (#26565).

const (
	pagesOrigin = "https://pages.example.com"
	appOrigin   = "https://app.example.com"
)

type pageStateFixture struct {
	t        *testing.T
	h        *Hub
	srv      *httptest.Server
	store    *db.DB
	ownerTok string
	ownerID  string
	logs     *lockedBuffer
	// fixedAddr pins every request to one client address (the rate-limit test); otherwise each request comes from
	// its own address so the per-address limits stay out of the way.
	fixedAddr string
	requests  atomic.Int64
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newPageStateFixture(t *testing.T) *pageStateFixture {
	t.Helper()
	h, srv, store := newBusHub(t)
	h.cfg.dir = t.TempDir()
	h.cfg.Token = "fixture-master-token"
	h.cfg.PublicURL = appOrigin
	h.cfg.Artifacts = &ArtifactsConfig{PublicOrigin: pagesOrigin}
	h.public.mu.Lock()
	h.public.id = randomToken()
	h.public.mu.Unlock()
	setAdmin(h, AdminConfig{Access: accessAny})
	logs := &lockedBuffer{}
	h.logger = log.New(logs, "", 0)
	raw := "jd_" + randomToken()
	id := "dev_" + randomHex(6)
	if err := store.CreateDeviceToken(t.Context(), db.DeviceToken{ID: id, Name: "browser", Kind: "web", Role: roleFull}, hashToken(raw)); err != nil {
		t.Fatal(err)
	}
	return &pageStateFixture{t: t, h: h, srv: srv, store: store, ownerTok: raw, ownerID: id, logs: logs}
}

func (f *pageStateFixture) do(method, rawURL string, body []byte, hdr map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	f.t.Helper()
	req := httptest.NewRequest(method, rawURL, bytes.NewReader(body))
	req.Host = req.URL.Host
	req.RemoteAddr = f.fixedAddr
	if req.RemoteAddr == "" {
		n := f.requests.Add(1)
		req.RemoteAddr = fmt.Sprintf("[2001:db8:%x:%x::1]:1234", n>>16, n&0xffff)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.srv.Config.Handler.ServeHTTP(w, req)
	return w
}

// api is an owner request with the owner's device token, as the web app sends it.
func (f *pageStateFixture) api(method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	return f.do(method, appOrigin+path, raw, map[string]string{"Authorization": "Bearer " + f.ownerTok, "X-Persona-Client-Protocol": "2", "X-Persona-Min-Hub-Protocol": "1", "Content-Type": "application/json", "Origin": appOrigin})
}

// state is a page runtime request: the custom header, the publishing origin, and the owner cookie when given.
func (f *pageStateFixture) state(method, pathAndQuery string, body []byte, cookie *http.Cookie, extra map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	hdr := map[string]string{"X-Persona-State": "1", "Origin": pagesOrigin}
	if body != nil {
		hdr["Content-Type"] = "application/json"
	}
	for k, v := range extra {
		if v == "" {
			delete(hdr, k)
		} else {
			hdr[k] = v
		}
	}
	var cookies []*http.Cookie
	if cookie != nil {
		cookies = append(cookies, cookie)
	}
	return f.do(method, pagesOrigin+pathAndQuery, body, hdr, cookies...)
}

type publishedTestPage struct {
	id, token string
	rev       int64
}

func (p publishedTestPage) path(rel string) string { return "/s/" + p.token + "/" + rel }

func (f *pageStateFixture) publish(files map[string]string) publishedTestPage {
	f.t.Helper()
	type file struct {
		Path        string `json:"path"`
		ContentText string `json:"content_text"`
	}
	var list []file
	for p, c := range files {
		list = append(list, file{Path: p, ContentText: c})
	}
	res := f.api(http.MethodPost, "/api/v1/artifact-drafts?title=Tracker&network=standard", map[string]any{"title": "Tracker", "network_level": "standard", "files": list})
	if res.Code != http.StatusCreated {
		f.t.Fatalf("create draft = %d %s", res.Code, res.Body.String())
	}
	var draft struct {
		Draft struct {
			DraftID       string `json:"draft_id"`
			Revision      int64  `json:"revision"`
			ContentSHA256 string `json:"content_sha256"`
		} `json:"draft"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &draft)
	pub := f.api(http.MethodPost, "/api/v1/artifact-drafts/"+draft.Draft.DraftID+"/publish", map[string]any{
		"expected_revision": draft.Draft.Revision, "content_sha256": draft.Draft.ContentSHA256, "confirmed": true, "expires_in_days": 7,
	})
	if pub.Code != http.StatusOK {
		f.t.Fatalf("publish = %d %s", pub.Code, pub.Body.String())
	}
	return f.pageFrom(pub)
}

func (f *pageStateFixture) pageFrom(res *httptest.ResponseRecorder) publishedTestPage {
	f.t.Helper()
	var out struct {
		Artifact struct {
			ArtifactID string `json:"artifact_id"`
			Revision   int64  `json:"revision"`
			URL        string `json:"url"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return publishedTestPage{id: out.Artifact.ArtifactID, rev: out.Artifact.Revision, token: strings.Trim(strings.TrimPrefix(out.Artifact.URL, pagesOrigin+"/s/"), "/")}
}

type ownerSessionOut struct {
	PublicURL      string    `json:"public_url"`
	ClaimURL       string    `json:"claim_url"`
	ClaimExpiresAt time.Time `json:"claim_expires_at"`
}

func (f *pageStateFixture) mint(body map[string]any) (ownerSessionOut, *httptest.ResponseRecorder) {
	f.t.Helper()
	res := f.api(http.MethodPost, "/api/v1/artifacts/owner-session", body)
	var out ownerSessionOut
	_ = json.Unmarshal(res.Body.Bytes(), &out)
	return out, res
}

func ownerCookieOf(res *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range res.Result().Cookies() {
		if c.Name == artifactrules.OwnerCookie {
			return c
		}
	}
	return nil
}

func (f *pageStateFixture) signIn(page publishedTestPage) *http.Cookie {
	f.t.Helper()
	out, res := f.mint(map[string]any{"artifact_id": page.id})
	if res.Code != http.StatusOK {
		f.t.Fatalf("owner-session = %d %s", res.Code, res.Body.String())
	}
	claim := f.do(http.MethodGet, out.ClaimURL, nil, map[string]string{"Sec-Fetch-Dest": "document"})
	c := ownerCookieOf(claim)
	if claim.Code != http.StatusSeeOther || c == nil {
		f.t.Fatalf("claim = %d cookie=%v", claim.Code, c)
	}
	return &http.Cookie{Name: c.Name, Value: c.Value}
}

func (f *pageStateFixture) mode(page publishedTestPage, cookie *http.Cookie) map[string]any {
	f.t.Helper()
	res := f.state(http.MethodGet, page.path("__state/_session"), nil, cookie, nil)
	if res.Code != http.StatusOK {
		f.t.Fatalf("_session = %d %s", res.Code, res.Body.String())
	}
	var out map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &out)
	return out
}

func decodeJSON(t *testing.T, res *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", res.Body.String(), err)
	}
	return out
}

func TestArtifactOwnerSignInClaimAndRevocation(t *testing.T) {
	f := newPageStateFixture(t)
	page := f.publish(map[string]string{"index.html": "<!doctype html><html><head></head><body>hi</body></html>"})

	// Opening from Persona: a claim link on the publishing origin, valid for 60 seconds.
	out, res := f.mint(map[string]any{"artifact_id": page.id})
	if res.Code != http.StatusOK || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("owner-session = %d %s", res.Code, res.Body.String())
	}
	if out.PublicURL != pagesOrigin+"/s/"+page.token+"/" || !strings.HasPrefix(out.ClaimURL, pagesOrigin+"/s/"+page.token+"/__persona/claim?c=") ||
		out.ClaimExpiresAt.Sub(time.Now()) > 61*time.Second || out.ClaimExpiresAt.Sub(time.Now()) < 50*time.Second {
		t.Fatalf("owner-session = %+v", out)
	}
	// A link preview's fetch or a prefetch never uses the code up.
	for _, hdr := range []map[string]string{nil, {"Sec-Fetch-Dest": "image"}, {"Sec-Fetch-Dest": "document", "Sec-Purpose": "prefetch"}} {
		r := f.do(http.MethodGet, out.ClaimURL, nil, hdr)
		if r.Code != http.StatusSeeOther || r.Header().Get("Location") != "/s/"+page.token+"/" || ownerCookieOf(r) != nil {
			t.Fatalf("claim with %v = %d %s cookie=%v", hdr, r.Code, r.Header().Get("Location"), ownerCookieOf(r))
		}
	}
	claim := f.do(http.MethodGet, out.ClaimURL, nil, map[string]string{"Sec-Fetch-Dest": "document", "User-Agent": "TestBrowser/1"})
	c := ownerCookieOf(claim)
	if claim.Code != http.StatusSeeOther || claim.Header().Get("Location") != "/s/"+page.token+"/" || c == nil {
		t.Fatalf("claim = %d %v cookie=%v", claim.Code, claim.Header(), c)
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" || c.MaxAge != 30*24*3600 || len(c.Value) != 43 {
		t.Fatalf("owner cookie = %+v", c)
	}
	if claim.Header().Get("Cache-Control") != "no-store" || claim.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("claim headers = %v", claim.Header())
	}
	owner := &http.Cookie{Name: c.Name, Value: c.Value}
	if m := f.mode(page, owner); m["mode"] != "owner" || m["canWriteMine"] != true || m["canWritePublic"] != true {
		t.Fatalf("owner _session = %v", m)
	}
	if m := f.mode(page, nil); m["mode"] != "visitor" || m["canWriteMine"] != false {
		t.Fatalf("visitor _session = %v", m)
	}
	// A replayed code signs nobody in.
	if r := f.do(http.MethodGet, out.ClaimURL, nil, map[string]string{"Sec-Fetch-Dest": "document"}); ownerCookieOf(r) != nil || r.Code != http.StatusSeeOther {
		t.Fatalf("replayed claim = %d cookie=%v", r.Code, ownerCookieOf(r))
	}
	// An expired code does not either.
	stale, _ := f.mint(map[string]any{"artifact_id": page.id})
	staleCode, _ := url.ParseQuery(strings.SplitN(stale.ClaimURL, "?", 2)[1])
	var one int
	if err := f.store.QueryRow(t.Context(), `UPDATE published_artifact_owner_sessions SET claim_expires_at = now() - interval '1 second' WHERE claim_code_hash = $1 RETURNING 1`, hashToken(staleCode.Get("c"))).Scan(&one); err != nil {
		t.Fatal(err)
	}
	if r := f.do(http.MethodGet, stale.ClaimURL, nil, map[string]string{"Sec-Fetch-Dest": "document"}); ownerCookieOf(r) != nil {
		t.Fatal("expired claim set a cookie")
	}

	// Signing in from the page: login sends the owner to the web app, which mints with return_to.
	login := f.do(http.MethodGet, pagesOrigin+page.path("__persona/login?return_to="+url.QueryEscape(page.path("notes.html?tab=2"))), nil, nil)
	if login.Code != http.StatusFound || login.Header().Get("Location") != appOrigin+"/artifacts/sign-in?return_to="+url.QueryEscape(page.path("notes.html?tab=2")) {
		t.Fatalf("login = %d %q", login.Code, login.Header().Get("Location"))
	}
	if bad := f.do(http.MethodGet, pagesOrigin+page.path("__persona/login?return_to="+url.QueryEscape("https://evil.example.com/")), nil, nil); bad.Header().Get("Location") != appOrigin+"/artifacts/sign-in?return_to="+url.QueryEscape(page.path("")) {
		t.Fatalf("login with a foreign return_to = %q", bad.Header().Get("Location"))
	}
	for raw, want := range map[string]string{
		page.path("notes.html?tab=2"):             page.path("notes.html?tab=2"),
		page.path("a/../../x"):                    page.path(""),
		page.path("__persona/logout"):             page.path(""),
		page.path("__state/mine/item?key=") + "x": page.path(""),
		"/s/" + page.token + "//evil":             page.path(""),
	} {
		got, res := f.mint(map[string]any{"return_to": raw})
		if res.Code != http.StatusOK {
			t.Fatalf("owner-session %q = %d %s", raw, res.Code, res.Body.String())
		}
		r := f.do(http.MethodGet, got.ClaimURL, nil, map[string]string{"Sec-Fetch-Dest": "document"})
		if r.Header().Get("Location") != want {
			t.Fatalf("return_to %q landed on %q, want %q", raw, r.Header().Get("Location"), want)
		}
	}
	// Only the owner's own online pages: another token, a malformed one or both fields at once are refused.
	for _, body := range []map[string]any{
		{"return_to": "/s/" + strings.Repeat("A", 43) + "/"},
		{"return_to": "https://pages.example.com/s/" + page.token + "/"},
		{"artifact_id": "art_missing"},
	} {
		if _, res := f.mint(body); res.Code != http.StatusNotFound {
			t.Fatalf("owner-session %v = %d, want 404", body, res.Code)
		}
	}
	if _, res := f.mint(map[string]any{"artifact_id": page.id, "return_to": page.path("")}); res.Code != http.StatusBadRequest {
		t.Fatalf("owner-session with both fields = %d", res.Code)
	}

	// Sliding expiry: after more than an hour the same session id is sent again for another 30 days.
	if err := f.store.QueryRow(t.Context(), `UPDATE published_artifact_owner_sessions SET expires_at = now() + interval '29 days' WHERE cookie_sid_hash = $1 RETURNING 1`, hashToken(owner.Value)).Scan(&one); err != nil {
		t.Fatal(err)
	}
	renew := f.state(http.MethodGet, page.path("__state/_session"), nil, owner, nil)
	if rc := ownerCookieOf(renew); rc == nil || rc.Value != owner.Value || rc.MaxAge != 30*24*3600 {
		t.Fatalf("renewed cookie = %+v", rc)
	}
	if again := f.state(http.MethodGet, page.path("__state/_session"), nil, owner, nil); ownerCookieOf(again) != nil {
		t.Fatal("cookie re-sent before an hour passed")
	}

	// Signing out of this browser.
	logout := f.state(http.MethodPost, page.path("__persona/logout"), nil, owner, nil)
	if logout.Code != http.StatusOK || ownerCookieOf(logout) == nil || ownerCookieOf(logout).MaxAge >= 0 {
		t.Fatalf("logout = %d cookie=%+v", logout.Code, ownerCookieOf(logout))
	}
	if m := f.mode(page, owner); m["mode"] != "visitor" {
		t.Fatalf("after logout = %v", m)
	}
	// Signing out everywhere.
	a, b := f.signIn(page), f.signIn(page)
	if res := f.api(http.MethodPost, "/api/v1/artifacts/owner-sessions/revoke-all", nil); res.Code != http.StatusOK || decodeJSON(t, res)["revoked"].(float64) < 2 {
		t.Fatalf("revoke-all = %d %s", res.Code, res.Body.String())
	}
	for _, c := range []*http.Cookie{a, b} {
		res := f.state(http.MethodGet, page.path("__state/_session"), nil, c, nil)
		if decodeJSON(t, res)["mode"] != "visitor" || ownerCookieOf(res) == nil || ownerCookieOf(res).MaxAge >= 0 {
			t.Fatalf("session after revoke-all = %s cookie=%+v", res.Body.String(), ownerCookieOf(res))
		}
	}
	// Removing the device that signed the browser in ends its session at the next request.
	c3 := f.signIn(page)
	if ok, err := f.store.RevokeDeviceToken(t.Context(), f.ownerID); !ok || err != nil {
		t.Fatalf("revoke device = %v %v", ok, err)
	}
	if m := f.mode(page, c3); m["mode"] != "visitor" {
		t.Fatalf("session of a removed device = %v", m)
	}

	// Neither the code, the cookie nor the token reaches the request log.
	for _, secret := range []string{staleCode.Get("c"), owner.Value, page.token} {
		if strings.Contains(f.logs.String(), secret) {
			t.Fatalf("log contains a secret: %s", f.logs.String())
		}
	}
}

func TestArtifactStatePageAPI(t *testing.T) {
	f := newPageStateFixture(t)
	f.h.cfg.Artifacts.Limits = ArtifactsLimitsConfig{MaxStateValueBytes: 64, MaxStateKeysPerPage: 4}
	page := f.publish(map[string]string{"index.html": "<html><body>tracker</body></html>"})
	owner := f.signIn(page)
	item := func(scope, key string) string {
		return page.path("__state/" + scope + "/item?key=" + url.QueryEscape(key))
	}
	put := func(scope, key, body string, c *http.Cookie, extra map[string]string) *httptest.ResponseRecorder {
		return f.state(http.MethodPut, item(scope, key), []byte(body), c, extra)
	}

	// Create only if absent, then a conflict that carries the latest value.
	res := put("mine", "todos", `{"value":[{"t":"milk","b":1,"a":2}]}`, owner, map[string]string{"If-Match": `"0"`})
	if res.Code != http.StatusOK || res.Header().Get("ETag") != `"1"` || res.Header().Get("Cache-Control") != "no-store" || res.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("create = %d %v %s", res.Code, res.Header(), res.Body.String())
	}
	got := decodeJSON(t, res)
	if got["key"] != "todos" || got["scope"] != "mine" || got["rev"].(float64) != 1 || got["updated_at"] == nil || got["bytes"].(float64) != float64(len(`[{"t":"milk","b":1,"a":2}]`)) {
		t.Fatalf("created item = %v", got)
	}
	if !strings.Contains(res.Body.String(), `"value":[{"t":"milk","b":1,"a":2}]`) {
		t.Fatalf("value order changed: %s", res.Body.String())
	}
	res = put("mine", "todos", `{"value":1}`, owner, map[string]string{"If-Match": `"0"`})
	if res.Code != http.StatusConflict || decodeJSON(t, res)["code"] != "CONFLICT" || !strings.Contains(res.Body.String(), `"current":{"key":"todos"`) {
		t.Fatalf("conflict = %d %s", res.Code, res.Body.String())
	}
	if res = put("mine", "todos", `{"value":["eggs"]}`, owner, map[string]string{"If-Match": `"1"`}); res.Code != http.StatusOK || res.Header().Get("ETag") != `"2"` {
		t.Fatalf("matching write = %d %s", res.Code, res.Body.String())
	}
	if res = put("public-read", "notice", `{"value":"open on Monday"}`, owner, nil); res.Code != http.StatusOK {
		t.Fatalf("public write = %d %s", res.Code, res.Body.String())
	}

	// Reads.
	if res = f.state(http.MethodGet, item("mine", "todos"), nil, owner, nil); res.Code != http.StatusOK || res.Header().Get("ETag") != `"2"` || !strings.Contains(res.Body.String(), `"value":["eggs"]`) {
		t.Fatalf("get = %d %s", res.Code, res.Body.String())
	}
	if res = f.state(http.MethodGet, item("mine", "nothing"), nil, owner, nil); res.Code != http.StatusOK || strings.TrimSpace(res.Body.String()) != "null" {
		t.Fatalf("missing key = %d %q", res.Code, res.Body.String())
	}
	res = f.state(http.MethodGet, page.path("__state/mine/list?limit=1"), nil, owner, nil)
	list := decodeJSON(t, res)
	if res.Code != http.StatusOK || len(list["items"].([]any)) != 1 || list["next_cursor"] != nil {
		t.Fatalf("list = %d %s", res.Code, res.Body.String())
	}
	put("mine", "todos2", `{"value":1}`, owner, nil)
	res = f.state(http.MethodGet, page.path("__state/mine/list?limit=1"), nil, owner, nil)
	cursor, _ := decodeJSON(t, res)["next_cursor"].(string)
	res = f.state(http.MethodGet, page.path("__state/mine/list?include_values=1&cursor="+cursor), nil, owner, nil)
	if !strings.Contains(res.Body.String(), `"key":"todos2"`) || !strings.Contains(res.Body.String(), `"value":1`) || strings.Contains(res.Body.String(), `"key":"todos"`) {
		t.Fatalf("second page = %s", res.Body.String())
	}
	res = f.state(http.MethodPost, page.path("__state/mine/batch-get"), []byte(`{"keys":["todos","nope"]}`), owner, nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"todos":{"key":"todos"`) || strings.Contains(res.Body.String(), "nope") {
		t.Fatalf("batch-get = %d %s", res.Code, res.Body.String())
	}
	res = f.state(http.MethodGet, page.path("__state/_quota"), nil, owner, nil)
	if q := decodeJSON(t, res); res.Code != http.StatusOK || q["used_keys"].(float64) != 3 || q["max_keys"].(float64) != 4 || q["max_value_bytes"].(float64) != 64 {
		t.Fatalf("quota = %d %s", res.Code, res.Body.String())
	}

	// Visitors read public data only and write nothing.
	if res = f.state(http.MethodGet, item("public-read", "notice"), nil, nil, nil); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "open on Monday") {
		t.Fatalf("visitor public read = %d %s", res.Code, res.Body.String())
	}
	for _, r := range []*httptest.ResponseRecorder{
		f.state(http.MethodGet, item("mine", "todos"), nil, nil, nil),
		f.state(http.MethodGet, page.path("__state/mine/list"), nil, nil, nil),
		f.state(http.MethodGet, page.path("__state/_quota"), nil, nil, nil),
		put("public-read", "notice", `{"value":"hacked"}`, nil, nil),
		f.state(http.MethodDelete, item("public-read", "notice"), nil, nil, nil),
	} {
		if r.Code != http.StatusUnauthorized || decodeJSON(t, r)["code"] != "OWNER_REQUIRED" {
			t.Fatalf("visitor = %d %s", r.Code, r.Body.String())
		}
	}

	// Bad input and quotas.
	for name, r := range map[string]*httptest.ResponseRecorder{
		"key":       f.state(http.MethodGet, page.path("__state/mine/item?key=a..b"), nil, owner, nil),
		"no key":    f.state(http.MethodGet, page.path("__state/mine/item"), nil, owner, nil),
		"scope":     f.state(http.MethodGet, page.path("__state/shared/item?key=a"), nil, owner, nil),
		"value":     put("mine", "x", `{"value":}`, owner, nil),
		"no value":  put("mine", "x", `{}`, owner, nil),
		"form":      put("mine", "x", `{"value":1}`, owner, map[string]string{"Content-Type": "text/plain"}),
		"if-match":  put("mine", "x", `{"value":1}`, owner, map[string]string{"If-Match": "abc"}),
		"too large": put("mine", "x", `{"value":"`+strings.Repeat("x", 70)+`"}`, owner, nil),
	} {
		want := map[string]int{"too large": http.StatusRequestEntityTooLarge}[name]
		if want == 0 {
			want = http.StatusBadRequest
		}
		if r.Code != want {
			t.Fatalf("%s = %d %s", name, r.Code, r.Body.String())
		}
	}
	put("mine", "k4", `{"value":4}`, owner, nil)
	if res = put("mine", "k5", `{"value":5}`, owner, nil); res.Code != http.StatusConflict || decodeJSON(t, res)["code"] != "QUOTA_EXCEEDED" {
		t.Fatalf("keys quota = %d %s", res.Code, res.Body.String())
	}

	// The read-only lock: the page reports it and its writes are refused; the owner's app still reads and deletes.
	patch := f.api(http.MethodPatch, "/api/v1/artifacts/"+page.id, map[string]any{"expected_revision": page.rev, "owner_state_locked": true})
	if patch.Code != http.StatusOK || !strings.Contains(patch.Body.String(), `"owner_state_locked":true`) {
		t.Fatalf("lock = %d %s", patch.Code, patch.Body.String())
	}
	if m := f.mode(page, owner); m["canWriteMine"] != false || m["canWritePublic"] != false || m["mode"] != "owner" {
		t.Fatalf("locked _session = %v", m)
	}
	if res = put("mine", "todos", `{"value":[]}`, owner, nil); res.Code != http.StatusForbidden || decodeJSON(t, res)["code"] != "STATE_LOCKED" {
		t.Fatalf("locked write = %d %s", res.Code, res.Body.String())
	}

	// The owner's data panel.
	res = f.api(http.MethodGet, "/api/v1/artifacts/"+page.id+"/state?scope=mine&include_values=1", nil)
	panel := decodeJSON(t, res)
	if res.Code != http.StatusOK || panel["locked"] != true || len(panel["items"].([]any)) != 3 || !strings.Contains(res.Body.String(), `"updated_by":"owner_page"`) ||
		panel["usage"].(map[string]any)["mine_keys"].(float64) != 3 || panel["limits"].(map[string]any)["max_page_keys"].(float64) != 4 {
		t.Fatalf("panel list = %d %s", res.Code, res.Body.String())
	}
	if res = f.api(http.MethodGet, "/api/v1/artifacts/"+page.id+"/state/item?scope=public-read&key=notice", nil); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"item":{"key":"notice"`) {
		t.Fatalf("panel item = %d %s", res.Code, res.Body.String())
	}
	if res = f.api(http.MethodDelete, "/api/v1/artifacts/"+page.id+"/state/item?scope=mine&key=k4", nil); res.Code != http.StatusOK || decodeJSON(t, res)["deleted"] != true {
		t.Fatalf("panel delete while locked = %d %s", res.Code, res.Body.String())
	}
	res = f.api(http.MethodGet, "/api/v1/artifacts/"+page.id+"/state/export?scope=all", nil)
	export := decodeJSON(t, res)
	if res.Code != http.StatusOK || export["format"] != "persona.artifact.state.v1" || export["title"] != "Tracker" || !strings.HasPrefix(res.Header().Get("Content-Disposition"), "attachment;") ||
		strings.Contains(res.Body.String(), page.token) || strings.Contains(res.Body.String(), owner.Value) {
		t.Fatalf("export = %d %s", res.Code, res.Body.String())
	}
	if scopes := export["scopes"].(map[string]any); len(scopes["mine"].(map[string]any)) != 2 || len(scopes["public-read"].(map[string]any)) != 1 {
		t.Fatalf("export scopes = %v", scopes)
	}
	res = f.api(http.MethodGet, "/api/v1/artifacts", nil)
	if !strings.Contains(res.Body.String(), `"state_key_count":3`) || !strings.Contains(res.Body.String(), `"owner_state_locked":true`) {
		t.Fatalf("artifact list = %s", res.Body.String())
	}
	if res = f.api(http.MethodDelete, "/api/v1/artifacts/"+page.id+"/state?scope=mine", nil); res.Code != http.StatusOK || decodeJSON(t, res)["deleted"].(float64) != 2 {
		t.Fatalf("clear mine = %d %s", res.Code, res.Body.String())
	}
	if res = f.api(http.MethodDelete, "/api/v1/artifacts/"+page.id+"/state", nil); res.Code != http.StatusOK || decodeJSON(t, res)["deleted"].(float64) != 1 {
		t.Fatalf("clear all = %d %s", res.Code, res.Body.String())
	}
	if res = f.api(http.MethodGet, "/api/v1/artifacts/art_missing/state", nil); res.Code != http.StatusNotFound {
		t.Fatalf("panel of an unknown page = %d", res.Code)
	}
	if strings.Contains(f.logs.String(), "todos") || strings.Contains(f.logs.String(), "eggs") || strings.Contains(f.logs.String(), owner.Value) {
		t.Fatalf("log shows keys, values or the cookie: %s", f.logs.String())
	}
}

func TestArtifactStateCSRFAndDispatcher(t *testing.T) {
	f := newPageStateFixture(t)
	page := f.publish(map[string]string{"index.html": "<html><body>x</body></html>", "app.js": "1"})
	owner := f.signIn(page)
	item := page.path("__state/mine/item?key=a")

	// The custom header on every __state request, and the publishing origin on every write.
	for name, r := range map[string]*httptest.ResponseRecorder{
		"no header read":    f.state(http.MethodGet, page.path("__state/_session"), nil, owner, map[string]string{"X-Persona-State": ""}),
		"no header write":   f.state(http.MethodPut, item, []byte(`{"value":1}`), owner, map[string]string{"X-Persona-State": ""}),
		"cross-site":        f.state(http.MethodPut, item, []byte(`{"value":1}`), owner, map[string]string{"Origin": "https://evil.example.com"}),
		"opaque origin":     f.state(http.MethodPut, item, []byte(`{"value":1}`), owner, map[string]string{"Origin": "null"}),
		"no origin":         f.state(http.MethodDelete, item, nil, owner, map[string]string{"Origin": ""}),
		"app origin":        f.state(http.MethodPut, item, []byte(`{"value":1}`), owner, map[string]string{"Origin": appOrigin}),
		"logout cross-site": f.state(http.MethodPost, page.path("__persona/logout"), nil, owner, map[string]string{"Origin": "https://evil.example.com"}),
	} {
		if r.Code != http.StatusForbidden || decodeJSON(t, r)["code"] != "FORBIDDEN" {
			t.Fatalf("%s = %d %s", name, r.Code, r.Body.String())
		}
	}
	if m := f.mode(page, owner); m["mode"] != "owner" {
		t.Fatalf("refused logout signed the owner out: %v", m)
	}
	// Two owner cookies (one tossed in by someone else) fail closed; another cookie alongside does not matter.
	if m := f.mode(page, nil); m["mode"] != "visitor" {
		t.Fatal(m)
	}
	two := f.do(http.MethodGet, pagesOrigin+page.path("__state/_session"), nil, map[string]string{"X-Persona-State": "1", "Cookie": owner.Name + "=" + owner.Value + "; " + owner.Name + "=" + strings.Repeat("B", 43)})
	if decodeJSON(t, two)["mode"] != "visitor" {
		t.Fatalf("duplicate owner cookies = %s", two.Body.String())
	}
	other := f.do(http.MethodGet, pagesOrigin+page.path("__state/_session"), nil, map[string]string{"X-Persona-State": "1", "Cookie": "todos=1; " + owner.Name + "=" + owner.Value + "; theme=dark"})
	if decodeJSON(t, other)["mode"] != "owner" {
		t.Fatalf("owner cookie among page cookies = %s", other.Body.String())
	}
	if dev := f.state(http.MethodGet, page.path("__state/_session"), nil, &http.Cookie{Name: artifactrules.DevOwnerCookie, Value: owner.Value}, nil); decodeJSON(t, dev)["mode"] != "visitor" {
		t.Fatalf("the plain-HTTP cookie name on HTTPS = %s", dev.Body.String())
	}

	// Methods: writes only on __state and the sign-out; everything else is a uniform 404.
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, page.path("")},
		{http.MethodPut, page.path("app.js")},
		{http.MethodPost, page.path("__persona/login")},
		{http.MethodPatch, page.path("__state/mine/item?key=a")},
		{http.MethodPost, page.path("__state/mine/item?key=a")},
		{http.MethodGet, page.path("__persona/logout")},
		{http.MethodGet, page.path("__persona/other")},
		{http.MethodGet, page.path("__state/mine/other")},
	} {
		r := f.state(tc.method, tc.path, nil, owner, nil)
		if r.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d %s", tc.method, tc.path, r.Code, r.Body.String())
		}
	}
	// A Service Worker script fetch always fails, so a page cannot outlive being taken offline.
	if r := f.do(http.MethodGet, pagesOrigin+page.path("app.js"), nil, map[string]string{"Service-Worker": "script"}); r.Code != http.StatusNotFound {
		t.Fatalf("service worker script = %d", r.Code)
	}
	// The page itself: a real origin, the same response headers as before.
	r := f.do(http.MethodGet, pagesOrigin+page.path(""), nil, nil, owner)
	if r.Code != http.StatusOK || !strings.Contains(r.Header().Get("Content-Security-Policy"), "sandbox allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox allow-modals") ||
		r.Header().Get("X-Frame-Options") != "DENY" || r.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" || r.Header().Get("Set-Cookie") != "" {
		t.Fatalf("page = %d %v", r.Code, r.Header())
	}
	// __state never answers with CORS headers, and every response is no-store.
	if r := f.state(http.MethodGet, page.path("__state/_session"), nil, nil, map[string]string{"Origin": "https://evil.example.com"}); r.Header().Get("Access-Control-Allow-Origin") != "" || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("__state headers = %v", r.Header())
	}
	// The platform routes are never served on the app's host.
	if r := f.do(http.MethodGet, appOrigin+"/api/public/artifacts/site/"+page.token+"/__state/_session", nil, map[string]string{"X-Persona-State": "1"}); r.Code != http.StatusNotFound {
		t.Fatalf("__state on the app host = %d", r.Code)
	}
}

func TestArtifactStateFollowsPageLifecycleAndPreviewIsolation(t *testing.T) {
	f := newPageStateFixture(t)
	page := f.publish(map[string]string{"index.html": "<html><body>x</body></html>"})
	owner := f.signIn(page)
	if r := f.state(http.MethodPut, page.path("__state/mine/item?key=todos"), []byte(`{"value":[1]}`), owner, nil); r.Code != http.StatusOK {
		t.Fatal(r.Body.String())
	}
	readsBack := func(p publishedTestPage) int {
		return f.state(http.MethodGet, p.path("__state/mine/item?key=todos"), nil, owner, nil).Code
	}

	// Taken offline: the page and its storage are gone for everyone; the owner's panel still has the data.
	revoke := f.api(http.MethodDelete, "/api/v1/artifacts/"+page.id, map[string]any{"expected_revision": page.rev})
	if revoke.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", revoke.Code, revoke.Body.String())
	}
	if code := readsBack(page); code != http.StatusNotFound {
		t.Fatalf("__state of an offline page = %d", code)
	}
	if r := f.state(http.MethodGet, page.path("__state/_session"), nil, owner, nil); r.Code != http.StatusNotFound || decodeJSON(t, r)["code"] != "NOT_FOUND" {
		t.Fatalf("_session of an offline page = %d %s", r.Code, r.Body.String())
	}
	if r := f.api(http.MethodGet, "/api/v1/artifacts/"+page.id+"/state", nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"key":"todos"`) {
		t.Fatalf("panel of an offline page = %d %s", r.Code, r.Body.String())
	}
	// Republished under a new link: same data, and the same browser is still the owner.
	rev := f.pageFrom(revoke).rev
	re := f.api(http.MethodPost, "/api/v1/artifacts/"+page.id+"/republish", map[string]any{"expected_revision": rev})
	if re.Code != http.StatusOK {
		t.Fatalf("republish = %d %s", re.Code, re.Body.String())
	}
	moved := f.pageFrom(re)
	if moved.token == page.token || readsBack(moved) != http.StatusOK || f.mode(moved, owner)["mode"] != "owner" {
		t.Fatalf("after republish token=%v code=%d", moved.token == page.token, readsBack(moved))
	}
	// Expired and globally paused pages answer 404 too.
	var one int
	if err := f.store.QueryRow(t.Context(), `UPDATE published_artifacts SET expires_at = now() - interval '1 minute' WHERE artifact_id = $1 RETURNING 1`, page.id).Scan(&one); err != nil {
		t.Fatal(err)
	}
	if code := readsBack(moved); code != http.StatusNotFound {
		t.Fatalf("expired page = %d", code)
	}
	if err := f.store.QueryRow(t.Context(), `UPDATE published_artifacts SET expires_at = NULL WHERE artifact_id = $1 RETURNING 1`, page.id).Scan(&one); err != nil {
		t.Fatal(err)
	}
	f.h.artifacts.paused.Store(true)
	if code := readsBack(moved); code != http.StatusNotFound {
		t.Fatalf("paused = %d", code)
	}
	f.h.artifacts.paused.Store(false)
	if code := readsBack(moved); code != http.StatusOK {
		t.Fatalf("after pause = %d", code)
	}

	// A preview of the page has its own temporary data and never sees or changes the page's.
	prev := f.api(http.MethodPost, "/api/v1/artifacts/"+page.id+"/preview-token", nil)
	var prevOut struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(prev.Body.Bytes(), &prevOut)
	pp := strings.TrimPrefix(prevOut.PreviewURL, pagesOrigin)
	if r := f.state(http.MethodGet, pp+"__state/_session", nil, nil, nil); r.Code != http.StatusOK || decodeJSON(t, r)["mode"] != "preview" {
		t.Fatalf("preview _session = %d %s", r.Code, r.Body.String())
	}
	if r := f.state(http.MethodGet, pp+"__state/mine/item?key=todos", nil, nil, nil); strings.TrimSpace(r.Body.String()) != "null" {
		t.Fatalf("preview sees page data: %s", r.Body.String())
	}
	if r := f.state(http.MethodPut, pp+"__state/mine/item?key=todos", []byte(`{"value":"preview"}`), nil, nil); r.Code != http.StatusOK {
		t.Fatalf("preview write = %d %s", r.Code, r.Body.String())
	}
	if r := f.state(http.MethodGet, pp+"__state/_quota", nil, nil, nil); decodeJSON(t, r)["max_keys"].(float64) != 200 {
		t.Fatalf("preview quota = %s", r.Body.String())
	}
	if r := f.state(http.MethodGet, moved.path("__state/mine/item?key=todos"), nil, owner, nil); !strings.Contains(r.Body.String(), `"value":[1]`) {
		t.Fatalf("a preview write changed the page: %s", r.Body.String())
	}
	if r := f.do(http.MethodGet, pagesOrigin+pp+"__persona/login", nil, nil); r.Code != http.StatusNotFound {
		t.Fatalf("preview sign-in = %d", r.Code)
	}

	// Permanent deletion takes the data with the page.
	revoke = f.api(http.MethodDelete, "/api/v1/artifacts/"+page.id, map[string]any{"expected_revision": moved.rev})
	del := f.api(http.MethodPost, "/api/v1/artifacts/"+page.id+"/permanent-delete", map[string]any{"expected_revision": f.pageFrom(revoke).rev})
	if del.Code != http.StatusOK {
		t.Fatalf("permanent delete = %d %s", del.Code, del.Body.String())
	}
	var left int
	if err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM published_artifact_state WHERE artifact_id = $1`, page.id).Scan(&left); err != nil || left != 0 {
		t.Fatalf("data left after permanent deletion = %d %v", left, err)
	}
	if r := f.api(http.MethodGet, "/api/v1/artifacts/"+page.id+"/state", nil); r.Code != http.StatusNotFound {
		t.Fatalf("panel after permanent deletion = %d", r.Code)
	}
}

func TestArtifactStateRateLimits(t *testing.T) {
	f := newPageStateFixture(t)
	page := f.publish(map[string]string{"index.html": "<html></html>"})
	owner := f.signIn(page)
	f.fixedAddr = "198.51.100.7:1234"
	var limited *httptest.ResponseRecorder
	for range 40 {
		r := f.state(http.MethodGet, page.path("__state/public-read/item?key=a"), nil, nil, nil)
		if r.Code == http.StatusTooManyRequests {
			limited = r
			break
		}
	}
	if limited == nil || limited.Header().Get("Retry-After") == "" || decodeJSON(t, limited)["code"] != "RATE_LIMITED" || decodeJSON(t, limited)["retry_after"].(float64) < 1 {
		t.Fatalf("anonymous reads were not limited: %v", limited)
	}
	// The owner has a bucket of their own.
	if r := f.state(http.MethodGet, page.path("__state/mine/item?key=a"), nil, owner, nil); r.Code != http.StatusOK {
		t.Fatalf("owner after visitors were limited = %d", r.Code)
	}
	// Sign-in and claim from one address are limited (10 at once).
	seen := false
	for range 15 {
		if f.do(http.MethodGet, pagesOrigin+page.path("__persona/login"), nil, nil).Code == http.StatusTooManyRequests {
			seen = true
			break
		}
	}
	if !seen {
		t.Fatal("sign-in was not limited")
	}
}

func TestArtifactRuntimeInjection(t *testing.T) {
	// The pure head-insertion table lives in artifactrules/inject_test.go; this test covers the served pages.
	f := newPageStateFixture(t)
	page := f.publish(map[string]string{
		"index.html":    "<!doctype html><html><head><title>t</title></head><body></body></html>",
		"sub/page.html": "<p>no head</p>",
		"app.js":        "console.log('<head>')",
		"data.json":     `{"a":"<head>"}`,
		"notes/b.htm":   "<html><head></head></html>",
	})
	want := pageruntime.InlineScript(pageruntime.Namespace(page.id), "/s/"+page.token+"/", false)
	if !strings.HasPrefix(want, "<script>") || !strings.Contains(want, `"/s/`+page.token+`/"`) {
		t.Fatalf("runtime script = %.200q", want)
	}
	for rel, expect := range map[string]string{
		"":              "<!doctype html><html><head>" + want + "<title>t</title>",
		"sub/page.html": want + "<p>no head</p>",
		"notes/b.htm":   "<html><head>" + want + "</head></html>",
		"app.js":        "console.log('<head>')",
		"data.json":     `{"a":"<head>"}`,
	} {
		body := f.do(http.MethodGet, pagesOrigin+page.path(rel), nil, nil).Body.String()
		if !strings.HasPrefix(body, expect) || strings.Count(body, want) > 1 {
			t.Errorf("%q served %.300q, want it to start with %.300q", rel, body, expect)
		}
	}
	prev := f.api(http.MethodPost, "/api/v1/artifacts/"+page.id+"/preview-token", nil)
	var prevOut struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(prev.Body.Bytes(), &prevOut)
	body := f.do(http.MethodGet, prevOut.PreviewURL, nil, nil).Body.String()
	prevTok := strings.Trim(strings.TrimPrefix(prevOut.PreviewURL, pagesOrigin+"/p/"), "/")
	if !strings.Contains(body, pageruntime.InlineScript(pageruntime.PreviewNamespace(prevTok), "/p/"+prevTok+"/", true)) {
		t.Fatalf("preview runtime = %.300q", body)
	}
	// A published page and its preview never share a browser-storage namespace.
	if pageruntime.PreviewNamespace(prevTok) == pageruntime.Namespace(page.id) {
		t.Fatal("namespaces")
	}

	// Uploads cannot shadow the platform routes.
	for _, path := range []string{"__persona/login", "__state/x.json", "__state"} {
		res := f.api(http.MethodPost, "/api/v1/artifact-drafts", map[string]any{"title": "x", "files": []map[string]string{{"path": "index.html", "content_text": "x"}, {"path": path, "content_text": "x"}}})
		if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "reserved") {
			t.Fatalf("upload of %s = %d %s", path, res.Code, res.Body.String())
		}
	}
	if _, err := artifactrules.CleanRelPath("docs/__state/x.html"); err != nil {
		t.Fatalf("a nested __state folder is not reserved: %v", err)
	}
}
