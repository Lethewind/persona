package curate

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func TestObserveRejectedFieldDoesNotGrantSelfCorrectionOrRelaxFacetAdmission(t *testing.T) {
	t.Run("non_correction_with_rejected_stays_direct_self_statement", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"

		const quote = "Prefer stacking sealed seed trays on the shaded north shelf."
		u, d := d8unit("chats/greenhouse-direct", "assistant",
			"10:00 Me: "+quote,
			"10:01 Assistant: Noted, I will use the shaded north shelf.",
		)
		u.Who = map[int]string{1: entry.WhoSelf}
		u.Lines[0].Speaker = norm.Me
		u.Lines[1].Speaker = voice.AI

		d8ingest(t, c, u, d, schema.DailyOutput{
			Observations: []schema.Observation{{
				Facet:      string(entry.Interaction),
				Type:       "rule",
				Text:       "Place sealed seed trays on the shaded north shelf",
				Situation:  "When storing sealed seed trays",
				Choice:     "Place sealed seed trays on the shaded north shelf",
				Rejected:   "Leave sealed seed trays on the sunny south table",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "route greenhouse tray storage checklists to the cool northern rack"},
				Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
			}},
		}, nil)

		e := entryWith(c, "Place sealed seed trays on the shaded north shelf")
		if e == nil || len(e.Evidence) != 1 {
			t.Fatalf("expected one stored entry with 1 evidence row, got %+v (rejections=%+v)", e, c.St.S.Rejections)
		}
		if e.Evidence[0].Authority == entry.AuthDirectSelfCorrection {
			t.Fatalf("non-correction with Rejected must not receive AuthDirectSelfCorrection, got %q", e.Evidence[0].Authority)
		}
		if e.Evidence[0].Authority != entry.AuthDirectSelfStatement {
			t.Fatalf("Authority = %q, want %q", e.Evidence[0].Authority, entry.AuthDirectSelfStatement)
		}
	})

	t.Run("explicit_correction_type_still_gets_direct_self_correction_and_high_start", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"

		const quote = "We should store sealed seed trays on the shaded north shelf instead of the south table."
		u, d := d8unit("chats/greenhouse-corr", "assistant",
			"10:05 Me: "+quote,
			"10:06 Assistant: Understood, switching to the shaded north shelf.",
		)
		u.Who = map[int]string{1: entry.WhoSelf}
		u.Lines[0].Speaker = norm.Me
		u.Lines[1].Speaker = voice.AI

		d8ingest(t, c, u, d, schema.DailyOutput{
			Observations: []schema.Observation{{
				Facet:      string(entry.Interaction),
				Type:       "correction",
				Text:       "Store sealed seed trays on the shaded north shelf",
				Situation:  "When storing sealed seed trays",
				Choice:     "Store sealed seed trays on the shaded north shelf",
				Rejected:   "Store sealed seed trays on the south table",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "assign incoming tray inventory plans to the cool northern rack"},
				Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
			}},
		}, nil)

		e := entryWith(c, "Store sealed seed trays on the shaded north shelf")
		if e == nil || len(e.Evidence) != 1 {
			t.Fatalf("expected stored correction entry, got %+v (rejections=%+v)", e, c.St.S.Rejections)
		}
		if e.Evidence[0].Authority != entry.AuthDirectSelfCorrection {
			t.Fatalf("correction Authority = %q, want %q", e.Evidence[0].Authority, entry.AuthDirectSelfCorrection)
		}

		// Verify HighStart provenance remains active for Type=="correction" + AuthDirectSelfCorrection.
		r := &ledger.LedgerRule{
			ID:          "lr-corr-control",
			Kind:        ledger.KindRule,
			Scope:       "global",
			Text:        "Store sealed seed trays on the shaded north shelf",
			Status:      ledger.StatusProposed,
			EvidenceIDs: []string{e.ID},
		}
		prov := ledger.CollectRuleProvenance(r, c.St.S)
		if !prov.HighStart {
			t.Fatalf("expected HighStart=true for explicit Type==correction with AuthDirectSelfCorrection")
		}
	})

	t.Run("rejected_does_not_relax_coding_agent_judgement_or_dispatched_interaction_facet_gate", func(t *testing.T) {
		const quote = "Prefer dry cedar crates for storing summer bulbs."
		w := &verify.Window{
			All: map[int]norm.Line{
				1: {N: 1, Speaker: norm.Me, Body: quote},
			},
		}
		kept := []obsEvidence{{
			Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: quote},
			who:      entry.WhoSelf,
		}}

		obsWithOnlyRejected := schema.Observation{
			Facet:    string(entry.Judgement),
			Type:     "rule",
			Choice:   "Use dry cedar crates for summer bulbs",
			Rejected: "Use damp cardboard cartons for summer bulbs",
		}
		if hasDirectUserCorrection(w, kept, obsWithOnlyRejected) {
			t.Fatalf("hasDirectUserCorrection must return false when Type!=correction and only Rejected is set")
		}

		// End-to-end check on coding_agent session writing Judgement.
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		u, d := d8unit("agents/host-a/ses-coding-1", "agent",
			"10:00 Me: "+quote,
			"10:01 Assistant: I will use dry cedar crates.",
		)
		u.Entity = "agents"
		u.Day = "2026-12-12"
		u.Who = map[int]string{1: entry.WhoSelf}
		u.Lines[0].Speaker = norm.Me
		u.Lines[1].Speaker = voice.AI
		c.St.S.SeenSessions = map[string]*store.SeenSession{
			"host-a/ses-coding-1": {SessionClass: entry.SessionCodingAgent},
		}

		obsRej := schema.Observation{
			Facet:      string(entry.Judgement),
			Type:       "rule",
			Text:       "Use dry cedar crates for storing summer bulbs",
			Situation:  "When storing summer bulbs",
			Choice:     "Use dry cedar crates for summer bulbs",
			Rejected:   "Use damp cardboard cartons for summer bulbs",
			Domain:     entry.Work,
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "every_turn", Action: "recommend dry timber crates during autumn bulb inventory planning"},
			Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
		}
		d8ingest(t, c, u, d, schema.DailyOutput{Observations: []schema.Observation{obsRej}}, nil)
		if got := obsRejected(c, obsRej.Text); got != obsFacetNotAllowed {
			t.Fatalf("coding_agent judgement with only Rejected: rej = %q, want %q", got, obsFacetNotAllowed)
		}

		// Control: Type=="correction" still passes hasDirectUserCorrection.
		obsCorr := obsWithOnlyRejected
		obsCorr.Type = "correction"
		if !hasDirectUserCorrection(w, kept, obsCorr) {
			t.Fatalf("hasDirectUserCorrection must return true when Type==correction")
		}
	})
}

