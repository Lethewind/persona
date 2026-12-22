package recall

import (
	"math"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestAmbientReportedCandidateDecisionDoesNotSupersedeOrAnchor(t *testing.T) {
	// Single-token ASCII entity name ensures matchEntities triggers entity expansion end-to-end
	// across both direct Search and indexed SearchWithIndex paths.
	oldOwnerFact := &entry.Entry{
		ID:      "w-owner-confirmed",
		Facet:   entry.World,
		Type:    "status",
		Status:  entry.Stable,
		Origin:  entry.SelfReport,
		Count:   3,
		Last:    "2026-12-10",
		Subject: "NebulaQueue",
		Object:  "NebulaQueue",
		Text:    "NebulaQueue runs metadata compaction in the midnight maintenance window",
		Evidence: []entry.Evidence{{
			Source:    entry.SrcChat,
			Ref:       "chats/synth-dm-01",
			Day:       "2026-12-10",
			N:         1,
			Who:       entry.WhoSelf,
			Authority: entry.AuthDirectSelfStatement,
			Quote:     "NebulaQueue runs metadata compaction in the midnight maintenance window",
		}},
	}
	ambientCandidateDecision := &entry.Entry{
		ID:      "w-ambient-cand-dec",
		Facet:   entry.World,
		Type:    "decision",
		Status:  entry.Candidate,
		Origin:  entry.Behavior,
		Count:   1,
		Last:    "2026-12-13",
		Subject: "NebulaQueue",
		Object:  "NebulaQueue",
		Text:    "NebulaQueue decided to move metadata compaction into the afternoon window",
		Evidence: []entry.Evidence{{
			Source:     entry.SrcRecording,
			Ref:        "recordings/synth-allday-01",
			Day:        "2026-12-13",
			N:          4,
			Who:        "",
			Reported:   true,
			ReportedBy: "recordings/synth-allday-01",
			Authority:  entry.AuthReportedByOther,
			Quote:      "NebulaQueue decided to move metadata compaction into the afternoon window",
		}},
	}
	// Control for non-recording reported Candidate: a DM other-party statement carrying
	// AuthReportedByOther also stays guarded while Candidate, leaving owner statements unaffected.
	dmOtherCandidateDecision := &entry.Entry{
		ID:      "w-dm-other-cand-dec",
		Facet:   entry.World,
		Type:    "decision",
		Status:  entry.Candidate,
		Origin:  entry.Behavior,
		Count:   1,
		Last:    "2026-12-13",
		Subject: "NebulaQueue",
		Object:  "NebulaQueue",
		Text:    "NebulaQueue decided to delay metadata compaction until Tuesday evening",
		Evidence: []entry.Evidence{{
			Source:    entry.SrcChat,
			Ref:       "chats/synth-dm-02",
			Day:       "2026-12-13",
			N:         2,
			Who:       "person:pa",
			Reported:  false,
			Authority: entry.AuthReportedByOther,
			Quote:     "NebulaQueue decided to delay metadata compaction until Tuesday evening",
		}},
	}
	stableDecision := &entry.Entry{
		ID:      "w-stable-dec",
		Facet:   entry.World,
		Type:    "decision",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Count:   2,
		Last:    "2026-12-14",
		Subject: "NebulaQueue",
		Object:  "NebulaQueue",
		Text:    "NebulaQueue decided to move metadata compaction into the weekend window",
		Evidence: []entry.Evidence{{
			Source:     entry.SrcRecording,
			Ref:        "recordings/synth-allday-02",
			Day:        "2026-12-14",
			N:          2,
			Who:        "",
			Reported:   true,
			ReportedBy: "recordings/synth-allday-02",
			Authority:  entry.AuthReportedByOther,
			Quote:      "NebulaQueue decided to move metadata compaction into the weekend window",
		}},
	}

	for _, unverified := range []*entry.Entry{ambientCandidateDecision, dmOtherCandidateDecision} {
		if isDecisionOrDurable(unverified, unverified.Text) {
			t.Fatalf("unverified reported Candidate decision %s must not be treated as decision/durable superseder", unverified.ID)
		}
		if isAnchoredRuleOrDecision(unverified) {
			t.Fatalf("unverified reported Candidate decision %s must not be treated as an anchored decision", unverified.ID)
		}
	}
	if !isDecisionOrDurable(stableDecision, stableDecision.Text) {
		t.Fatal("corroborated Stable decision should remain eligible as decision superseder")
	}
	if !isAnchoredRuleOrDecision(stableDecision) {
		t.Fatal("corroborated Stable decision should remain eligible as an anchored decision")
	}

	newState := func(entries ...*entry.Entry) *store.State {
		m := make(map[string]*entry.Entry, len(entries))
		for _, e := range entries {
			m[e.ID] = e
		}
		return &store.State{
			Entries: m,
			Graph: &store.Graph{
				Nodes: map[string]*store.Node{
					"n-nq": {ID: "n-nq", Type: "project", Name: "NebulaQueue", Status: "active"},
				},
				Assertions: map[string]*store.Assertion{},
			},
		}
	}

	// 1. Direct demotion check: neither an ambient Candidate decision nor a DM other-party
	// Candidate decision may apply the 0.4x supersede demotion to an older owner-confirmed fact.
	const origScore = 1.25
	stCandOnly := newState(oldOwnerFact, ambientCandidateDecision, dmOtherCandidateDecision)
	for _, unverified := range []*entry.Entry{ambientCandidateDecision, dmOtherCandidateDecision} {
		cands := []searchCand{
			{e: oldOwnerFact, score: origScore, text: oldOwnerFact.Text, auth: entryAuthorityWeight(oldOwnerFact)},
			{e: unverified, score: 1.0, text: unverified.Text, auth: entryAuthorityWeight(unverified)},
		}
		applyDecisionSupersedeDemotion(stCandOnly, cands)
		if math.Abs(cands[0].score-origScore) > 1e-12 {
			t.Fatalf("owner-confirmed fact was demoted by %s: score=%v, want %v", unverified.ID, cands[0].score, origScore)
		}
	}

	// 2. End-to-end Search (unindexed and indexed) without Stable decision: owner-confirmed fact
	// outranks both unverified Candidate decisions, and neither is anchored into entity rules.
	for name, res := range map[string]Result{
		"direct":  Search(stCandOnly, Query{Text: "NebulaQueue metadata compaction", Today: "2026-12-14", Limit: 5}),
		"indexed": SearchWithIndex(NewIndex(stCandOnly), Query{Text: "NebulaQueue metadata compaction", Today: "2026-12-14", Limit: 5}),
	} {
		if len(res.Hits) == 0 || res.Hits[0].ID != oldOwnerFact.ID {
			t.Errorf("%s search top hit = %+v, want %s first", name, res.Hits, oldOwnerFact.ID)
		}
		for _, ec := range res.Entities {
			for _, r := range ec.Rules {
				if r.ID == ambientCandidateDecision.ID || r.ID == dmOtherCandidateDecision.ID {
					t.Errorf("%s entity expansion anchored unverified Candidate decision %s", name, r.ID)
				}
			}
		}
	}

	// 3. Positive e2e anchor control: when a corroborated Stable decision is present alongside the
	// unverified Candidate decisions, entity expansion must populate ec.Rules with the Stable decision
	// while still excluding both Candidate decisions (proving the anchor path is truly exercised).
	stWithStable := newState(oldOwnerFact, ambientCandidateDecision, dmOtherCandidateDecision, stableDecision)
	for name, res := range map[string]Result{
		"direct":  Search(stWithStable, Query{Text: "NebulaQueue metadata compaction", Today: "2026-12-14", Limit: 5}),
		"indexed": SearchWithIndex(NewIndex(stWithStable), Query{Text: "NebulaQueue metadata compaction", Today: "2026-12-14", Limit: 5}),
	} {
		if len(res.Entities) == 0 {
			t.Fatalf("%s search returned no entity contexts; expected NebulaQueue expansion", name)
		}
		foundStable := false
		for _, ec := range res.Entities {
			for _, r := range ec.Rules {
				if r.ID == stableDecision.ID {
					foundStable = true
				}
				if r.ID == ambientCandidateDecision.ID || r.ID == dmOtherCandidateDecision.ID {
					t.Errorf("%s entity expansion anchored unverified Candidate decision %s", name, r.ID)
				}
			}
		}
		if !foundStable {
			t.Errorf("%s entity expansion did not include corroborated Stable decision %s in ec.Rules (entities=%+v)", name, stableDecision.ID, res.Entities)
		}
	}

	// 4. Positive demotion control: a corroborated Stable decision still applies the 0.4x demotion.
	candsStable := []searchCand{
		{e: oldOwnerFact, score: origScore, text: oldOwnerFact.Text, auth: entryAuthorityWeight(oldOwnerFact)},
		{e: stableDecision, score: 1.0, text: stableDecision.Text, auth: entryAuthorityWeight(stableDecision)},
	}
	applyDecisionSupersedeDemotion(stWithStable, candsStable)
	wantDemoted := origScore * decisionSupersedeFactor
	if math.Abs(candsStable[0].score-wantDemoted) > 1e-12 {
		t.Fatalf("corroborated Stable decision score = %v, want demoted %v", candsStable[0].score, wantDemoted)
	}
}
