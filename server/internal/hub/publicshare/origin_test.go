package publicshare

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestCanonicalOrigin(t *testing.T) {
	for _, origin := range []string{"http://share.example.test:18661", "https://share.example.test"} {
		if got := CanonicalOrigin(origin); got != origin {
			t.Fatalf("CanonicalOrigin(%q) = %q, want %q", origin, got, origin)
		}
	}
	for _, raw := range []string{
		"ftp://share.example.test",
		"http://user:password@share.example.test",
		"http://share.example.test/path",
		"http://share.example.test?token=x",
		"http://share.example.test#fragment",
		"http://share.example.test:",
		"http://share.example.test:70000",
		"http://share.example.test:0",
		"http://share.example.test:00",
		"http://share.example.test:abc",
		"https://share.example.test:18446744073709552059",
		"http://share.example.test:18446744073709551696",
		"http://share.example.test\\@evil.example",
		"http://share.example.test with space",
	} {
		if got := CanonicalOrigin(raw); got != "" {
			t.Fatalf("CanonicalOrigin(%q) = %q, want empty", raw, got)
		}
	}
	cases := []struct {
		raw  string
		want string
	}{
		{raw: "https://Share.Example.Test:443", want: "https://share.example.test"},
		{raw: "https://share.example.test:0443", want: "https://share.example.test"},
		{raw: "http://Share.Example.Test:80", want: "http://share.example.test"},
		{raw: "http://share.example.test:0080", want: "http://share.example.test"},
		{raw: "https://share.example.test:08443", want: "https://share.example.test:8443"},
		{raw: "https://[2001:DB8::1]:443", want: "https://[2001:db8::1]"},
		{raw: "https://[2001:DB8::1]:0443", want: "https://[2001:db8::1]"},
		{raw: "https://[2001:db8::1]:8443", want: "https://[2001:db8::1]:8443"},
		{raw: "https://[2001:DB8::1]:08443", want: "https://[2001:db8::1]:8443"},
	}
	for _, tc := range cases {
		if got := CanonicalOrigin(tc.raw); got != tc.want {
			t.Fatalf("CanonicalOrigin(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestMatchesOriginHost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "https://share.example.test/admin", nil)
	r.Host = "Share.Example.Test:443"
	if !MatchesOriginHost(r, "https://share.example.test") {
		t.Fatal("mixed-case default-port Host must match canonical origin")
	}
	if !MatchesOriginHost(r, "https://Share.Example.Test:443") {
		t.Fatal("Host must match non-canonical equivalent origin")
	}
	if MatchesOriginHost(r, "https://other.example.test") {
		t.Fatal("unrelated origin matched")
	}
	for _, bad := range []string{"", "share.example.test", "ftp://share.example.test", "https://share.example.test/path"} {
		if MatchesOriginHost(r, bad) {
			t.Fatalf("invalid or empty origin %q must not match", bad)
		}
	}
	if MatchesOriginHost(nil, "https://share.example.test") {
		t.Fatal("nil request must not match")
	}
}

func TestIsPublicOrigin(t *testing.T) {
	private := []string{
		"",
		"http://127.0.0.1:18660",
		"http://localhost:18660",
		"http://" + netip.AddrFrom4([4]byte{192, 168, 1, 10}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{10, 0, 0, 5}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{172, 16, 4, 2}).String() + ":18660",
		"http://" + netip.AddrFrom4([4]byte{100, 64, 1, 2}).String() + ":18660",
		"http://[::1]:18660",
		"http://[fd00::1]:18660",
		"http://my-mac:18660",
		"https://my-mac.local",
		"https://hub.internal",
		"https://router.home.arpa",
	}
	for _, raw := range private {
		if IsPublicOrigin(raw) {
			t.Fatalf("IsPublicOrigin(%q) = true, want false", raw)
		}
	}
	for _, raw := range []string{
		"https://share.example.test",
		"http://203.0.113.7:18660",
		"https://[2001:db8::1]",
	} {
		if !IsPublicOrigin(raw) {
			t.Fatalf("IsPublicOrigin(%q) = false, want true", raw)
		}
	}
}

func TestPublicURLOriginAndNormalize(t *testing.T) {
	if got := PublicURLOrigin(" https://share.example.test/ "); got != "https://share.example.test" {
		t.Fatalf("PublicURLOrigin slash = %q", got)
	}
	if got := PublicURLOrigin("https://share.example.test/path"); got != "" {
		t.Fatalf("PublicURLOrigin path = %q, want empty", got)
	}
	if got := NormalizeSiteInput(" share.example.test/ "); got != "https://share.example.test" {
		t.Fatalf("NormalizeSiteInput = %q", got)
	}
	if got := NormalizeSiteInput("https://share.example.test/"); got != "https://share.example.test" {
		t.Fatalf("NormalizeSiteInput trailing slash = %q", got)
	}
	if got := NormalizeSiteInput("   "); got != "" {
		t.Fatalf("NormalizeSiteInput blank = %q", got)
	}
}

func TestRankOrigin(t *testing.T) {
	httpsLocal := RankOrigin("https://share.example.test", true)
	httpRemoteIP := RankOrigin("http://203.0.113.7", false)
	if httpsLocal >= httpRemoteIP {
		t.Fatalf("preferred origin rank %d should be lower than %d", httpsLocal, httpRemoteIP)
	}
	if got := RankOrigin("http://[::1", true); got != 1<<20 {
		t.Fatalf("unparseable rank = %d", got)
	}
}
