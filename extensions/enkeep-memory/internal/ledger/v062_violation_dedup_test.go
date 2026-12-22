package ledger

import (
	"testing"
)

// All fixtures are synthetic, neutral English examples with zero personal data.

const (
	dedupQuote      = "Please answer in plain English next time."
	dedupOtherQuote = "Stop restarting the service without asking first."
)

// seedRule is a seed-confirmed active rule, so invariant passes and only the violation threshold decides [硬].
func seedRule(id string) *LedgerRule {
	return &LedgerRule{
		ID: id, Kind: KindRule, Scope: "global",
		Text:        "Answer in the user's language",
		Status:      StatusActive,
		Origin:      OriginSeedConfirmed,
		ConfirmedBy: "seed",
	}
}

func violate(s *State, ruleID, entryID, day, quote string) AccountResult {
	return RecordWithPolicy(s, ObservationEvent{
		EntryID: entryID, LedgerRef: ruleID, Rel: RelViolation, IsViolation: true,
		Text: "Answer in the user's language", Day: day, Quote: quote,
	}, day, activePolicy())
}

// One correction split into two L0 entries (a work and a life copy) is one violation, whether the copies are
// recorded one by one, merged from two rules, or loaded from a ledger stored before the dedup; inside 14 days it
// counts once and never reaches [硬] on its own.
func TestV062SameDaySameQuoteCountsOnce(t *testing.T) {
	const day = "2026-11-20"

	t.Run("record", func(t *testing.T) {
		s := NewState()
		r := seedRule("lr-dup")
		s.Rules[r.ID] = r
		violate(s, r.ID, "i-work-copy", day, dedupQuote)
		res := violate(s, r.ID, "i-life-copy", day, dedupQuote)
		if r.ViolationCount != 1 || len(r.ViolationIDs) != 1 || len(r.ViolationEvents) != 1 {
			t.Fatalf("split copies counted twice: count=%d ids=%v events=%+v", r.ViolationCount, r.ViolationIDs, r.ViolationEvents)
		}
		if n := CountRecentViolations(r, day, RecentViolationDays); n != 1 {
			t.Fatalf("14-day window = %d, want 1", n)
		}
		if MeetsHardViolationThreshold(r, day) || res.Promoted || r.Status == StatusHard {
			t.Fatalf("a single correction must not reach [硬]: status=%s promoted=%v", r.Status, res.Promoted)
		}
	})

	t.Run("merge", func(t *testing.T) {
		s := NewState()
		keep, drop := seedRule("lr-keep"), seedRule("lr-drop")
		drop.Origin, drop.ConfirmedBy, drop.Status = "", "", StatusProposed
		s.Rules[keep.ID], s.Rules[drop.ID] = keep, drop
		violate(s, keep.ID, "i-life-copy", day, dedupQuote)
		violate(s, drop.ID, "i-work-copy", day, dedupQuote)
		if err := s.MergeRules(keep.ID, []string{drop.ID}, "", "", "", nil, day); err != nil {
			t.Fatal(err)
		}
		if keep.ViolationCount != 1 || len(keep.ViolationIDs) != 1 || len(keep.ViolationEvents) != 1 || keep.RecentViol14d != 1 {
			t.Fatalf("merged copies counted twice: count=%d ids=%v events=%d recent=%d",
				keep.ViolationCount, keep.ViolationIDs, len(keep.ViolationEvents), keep.RecentViol14d)
		}
		if MeetsHardViolationThreshold(keep, day) {
			t.Fatal("a single merged correction must not reach [硬]")
		}
	})

	t.Run("stored ledger", func(t *testing.T) {
		// Shape of a pre-0.6.2 ledger: 3 stored violations on 2 days, two of them one split correction.
		r := seedRule("lr-stored")
		r.ViolationIDs = []string{"i-a", "i-b", "i-c"}
		r.ViolationCount = 3
		r.ViolationDays = []string{"2026-10-22", "2026-11-25"}
		r.ViolationEvents = []SightingEvent{
			{ID: "i-c", Day: "2026-11-25", Quote: dedupOtherQuote},
			{ID: "i-a", Day: "2026-10-22", Quote: dedupQuote},
			{ID: "i-b", Day: "2026-10-22", Quote: " " + dedupQuote + " "},
		}
		r.LastViolationAt = "2026-11-25"
		const asOf = "2026-12-01"
		if got := EffectiveViolationCount(r); got != 2 {
			t.Fatalf("EffectiveViolationCount = %d, want 2", got)
		}
		if MeetsHardViolationThreshold(r, asOf) {
			t.Fatal("2 real violations on 2 days must not reach the cumulative [硬] branch")
		}
		s := NewState()
		s.Rules[r.ID] = r
		for _, pol := range []Policy{shadowPolicy(), activePolicy()} {
			if m := s.EvaluateAutoPromotions(nil, asOf, pol); len(m.HardCandidates) != 0 {
				t.Fatalf("%s: stored duplicate promoted to [硬]: %+v", pol.StandingAutoPromoteMode, m.HardCandidates)
			}
		}
		if r.Status != StatusActive {
			t.Fatalf("status = %s, want active", r.Status)
		}
		if dropped := NormalizeViolationCounts(s, asOf); dropped != 1 {
			t.Fatalf("NormalizeViolationCounts dropped %d, want 1", dropped)
		}
		if r.ViolationCount != 2 || len(r.ViolationIDs) != 2 || len(r.ViolationEvents) != 2 {
			t.Fatalf("normalized: count=%d ids=%v events=%+v", r.ViolationCount, r.ViolationIDs, r.ViolationEvents)
		}
		if dropped := NormalizeViolationCounts(s, asOf); dropped != 0 || r.ViolationCount != 2 {
			t.Fatalf("second normalization must be a no-op: dropped=%d count=%d", dropped, r.ViolationCount)
		}

		// The same stored duplicate inside 14 days counts once in the window too.
		w := seedRule("lr-window")
		w.ViolationIDs = []string{"i-x", "i-y"}
		w.ViolationCount = 2
		w.ViolationDays = []string{"2026-11-28"}
		w.ViolationEvents = []SightingEvent{{ID: "i-x", Day: "2026-11-28", Quote: dedupQuote}, {ID: "i-y", Day: "2026-11-28", Quote: dedupQuote}}
		w.LastViolationAt = "2026-11-28"
		if n := CountRecentViolations(w, asOf, RecentViolationDays); n != 1 {
			t.Fatalf("stored duplicate 14-day window = %d, want 1", n)
		}
		if MeetsHardViolationThreshold(w, asOf) {
			t.Fatal("one stored split correction inside 14 days must not reach [硬]")
		}
	})
}

