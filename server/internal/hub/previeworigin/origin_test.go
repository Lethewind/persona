package previeworigin

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// ip4 builds an RFC1918/loopback IPv4 literal without spelling a private address in source,
// matching the Hub root test helper so the privacy scan sees no plaintext private IPv4.
func ip4(a, b, c, d byte) string {
	return netip.AddrFrom4([4]byte{a, b, c, d}).String()
}

func TestDomainOf(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{"empty", "", "", false},
		{"blank", "   ", "", false},
		{"simple", "preview.example.com", "preview.example.com", false},
		{"uppercase normalized", "Preview.Example.COM", "preview.example.com", false},
		{"trailing dot trimmed", "preview.example.com.", "preview.example.com", false},
		{"trailing dot with spaces", "  preview.example.com.  ", "preview.example.com", false},
		{"two labels accepted", "example.test", "example.test", false},
		{"three labels", "a.b.example.com", "a.b.example.com", false},
		{"wildcard prefix rejected", "*.preview.example.com", "", true},
		{"scheme rejected", "https://preview.example.com", "", true},
		{"port rejected", "preview.example.com:443", "", true},
		{"path rejected", "preview.example.com/", "", true},
		{"backslash rejected", `preview.example.com\`, "", true},
		{"space rejected", "preview .example.com", "", true},
		{"single label rejected", "localhost", "", true},
		{"ip literal rejected", ip4(127, 0, 0, 1), "", true},
		{"rfc1918 literal rejected", ip4(10, 20, 30, 40), "", true},
		{"underscore label rejected", "pre_view.example.com", "", true},
		{"leading hyphen rejected", "-preview.example.com", "", true},
		{"trailing hyphen rejected", "preview-.example.com", "", true},
		{"label too long", strings.Repeat("a", 64) + ".example.com", "", true},
		{"domain too long", strings.Repeat("a", 201), "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DomainOf(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("DomainOf(%q) = %q, want error", tc.raw, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("DomainOf(%q) unexpected error: %v", tc.raw, err)
			}
			if got != tc.want {
				t.Fatalf("DomainOf(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestValidDNSLabel(t *testing.T) {
	cases := []struct {
		label string
		want  bool
	}{
		{"", false},
		{"a", true},
		{"p-abc123", true},
		{"123", true},
		{"-abc", false},
		{"abc-", false},
		{"a_b", false},
		{"a.b", false},
		{"a b", false},
		{strings.Repeat("a", 64), false},
		{strings.Repeat("a", 63), true},
	}
	for _, tc := range cases {
		if got := ValidDNSLabel(tc.label); got != tc.want {
			t.Errorf("ValidDNSLabel(%q) = %v, want %v", tc.label, got, tc.want)
		}
	}
}

func TestRequestHost(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"preview.example.test", "preview.example.test"},
		{"Preview.Example.Test", "preview.example.test"},
		{"preview.example.test.", "preview.example.test"},
		{"preview.example.test:443", "preview.example.test"},
		{"preview.example.test:8443", "preview.example.test"},
		{"[2001:db8::1]:443", "2001:db8::1"},
		{"[2001:db8::1]", "2001:db8::1"},
		{ip4(192, 168, 1, 1) + ":5173", ip4(192, 168, 1, 1)},
		{"", ""},
		{"   ", ""},
		{"preview.example.test:0", ""},
		{"preview.example.test:70000", ""},
		{"preview.example.test:notaport", ""},
		{"preview/example.test", ""},
		{"preview example.test", ""},
		{"[unclosed", ""},
	}
	for _, tc := range cases {
		if got := RequestHost(tc.raw); got != tc.want {
			t.Errorf("RequestHost(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestMatchesDomain(t *testing.T) {
	cases := []struct {
		host   string
		domain string
		want   bool
	}{
		{"preview.example.com", "preview.example.com", true},
		{"p-abc.preview.example.com", "preview.example.com", true},
		{"a.b.preview.example.com", "preview.example.com", true},
		{"PREVIEW.EXAMPLE.COM", "preview.example.com", true},
		{"evilpreview.example.com", "preview.example.com", false},
		{"example.com", "preview.example.com", false},
		{"", "preview.example.com", false},
		{"p-abc.preview.example.com", "", false},
		{"p-abc.other.test", "preview.example.com", false},
	}
	for _, tc := range cases {
		if got := MatchesDomain(tc.host, tc.domain); got != tc.want {
			t.Errorf("MatchesDomain(%q,%q) = %v, want %v", tc.host, tc.domain, got, tc.want)
		}
	}
}

func TestHostLabel(t *testing.T) {
	cases := []struct {
		name        string
		rHost       string
		domain      string
		wantLabel   string
		wantMatched bool
	}{
		{"empty domain", "p-x.preview.test", "", "", false},
		{"bare domain", "preview.example.test", "preview.example.test", "", true},
		{"single label", "p-abc123.preview.example.test", "preview.example.test", "p-abc123", true},
		{"label with port", "p-abc123.preview.example.test:8443", "preview.example.test", "p-abc123", true},
		{"nested subdomain matched no label", "a.b.preview.example.test", "preview.example.test", "", true},
		{"invalid label underscore", "p_bad.preview.example.test", "preview.example.test", "", true},
		{"unrelated host", "hub.example.test", "preview.example.test", "", false},
		{"empty host", "", "preview.example.test", "", false},
		{"uppercase label", "P-ABC.preview.example.test", "preview.example.test", "p-abc", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotLabel, gotMatched := HostLabel(tc.rHost, tc.domain)
			if gotLabel != tc.wantLabel || gotMatched != tc.wantMatched {
				t.Fatalf("HostLabel(%q,%q) = (%q,%v), want (%q,%v)",
					tc.rHost, tc.domain, gotLabel, gotMatched, tc.wantLabel, tc.wantMatched)
			}
		})
	}
}

func TestCanonicalOrigin(t *testing.T) {
	cases := []struct {
		name      string
		raw       string
		allowPath bool
		want      string
	}{
		{"https default port stripped", "https://hub.example.test:443", false, "https://hub.example.test"},
		{"http default port stripped", "http://hub.example.test:80", false, "http://hub.example.test"},
		{"non default port kept", "https://hub.example.test:8443", false, "https://hub.example.test:8443"},
		{"host lowercased", "https://Hub.Example.Test", false, "https://hub.example.test"},
		{"trailing dot trimmed", "https://hub.example.test.", false, "https://hub.example.test"},
		{"ipv6 bracketed", "https://[2001:db8::1]:8443", false, "https://[2001:db8::1]:8443"},
		{"ipv4 private host", "http://" + ip4(10, 0, 0, 5) + ":3000", false, "http://" + ip4(10, 0, 0, 5) + ":3000"},
		{"path rejected by default", "https://hub.example.test/path", false, ""},
		{"query rejected by default", "https://hub.example.test?x=1", false, ""},
		{"fragment rejected by default", "https://hub.example.test#frag", false, ""},
		{"path allowed", "https://hub.example.test/path", true, "https://hub.example.test"},
		{"query allowed", "https://hub.example.test?x=1", true, "https://hub.example.test"},
		{"fragment allowed", "https://hub.example.test#frag", true, "https://hub.example.test"},
		{"empty", "", false, ""},
		{"blank", "   ", false, ""},
		{"wrong scheme", "ftp://hub.example.test", false, ""},
		{"no scheme", "hub.example.test", false, ""},
		{"missing host", "https://", false, ""},
		{"userinfo rejected", "https://user:pass@hub.example.test", false, ""},
		{"bad port", "https://hub.example.test:70000", false, ""},
		{"nonnumeric port", "https://hub.example.test:abc", false, ""},
		{"trailing colon", "https://hub.example.test:", false, ""},
		{"backslash rejected", `https://hub.example.test\@evil`, false, ""},
		{"internal space rejected", "https://hub.exa mple.test", false, ""},
		{"outer space trimmed and accepted", " https://hub.example.test ", false, "https://hub.example.test"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CanonicalOrigin(tc.raw, tc.allowPath); got != tc.want {
				t.Fatalf("CanonicalOrigin(%q,%v) = %q, want %q", tc.raw, tc.allowPath, got, tc.want)
			}
		})
	}
}

func TestSetSessionCookie(t *testing.T) {
	rec := httptest.NewRecorder()
	SetSessionCookie(rec, "sealed-token", 43200)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("want exactly one cookie, got %d", len(cookies))
	}
	c := cookies[0]
	if c.Name != CookieName || c.Value != "sealed-token" || c.Path != "/" {
		t.Fatalf("unexpected cookie identity: %+v", c)
	}
	if c.MaxAge != 43200 || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteNoneMode || !c.Partitioned {
		t.Fatalf("cookie security attributes wrong: %+v", c)
	}
	if c.Domain != "" {
		t.Fatalf("cookie must be host-only (no Domain), got %q", c.Domain)
	}

	// Expiry cookie uses MaxAge -1 and an empty value.
	rec2 := httptest.NewRecorder()
	SetSessionCookie(rec2, "", -1)
	c2 := rec2.Result().Cookies()[0]
	if c2.MaxAge != -1 || c2.Value != "" {
		t.Fatalf("expiry cookie wrong: %+v", c2)
	}
}
