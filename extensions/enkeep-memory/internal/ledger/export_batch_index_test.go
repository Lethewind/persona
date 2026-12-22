package ledger

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func buildParityFixture() (*State, *store.State, string) {
	const asOf = "2026-12-10"
	st := &store.State{
		Entries: make(map[string]*entry.Entry),
	}
	ls := NewState()
	ls.UpdatedAt = asOf

	// Backing entries covering LedgerRef-only, EvidenceID-only, ViolationID-only,
	// core_profile, workflow_policy, env_procedure, reporting script, adhoc shell, and v07 class leaves.
	st.Entries["e-hard-1"] = &entry.Entry{
		ID:        "e-hard-1",
		Facet:     entry.Interaction,
		Grain:     entry.Action,
		Text:      "Never prune rose canes before verifying spring frost dates",
		Status:    entry.Stable,
		Origin:    entry.Seed,
		LedgerRef: "lr-hard-confirmed",
		First:     "2026-10-01",
		Last:      "2026-12-08",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/garden-a",
			Day:    "2026-12-08",
			Who:    entry.WhoSelf,
			Quote:  "Never prune rose canes before verifying spring frost dates",
		}},
	}
	st.Entries["e-schemea-1"] = &entry.Entry{
		ID:        "e-schemea-1",
		Facet:     entry.Interaction,
		Grain:     entry.Action,
		Text:      "Always double-check watering nozzle pressure before misting seedlings",
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		LedgerRef: "lr-active-schemea",
		First:     "2026-11-01",
		Last:      "2026-12-09",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/bench-1", Day: "2026-11-05", Who: entry.WhoSelf, Quote: "Check nozzle pressure first"},
			{Source: entry.SrcAsk, Ref: "mail/nursery-2", Day: "2026-11-19", Who: entry.WhoSelf, Quote: "Do not mist without checking pressure"},
			{Source: entry.SrcChat, Ref: "docs/shed-3", Day: "2026-12-03", Who: entry.WhoSelf, Quote: "Always check pressure before misting"},
		},
	}
	st.Entries["e-core-profile"] = &entry.Entry{
		ID:        "e-core-profile",
		Facet:     entry.Persona,
		Grain:     entry.Action,
		Text:      "Prefers hand-drawn botanical notebooks over spreadsheets",
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		LedgerRef: "lr-core-profile",
		First:     "2026-11-02",
		Last:      "2026-12-05",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/notes-1", Day: "2026-11-02", Who: entry.WhoSelf, Quote: "I keep hand-drawn botanical notebooks"},
			{Source: entry.SrcAsk, Ref: "mail/notes-2", Day: "2026-11-16", Who: entry.WhoSelf, Quote: "Hand-drawn notebooks suit me best"},
			{Source: entry.SrcChat, Ref: "docs/notes-3", Day: "2026-12-05", Who: entry.WhoSelf, Quote: "Prefer paper notebooks to spreadsheets"},
		},
	}
	st.Entries["e-workflow-stale"] = &entry.Entry{
		ID:        "e-workflow-stale",
		Facet:     entry.Workflow,
		Grain:     entry.Action,
		Text:      "Sort returned library books by call number before shelving",
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		LedgerRef: "lr-workflow-stale",
		First:     "2026-08-01",
		Last:      "2026-09-10",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/lib-1", Day: "2026-08-05", Who: entry.WhoSelf, Quote: "Sort by call number first"},
			{Source: entry.SrcAsk, Ref: "mail/lib-2", Day: "2026-08-20", Who: entry.WhoSelf, Quote: "Always sort returned books first"},
			{Source: entry.SrcChat, Ref: "docs/lib-3", Day: "2026-09-10", Who: entry.WhoSelf, Quote: "Sort call numbers before shelving"},
		},
	}
	st.Entries["e-env-proc"] = &entry.Entry{
		ID:        "e-env-proc",
		Facet:     entry.Tools,
		Grain:     entry.Action,
		Text:      "Run brew update on the workshop shed laptop before printing labels",
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		LedgerRef: "lr-env-proc",
		Flags:     []string{entry.FlagOpsRunbook},
		First:     "2026-11-10",
		Last:      "2026-12-04",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/tools-1",
			Day:    "2026-12-04",
			Who:    entry.WhoSelf,
			Quote:  "Update tools on the shed laptop",
		}},
	}
	st.Entries["e-hot-corr"] = &entry.Entry{
		ID:        "e-hot-corr",
		Facet:     entry.Interaction,
		Grain:     entry.Action,
		Type:      "correction",
		Text:      "Never stack wet clay pots without felt spacers between rims",
		Situation: "When storing washed terracotta pots",
		Exception: "Except miniature starter cups",
		Impact:    entry.Impact{Action: "Insert felt spacers between rims", Object: "clay pots"},
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		LedgerRef: "lr-hot-proposed",
		Flags:     []string{"durable"},
		First:     "2026-12-07",
		Last:      "2026-12-08",
		Evidence: []entry.Evidence{{
			Source:    entry.SrcChat,
			Ref:       "chats/pottery-1",
			Day:       "2026-12-08",
			Who:       entry.WhoSelf,
			Authority: entry.AuthDirectSelfCorrection,
			Quote:     "Never stack wet clay pots without felt spacers",
		}},
	}
	st.Entries["e-scoped-prop"] = &entry.Entry{
		ID:        "e-scoped-prop",
		Facet:     entry.Workflow,
		Grain:     entry.Action,
		Text:      "Stamp borrowing cards in blue ink inside the archive wing",
		Situation: "When checking out rare botanical plates",
		Exception: "Except oversized maps",
		Impact:    entry.Impact{Action: "Use blue archive ink", Object: "archive wing"},
		Scopes:    []entry.Scope{{Kind: entry.ScopeProject, Name: "botanical-archive"}},
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		LedgerRef: "lr-scoped-proposed",
		First:     "2026-11-10",
		Last:      "2026-12-01",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/arch-1", Day: "2026-11-10", Who: entry.WhoSelf, Quote: "Stamp cards in blue ink"},
			{Source: entry.SrcChat, Ref: "chats/arch-2", Day: "2026-12-01", Who: entry.WhoSelf, Quote: "Use blue ink in archive wing"},
		},
	}
	st.Entries["e-v07-leaf-1"] = &entry.Entry{
		ID: "e-v07-leaf-1", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Keep herb drying racks shaded from midday sun", Domain: entry.Life,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/herbs-1", Day: "2026-11-04", Who: entry.WhoSelf, Quote: "Keep herb racks shaded"},
			{Source: entry.SrcAsk, Ref: "mail/herbs-2", Day: "2026-11-18", Who: entry.WhoSelf, Quote: "Never dry herbs in direct sun"},
		},
	}
	st.Entries["e-v07-leaf-2"] = &entry.Entry{
		ID: "e-v07-leaf-2", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Rotate herb drying racks daily for even airflow", Domain: entry.Work,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "docs/herbs-3", Day: "2026-12-02", Who: entry.WhoSelf, Quote: "Rotate drying racks in shade"},
		},
	}
	st.Entries["e-v07-class"] = &entry.Entry{
		ID: "e-v07-class", Facet: entry.Interaction, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Herb drying practices", Members: []string{"e-v07-leaf-1", "e-v07-leaf-2"},
	}

	// Unrelated background entries to ensure index skips non-matching LedgerRef values.
	for i := 0; i < 40; i++ {
		id := fmt.Sprintf("e-bg-%03d", i)
		st.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  entry.World,
			Grain:  entry.Action,
			Text:   fmt.Sprintf("Synthetic greenhouse bench count note %d", i),
			Status: entry.Stable,
			Last:   "2026-12-01",
		}
	}

	// Diverse ledger rules covering every branch of export & classification.
	ls.Rules["lr-hard-confirmed"] = &LedgerRule{
		ID: "lr-hard-confirmed", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text: "Never prune rose canes before verifying spring frost dates", CompactText: "Verify frost dates before pruning roses",
		Status: StatusHard, Origin: OriginUserAuthored, ConfirmedBy: "user", HardReason: HardUserConfirmed,
		EvidenceCount: 3, EvidenceIDs: []string{"e-hard-1@chats/garden-a@2026-12-08"},
		DistinctDays: []string{"2026-12-08"}, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-12-08",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-autohard-ok"] = &LedgerRule{
		ID: "lr-autohard-ok", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text: "Always verify nozzle pressure before misting seedlings", Status: StatusHard, Origin: OriginExtracted,
		HardReason: HardViolationPromoted, EvidenceCount: 3, EvidenceIDs: []string{"e-schemea-1@chats/bench-1@2026-11-05"},
		ViolationCount: 2, ViolationDays: []string{"2026-12-05", "2026-12-09"}, LastViolationAt: "2026-12-09",
		FirstSeen: "2026-11-05", LastEvidenceAt: "2026-12-09", PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-autohard-noquote"] = &LedgerRule{
		ID: "lr-autohard-noquote", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text: "Do not leave shed doors unlatched overnight", Status: StatusHard, Origin: OriginExtracted,
		HardReason: HardViolationPromoted, EvidenceCount: 2, ViolationCount: 2,
		FirstSeen: "2026-11-20", LastEvidenceAt: "2026-12-01", PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-guardrail"] = &LedgerRule{
		ID: "lr-guardrail", Kind: KindGuardrail, Scope: "global",
		Text: "Do not read autumn frost spots on leaves as blight", GuardrailExempt: true,
		Status: StatusActive, Origin: OriginSeedConfirmed, ConfirmedBy: "seed",
		EvidenceCount: 2, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-01",
		Categories: []string{entry.CatHealth}, OriginSpace: "private",
	}
	ls.Rules["lr-active-schemea"] = &LedgerRule{
		ID: "lr-active-schemea", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text:   "Always double-check watering nozzle pressure before misting seedlings",
		Status: StatusActive, Origin: OriginExtracted, EvidenceCount: 3,
		FirstSeen: "2026-11-05", LastEvidenceAt: "2026-12-09",
		PermissionPolarity: PermissionRestrictOrVerify,
		PromotionBasis:     &PromotionBasis{ISOWeeks: 3, SceneTypes: []string{"chat", "mail"}, QuoteIDs: []string{"e-schemea-1"}, Method: PromotionMethod1107Strict},
	}
	ls.Rules["lr-core-profile"] = &LedgerRule{
		ID: "lr-core-profile", Kind: KindRule, Scope: "global",
		Text:   "Prefers hand-drawn botanical notebooks over spreadsheets",
		Status: StatusActive, Origin: OriginExtracted, EvidenceCount: 3,
		FirstSeen: "2026-11-02", LastEvidenceAt: "2026-12-05",
		PermissionPolarity: PermissionNeutral,
	}
	ls.Rules["lr-workflow-stale"] = &LedgerRule{
		ID: "lr-workflow-stale", Kind: KindRule, Scope: "global",
		Text:   "Sort returned library books by call number before shelving",
		Status: StatusActive, Origin: OriginExtracted, EvidenceCount: 3,
		FirstSeen: "2026-08-05", LastEvidenceAt: "2026-09-10",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-env-proc"] = &LedgerRule{
		ID: "lr-env-proc", Kind: KindRule, Scope: "global",
		Text:   "Run brew update on the workshop shed laptop before printing labels",
		Status: StatusActive, Origin: OriginExtracted, EvidenceCount: 1,
		FirstSeen: "2026-11-10", LastEvidenceAt: "2026-12-04",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-hot-proposed"] = &LedgerRule{
		ID: "lr-hot-proposed", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text:   "Never stack wet clay pots without felt spacers between rims",
		Status: StatusProposed, Origin: OriginExtracted, EvidenceCount: 1,
		FirstSeen: "2026-12-08", LastEvidenceAt: "2026-12-08",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-scoped-proposed"] = &LedgerRule{
		ID: "lr-scoped-proposed", Kind: KindRule, Scope: "project:botanical-archive",
		Text:   "Stamp borrowing cards in blue ink inside the archive wing",
		Status: StatusProposed, Origin: OriginExtracted, EvidenceCount: 2,
		FirstSeen: "2026-11-10", LastEvidenceAt: "2026-12-01",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-v07-synth"] = &LedgerRule{
		ID: "lr-v07-synth", Kind: KindRule, Scope: "global",
		Text:   "Always dry culinary herbs in shaded racks with gentle airflow",
		Status: StatusActive, Origin: OriginOverviewSynth, BoundClasses: []string{"e-v07-class"},
		EvidenceCount: 3, FirstSeen: "2026-11-04", LastEvidenceAt: "2026-12-02",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-winner"] = &LedgerRule{
		ID: "lr-winner", Kind: KindRule, Scope: "global",
		Text:   "Confirm watering schedule before leaving greenhouse unattended",
		Status: StatusActive, Origin: OriginUserAuthored, ConfirmedBy: "user",
		SupersedesRuleID: "lr-loser", EvidenceCount: 2, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-09",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-loser"] = &LedgerRule{
		ID: "lr-loser", Kind: KindRule, Scope: "global",
		Text:   "Use default watering schedule when greenhouse is unattended",
		Status: StatusActive, Origin: OriginUserAuthored, ConfirmedBy: "user",
		EvidenceCount: 1, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-11-15",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	// Self-superseding edge case: must NOT set DemotedByConflict=true.
	ls.Rules["lr-self-sup"] = &LedgerRule{
		ID: "lr-self-sup", Kind: KindRule, Scope: "global",
		Text:   "Keep garden twine coiled in the dry drawer",
		Status: StatusActive, Origin: OriginUserAuthored, ConfirmedBy: "user",
		SupersedesRuleID: "lr-self-sup", EvidenceCount: 1, FirstSeen: "2026-11-20", LastEvidenceAt: "2026-12-01",
		PermissionPolarity: PermissionRestrictOrVerify,
		Poles:              []Pole{{When: "rainy day", Choice: "store indoors"}, {When: "dry week", Choice: "hang on hook"}},
	}
	ls.Rules["lr-tombstoned"] = &LedgerRule{
		ID: "lr-tombstoned", Kind: KindRule, Scope: "global",
		Text:   "Deprecated rule about soaking cedar stakes overnight",
		Status: StatusActive, Origin: OriginExtracted, EvidenceCount: 2,
		FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-01",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-merged"] = &LedgerRule{
		ID: "lr-merged", Kind: KindRule, Scope: "global",
		Text: "Merged duplicate rule", Status: StatusActive, MergedInto: "lr-hard-confirmed",
	}
	ls.Rules["lr-retired"] = &LedgerRule{
		ID: "lr-retired", Kind: KindRule, Scope: "global",
		Text: "Retired rule", Status: StatusRetired,
	}
	ls.Rules["lr-demoted"] = &LedgerRule{
		ID: "lr-demoted", Kind: KindRule, Scope: "global",
		Text: "Demoted rule", Status: StatusDemoted,
	}
	ls.Rules["lr-cb-1"] = &LedgerRule{
		ID: "lr-cb-1", Kind: KindRule, Scope: "global",
		Text: "Withdrawn rule one about bench spacing", Status: StatusRetired, Origin: OriginExtracted,
	}
	ls.Rules["lr-cb-2"] = &LedgerRule{
		ID: "lr-cb-2", Kind: KindRule, Scope: "global",
		Text: "Withdrawn rule two about bench height", Status: StatusRetired, Origin: OriginExtracted,
	}
	ls.RejectedLineages = []entry.LineageTombstone{
		{LedgerRef: "lr-tombstoned", MarkedAt: "2026-12-05", MarkedBy: "user", Reason: "wrong"},
		{LedgerRef: "lr-cb-1", MarkedAt: "2026-12-02", MarkedBy: "user", Reason: "wrong"},
		{LedgerRef: "lr-cb-2", MarkedAt: "2026-12-06", MarkedBy: "user", Reason: "wrong"},
	}
	return ls, st, asOf
}

