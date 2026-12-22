//go:build !hub_shard || hub_artifacts

package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
)

// The guest-append scope on the publishing origin (#27556).

func (f *pageStateFixture) setGuestAppend(page *publishedTestPage, field string, on bool) {
	f.t.Helper()
	res := f.api(http.MethodPatch, "/api/v1/artifacts/"+page.id, map[string]any{"expected_revision": page.rev, field: on})
	if res.Code != http.StatusOK {
		f.t.Fatalf("PATCH %s=%v = %d %s", field, on, res.Code, res.Body.String())
	}
	*page = f.pageFrom(res)
}

func guestAppendBody(value any, prefix string) []byte {
	body := map[string]any{"value": value}
	if prefix != "" {
		body["prefix"] = prefix
	}
	raw, _ := json.Marshal(body)
	return raw
}

func TestArtifactGuestAppendPageRoutes(t *testing.T) {
	f := newPageStateFixture(t)
	page := f.publish(map[string]string{"index.html": "<html><body>guestbook</body></html>"})
	owner := f.signIn(page)
	appendPath := page.path("__state/guest-append/append")
	add := func(value any, prefix string, c *http.Cookie) *httptest.ResponseRecorder {
		return f.state(http.MethodPost, appendPath, guestAppendBody(value, prefix), c, nil)
	}
	code := func(r *httptest.ResponseRecorder) any { return decodeJSON(t, r)["code"] }

	// Off by default: visitors cannot add, and the session says so.
	if m := f.mode(page, nil); m["canAppend"] != false || m["mode"] != "visitor" {
		t.Fatalf("visitor session on a new page = %v", m)
	}
	if r := add("hello", "", nil); r.Code != http.StatusForbidden || code(r) != "GUEST_APPEND_DISABLED" || !strings.Contains(r.Body.String(), `"error":`) {
		t.Fatalf("append while off = %d %s", r.Code, r.Body.String())
	}
	if r := add("hello", "", owner); r.Code != http.StatusForbidden || code(r) != "GUEST_APPEND_DISABLED" {
		t.Fatalf("owner append while off = %d %s", r.Code, r.Body.String())
	}

	// The owner turns it on (the owner API; the assistant's switch is in the two-hub test).
	f.setGuestAppend(&page, "guest_append_enabled", true)
	if r := f.api(http.MethodGet, "/api/v1/artifacts/"+page.id, nil); !strings.Contains(r.Body.String(), `"guest_append_enabled":true`) {
		t.Fatalf("artifact DTO = %s", r.Body.String())
	}
	if m := f.mode(page, nil); m["canAppend"] != true || m["canWritePublic"] != false {
		t.Fatalf("visitor session while on = %v", m)
	}

	// Anyone appends; the hub picks the key and says who added each entry.
	r := add(map[string]any{"name": "Ann", "text": "<b>hi</b>"}, "sec-2/", nil)
	guest := decodeJSON(t, r)
	key, _ := guest["key"].(string)
	if r.Code != http.StatusCreated || r.Header().Get("ETag") != `"1"` || guest["by"] != "guest" || guest["scope"] != "guest-append" ||
		guest["rev"].(float64) != 1 || !strings.HasPrefix(key, "sec-2/") || len(key) != len("sec-2/")+26 || guest["updated_by"] != nil {
		t.Fatalf("visitor append = %d %s", r.Code, r.Body.String())
	}
	if v, _ := guest["value"].(map[string]any); v["name"] != "Ann" || v["text"] != "<b>hi</b>" || strings.Contains(r.Body.String(), "<b>") {
		t.Fatalf("value not kept as opaque, escaped JSON: %s", r.Body.String())
	}
	r = add("owner reply", "", owner)
	if r.Code != http.StatusCreated || decodeJSON(t, r)["by"] != "owner" {
		t.Fatalf("owner append = %d %s", r.Code, r.Body.String())
	}

	// Everyone reads: list (with a prefix), get and batch-get.
	r = f.state(http.MethodGet, page.path("__state/guest-append/list?include_values=1"), nil, nil, nil)
	if items := decodeJSON(t, r)["items"].([]any); r.Code != http.StatusOK || len(items) != 2 {
		t.Fatalf("visitor list = %d %s", r.Code, r.Body.String())
	}
	r = f.state(http.MethodGet, page.path("__state/guest-append/list?prefix=sec-2/"), nil, nil, nil)
	if items := decodeJSON(t, r)["items"].([]any); len(items) != 1 || items[0].(map[string]any)["by"] != "guest" {
		t.Fatalf("visitor list by prefix = %s", r.Body.String())
	}
	item := page.path("__state/guest-append/item?key=" + url.QueryEscape(key))
	if r = f.state(http.MethodGet, item, nil, nil, nil); r.Code != http.StatusOK || decodeJSON(t, r)["by"] != "guest" {
		t.Fatalf("visitor get = %d %s", r.Code, r.Body.String())
	}
	if r = f.state(http.MethodPost, page.path("__state/guest-append/batch-get"), []byte(`{"keys":["`+key+`"]}`), nil, nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), key) {
		t.Fatalf("visitor batch-get = %d %s", r.Code, r.Body.String())
	}

	// Nobody edits an entry, visitors delete nothing, and append exists only on this scope.
	for name, res := range map[string]*httptest.ResponseRecorder{
		"visitor set": f.state(http.MethodPut, item, []byte(`{"value":"edited"}`), nil, nil),
		"owner set":   f.state(http.MethodPut, item, []byte(`{"value":"edited"}`), owner, nil),
	} {
		if res.Code != http.StatusForbidden || code(res) != "APPEND_ONLY" {
			t.Fatalf("%s = %d %s", name, res.Code, res.Body.String())
		}
	}
	if r = f.state(http.MethodDelete, item, nil, nil, nil); r.Code != http.StatusUnauthorized || code(r) != "OWNER_REQUIRED" {
		t.Fatalf("visitor delete = %d %s", r.Code, r.Body.String())
	}
	for _, scope := range []string{"mine", "public-read"} {
		if r = f.state(http.MethodPost, page.path("__state/"+scope+"/append"), guestAppendBody(1, ""), owner, nil); r.Code != http.StatusNotFound {
			t.Fatalf("append on %s = %d %s", scope, r.Code, r.Body.String())
		}
	}

	// Bad input, oversized entries and cross-site requests.
	big := strings.Repeat("x", artifactGuestAppendMaxValue)
	for name, tc := range map[string]struct {
		res    *httptest.ResponseRecorder
		status int
		code   string
	}{
		"entry over 4 KiB": {add(big, "", nil), http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE"},
		"body over 16 KiB": {add(strings.Repeat("y", 20<<10), "", nil), http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE"},
		"bad prefix":       {add(1, "../up", nil), http.StatusBadRequest, "INVALID_KEY"},
		"long prefix":      {add(1, strings.Repeat("p", db.ArtifactGuestAppendMaxPrefixBytes+1), nil), http.StatusBadRequest, "INVALID_KEY"},
		"not JSON":         {f.state(http.MethodPost, appendPath, []byte(`{"value":`), nil, nil), http.StatusBadRequest, "INVALID_VALUE"},
		"no value":         {f.state(http.MethodPost, appendPath, []byte(`{"prefix":"a/"}`), nil, nil), http.StatusBadRequest, "INVALID_VALUE"},
		"not json type":    {f.state(http.MethodPost, appendPath, []byte(`{"value":1}`), nil, map[string]string{"Content-Type": "text/plain"}), http.StatusBadRequest, "INVALID_VALUE"},
		"no state header":  {f.state(http.MethodPost, appendPath, []byte(`{"value":1}`), nil, map[string]string{"X-Persona-State": ""}), http.StatusForbidden, "FORBIDDEN"},
		"cross-site":       {f.state(http.MethodPost, appendPath, []byte(`{"value":1}`), nil, map[string]string{"Origin": "https://evil.example.com"}), http.StatusForbidden, "FORBIDDEN"},
	} {
		if tc.res.Code != tc.status || code(tc.res) != tc.code {
			t.Fatalf("%s = %d %s", name, tc.res.Code, tc.res.Body.String())
		}
		if tc.code == "VALUE_TOO_LARGE" && decodeJSON(t, tc.res)["max_value_bytes"].(float64) != artifactGuestAppendMaxValue {
			t.Fatalf("%s does not say the limit: %s", name, tc.res.Body.String())
		}
	}

	// The owner sees and removes guest entries from the page and from the owner API.
	r = f.api(http.MethodGet, "/api/v1/artifacts/"+page.id+"/state?scope=guest-append", nil)
	usage, _ := decodeJSON(t, r)["usage"].(map[string]any)
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"updated_by":"guest"`) || usage["guest_append_keys"].(float64) != 2 || usage["mine_keys"].(float64) != 0 {
		t.Fatalf("owner panel = %d %s", r.Code, r.Body.String())
	}
	if r = f.api(http.MethodGet, "/api/v1/artifacts/"+page.id+"/state/export", nil); !strings.Contains(r.Body.String(), `"guest-append":{"`) || !strings.Contains(r.Body.String(), `"`+key+`":{`) {
		t.Fatalf("export = %s", r.Body.String())
	}
	if r = f.state(http.MethodDelete, item, nil, owner, nil); r.Code != http.StatusOK || decodeJSON(t, r)["deleted"] != true {
		t.Fatalf("owner delete = %d %s", r.Code, r.Body.String())
	}
	if r = f.api(http.MethodGet, "/api/v1/artifacts", nil); !strings.Contains(r.Body.String(), `"state_key_count":1`) {
		t.Fatalf("owner listing counts guest entries: %s", r.Body.String())
	}

	// Read-only data and turning it off stop new entries; what is there stays readable.
	f.setGuestAppend(&page, "owner_state_locked", true)
	if r = add("locked", "", nil); r.Code != http.StatusForbidden || code(r) != "STATE_LOCKED" || f.mode(page, nil)["canAppend"] != false {
		t.Fatalf("append while read-only = %d %s", r.Code, r.Body.String())
	}
	f.setGuestAppend(&page, "owner_state_locked", false)
	f.setGuestAppend(&page, "guest_append_enabled", false)
	if r = add("closed", "", nil); r.Code != http.StatusForbidden || code(r) != "GUEST_APPEND_DISABLED" {
		t.Fatalf("append after turning off = %d %s", r.Code, r.Body.String())
	}
	r = f.state(http.MethodGet, page.path("__state/guest-append/list"), nil, nil, nil)
	if items := decodeJSON(t, r)["items"].([]any); r.Code != http.StatusOK || len(items) != 1 {
		t.Fatalf("list after turning off = %d %s", r.Code, r.Body.String())
	}
}

func TestArtifactGuestAppendRateLimitsAndCaps(t *testing.T) {
	f := newPageStateFixture(t)
	page := f.publish(map[string]string{"index.html": "<html><body>a</body></html>"})
	other := f.publish(map[string]string{"index.html": "<html><body>b</body></html>"})
	f.setGuestAppend(&page, "guest_append_enabled", true)
	f.setGuestAppend(&other, "guest_append_enabled", true)
	add := func(p publishedTestPage, value any) *httptest.ResponseRecorder {
		return f.state(http.MethodPost, p.path("__state/guest-append/append"), guestAppendBody(value, ""), nil, nil)
	}

	// Per client address per page: a burst of 5, then RATE_LIMITED with Retry-After.
	f.fixedAddr = "198.51.100.20:1234"
	var limited *httptest.ResponseRecorder
	accepted := 0
	for range 8 {
		r := add(page, "spam")
		if r.Code == http.StatusTooManyRequests {
			limited = r
			break
		}
		if r.Code != http.StatusCreated {
			t.Fatalf("append = %d %s", r.Code, r.Body.String())
		}
		accepted++
	}
	if accepted != int(artifactrules.RateGuestAppend.Burst()) || limited == nil || limited.Header().Get("Retry-After") == "" ||
		decodeJSON(t, limited)["code"] != "RATE_LIMITED" || decodeJSON(t, limited)["retry_after"].(float64) < 1 {
		t.Fatalf("accepted %d before %v", accepted, limited)
	}
	// Another page from the same address, and the same page from another address, are not held back.
	if r := add(other, "fine"); r.Code != http.StatusCreated {
		t.Fatalf("same address, other page = %d %s", r.Code, r.Body.String())
	}
	f.fixedAddr = "203.0.113.30:1234"
	if r := add(page, "fine"); r.Code != http.StatusCreated {
		t.Fatalf("other address, same page = %d %s", r.Code, r.Body.String())
	}
	f.fixedAddr = ""

	// The page's byte cap: fill it in the store, then the next append through the page is QUOTA_EXCEEDED.
	ctx := t.Context()
	art, err := f.store.GetArtifactByTokenHash(ctx, hashToken(page.token))
	if err != nil {
		t.Fatal(err)
	}
	filler, _ := json.Marshal(strings.Repeat("f", artifactGuestAppendMaxValue-2))
	for i := 0; ; i++ {
		key, _ := db.NewArtifactGuestAppendKey("fill/", time.Now())
		_, err := f.store.AppendArtifactState(ctx, art.Issuer, art.OwnerSubject, art.ArtifactID, db.ArtifactStateAppend{
			Key: key, Value: filler, By: db.ArtifactStateByGuest, Limits: f.h.artifactGuestAppendLimits(false), Now: time.Now().UTC(),
		})
		if errors.Is(err, db.ErrArtifactStateQuotaExceeded) {
			break
		}
		if err != nil || i > artifactGuestAppendMaxKeys {
			t.Fatalf("filling the page: %v after %d entries", err, i)
		}
	}
	r := add(page, strings.Repeat("g", artifactGuestAppendMaxValue-2)) // as large as every filler entry
	if r.Code != http.StatusConflict || decodeJSON(t, r)["code"] != "QUOTA_EXCEEDED" {
		t.Fatalf("append past the byte cap = %d %s", r.Code, r.Body.String())
	}
	usage, err := f.store.ArtifactStateUsageFor(ctx, art.Issuer, art.OwnerSubject, art.ArtifactID)
	if err != nil || usage.GuestAppendBytes > artifactGuestAppendMaxBytes || usage.Keys() != 0 {
		t.Fatalf("usage after filling = %+v %v", usage, err)
	}
	// The owner's own data does not share the guest cap.
	owner := f.signIn(page)
	if r := f.state(http.MethodPut, page.path("__state/mine/item?key=notes"), []byte(`{"value":"still room"}`), owner, nil); r.Code != http.StatusOK {
		t.Fatalf("owner write with guest entries full = %d %s", r.Code, r.Body.String())
	}

	// A preview tries the scope on its own temporary data, with no switch to turn on.
	prev := f.api(http.MethodPost, "/api/v1/artifacts/"+other.id+"/preview-token", nil)
	var prevOut struct {
		PreviewURL string `json:"preview_url"`
	}
	_ = json.Unmarshal(prev.Body.Bytes(), &prevOut)
	pp := strings.TrimPrefix(prevOut.PreviewURL, pagesOrigin)
	if m := decodeJSON(t, f.state(http.MethodGet, pp+"__state/_session", nil, nil, nil)); m["canAppend"] != true || m["mode"] != "preview" {
		t.Fatalf("preview session = %v", m)
	}
	r = f.state(http.MethodPost, pp+"__state/guest-append/append", guestAppendBody("try", "t/"), nil, nil)
	if r.Code != http.StatusCreated || decodeJSON(t, r)["by"] != "owner" {
		t.Fatalf("preview append = %d %s", r.Code, r.Body.String())
	}
	if r = f.state(http.MethodGet, other.path("__state/guest-append/list?prefix=t/"), nil, nil, nil); len(decodeJSON(t, r)["items"].([]any)) != 0 {
		t.Fatalf("a preview append reached the page: %s", r.Body.String())
	}
}
