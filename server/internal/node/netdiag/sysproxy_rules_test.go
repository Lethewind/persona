package netdiag

import (
	"slices"
	"strings"
	"testing"
)

// envMap collapses an environment slice the same way exec.Cmd does: the last value for a key wins.
func envMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func envKeyCount(env []string, key string) int {
	prefix := key + "="
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			n++
		}
	}
	return n
}

func TestFormatProxyURLValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		scheme string
		host   string
		port   string
		want   string
	}{
		{"ipv4", "http", "127.0.0.1", "7890", "http://127.0.0.1:7890"},
		{"hostname", "http", "proxy-1.example.com", "8080", "http://proxy-1.example.com:8080"},
		{"fqdn trailing dot", "http", "proxy.local.", "8080", "http://proxy.local.:8080"},
		{"ipv6 bare", "socks5h", "::1", "1080", "socks5h://[::1]:1080"},
		{"ipv6 bracketed", "http", "[2001:db8::1]", "7890", "http://[2001:db8::1]:7890"},
		{"ipv6 zone", "http", "fe80::1%en0", "7890", "http://[fe80::1%25en0]:7890"},
		{"port min", "http", "127.0.0.1", "1", "http://127.0.0.1:1"},
		{"port max", "http", "127.0.0.1", "65535", "http://127.0.0.1:65535"},
		{"port zero", "http", "127.0.0.1", "0", ""},
		{"port overflow", "http", "127.0.0.1", "65536", ""},
		{"port negative", "http", "127.0.0.1", "-1", ""},
		{"port plus sign", "http", "127.0.0.1", "+7890", ""},
		{"port leading zero", "http", "127.0.0.1", "07890", ""},
		{"port non-numeric", "http", "127.0.0.1", "abc", ""},
		{"empty host", "http", "", "7890", ""},
		{"host with scheme", "http", "http://127.0.0.1", "7890", ""},
		{"host with userinfo", "http", "user:pass@127.0.0.1", "7890", ""},
		{"host with path", "http", "127.0.0.1/path", "7890", ""},
		{"host with whitespace", "http", "proxy example.com", "7890", ""},
		{"host with control char", "http", "127.0.0.1\x00", "7890", ""},
		{"host with crlf", "http", "127.0.0.1\r\nX=1", "7890", ""},
		{"bracketed ipv4 rejected", "http", "[127.0.0.1]", "7890", ""},
		{"malformed ipv6", "http", "2001:db8:::1", "7890", ""},
		{"invalid ipv6 zone", "http", "fe80::1%en0/bad", "7890", ""},
		{"bogus numeric host", "http", "999.999.999.999", "7890", ""},
		{"leading hyphen host", "http", "-bad.example.com", "7890", ""},
		{"empty label host", "http", "bad..example.com", "7890", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := FormatProxyURL(tc.scheme, tc.host, tc.port); got != tc.want {
				t.Fatalf("FormatProxyURL(%q, %q, %q) = %q, want %q", tc.scheme, tc.host, tc.port, got, tc.want)
			}
		})
	}
}