// unindexedBaselineExport computes the exact legacy unindexed single-rule export without exportBatchCtx.
func unindexedBaselineExport(s *State, st *store.State, asOfDay string, pol Policy, opts ExportOptions, mode string) []entry.ResidentLedgerItem {
	if s == nil || len(s.Rules) == 0 {
		return nil
	}
	pol = pol.Normalized()
	asOf := dayPrefix(asOfDay)
	if asOf == "" {
		asOf = latestStateDay(s)
	}
	var keep func(*LedgerRule) bool
	switch mode {
	case "resident":
		keep = func(r *LedgerRule) bool {
			return s.keepResidentExportRule(r, st, asOf, pol, opts.PreserveCoreProfileClass)
		}
	case "all":
		keep = func(r *LedgerRule) bool {
			return r.MergedInto == "" && r.Status != StatusRetired && strings.TrimSpace(r.EffectiveText()) != ""
		}
	case "standing":
		keep = func(r *LedgerRule) bool {
			if r.MergedInto != "" || strings.TrimSpace(r.EffectiveText()) == "" {
				return false
			}
			return s.StandingQualified(r, st, asOf, pol)
		}
	}
	rules := s.Sorted(keep)
	if len(rules) == 0 {
		return nil
	}
	out := make([]entry.ResidentLedgerItem, 0, len(rules))
	for _, r := range rules {
		item := toResidentItemWithOptions(s, st, r, asOf, pol, opts.PreserveCoreProfileClass)
		if opts.UnifiedLine {
			item.Text = strings.TrimSpace(r.Text)
			if item.Text == "" {
				item.Text = strings.TrimSpace(r.EffectiveText())
			}
			item.CompactText = strings.TrimSpace(r.CompactText)
			if exc := strings.TrimSpace(r.Exception); exc != "" || !RecallTier1Enabled() {
				item.Exception = exc
			}
			item.Poles = rawLedgerPoles(r.Poles)
		}
		out = append(out, item)
	}
	return out
}

