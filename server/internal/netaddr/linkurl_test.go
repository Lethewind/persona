package netaddr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

type fakeResolver struct {
	ips []net.IPAddr
	err error
}

func (f fakeResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return f.ips, f.err
}

func ip(s string) net.IPAddr { return net.IPAddr{IP: net.ParseIP(s)} }

func TestValidateAcceptsPublicHTTP(t *testing.T) {
	for _, raw := range []string{
		"https://example.com/a?b=1#c",
		"http://example.com:8080/path",
		"HTTPS://Example.COM/",
		"https://93.184.216.34:443/", // public IPv4 literal
	} {
		d, err := Validate(raw, false, WithResolver(fakeResolver{err: errors.New("no dns")}))
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if d.classification != ClassPublic {
			t.Fatalf("%q: classification=%v", raw, d.classification)
		}
		if d.host == "" {
			t.Fatalf("%q: empty host", raw)
		}
	}
}

func TestValidateRejectsUnsafeSchemesAndCharacters(t *testing.T) {
	bad := []string{
		"file:///etc/passwd",
		"smb://host/share",
		"javascript:alert(1)",
		"data:text/html,<script>",
		"ftp://example.com",
		"https://user:pass@example.com/",
		"https://user@example.com/",
		"https://example.com/a b",
		"https://example.com/a\tb",
		"https://example.com/a\nb",
		"https://example.com\\@evil.com/",
		"https://",
		"not a url",
		"",
		"https://example.com:99999/",
		"https://example.com:abc/",
	}
	for _, raw := range bad {
		if _, err := Validate(raw, true, WithResolver(fakeResolver{})); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("%q: want ErrInvalidURL, got %v", raw, err)
		}
	}
}

func TestValidateLength(t *testing.T) {
	long := "https://example.com/" + string(make([]byte, MaxURLLength))
	if _, err := Validate(long, false); !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("want invalid for overlong URL, got %v", err)
	}
}

func TestMetadataAlwaysBlocked(t *testing.T) {
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.169.254:8080/",
		"http://[fd00:ec2::254]/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"https://metadata.azure.com/metadata/instance",
		"http://100.100.100.200/latest/meta-data/",
		"http://169.254.42.42/latest/meta-data/", // Scaleway
	} {
		_, err := Validate(raw, true) // explicit private opt-in must not unlock metadata
		if !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("%q: want metadata block even with allowPrivate, got %v", raw, err)
		}
	}
}

func TestUnicodeDotHostNormalization(t *testing.T) {
	// Browsers apply IDNA/domain mapping to ideographic/full-width dots and full-width letters and digits, so these
	// must classify like their ASCII equivalents rather than as ordinary DNS names.
	for _, raw := range []string{
		"http://169。254。169。254/latest/meta-data/",
		"http://169．254．169．254/",
		"http://169｡254｡169｡254/",
		"http://169。254。0。23/",
		"http://metadata。google。internal/computeMetadata/v1/",
		"http://ｍｅｔａｄａｔａ。google。internal/",
	} {
		if _, err := Validate(raw, true); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("%q: want metadata block after Unicode normalization, got %v", raw, err)
		}
	}

	if _, err := Validate("http://10。0。0。5/", false); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("unicode-dot private literal should require consent, got %v", err)
	}
	d, err := Validate("http://10。0。0。5/", true)
	if err != nil || d.classification != ClassPrivate {
		t.Fatalf("consented unicode-dot literal should classify private, got %v %v", d, err)
	}
	if got := d.AuditHost()["host"]; got != "10.0.0.5" {
		t.Fatalf("audit host not normalized to ASCII: %v", got)
	}

	// A trailing ideographic dot is the same FQDN separator as ASCII: it is trimmed for DNS names and metadata is
	// still hard-blocked. On an IP literal it remains a non-canonical trailing-dot form and is refused.
	if _, err := Validate("http://169.254.169.254。/", true); !errors.Is(err, ErrInvalidURL) {
		t.Fatalf("trailing fullwidth dot on an IP literal should be invalid, got %v", err)
	}
	if _, err := Validate("http://metadata.google.internal。/", true); !errors.Is(err, ErrMetadataBlocked) {
		t.Fatalf("trailing fullwidth dot on a metadata host should be blocked, got %v", err)
	}
}

func TestHexOnlyDNSLabelsAreNotIPLiterals(t *testing.T) {
	for _, host := range []string{"face.cafe", "dead.beef", "cafe.face", "deadbeef.internal", "0xdeadbeef.example"} {
		if isIPLiteralish(host) {
			t.Fatalf("%s is a valid hex-letter DNS name and must not be treated as an IP literal", host)
		}
	}
	for _, host := range []string{"0x7f.0.0.1", "0x7f000001", "0xdeadbeef", "0177.0.0.1", "127.1", "2130706433"} {
		if !isIPLiteralish(host) {
			t.Fatalf("%s must be recognized as an IP attempt", host)
		}
	}
	r := fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}
	d, err := Validate("http://face.cafe/", false, WithResolver(r))
	if err != nil {
		t.Fatalf("hex-only DNS label should resolve as a name, got %v", err)
	}
	if d.classification != ClassPublic {
		t.Fatalf("want public classification for face.cafe, got %q", d.classification)
	}
}

func TestRequireResolutionFailsClosed(t *testing.T) {
	for _, resolver := range []fakeResolver{{err: errors.New("nxdomain")}, {}} {
		_, err := Validate("https://example.com/", false, WithRequireResolution(), WithResolver(resolver))
		if !errors.Is(err, ErrResolutionFailed) {
			t.Fatalf("want ErrResolutionFailed, got %v", err)
		}
	}
	// Without the option, a lookup failure still allows the browser to resolve as before.
	d, err := Validate("https://example.com/", false, WithResolver(fakeResolver{err: errors.New("nxdomain")}))
	if err != nil || d.classification != ClassPublic {
		t.Fatalf("resolution failure should remain non-blocking, got %v %v", d, err)
	}
}

