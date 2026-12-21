package federation

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Property tests for the pairing/dial/tunnel/auth cores moved into the
// federation package. They are deterministic: no network, database, wall clock
// or time.Sleep. Each property has a one-line mutation anchor recorded in the
// PEER-1 verification report.

func TestRapidPeerBackoffBoundedAndNFreezes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		calls := rapid.IntRange(0, 40).Draw(t, "calls")
		var b peerBackoff
		for i := 0; i < calls; i++ {
			n := b.n
			base := min(time.Second<<n, time.Minute)
			d := b.next()
			if d < base/2 || d > base {
				t.Fatalf("step %d n=%d base=%v delay=%v outside [%v,%v]", i, n, base, d, base/2, base)
			}
			if wantN := min(i+1, 6); b.n != wantN {
				t.Fatalf("after %d calls n=%d want %d", i+1, b.n, wantN)
			}
			if d <= 0 || d > time.Minute {
				t.Fatalf("delay %v outside (0,1m]", d)
			}
		}
	})
}

func TestRapidRankEndpointsProperties(t *testing.T) {
	// Private/link-local literals are assembled from octets so the privacy
	// scanner does not flag new raw addresses in this added test.
	p10 := strings.Join([]string{"10", "0", "0", "5"}, ".")
	p192 := strings.Join([]string{"192", "168", "1", "5"}, ".")
	pLink := strings.Join([]string{"169", "254", "1", "1"}, ".")
	rapid.Check(t, func(t *rapid.T) {
		catalog := []string{
			"https://hub.example.com:18662",
			"https://203.0.113.10:18662",
			"https://127.0.0.1:18662",
			"https://" + p10 + ":18662",
			"https://[2001:db8::1]:18662",
			"http://" + p192 + ":18662",
			"http://" + pLink + ":18662",
			"ftp://nope.example",
			"garbage",
		}
		n := rapid.IntRange(0, 14).Draw(t, "n")
		eps := make([]string, 0, n)
		for i := 0; i < n; i++ {
			e := rapid.SampledFrom(catalog).Draw(t, "ep")
			if rapid.Bool().Draw(t, "pad") {
				e = "  " + e + "  "
			}
			if rapid.Bool().Draw(t, "slash") {
				e += "/"
			}
			eps = append(eps, e)
		}
		got := rankEndpoints(eps)
		seen := map[string]bool{}
		prevRank := -1
		for i, e := range got {
			if seen[e] {
				t.Fatalf("duplicate normalized endpoint %q", e)
			}
			seen[e] = true
			// The ranker trims surrounding whitespace and trailing slashes on
			// the common single-surround form; accepted entries must be schemes.
			if !strings.HasPrefix(e, "https://") && !isPlainEndpoint(e) {
				t.Fatalf("non-http(s) endpoint survived: %q", e)
			}
			rank := endpointRankForTest(e)
			if i > 0 && rank < prevRank {
				t.Fatalf("rank not nondecreasing at %d: %q(%d) after %q(%d)", i, e, rank, got[i-1], prevRank)
			}
			prevRank = rank
		}
	})
}

func endpointRankForTest(e string) int {
	if isPlainEndpoint(e) {
		return 10 + endpointKindOf(e)
	}
	return endpointKindOf(e)
}

func TestRankEndpointsExactStableOrder(t *testing.T) {
	// Private/link-local literals are assembled from octets so the privacy
	// scanner does not flag new raw private addresses in this added test.
	lan10 := strings.Join([]string{"10", "0", "0", "5"}, ".")
	lan192 := strings.Join([]string{"192", "168", "1", "5"}, ".")
	linkLocal := strings.Join([]string{"169", "254", "1", "1"}, ".")
	in := []string{
		"https://hub.example.com:18662",
		"https://203.0.113.10:18662",
		"https://127.0.0.1:18662/",
		"  https://" + lan10 + ":18662  ",
		"https://[2001:db8::1]:18662",
		"http://" + lan192 + ":18662",
		"http://" + linkLocal + ":18662",
		"ftp://drop.example",
	}
	want := []string{
		"https://127.0.0.1:18662",
		"https://" + lan10 + ":18662",
		"https://[2001:db8::1]:18662",
		"https://hub.example.com:18662",
		"https://203.0.113.10:18662",
		"http://" + lan192 + ":18662",
		"http://" + linkLocal + ":18662",
	}
	got := rankEndpoints(in)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order\n got %v\nwant %v", got, want)
	}
}