func TestApplySystemProxyEnvMergesNoProxyAndSyncsCase(t *testing.T) {
	t.Parallel()
	fullProxy := SystemProxy{
		HTTP:       "http://127.0.0.1:7890",
		HTTPS:      "http://127.0.0.1:7890",
		SOCKS:      "socks5h://127.0.0.1:7890",
		Exceptions: []string{"127.0.0.1", "localhost", "192.0.2.0/24", ".local"},
	}

	t.Run("injects all enabled proxies and loopback-safe no_proxy", func(t *testing.T) {

		t.Parallel()
		base := []string{"PATH=/usr/bin"}
		orig := slices.Clone(base)
		got := ApplySystemProxyEnv(base, fullProxy)
		if !slices.Equal(base, orig) {
			t.Fatalf("input slice mutated: %v", base)
		}
		m := envMap(got)
		for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
			if m[k] != "http://127.0.0.1:7890" {
				t.Fatalf("%s = %q, want http://127.0.0.1:7890", k, m[k])
			}
			if envKeyCount(got, k) != 1 {
				t.Fatalf("%s appeared %d times in %v", k, envKeyCount(got, k), got)
			}
		}
		for _, k := range []string{"ALL_PROXY", "all_proxy"} {
			if m[k] != "socks5h://127.0.0.1:7890" {
				t.Fatalf("%s = %q, want socks5h://127.0.0.1:7890", k, m[k])
			}
		}
		wantNoProxy := "localhost,127.0.0.1,::1,192.0.2.0/24,.local"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("merges existing uppercase and lowercase NO_PROXY without losing loopback", func(t *testing.T) {

		t.Parallel()
		base := []string{"NO_PROXY=corp.example.com,127.0.0.1", "no_proxy=internal.example.org"}
		got := ApplySystemProxyEnv(base, fullProxy)
		m := envMap(got)
		wantNoProxy := "corp.example.com,127.0.0.1,internal.example.org,localhost,::1,192.0.2.0/24,.local"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("preserves wildcard NO_PROXY", func(t *testing.T) {

		t.Parallel()
		base := []string{"NO_PROXY=*"}
		got := ApplySystemProxyEnv(base, fullProxy)
		m := envMap(got)
		if m["NO_PROXY"] != "*" || m["no_proxy"] != "*" {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want *", m["NO_PROXY"], m["no_proxy"])
		}
	})

	t.Run("exclude simple hostnames adds single-label gateway host to NO_PROXY", func(t *testing.T) {

		t.Parallel()
		p := fullProxy
		p.ExcludeSimpleHostnames = true
		base := []string{"PATH=/usr/bin", "GOOGLE_GEMINI_BASE_URL=http://gateway:8080/v1beta"}
		got := ApplySystemProxyEnv(base, p)
		m := envMap(got)
		wantNoProxy := "localhost,127.0.0.1,::1,192.0.2.0/24,.local,gateway"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("exclude simple hostnames ignores multi-label or ip gateway hosts", func(t *testing.T) {

		t.Parallel()
		p := fullProxy
		p.ExcludeSimpleHostnames = true
		for _, baseURL := range []string{"https://gateway.example.com", "http://192.0.2.10:8080"} {
			got := ApplySystemProxyEnv([]string{"GOOGLE_GEMINI_BASE_URL=" + baseURL}, p)
			m := envMap(got)
			wantNoProxy := "localhost,127.0.0.1,::1,192.0.2.0/24,.local"
			if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
				t.Fatalf("baseURL=%q: NO_PROXY=%q no_proxy=%q, want %q", baseURL, m["NO_PROXY"], m["no_proxy"], wantNoProxy)
			}
		}
	})

	t.Run("exclude simple hostnames off does not add single-label gateway host", func(t *testing.T) {

		t.Parallel()
		base := []string{"PATH=/usr/bin", "GOOGLE_GEMINI_BASE_URL=http://gateway"}
		got := ApplySystemProxyEnv(base, fullProxy)
		m := envMap(got)
		wantNoProxy := "localhost,127.0.0.1,::1,192.0.2.0/24,.local"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("socks only does not set http or https proxy", func(t *testing.T) {

		t.Parallel()
		base := []string{"PATH=/usr/bin"}
		got := ApplySystemProxyEnv(base, SystemProxy{SOCKS: "socks5h://127.0.0.1:1080"})
		m := envMap(got)
		if m["ALL_PROXY"] != "socks5h://127.0.0.1:1080" || m["all_proxy"] != "socks5h://127.0.0.1:1080" {
			t.Fatalf("ALL_PROXY=%q all_proxy=%q", m["ALL_PROXY"], m["all_proxy"])
		}
		for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
			if _, ok := m[k]; ok {
				t.Fatalf("unexpected %s=%q in socks-only proxy env", k, m[k])
			}
		}
		if m["NO_PROXY"] != LoopbackNoProxy || m["no_proxy"] != LoopbackNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], LoopbackNoProxy)
		}
	})

	t.Run("disabled system proxy leaves env untouched", func(t *testing.T) {

		t.Parallel()
		base := []string{"PATH=/usr/bin"}
		got := ApplySystemProxyEnv(base, SystemProxy{Exceptions: []string{".local"}})
		if !slices.Equal(got, base) {
			t.Fatalf("disabled system proxy modified env: got %v, want %v", got, base)
		}
	})
}

func TestParseShellProxyOutput(t *testing.T) {
	t.Parallel()
	frame := func(pairs ...string) string {
		return ShellProxyBegin + strings.Join(pairs, "\x00") + ShellProxyEnd
	}
	tests := []struct {
		name string
		out  string
		want ShellProxy
	}{
		{
			name: "framed output ignores startup banner trailing trap and non-proxy secrets",
			out: "Welcome banner\n\x1b[32mhello\x1b[0m\n" +
				frame(
					"HTTP_PROXY=http://127.0.0.1:7890",
					"http_proxy=http://127.0.0.1:7890",
					"HTTPS_PROXY=http://127.0.0.1:7890",
					"https_proxy=http://127.0.0.1:7890",
					"ALL_PROXY=socks5://127.0.0.1:7891",
					"all_proxy=socks5://127.0.0.1:7891",
					"NO_PROXY=.corp.example.com,192.0.2.0/24",
					"no_proxy=localhost,127.0.0.1",
					"GEMINI_API_KEY=must-never-leak",
					"ANTHROPIC_API_KEY=must-never-leak",
				) + "\nexit trap noise\n",
			want: ShellProxy{
				HTTPProxy:       "http://127.0.0.1:7890",
				HTTPProxyLower:  "http://127.0.0.1:7890",
				HTTPSProxy:      "http://127.0.0.1:7890",
				HTTPSProxyLower: "http://127.0.0.1:7890",
				ALLProxy:        "socks5://127.0.0.1:7891",
				ALLProxyLower:   "socks5://127.0.0.1:7891",
				NoProxy:         ".corp.example.com,192.0.2.0/24",
				NoProxyLower:    "localhost,127.0.0.1",
			},
		},
		{
			name: "lowercase only clash shell export",
			out: frame(
				"HTTP_PROXY=",
				"http_proxy=http://127.0.0.1:7890",
				"HTTPS_PROXY=",
				"https_proxy=http://127.0.0.1:7890",
				"ALL_PROXY=",
				"all_proxy=socks5://127.0.0.1:7890",
				"NO_PROXY=",
				"no_proxy=",
			),
			want: ShellProxy{
				HTTPProxyLower:  "http://127.0.0.1:7890",
				HTTPSProxyLower: "http://127.0.0.1:7890",
				ALLProxyLower:   "socks5://127.0.0.1:7890",
			},
		},
		{
			name: "drops invalid proxy urls and poisoned no_proxy entries without dropping valid peers",
			out: frame(
				"HTTP_PROXY=http://127.0.0.1:0",
				"http_proxy=http://127.0.0.1:7890",
				"HTTPS_PROXY=file:///etc/passwd",
				"https_proxy=http://127.0.0.1:7890\r\nEVIL=1",
				"ALL_PROXY=socks5h://[::1]:1080",
				"all_proxy=$all_proxy",
				"NO_PROXY=.corp.example.com,*.local,bad\nEVIL=1,example.com/path,192.0.2/24,a;b,$(id),`id`,foo|bar,foo&bar,foo(1),localhost:8080",
				"no_proxy=*",
			),
			want: ShellProxy{
				HTTPProxyLower: "http://127.0.0.1:7890",
				ALLProxy:       "socks5h://[::1]:1080",
				NoProxy:        ".corp.example.com,.local,192.0.2.0/24,localhost:8080",
				NoProxyLower:   "*",
			},
		},
		{
			name: "missing end marker fails open to empty",
			out:  ShellProxyBegin + "HTTPS_PROXY=http://127.0.0.1:7890",
			want: ShellProxy{},
		},
		{
			name: "missing begin marker fails open to empty",
			out:  "HTTPS_PROXY=http://127.0.0.1:7890" + ShellProxyEnd,
			want: ShellProxy{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := ParseShellProxyOutput(tc.out)
			if got != tc.want {
				t.Fatalf("ParseShellProxyOutput() =\n  %+v\nwant\n  %+v", got, tc.want)
			}
		})
	}
}

func TestValidateShellProxyURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"http ipv4", "http://127.0.0.1:7890", "http://127.0.0.1:7890"},
		{"https trailing slash", "https://proxy.example.com:8443/", "https://proxy.example.com:8443/"},
		{"uppercase scheme", "HTTP://127.0.0.1:7890", "HTTP://127.0.0.1:7890"},
		{"trimmed spaces and tabs", " \thttp://127.0.0.1:7890\t ", "http://127.0.0.1:7890"},
		{"socks5", "socks5://127.0.0.1:7890", "socks5://127.0.0.1:7890"},
		{"socks5h ipv6", "socks5h://[::1]:7891", "socks5h://[::1]:7891"},
		{"ipv6 default port", "http://[2001:db8::1]", "http://[2001:db8::1]"},
		{"ipv6 zone", "http://[fe80::1%25en0]:7890", "http://[fe80::1%25en0]:7890"},
		{"userinfo auth", "http://alice:secret@proxy.example.com:8080", "http://alice:secret@proxy.example.com:8080"},
		{"default port hostname", "http://proxy.example.com", "http://proxy.example.com"},
		{"bare ipv4 host port", "127.0.0.1:7890", "127.0.0.1:7890"},
		{"bare ipv6 host port", "[::1]:7890", "[::1]:7890"},
		{"empty", "", ""},
		{"bare word", "direct", ""},
		{"unexpanded shell var", "$http_proxy", ""},
		{"port zero", "http://127.0.0.1:0", ""},
		{"port overflow", "http://127.0.0.1:65536", ""},
		{"port leading zero", "http://127.0.0.1:07890", ""},
		{"empty trailing colon", "http://127.0.0.1:", ""},
		{"empty ipv6 trailing colon", "http://[::1]:", ""},
		{"missing host", "http://:7890", ""},
		{"unsupported file scheme", "file:///etc/passwd", ""},
		{"unsupported ftp scheme", "ftp://proxy.example.com:21", ""},
		{"path rejected", "http://127.0.0.1:7890/evil", ""},
		{"query rejected", "http://127.0.0.1:7890?a=1", ""},
		{"empty query rejected", "http://127.0.0.1:7890?", ""},
		{"fragment rejected", "http://127.0.0.1:7890#x", ""},
		{"empty fragment rejected", "http://127.0.0.1:7890#", ""},
		{"crlf rejected", "http://127.0.0.1:7890\r\nX=1", ""},
		{"trailing newline rejected", "http://127.0.0.1:7890\n", ""},
		{"nul rejected", "http://127.0.0.1:7890\x00", ""},
		{"bracketed ipv4 rejected", "http://[127.0.0.1]:7890", ""},
		{"bracketed hostname rejected", "http://[proxy.example.com]:7890", ""},
		{"bare userinfo rejected", "user@127.0.0.1:7890", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ValidateShellProxyURL(tc.raw); got != tc.want {
				t.Fatalf("ValidateShellProxyURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestApplyShellProxyEnvSyncsCaseAndPreservesLoopbackNoProxy(t *testing.T) {
	t.Parallel()
	t.Run("lowercase only syncs uppercase and injects loopback no_proxy", func(t *testing.T) {
		t.Parallel()
		base := []string{"PATH=/usr/bin"}
		orig := slices.Clone(base)
		got := ApplyShellProxyEnv(base, ShellProxy{
			HTTPProxyLower:  "http://127.0.0.1:7890",
			HTTPSProxyLower: "http://127.0.0.1:7890",
			ALLProxyLower:   "socks5://127.0.0.1:7891",
		})
		if !slices.Equal(base, orig) {
			t.Fatalf("input slice mutated: %v", base)
		}
		m := envMap(got)
		for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
			if m[k] != "http://127.0.0.1:7890" {
				t.Fatalf("%s = %q, want http://127.0.0.1:7890", k, m[k])
			}
			if envKeyCount(got, k) != 1 {
				t.Fatalf("%s appeared %d times in %v", k, envKeyCount(got, k), got)
			}
		}
		for _, k := range []string{"ALL_PROXY", "all_proxy"} {
			if m[k] != "socks5://127.0.0.1:7891" {
				t.Fatalf("%s = %q, want socks5://127.0.0.1:7891", k, m[k])
			}
		}
		if m["NO_PROXY"] != LoopbackNoProxy || m["no_proxy"] != LoopbackNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], LoopbackNoProxy)
		}
	})

	t.Run("distinct upper and lower values stay distinct while merging base and shell NO_PROXY", func(t *testing.T) {

		t.Parallel()
		base := []string{"PATH=/usr/bin", "NO_PROXY=gateway.example.com,127.0.0.1"}
		got := ApplyShellProxyEnv(base, ShellProxy{
			HTTPSProxy:      "http://upper.example.com:8080",
			HTTPSProxyLower: "http://lower.example.com:8080",
			NoProxy:         ".corp.example.com,LOCALHOST",
			NoProxyLower:    "internal.example.org",
		})
		m := envMap(got)
		if m["HTTPS_PROXY"] != "http://upper.example.com:8080" || m["https_proxy"] != "http://lower.example.com:8080" {
			t.Fatalf("HTTPS_PROXY=%q https_proxy=%q", m["HTTPS_PROXY"], m["https_proxy"])
		}
		for _, k := range []string{"HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
			if _, ok := m[k]; ok {
				t.Fatalf("unexpected %s=%q when shell set only HTTPS proxy", k, m[k])
			}
		}
		wantNoProxy := "gateway.example.com,127.0.0.1,localhost,::1,.corp.example.com,internal.example.org"
		if m["NO_PROXY"] != wantNoProxy || m["no_proxy"] != wantNoProxy {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want %q", m["NO_PROXY"], m["no_proxy"], wantNoProxy)
		}
	})

	t.Run("no_proxy only or invalid urls leave env untouched", func(t *testing.T) {

		t.Parallel()
		base := []string{"PATH=/usr/bin"}
		for _, p := range []ShellProxy{
			{NoProxy: ".corp.example.com"},
			{HTTPSProxy: "file:///etc/passwd", NoProxy: ".corp.example.com"},
		} {
			if got := ApplyShellProxyEnv(base, p); !slices.Equal(got, base) {
				t.Fatalf("ApplyShellProxyEnv(%+v) modified env: got %v, want %v", p, got, base)
			}
		}
	})

	t.Run("preserves wildcard NO_PROXY from shell", func(t *testing.T) {

		t.Parallel()
		got := ApplyShellProxyEnv([]string{"PATH=/usr/bin"}, ShellProxy{
			HTTPSProxy: "http://127.0.0.1:7890",
			NoProxy:    "*",
		})
		m := envMap(got)
		if m["NO_PROXY"] != "*" || m["no_proxy"] != "*" {
			t.Fatalf("NO_PROXY=%q no_proxy=%q, want *", m["NO_PROXY"], m["no_proxy"])
		}
	})
}

