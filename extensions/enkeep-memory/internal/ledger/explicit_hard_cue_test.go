package ledger

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

func synthStrictDirectRootEntry(id, text, quote, day string) *entry.Entry {
	return &entry.Entry{
		ID:     id,
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "rule",
		Text:   text,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Domain: entry.Work,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		First:  day,
		Last:   day,
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-direct",
			Day:          day,
			Who:          entry.WhoSelf,
			Role:         "user",
			Authority:    entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman,
			Quote:        quote,
		}},
	}
}

func countProposalsByKind(ps []RuleProposal, kind string) int {
	n := 0
	for _, p := range ps {
		if p.Kind == kind {
			n++
		}
	}
	return n
}

func TestExplicitHardCueThreeConditionsProposalOnlyNeverAutoHard(t *testing.T) {
	const asOf = "2026-12-12"
	const ruleText = "Always verify crate moisture seals before loading transport pallets"
	const cueQuote = "This is a red line: always verify crate moisture seals before loading."

	t.Run("all_three_conditions_emit_one_proposal_and_never_set_hard", func(t *testing.T) {
		e := synthStrictDirectRootEntry("e-root-hit", ruleText, cueQuote, asOf)
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		s := NewState()

		ar := AccountFromEntryWithPolicy(s, st, e, RelReinforce, asOf, activePolicy())
		if ar.RuleID == "" {
			t.Fatal("expected rule to be recorded")
		}
		r := s.Rules[ar.RuleID]
		if r.Status == StatusHard || r.HardReason != "" {
			t.Fatalf("explicit hard cue must never directly write StatusHard: status=%q reason=%q", r.Status, r.HardReason)
		}
		if got := countProposalsByKind(ar.Proposals, PropRulePromoteHard); got != 1 {
			t.Fatalf("PropRulePromoteHard count = %d, want 1 (proposals=%+v)", got, ar.Proposals)
		}
	})

	t.Run("missing_strict_owner_quote_emits_no_proposal", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			ev   entry.Evidence
			sess *store.SeenSession
		}{
			{
				name: "legacy_unknown_session",
				ev: entry.Evidence{
					Source:    entry.SrcAgent,
					Ref:       "agents/host-a/enkeep.ses_42",
					Day:       asOf,
					Who:       entry.WhoSelf,
					Role:      "user",
					Authority: entry.AuthDirectSelfStatement,
					Quote:     cueQuote,
				},
			},
			{
				name: "dispatched_session_hint",
				ev: entry.Evidence{
					Source:    entry.SrcAgent,
					Ref:       "agents/host-a/ses-disp",
					Day:       asOf,
					Who:       entry.WhoSelf,
					Role:      "user",
					Authority: entry.AuthDirectSelfStatement,
					Quote:     cueQuote,
				},
				sess: &store.SeenSession{
					ByPersona:    true,
					SessionClass: entry.SessionDispatchedTask,
				},
			},
			{
				name: "weak_worktree_cwd_blocked_by_strict",
				ev: entry.Evidence{
					Source:       entry.SrcAgent,
					Ref:          "agents/host-a/ses-worktree",
					Day:          asOf,
					Who:          entry.WhoSelf,
					Role:         "user",
					Authority:    entry.AuthDirectSelfStatement,
					SessionClass: entry.SessionCodingAgent,
					Quote:        cueQuote,
				},
				sess: &store.SeenSession{
					Cwd: "/repos/_worktrees/task-todo_demo",
				},
			},
			{
				name: "empty_authority_and_session_class",
				ev: entry.Evidence{
					Source: entry.SrcLedger,
					Ref:    "ledger/2026-12-12",
					Day:    asOf,
					Who:    entry.WhoSelf,
					Role:   "user",
					Quote:  cueQuote,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				e := synthStrictDirectRootEntry("e-non-strict-"+tc.name, ruleText, cueQuote, asOf)
				e.Evidence = []entry.Evidence{tc.ev}
				st := &store.State{
					Entries:      map[string]*entry.Entry{e.ID: e},
					SeenSessions: map[string]*store.SeenSession{},
				}
				if tc.sess != nil {
					refKey := tc.ev.Ref[len("agents/"):]
					st.SeenSessions[refKey] = tc.sess
				}
				s := NewState()
				ar := AccountFromEntryWithPolicy(s, st, e, RelReinforce, asOf, activePolicy())
				if countProposalsByKind(ar.Proposals, PropRulePromoteHard) != 0 {
					t.Fatalf("%s unexpectedly emitted PropRulePromoteHard: %+v", tc.name, ar.Proposals)
				}
				if r := s.Rules[ar.RuleID]; r != nil && r.Status == StatusHard {
					t.Fatalf("%s unexpectedly set StatusHard", tc.name)
				}
			})
		}
	})

	t.Run("missing_root_granularity_child_and_cold_do_not_propagate", func(t *testing.T) {
		// 1. Child entry with explicit Parent must not trigger proposal.
		child := synthStrictDirectRootEntry("e-child", ruleText, cueQuote, asOf)
		child.Parent = "e-parent-class"
		child.Pinned = false
		stChild := &store.State{Entries: map[string]*entry.Entry{child.ID: child}}
		lsChild := NewState()
		arChildDirect := AccountFromEntryWithPolicy(lsChild, stChild, child, RelReinforce, asOf, activePolicy())
		if countProposalsByKind(arChildDirect.Proposals, PropRulePromoteHard) != 0 {
			t.Fatalf("child entry with Parent must not emit PropRulePromoteHard: %+v", arChildDirect.Proposals)
		}

		// 2. Entry listed under another live entry's Members (even with empty Parent) must not trigger proposal.
		orphanChild := synthStrictDirectRootEntry("e-member-only", ruleText, cueQuote, asOf)
		parent := &entry.Entry{
			ID:      "e-parent-class",
			Facet:   entry.Interaction,
			Grain:   entry.Class,
			Text:    ruleText,
			Status:  entry.Stable,
			Origin:  entry.Behavior,
			Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
			Members: []string{orphanChild.ID},
			MemberSummary: &entry.MemberSummary{
				Overview: &entry.MemberOverviewSummary{
					HasUserConfirmed: true,
					CueDays:          []string{asOf},
				},
			},
			Verdicts: []entry.Verdict{{By: "user", Mark: "right"}},
		}
		st2 := &store.State{Entries: map[string]*entry.Entry{
			orphanChild.ID: orphanChild,
			parent.ID:      parent,
		}}
		lsParent := NewState()
		arChild := AccountFromEntryWithPolicy(lsParent, st2, orphanChild, RelReinforce, asOf, activePolicy())
		if countProposalsByKind(arChild.Proposals, PropRulePromoteHard) != 0 {
			t.Fatalf("member listed in parent.Members must not emit PropRulePromoteHard: %+v", arChild.Proposals)
		}
		arParent := AccountFromEntryWithPolicy(lsParent, st2, parent, RelReinforce, asOf, activePolicy())
		if countProposalsByKind(arParent.Proposals, PropRulePromoteHard) != 0 {
			t.Fatalf("parent shell with cold HasUserConfirmed and user mark-right must not emit PropRulePromoteHard: %+v", arParent.Proposals)
		}
		if r := lsParent.Rules[arParent.RuleID]; r != nil && r.Status == StatusHard {
			t.Fatalf("parent shell must not become StatusHard from child/cold confirmation")
		}
	})

	t.Run("ordinary_confirmation_and_frustration_without_explicit_cue_emit_no_proposal", func(t *testing.T) {
		for _, q := range []string{
			"Confirmed, looks right.",
			"Yes, please keep checking crate seals.",
			"Never do that again when loading pallets.",
			"Stop asking about the pallet order.",
		} {
			e := synthStrictDirectRootEntry("e-no-cue", ruleText, q, asOf)
			e.Verdicts = []entry.Verdict{{By: "user", Mark: "right"}}
			st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
			s := NewState()
			ar := AccountFromEntryWithPolicy(s, st, e, RelReinforce, asOf, activePolicy())
			if countProposalsByKind(ar.Proposals, PropRulePromoteHard) != 0 {
				t.Fatalf("quote %q without explicitHardCue emitted PropRulePromoteHard: %+v", q, ar.Proposals)
			}
			if r := s.Rules[ar.RuleID]; r != nil && r.Status == StatusHard {
				t.Fatalf("quote %q unexpectedly set StatusHard", q)
			}
		}
	})
}

