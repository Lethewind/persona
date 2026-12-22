package netdiag

import (
	"strings"
	"testing"
)

func TestParseScutilProxyTopLevelAndPAC(t *testing.T) {
	out := `<dictionary> {
	ExceptionsList : <array> {
		0 : *.internal.example
		1 : 127.0.0.1
		2 : <local>
	}
	ExcludeSimpleHostnames : 1
	HTTPEnable : 1
	HTTPProxy : proxy.example.com
	HTTPPort : 8080
	HTTPSEnable : 1
	HTTPSProxy : secure.example.com
	HTTPSPort : 8443
	SOCKSEnable : 1
	SOCKSProxy : socks.example.com
	SOCKSPort : 1080
	__SCOPED__ : {
		HTTPEnable : 1
		HTTPProxy : scope.example.com
		HTTPPort : 9999
	}
}
`
	p := ParseScutilProxy(out)
	if p.HTTP != "http://proxy.example.com:8080" {
		t.Fatalf("HTTP = %q", p.HTTP)
	}
	if p.HTTPS != "http://secure.example.com:8443" {
		t.Fatalf("HTTPS = %q", p.HTTPS)
	}
	if p.SOCKS != "socks5h://socks.example.com:1080" {
		t.Fatalf("SOCKS = %q", p.SOCKS)
	}
	if !p.ExcludeSimpleHostnames {
		t.Fatal("ExcludeSimpleHostnames not parsed")
	}
	wantEx := []string{".internal.example", "127.0.0.1"}
	if strings.Join(p.Exceptions, ",") != strings.Join(wantEx, ",") {
		t.Fatalf("Exceptions = %#v", p.Exceptions)
	}

	pac := "ProxyAutoConfigEnable : 1\nHTTPEnable : 1\nHTTPProxy : x\nHTTPPort : 80\n"
	if got := ParseScutilProxy(pac); got.HasProxy() {
		t.Fatalf("PAC enabled should skip manual proxies, got %+v", got)
	}
}

func TestFormatProxyURLValidationBasic(t *testing.T) {
	cases := []struct {
		scheme, host, port, want string
	}{
		{"http", "proxy.example.com", "8080", "http://proxy.example.com:8080"},
		{"http", "127.0.0.1", "3128", "http://127.0.0.1:3128"},
		{"socks5h", "::1", "1080", "socks5h://[::1]:1080"},
		{"http", "bad host", "80", ""},
		{"http", "example.com", "0", ""},
		{"http", "example.com", "70000", ""},
		{"http", "example.com", "080", ""},
		{"http", "[::1", "80", ""},
		{"http", "exa mple.com", "80", ""},
	}
	for _, c := range cases {
		if got := FormatProxyURL(c.scheme, c.host, c.port); got != c.want {
			t.Errorf("FormatProxyURL(%q,%q,%q) = %q, want %q", c.scheme, c.host, c.port, got, c.want)
		}
	}
}

func TestNormalizeNoProxyTokenAllowlist(t *testing.T) {
	cases := map[string]string{
		"*":               "*",
		"*.example.com":   ".example.com",
		".example.com":    ".example.com",
		"localhost":       "localhost",
		"127.0.0.1":       "127.0.0.1",
		"198.51.100.0/24": "198.51.100.0/24",
		"192.0.2/24":      "192.0.2.0/24",
		"<local>":         "",
		"example.org":     "", // bare domain rejected for scutil exceptions
		"evil;rm -rf":     "",
		"127.0.0.1:8080":  "127.0.0.1:8080",
		"[::1]:8080":      "[::1]:8080",
		"2001:db8::1":     "2001:db8::1",
	}
	for in, want := range cases {
		if got := NormalizeNoProxyToken(in, false); got != want {
			t.Errorf("NormalizeNoProxyToken(%q) = %q, want %q", in, got, want)
		}
	}
	// Shell NO_PROXY allows bare hostnames.
	if got := NormalizeNoProxyToken("example.org", true); got != "example.org" {
		t.Errorf("bare shell host = %q", got)
	}
}