func TestCheckResolutionRejectsRebindingAndRestrictedAnswers(t *testing.T) {
	dec, err := Validate("https://example.com/", false,
		WithRequireResolution(), WithResolver(fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}))
	if err != nil {
		t.Fatal(err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("93.184.216.34")}, false); err != nil {
		t.Fatalf("same public set should pass, got %v", err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("93.184.216.35")}, false); !errors.Is(err, ErrResolutionChanged) {
		t.Fatalf("changed set should be ErrResolutionChanged, got %v", err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("10.0.0.9")}, false); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("private answer should be blocked, got %v", err)
	}
	if err := dec.CheckResolution([]net.IPAddr{ip("169.254.169.254")}, true); !errors.Is(err, ErrMetadataBlocked) {
		t.Fatalf("metadata answer must stay blocked even with consent, got %v", err)
	}
}

func TestCanonicalURLNormalizesUnicodeDots(t *testing.T) {
	d, err := Validate("http://face。cafe/path?q=1#f", false,
		WithResolver(fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.CanonicalURL(); got != "http://face.cafe/path?q=1#f" {
		t.Fatalf("canonical URL = %q", got)
	}
}

func TestPrivateNetworkRequiresConsent(t *testing.T) {
	private := []string{
		"http://127.0.0.1:3000/",
		"http://localhost:3000/",
		"http://10.0.0.5/",
		"http://172.16.0.1/",
		"http://192.168.1.1/",
		"http://169.254.1.1/",
		"http://[fe80::1]/",
		"http://[::1]/",
	}
	for _, raw := range private {
		if _, err := Validate(raw, false); !errors.Is(err, ErrPrivateBlocked) {
			t.Fatalf("%q: want private block by default, got %v", raw, err)
		}
		d, err := Validate(raw, true)
		if err != nil || d.classification != ClassPrivate {
			t.Fatalf("%q: explicit consent should allow, got %v %v", raw, d, err)
		}
	}
}

func TestUnspecifiedULALinkLocalAndMulticastBlocked(t *testing.T) {
	private := []string{
		"http://0.0.0.0/",         // unspecified IPv4
		"http://[::]/",            // unspecified IPv6
		"http://[fd12::1]/",       // IPv6 unique-local (fc00::/7)
		"http://224.0.0.1/",       // IPv4 multicast
		"http://[ff02::1]/",       // IPv6 link-local multicast
		"http://239.255.255.255/", // IPv4 admin-scoped multicast
	}
	for _, raw := range private {
		if _, err := Validate(raw, false); !errors.Is(err, ErrPrivateBlocked) {
			t.Fatalf("%q: want private block by default, got %v", raw, err)
		}
		d, err := Validate(raw, true)
		if err != nil || d.classification != ClassPrivate {
			t.Fatalf("%q: explicit consent should allow, got %v %v", raw, d, err)
		}
	}
}

func TestDNSResolutionClassification(t *testing.T) {
	// A public name that resolves to a private address is treated as private (SSRF/DNS rebinding).
	r := fakeResolver{ips: []net.IPAddr{ip("10.1.2.3")}}
	if _, err := Validate("https://rebind.example/", false, WithResolver(r)); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("want private block for rebinding name, got %v", err)
	}
	d, err := Validate("https://rebind.example/", true, WithResolver(r))
	if err != nil || !d.resolvedPrivate {
		t.Fatalf("consent should allow and mark resolved private, got %v %v", d, err)
	}

	// A name resolving to metadata is hard-blocked even with consent.
	m := fakeResolver{ips: []net.IPAddr{ip("169.254.169.254")}}
	if _, err := Validate("http://metadata.example/", true, WithResolver(m)); !errors.Is(err, ErrMetadataBlocked) {
		t.Fatalf("want metadata block via DNS, got %v", err)
	}

	// A name resolving publicly is public.
	pub := fakeResolver{ips: []net.IPAddr{ip("93.184.216.34")}}
	if d, err := Validate("https://example.com/", false, WithResolver(pub)); err != nil || d.classification != ClassPublic {
		t.Fatalf("want public, got %v %v", d, err)
	}
}

func TestAuditHostOmitsSecrets(t *testing.T) {
	d, err := Validate("https://example.com:8443/path?q=1#frag", false, WithResolver(fakeResolver{err: errors.New("x")}))
	if err != nil {
		t.Fatal(err)
	}
	audit := d.AuditHost()
	if audit["host"] != "example.com" || audit["port"] != "8443" {
		t.Fatalf("unexpected audit %v", audit)
	}
	for k := range audit {
		if k == "error" || k == "query" || k == "fragment" {
			t.Fatalf("audit leaked %s", k)
		}
	}
}

func TestNonCanonicalAndZoneIPsRejected(t *testing.T) {
	bad := []string{
		"http://169.254.169.254./",
		"http://127.0.0.1./",
		"http://2130706433/",
		"http://0177.0.0.1/",
		"http://0x7f000001/",
		"http://0x7f.0.0.1/",
		"http://127.1/",
		"http://[fe80::1%eth0]/",
		"http://[fe80::1%25eth0]/",
	}
	for _, raw := range bad {
		if _, err := Validate(raw, true); !errors.Is(err, ErrInvalidURL) {
			t.Fatalf("%q: want ErrInvalidURL, got %v", raw, err)
		}
	}
}

func TestCGNATAndTencentMetadata(t *testing.T) {
	if _, err := Validate("http://100.64.0.1/", false); !errors.Is(err, ErrPrivateBlocked) {
		t.Fatalf("CGNAT default blocked: %v", err)
	}
	d, err := Validate("http://100.64.0.1/", true)
	if err != nil || d.classification != ClassPrivate {
		t.Fatalf("CGNAT explicit allow: %v %v", d, err)
	}
	for _, raw := range []string{
		"http://169.254.0.23/latest/meta-data/",
		"http://metadata.tencentyun.com/latest/meta-data/",
	} {
		if _, err := Validate(raw, true); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("%q metadata hard block even with consent: %v", raw, err)
		}
	}
}

