package curate

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCompletenessEnvelopeSkipsMetadataOnlyAndReextractsOnBodyArrival(t *testing.T) {
	day := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	kb := &syntheticKB{
		recent: []wire.KBEntry{
			{Kind: "docs", ID: "greenhouse-pending", Name: "Greenhouse Schedule", Updated: day},
			{Kind: "docs", ID: "library-denied", Name: "Library Ledger", Updated: day},
			{Kind: "docs", ID: "kitchen-old-shell", Name: "Kitchen Inventory", Updated: day},
			{Kind: "docs", ID: "orchard-stale", Name: "Orchard Harvest Notes", Updated: day},
			{Kind: "recordings", ID: "rec-no-minutes-empty", Name: "Empty Standup", Updated: day},
			{Kind: "recordings", ID: "rec-no-minutes-transcript", Name: "Greenhouse Sync", Updated: day},
		},
		details: map[string]wire.KBDetail{
			"docs/greenhouse-pending": {
				Kind: "docs",
				ID:   "greenhouse-pending",
				Meta: mustJSON(map[string]any{
					"id":         "greenhouse-pending",
					"title":      "Greenhouse Schedule",
					"body_state": kbsrc.BodyStatePendingSync,
				}),
			},
			"docs/library-denied": {
				Kind: "docs",
				ID:   "library-denied",
				Meta: mustJSON(map[string]any{
					"id":         "library-denied",
					"title":      "Library Ledger",
					"body_state": kbsrc.BodyStateDeniedPermission,
				}),
			},
			"docs/kitchen-old-shell": {
				Kind: "docs",
				ID:   "kitchen-old-shell",
				Meta: mustJSON(map[string]any{
					"id":    "kitchen-old-shell",
					"title": "Kitchen Inventory",
					"url":   "https://docs.example/kitchen",
				}),
			},
			"docs/orchard-stale": {
				Kind:    "docs",
				ID:      "orchard-stale",
				Summary: "Harvest apples in the south orchard before frost.",
				Meta: mustJSON(map[string]any{
					"id":                     "orchard-stale",
					"title":                  "Orchard Harvest Notes",
					"body_state":             kbsrc.BodyStateComplete,
					"body_bytes":             256,
					"body_fetched_at":        "2026-12-09T08:00:00Z",
					"body_source_updated_at": "2026-12-10T08:30:00Z",
				}),
			},
			"recordings/rec-no-minutes-empty": {
				Kind: "recordings",
				ID:   "rec-no-minutes-empty",
				Meta: mustJSON(map[string]any{
					"id":         "rec-no-minutes-empty",
					"title":      "Empty Standup",
					"body_state": kbsrc.BodyStateNoMinutes,
				}),
			},
			"recordings/rec-no-minutes-transcript": {
				Kind:   "recordings",
				ID:     "rec-no-minutes-transcript",
				Recent: "Speaker A: Water the greenhouse herbs every Tuesday morning.",
				Meta: mustJSON(map[string]any{
					"id":         "rec-no-minutes-transcript",
					"title":      "Greenhouse Sync",
					"body_state": kbsrc.BodyStateNoMinutes,
				}),
			},
		},
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	units, err := c.units(context.Background(), "2026-12-10")
	if err != nil {
		t.Fatalf("units pass 1: %v", err)
	}

	byRef := make(map[string]Unit, len(units))
	for _, u := range units {
		byRef[u.Ref] = u
	}

	// Only orchard-stale and rec-no-minutes-transcript should be admitted.
	if len(units) != 2 {
		t.Fatalf("expected 2 extractable units, got %d (%v)", len(units), units)
	}
	if _, ok := byRef["docs/greenhouse-pending"]; ok {
		t.Fatalf("pending_sync doc must be skipped")
	}
	if _, ok := byRef["docs/library-denied"]; ok {
		t.Fatalf("denied_permission doc must be skipped")
	}
	if _, ok := byRef["docs/kitchen-old-shell"]; ok {
		t.Fatalf("older Hub metadata-only shell must be skipped")
	}
	if _, ok := byRef["recordings/rec-no-minutes-empty"]; ok {
		t.Fatalf("no_minutes recording without transcript must be skipped")
	}
	if got := c.SkippedBodyState("docs/library-denied"); got != kbsrc.BodyStateDeniedPermission {
		t.Fatalf("SkippedBodyState(docs/library-denied) = %q, want %q", got, kbsrc.BodyStateDeniedPermission)
	}
	if got := c.SkippedBodyState("docs/greenhouse-pending"); got != kbsrc.BodyStatePendingSync {
		t.Fatalf("SkippedBodyState(docs/greenhouse-pending) = %q, want %q", got, kbsrc.BodyStatePendingSync)
	}
	if len(st.S.Done) != 0 {
		t.Fatalf("skipped units must never write Done, got %d entries", len(st.S.Done))
	}

	// Verify stale body propagates StaleFetchedAt into Unit and Evidence.Note.
	staleUnit, ok := byRef["docs/orchard-stale"]
	if !ok {
		t.Fatalf("expected stale complete doc to be admitted")
	}
	if staleUnit.StaleFetchedAt != "2026-12-09T08:00:00Z" {
		t.Fatalf("StaleFetchedAt = %q, want 2026-12-09T08:00:00Z", staleUnit.StaleFetchedAt)
	}
	evs := c.entryEvidence(&staleUnit, []obsEvidence{{Evidence: store.Evidence{N: 1, Speaker: "Owner", Quote: "Harvest apples before frost."}}}, nil)
	if len(evs) != 1 || !strings.Contains(evs[0].Note, "stale_body:2026-12-09T08:00:00Z") {
		t.Fatalf("expected Evidence.Note to carry stale_body marker, got %+v", evs)
	}

	// Verify no_minutes recording WITH transcript is admitted.
	if _, ok := byRef["recordings/rec-no-minutes-transcript"]; !ok {
		t.Fatalf("no_minutes recording with transcript should be extracted")
	}

	// Simulate body arrival on pending_sync and denied_permission docs: both must
	// re-enter extraction cleanly and clear their skipped status.
	kb.details["docs/greenhouse-pending"] = wire.KBDetail{
		Kind:    "docs",
		ID:      "greenhouse-pending",
		Summary: "Irrigate greenhouse beds at 07:00 daily.",
		Meta: mustJSON(map[string]any{
			"id":         "greenhouse-pending",
			"title":      "Greenhouse Schedule",
			"body_state": kbsrc.BodyStateComplete,
			"body_bytes": 128,
		}),
	}
	kb.details["docs/library-denied"] = wire.KBDetail{
		Kind:    "docs",
		ID:      "library-denied",
		Summary: "Catalog rare botanical books on shelf three.",
		Meta: mustJSON(map[string]any{
			"id":         "library-denied",
			"title":      "Library Ledger",
			"body_state": kbsrc.BodyStateTruncated,
			"body_bytes": 512,
		}),
	}
	units2, err := c.units(context.Background(), "2026-12-10")
	if err != nil {
		t.Fatalf("units pass 2: %v", err)
	}
	byRef2 := make(map[string]Unit, len(units2))
	for _, u := range units2 {
		byRef2[u.Ref] = u
	}
	if _, ok := byRef2["docs/greenhouse-pending"]; !ok {
		t.Fatalf("pending_sync doc should extract once body_state becomes complete")
	}
	if _, ok := byRef2["docs/library-denied"]; !ok {
		t.Fatalf("denied_permission doc should re-extract once body_state becomes truncated")
	}
	if got := c.SkippedBodyState("docs/library-denied"); got != "" {
		t.Fatalf("expected cleared skipped state after recovery, got %q", got)
	}
}

func TestCompletenessEnvelopeRunDailySkipCounts(t *testing.T) {
	day := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	kb := &syntheticKB{
		recent: []wire.KBEntry{
			{Kind: "docs", ID: "bakery-pending", Name: "Bakery Draft", Updated: day},
			{Kind: "docs", ID: "bakery-restricted", Name: "Bakery Vault", Updated: day},
		},
		details: map[string]wire.KBDetail{
			"docs/bakery-pending": {
				Kind: "docs",
				ID:   "bakery-pending",
				Meta: json.RawMessage(`{"id":"bakery-pending","title":"Bakery Draft","body_state":"pending_sync"}`),
			},
			"docs/bakery-restricted": {
				Kind: "docs",
				ID:   "bakery-restricted",
				Meta: json.RawMessage(`{"id":"bakery-restricted","title":"Bakery Vault","body_state":"restricted_l4"}`),
			},
		},
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	run, err := c.RunDaily(context.Background(), "2026-12-10", true)
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if run.Counts["body_state_skipped:pending_sync"] != 1 {
		t.Fatalf("expected body_state_skipped:pending_sync=1, got %v", run.Counts)
	}
	if run.Counts["body_state_skipped:restricted_l4"] != 1 {
		t.Fatalf("expected body_state_skipped:restricted_l4=1, got %v", run.Counts)
	}
	if len(st.S.Done) != 0 {
		t.Fatalf("skipped units must not write Done: %+v", st.S.Done)
	}
}

type countingKB struct {
	*syntheticKB
	getCounts map[string]int
}

func (k *countingKB) Get(ctx context.Context, kind, id string) (wire.KBDetail, error) {
	if k.getCounts == nil {
		k.getCounts = map[string]int{}
	}
	k.getCounts[kind+"/"+id]++
	return k.syntheticKB.Get(ctx, kind, id)
}

func TestTerminalRecordingSkipCommitsSyntheticCursorAndWakesOnChange(t *testing.T) {
	t1 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Hour)
	base := &syntheticKB{
		listed: map[string][]wire.KBEntry{
			"recordings": {
				{Kind: "recordings", ID: "rec-denied", Name: "Restricted Sync", Updated: t1},
				{Kind: "recordings", ID: "rec-pending", Name: "Pending Sync", Updated: t1},
			},
		},
		details: map[string]wire.KBDetail{
			"recordings/rec-denied": {
				Kind: "recordings",
				ID:   "rec-denied",
				Meta: json.RawMessage(`{"id":"rec-denied","title":"Restricted Sync","body_state":"denied_permission"}`),
			},
			"recordings/rec-pending": {
				Kind: "recordings",
				ID:   "rec-pending",
				Meta: json.RawMessage(`{"id":"rec-pending","title":"Pending Sync","body_state":"pending_sync"}`),
			},
		},
	}
	kb := &countingKB{syntheticKB: base}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}

	// Pass 1: terminal denied_permission recording commits synthetic cursor;
	// retryable pending_sync recording does NOT commit a cursor.
	units1, err := c.units(context.Background(), "2026-12-10")
	if err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if len(units1) != 0 {
		t.Fatalf("pass 1 expected 0 units, got %d", len(units1))
	}
	if got := st.S.Cursors[RecordingCursorKey("rec-denied")]; !strings.HasPrefix(got, RecordingBodyStateCursorPrefix+"denied_permission:") {
		t.Fatalf("expected synthetic bodystate cursor for rec-denied, got %q", got)
	}
	if got := st.S.Cursors[RecordingCursorKey("rec-pending")]; got != "" {
		t.Fatalf("pending_sync recording must not commit cursor, got %q", got)
	}
	counts1 := c.drainBodyStateSkipCounts()
	if counts1["denied_permission"] != 1 || counts1["pending_sync"] != 1 {
		t.Fatalf("pass 1 skip counts = %v, want denied_permission=1 pending_sync=1", counts1)
	}
	if kb.getCounts["recordings/rec-denied"] != 1 {
		t.Fatalf("pass 1 get count for rec-denied = %d, want 1", kb.getCounts["recordings/rec-denied"])
	}

	// Pass 2 (same Updated timestamp): rec-denied must NOT repeat kb.Get or skip count;
	// rec-pending still retries.
	units2, err := c.units(context.Background(), "2026-12-10")
	if err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if len(units2) != 0 {
		t.Fatalf("pass 2 expected 0 units, got %d", len(units2))
	}
	if kb.getCounts["recordings/rec-denied"] != 1 {
		t.Fatalf("pass 2 must not re-Get terminal skipped recording rec-denied: getCounts=%d", kb.getCounts["recordings/rec-denied"])
	}
	counts2 := c.drainBodyStateSkipCounts()
	if counts2["denied_permission"] != 0 {
		t.Fatalf("pass 2 must not re-count unchanged terminal recording, got %v", counts2)
	}
	if counts2["pending_sync"] != 1 {
		t.Fatalf("pass 2 should still retry pending_sync, got %v", counts2)
	}

	// Pass 3: permission granted -> Updated advances and body_state becomes complete with content.
	base.listed["recordings"][0].Updated = t2
	base.details["recordings/rec-denied"] = wire.KBDetail{
		Kind:   "recordings",
		ID:     "rec-denied",
		Recent: "Speaker A: Confirm greenhouse watering schedule every Wednesday.",
		Meta:   json.RawMessage(`{"id":"rec-denied","title":"Restricted Sync","body_state":"complete","body_bytes":96}`),
	}
	units3, err := c.units(context.Background(), "2026-12-10")
	if err != nil {
		t.Fatalf("pass 3: %v", err)
	}
	if len(units3) != 1 || units3[0].Ref != "recordings/rec-denied" {
		t.Fatalf("pass 3 expected rec-denied to wake up and extract, got %+v", units3)
	}
}

func TestOlderHubMetadataOnlyEventNotDropped(t *testing.T) {
	day := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	kb := &syntheticKB{
		recent: []wire.KBEntry{
			{Kind: "events", ID: "ev-standup", Name: "Greenhouse Sync", Updated: day},
		},
		details: map[string]wire.KBDetail{
			"events/ev-standup": {
				Kind: "events",
				ID:   "ev-standup",
				// Older Hub: no body_state, no summary/recent/note/content, only calendar metadata.
				Meta: json.RawMessage(`{"id":"ev-standup","title":"Greenhouse Sync","at":"2026-12-10T15:00:00Z","where":"Conservatory Room B"}`),
			},
		},
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &Curator{Src: kb, St: st, Cfg: Defaults(), Loc: time.UTC}
	units, err := c.units(context.Background(), "2026-12-10")
	if err != nil {
		t.Fatalf("units: %v", err)
	}
	if len(units) != 1 || units[0].Ref != "events/ev-standup" || len(units[0].Lines) == 0 {
		t.Fatalf("older Hub metadata-only calendar event must not be dropped, got %+v", units)
	}
}