func TestBatchIndexedExportEquivalenceAgainstUnindexedBaseline(t *testing.T) {
	ls, st, asOf := buildParityFixture()

	policies := []Policy{
		{StandingAutoPromoteMode: StandingAutoPromoteShadow, AllowS6CorroboratedFourFacets: true},
		{StandingAutoPromoteMode: StandingAutoPromoteActive, AllowS6CorroboratedFourFacets: true},
	}

	for _, recallEnv := range []string{"0", "1"} {
		t.Run("recall_tier1="+recallEnv, func(t *testing.T) {
			t.Setenv(RecallTier1Env, recallEnv)
			t.Setenv(RecallEligibleEnv, recallEnv)

			for _, pol := range policies {
				for _, unified := range []bool{false, true} {
					for _, preserveCore := range []bool{false, true} {
						opts := ExportOptions{
							UnifiedLine:              unified,
							PreserveCoreProfileClass: preserveCore,
						}
						tag := fmt.Sprintf("pol=%s/unified=%t/preserve=%t", pol.StandingAutoPromoteMode, unified, preserveCore)

						gotRes := ls.ExportResidentWithOptions(st, asOf, pol, opts)
						wantRes := unindexedBaselineExport(ls, st, asOf, pol, opts, "resident")
						if !reflect.DeepEqual(gotRes, wantRes) {
							t.Fatalf("%s ExportResidentWithOptions mismatch:\ngot:  %+v\nwant: %+v", tag, gotRes, wantRes)
						}

						gotAll := ls.ExportAllWithOptions(st, asOf, pol, opts)
						wantAll := unindexedBaselineExport(ls, st, asOf, pol, opts, "all")
						if !reflect.DeepEqual(gotAll, wantAll) {
							t.Fatalf("%s ExportAllWithOptions mismatch:\ngot:  %+v\nwant: %+v", tag, gotAll, wantAll)
						}

						if !unified && !preserveCore {
							gotStand := ls.ExportStandingAsOf(st, asOf, pol)
							wantStand := unindexedBaselineExport(ls, st, asOf, pol, ExportOptions{}, "standing")
							if !reflect.DeepEqual(gotStand, wantStand) {
								t.Fatalf("%s ExportStandingAsOf mismatch:\ngot:  %+v\nwant: %+v", tag, gotStand, wantStand)
							}
						}
					}
				}
			}

			// Verify self-superseding rule is not marked DemotedByConflict while lr-loser is.
			items := ls.ExportAllWithPolicy(st, asOf, policies[1])
			byID := make(map[string]entry.ResidentLedgerItem, len(items))
			for _, it := range items {
				byID[it.ID] = it
			}
			if !byID["lr-loser"].DemotedByConflict {
				t.Fatal("expected lr-loser to have DemotedByConflict=true")
			}
			if byID["lr-self-sup"].DemotedByConflict {
				t.Fatal("self-superseding rule lr-self-sup must not have DemotedByConflict=true")
			}
		})
	}
}