// TestValidatePropertyInvariants is a property test over malformed, public, private, metadata and
// cloud-literal hosts and random URLs. Every generated input must satisfy the same policy invariants.
func TestValidatePropertyInvariants(t *testing.T) {
	validators := []string{"http", "https", "ftp", "file", "javascript"}
	publicHosts := []string{"example.com", "www.example.org", "8.8.8.8", "93.184.216.34"}
	privateHosts := []string{
		"127.0.0.1", "10.0.0.1", "172.16.4.4", "192.168.1.1", "169.254.10.10",
		"100.64.0.1", "100.127.255.255", "0.0.0.0", "[::1]", "[::]", "[fd12::1]",
		"[fe80::1]", "224.0.0.1", "[ff02::1]", "239.255.255.255",
	}
	metadataHosts := []string{
		"169.254.169.254", "169.254.0.23", "169.254.42.42", "100.100.100.200",
		"metadata.tencentyun.com", "metadata.google.internal", "[fd00:ec2::254]",
	}
	malformedHosts := []string{
		"2130706433", "0177.0.0.1", "0x7f000001", "127.1",
		"169.254.169.254.", "[fe80::1%eth0]",
	}
	pools := [][]string{publicHosts, privateHosts, metadataHosts, malformedHosts}

	rapid.Check(t, func(t *rapid.T) {
		scheme := rapid.SampledFrom(validators).Draw(t, "scheme")
		pool := rapid.IntRange(0, len(pools)-1).Draw(t, "pool")
		host := rapid.SampledFrom(pools[pool]).Draw(t, "host")
		allowPrivate := rapid.Bool().Draw(t, "allowPrivate")
		path := rapid.StringMatching(`/[a-z0-9/]{0,12}`).Draw(t, "path")
		query := rapid.StringMatching(`[a-z0-9]{0,10}`).Draw(t, "query")
		raw := fmt.Sprintf("%s://%s%s?secret=%s#frag", scheme, host, path, query)

		dec, err := Validate(raw, allowPrivate, WithResolver(fakeResolver{err: errors.New("no dns")}))

		if scheme != "http" && scheme != "https" {
			if !errors.Is(err, ErrInvalidURL) {
				t.Fatalf("%s: unsupported scheme must be invalid, got %v", raw, err)
			}
			return
		}
		switch pool {
		case 1: // private literals
			if !allowPrivate {
				if !errors.Is(err, ErrPrivateBlocked) {
					t.Fatalf("%s: want private block, got %v", raw, err)
				}
			} else if err != nil || dec == nil || dec.classification != ClassPrivate {
				t.Fatalf("%s: private host with consent should pass, dec=%v err=%v", raw, dec, err)
			}
		case 2: // metadata is hard-blocked regardless of consent
			if !errors.Is(err, ErrMetadataBlocked) {
				t.Fatalf("%s: metadata must be blocked even with consent, got %v", raw, err)
			}
			if dec == nil || dec.classification != ClassMetadata {
				t.Fatalf("%s: metadata decision must be classified", raw)
			}
		case 3: // non-canonical IP attempts fail closed
			if !errors.Is(err, ErrInvalidURL) {
				t.Fatalf("%s: malformed IP literal must be invalid, got %v", raw, err)
			}
		default: // public
			if err != nil {
				t.Fatalf("%s: public host should pass with fake resolver, got %v", raw, err)
			}
			if dec == nil || dec.classification != ClassPublic {
				t.Fatalf("%s: public classification expected, dec=%v", raw, dec)
			}
		}

		if dec != nil {
			audit := dec.AuditHost()
			for key := range audit {
				switch key {
				case "scheme", "host", "port":
				default:
					t.Fatalf("%s: audit host leaked field %q: %v", raw, key, audit)
				}
			}
			// The audit row may only carry scheme/host/port, and host is the bare hostname, never the URL with
			// path/query/fragment/userinfo. Compare structurally instead of substring matching (a short query token
			// can coincidentally occur inside a hostname).
			if host, ok := audit["host"].(string); ok {
				parsed, perr := url.Parse(raw)
				if perr == nil && host != strings.ToLower(parsed.Hostname()) {
					t.Fatalf("%s: audit host %q must equal hostname %q: %v", raw, host, parsed.Hostname(), audit)
				}
				if strings.ContainsAny(host, "/?#@") {
					t.Fatalf("%s: audit host contains URL delimiters: %v", raw, audit)
				}
			}
		}
	})
}

func TestCanonicalURLPreservesIPv6Brackets(t *testing.T) {
	cases := []struct {
		name         string
		raw          string
		allowPrivate bool
		want         string
	}{
		{
			name: "public IPv6 without port",
			raw:  "http://[2001:db8::1]/path?q=1#f",
			want: "http://[2001:db8::1]/path?q=1#f",
		},
		{
			name:         "loopback IPv6 without port",
			raw:          "http://[::1]/app",
			allowPrivate: true,
			want:         "http://[::1]/app",
		},
		{
			name: "public IPv6 with port",
			raw:  "http://[2001:db8::1]:8443/x?q=1#f",
			want: "http://[2001:db8::1]:8443/x?q=1#f",
		},
		{
			name:         "loopback IPv6 with port",
			raw:          "http://[::1]:8443/app",
			allowPrivate: true,
			want:         "http://[::1]:8443/app",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// IP literals must never call the resolver; an erroring fake proves it is not used.
			r := fakeResolver{err: errors.New("dns must not be used for IP literals")}
			dec, err := Validate(tc.raw, tc.allowPrivate, WithResolver(r))
			if err != nil {
				t.Fatalf("Validate(%q): %v", tc.raw, err)
			}
			got := dec.CanonicalURL()
			if got != tc.want {
				t.Fatalf("CanonicalURL() = %q, want %q", got, tc.want)
			}
			// Round-trip: the canonical URL validates again and canonicalizes identically.
			dec2, err := Validate(got, tc.allowPrivate, WithResolver(r))
			if err != nil {
				t.Fatalf("Validate(canonical %q): %v", got, err)
			}
			if got2 := dec2.CanonicalURL(); got2 != tc.want {
				t.Fatalf("round-trip CanonicalURL() = %q, want %q", got2, tc.want)
			}
			if tc.allowPrivate {
				if _, err := Validate(tc.raw, false, WithResolver(r)); !errors.Is(err, ErrPrivateBlocked) {
					t.Fatalf("Validate(%q, false): want ErrPrivateBlocked, got %v", tc.raw, err)
				}
			}
		})
	}
}

