package memsrc

import (
	"slices"
	"testing"
)

// hubRead follows every page as the hub does (extmgr readMemoryPages): limit per page, the cursor until has_more ends.
func hubRead(t *testing.T, page func(Params) (Result, Counts, error), limit int) ([]string, []Entry, int) {
	t.Helper()
	var got []string
	var all []Entry
	p := Params{Contribution: "memory", Limit: limit}
	pages := 0
	for {
		r, _, err := page(p)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		got = append(got, ids(r)...)
		all = append(all, r.Entries...)
		if !r.HasMore {
			if r.After != "" {
				t.Fatalf("after %q on the last page", r.After)
			}
			return got, all, pages
		}
		if r.After == "" || pages > 1000 {
			t.Fatalf("has_more without an after, or no end (%d pages)", pages)
		}
		p.After = r.After
	}
}

// The hub's read answers only what the hub uses (active entries and the standing set), in PageWith's order with
// PageWith's entries; candidate and dormant entries are counted as withheld, not answered. PageWith is unchanged.
func TestHubPageWithActiveOnly(t *testing.T) {
	st := state()
	full, _, err := PageWith(st, nil, nil, Params{Contribution: "memory", Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"i-stable", "w-shift", "p-card", "u-cand", "j-dorm"}; !slices.Equal(ids(full), want) {
		t.Fatalf("PageWith changed: %v (want %v)", ids(full), want)
	}
	hub, n, err := HubPageWith(st, nil, nil, Params{Contribution: "memory", Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"i-stable", "w-shift", "p-card"}; !slices.Equal(ids(hub), want) || hub.HasMore || !hub.Tagged {
		t.Fatalf("hub page %v (want %v) more %v", ids(hub), want, hub.HasMore)
	}
	if n.Entries != 3 || n.Active != 3 || n.Standing != 1 || n.Withheld != 2 || n.Capped != 0 {
		t.Errorf("hub counts %+v", n)
	}
	byID := map[string]Entry{}
	for _, e := range full.Entries {
		byID[e.ID] = e
	}
	for _, e := range hub.Entries {
		if e.Status != "active" {
			t.Errorf("hub answered %s with status %s", e.ID, e.Status)
		}
		f := byID[e.ID]
		if f.Text != e.Text || f.Rank != e.Rank || f.Standing != e.Standing || !slices.Equal(f.Subjects, e.Subjects) {
			t.Errorf("hub entry %+v differs from PageWith's %+v", e, f)
		}
	}
	// Followed page by page as the hub does, the same entries in the same order.
	got, _, _ := hubRead(t, func(p Params) (Result, Counts, error) { return HubPageWith(st, nil, nil, p) }, 1)
	if !slices.Equal(got, ids(hub)) {
		t.Fatalf("paged %v", got)
	}
}

// Past the bound the hub's read is cut in the page order (standing first, then rank, newest), never failed: every page
// answers and the cursor ends.
func TestHubPageWithBound(t *testing.T) {
	old := hubPoolMost
	hubPoolMost = 2
	t.Cleanup(func() { hubPoolMost = old })
	st := state()
	got, all, _ := hubRead(t, func(p Params) (Result, Counts, error) { return HubPageWith(st, nil, nil, p) }, 1)
	if want := []string{"i-stable", "w-shift"}; !slices.Equal(got, want) {
		t.Fatalf("bounded read %v (want %v)", got, want)
	}
	if !all[0].Standing {
		t.Errorf("the standing entry was not kept first: %+v", all[0])
	}
	_, n, err := HubPageWith(st, nil, nil, Params{Contribution: "memory", Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if n.Entries != 2 || n.Withheld != 2 || n.Capped != 1 || n.Standing != 1 {
		t.Errorf("bounded counts %+v", n)
	}
	// The same state read again with the default bound is not served the bounded pool from the cache.
	hubPoolMost = old
	if r, _, _ := HubPageWith(st, nil, nil, Params{Contribution: "memory", Limit: 200}); len(r.Entries) != 3 {
		t.Errorf("cache kept the bounded pool: %v", ids(r))
	}
}

// The standing set the hub's read carries is PageWith's: same entries, ranks and texts, whichever is read first.
func TestHubPageWithStandingUnchanged(t *testing.T) {
	st := state()
	_, hubAll, _ := hubRead(t, func(p Params) (Result, Counts, error) { return HubPageWith(st, nil, nil, p) }, 200)
	_, fullAll, _ := hubRead(t, func(p Params) (Result, Counts, error) { return PageWith(st, nil, nil, p) }, 200)
	standing := func(es []Entry) []Entry {
		var out []Entry
		for _, e := range es {
			if e.Standing {
				out = append(out, e)
			}
		}
		return out
	}
	h, f := standing(hubAll), standing(fullAll)
	if len(h) == 0 || len(h) != len(f) {
		t.Fatalf("standing %d vs %d", len(h), len(f))
	}
	for i := range h {
		if h[i].ID != f[i].ID || h[i].Text != f[i].Text || h[i].Rank != f[i].Rank {
			t.Errorf("standing %d: %+v vs %+v", i, h[i], f[i])
		}
	}
}

// Admission first + shared 4K/16K compact base: building the hub's pool from admitted entries only
// gives the exact same items, order, and counts as building the full pool and filtering afterwards, at both 4K and
// 16K budgets and with a tight bound, while sharing one compact base across both budgets.
func TestHubPoolAdmissionFirstMatchesFullBuild(t *testing.T) {
	st := state()
	for _, most := range []int{hubPoolMost, 2} {
		old := hubPoolMost
		hubPoolMost = most
		ClearPagePoolCache()
		for _, room := range []int{ClampResidentBytes(4096), ClampResidentBytes(16384)} {
			_, fullAll, _ := hubRead(t, func(p Params) (Result, Counts, error) {
				p.ResidentBytes = room
				return PageWith(st, nil, nil, p)
			}, 200)
			_, hubAll, _ := hubRead(t, func(p Params) (Result, Counts, error) {
				p.ResidentBytes = room
				return HubPageWith(st, nil, nil, p)
			}, 200)
			_, hubCounts, err := HubPageWith(st, nil, nil, Params{Contribution: "memory", Limit: 200, ResidentBytes: room})
			if err != nil {
				t.Fatalf("HubPageWith: %v", err)
			}
			var want []Entry
			var wantWithheld, wantCapped int
			for _, e := range fullAll {
				if !e.Standing && e.Status != "active" {
					wantWithheld++
					continue
				}
				if len(want) == most {
					wantCapped++
					continue
				}
				want = append(want, e)
			}
			if len(hubAll) != len(want) {
				t.Fatalf("most %d room %d: %d items, want %d", most, room, len(hubAll), len(want))
			}
			for i := range want {
				if hubAll[i].ID != want[i].ID || hubAll[i].Text != want[i].Text || hubAll[i].Rank != want[i].Rank || hubAll[i].Standing != want[i].Standing {
					t.Fatalf("most %d room %d: item %d = %+v, want %+v", most, room, i, hubAll[i], want[i])
				}
			}
			if hubCounts.Withheld != wantWithheld || hubCounts.Capped != wantCapped || hubCounts.Entries != len(want) {
				t.Fatalf("most %d room %d: counts %+v, want entries=%d withheld=%d capped=%d", most, room, hubCounts, len(want), wantWithheld, wantCapped)
			}
		}
		// Verify 4K and 16K hub views share a single compact poolBase in pagePoolCache.
		pagePoolCache.mu.RLock()
		hubBases := 0
		hubViews := 0
		for _, be := range pagePoolCache.bases {
			if be.base.key.hub {
				hubBases++
				hubViews = len(be.views)
			}
		}
		pagePoolCache.mu.RUnlock()
		if hubBases != 1 || hubViews != 2 {
			t.Fatalf("most %d: expected 1 shared hub poolBase with 2 room views (4K/16K), got bases=%d views=%d", most, hubBases, hubViews)
		}
		hubPoolMost = old
	}
}