func TestExportScale500Rules10000EntriesPerformance(t *testing.T) {
	t.Setenv(RecallTier1Env, "1")
	t.Setenv(RecallEligibleEnv, "1")

	const (
		numRules   = 500
		numEntries = 10000
		asOf       = "2026-12-10"
	)

	st := &store.State{Entries: make(map[string]*entry.Entry, numEntries)}
	ls := NewState()
	ls.UpdatedAt = asOf

	for i := 0; i < numRules; i++ {
		rid := fmt.Sprintf("lr-scale-%04d", i)
		status := StatusActive
		origin := OriginExtracted
		confirmed := ""
		if i%5 == 0 {
			status = StatusHard
			origin = OriginUserAuthored
			confirmed = "user"
		} else if i%3 == 0 {
			status = StatusProposed
		}
		ls.Rules[rid] = &LedgerRule{
			ID:                 rid,
			Kind:               KindRule,
			Scope:              "global",
			Polarity:           PolarityCheck,
			Text:               fmt.Sprintf("Verify potting mix moisture before repotting specimen %04d", i),
			CompactText:        fmt.Sprintf("Check mix moisture for specimen %04d", i),
			Status:             status,
			Origin:             origin,
			ConfirmedBy:        confirmed,
			EvidenceCount:      2,
			FirstSeen:          "2026-11-01",
			LastEvidenceAt:     "2026-12-08",
			PermissionPolarity: PermissionRestrictOrVerify,
		}
		if i%20 == 1 {
			ls.Rules[rid].SupersedesRuleID = fmt.Sprintf("lr-scale-%04d", i-1)
		}
	}

	for i := 0; i < numEntries; i++ {
		eid := fmt.Sprintf("e-scale-%05d", i)
		ref := ""
		facet := entry.World
		if i < numRules*2 {
			ref = fmt.Sprintf("lr-scale-%04d", i%numRules)
			facet = entry.Interaction
		}
		st.Entries[eid] = &entry.Entry{
			ID:        eid,
			Facet:     facet,
			Grain:     entry.Action,
			Text:      fmt.Sprintf("Synthetic botanical shelf record %05d", i),
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			LedgerRef: ref,
			First:     "2026-11-01",
			Last:      "2026-12-08",
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/shelf-%d", i%17),
				Day:    "2026-12-08",
				Who:    entry.WhoSelf,
				Quote:  fmt.Sprintf("Synthetic note %d", i),
			}},
		}
	}

	pol := Policy{StandingAutoPromoteMode: StandingAutoPromoteActive, AllowS6CorroboratedFourFacets: true}
	opts := ExportOptions{UnifiedLine: true, PreserveCoreProfileClass: true}

	scansBefore := backingFullPoolScans.Load()
	start := time.Now()
	resItems := ls.ExportResidentWithOptions(st, asOf, pol, opts)
	allItems := ls.ExportAllWithOptions(st, asOf, pol, opts)
	elapsed := time.Since(start)
	scansDelta := backingFullPoolScans.Load() - scansBefore

	if scansDelta != 0 {
		t.Fatalf("indexed batch export performed %d full-pool O(N) scans, want 0", scansDelta)
	}
	if len(resItems) == 0 || len(allItems) != numRules {
		t.Fatalf("unexpected export sizes: resident=%d all=%d (want all=%d)", len(resItems), len(allItems), numRules)
	}
	// The wall-clock budget holds only without the race detector: its instrumentation slows this export several
	// times over, by an amount that depends on the machine. The scan and size checks above hold either way.
	if budget := 500 * time.Millisecond; !raceEnabled && elapsed > budget {
		t.Fatalf("R=%d N=%d batch export took %v (budget %v)", numRules, numEntries, elapsed, budget)
	}
}

