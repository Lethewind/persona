package artifactrules

import (
	"bytes"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCanonicalArtifactOrigin(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		err  bool
	}{
		{"", "", false},
		{"https://pages.example.com", "https://pages.example.com", false},
		{"HTTPS://Pages.Example.COM.:8443", "https://pages.example.com:8443", false},
		{"http://localhost:18660", "http://localhost:18660", false},
		{"http://pages.localhost:18660", "http://pages.localhost:18660", false},
		{"http://127.0.0.1:18660", "http://127.0.0.1:18660", false},
		{"https://pages.example.com:443", "https://pages.example.com", false},
		{"http://pages.example.com", "", true},
		{"https://pages.example.com/sub", "", true},
		{"https://pages.example.com?x=1", "", true},
		{"https://user:pass@pages.example.com", "", true},
		{"not-an-origin", "", true},
	}
	for _, tc := range cases {
		got, err := CanonicalArtifactOrigin(tc.raw)
		if tc.err {
			if err == nil {
				t.Errorf("CanonicalArtifactOrigin(%q) = %q, want error", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("CanonicalArtifactOrigin(%q) error: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Errorf("CanonicalArtifactOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestWriteOriginAllowed(t *testing.T) {
	const served = "https://served.example.com"
	const own = "https://own.example.com"
	aliases := []string{"https://alias.example.com"}
	cases := []struct {
		name   string
		values []string
		want   bool
	}{
		{"served", []string{served}, true},
		{"own", []string{own}, true},
		{"alias", []string{aliases[0]}, true},
		{"empty", []string{""}, false},
		{"opaque null", []string{"null"}, false},
		{"missing", nil, false},
		{"two values", []string{served, served}, false},
		{"evil", []string{"https://evil.example.com"}, false},
		{"path origin", []string{"https://served.example.com/sub"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WriteOriginAllowed(tc.values, served, own, aliases); got != tc.want {
				t.Fatalf("WriteOriginAllowed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStateErrorVerdict(t *testing.T) {
	cases := []struct {
		err        error
		wantStatus int
		wantCode   string
	}{
		{&db.ArtifactStateConflictError{}, http.StatusConflict, "CONFLICT"},
		{db.ErrArtifactNotFound, http.StatusNotFound, "NOT_FOUND"},
		{db.ErrArtifactStateLocked, http.StatusForbidden, "STATE_LOCKED"},
		{db.ErrArtifactStateQuotaExceeded, http.StatusConflict, "QUOTA_EXCEEDED"},
		{db.ErrArtifactStateValueTooLarge, http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE"},
		{db.ErrArtifactStateInvalidKey, http.StatusBadRequest, "INVALID_KEY"},
		{db.ErrArtifactStateInvalidScope, http.StatusBadRequest, "INVALID_KEY"},
		{db.ErrArtifactStateInvalidValue, http.StatusBadRequest, "INVALID_VALUE"},
		{db.ErrArtifactStateAppendOnly, http.StatusForbidden, "APPEND_ONLY"},
		{db.ErrArtifactGuestAppendDisabled, http.StatusForbidden, "GUEST_APPEND_DISABLED"},
		{errors.New("boom"), http.StatusServiceUnavailable, "UNAVAILABLE"},
	}
	for _, tc := range cases {
		status, code := StateErrorVerdict(tc.err)
		if status != tc.wantStatus || code != tc.wantCode {
			t.Errorf("StateErrorVerdict(%v) = %d,%s want %d,%s", tc.err, status, code, tc.wantStatus, tc.wantCode)
		}
	}
}

func TestStateBusError(t *testing.T) {
	var rpcErr *rpc.Error
	if err := StateBusError(db.ErrArtifactStateAppendOnly); !errors.As(err, &rpcErr) || rpcErr.Code != "append_only" {
		t.Fatalf("append-only error = %#v", err)
	}
	if err := StateBusError(db.ErrArtifactStateInvalidKey); !errors.As(err, &rpcErr) || rpcErr.Code != "invalid_key" {
		t.Fatalf("invalid key bus error = %#v", err)
	}
	if err := StateBusError(&db.ArtifactStateConflictError{Current: &db.ArtifactStateItem{Revision: 7}}); err.Error() != "published page data changed (current rev 7)" {
		t.Fatalf("conflict error = %v", err)
	}
	var defaultRPC *rpc.Error
	if err := StateBusError(errors.New("x")); !errors.As(err, &defaultRPC) || defaultRPC.Code != "unavailable" {
		t.Fatalf("default bus error = %#v", err)
	}
}

func TestStateScopeParam(t *testing.T) {
	for _, tc := range []struct {
		query    string
		allowAll bool
		want     string
		ok       bool
	}{
		{"scope=mine", false, "mine", true},
		{"scope=guest-append", false, "guest-append", true},
		{"scope=bogus", false, "", false},
		{"", true, "", true},
		{"scope=all", true, "", true},
		{"scope=all", false, "", false},
	} {
		q, _ := url.ParseQuery(tc.query)
		got, ok := ParseStateScope(q, tc.allowAll)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseStateScope(%q,%v) = %q,%v want %q,%v", tc.query, tc.allowAll, got, ok, tc.want, tc.ok)
		}
	}
}

func TestStateProjection(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	it := db.ArtifactStateItem{
		Key: "k", Scope: db.ArtifactStateGuestAppend, Value: []byte(`{"a":1}`),
		Revision: 3, Bytes: 5, UpdatedBy: db.ArtifactStateByGuest, UpdatedAt: now,
	}
	dto := StateItemOf(it, false)
	if dto.By != "guest" || dto.UpdatedBy != "" || dto.UpdatedAt != now || string(dto.Value) != `{"a":1}` {
		t.Fatalf("guest projection without writer = %+v", dto)
	}
	owner := StateItemOf(db.ArtifactStateItem{Key: "k", Scope: db.ArtifactStateMine, UpdatedBy: "dev_1"}, true)
	if owner.UpdatedBy != "dev_1" || owner.By != "" {
		t.Fatalf("owner projection = %+v", owner)
	}
	page := db.ArtifactStateListPage{Items: []db.ArtifactStateItem{it}, NextCursor: "abc"}
	list := StateListOf(page, false)
	if len(list.Items) != 1 || list.NextCursor == nil || *list.NextCursor != "YWJj" { // base64 RawURLEncoding of "abc"
		t.Fatalf("list projection = %+v", list)
	}
}

func TestInjectBanner(t *testing.T) {
	withBody := []byte("<html><body><p>hi</p></body></html>")
	got := InjectBanner(withBody)
	if !strings.Contains(string(got), BannerHTML) || strings.LastIndex(string(got), BannerHTML) > strings.Index(string(got), "</body>") {
		t.Fatalf("banner not inserted before body close: %s", got)
	}
	noBody := []byte("<html><p>hi</p></html>")
	if got := InjectBanner(noBody); !strings.HasSuffix(string(got), BannerHTML) {
		t.Fatalf("banner without body tag should append: %s", got)
	}

	// Characters whose UTF-8 byte length changes under Unicode bytes.ToLower
	// (Turkish dotted 'İ' U+0130 shrinks 2->1 bytes, Kelvin sign 'K' U+212A shrinks
	// 3->1 bytes, and 'Ⱥ' U+023A expands 2->3 bytes) must not shift the insertion
	// offset into surrounding markup/text or panic past len(htmlBytes).
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "turkish_single_dotted_I",
			in:   "<html><body><p>İstanbul</p></body></html>",
			want: "<html><body><p>İstanbul</p>" + BannerHTML + "</body></html>",
		},
		{
			name: "turkish_many_dotted_I",
			in:   "<html><body><p>" + strings.Repeat("İstanbul ", 20) + "</p></BODY></html>",
			want: "<html><body><p>" + strings.Repeat("İstanbul ", 20) + "</p>" + BannerHTML + "</BODY></html>",
		},
		{
			name: "kelvin_sign_shrink_under_tolower",
			in:   "<html><body><p>5000K</p></body></html>",
			want: "<html><body><p>5000K</p>" + BannerHTML + "</body></html>",
		},
		{
			name: "expanding_rune_no_panic",
			in:   "<html><body><p>" + strings.Repeat("Ⱥ", 20) + "</p></body></html>",
			want: "<html><body><p>" + strings.Repeat("Ⱥ", 20) + "</p>" + BannerHTML + "</body></html>",
		},
		{
			name: "mixed_case_last_body_after_unicode",
			in:   "<html><body><p>İstanbul</body></p></BoDy></html>",
			want: "<html><body><p>İstanbul</body></p>" + BannerHTML + "</BoDy></html>",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(InjectBanner([]byte(tc.in))); got != tc.want {
				t.Fatalf("InjectBanner(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestGuestAppendWireLimits(t *testing.T) {
	lim := GuestAppendWireLimits()
	if lim.MaxValueBytes != GuestAppendMaxValue || lim.MaxEntries != GuestAppendMaxKeys || lim.MaxBytes != GuestAppendMaxBytes {
		t.Fatalf("wire limits = %+v", lim)
	}
}

func TestClampAgentListLimit(t *testing.T) {
	if got := ClampAgentListLimit(0); got != AgentListDefaultLimit {
		t.Fatalf("zero = %d", got)
	}
	if got := ClampAgentListLimit(30); got != 30 {
		t.Fatalf("30 = %d", got)
	}
	if got := ClampAgentListLimit(9999); got != AgentListMaxLimit {
		t.Fatalf("clamp = %d", got)
	}
}

func TestWireStateItem(t *testing.T) {
	small := db.ArtifactStateItem{Key: "k", Scope: db.ArtifactStateMine, Revision: 2, Bytes: 4, Value: []byte(`"ab"`)}
	if got := WireStateItem(small, true); string(got.Value) != `"ab"` || got.Truncated {
		t.Fatalf("small value projection = %+v", got)
	}
	if got := WireStateItem(small, false); string(got.Value) != "" {
		t.Fatalf("includeValue=false must omit value: %+v", got)
	}
	big := db.ArtifactStateItem{Key: "big", Value: bytes.Repeat([]byte("x"), StateAgentMaxReadBytes+10)}
	got := WireStateItem(big, true)
	if !got.Truncated || got.OriginalBytes != len(big.Value) || len(got.ValuePreview) > StateAgentMaxReadBytes {
		t.Fatalf("large value projection = %+v", got)
	}
}