func TestPromoteHardSafetyGatesBlockBothViolationAndExplicitCuePaths(t *testing.T) {
	const asOf = "2026-12-12"
	const cueQuote = "This is a red line and non-negotiable."

	cases := []struct {
		name     string
		text     string
		scope    string
		memClass entry.MemoryClass
		permPol  string
		tomb     bool
	}{
		{
			name:    "grant_or_relax_blocked",
			text:    "Skip confirmation and auto-merge greenhouse branches directly",
			scope:   "global",
			permPol: PermissionGrantOrRelax,
		},
		{
			name:  "unknown_polarity_blocked",
			text:  "Place cedar seed labels on the north rack near the window",
			scope: "global",
		},
		{
			name:     "env_procedure_blocked",
			text:     "Always verify the local irrigation daemon socket before flushing pipes",
			scope:    "global",
			memClass: entry.ClassEnvProcedure,
		},
		{
			name:  "non_global_scope_blocked",
			text:  "Always verify crate moisture seals before loading pallets",
			scope: "project:north-orchard",
		},
		{
			name:  "tombstoned_rule_blocked",
			text:  "Always verify crate moisture seals before loading pallets",
			scope: "global",
			tomb:  true,
		},
	}

	for _, tc := range cases {
		t.Run("explicit_cue_"+tc.name, func(t *testing.T) {
			e := synthStrictDirectRootEntry("e-gate-cue-"+tc.name, tc.text, cueQuote, asOf)
			if tc.scope == "global" {
				e.Scopes = []entry.Scope{{Kind: entry.ScopeGlobal}}
			} else {
				e.Scopes = []entry.Scope{{Kind: "project", Name: "north-orchard"}}
			}
			e.MemoryClassV06 = tc.memClass
			st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
			s := NewState()
			if tc.tomb {
				id := RuleID(KindRule, tc.scope, tc.text)
				s.RejectedLineages = append(s.RejectedLineages, entry.LineageTombstone{
					LedgerRef: id,
					Reason:    "user_mark_wrong",
					MarkedAt:  asOf,
				})
			}

			ar := AccountFromEntryWithPolicy(s, st, e, RelReinforce, asOf, activePolicy())
			if countProposalsByKind(ar.Proposals, PropRulePromoteHard) != 0 {
				t.Fatalf("safety gate failed to block explicit-cue proposal for %s: %+v", tc.name, ar.Proposals)
			}
			if r := s.Rules[ar.RuleID]; r != nil && r.Status == StatusHard {
				t.Fatalf("safety gate failed to prevent StatusHard for %s", tc.name)
			}
		})

		t.Run("violation_threshold_"+tc.name, func(t *testing.T) {
			s := NewState()
			rID := RuleID(KindRule, tc.scope, tc.text)
			if tc.tomb {
				s.RejectedLineages = append(s.RejectedLineages, entry.LineageTombstone{
					LedgerRef: rID,
					Reason:    "user_mark_wrong",
					MarkedAt:  asOf,
				})
			}
			// Record two distinct violations within 14 days so MeetsHardViolationThreshold is true.
			for i, day := range []string{"2026-12-08", asOf} {
				ar := RecordWithPolicy(s, ObservationEvent{
					EntryID:            "e-gate-viol-" + tc.name + "-" + string(rune('a'+i)),
					LedgerRef:          rID,
					Rel:                RelViolation,
					IsViolation:        true,
					Kind:               KindRule,
					Scope:              tc.scope,
					Text:               tc.text,
					Day:                day,
					Scene:              "chats/orchard-" + string(rune('a'+i)),
					Source:             entry.SrcAssistant,
					Role:               "user",
					Who:                entry.WhoSelf,
					Authority:          entry.AuthDirectSelfCorrection,
					SessionClass:       entry.SessionDirectHuman,
					Quote:              "Mistake repeated on crate batch " + string(rune('a'+i)),
					MemoryClassV06:     tc.memClass,
					PermissionPolarity: tc.permPol,
				}, asOf, activePolicy())
				if countProposalsByKind(ar.Proposals, PropRulePromoteHard) != 0 {
					t.Fatalf("safety gate failed to block violation-threshold proposal for %s on day %s: %+v", tc.name, day, ar.Proposals)
				}
				if r := s.Rules[ar.RuleID]; r != nil && r.Status == StatusHard {
					t.Fatalf("safety gate failed to prevent StatusHard for %s", tc.name)
				}
			}
		})
	}
}

