package entry

import (
	"fmt"
	"testing"
	"time"
)

func TestClaimDayNumAndDayOfParityWithStdTime(t *testing.T) {
	// Test boundary years, leap years, century rules, and invalid dates.
	samples := []string{
		"0000-01-01", "0000-02-29", "0000-12-31",
		"0001-01-01", "1600-02-29", "1900-02-28", "1900-02-29",
		"1969-12-31", "1970-01-01", "1970-01-02", "1972-02-29",
		"2000-02-29", "2024-02-29", "2025-02-28", "2025-02-29",
		"2026-12-14", "2100-02-28", "2100-02-29", "2400-02-29",
		"9999-12-31",
		"", "2026-1-1", "2026-00-10", "2026-13-01", "2026-04-31",
		"2026-06-31", "2026-11-31", "2026/12/14", "abcd-ef-gh",
		"2026-12-14T00:00:00Z", " 2026-12-14",
	}
	for _, s := range samples {
		gotN, gotOK := claimDayNum(s)
		parsed, err := time.Parse(claimDayLayout, s)
		wantOK := len(s) == 10 && err == nil && parsed.Format(claimDayLayout) == s
		wantN := 0
		if wantOK {
			wantN = int(parsed.Unix() / 86400)
		}
		if gotOK != wantOK || (wantOK && gotN != wantN) {
			t.Fatalf("claimDayNum(%q) = (%d, %v), want (%d, %v)", s, gotN, gotOK, wantN, wantOK)
		}
		if wantOK {
			gotStr := claimDayOf(gotN)
			wantStr := time.Unix(int64(wantN)*86400, 0).UTC().Format(claimDayLayout)
			if gotStr != wantStr {
				t.Fatalf("claimDayOf(%d) = %q, want %q", gotN, gotStr, wantStr)
			}
		}
	}

	// Exhaustive 20-year daily sweep (2015..2035, 7300+ consecutive days).
	start, ok := claimDayNum("2015-01-01")
	if !ok {
		t.Fatal("failed to parse start date")
	}
	end, ok := claimDayNum("2035-12-31")
	if !ok {
		t.Fatal("failed to parse end date")
	}
	for n := start; n <= end; n++ {
		gotStr := claimDayOf(n)
		wantStr := time.Unix(int64(n)*86400, 0).UTC().Format(claimDayLayout)
		if gotStr != wantStr {
			t.Fatalf("claimDayOf(%d) = %q, want %q", n, gotStr, wantStr)
		}
		roundN, roundOK := claimDayNum(gotStr)
		if !roundOK || roundN != n {
			t.Fatalf("claimDayNum(%q) = (%d, %v), want (%d, true)", gotStr, roundN, roundOK, n)
		}
	}
}

func TestClaimGroupDayBoundsParityAndAllocs(t *testing.T) {
	cl := NewClaims()
	coords := []ClaimCoord{
		{S: SrcAssistant, Ws: "orchard-alpha", Cls: string(SessionDirectHuman), Au: string(AuthDirectSelfStatement), Ro: "user"},
		{S: SrcAssistant, Ws: "orchard-beta", Cls: string(SessionDirectHuman), Au: string(AuthDirectSelfStatement), Ro: "user"},
	}
	days := []string{"2026-03-01", "2026-03-02", "2026-03-03", "2026-03-07", "2026-04-15"}
	for i, d := range days {
		unit := fmt.Sprintf("chats/synth-orchard-%d", i%2)
		obs, err := NewClaimObs(
			ClaimKey{Sc: []ClaimScope{{K: ScopeProject, N: "orchard-alpha"}}, Ss: ClaimStated, D: true},
			"", "", unit, d, i == 2 || i == 4, []ClaimCoord{coords[i%2]},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cl.Observe(obs); err != nil {
			t.Fatal(err)
		}
	}
	if len(cl.G) != 1 {
		t.Fatalf("expected 1 group, got %d", len(cl.G))
	}
	g := &cl.G[0]
	if got := g.FirstDay(); got != "2026-03-01" {
		t.Fatalf("FirstDay() = %q, want 2026-03-01", got)
	}
	if got := g.LastDay(); got != "2026-04-15" {
		t.Fatalf("LastDay() = %q, want 2026-04-15", got)
	}
	if got := g.ChangeDay(); got != "2026-03-03" {
		t.Fatalf("ChangeDay() = %q, want 2026-03-03", got)
	}
	f0, l0 := g.CoordDays(0)
	if f0 != "2026-03-01" || l0 != "2026-04-15" {
		t.Fatalf("CoordDays(0) = (%q, %q), want (2026-03-01, 2026-04-15)", f0, l0)
	}
	f1, l1 := g.CoordDays(1)
	if f1 != "2026-03-02" || l1 != "2026-03-07" {
		t.Fatalf("CoordDays(1) = (%q, %q), want (2026-03-02, 2026-03-07)", f1, l1)
	}
	if !cl.GroupsWellFormed() {
		t.Fatal("expected GroupsWellFormed() == true")
	}

	evSingle := []Evidence{{Source: SrcAssistant, Ref: "chats/synth-orchard-0", Day: "2026-03-01", N: 1, Seq: 2}}
	cl.SetSeen(evSingle)
	if ok, why := cl.ReadableFor(evSingle); !ok {
		t.Fatalf("ReadableFor(single) = false (%s), want true", why)
	}

	if raceEnabled {
		t.Skip("allocation bounds skipped under -race")
	}

	// Single-day group should incur zero allocations for CoordDays / FirstDay / LastDay.
	cl1 := NewClaims()
	obs1, err := NewClaimObs(
		ClaimKey{Sc: []ClaimScope{{K: ScopeProject, N: "orchard-alpha"}}, Ss: ClaimStated, D: true},
		"", "", "chats/synth-single", "2026-06-10", false, []ClaimCoord{coords[0]},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cl1.Observe(obs1); err != nil {
		t.Fatal(err)
	}
	g1 := &cl1.G[0]
	if allocs := testing.AllocsPerRun(200, func() {
		a, b := g1.CoordDays(0)
		if a == "" || b == "" {
			t.Fatal("unexpected empty day")
		}
	}); allocs != 0 {
		t.Fatalf("single-day CoordDays allocs = %.1f, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(200, func() {
		if g1.FirstDay() == "" || g1.LastDay() == "" {
			t.Fatal("unexpected empty day")
		}
	}); allocs != 0 {
		t.Fatalf("single-day FirstDay/LastDay allocs = %.1f, want 0", allocs)
	}
	// Multi-day CoordDays should stay <= 2 allocs (only string formatting of non-single-day bounds).
	if allocs := testing.AllocsPerRun(200, func() {
		a, b := g.CoordDays(0)
		if a == "" || b == "" {
			t.Fatal("unexpected empty day")
		}
	}); allocs > 2 {
		t.Fatalf("multi-day CoordDays allocs = %.1f, want <= 2", allocs)
	}
}