type urlClassificationFixture struct {
	Version int `json:"version"`
	Cases   []struct {
		Name     string `json:"name"`
		URL      string `json:"url"`
		Expected string `json:"expected"`
	} `json:"cases"`
}

type fixtureResolver struct{}

func (fixtureResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	if host == "localhost" {
		return []net.IPAddr{ip("127.0.0.1")}, nil
	}
	return []net.IPAddr{ip("93.184.216.34")}, nil
}

func fixtureClassification(raw string, allowPrivate bool) (string, error) {
	dec, err := Validate(raw, allowPrivate, WithRequireResolution(), WithResolver(fixtureResolver{}))
	switch {
	case errors.Is(err, ErrInvalidURL), errors.Is(err, ErrResolutionFailed):
		return "invalid", err
	case errors.Is(err, ErrMetadataBlocked):
		return "metadata", err
	case errors.Is(err, ErrPrivateBlocked):
		return "private", err
	case err != nil:
		return "", err
	case dec == nil:
		return "invalid", ErrInvalidURL
	default:
		return dec.classification, nil
	}
}

func TestSharedURLClassificationFixture(t *testing.T) {
	data, err := os.ReadFile("../../../spec/fixtures/link-routing/url-classification.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture urlClassificationFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != 1 {
		t.Fatalf("fixture version = %d, want 1", fixture.Version)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("fixture has no cases")
	}
	seen := map[string]bool{}
	for _, tc := range fixture.Cases {
		if tc.Name == "" {
			t.Fatal("fixture case has an empty name")
		}
		if seen[tc.Name] {
			t.Fatalf("duplicate fixture case name %q", tc.Name)
		}
		seen[tc.Name] = true
		switch tc.Expected {
		case ClassPublic, ClassPrivate, ClassMetadata, "invalid":
		default:
			t.Fatalf("%s: unexpected expected classification %q", tc.Name, tc.Expected)
		}
		got, err := fixtureClassification(tc.URL, true)
		if got != tc.Expected {
			t.Fatalf("%s (%q): classification = %q, want %q (err=%v)", tc.Name, tc.URL, got, tc.Expected, err)
		}
		// Fail-closed consent invariants shared by both implementations.
		switch tc.Expected {
		case ClassPublic:
			for _, allow := range []bool{false, true} {
				dec, err := Validate(tc.URL, allow, WithRequireResolution(), WithResolver(fixtureResolver{}))
				if err != nil || dec == nil || dec.classification != ClassPublic {
					t.Fatalf("%s (%q, allowPrivate=%v): want public, dec=%v err=%v", tc.Name, tc.URL, allow, dec, err)
				}
			}
		case ClassPrivate:
			if _, err := Validate(tc.URL, false, WithRequireResolution(), WithResolver(fixtureResolver{})); !errors.Is(err, ErrPrivateBlocked) {
				t.Fatalf("%s (%q): without consent want ErrPrivateBlocked, got %v", tc.Name, tc.URL, err)
			}
			dec, err := Validate(tc.URL, true, WithRequireResolution(), WithResolver(fixtureResolver{}))
			if err != nil || dec == nil || dec.classification != ClassPrivate {
				t.Fatalf("%s (%q, allowPrivate=true): want private, dec=%v err=%v", tc.Name, tc.URL, dec, err)
			}
		case ClassMetadata:
			for _, allow := range []bool{false, true} {
				if _, err := Validate(tc.URL, allow, WithRequireResolution(), WithResolver(fixtureResolver{})); !errors.Is(err, ErrMetadataBlocked) {
					t.Fatalf("%s (%q, allowPrivate=%v): want ErrMetadataBlocked, got %v", tc.Name, tc.URL, allow, err)
				}
			}
		case "invalid":
			for _, allow := range []bool{false, true} {
				if _, err := Validate(tc.URL, allow, WithRequireResolution(), WithResolver(fixtureResolver{})); !errors.Is(err, ErrInvalidURL) {
					t.Fatalf("%s (%q, allowPrivate=%v): want ErrInvalidURL, got %v", tc.Name, tc.URL, allow, err)
				}
			}
		}
	}
}

var (
	checkResolutionPublicIPs = []net.IP{
		net.ParseIP("93.184.216.34"),
		net.ParseIP("8.8.8.8"),
		net.ParseIP("1.1.1.1"),
		net.ParseIP("2606:4700:4700::1111"),
		net.ParseIP("2001:4860:4860::8888"),
	}
	checkResolutionPrivateIPs = []net.IP{
		net.ParseIP("127.0.0.1"),
		net.ParseIP("10.0.0.1"),
		net.ParseIP("172.16.4.4"),
		net.ParseIP("192.168.1.1"),
		net.ParseIP("169.254.10.10"),
		net.ParseIP("100.64.0.1"),
		net.ParseIP("0.0.0.0"),
		net.ParseIP("::1"),
		net.ParseIP("::"),
		net.ParseIP("fd12::1"),
		net.ParseIP("fe80::1"),
		net.ParseIP("224.0.0.1"),
		net.ParseIP("ff02::1"),
	}
	checkResolutionMetadataIPs = []net.IP{
		net.ParseIP("169.254.169.254"),
		net.ParseIP("169.254.0.23"),
		net.ParseIP("169.254.42.42"),
		net.ParseIP("100.100.100.200"),
		net.ParseIP("fd00:ec2::254"),
		net.ParseIP("fd20:ce::254"),
	}
)