func TestLedgerIndexedEdgeCasesAndShortCircuitTruthTable(t *testing.T) {
	const asOf = "2026-12-10"
	const (
		scriptText = "Greenhouse status check canned phrasing for fern tray log"
		adhocText  = "One-off fix for staging greenhouse pump outage"
	)

	// Confirm synthetic fixtures genuinely trigger each underlying detector.
	if !entry.IsAssistantReportingScript(&entry.Entry{Origin: entry.OriginAssistantNote, Text: scriptText}) {
		t.Fatalf("synthetic script fixture must match IsAssistantReportingScript: %q", scriptText)
	}
	if !entry.IsAdhocIncidentShell(&entry.Entry{Text: adhocText}) {
		t.Fatalf("synthetic adhoc fixture must match IsAdhocIncidentShell: %q", adhocText)
	}

	st := &store.State{Entries: make(map[string]*entry.Entry)}
	ls := NewState()
	ls.UpdatedAt = asOf

	// Multi-entry-to-one LedgerRef (deliberately unsorted IDs) plus an unlinked entry (LedgerRef == "").
	st.Entries["e-multi-c"] = &entry.Entry{
		ID: "e-multi-c", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Keep gravel trays level on east bench", LedgerRef: "lr-multi-ref", Last: "2026-12-08",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/east-1", Day: "2026-12-08", Who: entry.WhoSelf, Quote: "Keep gravel trays level"}},
	}
	st.Entries["e-multi-a"] = &entry.Entry{
		ID: "e-multi-a", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Check bench spirit level monthly", LedgerRef: "lr-multi-ref", Last: "2026-11-20",
		Evidence: []entry.Evidence{{Source: entry.SrcAsk, Ref: "mail/east-2", Day: "2026-11-20", Who: entry.WhoSelf, Quote: "Check bench level"}},
	}
	st.Entries["e-multi-b"] = &entry.Entry{
		ID: "e-multi-b", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Shim gravel tray legs before filling", LedgerRef: "lr-multi-ref", Last: "2026-12-01",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "docs/east-3", Day: "2026-12-01", Who: entry.WhoSelf, Quote: "Shim tray legs first"}},
	}
	st.Entries["e-empty-ref"] = &entry.Entry{
		ID: "e-empty-ref", Facet: entry.World, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Empty LedgerRef entry for r.ID==\"\" fallback parity", Last: "2026-12-01",
	}

	// Short-circuit truth-table backing entries.
	st.Entries["e-script-only"] = &entry.Entry{
		ID: "e-script-only", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.OriginAssistantNote,
		Text: scriptText, LedgerRef: "lr-all-script", Last: "2026-12-09",
	}
	st.Entries["e-adhoc-only"] = &entry.Entry{
		ID: "e-adhoc-only", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: adhocText, LedgerRef: "lr-all-adhoc", Last: "2026-12-09",
	}
	st.Entries["e-mix-script"] = &entry.Entry{
		ID: "e-mix-script", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.OriginAssistantNote,
		Text: scriptText, LedgerRef: "lr-mixed-script-normal", Last: "2026-12-09",
	}
	st.Entries["e-mix-normal"] = &entry.Entry{
		ID: "e-mix-normal", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Never mist orchid leaves after sunset", LedgerRef: "lr-mixed-script-normal", Last: "2026-12-09",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/orc-1", Day: "2026-11-05", Who: entry.WhoSelf, Quote: "Never mist orchids after sunset"},
			{Source: entry.SrcAsk, Ref: "mail/orc-2", Day: "2026-11-19", Who: entry.WhoSelf, Quote: "Avoid misting orchids late"},
			{Source: entry.SrcChat, Ref: "docs/orc-3", Day: "2026-12-09", Who: entry.WhoSelf, Quote: "Do not mist orchid leaves at night"},
		},
	}
	st.Entries["e-mix-adhoc-a"] = &entry.Entry{
		ID: "e-mix-adhoc-a", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: adhocText, LedgerRef: "lr-mixed-adhoc-script", Last: "2026-12-09",
	}
	st.Entries["e-mix-adhoc-s"] = &entry.Entry{
		ID: "e-mix-adhoc-s", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.OriginAssistantNote,
		Text: scriptText, LedgerRef: "lr-mixed-adhoc-script", Last: "2026-12-09",
	}
	st.Entries["e-oneoff-1"] = &entry.Entry{
		ID: "e-oneoff-1", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Skip afternoon shade cloth pull today", Flags: []string{entry.ReachOneOff}, LedgerRef: "lr-all-oneoff", Last: "2026-12-09",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/oo-1", Day: "2026-12-09", Who: entry.WhoSelf, Quote: "Skip shade cloth today"}},
	}
	st.Entries["e-oneoff-mix"] = &entry.Entry{
		ID: "e-oneoff-mix", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Skip potting bench sweep today", Flags: []string{entry.ReachOneOff}, LedgerRef: "lr-mixed-oneoff-band0", Last: "2026-12-09",
		Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/oo-2", Day: "2026-12-09", Who: entry.WhoSelf, Quote: "Skip sweep today"}},
	}
	st.Entries["e-band0-pass"] = &entry.Entry{
		ID: "e-band0-pass", Facet: entry.Interaction, Grain: entry.Action, Type: "correction", Status: entry.Stable, Origin: entry.Behavior,
		Text: "Always rinse copper nozzles after liquid fertilizer", Situation: "After feeding seedlings", Exception: "Except plain water flush",
		Impact: entry.Impact{Action: "Rinse copper nozzles", Object: "sprayer"}, Flags: []string{"durable"},
		LedgerRef: "lr-mixed-oneoff-band0", First: "2026-12-08", Last: "2026-12-09",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat, Ref: "chats/fert-1", Day: "2026-12-09", Who: entry.WhoSelf,
			Authority: entry.AuthDirectSelfCorrection, Quote: "Always rinse copper nozzles after fertilizer",
		}},
	}
	st.Entries["e-band0-fail"] = &entry.Entry{
		ID: "e-band0-fail", Facet: entry.World, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Greenhouse shelf note without correction authority", LedgerRef: "lr-proposed-band0-fail", Last: "2026-12-09",
	}

	if !entry.IsOneOffEntry(st.Entries["e-oneoff-1"]) {
		t.Fatal("expected e-oneoff-1 to match IsOneOffEntry")
	}
	if !entry.PassesBand0SecondaryGate(st.Entries["e-band0-pass"]) {
		t.Fatal("expected e-band0-pass to satisfy PassesBand0SecondaryGate")
	}
	if entry.PassesBand0SecondaryGate(st.Entries["e-band0-fail"]) {
		t.Fatal("expected e-band0-fail NOT to satisfy PassesBand0SecondaryGate")
	}

	// 1. Multi-entry-to-one LedgerRef deterministic ID-sorted order and deduplication (0 full-pool scans).
	idx := buildBackingEntryIndex(st)
	multiRule := &LedgerRule{
		ID: "lr-multi-ref", Kind: KindRule, Scope: "global", Status: StatusActive, Origin: OriginExtracted,
		Text: "Keep gravel trays level on east bench", EvidenceIDs: []string{"e-multi-b@docs/east-3@2026-12-01"},
		PermissionPolarity: PermissionRestrictOrVerify, FirstSeen: "2026-11-20", LastEvidenceAt: "2026-12-08",
	}
	wantMultiIDs := []string{"e-multi-a", "e-multi-b", "e-multi-c"}
	for i := 0; i < 50; i++ {
		scansBefore := backingFullPoolScans.Load()
		got := backingEntriesForRuleWithIndex(multiRule, st, idx)
		if backingFullPoolScans.Load() != scansBefore {
			t.Fatal("multi-ref lookup unexpectedly triggered full-pool scan")
		}
		gotIDs := make([]string, len(got))
		for j, e := range got {
			gotIDs[j] = e.ID
		}
		if !slices.Equal(gotIDs, wantMultiIDs) {
			t.Fatalf("iter %d: multi-ref backing IDs = %v, want %v", i, gotIDs, wantMultiIDs)
		}
	}

	// 2. r.ID == "" must fall back to scanning st.Entries and match unindexed backingEntriesForRule identically.
	emptyIDRule := &LedgerRule{ID: "", EvidenceIDs: []string{"e-multi-a"}}
	gotEmpty := backingEntriesForRuleWithIndex(emptyIDRule, st, idx)
	wantEmpty := backingEntriesForRule(emptyIDRule, st)
	if !reflect.DeepEqual(gotEmpty, wantEmpty) {
		t.Fatalf("r.ID==\"\" mismatch: got %d entries, want %d", len(gotEmpty), len(wantEmpty))
	}
	if len(gotEmpty) != 2 || gotEmpty[0].ID != "e-empty-ref" || gotEmpty[1].ID != "e-multi-a" {
		t.Fatalf("unexpected r.ID==\"\" backing entries: %+v", gotEmpty)
	}

	// 3. Truth-table rules compared 100% against unindexedBaselineExport.
	ls.Rules["lr-multi-ref"] = multiRule
	ls.Rules["lr-all-script"] = &LedgerRule{
		ID: "lr-all-script", Kind: KindRule, Scope: "global", Status: StatusActive, Origin: OriginExtracted,
		Text: "Standardized fern log phrasing", FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-09", PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-all-adhoc"] = &LedgerRule{
		ID: "lr-all-adhoc", Kind: KindRule, Scope: "global", Status: StatusActive, Origin: OriginExtracted,
		Text: "Temporary pump check", FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-09", PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-mixed-script-normal"] = &LedgerRule{
		ID: "lr-mixed-script-normal", Kind: KindRule, Scope: "global", Status: StatusActive, Origin: OriginExtracted,
		Text: "Never mist orchid leaves after sunset", FirstSeen: "2026-11-05", LastEvidenceAt: "2026-12-09",
		EvidenceCount: 3, PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-mixed-adhoc-script"] = &LedgerRule{
		ID: "lr-mixed-adhoc-script", Kind: KindRule, Scope: "global", Status: StatusActive, Origin: OriginExtracted,
		Text: "Check pump logs carefully", FirstSeen: "2026-11-05", LastEvidenceAt: "2026-12-09", PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-all-oneoff"] = &LedgerRule{
		ID: "lr-all-oneoff", Kind: KindRule, Scope: "global", Status: StatusProposed, Origin: OriginExtracted,
		Text: "Skip afternoon shade cloth pull today", FirstSeen: "2026-12-09", LastEvidenceAt: "2026-12-09", PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-mixed-oneoff-band0"] = &LedgerRule{
		ID: "lr-mixed-oneoff-band0", Kind: KindRule, Scope: "global", Status: StatusProposed, Origin: OriginExtracted,
		Text: "Always rinse copper nozzles after liquid fertilizer", FirstSeen: "2026-12-09", LastEvidenceAt: "2026-12-09", PermissionPolarity: PermissionRestrictOrVerify,
	}
	ls.Rules["lr-proposed-band0-fail"] = &LedgerRule{
		ID: "lr-proposed-band0-fail", Kind: KindRule, Scope: "global", Status: StatusProposed, Origin: OriginExtracted,
		Text: "Greenhouse shelf note without correction authority", FirstSeen: "2026-12-09", LastEvidenceAt: "2026-12-09", PermissionPolarity: PermissionRestrictOrVerify,
	}

	for _, pol := range []Policy{
		{StandingAutoPromoteMode: StandingAutoPromoteShadow, AllowS6CorroboratedFourFacets: true},
		{StandingAutoPromoteMode: StandingAutoPromoteActive, AllowS6CorroboratedFourFacets: true},
	} {
		opts := ExportOptions{UnifiedLine: true, PreserveCoreProfileClass: true}
		if got, want := ls.ExportResidentWithOptions(st, asOf, pol, opts), unindexedBaselineExport(ls, st, asOf, pol, opts, "resident"); !reflect.DeepEqual(got, want) {
			t.Fatalf("pol=%s truth-table ExportResidentWithOptions mismatch:\ngot:  %+v\nwant: %+v", pol.StandingAutoPromoteMode, got, want)
		}
		if got, want := ls.ExportAllWithOptions(st, asOf, pol, opts), unindexedBaselineExport(ls, st, asOf, pol, opts, "all"); !reflect.DeepEqual(got, want) {
			t.Fatalf("pol=%s truth-table ExportAllWithOptions mismatch:\ngot:  %+v\nwant: %+v", pol.StandingAutoPromoteMode, got, want)
		}
		if got, want := ls.ExportStandingAsOf(st, asOf, pol), unindexedBaselineExport(ls, st, asOf, pol, ExportOptions{}, "standing"); !reflect.DeepEqual(got, want) {
			t.Fatalf("pol=%s truth-table ExportStandingAsOf mismatch:\ngot:  %+v\nwant: %+v", pol.StandingAutoPromoteMode, got, want)
		}
	}
}

