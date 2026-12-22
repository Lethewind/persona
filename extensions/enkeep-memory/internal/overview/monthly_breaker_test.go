package overview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// buildEraCloseFixture creates a synthetic overview state with totalContracts active contracts,
// of which quietCount are non-hard, non-rooted, project-bound and quiet for > 90 days before 2026-12-01.
func buildEraCloseFixture(totalContracts, quietCount int) (*store.State, *State, []string) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	s := newState()
	var quietIDs []string
	for i := 0; i < totalContracts; i++ {
		patID := fmt.Sprintf("ov:%010d", i+1)
		d1, d2, d3 := "2026-11-05", "2026-11-12", "2026-11-20"
		if i < quietCount {
			d1, d2, d3 = "2026-07-01", "2026-07-09", "2026-07-15"
			quietIDs = append(quietIDs, patID)
		}
		e1 := action(fmt.Sprintf("e-%02d-1", i), entry.Interaction, fmt.Sprintf("proj-%02d-a", i), entry.SrcAssistant, d1, fmt.Sprintf("check pipeline stage %d alpha", i))
		e2 := action(fmt.Sprintf("e-%02d-2", i), entry.Interaction, fmt.Sprintf("proj-%02d-b", i), entry.SrcAsk, d2, fmt.Sprintf("check pipeline stage %d beta", i))
		e3 := action(fmt.Sprintf("e-%02d-3", i), entry.Interaction, fmt.Sprintf("proj-%02d-b", i), entry.SrcChat, d3, fmt.Sprintf("check pipeline stage %d gamma", i))
		st.Entries[e1.ID], st.Entries[e2.ID], st.Entries[e3.ID] = e1, e2, e3
		s.Patterns[patID] = &Pattern{
			ID:           patID,
			Facet:        string(entry.Interaction),
			Kind:         KindContract,
			Lifecycle:    Core,
			Text:         fmt.Sprintf("Verify build stage %d before promoting package", i),
			EvidenceIDs:  []string{e1.ID, e2.ID, e3.ID},
			LastEvidence: d3,
			Created:      "2026-06-01T00:00:00Z",
		}
	}
	return st, s, quietIDs
}

func noopMonthlyRunner(mode string) *Runner {
	m := &stubModel{fn: func(step, user string) any {
		switch step {
		case "overview_merge":
			return mergeOutput{}
		case "overview_counter":
			var in counterInput
			_ = json.Unmarshal([]byte(user), &in)
			out := counterOutput{Verdicts: make([]counterVerdict, 0, len(in.Patterns))}
			for _, p := range in.Patterns {
				out.Verdicts = append(out.Verdicts, counterVerdict{ID: p.ID})
			}
			return out
		default:
			return reconcileOutput{}
		}
	}}
	return &Runner{
		Long:               "stub",
		Short:              "stub",
		ApplicabilityMerge: mode,
		M:                  m,
	}
}

// Boundary 1: exactly 5 candidates and <= 20% (5/25 = 20%) lands normally without tripping the breaker.
func TestMonthlyEraCloseBreaker_ExactFiveWithinTwentyPercentLands(t *testing.T) {
	st, s, quietIDs := buildEraCloseFixture(25, 5)
	run, err := noopMonthlyRunner(ApplicabilityMergeOff).Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
	if err != nil {
		t.Fatalf("Monthly: %v", err)
	}
	if run.Counts["era_close_breaker_tripped"] != 0 {
		t.Fatalf("breaker must not trip at 5/25 (20%%): counts=%+v", run.Counts)
	}
	for _, id := range quietIDs {
		if got := s.Patterns[id].Lifecycle; got != EraClosed {
			t.Fatalf("%s lifecycle = %q, want %q", id, got, EraClosed)
		}
	}
	if pending := PendingEraCloseIDs(s); len(pending) != 0 {
		t.Fatalf("expected zero pending era_closed IDs, got %v", pending)
	}
}