// ipAddrVariant encodes an address in its 4-byte form or its 16-byte IPv4-mapped form. Both normalize to the same
// netip.Addr, so a resolution answer must be accepted regardless of which representation the resolver returned.
func ipAddrVariant(addr net.IP, mapped bool) net.IPAddr {
	if v4 := addr.To4(); v4 != nil {
		if mapped {
			return net.IPAddr{IP: net.ParseIP(v4.String())}
		}
		return net.IPAddr{IP: append(net.IP(nil), v4...)}
	}
	return net.IPAddr{IP: append(net.IP(nil), addr...)}
}

func drawIPAddr(t *rapid.T, label string, pool []net.IP) net.IPAddr {
	base := rapid.SampledFrom(pool).Draw(t, label)
	return ipAddrVariant(base, rapid.Bool().Draw(t, label+"_mapped"))
}

func drawIPAddrs(t *rapid.T, label string, pool []net.IP) []net.IPAddr {
	n := rapid.IntRange(1, 4).Draw(t, label+"_count")
	out := make([]net.IPAddr, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, drawIPAddr(t, fmt.Sprintf("%s_%d", label, i), pool))
	}
	return out
}

func shuffleIPAddrs(t *rapid.T, addrs []net.IPAddr, label string) []net.IPAddr {
	out := append([]net.IPAddr(nil), addrs...)
	for i := len(out) - 1; i > 0; i-- {
		j := rapid.IntRange(0, i).Draw(t, fmt.Sprintf("%s_%d", label, i))
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// TestCheckResolutionPropertyEquivalentMultiset checks that an equivalent multiset (shuffled order, repeated entries,
// 4-byte or IPv4-mapped representations) passes whenever the validated set satisfied allowPrivate.
func TestCheckResolutionPropertyEquivalentMultiset(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		pool := append(append([]net.IP(nil), checkResolutionPublicIPs...), checkResolutionPrivateIPs...)
		base := drawIPAddrs(t, "base", pool)
		hasPrivate := false
		for _, addr := range base {
			if isPrivateishAddr(mustAddr(t, addr.IP)) {
				hasPrivate = true
			}
		}
		// Repeat an entry to exercise multiset multiplicities.
		if dup := rapid.IntRange(0, 2).Draw(t, "duplicates"); dup > 0 {
			for i := 0; i < dup; i++ {
				base = append(base, ipAddrVariant(base[0].IP, rapid.Bool().Draw(t, fmt.Sprintf("dup_mapped_%d", i))))
			}
		}
		allowPrivate := rapid.Bool().Draw(t, "allowPrivate")
		if hasPrivate && !allowPrivate {
			if _, err := Validate("https://example.com/", false, WithRequireResolution(), WithResolver(fakeResolver{ips: base})); !errors.Is(err, ErrPrivateBlocked) {
				t.Fatalf("private resolution without consent: want ErrPrivateBlocked, got %v", err)
			}
			return
		}
		dec, err := Validate("https://example.com/", allowPrivate, WithRequireResolution(), WithResolver(fakeResolver{ips: base}))
		if err != nil {
			t.Fatalf("Validate(allowPrivate=%v) with resolved set: %v", allowPrivate, err)
		}
		second := shuffleIPAddrs(t, base, "shuffle")
		for i := range second {
			second[i] = ipAddrVariant(second[i].IP, rapid.Bool().Draw(t, fmt.Sprintf("second_mapped_%d", i)))
		}
		if err := dec.CheckResolution(second, allowPrivate); err != nil {
			t.Fatalf("equivalent multiset (allowPrivate=%v) must pass, got %v", allowPrivate, err)
		}
	})
}

// TestCheckResolutionPropertyChangedSet checks that adding or removing addresses fails closed as a changed answer.
func TestCheckResolutionPropertyChangedSet(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := drawIPAddrs(t, "base", checkResolutionPublicIPs)
		allowPrivate := rapid.Bool().Draw(t, "allowPrivate")
		dec, err := Validate("https://example.com/", allowPrivate, WithRequireResolution(), WithResolver(fakeResolver{ips: base}))
		if err != nil {
			t.Fatalf("Validate: %v", err)
		}
		var fresh []net.IPAddr
		switch rapid.IntRange(0, 2).Draw(t, "change") {
		case 0: // add an entry (including a duplicate)
			fresh = append(append([]net.IPAddr(nil), base...), drawIPAddr(t, "added", checkResolutionPublicIPs))
		case 1: // remove an entry when possible, otherwise add one
			if len(base) > 1 {
				fresh = append([]net.IPAddr(nil), base[1:]...)
			} else {
				fresh = append(append([]net.IPAddr(nil), base...), drawIPAddr(t, "added", checkResolutionPublicIPs))
			}
		default: // replace an entry with a different public address
			first := base[0].IP.String()
			candidates := make([]net.IP, 0, len(checkResolutionPublicIPs))
			for _, candidate := range checkResolutionPublicIPs {
				if candidate.String() != first {
					candidates = append(candidates, candidate)
				}
			}
			replacement := rapid.SampledFrom(candidates).Draw(t, "replacement")
			fresh = append([]net.IPAddr{ipAddrVariant(replacement, rapid.Bool().Draw(t, "replacement_mapped"))}, base[1:]...)
		}
		if err := dec.CheckResolution(fresh, allowPrivate); !errors.Is(err, ErrResolutionChanged) {
			t.Fatalf("changed public set must return ErrResolutionChanged, got %v (base=%v fresh=%v)", err, base, fresh)
		}
		// Duplicate count changes alone are also a changed multiset.
		if err := dec.CheckResolution(append(append([]net.IPAddr(nil), base...), base[0]), allowPrivate); !errors.Is(err, ErrResolutionChanged) {
			t.Fatalf("added duplicate must return ErrResolutionChanged, got %v", err)
		}
	})
}