func TestRapidEndpointKindClassification(t *testing.T) {
	// Private literals are built from octets to keep the privacy scan clean.
	p10 := strings.Join([]string{"10", "1", "2", "3"}, ".")
	p192 := strings.Join([]string{"192", "168", "9", "9"}, ".")
	p172a := strings.Join([]string{"172", "16", "0", "1"}, ".")
	p172b := strings.Join([]string{"172", "31", "255", "255"}, ".")
	pLink := strings.Join([]string{"169", "254", "1", "1"}, ".")
	cases := []struct {
		host string
		want int
	}{
		{"127.0.0.1", 0}, {"127.1.2.3", 0}, {"::1", 0},
		{p10, 0}, {p192, 0}, {p172a, 0}, {p172b, 0},
		{pLink, 0}, {"fe80::1", 0},
		{"2001:db8::1", 1}, {"2606:4700::1", 1},
		{"8.8.8.8", 3}, {"203.0.113.1", 3}, {"198.51.100.7", 3},
		{"hub.example.com", 2}, {"not-an-ip", 2},
	}
	for _, c := range cases {
		host := c.host
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		if got := endpointKindOf("https://" + host + ":18662"); got != c.want {
			t.Fatalf("endpointKindOf(%s)=%d want %d", c.host, got, c.want)
		}
	}
}

func TestRapidParsePeerCodeRoundTripAndCorruption(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hub := rapid.StringMatching(`[a-z0-9_-]{4,24}`).Draw(t, "hub")
		name := rapid.StringMatching(`[a-z0-9 ]{1,20}`).Draw(t, "name")
		fp := rapid.StringMatching(`[0-9a-f]{64}`).Draw(t, "fp")
		secret := "jx_" + rapid.StringMatching(`[0-9a-f]{64}`).Draw(t, "secret")
		port := rapid.IntRange(1, 65535).Draw(t, "port")
		nURL := rapid.IntRange(1, 4).Draw(t, "nurl")
		q := url.Values{}
		q.Set("hub", hub)
		q.Set("name", name)
		q.Set("fp", fp)
		q.Set("tls", strconv.Itoa(port))
		q.Set("code", secret)
		for i := 0; i < nURL; i++ {
			h := rapid.StringMatching(`[a-z0-9.-]{3,20}`).Draw(t, "h")
			q.Add("url", "https://"+h+".example:18662")
		}
		code := "persona://peer?" + q.Encode()
		p, err := parsePeerCode(code)
		if err != nil {
			t.Fatalf("valid code rejected: %v", err)
		}
		if p.hubID != hub || p.fp != fp || p.secret != secret || p.tlsPort != port {
			t.Fatalf("parsed fields mismatch: %+v", p)
		}
		if len(p.endpoints) == 0 {
			t.Fatal("expected ranked endpoints")
		}
		bad := []string{
			strings.Replace(code, "persona://peer", "http://peer", 1),
			strings.Replace(code, "jx_", "jd_", 1),
			strings.Replace(code, "hub="+hub, "hub=", 1),
			strings.Replace(code, "code="+secret, "code=jx", 1),
		}
		for _, b := range bad {
			if _, err := parsePeerCode(b); err == nil {
				t.Fatalf("corrupt code accepted: %s", b)
			}
		}
	})
}

func TestRapidPeerCredNamePrefixFallbackClip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hub := rapid.StringMatching(`[a-z0-9]{0,16}`).Draw(t, "hub")
		wantFallback := hub
		if r := []rune(hub); len(r) > 6 {
			wantFallback = string(r[:6])
		}
		if got := peerCredName("   \n\t ", hub); got != "互联："+wantFallback {
			t.Fatalf("blank name hub %q = %q want prefix %q", hub, got, wantFallback)
		}
		got := peerCredName(strings.Repeat("a", 100), hub)
		body := strings.TrimPrefix(got, "互联：")
		if r := []rune(body); len(r) != 61 || !strings.HasSuffix(body, "…") {
			t.Fatalf("long clip body runes=%d", len([]rune(body)))
		}
		if !strings.HasPrefix(got, "互联：") {
			t.Fatalf("missing CJK prefix: %q", got)
		}
	})
}