// Two different corrections on the same day are two violations: the dedup never collapses a day to one, and
// inside 14 days they reach the violation threshold and emit a hard-promotion proposal without auto-escalating.
func TestV062SameDayDifferentQuotesCountTwice(t *testing.T) {
	const day = "2026-11-20"
	s := NewState()
	r := seedRule("lr-two")
	s.Rules[r.ID] = r
	violate(s, r.ID, "i-first", day, dedupQuote)
	res := violate(s, r.ID, "i-second", day, dedupOtherQuote)
	if r.ViolationCount != 2 || len(r.ViolationEvents) != 2 {
		t.Fatalf("count=%d events=%d, want 2", r.ViolationCount, len(r.ViolationEvents))
	}
	if n := CountRecentViolations(r, day, RecentViolationDays); n != 2 {
		t.Fatalf("14-day window = %d, want 2", n)
	}
	if !MeetsHardViolationThreshold(r, day) || res.Promoted || r.Status != StatusActive || !hasProposalKind(res.Proposals, PropRulePromoteHard) {
		t.Fatalf("two corrections inside 14 days must meet threshold and propose hard without auto-escalating: status=%s promoted=%v proposals=%+v",
			r.Status, res.Promoted, res.Proposals)
	}

	// A stored rule with 5 distinct quotes on 2 days keeps all 5, and empty quotes fall back to the event ID.
	m := seedRule("lr-five")
	m.ViolationDays = []string{"2026-09-01", "2026-09-02"}
	for i, q := range []string{"one", "two", "three", "", ""} {
		d := m.ViolationDays[i%2]
		id := "i-five-" + string(rune('a'+i))
		m.ViolationIDs = append(m.ViolationIDs, id)
		m.ViolationEvents = append(m.ViolationEvents, SightingEvent{ID: id, Day: d, Quote: q})
	}
	m.ViolationCount = 5
	if got := EffectiveViolationCount(m); got != 5 {
		t.Fatalf("distinct quotes and empty quotes must keep 5, got %d", got)
	}
	if NormalizeViolations(m) != 0 || m.ViolationCount != 5 {
		t.Fatalf("normalization shrank real violations: count=%d", m.ViolationCount)
	}
}
