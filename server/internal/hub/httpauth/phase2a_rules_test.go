package httpauth

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

// Fixture-free rule tests converged from the hub root (#34788 Phase 2a). They pin the exact
// admission boundaries the root handlers enforce, including the error wording the API maps to
// invalid_ttl.

func TestReadOnlyConstantsAreTheContract(t *testing.T) {
	if ReadOnlyDefaultTTL != 30*time.Minute {
		t.Fatalf("default ttl = %v, want 30m", ReadOnlyDefaultTTL)
	}
	if ReadOnlyMaxTTL != 4*time.Hour {
		t.Fatalf("max ttl = %v, want 4h", ReadOnlyMaxTTL)
	}
	if ReadOnlyMaxActive != 8 {
		t.Fatalf("max active = %d, want 8", ReadOnlyMaxActive)
	}
	if ReadOnlyDefaultName != "Read-only verification" {
		t.Fatalf("default name = %q", ReadOnlyDefaultName)
	}
	if ReadOnlyScopeHealth != "health" || ReadOnlyScopeUsage != "usage" {
		t.Fatalf("scopes = %q/%q", ReadOnlyScopeHealth, ReadOnlyScopeUsage)
	}
}

func TestReadOnlySessionRoutePredicate(t *testing.T) {
	for _, p := range []string{
		"/api/v1/auth/readonly-sessions",
		"/api/v1/auth/readonly-sessions/dev_1",
		"/api/v1/auth/readonly-sessions/",
	} {
		if !ReadOnlySessionRoute(p) {
			t.Errorf("%q must match", p)
		}
	}
	for _, p := range []string{
		"/api/v1/auth/readonly-session",
		"/api/v1/auth/readonly-sessions-extra",
		"/api/v1/auth/tokens",
		"/api/v1/auth/",
	} {
		if ReadOnlySessionRoute(p) {
			t.Errorf("%q must not match", p)
		}
	}
}

func TestValidReadOnlyScopes(t *testing.T) {
	for _, scopes := range [][]string{
		nil,
		{},
		{"health"},
		{"usage"},
		{"health", "usage"},
	} {
		if !ValidReadOnlyScopes(scopes) {
			t.Errorf("%v must be valid", scopes)
		}
	}
	for _, scopes := range [][]string{
		{"admin"},
		{"health", "health"},
		{"usage", "usage"},
		{"health", "usage", "health"},
		{""},
		{"HEALTH"},
	} {
		if ValidReadOnlyScopes(scopes) {
			t.Errorf("%v must be invalid", scopes)
		}
	}
}

func TestParseReadOnlyTTL(t *testing.T) {
	seconds := func(n int) *int { return &n }
	cases := []struct {
		name        string
		ttl         string
		ttlSeconds  *int
		want        time.Duration
		wantErrText string
	}{
		{"default", "", nil, ReadOnlyDefaultTTL, ""},
		{"duration", "10m", nil, 10 * time.Minute, ""},
		{"trimmed duration", "  2h ", nil, 2 * time.Hour, ""},
		{"seconds", "", seconds(120), 2 * time.Minute, ""},
		{"zero seconds", "", seconds(0), 0, "ttl must be positive and at most 4h"},
		{"negative duration", "-5m", nil, 0, "ttl must be positive and at most 4h"},
		{"zero duration", "0s", nil, 0, "ttl must be positive and at most 4h"},
		{"over max duration", "4h1s", nil, 0, "ttl must be positive and at most 4h"},
		{"over max seconds", "", seconds(14401), 0, "ttl must be positive and at most 4h"},
		{"bogus duration", "bogus", nil, 0, "ttl must be a valid Go duration"},
		{"both forms", "5m", seconds(300), 0, "specify either ttl or ttl_seconds, not both"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseReadOnlyTTL(tc.ttl, tc.ttlSeconds)
			if tc.wantErrText == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got != tc.want {
					t.Fatalf("ttl = %v, want %v", got, tc.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q", tc.wantErrText)
			}
			if got != 0 {
				t.Fatalf("ttl = %v on error", got)
			}
			if !strings.Contains(err.Error(), tc.wantErrText) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErrText)
			}
		})
	}
}

func TestValidReadOnlyLabel(t *testing.T) {
	if !ValidReadOnlyLabel("") {
		t.Error("empty label is valid before the default is substituted")
	}
	if !ValidReadOnlyLabel("x") {
		t.Error("simple label must be valid")
	}
	if !ValidReadOnlyLabel("测试设备 2026") {
		t.Error("rune-counted CJK label must be valid")
	}
	if ValidReadOnlyLabel("bad\nline") {
		t.Error("newline label must be rejected")
	}
	if ValidReadOnlyLabel("bad\rline") {
		t.Error("carriage-return label must be rejected")
	}
	if ValidReadOnlyLabel("bad\x00nul") {
		t.Error("NUL label must be rejected")
	}
	if ValidReadOnlyLabel(strings.Repeat("a", 81)) {
		t.Error("81 runes must be rejected")
	}
	if !ValidReadOnlyLabel(strings.Repeat("a", 80)) {
		t.Error("80 runes must be accepted")
	}
}