// Boundary 2: 6 candidates out of 30 active contracts (20%, but > 5) trips the breaker and rolls back all 6.
func TestMonthlyEraCloseBreaker_SixTripsAndHoldsAll(t *testing.T) {
	st, s, quietIDs := buildEraCloseFixture(30, 6)

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	run, err := noopMonthlyRunner(ApplicabilityMergeOff).Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
	if err != nil {
		t.Fatalf("Monthly: %v", err)
	}
	if run.Counts["era_close_breaker_tripped"] != 1 || run.Counts["era_close_breaker_pending"] != 6 {
		t.Fatalf("expected breaker tripped with 6 pending, got counts=%+v", run.Counts)
	}
	for _, id := range quietIDs {
		if got := s.Patterns[id].Lifecycle; got != Core {
			t.Fatalf("%s must stay Core when breaker trips, got %q", id, got)
		}
	}
	if pending := PendingEraCloseIDs(s); !slices.Equal(pending, quietIDs) {
		t.Fatalf("PendingEraCloseIDs = %v, want %v", pending, quietIDs)
	}
	logs := logBuf.String()
	if !strings.Contains(logs, `"op":"era_close_breaker_tripped"`) {
		t.Fatalf("expected era_close_breaker_tripped audit log, got:\n%s", logs)
	}
	if strings.Contains(logs, "Verify build stage") {
		t.Fatalf("breaker audit log must be text-free, got:\n%s", logs)
	}
}

// Boundary 3: 3 candidates out of 10 active contracts (30% > 20%) trips the breaker across both
// monthlyLegacy and monthlyScoped paths and surfaces all 3 IDs for hard-review.
func TestMonthlyEraCloseBreaker_ThreeOfTenTripsBothPaths(t *testing.T) {
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		t.Run("mode_"+mode, func(t *testing.T) {
			st, s, quietIDs := buildEraCloseFixture(10, 3)
			r := noopMonthlyRunner(mode)
			r.StateDir = t.TempDir()
			run, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
			if err != nil {
				t.Fatalf("Monthly(%s): %v", mode, err)
			}
			if run.Counts["era_close_breaker_tripped"] != 1 || run.Counts["era_close_breaker_pending"] != 3 {
				t.Fatalf("Monthly(%s): expected breaker tripped with 3 pending, got counts=%+v", mode, run.Counts)
			}
			for _, id := range quietIDs {
				if got := s.Patterns[id].Lifecycle; got != Core {
					t.Fatalf("Monthly(%s): %s must remain Core on breaker trip, got %q", mode, id, got)
				}
			}
			if pending := PendingEraCloseIDs(s); !slices.Equal(pending, quietIDs) {
				t.Fatalf("Monthly(%s): PendingEraCloseIDs = %v, want %v", mode, pending, quietIDs)
			}
		})
	}
}