// TestCheckResolutionPropertyMetadata checks that a metadata answer is always rejected regardless of allowPrivate.
func TestCheckResolutionPropertyMetadata(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		allowPrivate := rapid.Bool().Draw(t, "allowPrivate")
		// Initial validation with metadata fails closed regardless of consent.
		initial := drawIPAddrs(t, "initial_metadata", checkResolutionMetadataIPs)
		if _, err := Validate("https://example.com/", allowPrivate, WithRequireResolution(), WithResolver(fakeResolver{ips: initial})); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("metadata resolution must return ErrMetadataBlocked, got %v", err)
		}
		// A decision validated on public answers rejects a later metadata answer for either allowPrivate value.
		base := drawIPAddrs(t, "base", checkResolutionPublicIPs)
		dec, err := Validate("https://example.com/", allowPrivate, WithRequireResolution(), WithResolver(fakeResolver{ips: base}))
		if err != nil {
			t.Fatalf("Validate public base: %v", err)
		}
		meta := drawIPAddrs(t, "meta", checkResolutionMetadataIPs)
		fresh := append(append([]net.IPAddr(nil), base...), meta...)
		if err := dec.CheckResolution(fresh, allowPrivate); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("metadata answer with allowPrivate=%v must return ErrMetadataBlocked, got %v", allowPrivate, err)
		}
		if err := dec.CheckResolution(meta, allowPrivate); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("metadata-only answer with allowPrivate=%v must return ErrMetadataBlocked, got %v", allowPrivate, err)
		}
		// Even an authorized private decision cannot be upgraded to metadata.
		privateBase := drawIPAddrs(t, "private_base", checkResolutionPrivateIPs)
		privateDec, err := Validate("https://example.com/", true, WithRequireResolution(), WithResolver(fakeResolver{ips: privateBase}))
		if err != nil {
			t.Fatalf("Validate private base with consent: %v", err)
		}
		if err := privateDec.CheckResolution(append(append([]net.IPAddr(nil), privateBase...), meta...), true); !errors.Is(err, ErrMetadataBlocked) {
			t.Fatalf("metadata answer after consented private resolution must return ErrMetadataBlocked, got %v", err)
		}
	})
}

// TestCheckResolutionPropertyPrivateAllowance checks private/loopback answers: blocked without consent, accepted only
// for the same set with consent, and changed sets fail closed.
func TestCheckResolutionPropertyPrivateAllowance(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		privateBase := drawIPAddrs(t, "private_base", checkResolutionPrivateIPs)
		if _, err := Validate("https://example.com/", false, WithRequireResolution(), WithResolver(fakeResolver{ips: privateBase})); !errors.Is(err, ErrPrivateBlocked) {
			t.Fatalf("private resolution without consent must return ErrPrivateBlocked, got %v", err)
		}
		dec, err := Validate("https://example.com/", true, WithRequireResolution(), WithResolver(fakeResolver{ips: privateBase}))
		if err != nil || dec.classification != ClassPrivate || !dec.resolvedPrivate {
			t.Fatalf("private resolution with consent: dec=%v err=%v", dec, err)
		}
		same := shuffleIPAddrs(t, privateBase, "shuffle")
		if err := dec.CheckResolution(same, true); err != nil {
			t.Fatalf("same private set with consent must pass, got %v", err)
		}
		if err := dec.CheckResolution(same, false); !errors.Is(err, ErrPrivateBlocked) {
			t.Fatalf("same private set without consent must return ErrPrivateBlocked, got %v", err)
		}
		changed := append(append([]net.IPAddr(nil), privateBase...), privateBase[0])
		if err := dec.CheckResolution(changed, true); !errors.Is(err, ErrResolutionChanged) {
			t.Fatalf("changed private set with consent must return ErrResolutionChanged, got %v", err)
		}
		publicOnly := drawIPAddrs(t, "public_only", checkResolutionPublicIPs)
		if err := dec.CheckResolution(publicOnly, true); !errors.Is(err, ErrResolutionChanged) {
			t.Fatalf("private set replaced by public set must return ErrResolutionChanged, got %v", err)
		}
	})
}

// TestCheckResolutionPropertyIPLiteralSkipsDNS checks that decisions for IP literals never run the second DNS check.
func TestCheckResolutionPropertyIPLiteralSkipsDNS(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		literals := []struct {
			raw     string
			private bool
		}{
			{"http://93.184.216.34/x", false},
			{"http://[2606:4700:4700::1111]/x", false},
			{"https://[2001:db8::1]:8443/path", false},
			{"http://127.0.0.1:3000/", true},
			{"http://10.0.0.1/", true},
			{"http://[::1]/app", true},
			{"http://[fd12::1]/", true},
			{"http://[fe80::1]/", true},
			{"http://[::ffff:a00:1]/", true},
		}
		literal := rapid.SampledFrom(literals).Draw(t, "literal")
		allowPrivate := rapid.Bool().Draw(t, "allowPrivate")
		r := fakeResolver{err: errors.New("resolver must not run for IP literals")}
		if literal.private && !allowPrivate {
			if _, err := Validate(literal.raw, false, WithRequireResolution(), WithResolver(r)); !errors.Is(err, ErrPrivateBlocked) {
				t.Fatalf("%s without consent: want ErrPrivateBlocked, got %v", literal.raw, err)
			}
			return
		}
		dec, err := Validate(literal.raw, allowPrivate, WithRequireResolution(), WithResolver(r))
		if err != nil {
			t.Fatalf("%s: Validate: %v", literal.raw, err)
		}
		if dec.DNSName() {
			t.Fatalf("%s: IP literal must not be marked as a DNS name", literal.raw)
		}
		// Any second answer, including metadata, private, changed or empty, is skipped for IP literals.
		pools := [][]net.IP{checkResolutionPublicIPs, checkResolutionPrivateIPs, checkResolutionMetadataIPs}
		var second []net.IPAddr
		if rapid.Bool().Draw(t, "nonEmptySecond") {
			second = drawIPAddrs(t, "second", pools[rapid.IntRange(0, len(pools)-1).Draw(t, "second_pool")])
		}
		if err := dec.CheckResolution(second, allowPrivate); err != nil {
			t.Fatalf("%s: IP literal must skip DNS recheck, got %v", literal.raw, err)
		}
	})
}