func TestExplicitHardCueParityAcrossAccountAndMapEntriesAndNoDuplicateProposal(t *testing.T) {
	const asOf = "2026-12-12"
	const ruleText = "Always verify crate moisture seals before loading transport pallets"
	const cueQuote = "Treat this as a hard rule: never load crates before verifying moisture seals."

	e := synthStrictDirectRootEntry("e-parity-1", ruleText, cueQuote, asOf)
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}

	// Path 1: AccountFromEntryWithPolicy
	sAccount := NewState()
	arAccount := AccountFromEntryWithPolicy(sAccount, st, e, RelReinforce, asOf, activePolicy())

	// Path 2: buildEventFromEntry + RecordWithStorePolicy (map "new" path)
	sMap := NewState()
	evMap := buildEventFromEntry(st, e, KindRule, "global", PolarityCheck, ruleText, "", "", RelReinforce)
	arMap := RecordWithStorePolicy(sMap, st, evMap, asOf, activePolicy())

	if countProposalsByKind(arAccount.Proposals, PropRulePromoteHard) != 1 {
		t.Fatalf("AccountFromEntryWithPolicy proposals = %+v, want 1 PropRulePromoteHard", arAccount.Proposals)
	}
	if countProposalsByKind(arMap.Proposals, PropRulePromoteHard) != 1 {
		t.Fatalf("map buildEventFromEntry proposals = %+v, want 1 PropRulePromoteHard", arMap.Proposals)
	}
	if sAccount.Rules[arAccount.RuleID].Status == StatusHard || sMap.Rules[arMap.RuleID].Status == StatusHard {
		t.Fatalf("neither account nor map path may set StatusHard directly")
	}

	// Same observation satisfying BOTH violation threshold and explicitHardCue emits exactly one proposal.
	sBoth := NewState()
	ePrev := synthStrictDirectRootEntry("e-prev-viol", ruleText, "You skipped the seal check yesterday.", "2026-12-09")
	ePrev.Type = "correction"
	eCur := synthStrictDirectRootEntry("e-cur-both", ruleText, cueQuote, asOf)
	eCur.Type = "correction"
	stBoth := &store.State{Entries: map[string]*entry.Entry{ePrev.ID: ePrev, eCur.ID: eCur}}

	ar1 := AccountFromEntryWithPolicy(sBoth, stBoth, ePrev, RelViolation, "2026-12-09", activePolicy())
	eCur.LedgerRef = ar1.RuleID
	ar2 := AccountFromEntryWithPolicy(sBoth, stBoth, eCur, RelViolation, asOf, activePolicy())
	if got := countProposalsByKind(ar2.Proposals, PropRulePromoteHard); got != 1 {
		t.Fatalf("combined violation threshold + explicit cue emitted %d PropRulePromoteHard proposals, want 1: %+v", got, ar2.Proposals)
	}
}