// Tests GoneByUser distinguishing explicit user deletion (user wrong verdict or Deleted with
// matching st.Tombstones) from non-user states (auto cleanup without tombstone, model verdict,
// missing entries, reverted user right verdict, partial removal).
func TestGoneByUser_DistinguishesUserRemovalFromNonUserStates(t *testing.T) {
	baseEntry := func(id, text string) *entry.Entry {
		return action(id, entry.Interaction, "repo-alpha", entry.SrcAssistant, "2026-11-10", text)
	}

	// 1. User marked wrong -> GoneByUser == true.
	eWrong := baseEntry("u-wrong", "confirm cache flush before restart")
	eWrong.Verdicts = []entry.Verdict{{By: "user", Mark: "wrong", At: "2026-11-12T00:00:00Z"}}
	if !GoneByUser(state(eWrong), &Pattern{ID: "ov:0000000201", EvidenceIDs: []string{eWrong.ID}}) {
		t.Fatal("expected GoneByUser=true when all evidence marked wrong by user")
	}

	// 2. User marked wrong then later marked right -> GoneByUser == false.
	eReverted := baseEntry("u-reverted", "confirm cache flush before restart")
	eReverted.Verdicts = []entry.Verdict{
		{By: "user", Mark: "wrong", At: "2026-11-12T00:00:00Z"},
		{By: "user", Mark: "right", At: "2026-11-13T00:00:00Z"},
	}
	if GoneByUser(state(eReverted), &Pattern{ID: "ov:0000000202", EvidenceIDs: []string{eReverted.ID}}) {
		t.Fatal("expected GoneByUser=false when user later marked entry right")
	}

	// 3. Non-user (assistant/model) marked wrong -> GoneByUser == false.
	eModelWrong := baseEntry("m-wrong", "confirm cache flush before restart")
	eModelWrong.Verdicts = []entry.Verdict{{By: "assistant", Mark: "wrong", At: "2026-11-12T00:00:00Z"}}
	if GoneByUser(state(eModelWrong), &Pattern{ID: "ov:0000000203", EvidenceIDs: []string{eModelWrong.ID}}) {
		t.Fatal("expected GoneByUser=false for non-user wrong verdict")
	}

	// 4. Deleted WITH matching user tombstone -> GoneByUser == true; Refresh logs evidence_user_deleted_needs_review.
	eUserDel := baseEntry("u-del", "drain queue workers prior to upgrade")
	eUserDel.Deleted = true
	stUserDel := state(eUserDel)
	stUserDel.Tombstones = []entry.Tombstone{{
		Facet: eUserDel.Facet,
		Key:   norm.Q(eUserDel.Person + eUserDel.Text),
		Text:  eUserDel.Text,
		At:    "2026-11-14T00:00:00Z",
	}}
	patUserDel := &Pattern{
		ID: "ov:0000000204", Facet: string(entry.Interaction), Kind: KindContract,
		Lifecycle: Core, Hard: true, HardSource: HardSourceUserConfirmed, Rooted: true,
		Text: "Drain queue workers prior to upgrade", EvidenceIDs: []string{eUserDel.ID},
	}
	if !GoneByUser(stUserDel, patUserDel) {
		t.Fatal("expected GoneByUser=true for Deleted entry with matching user tombstone")
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)
	sRefresh := newState()
	sRefresh.Patterns[patUserDel.ID] = patUserDel
	RefreshWithOptions(stUserDel, sRefresh, time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOff})
	if !strings.Contains(logBuf.String(), `"reason":"evidence_user_deleted_needs_review"`) {
		t.Fatalf("expected evidence_user_deleted_needs_review audit log, got:\n%s", logBuf.String())
	}

	// 5. Deleted WITHOUT matching tombstone (non-user cleanup) -> GoneByUser == false.
	eAutoDel := baseEntry("a-del", "rotate worker logs nightly")
	eAutoDel.Deleted = true
	if GoneByUser(state(eAutoDel), &Pattern{ID: "ov:0000000205", EvidenceIDs: []string{eAutoDel.ID}}) {
		t.Fatal("expected GoneByUser=false for Deleted entry without user tombstone")
	}

	// 6. Missing entry or empty evidence -> GoneByUser == false.
	if GoneByUser(state(), &Pattern{ID: "ov:0000000206", EvidenceIDs: []string{"missing-id"}}) {
		t.Fatal("expected GoneByUser=false for missing entry")
	}
	if GoneByUser(state(), &Pattern{ID: "ov:0000000207", EvidenceIDs: nil}) {
		t.Fatal("expected GoneByUser=false for empty evidence list")
	}

	// 7. User marked wrong also emits evidence_user_deleted_needs_review in RefreshWithOptions.
	patUserWrong := &Pattern{
		ID: "ov:0000000208", Facet: string(entry.Interaction), Kind: KindContract,
		Lifecycle: Core, Hard: true, HardSource: HardSourceUserConfirmed, Rooted: true,
		Text: "Pin worker queue timeout bounds before rollout", EvidenceIDs: []string{eWrong.ID},
	}
	logBuf.Reset()
	sWrong := newState()
	sWrong.Patterns[patUserWrong.ID] = patUserWrong
	RefreshWithOptions(state(eWrong), sWrong, time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), RefreshOptions{ApplicabilityMerge: ApplicabilityMergeOff})
	if !strings.Contains(logBuf.String(), `"reason":"evidence_user_deleted_needs_review"`) {
		t.Fatalf("expected evidence_user_deleted_needs_review for user wrong verdict, got:\n%s", logBuf.String())
	}
}

