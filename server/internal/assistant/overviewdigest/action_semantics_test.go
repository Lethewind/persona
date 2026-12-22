package overviewdigest_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestAcceptanceHydrationStaysDistinctFromOwnerDecision(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	askedAt := now.Add(-26 * time.Hour)
	acceptance := assistantwire.OverviewDigestItem{
		ID: "todo_synthetic_verification", Kind: overviewdigest.KindForID("todo_synthetic_verification", true),
		Title: "Synthetic accepted work", Open: true, CreatedAt: now.Add(-48 * time.Hour),
	}
	overviewdigest.ApplyAskHydration(&acceptance, string(acceptance.ID), assistantwire.TodoDecisionAsk{Verdict: "accepted", AskedAt: askedAt})
	decision := assistantwire.OverviewDigestItem{
		ID: "todo_synthetic_decision", Kind: overviewdigest.KindForID("todo_synthetic_decision", true),
		Title: "Synthetic owner decision", Open: true, CreatedAt: acceptance.CreatedAt,
	}
	overviewdigest.ApplyAskHydration(&decision, string(decision.ID), assistantwire.TodoDecisionAsk{Verdict: "needs_user", Outcome: "decide", AskedAt: askedAt})

	if acceptance.Kind != assistantwire.OverviewDigestKindAcceptance || acceptance.WaitingKind != assistantwire.OverviewDigestWaitAcceptance || acceptance.AskWaiting {
		t.Fatalf("acceptance hydration = %+v", acceptance)
	}
	if decision.Kind != assistantwire.OverviewDigestKindAsk || decision.WaitingKind != assistantwire.OverviewDigestWaitDecision || !decision.AskWaiting {
		t.Fatalf("decision hydration = %+v", decision)
	}

	digest := overviewdigest.Build(assistantwire.OverviewDigestInput{Now: now, TopNLimit: 10, Items: []assistantwire.OverviewDigestItem{acceptance, decision}})
	gotAcceptance, gotDecision := findItem(t, digest, string(acceptance.ID)), findItem(t, digest, string(decision.ID))
	if gotAcceptance.Kind != assistantwire.OverviewDigestKindAcceptance || gotAcceptance.WaitKind != assistantwire.OverviewDigestWaitAcceptance ||
		!slices.Equal(codes(gotAcceptance), []string{overviewdigest.CodeAcceptanceWaitingAge}) {
		t.Fatalf("acceptance priority = %+v", gotAcceptance)
	}
	if gotDecision.WaitKind != assistantwire.OverviewDigestWaitDecision || !slices.Equal(codes(gotDecision), []string{overviewdigest.CodeOwnerDecisionWaitingAge}) {
		t.Fatalf("decision priority = %+v", gotDecision)
	}
	if !gotAcceptance.ObservedAt.Equal(askedAt) || !gotDecision.ObservedAt.Equal(askedAt) {
		t.Fatalf("observation clocks = acceptance %s decision %s, want %s", gotAcceptance.ObservedAt, gotDecision.ObservedAt, askedAt)
	}
	// The new signal changes semantics only: both 26-hour waits retain the pre-existing 100 + 26 deterministic score.
	if gotAcceptance.Score != 126 || gotDecision.Score != gotAcceptance.Score || gotAcceptance.WaitingSeconds != gotDecision.WaitingSeconds {
		t.Fatalf("deterministic scoring changed: acceptance=%+v decision=%+v", gotAcceptance, gotDecision)
	}
	if gotAcceptance.DeepLink == nil || gotAcceptance.DeepLink.TodoID != acceptance.ID || gotDecision.DeepLink == nil || gotDecision.DeepLink.TodoID != decision.ID {
		t.Fatalf("deep links = acceptance %+v decision %+v", gotAcceptance.DeepLink, gotDecision.DeepLink)
	}
	if digest.Totals == nil || digest.Totals.WaitingOnOwner != 1 || digest.Totals.AcceptancePending != 1 {
		t.Fatalf("typed totals = %+v", digest.Totals)
	}
}

func TestAskPrefixAndLegacyWaitingRemainDecisions(t *testing.T) {
	for _, id := range []string{"todo_ask_synthetic", "todo_od_synthetic"} {
		item := assistantwire.OverviewDigestItem{ID: assistantwire.OverviewDigestID(id)}
		overviewdigest.ApplyAskHydration(&item, id, assistantwire.TodoDecisionAsk{AskedAt: fixedNow})
		if item.WaitingKind != assistantwire.OverviewDigestWaitDecision || item.Kind == assistantwire.OverviewDigestKindAcceptance {
			t.Fatalf("reserved question id %s became acceptance: %+v", id, item)
		}
	}
	legacy := overviewdigest.Build(assistantwire.OverviewDigestInput{Now: fixedNow, Items: []assistantwire.OverviewDigestItem{{
		ID: "todo_legacy_decision", Kind: assistantwire.OverviewDigestKindAsk, Open: true, AskWaiting: true,
		CreatedAt: fixedNow.Add(-time.Hour), WaitingSince: fixedNow.Add(-time.Hour),
	}}})
	if legacy.Totals.WaitingOnOwner != 1 || legacy.Totals.AcceptancePending != 0 || len(legacy.TopN) != 1 ||
		legacy.TopN[0].WaitKind != assistantwire.OverviewDigestWaitDecision {
		t.Fatalf("legacy decision fallback changed: %+v", legacy)
	}
}