func mustAddr(t *rapid.T, raw net.IP) netip.Addr {
	addr, ok := netip.AddrFromSlice(raw)
	if !ok {
		t.Fatalf("invalid IP in test pool: %v", raw)
	}
	return addr.Unmap()
}

func TestCheckAddr(t *testing.T) {
	mustParse := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	for _, tc := range []struct {
		addr         string
		allowPrivate bool
		want         error
	}{
		{"93.184.216.34", false, nil},
		{"10.0.0.5", false, ErrPrivateBlocked},
		{"10.0.0.5", true, nil},
		{"127.0.0.1", false, ErrPrivateBlocked},
		{"::1", false, ErrPrivateBlocked},
		{"100.64.0.1", false, ErrPrivateBlocked},
		{"169.254.1.1", false, ErrPrivateBlocked},
		{"169.254.169.254", false, ErrMetadataBlocked},
		{"169.254.169.254", true, ErrMetadataBlocked},
		{"100.100.100.200", true, ErrMetadataBlocked},
		{"fd00:ec2::254", true, ErrMetadataBlocked},
		{"::ffff:169.254.169.254", true, ErrMetadataBlocked},
	} {
		if err := CheckAddr(mustParse(tc.addr), tc.allowPrivate); !errors.Is(err, tc.want) {
			t.Errorf("CheckAddr(%s, %v) = %v, want %v", tc.addr, tc.allowPrivate, err, tc.want)
		}
	}
	if !errors.Is(CheckAddr(netip.Addr{}, false), ErrPrivateBlocked) {
		t.Error("invalid address must fail closed")
	}
	if got := MethodError(ErrMetadataBlocked); got != "link_metadata_blocked" {
		t.Errorf("MethodError(metadata) = %q", got)
	}
}

func TestCheckAddrMetadataEndpointsAndTransitionAddresses(t *testing.T) {
	m := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	metadata := []netip.Addr{
		m("169.254.169.254"),
		m("169.254.0.23"),
		m("100.100.100.200"),
		m("169.254.42.42"),
		m("168.63.129.16"),
		m("192.0.0.192"),
		m("169.254.170.2"),
		m("169.254.170.23"),
		m("fd00:ec2::254"),
		m("fd00:ec2::23"),
		m("fd20:ce::254"),
		m("fd00:c1::a9fe:a9fe"),
		m("fd00:42::42"),
		m("fd00:a9fe:a9fe::1"),
		m("fd00:100::100:200"),
		m("::ffff:168.63.129.16"),
		m("::ffff:192.0.0.192"),
	}
	transitions := []struct {
		raw   string
		allow bool
		want  error
	}{
		{"64:ff9b::a9fe:a9fe", false, ErrMetadataBlocked},
		{"64:ff9b::a9fe:a9fe", true, ErrMetadataBlocked},
		{"2002:a9fe:a9fe::1", true, ErrMetadataBlocked},
		{"2001::5601:5601", true, ErrMetadataBlocked},
		{"::a9fe:a9fe", true, ErrMetadataBlocked},
		{"::ffff:0:a9fe:a9fe", true, ErrMetadataBlocked},
		{"64:ff9b::a00:1", false, ErrPrivateBlocked},
		{"64:ff9b::a00:1", true, nil},
		{"2002:a00:1::1", false, ErrPrivateBlocked},
		{"2002:a00:1::1", true, nil},
		{"2001::f5ff:fffe", false, ErrPrivateBlocked},
		{"2001::f5ff:fffe", true, nil},
		{"::a00:1", false, ErrPrivateBlocked},
		{"::a00:1", true, nil},
		{"::ffff:0:a00:1", false, ErrPrivateBlocked},
		{"::ffff:0:a00:1", true, nil},
		{"64:ff9b::5db8:d822", false, nil},
		{"2002:5db8:d822::1", false, nil},
		{"::5db8:d822", false, nil},
		{"::ffff:0:5db8:d822", false, nil},
	}
	for _, addr := range metadata {
		for _, allow := range []bool{false, true} {
			if err := CheckAddr(addr, allow); !errors.Is(err, ErrMetadataBlocked) {
				t.Errorf("CheckAddr(%s, %v) = %v, want ErrMetadataBlocked", addr, allow, err)
			}
		}
	}
	for _, tc := range transitions {
		if err := CheckAddr(m(tc.raw), tc.allow); !errors.Is(err, tc.want) {
			t.Errorf("CheckAddr(%s, %v) = %v, want %v", tc.raw, tc.allow, err, tc.want)
		}
	}
}

func wrapTransition(form int, v4 netip.Addr) netip.Addr {
	a := v4.As4()
	var b [16]byte
	switch form {
	case 0: // NAT64 well-known 64:ff9b::/96
		b[0], b[1], b[2], b[3] = 0x00, 0x64, 0xff, 0x9b
		copy(b[12:], a[:])
	case 1: // 6to4 2002::/16
		b[0], b[1] = 0x20, 0x02
		copy(b[2:6], a[:])
	case 2: // Teredo 2001::/32, inverted in the last 32 bits
		b[0], b[1] = 0x20, 0x01
		for i := 0; i < 4; i++ {
			b[12+i] = ^a[i]
		}
	case 3: // IPv4-compatible ::/96
		copy(b[12:], a[:])
	case 4: // IPv4-translated ::ffff:0:0:0/96
		b[8], b[9] = 0xff, 0xff
		copy(b[12:], a[:])
	}
	return netip.AddrFrom16(b)
}