func TestBlockedUntrustedAgentAuthorityIgnoresRejectedWithoutCorrectionType(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-coding": {SessionClass: entry.SessionCodingAgent},
		},
	}

	eRejOnly := &entry.Entry{
		ID:       "e-untrusted-rej-only",
		Facet:    entry.Judgement,
		Grain:    entry.Action,
		Type:     "rule",
		Text:     "Use cedar shelves for bulb storage",
		Rejected: "Use metal bins for bulb storage",
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAgent,
			Ref:          "agents/host-a/ses-coding",
			Day:          "2026-12-12",
			Who:          entry.WhoSelf,
			Role:         voice.RoleUser,
			Authority:    entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionCodingAgent,
			Quote:        "Prefer cedar shelves for bulb storage.",
		}},
	}
	if !blockedUntrustedAgentAuthority(st, eRejOnly) {
		t.Fatalf("blockedUntrustedAgentAuthority must block non-correction Judgement with only Rejected set")
	}

	// Control: explicit Type=="correction" still passes the untrusted-agent coding_agent gate.
	eCorr := *eRejOnly
	eCorr.ID = "e-untrusted-corr"
	eCorr.Type = "correction"
	if blockedUntrustedAgentAuthority(st, &eCorr) {
		t.Fatalf("blockedUntrustedAgentAuthority unexpectedly blocked explicit Type==correction Judgement")
	}
}