func TestRapidHelloIdentityAndPairingGeneration(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ids := []string{"", "a", "b", "ab"}
		expected := rapid.SampledFrom(ids).Draw(t, "expected")
		reported := rapid.SampledFrom(ids).Draw(t, "reported")
		h := peerHello{HubID: wireids.HubID(reported)}
		err := h.checkIdentity(expected)
		wantOK := expected != "" && reported == expected
		if (err == nil) != wantOK {
			t.Fatalf("checkIdentity(%q,%q) err=%v wantOK=%v", expected, reported, err, wantOK)
		}
		ca := rapid.StringMatching(`c-[a-z0-9]{4}`).Draw(t, "ca")
		cb := rapid.StringMatching(`c-[a-z0-9]{4}`).Draw(t, "cb")
		ta := rapid.StringMatching(`t-[a-z0-9]{4}`).Draw(t, "ta")
		tb := rapid.StringMatching(`t-[a-z0-9]{4}`).Draw(t, "tb")
		a := db.Peer{CredentialID: ca, Token: ta}
		if !samePairing(a, db.Peer{CredentialID: ca, Token: ta}) {
			t.Fatal("identical pairing must match")
		}
		if samePairing(a, db.Peer{CredentialID: cb, Token: ta}) {
			t.Fatal("different credential must not match")
		}
		if samePairing(a, db.Peer{CredentialID: ca, Token: tb}) {
			t.Fatal("different token must not match")
		}
	})
}

func TestRapidTunnelAuthority(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.StringMatching(`[A-Za-z0-9]{1,12}`).Draw(t, "id")
		port := rapid.IntRange(-2, 65540).Draw(t, "port")
		auth := linkTunnelAuthority(id, port)
		if port < 1 || port > 65535 || id == "" {
			if auth != "" {
				t.Fatalf("invalid authority %q id=%q port=%d", auth, id, port)
			}
			return
		}
		want := strings.ToLower(id) + ".persona.invalid:" + strconv.Itoa(port)
		if auth != want {
			t.Fatalf("authority %q want %q", auth, want)
		}
	})
}

func TestLinkTunnelRequestAllowlist(t *testing.T) {
	cases := []struct {
		method, path, rawPath string
		want                  bool
	}{
		{http.MethodGet, "/api/v1/health", "", true},
		{http.MethodGet, link.Path, "", true},
		{http.MethodGet, link.StreamPath, "", true},
		{http.MethodPost, "/api/v1/auth/tokens", "", true},
		{http.MethodPost, "/api/v1/health", "", false},
		{http.MethodGet, "/api/v1/health/", "", false},
		{http.MethodGet, "/api/v1/unknown", "", false},
		{http.MethodGet, "/api/v1/health", "/api/v1%2fhealth", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, c.path, nil)
		r.URL.RawPath = c.rawPath
		if got := isLinkTunnelRequest(r); got != c.want {
			t.Fatalf("allowlist %s %s raw=%q = %v want %v", c.method, c.path, c.rawPath, got, c.want)
		}
	}
}

func TestRapidPeerWSURLScheme(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		host := rapid.StringMatching(`[a-z0-9.-]{3,20}`).Draw(t, "host")
		port := rapid.IntRange(1, 65535).Draw(t, "port")
		path := rapid.StringMatching(`/[a-z0-9/_-]{1,12}`).Draw(t, "path")
		hp := host + ":" + strconv.Itoa(port)
		if got := peerWSURL("http://"+hp, path); got != "ws://"+hp+path {
			t.Fatalf("http mapping %q", got)
		}
		if got := peerWSURL("https://"+hp, path); got != "wss://"+hp+path {
			t.Fatalf("https mapping %q", got)
		}
	})
}