// Verifies PendingEraCloseIDs excludes rooted/hard patterns and ResolvePendingEraCloseIDs
// updates candidate_count and drops empty breaker notes cleanly.
func TestPendingAndResolvePendingEraCloseIDs(t *testing.T) {
	s := newState()
	s.Patterns["ov:0000000401"] = &Pattern{ID: "ov:0000000401", Kind: KindContract, Lifecycle: Core}
	s.Patterns["ov:0000000402"] = &Pattern{ID: "ov:0000000402", Kind: KindContract, Lifecycle: Core, Rooted: true}
	s.Patterns["ov:0000000403"] = &Pattern{ID: "ov:0000000403", Kind: KindContract, Lifecycle: Core, Hard: true, HardSource: HardSourceUserConfirmed}
	s.Patterns["ov:0000000404"] = &Pattern{ID: "ov:0000000404", Kind: KindContract, Lifecycle: Core}
	s.Months["2026-11"] = &Run{
		Period: "2026-11",
		Counts: map[string]int{"era_close_breaker_tripped": 1, "era_close_breaker_pending": 4},
		Notes: []string{
			"other_note:keep_me",
			`era_close_breaker:{"month":"2026-11","active_contracts":4,"candidate_count":4,"candidate_ids":["ov:0000000401","ov:0000000402","ov:0000000403","ov:0000000404"]}`,
		},
	}

	got := PendingEraCloseIDs(s)
	if !slices.Equal(got, []string{"ov:0000000401", "ov:0000000404"}) {
		t.Fatalf("PendingEraCloseIDs = %v, want [ov:0000000401 ov:0000000404]", got)
	}

	if !ResolvePendingEraCloseIDs(s, []string{"ov:0000000401"}) {
		t.Fatal("expected ResolvePendingEraCloseIDs to report change")
	}
	if got := PendingEraCloseIDs(s); !slices.Equal(got, []string{"ov:0000000404"}) {
		t.Fatalf("PendingEraCloseIDs after first resolve = %v, want [ov:0000000404]", got)
	}
	if s.Months["2026-11"].Counts["era_close_breaker_pending"] != 3 {
		t.Fatalf("era_close_breaker_pending count = %d, want 3", s.Months["2026-11"].Counts["era_close_breaker_pending"])
	}

	if !ResolvePendingEraCloseIDs(s, []string{"ov:0000000402", "ov:0000000403", "ov:0000000404"}) {
		t.Fatal("expected final ResolvePendingEraCloseIDs to report change")
	}
	if !slices.Equal(s.Months["2026-11"].Notes, []string{"other_note:keep_me"}) {
		t.Fatalf("expected only non-breaker note remaining, got %v", s.Months["2026-11"].Notes)
	}
	if ResolvePendingEraCloseIDs(s, []string{"ov:0000000404"}) {
		t.Fatal("second resolve of already-cleared ID must be a no-op")
	}
}

// Verifies Hard contracts count in the activeContracts denominator while staying excluded from era_closed candidates.
func TestMonthlyEraCloseBreaker_HardContractsExcludedFromCandidates(t *testing.T) {
	st, s, quietIDs := buildEraCloseFixture(10, 5)
	// Mark 2 of the 5 quiet contracts as user_confirmed Hard -> only 3 non-hard quiet contracts remain (3/10 = 30% > 20%).
	for _, hid := range quietIDs[:2] {
		p := s.Patterns[hid]
		p.Hard = true
		p.Rooted = true
		p.HardSource = HardSourceUserConfirmed
	}
	run, err := noopMonthlyRunner(ApplicabilityMergeOff).Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
	if err != nil {
		t.Fatalf("Monthly: %v", err)
	}
	if run.Counts["era_close_breaker_tripped"] != 1 || run.Counts["era_close_breaker_pending"] != 3 {
		t.Fatalf("expected 3 non-hard pending out of 10 active contracts, got counts=%+v", run.Counts)
	}
	pending := PendingEraCloseIDs(s)
	if !slices.Equal(pending, quietIDs[2:]) {
		t.Fatalf("PendingEraCloseIDs = %v, want %v (hard contracts excluded)", pending, quietIDs[2:])
	}
}