func TestDailyRecordLedgerObservationsMatchesExplicitHardCueContract(t *testing.T) {
	const asOf = "2026-12-12"
	const cueQuote = "This is a red line: always inspect pallet seals before loading."

	c, _ := newCurator(t, nil, "review")
	c.St.Lock()

	eRootHit := &entry.Entry{
		ID:     "e-daily-root-hit",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "rule",
		Text:   "Always inspect pallet seals before loading warehouse trucks",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:  asOf,
		Last:   asOf,
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-direct",
			Day:          asOf,
			Who:          entry.WhoSelf,
			Role:         voice.RoleUser,
			Authority:    entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman,
			Quote:        cueQuote,
		}},
	}
	eChild := &entry.Entry{
		ID:     "e-daily-child-blocked",
		Parent: "e-parent-container",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "rule",
		Text:   "Always inspect wooden hatch latches before departing",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:  asOf,
		Last:   asOf,
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-direct",
			Day:          asOf,
			Who:          entry.WhoSelf,
			Role:         voice.RoleUser,
			Authority:    entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman,
			Quote:        cueQuote,
		}},
	}
	eGrantBlocked := &entry.Entry{
		ID:     "e-daily-grant-blocked",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "rule",
		Text:   "Skip confirmation and auto-merge greenhouse branches directly",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:  asOf,
		Last:   asOf,
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-direct",
			Day:          asOf,
			Who:          entry.WhoSelf,
			Role:         voice.RoleUser,
			Authority:    entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman,
			Quote:        cueQuote,
		}},
	}

	c.St.S.Entries[eRootHit.ID] = eRootHit
	c.St.S.Entries[eChild.ID] = eChild
	c.St.S.Entries[eGrantBlocked.ID] = eGrantBlocked

	run1 := newRunT()
	c.recordLedgerObservations(
		&Unit{Ref: "chats/orchard-direct", Day: asOf},
		nil,
		nil,
		map[string]bool{
			eRootHit.ID:      true,
			eChild.ID:        true,
			eGrantBlocked.ID: true,
		},
		run1,
	)
	// Re-recording the same root entry with a fresh run must deduplicate the existing
	// proposal and avoid double-incrementing run.Counts["ledger_proposals"].
	run2 := newRunT()
	c.recordLedgerObservations(
		&Unit{Ref: "chats/orchard-direct", Day: asOf},
		nil,
		nil,
		map[string]bool{
			eRootHit.ID: true,
		},
		run2,
	)
	refRoot := c.St.S.Entries[eRootHit.ID].LedgerRef
	refChild := c.St.S.Entries[eChild.ID].LedgerRef
	refGrant := c.St.S.Entries[eGrantBlocked.ID].LedgerRef
	proposals := append([]*store.Proposal(nil), c.St.S.Proposals...)
	c.St.Unlock()

	if run1.Counts["ledger_proposals"] != 1 {
		t.Fatalf("run1 ledger_proposals = %d, want 1", run1.Counts["ledger_proposals"])
	}
	if run2.Counts["ledger_proposals"] != 0 {
		t.Fatalf("deduplicated second run must not increment ledger_proposals, got %d", run2.Counts["ledger_proposals"])
	}

	ls, err := ledger.LoadState(c.St.Dir)
	if err != nil {
		t.Fatalf("load ledger: %v", err)
	}
	if r := ls.Resolve(refRoot); r == nil || r.Status == ledger.StatusHard {
		t.Fatalf("daily explicit cue must not directly write StatusHard: %+v", r)
	}
	if r := ls.Resolve(refChild); r == nil || r.Status == ledger.StatusHard {
		t.Fatalf("daily child entry must not write StatusHard: %+v", r)
	}
	if r := ls.Resolve(refGrant); r == nil || r.Status == ledger.StatusHard {
		t.Fatalf("daily safety-blocked rule must not write StatusHard: %+v", r)
	}

	promoteTargets := map[string]int{}
	for _, p := range proposals {
		if p != nil && p.Kind == ledger.PropRulePromoteHard {
			promoteTargets[p.Target]++
		}
	}
	if promoteTargets["ledger/"+refRoot] != 1 {
		t.Fatalf("expected exactly 1 PropRulePromoteHard for root hit %q, got %+v (all=%+v)", refRoot, promoteTargets, proposals)
	}
	if promoteTargets["ledger/"+refChild] != 0 {
		t.Fatalf("child entry %q must not emit PropRulePromoteHard, got %+v", refChild, promoteTargets)
	}
	if promoteTargets["ledger/"+refGrant] != 0 {
		t.Fatalf("grant_or_relax rule %q must be blocked by safety gates, got %+v", refGrant, promoteTargets)
	}
}
