package ledger

import (
	"fmt"
	"testing"
)

// All fixtures are synthetic, neutral English examples with zero personal data.

// hardWindowRule builds a seed-confirmed active rule (so invariant passes and only the violation threshold decides)
// with one violation on each of the given days relative to asOf (negative = before).
func hardWindowRule(id, asOf string, offsets ...int) *LedgerRule {
	r := &LedgerRule{
		ID: id, Kind: KindRule, Scope: "global",
		Text:          "Confirm the maintenance window before restarting stateful services",
		Status:        StatusActive,
		Origin:        OriginSeedConfirmed,
		ConfirmedBy:   "seed",
		EvidenceIDs:   []string{"i-" + id},
		EvidenceCount: 3,
	}
	seen := map[string]bool{}
	for k, off := range offsets {
		day := dayAdd(asOf, off)
		r.ViolationEvents = append(r.ViolationEvents, SightingEvent{ID: fmt.Sprintf("v-%s-%d", id, k), Day: day})
		r.ViolationCount++
		if !seen[day] {
			seen[day] = true
			r.ViolationDays = append(r.ViolationDays, day)
		}
		if day > r.LastViolationAt {
			r.LastViolationAt = day
		}
		if r.FirstSeen == "" || day < r.FirstSeen {
			r.FirstSeen = day
		}
	}
	r.LastEvidenceAt = r.LastViolationAt
	r.DistinctDays = append([]string(nil), r.ViolationDays...)
	return r
}

func TestV061HardWindow_NewAndLongStandingUsers(t *testing.T) {
	const asOf = "2026-11-30"
	cases := []struct {
		name    string
		offsets []int
		hard    bool
	}{
		// (a) unchanged: a new user repeats the same mistake twice inside 14 days in the first week.
		{"new user 2 violations in 14 days", []int{-6, -1}, true},
		// (b) a new user reaches 3 violations across 2+ days within 45 days, the latest 5 days ago.
		{"new user 3 violations over 45 days, latest 5 days ago", []int{-44, -30, -5}, true},
		// (b) boundary: the latest violation exactly 60 days ago still counts.
		{"cumulative, latest exactly 60 days ago", []int{-90, -75, -60}, true},
		// (b) recency window: 61 days of quiet keeps the rule a plain active one.
		{"cumulative, latest 61 days ago", []int{-91, -76, -61}, false},
		// (b) the long-quiet case: 6 violations on 3 days, all about eight months ago.
		{"6 violations on 3 days eight months ago", []int{-255, -255, -245, -245, -244, -244}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []Policy{shadowPolicy(), activePolicy()} {
				s := NewState()
				r := hardWindowRule("lr-w", asOf, tc.offsets...)
				s.Rules[r.ID] = r
				if got := MeetsHardViolationThreshold(r, asOf); got != tc.hard {
					t.Fatalf("MeetsHardViolationThreshold = %v, want %v", got, tc.hard)
				}
				m := s.EvaluateAutoPromotions(nil, asOf, mode)
				listed := len(m.HardCandidates) == 1 && m.HardCandidates[0].RuleID == "lr-w"
				if listed != tc.hard {
					t.Fatalf("%s manifest hard candidates = %+v, want listed=%v", mode.StandingAutoPromoteMode, m.HardCandidates, tc.hard)
				}
				if !tc.hard && len(m.BlockedHardCandidates) != 0 {
					t.Fatalf("a rule outside the recency window must not even reach blocked [硬]: %+v", m.BlockedHardCandidates)
				}
				if got := s.Rules["lr-w"].Status; got != StatusActive {
					t.Fatalf("%s status = %q, want %q (auto hard escalation disabled)", mode.StandingAutoPromoteMode, got, StatusActive)
				}
			}
		})
	}
}

// The recency of criterion (b) only looks at violations on or before asOfDay: a violation dated after the cut-off
// (a later day's data in a time-sliced evaluation) cannot revive a long-quiet cumulative record.
func TestV061HardWindow_NoFutureLeak(t *testing.T) {
	const asOf = "2026-11-30"
	r := hardWindowRule("lr-f", asOf, -200, -199, -198, 3)
	if MeetsHardViolationThreshold(r, asOf) {
		t.Fatal("a violation after asOfDay made a long-quiet rule meet the cumulative [硬] criterion")
	}
	if !MeetsHardViolationThreshold(r, dayAdd(asOf, 3)) {
		t.Fatal("on the day of the new violation the rule is again inside the recency window")
	}
	// Without dated events or days after the cut-off the rule's LastViolationAt is ignored when it is in the future.
	r2 := hardWindowRule("lr-f2", asOf, -200, -199, -198)
	r2.LastViolationAt = dayAdd(asOf, 5)
	if MeetsHardViolationThreshold(r2, asOf) {
		t.Fatal("a future LastViolationAt leaked into the recency check")
	}
}