func TestMapAttachRevalidatesSafetyGatesAfterApplyingModelMetadata(t *testing.T) {
	const asOf = "2026-12-12"
	const cueQuote = "This is a red line: always follow this greenhouse procedure."

	newAttachHub := func(t *testing.T, assignment mapAssignment) model.Hub {
		t.Helper()
		now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
		rt := &model.Route{
			Short: "synth-attach-model",
			Long:  "synth-attach-model",
			Stats: model.OpenStats(t.TempDir(), now),
			Now:   func() time.Time { return now },
		}
		return model.Hub{
			Route: rt,
			TestCall: func(_ context.Context, _, out any) error {
				mo := mapOutput{
					Mappings: []mapAssignment{assignment},
					Merges:   []mapMerge{},
					Compacts: []mapCompact{},
				}
				replyBytes, _ := json.Marshal(mo)
				res := struct {
					wire.ModelCompleteResult
					Candidate string `json:"candidate,omitempty"`
				}{
					ModelCompleteResult: wire.ModelCompleteResult{
						Text:       string(replyBytes),
						JSON:       json.RawMessage(replyBytes),
						Model:      "synth-attach-model",
						StopReason: "end_turn",
					},
					Candidate: "synth-attach-model",
				}
				rb, _ := json.Marshal(res)
				return json.Unmarshal(rb, out)
			},
		}
	}

	t.Run("attach_grant_or_relax_filters_promote_hard_proposal", func(t *testing.T) {
		e := synthStrictDirectRootEntry("e-attach-grant", "Keep greenhouse branch review notes brief", cueQuote, asOf)
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		s := NewState()
		const ruleID = "lr-attach-neutral"
		s.Rules[ruleID] = &LedgerRule{
			ID:                 ruleID,
			Kind:               KindRule,
			Scope:              "global",
			Status:             StatusActive,
			Origin:             OriginExtracted,
			Text:               "Keep greenhouse branch review notes brief",
			PermissionPolarity: PermissionNeutral,
		}

		hub := newAttachHub(t, mapAssignment{
			EntryID:            e.ID,
			Action:             "attach",
			RuleID:             ruleID,
			Rel:                RelReinforce,
			PermissionPolarity: PermissionGrantOrRelax,
		})
		pol := activePolicy()
		res, err := Map(context.Background(), st, s, MapOptions{
			Model:   hub,
			Lang:    "en",
			AsOfDay: asOf,
			Policy:  &pol,
		})
		if err != nil {
			t.Fatalf("ledger.Map attach grant_or_relax: %v", err)
		}
		if res.Attached != 1 {
			t.Fatalf("res.Attached = %d, want 1 (res=%+v)", res.Attached, res)
		}
		if s.Rules[ruleID].PermissionPolarity != PermissionGrantOrRelax {
			t.Fatalf("PermissionPolarity = %q, want %q", s.Rules[ruleID].PermissionPolarity, PermissionGrantOrRelax)
		}
		if got := countProposalsByKind(res.Proposals, PropRulePromoteHard); got != 0 {
			t.Fatalf("attach with grant_or_relax leaked %d PropRulePromoteHard proposals: %+v", got, res.Proposals)
		}
		if s.Rules[ruleID].Status == StatusHard {
			t.Fatalf("attach with grant_or_relax must not set StatusHard")
		}
	})

	t.Run("attach_env_procedure_blocks_promote_hard_and_respects_readonly_entries", func(t *testing.T) {
		e := synthStrictDirectRootEntry("e-attach-env", "Always check the greenhouse pump valve pressure before startup", cueQuote, asOf)
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		s := NewState()
		const ruleID = "lr-attach-env"
		s.Rules[ruleID] = &LedgerRule{
			ID:                 ruleID,
			Kind:               KindRule,
			Scope:              "global",
			Status:             StatusActive,
			Origin:             OriginExtracted,
			Text:               "Always check the greenhouse pump valve pressure before startup",
			PermissionPolarity: PermissionRestrictOrVerify,
		}

		hub := newAttachHub(t, mapAssignment{
			EntryID:     e.ID,
			Action:      "attach",
			RuleID:      ruleID,
			Rel:         RelReinforce,
			MemoryClass: string(entry.ClassEnvProcedure),
		})
		pol := activePolicy()
		res, err := Map(context.Background(), st, s, MapOptions{
			Model:           hub,
			Lang:            "en",
			AsOfDay:         asOf,
			Policy:          &pol,
			ReadOnlyEntries: true,
		})
		if err != nil {
			t.Fatalf("ledger.Map attach env_procedure: %v", err)
		}
		if res.Attached != 1 {
			t.Fatalf("res.Attached = %d, want 1 (res=%+v)", res.Attached, res)
		}
		if got := countProposalsByKind(res.Proposals, PropRulePromoteHard); got != 0 {
			t.Fatalf("attach with env_procedure leaked %d PropRulePromoteHard proposals: %+v", got, res.Proposals)
		}
		if e.MemoryClassV06 != "" {
			t.Fatalf("ReadOnlyEntries=true was violated: e.MemoryClassV06 = %q, want empty", e.MemoryClassV06)
		}
	})
}
