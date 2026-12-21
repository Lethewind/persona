package httpauth

import (
	"net/netip"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Property/state-machine checks for the admin auth primitives converged in this package (#34788 ADMIN-1). They are
// pure and fast: no wall-clock sleeps, no network or database.

func TestRapidAdminPasswordHashRoundTrip(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		pw := rapid.StringMatching(`[A-Za-z0-9 !#$%^&*_+-]{8,64}`).Draw(rt, "password")
		h, err := HashAdminPassword(pw)
		if err != nil {
			rt.Fatalf("hash: %v", err)
		}
		if !strings.HasPrefix(h, "$argon2id$v=") {
			rt.Fatalf("unexpected PHC prefix: %q", h)
		}
		if !CheckAdminPassword(h, pw) {
			rt.Fatalf("correct password rejected for %q", pw)
		}
		wrong := pw + "x"
		if len(wrong) > 256 {
			wrong = wrong[:256]
		}
		if CheckAdminPassword(h, wrong) {
			rt.Fatalf("wrong password accepted for %q", pw)
		}
		if CheckAdminPassword(h, "") {
			rt.Fatal("empty password accepted")
		}
	})
}

func TestRapidAdminPasswordProblemInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Any password with at least 8 runes and <=256 bytes that is not blank is accepted.
		good := rapid.StringMatching(`[A-Za-z0-9]{8,40}`).Draw(rt, "good")
		if p := AdminPasswordProblem(good); p != nil {
			rt.Fatalf("good password %q rejected: %v", good, p)
		}
		short := rapid.StringMatching(`[A-Za-z0-9]{1,7}`).Draw(rt, "short")
		if p := AdminPasswordProblem(short); p == nil {
			rt.Fatalf("short password %q accepted", short)
		}
		if p := AdminPasswordProblem("        "); p == nil {
			rt.Fatal("blank/whitespace password accepted")
		}
		long := strings.Repeat("a", AdminPasswordBytes+1)
		if p := AdminPasswordProblem(long); p == nil {
			rt.Fatal("over-long password accepted")
		}
	})
}

func TestRapidScopeNarrowingIsMonotone(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Structural invariants of the scope lattice: loopback is below every scope, any is the top.
		lo := AdminScope{Access: AccessLoopback}
		if !NarrowerAccess(lo, AdminScope{Access: AccessLoopback}) {
			rt.Fatal("loopback -> loopback must narrow")
		}
		if NarrowerAccess(lo, AdminScope{Access: AccessLAN}) {
			rt.Fatal("loopback -> lan must not narrow")
		}
		if NarrowerAccess(lo, AdminScope{Access: AccessAny}) {
			rt.Fatal("loopback -> any must not narrow")
		}
		if !NarrowerAccess(AdminScope{Access: AccessAny}, AdminScope{Access: AccessLAN}) {
			rt.Fatal("any -> lan must narrow")
		}
		if NarrowerAccess(AdminScope{Access: AccessLAN}, AdminScope{Access: AccessAny}) {
			rt.Fatal("lan -> any must widen")
		}
		// A cidrs target whose prefixes are all covered by the from-set narrows; an uncovered prefix does not.
		// RFC 5737 documentation ranges keep the fixture free of real/private host literals.
		from := AdminScope{Access: AccessCIDRs, CIDRs: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}}
		to := AdminScope{Access: AccessCIDRs, CIDRs: []netip.Prefix{netip.MustParsePrefix("198.51.100.128/25")}}
		if !NarrowerAccess(from, to) {
			rt.Fatal("198.51.100.0/24 -> 198.51.100.128/25 must narrow")
		}
		bad := AdminScope{Access: AccessCIDRs, CIDRs: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}}
		if NarrowerAccess(from, bad) {
			rt.Fatal("198.51.100.0/24 -> 203.0.113.0/24 must not narrow")
		}
	})
}

func TestRapidSetupCodeNormalizeAndSingleUse(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		book := NewSetupBook(func() time.Time { return time.Unix(1_700_000_000, 0) })
		code, exp := book.NewCode()
		if len(code) != 9 || code[4] != '-' {
			rt.Fatalf("code shape %q", code)
		}
		if !book.Live() {
			rt.Fatal("fresh code must be live")
		}
		if book.ExpiresAt() != exp {
			rt.Fatal("expiry mismatch")
		}
		// Normalization is case/dash/space insensitive and idempotent.
		norm := NormalizeSetupCode(code)
		if NormalizeSetupCode(strings.ToLower(strings.ReplaceAll(code, "-", ""))) != norm {
			rt.Fatal("lowercase/no-dash normalization differs")
		}
		if NormalizeSetupCode(" "+strings.ToLower(code)+" ") != norm {
			rt.Fatal("whitespace/case normalization differs")
		}
		// Wrong codes never spend the book.
		if book.Use("ZZZZ-ZZZZ") {
			rt.Fatal("wrong code accepted")
		}
		if !book.Live() {
			rt.Fatal("wrong attempt spent the code")
		}
		if !book.Use(code) {
			rt.Fatal("correct code rejected")
		}
		if book.Live() {
			rt.Fatal("code not spent after use")
		}
		if book.Use(code) {
			rt.Fatal("single-use code accepted twice")
		}
	})
}

func TestRapidSetupCodeExpiryStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Unix(1_700_000_000, 0)
		clock := base
		book := NewSetupBook(func() time.Time { return clock })
		code, _ := book.NewCode()
		// Advance by a random offset around the 10-minute lifetime (the book is live while now is strictly
		// before expiry).
		advance := rapid.Int64Range(-60, 12*60).Draw(rt, "advanceSeconds")
		clock = base.Add(SetupCodeLifetime + time.Duration(advance)*time.Second)
		wantLive := advance < 0
		if book.Live() != wantLive {
			rt.Fatalf("live at advance %d = %v, want %v", advance, book.Live(), wantLive)
		}
		got := book.Use(code)
		if got != wantLive {
			rt.Fatalf("use at advance %d = %v, want %v", advance, got, wantLive)
		}
	})
}

func TestRapidSourceKeyStable(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		a := rapid.IntRange(1, 223).Draw(rt, "a")
		b := rapid.IntRange(0, 255).Draw(rt, "b")
		c := rapid.IntRange(0, 255).Draw(rt, "c")
		d := rapid.IntRange(1, 254).Draw(rt, "d")
		ip := netip.AddrFrom4([4]byte{byte(a), byte(b), byte(c), byte(d)})
		if k1 := AddressKey(ip); k1 != AddressKey(ip) {
			rt.Fatal("AddressKey not deterministic")
		}
		if !strings.Contains(AddressKey(ip), ".") {
			rt.Fatalf("v4 key should be literal: %q", AddressKey(ip))
		}
	})
}