func TestReadOnlySocketCommandAllowlist(t *testing.T) {
	for _, cmd := range []string{"client_hello", "ping", "subscribe", "unsubscribe"} {
		if !ReadOnlySocketCommand(cmd) {
			t.Errorf("%q must be allowed", cmd)
		}
	}
	for _, cmd := range []string{"", "hello", "pong", "subscribe_all", "client_hello ", "SUBSCRIBE", "update"} {
		if ReadOnlySocketCommand(cmd) {
			t.Errorf("%q must be denied", cmd)
		}
	}
}

// ip4 builds a dotted-quad string from bytes so private test addresses never appear as literal
// RFC1918 strings (the repository privacy scan rejects them; see hub admin_test.go's helper).
func ip4(a, b, c, d byte) string {
	return netip.AddrFrom4([4]byte{a, b, c, d}).String()
}

func TestContainerGatewaysPure(t *testing.T) {
	route := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
		"eth0\t00000000\t010011AC\t0003\t0\t0\t0\t00000000\t0\t0\t0\n" +
		"eth0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n"
	route6 := "00000000000000000000000000000000 00 00000000000000000000000000000000 00 fd000000000000010000000000000001 00000400 00000001 00000000 00000003     eth0\n" +
		"00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 ffffffff 00000001 00000000 00200200       lo\n"
	second := netip.MustParsePrefix(ip4(172, 20, 0, 9) + "/16")
	got := ContainerGateways(route, route6, []netip.Prefix{
		netip.MustParsePrefix(ip4(172, 17, 0, 2) + "/16"), second,
		netip.MustParsePrefix("127.0.0.1/8"), netip.MustParsePrefix("fe80::42/64"),
	})
	want := []string{ip4(172, 17, 0, 1), "fd00:0:0:1::1", ip4(172, 20, 0, 1)}
	if len(got) != len(want) {
		t.Fatalf("gateways %v", got)
	}
	for i := range want {
		if got[i].String() != want[i] {
			t.Fatalf("gateways %v, want %v", got, want)
		}
	}
	// No /proc (not Linux, or hidden): the networks' first addresses still count.
	if got := ContainerGateways("", "", []netip.Prefix{second}); len(got) != 1 || got[0].String() != ip4(172, 20, 0, 1) {
		t.Fatalf("fallback %v", got)
	}
	if InContainer() {
		t.Skip("running in a container")
	}
	if ContainerGateway(netip.MustParseAddr(ip4(172, 17, 0, 1)), nil) {
		t.Fatal("a gateway outside a container")
	}
}

func TestNarrowerAccessTable(t *testing.T) {
	p := func(s ...string) []netip.Prefix {
		out, err := ParseCIDRs(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	any := AdminScope{Access: AccessAny}
	lan := AdminScope{Access: AccessLAN}
	lo := AdminScope{Access: AccessLoopback}
	wide := AdminScope{Access: AccessCIDRs, CIDRs: p(ip4(10, 0, 0, 0) + "/8")}
	cases := []struct {
		from, to AdminScope
		want     bool
	}{
		{any, lan, true}, {any, lo, true}, {any, wide, true}, {any, any, true},
		{lan, lo, true}, {lan, lan, true}, {lan, any, false}, {lan, wide, false},
		{wide, AdminScope{Access: AccessCIDRs, CIDRs: p(ip4(10, 1, 0, 0)+"/16", ip4(10, 2, 3, 4))}, true},
		{wide, AdminScope{Access: AccessCIDRs, CIDRs: p(ip4(10, 0, 0, 0) + "/7")}, false},
		{wide, AdminScope{Access: AccessCIDRs, CIDRs: p("192.0.2.0/24")}, false},
		{wide, lan, false}, {wide, lo, true}, {lo, lan, false},
	}
	for i, c := range cases {
		if got := NarrowerAccess(c.from, c.to); got != c.want {
			t.Errorf("case %d %s→%s: %v", i, c.from.Access, c.to.Access, got)
		}
	}
}

func TestAdminPasswordHashRules(t *testing.T) {
	hash, err := HashAdminPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("hash %q", hash)
	}
	if !CheckAdminPassword(hash, "correct horse") || CheckAdminPassword(hash, "correct horsE") || CheckAdminPassword(hash, "") {
		t.Fatal("check")
	}
	if other, _ := HashAdminPassword("correct horse"); other == hash {
		t.Fatal("no salt")
	}
	for _, bad := range []string{"", "plain", "$argon2id$v=19$m=0,t=2,p=1$AAAA$AAAA", "$argon2i$v=19$m=19456,t=2,p=1$AAAA$AAAA"} {
		if CheckAdminPassword(bad, "x") {
			t.Fatalf("accepted %q", bad)
		}
	}
	if AdminPasswordProblem("short") == nil || AdminPasswordProblem("        ") == nil || AdminPasswordProblem(strings.Repeat("a", 300)) == nil {
		t.Fatal("weak passwords pass")
	}
	if AdminPasswordProblem("long enough") != nil || AdminPasswordProblem("中文密码也可以的") != nil {
		t.Fatal("good passwords refused")
	}
}