func TestApplySystemProxyEnvMergesAndSyncs(t *testing.T) {
	base := []string{"PATH=/bin", "NO_PROXY=existing.example"}
	p := SystemProxy{HTTP: "http://p:1", HTTPS: "http://p:2", Exceptions: []string{"*.corp.example"}}
	got := ApplySystemProxyEnv(base, p)
	if HasExplicitProxyEnv(base) {
		t.Fatal("base unexpectedly has proxy env")
	}
	if !HasExplicitProxyEnv(got) {
		t.Fatal("merged env should name proxy vars")
	}
	if LastEnvValue(got, "HTTP_PROXY") != "http://p:1" || LastEnvValue(got, "http_proxy") != "http://p:1" {
		t.Fatalf("HTTP upper/lower not synced: %v", got)
	}
	np := LastEnvValue(got, "NO_PROXY")
	for _, want := range []string{"existing.example", LoopbackNoProxy, ".corp.example"} {
		if !strings.Contains(np, want) {
			t.Fatalf("NO_PROXY %q missing %q", np, want)
		}
	}
	// Base is not mutated.
	if len(base) != 2 {
		t.Fatalf("base mutated: %v", base)
	}
	// An explicit empty proxy value still wins and short-circuits.
	explicit := []string{"HTTPS_PROXY="}
	if out := ApplySystemProxyEnv(explicit, p); len(out) != 1 {
		t.Fatalf("explicit empty proxy should be respected, got %v", out)
	}
}

func TestApplyShellProxyEnvCasePrecedence(t *testing.T) {
	p := ShellProxy{
		HTTPProxy:      "http://upper:1",
		HTTPProxyLower: "http://lower:2",
		NoProxy:        "a.example",
	}
	got := ApplyShellProxyEnv(nil, p)
	if LastEnvValue(got, "HTTP_PROXY") != "http://upper:1" {
		t.Fatalf("upper should win for HTTP_PROXY, got %q", LastEnvValue(got, "HTTP_PROXY"))
	}
	if LastEnvValue(got, "http_proxy") != "http://lower:2" {
		t.Fatalf("lower spelling should keep lower value, got %q", LastEnvValue(got, "http_proxy"))
	}
	if !strings.Contains(LastEnvValue(got, "NO_PROXY"), "a.example") {
		t.Fatalf("shell NO_PROXY missing: %v", got)
	}
}

func TestParseShellProxyOutputFramed(t *testing.T) {
	body := "HTTP_PROXY=http://h:1\000http_proxy=http://l:2\000NO_PROXY=*.corp\000UNKNOWN=x"
	out := ShellProxyBegin + body + ShellProxyEnd
	p := ParseShellProxyOutput(out)
	if p.HTTPProxy != "http://h:1" || p.HTTPProxyLower != "http://l:2" {
		t.Fatalf("parsed %+v", p)
	}
	if p.NoProxy != ".corp" {
		t.Fatalf("NoProxy = %q", p.NoProxy)
	}
	if ParseShellProxyOutput("no frame here").HasProxy() {
		t.Fatal("unframed output must be empty")
	}
	if ParseShellProxyOutput(ShellProxyBegin + "partial").HasProxy() {
		t.Fatal("incomplete frame must be empty")
	}
}

func TestValidateShellProxyURLBasic(t *testing.T) {
	ok := []string{"http://proxy:8080", "socks5h://user:pass@host:1080", "host:3128", "https://host/"}
	for _, in := range ok {
		if ValidateShellProxyURL(in) == "" {
			t.Errorf("expected valid %q", in)
		}
	}
	bad := []string{"ftp://host", "http://host:99999", "http://host with space", "http://host?q=1", "http://host/path", "http://[::1"}
	for _, in := range bad {
		if ValidateShellProxyURL(in) != "" {
			t.Errorf("expected invalid %q, got %q", in, ValidateShellProxyURL(in))
		}
	}
}

func TestShellProxyTailBufferSmallBuffer(t *testing.T) {
	b := NewShellProxyTailBuffer(4)
	if _, err := b.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if b.String() != "abc" {
		t.Fatalf("got %q want abc", b.String())
	}
	_, _ = b.Write([]byte("012345678"))
	if got := b.String(); got != "5678" {
		t.Fatalf("tail = %q want 5678", got)
	}
}

func TestMergeNoProxyStarAndDedup(t *testing.T) {
	if MergeNoProxy("*", "a") != "*" {
		t.Fatal("star must short-circuit")
	}
	if got := MergeNoProxy("A.Example, b", "a.example,c"); got != "A.Example,b,c" {
		t.Fatalf("merge = %q", got)
	}
}