func TestShellProxyTailBuffer(t *testing.T) {
	t.Parallel()
	b := NewShellProxyTailBuffer(10)
	_, _ = b.Write([]byte("abc"))
	if got := b.String(); got != "abc" {
		t.Fatalf("after 3B: got %q, want abc", got)
	}
	_, _ = b.Write([]byte("012345678"))
	if got := b.String(); got != "c012345678" {
		t.Fatalf("after wrap transition: got %q, want c012345678", got)
	}
	_, _ = b.Write([]byte("XYZ"))
	if got := b.String(); got != "2345678XYZ" {
		t.Fatalf("after ring wrap: got %q, want 2345678XYZ", got)
	}
	_, _ = b.Write([]byte("0123456789ABCDEF"))
	if got := b.String(); got != "6789ABCDEF" {
		t.Fatalf("after >=max write: got %q, want 6789ABCDEF", got)
	}
}

func TestSanitizeShellNoProxyAllowlist(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "keeps valid hosts suffixes ips cidrs ports and normalizes wildcard prefix",
			raw:  "localhost, 127.0.0.1, [::1], [::1]:8080, gateway, corp.example.com:8443, *.local, .corp.example.com, 192.0.2/24, 2001:db8::/32",
			want: "localhost,127.0.0.1,::1,[::1]:8080,gateway,corp.example.com:8443,.local,.corp.example.com,192.0.2.0/24,2001:db8::/32",
		},
		{
			name: "wildcard returns star",
			raw:  "localhost,*",
			want: "*",
		},
		{
			name: "rejects shell metacharacters controls zones and malformed tokens",
			raw:  "$(whoami),`id`,foo|bar,foo&bar,foo(bar),foo$bar,foo!bar,foo{bar},foo~bar,foo;bar,foo*bar,<local>,fe80::1%en0,example.com/path,bad\nEVIL=1,ok.example.com",
			want: "ok.example.com",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := SanitizeShellNoProxy(tc.raw); got != tc.want {
				t.Fatalf("SanitizeShellNoProxy(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
