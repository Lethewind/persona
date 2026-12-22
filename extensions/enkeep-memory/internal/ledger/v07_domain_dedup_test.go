package ledger

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestV07CrossDomainRequiresDistinctEventsAndDedupesViolations(t *testing.T) {
	const sharedQuote = "Never skip verification before merging code"
	const sharedDay = "2026-11-15"
	const sharedRef = "agents/host-a/ses-1"

	// 1. Legacy state where one sentence was split into a work entry and a life entry citing the exact same
	// (day, ref, norm.Q(quote)): cross_domain MUST NOT be granted, and stale cross_domain MUST be stripped.
	stSplit := &store.State{
		Entries: map[string]*entry.Entry{
			"i-work-twin": {
				ID:        "i-work-twin",
				Facet:     entry.Interaction,
				Grain:     entry.Action,
				Domain:    entry.Work,
				Status:    entry.Stable,
				LedgerRef: "lr-verify-1",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent, Ref: sharedRef, Day: sharedDay,
					Who: entry.WhoSelf, Role: "user", Quote: sharedQuote,
					SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfCorrection,
				}},
			},
			"i-life-twin": {
				ID:        "i-life-twin",
				Facet:     entry.Interaction,
				Grain:     entry.Action,
				Domain:    entry.Life,
				Status:    entry.Stable,
				LedgerRef: "lr-verify-1",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAgent, Ref: sharedRef, Day: sharedDay,
					Who: entry.WhoSelf, Role: "user", Quote: sharedQuote,
					SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfCorrection,
				}},
			},
		},
	}

	r := &LedgerRule{
		ID:                 "lr-verify-1",
		Kind:               KindRule,
		Scope:              "global",
		Text:               "Always run remote verification before merging",
		Status:             StatusProposed,
		EvidenceIDs:        []string{"i-work-twin", "i-life-twin"},
		HydratedSceneTypes: []string{entry.SceneHumanSession, entry.SceneCrossDomain}, // stale cross_domain
	}

	HydrateRule(r, stSplit)
	if slices.Contains(r.HydratedSceneTypes, entry.SceneCrossDomain) {
		t.Fatalf("same-quote work+life split must not yield cross_domain in HydratedSceneTypes: %v", r.HydratedSceneTypes)
	}
	prov := CollectRuleProvenance(r, stSplit)
	if slices.Contains(prov.SceneTypes, entry.SceneCrossDomain) {
		t.Fatalf("same-quote work+life split must not yield cross_domain in CollectRuleProvenance: %v", prov.SceneTypes)
	}

	// Recording both work and life twin violations of the same sentence counts strictly once.
	ls := NewState()
	pol := DefaultPolicy()
	RecordWithPolicy(ls, ObservationEvent{
		EntryID:     "i-work-twin@agents/host-a/ses-1@2026-11-15",
		Kind:        KindRule,
		Scope:       "global",
		Text:        "Always run remote verification before merging",
		Day:         sharedDay,
		Scene:       sharedRef,
		Quote:       sharedQuote,
		Domain:      entry.Work,
		IsViolation: true,
		Rel:         RelViolation,
	}, sharedDay, pol)
	res2 := RecordWithPolicy(ls, ObservationEvent{
		EntryID:     "i-life-twin@agents/host-a/ses-1@2026-11-15",
		Kind:        KindRule,
		Scope:       "global",
		Text:        "Always run remote verification before merging",
		Day:         sharedDay,
		Scene:       sharedRef,
		Quote:       sharedQuote,
		Domain:      entry.Life,
		IsViolation: true,
		Rel:         RelViolation,
	}, sharedDay, pol)

	recRule := ls.Resolve(res2.RuleID)
	if recRule == nil {
		t.Fatal("missing recorded rule")
	}
	if recRule.ViolationCount != 1 || len(recRule.ViolationIDs) != 1 || recRule.EvidenceCount != 1 {
		t.Fatalf("work+life split double-counted violation/evidence: viol=%d violIDs=%d ev=%d",
			recRule.ViolationCount, len(recRule.ViolationIDs), recRule.EvidenceCount)
	}

	// 2. Two genuinely DISTINCT events (different day/ref/quote) in work and life MUST yield cross_domain.
	stDistinct := &store.State{
		Entries: map[string]*entry.Entry{
			"i-work-real": {
				ID:        "i-work-real",
				Facet:     entry.Interaction,
				Grain:     entry.Action,
				Domain:    entry.Work,
				Status:    entry.Stable,
				LedgerRef: "lr-verify-2",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/persona-1", Day: "2026-11-10",
					Who: entry.WhoSelf, Role: "user", Quote: "Water the tomato beds first on hot orchard mornings.",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
			"i-life-real": {
				ID:        "i-life-real",
				Facet:     entry.Interaction,
				Grain:     entry.Action,
				Domain:    entry.Life,
				Status:    entry.Stable,
				LedgerRef: "lr-verify-2",
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/personal-2", Day: "2026-11-18",
					Who: entry.WhoSelf, Role: "user", Quote: "Keep picnic baskets light and pack the bread on top.",
					Authority: entry.AuthDirectSelfStatement,
				}},
			},
		},
	}
	r2 := &LedgerRule{
		ID:          "lr-verify-2",
		Kind:        KindRule,
		Scope:       "global",
		Text:        "Water the tomato beds first",
		Status:      StatusProposed,
		EvidenceIDs: []string{"i-work-real", "i-life-real"},
	}
	HydrateRule(r2, stDistinct)
	if !slices.Contains(r2.HydratedSceneTypes, entry.SceneCrossDomain) {
		t.Fatalf("distinct work+life events must yield cross_domain in HydratedSceneTypes: %v", r2.HydratedSceneTypes)
	}
	prov2 := CollectRuleProvenance(r2, stDistinct)
	if !slices.Contains(prov2.SceneTypes, entry.SceneCrossDomain) {
		t.Fatalf("distinct work+life events must yield cross_domain in CollectRuleProvenance: %v", prov2.SceneTypes)
	}
}