// TestCheckAddrProperty checks the metadata/private/public policy across address families, transition forms and
// explicit-private consent. Metadata is always refused; private-class addresses are refused only without consent.
func TestCheckAddrProperty(t *testing.T) {
	metadataV4 := []netip.Addr{
		netip.MustParseAddr("169.254.169.254"),
		netip.MustParseAddr("169.254.0.23"),
		netip.MustParseAddr("100.100.100.200"),
		netip.MustParseAddr("169.254.42.42"),
		netip.MustParseAddr("168.63.129.16"),
		netip.MustParseAddr("192.0.0.192"),
		netip.MustParseAddr("169.254.170.2"),
		netip.MustParseAddr("169.254.170.23"),
	}
	metadataV6 := []netip.Addr{
		netip.MustParseAddr("fd00:ec2::254"),
		netip.MustParseAddr("fd00:ec2::23"),
		netip.MustParseAddr("fd20:ce::254"),
		netip.MustParseAddr("fd00:c1::a9fe:a9fe"),
		netip.MustParseAddr("fd00:42::42"),
		netip.MustParseAddr("fd00:a9fe:a9fe::1"),
		netip.MustParseAddr("fd00:100::100:200"),
	}
	metadata := append(append([]netip.Addr(nil), metadataV4...), metadataV6...)
	rapid.Check(t, func(t *rapid.T) {
		allow := rapid.Bool().Draw(t, "allowPrivate")
		category := rapid.IntRange(0, 7).Draw(t, "category")
		var addr netip.Addr
		var want error
		switch category {
		case 0: // metadata endpoint, optionally wrapped in a transition form or IPv4-mapped IPv6
			base := rapid.SampledFrom(metadata).Draw(t, "metadata")
			addr = base
			if base.Is4() && rapid.Bool().Draw(t, "transition") {
				addr = wrapTransition(rapid.IntRange(0, 4).Draw(t, "form"), base)
			} else if base.Is4() && rapid.Bool().Draw(t, "mapped") {
				var mapped [16]byte
				mapped[10], mapped[11] = 0xff, 0xff
				a := base.As4()
				copy(mapped[12:], a[:])
				addr = netip.AddrFrom16(mapped)
			}
			want = ErrMetadataBlocked
		case 1: // private
			if rapid.Bool().Draw(t, "v6") {
				addr = netip.AddrFrom16([16]byte{0xfd, byte(rapid.IntRange(0, 255).Draw(t, "b1")), byte(rapid.IntRange(0, 255).Draw(t, "b2")), 1})
			} else {
				addr = netip.AddrFrom4([4]byte{10, byte(rapid.IntRange(0, 255).Draw(t, "b1")), byte(rapid.IntRange(0, 255).Draw(t, "b2")), 1})
			}
			want = ErrPrivateBlocked
			if allow {
				want = nil
			}
		case 2: // loopback
			if rapid.Bool().Draw(t, "v6") {
				addr = netip.MustParseAddr("::1")
			} else {
				addr = netip.AddrFrom4([4]byte{127, byte(rapid.IntRange(0, 255).Draw(t, "b1")), byte(rapid.IntRange(0, 255).Draw(t, "b2")), 1})
			}
			want = ErrPrivateBlocked
			if allow {
				want = nil
			}
		case 3: // link-local; exact cloud metadata addresses stay hard-blocked
			if rapid.Bool().Draw(t, "v6") {
				addr = netip.AddrFrom16([16]byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, byte(rapid.IntRange(1, 255).Draw(t, "b1"))})
			} else {
				addr = netip.AddrFrom4([4]byte{169, 254, byte(rapid.IntRange(1, 254).Draw(t, "b1")), byte(rapid.IntRange(1, 255).Draw(t, "b2"))})
			}
			want = ErrPrivateBlocked
			if allow {
				want = nil
			}
			if metadataAddrExact(addr) {
				want = ErrMetadataBlocked
			}
		case 4: // CGNAT
			addr = netip.AddrFrom4([4]byte{100, byte(rapid.IntRange(64, 127).Draw(t, "b1")), byte(rapid.IntRange(0, 255).Draw(t, "b2")), 1})
			want = ErrPrivateBlocked
			if allow {
				want = nil
			}
		case 5: // multicast
			if rapid.Bool().Draw(t, "v6") {
				addr = netip.MustParseAddr("ff02::1")
			} else {
				addr = netip.AddrFrom4([4]byte{224, 0, byte(rapid.IntRange(0, 255).Draw(t, "b1")), 1})
			}
			want = ErrPrivateBlocked
			if allow {
				want = nil
			}
		case 6: // unspecified
			if rapid.Bool().Draw(t, "v6") {
				addr = netip.IPv6Unspecified()
			} else {
				addr = netip.AddrFrom4([4]byte{0, byte(rapid.IntRange(0, 255).Draw(t, "b1")), byte(rapid.IntRange(0, 255).Draw(t, "b2")), 1})
			}
			want = ErrPrivateBlocked
			if allow {
				want = nil
			}
		case 7: // transition address carrying a metadata, private or public IPv4 address
			form := rapid.IntRange(0, 4).Draw(t, "form")
			inner := rapid.IntRange(0, 2).Draw(t, "inner")
			var v4 netip.Addr
			switch inner {
			case 0:
				v4 = rapid.SampledFrom(metadataV4).Draw(t, "metadata")
				want = ErrMetadataBlocked
			case 1:
				v4 = netip.AddrFrom4([4]byte{10, byte(rapid.IntRange(0, 255).Draw(t, "b1")), byte(rapid.IntRange(0, 255).Draw(t, "b2")), 1})
				want = ErrPrivateBlocked
				if allow {
					want = nil
				}
			default:
				v4 = netip.AddrFrom4([4]byte{93, 184, 216, 34})
				want = nil
			}
			addr = wrapTransition(form, v4)
		default:
			t.Fatalf("unreachable category %d", category)
		}
		if err := CheckAddr(addr, allow); !errors.Is(err, want) {
			t.Fatalf("CheckAddr(%s, %v) = %v, want %v (category %d)", addr, allow, err, want, category)
		}
	})
}
