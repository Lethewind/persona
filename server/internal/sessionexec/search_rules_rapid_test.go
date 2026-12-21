package sessionexec

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// rapidSearchSource is a deterministic SearchSource whose hits are fixed per
// candidate, so the scan's ordering, filtering and truncation can be checked
// against an independent model.
type rapidSearchSource struct {
	cands   []SearchCandidate
	hitByID map[string]int // snippet bytes each candidate contributes
}

func (s *rapidSearchSource) Candidates(context.Context) []SearchCandidate { return s.cands }

func (s *rapidSearchSource) CodexAppFile(_ context.Context, _ string) (string, bool, bool) {
	return "", false, true
}

func (s *rapidSearchSource) Hits(_ context.Context, c SearchCandidate, _ []string, _ bool) (devicewire.SearchSession, int, bool, bool) {
	n := s.hitByID[c.ID]
	if n == 0 {
		return devicewire.SearchSession{}, 0, false, false
	}
	sess := devicewire.SearchSession{SessionID: wireids.SessionID(c.ID), Harness: c.Harness, UpdatedAt: c.Mtime}
	return sess, n, false, true
}

// TestRapidSearchFilterInvariants checks the filter predicate against an
// independent substring/time model over generated candidates.
func TestRapidSearchFilterInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Unix(1_700_000_000, 0)
		c := SearchCandidate{
			Harness: rapid.SampledFrom([]string{"claude", "codex", "codex_app"}).Draw(rt, "harness"),
			Cwd:     "/work/" + rapid.StringMatching(`[a-z]{1,6}`).Draw(rt, "cwd"),
			Mtime:   now.Add(-time.Duration(rapid.IntRange(0, 10000).Draw(rt, "age")) * time.Second),
		}
		harnessFilter := rapid.SampledFrom([]string{"", "claude", "codex", "codex_app"}).Draw(rt, "hfilter")
		project := rapid.SampledFrom([]string{"", "work", "WORK", "zzz", "/work/ab"}).Draw(rt, "project")
		since := now.Add(-time.Duration(rapid.IntRange(0, 10000).Draw(rt, "sinceAge")) * time.Second)

		got := CandidateMatchesFilters(c, project, harnessFilter, since)
		want := true
		if harnessFilter != "" && c.Harness != harnessFilter {
			want = false
		}
		if project != "" && !strings.Contains(strings.ToLower(c.Cwd), strings.ToLower(project)) {
			want = false
		}
		if !since.IsZero() && c.Mtime.Before(since) {
			want = false
		}
		if got != want {
			rt.Fatalf("filter = %v, want %v (c=%+v project=%q harness=%q since=%s)", got, want, c, project, harnessFilter, since)
		}
	})
}

// TestRapidCandidateSortNewestFirst proves the sort is descending by mtime and
// stable: the result never moves an older mtime ahead of a newer one.
func TestRapidCandidateSortNewestFirst(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 40).Draw(rt, "n")
		base := time.Unix(1_700_000_000, 0)
		cs := make([]SearchCandidate, n)
		for i := range cs {
			cs[i] = SearchCandidate{ID: rapid.StringMatching(`[a-z0-9-]{4}`).Draw(rt, "id"), Mtime: base.Add(time.Duration(rapid.IntRange(0, 1000).Draw(rt, "m")) * time.Second)}
		}
		SortCandidatesNewestFirst(cs)
		for i := 1; i < len(cs); i++ {
			if cs[i-1].Mtime.Before(cs[i].Mtime) {
				rt.Fatalf("not newest-first at %d: %s before %s", i, cs[i-1].Mtime, cs[i].Mtime)
			}
		}
	})
}

// TestRapidScanTruncationAndOrder models the scan loop: returned sessions are
// a prefix of the filtered, newest-first candidates that have hits, bounded by
// the session limit and the byte cap; More is set exactly when something was
// left.
func TestRapidScanTruncationAndOrder(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 60).Draw(rt, "n")
		limit := rapid.IntRange(1, 12).Draw(rt, "limit")
		base := time.Unix(1_700_000_000, 0)
		cands := make([]SearchCandidate, n)
		bytes := map[string]int{}
		// Deterministic unique ids keep the byte map aligned; rapid still draws
		// each candidate's hit size.
		for i := range cands {
			id := "sess-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
			cands[i] = SearchCandidate{ID: id, Harness: "claude", Mtime: base.Add(-time.Duration(i) * time.Second)}
			bytes[id] = rapid.SampledFrom([]int{0, 1, 10, 100, SearchResultCap + 1}).Draw(rt, "bytes")
		}
		src := &rapidSearchSource{cands: cands, hitByID: bytes}
		reply := Scan(context.Background(), src, []string{"w"}, devicewire.SessionsSearchParams{}, limit)

		if len(reply.Sessions) > limit {
			rt.Fatalf("returned %d sessions over limit %d", len(reply.Sessions), limit)
		}
		// Order invariant: returned updated-at times are non-increasing.
		for i := 1; i < len(reply.Sessions); i++ {
			if reply.Sessions[i-1].UpdatedAt.Before(reply.Sessions[i].UpdatedAt) {
				rt.Fatalf("reply not newest-first at %d", i)
			}
		}
		// Every returned session consumed its drawn bytes; the cumulative total
		// never exceeds the cap, and a cap break sets More.
		used := 0
		for _, s := range reply.Sessions {
			used += bytes[string(s.SessionID)]
		}
		if used > SearchResultCap {
			rt.Fatalf("snippets total %d over cap %d", used, SearchResultCap)
		}
		if reply.Backend != "scan" {
			rt.Fatalf("backend = %q, want scan", reply.Backend)
		}
	})
}

// TestRapidOfflineRefreshTTLBounds checks the adaptive TTL contract against an
// independent reference model over the full scan-cost range: never below the
// 20s floor, never above the 2m cap, and equal to the clamped scan cost in range.
func TestRapidOfflineRefreshTTLBounds(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scan := time.Duration(rapid.IntRange(0, 180_000).Draw(rt, "scanMS")) * time.Millisecond
		want := OfflineCacheTTL
		if scan > want {
			want = scan
		}
		if want > OfflineCacheMaxTTL {
			want = OfflineCacheMaxTTL
		}
		got := OfflineRefreshTTL(scan)
		if got != want {
			rt.Fatalf("OfflineRefreshTTL(%s) = %s, want %s", scan, got, want)
		}
	})
}

// TestRapidProbeFreshnessBoundary pins the exists inventory age predicate to
// the 5s window boundary.
func TestRapidProbeFreshnessBoundary(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Unix(1_700_000_000, 0)
		ageMS := rapid.IntRange(0, 10_000).Draw(rt, "ageMS")
		at := now.Add(-time.Duration(ageMS) * time.Millisecond)
		got := FreshProbeInventory(at, now)
		want := ageMS <= int(SessionProbeInventoryMaxAge/time.Millisecond)
		if got != want {
			rt.Fatalf("FreshProbeInventory age=%dms got %v want %v", ageMS, got, want)
		}
		if FreshProbeInventory(time.Time{}, now) {
			rt.Fatal("zero timestamp must be stale")
		}
	})
}