func TestIndexedWriteAndFormatPathsEquivalence(t *testing.T) {
	lsBase, st, asOf := buildParityFixture()

	// Add an eligible proposed rule for EvaluateAutoPromotionsBounded (Scheme A promotion)
	// and an opposing-polarity pair sharing a topic for ResolveConflicts.
	st.Entries["e-promotable"] = &entry.Entry{
		ID: "e-promotable", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
		Text: "Always rinse seed flats with warm water before reuse", LedgerRef: "lr-promotable",
		First: "2026-10-15", Last: "2026-12-08",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/flat-1", Day: "2026-10-15", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Rinse seed flats with warm water first"},
			{Source: entry.SrcAsk, Ref: "asks/flat-2", Day: "2026-11-03", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Always rinse seed flats before reuse"},
			{Source: entry.SrcRecording, Ref: "recordings/flat-3", Day: "2026-11-18", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Use warm water on seed flats"},
			{Source: entry.SrcChat, Ref: "chats/flat-4", Day: "2026-12-08", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Remember warm water rinse for flats"},
		},
	}
	lsBase.Rules["lr-promotable"] = &LedgerRule{
		ID: "lr-promotable", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text: "Always rinse seed flats with warm water before reuse", Status: StatusProposed, Origin: OriginExtracted,
		EvidenceCount: 3, FirstSeen: "2026-11-03", LastEvidenceAt: "2026-12-08",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	lsBase.Rules["lr-conflict-act"] = &LedgerRule{
		ID: "lr-conflict-act", Kind: KindRule, Scope: "global", Polarity: PolarityAct,
		Text: "Open greenhouse roof vents immediately when nursery humidity rises", Status: StatusActive, Origin: OriginUserAuthored,
		ConfirmedBy: "user", EvidenceCount: 3, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-09",
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	lsBase.Rules["lr-conflict-check"] = &LedgerRule{
		ID: "lr-conflict-check", Kind: KindRule, Scope: "global", Polarity: PolarityCheck,
		Text: "Check weather gauge before opening greenhouse roof vents when nursery humidity rises", Status: StatusActive, Origin: OriginExtracted,
		EvidenceCount: 1, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-11-10",
		PermissionPolarity: PermissionRestrictOrVerify,
	}

	// 1. FormatResidentLines parity + 0 full-pool scans.
	polActive := Policy{StandingAutoPromoteMode: StandingAutoPromoteActive, AllowS6CorroboratedFourFacets: true}
	opts := ExportOptions{UnifiedLine: true, PreserveCoreProfileClass: true}
	scansBefore := backingFullPoolScans.Load()
	gotLines := lsBase.FormatResidentLines(st, asOf, polActive, opts)
	if delta := backingFullPoolScans.Load() - scansBefore; delta != 0 {
		t.Fatalf("FormatResidentLines performed %d full-pool scans, want 0", delta)
	}
	wantLines := formatFilteredUnified(lsBase, st, asOf, opts, func(r *LedgerRule) bool {
		return lsBase.keepResidentExportRule(r, st, asOf, polActive, opts.PreserveCoreProfileClass)
	}, func(r *LedgerRule) bool {
		return !lsBase.hotSlotEligible(r, st, asOf, polActive, opts.PreserveCoreProfileClass)
	})
	if !reflect.DeepEqual(gotLines, wantLines) {
		t.Fatalf("FormatResidentLines indexed vs unindexed mismatch:\ngot:  %+v\nwant: %+v", gotLines, wantLines)
	}

	// 2. HydrateState parity vs unindexed per-rule HydrateRule + 0 full-pool scans.
	hyIdx := lsBase.Clone()
	hyBase := lsBase.Clone()
	scansBefore = backingFullPoolScans.Load()
	nIdx := HydrateState(hyIdx, st)
	if delta := backingFullPoolScans.Load() - scansBefore; delta != 0 {
		t.Fatalf("HydrateState performed %d full-pool scans, want 0", delta)
	}
	ids := make([]string, 0, len(hyBase.Rules))
	for id := range hyBase.Rules {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	nBase := 0
	for _, id := range ids {
		if HydrateRule(hyBase.Rules[id], st) {
			nBase++
		}
	}
	if nIdx != nBase || !reflect.DeepEqual(hyIdx, hyBase) {
		t.Fatalf("HydrateState parity mismatch: nIdx=%d nBase=%d", nIdx, nBase)
	}

	// 3. EnsureProvenanceCache & RecomputeProvenanceCache: 0 full-pool scans and exact provenance match.
	provState := lsBase.Clone()
	provState.ProvenanceCacheVersion = 0
	provState.Rules["lr-active-schemea"].HydratedWeeks = []string{"2020-W01"}
	scansBefore = backingFullPoolScans.Load()
	repEnsure := EnsureProvenanceCache(provState, st)
	if delta := backingFullPoolScans.Load() - scansBefore; delta != 0 {
		t.Fatalf("EnsureProvenanceCache performed %d full-pool scans, want 0", delta)
	}
	if repEnsure.Skipped || repEnsure.RulesScanned != len(provState.Rules) {
		t.Fatalf("unexpected EnsureProvenanceCache report: %+v", repEnsure)
	}
	wantProv := CollectRuleProvenance(provState.Rules["lr-active-schemea"], st)
	if pb := provState.Rules["lr-active-schemea"].PromotionBasis; pb == nil || pb.ISOWeeks != len(wantProv.UserWeeks) || !slices.Equal(pb.QuoteIDs, wantProv.QuoteIDs) {
		t.Fatalf("EnsureProvenanceCache PromotionBasis mismatch: got %+v, want weeks=%d quotes=%v", pb, len(wantProv.UserWeeks), wantProv.QuoteIDs)
	}
	if repIdemp := EnsureProvenanceCache(provState, st); !repIdemp.Skipped {
		t.Fatalf("expected second EnsureProvenanceCache to skip, got %+v", repIdemp)
	}
	snapAfterEnsure := provState.Clone()
	scansBefore = backingFullPoolScans.Load()
	repRecomp := RecomputeProvenanceCache(provState, st)
	if delta := backingFullPoolScans.Load() - scansBefore; delta != 0 {
		t.Fatalf("RecomputeProvenanceCache performed %d full-pool scans, want 0", delta)
	}
	if repRecomp.Skipped || !reflect.DeepEqual(provState, snapAfterEnsure) {
		t.Fatalf("RecomputeProvenanceCache drifted from EnsureProvenanceCache: rep=%+v", repRecomp)
	}

	// 4. EvaluateAutoPromotionsBounded (shadow & active): 0 full-pool scans + matches unindexed predicates.
	for _, pol := range []Policy{
		{StandingAutoPromoteMode: StandingAutoPromoteShadow, AllowS6CorroboratedFourFacets: true},
		{StandingAutoPromoteMode: StandingAutoPromoteActive, AllowS6CorroboratedFourFacets: true},
	} {
		evalState := lsBase.Clone()
		HydrateState(evalState, st)
		refState := evalState.Clone()

		scansBefore = backingFullPoolScans.Load()
		manifest, promoted, deferred := evalState.EvaluateAutoPromotionsBounded(st, asOf, pol, 100, 100)
		if delta := backingFullPoolScans.Load() - scansBefore; delta != 0 {
			t.Fatalf("EvaluateAutoPromotionsBounded(%s) performed %d full-pool scans, want 0", pol.StandingAutoPromoteMode, delta)
		}
		if deferred != 0 {
			t.Fatalf("unexpected deferred=%d", deferred)
		}
		if pol.IsActive() && promoted == 0 {
			t.Fatal("expected at least 1 promoted rule (lr-promotable) in active mode")
		}
		var wantHotIDs, wantStandIDs []string
		cands := make([]*LedgerRule, 0, len(refState.Rules))
		for _, r := range refState.Rules {
			if r != nil && r.MergedInto == "" && r.Status.Live() {
				cands = append(cands, r)
			}
		}
		sortAutoPromotionRules(cands)
		for _, r := range cands {
			if r.Status != StatusProposed {
				continue
			}
			if refState.hotSlotCandidateCore(r, st, asOf) {
				wantHotIDs = append(wantHotIDs, r.ID)
			}
			if ok, _, _ := refState.meetsSchemeA(r, st, asOf, false); ok {
				wantStandIDs = append(wantStandIDs, r.ID)
			}
		}
		var gotHotIDs, gotStandIDs []string
		for _, c := range manifest.HotSlotCandidates {
			gotHotIDs = append(gotHotIDs, c.RuleID)
		}
		for _, c := range manifest.StandingCandidates {
			gotStandIDs = append(gotStandIDs, c.RuleID)
		}
		if !slices.Equal(gotHotIDs, wantHotIDs) {
			t.Fatalf("pol=%s HotSlotCandidates mismatch: got %v, want %v", pol.StandingAutoPromoteMode, gotHotIDs, wantHotIDs)
		}
		if !slices.Equal(gotStandIDs, wantStandIDs) {
			t.Fatalf("pol=%s StandingCandidates mismatch: got %v, want %v", pol.StandingAutoPromoteMode, gotStandIDs, wantStandIDs)
		}
	}

	// 5. ResolveConflicts: 0 full-pool scans + exact winner/loser match with unindexed chooseConflictWinner.
	confState := lsBase.Clone()
	confRef := lsBase.Clone()
	scansBefore = backingFullPoolScans.Load()
	props := confState.ResolveConflicts(st, asOf)
	if delta := backingFullPoolScans.Load() - scansBefore; delta != 0 {
		t.Fatalf("ResolveConflicts performed %d full-pool scans, want 0", delta)
	}
	if len(props) == 0 {
		t.Fatal("expected ResolveConflicts to detect opposing-polarity conflict pair")
	}
	wantWin, wantLose := chooseConflictWinner(confRef, confRef.Rules["lr-conflict-act"], confRef.Rules["lr-conflict-check"], st, asOf)
	if wantWin == nil || wantLose == nil {
		t.Fatal("expected chooseConflictWinner to pick a winner and loser")
	}
	foundPair := false
	for _, p := range props {
		if p.RuleID == wantWin.ID && slices.Contains(p.OtherIDs, wantLose.ID) {
			foundPair = true
			break
		}
	}
	if !foundPair {
		t.Fatalf("ResolveConflicts proposals %+v missing expected winner=%s loser=%s", props, wantWin.ID, wantLose.ID)
	}
	if confState.Rules[wantWin.ID].SupersedesRuleID != wantLose.ID {
		t.Fatalf("winner %s SupersedesRuleID = %q, want %q", wantWin.ID, confState.Rules[wantWin.ID].SupersedesRuleID, wantLose.ID)
	}
}
