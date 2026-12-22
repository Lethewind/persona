package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// buildSyntheticV5LazyEquivalenceDir writes a synthetic, English-only v5 split
// store plus overview-state.json and ledger-state.json whose multi-row entries
// intentionally place their decisive signals (direct self-corrections, owner
// quotes, cross-week / cross-project provenance, direct self facts) on EARLIER
// evidence rows [0..len-2] while leaving a weak trailing row at [-1]. Under
// LazyEvidence=true only [-1] stays resident in memory, so any direct read of
// e.Evidence or any lazy-unsafe helper immediately diverges from eager mode.
func buildSyntheticV5LazyEquivalenceDir(t *testing.T) (string, *overview.State, *ledger.State, []string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.Lock()
	st.S.ActiveDays = []string{
		"2026-11-10", "2026-11-17", "2026-11-24",
		"2026-12-01", "2026-12-03", "2026-12-05", "2026-12-08", "2026-12-10",
	}

	// 1. Multi-day direct self-correction hard rule:
	//    Decisive direct-correction rows sit at [0] and [1]; trailing row [2] is a plain agent sighting.
	eHardRule := &entry.Entry{
		ID:          "ent-hard-rule-1",
		Facet:       entry.Interaction,
		Grain:       entry.Action,
		Type:        "correction",
		Status:      entry.Stable,
		Origin:      entry.Behavior,
		Domain:      entry.Work,
		Text:        "Always run isolated unit verification before proposing a release merge",
		Situation:   "before proposing a release merge",
		Choice:      "run isolated unit verification first",
		Rejected:    "skip verification to save time",
		First:       "2026-11-10",
		Last:        "2026-12-10",
		Count:       4,
		ActiveDays:  []string{"2026-11-10", "2026-11-24", "2026-12-05", "2026-12-10"},
		Kinds:       []string{entry.SrcChat, entry.SrcAgent},
		Flags:       []string{"durable"},
		Scopes:      []entry.Scope{{Kind: entry.ScopeGlobal}},
		MemoryClass: entry.ClassUniversalContract,
		Leverage: &entry.Leverage{
			Principle: "Verify changes before merge",
			Reach:     "cross_project",
			Horizon:   "long",
			Dimension: "decision",
		},
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-alpha",
				Day:       "2026-11-10",
				N:         3,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfCorrection,
				Workspace: "Orchard",
				Quote:     "Never skip isolated unit verification before proposing a merge.",
			},
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-beta",
				Day:       "2026-11-24",
				N:         7,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfCorrection,
				Workspace: "Harbor",
				Quote:     "Stop proposing merges without isolated verification results.",
			},
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-gamma",
				Day:       "2026-12-05",
				N:         11,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Orchard",
				Quote:     "Verification logs must accompany every merge proposal.",
			},
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/session-99",
				Day:          "2026-12-10",
				N:            2,
				Who:          "other",
				Role:         "assistant",
				SessionClass: entry.SessionCodingAgent,
				Workspace:    "Harbor",
				Quote:        "Observed verification step in coding run.",
			},
		},
	}

	// 2. Multi-week cross-project principle backing an overview pattern:
	//    Rows [0..2] carry owner quotes across 3 ISO weeks and 2 projects; trailing row [3] has no quote and no workspace.
	ePrinciple := &entry.Entry{
		ID:         "ent-principle-1",
		Facet:      entry.Judgement,
		Grain:      entry.Action,
		Type:       "principle",
		Status:     entry.Stable,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Text:       "Prefer reversible incremental migrations over single-shot rewrites",
		Situation:  "planning storage format upgrades",
		Choice:     "stage reversible incremental migrations",
		Rejected:   "single-shot irreversible cutover",
		First:      "2026-11-10",
		Last:       "2026-12-08",
		Count:      4,
		ActiveDays: []string{"2026-11-10", "2026-11-17", "2026-12-01", "2026-12-08"},
		Kinds:      []string{entry.SrcChat, entry.SrcAgent},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Leverage: &entry.Leverage{
			Principle: "Stage reversible storage upgrades",
			Reach:     "cross_project",
			Horizon:   "long",
			Dimension: "decision",
		},
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-mig-1",
				Day:       "2026-11-10",
				N:         4,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Orchard",
				Quote:     "Keep every storage migration reversible in small increments.",
			},
			{
				Source:    entry.SrcAssistant,
				Ref:       "docs/design-mig-2",
				Day:       "2026-11-17",
				N:         9,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Harbor",
				Quote:     "Never bet on a single-shot rewrite when a staged migration works.",
			},
			{
				Source:    entry.SrcAsk,
				Ref:       "mail/thread-mig-3",
				Day:       "2026-12-01",
				N:         5,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Meadow",
				Quote:     "Reversible steps let us validate equivalence before flipping defaults.",
			},
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/session-mig-4",
				Day:          "2026-12-08",
				N:            1,
				Who:          "other",
				Role:         "assistant",
				SessionClass: entry.SessionCodingAgent,
			},
		},
	}

	// 3. Persona self-fact whose direct user statement is at [0] while trailing [1] is an untrusted agent row:
	//    Tests EntrySelfFact + EntryIsUntrustedAgentOnly + portrait.Build + export.Usable.
	ePersona := &entry.Entry{
		ID:          "ent-persona-1",
		Facet:       entry.Persona,
		Grain:       entry.Action,
		Type:        "habit",
		Status:      entry.Stable,
		Origin:      entry.Behavior,
		Domain:      entry.Work,
		Text:        "Reviews architecture invariants before diving into implementation details",
		First:       "2026-11-17",
		Last:        "2026-12-08",
		Count:       2,
		ActiveDays:  []string{"2026-11-17", "2026-12-08"},
		Kinds:       []string{entry.SrcChat, entry.SrcAgent},
		MemoryClass: entry.ClassCoreProfile,
		Leverage: &entry.Leverage{
			Dimension: entry.PortraitDimThinkingDecision,
			Reach:     "cross_project",
			Horizon:   "long",
		},
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-self-1",
				Day:       "2026-11-17",
				N:         2,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Orchard",
				Quote:     "I always check architecture invariants before writing code.",
			},
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/session-self-2",
				Day:          "2026-12-08",
				N:            6,
				Who:          "other",
				Role:         "assistant",
				SessionClass: entry.SessionCodingAgent,
			},
		},
	}

	// 4. Workflow class entry referencing member ent-workflow-leaf-1 (also multi-row lazy).
	eWorkflowLeaf := &entry.Entry{
		ID:         "ent-workflow-leaf-1",
		Facet:      entry.Workflow,
		Grain:      entry.Action,
		Type:       "habit",
		Status:     entry.Stable,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Text:       "Separate mechanical refactors from behavior changes in pull requests",
		First:      "2026-11-10",
		Last:       "2026-12-05",
		Count:      3,
		ActiveDays: []string{"2026-11-10", "2026-11-24", "2026-12-05"},
		Kinds:      []string{entry.SrcChat},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-wf-1",
				Day:       "2026-11-10",
				N:         8,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Orchard",
				Quote:     "Keep mechanical refactors in a separate PR from behavior changes.",
			},
			{
				Source:    entry.SrcAssistant,
				Ref:       "docs/design-wf-2",
				Day:       "2026-11-24",
				N:         4,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Harbor",
				Quote:     "Split pure renames out so reviewers can audit logic cleanly.",
			},
			{
				Source:    entry.SrcAsk,
				Ref:       "mail/thread-wf-3",
				Day:       "2026-12-05",
				N:         3,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Meadow",
				Quote:     "One concern per PR keeps review turnaround fast.",
			},
		},
	}

	// 5. S6 assistant_note entry corroborated by 2 earlier direct user quotes + trailing agent note:
	//    Exercises ledger.CorroboratedS6CandidatesWithPolicy and S6BackflowManifest.
	eS6Corrob := &entry.Entry{
		ID:         "ent-s6-corrob-1",
		Facet:      entry.Interaction,
		Grain:      entry.Action,
		Type:       "rule",
		Status:     entry.Stable,
		Origin:     entry.OriginAssistantNote,
		Domain:     entry.Work,
		Text:       "Keep incident summaries concise with exact artifact links",
		First:      "2026-11-17",
		Last:       "2026-12-08",
		Count:      3,
		ActiveDays: []string{"2026-11-17", "2026-12-01", "2026-12-08"},
		Kinds:      []string{entry.SrcChat, entry.SrcAgent},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-s6-1",
				Day:       "2026-11-17",
				N:         1,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Orchard",
				Quote:     "Keep incident summaries concise and link the exact log artifact.",
			},
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-s6-2",
				Day:       "2026-12-01",
				N:         2,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Harbor",
				Quote:     "Short incident summaries with direct links save everyone time.",
			},
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/session-s6-3",
				Day:          "2026-12-08",
				N:            9,
				Who:          "other",
				Role:         "assistant",
				SessionClass: entry.SessionCodingAgent,
			},
		},
	}

	// 6. People fact with direct user quote at [0] and trailing weak row at [1]:
	//    Tests EntryPersonFact.
	ePeople := &entry.Entry{
		ID:         "ent-people-1",
		Facet:      entry.People,
		Grain:      entry.Action,
		Part:       entry.PartFact,
		Person:     "person:sam",
		Type:       "fact",
		Status:     entry.Candidate,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Text:       "Sam maintains the synthetic build queue for Orchard",
		First:      "2026-11-24",
		Last:       "2026-12-05",
		Count:      2,
		ActiveDays: []string{"2026-11-24", "2026-12-05"},
		Kinds:      []string{entry.SrcChat, entry.SrcAgent},
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-ppl-1",
				Day:       "2026-11-24",
				N:         4,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Workspace: "Orchard",
				Quote:     "Sam maintains the synthetic build queue for Orchard.",
			},
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/session-ppl-2",
				Day:          "2026-12-05",
				N:            2,
				Who:          "other",
				Role:         "assistant",
				SessionClass: entry.SessionCodingAgent,
			},
		},
	}

	// 7. Candidate hard rule with 2 earlier cross-day AuthDirectSelfCorrection rows (within 7 days)
	//    and a weak trailing agent row:
	//    Exercises memsrc.StatusInState == "active" promotion via export.StableInState under lazy serve mode.
	eCandHard := &entry.Entry{
		ID:         "ent-cand-hard-1",
		Facet:      entry.Interaction,
		Grain:      entry.Action,
		Type:       "correction",
		Status:     entry.Candidate,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Text:       "Never skip rollback dry-runs on schema migrations",
		Situation:  "preparing schema migrations",
		Choice:     "run rollback dry-runs before release",
		Rejected:   "skip rollback dry-runs",
		First:      "2026-11-12",
		Last:       "2026-12-09",
		Count:      3,
		ActiveDays: []string{"2026-11-12", "2026-11-16", "2026-12-09"},
		Kinds:      []string{entry.SrcChat, entry.SrcAgent},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-cand-1",
				Day:       "2026-11-12",
				N:         1,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfCorrection,
				Workspace: "Orchard",
				Quote:     "Never skip rollback dry-runs on schema migrations.",
			},
			{
				Source:    entry.SrcChat,
				Ref:       "chats/conv-cand-2",
				Day:       "2026-11-16",
				N:         3,
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfCorrection,
				Workspace: "Harbor",
				Quote:     "Always run the rollback dry-run before proposing schema release.",
			},
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/session-cand-3",
				Day:          "2026-12-09",
				N:            5,
				Who:          "other",
				Role:         "assistant",
				SessionClass: entry.SessionCodingAgent,
			},
		},
	}

	// 8-10. Multi-row entries exercising EntryClockOf equivalence (GuardrailExempt, LedgerRef, invalid legacy Clock).
	eClockGuardrail := &entry.Entry{
		ID:              "ent-clock-guardrail-1",
		Facet:           entry.Workflow,
		Grain:           entry.Action,
		Type:            "rule",
		Status:          entry.Stable,
		Origin:          entry.Behavior,
		Domain:          entry.Work,
		GuardrailExempt: true,
		Text:            "Require deterministic checksums on snapshot archives",
		First:           "2026-11-10",
		Last:            "2026-12-01",
		Count:           2,
		ActiveDays:      []string{"2026-11-10", "2026-12-01"},
		Kinds:           []string{entry.SrcChat, entry.SrcAgent},
		Scopes:          []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/cg-1", Day: "2026-11-10", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Require deterministic checksums."},
			{Source: entry.SrcAgent, Ref: "agents/cg-2", Day: "2026-12-01", N: 2, Who: "other", Role: "assistant", SessionClass: entry.SessionCodingAgent},
		},
	}
	eClockLedger := &entry.Entry{
		ID:         "ent-clock-ledger-1",
		Facet:      entry.Judgement,
		Grain:      entry.Action,
		Type:       "principle",
		Status:     entry.Stable,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		LedgerRef:  "lr-verify-01",
		Text:       "Keep ledger-linked rules synced with release checklists",
		First:      "2026-11-11",
		Last:       "2026-12-02",
		Count:      2,
		ActiveDays: []string{"2026-11-11", "2026-12-02"},
		Kinds:      []string{entry.SrcChat, entry.SrcAgent},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/cl-1", Day: "2026-11-11", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "Sync ledger rules with checklists."},
			{Source: entry.SrcAgent, Ref: "agents/cl-2", Day: "2026-12-02", N: 2, Who: "other", Role: "assistant", SessionClass: entry.SessionCodingAgent},
		},
	}
	eClockInvalid := &entry.Entry{
		ID:         "ent-clock-invalid-1",
		Facet:      entry.Persona,
		Grain:      entry.Action,
		Type:       "identity",
		Status:     entry.Stable,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Clock:      entry.ClockKind("legacy-invalid"),
		Text:       "Reviews storage migration plans with explicit invariants",
		First:      "2026-11-12",
		Last:       "2026-12-03",
		Count:      2,
		ActiveDays: []string{"2026-11-12", "2026-12-03"},
		Kinds:      []string{entry.SrcChat, entry.SrcAgent},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/ci-1", Day: "2026-11-12", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "I always review storage migration plans with explicit invariants."},
			{Source: entry.SrcAgent, Ref: "agents/ci-2", Day: "2026-12-03", N: 2, Who: "other", Role: "assistant", SessionClass: entry.SessionCodingAgent},
		},
	}

	// 11. Pure-history multi-row entry with Claims == nil (exercises LegacyClaimsWithEvidence under ClaimsRead=on).
	eHistNoClaims := &entry.Entry{
		ID:         "ent-hist-noclaims-1",
		Facet:      entry.Workflow,
		Grain:      entry.Action,
		Type:       "rule",
		Status:     entry.Stable,
		Origin:     entry.Behavior,
		Domain:     entry.Work,
		Text:       "Archive completed release logs before rotating staging disks",
		First:      "2025-04-10",
		Last:       "2025-06-15",
		Count:      3,
		ActiveDays: []string{"2025-04-10", "2025-05-12", "2025-06-15"},
		Kinds:      []string{entry.SrcChat, entry.SrcAssistant, entry.SrcAsk},
		Scopes:     []entry.Scope{{Kind: entry.ScopeGlobal}},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/hist-nc-1", Day: "2025-04-10", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Era: entry.EraHistory, Workspace: "Orchard"},
			{Source: entry.SrcAssistant, Ref: "docs/hist-nc-2", Day: "2025-05-12", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Era: entry.EraHistory, Workspace: "Harbor"},
			{Source: entry.SrcAsk, Ref: "mail/hist-nc-3", Day: "2025-06-15", N: 3, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Era: entry.EraHistory, Workspace: "Meadow"},
		},
	}

	multiIDs := []string{
		eHardRule.ID,
		ePrinciple.ID,
		ePersona.ID,
		eWorkflowLeaf.ID,
		eS6Corrob.ID,
		ePeople.ID,
		eCandHard.ID,
		eClockGuardrail.ID,
		eClockLedger.ID,
		eClockInvalid.ID,
		eHistNoClaims.ID,
	}
	for _, e := range []*entry.Entry{eHardRule, ePrinciple, ePersona, eWorkflowLeaf, eS6Corrob, ePeople, eCandHard, eClockGuardrail, eClockLedger, eClockInvalid, eHistNoClaims} {
		st.S.Entries[e.ID] = e
	}

	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("initial Save: %v", err)
	}
	if _, err := st.MigrateToSplit(store.SplitMigrateOptions{}); err != nil {
		st.Unlock()
		t.Fatalf("MigrateToSplit: %v", err)
	}
	st.Unlock()
	if err := st.Close(); err != nil {
		t.Fatalf("Close after split: %v", err)
	}

	ov := &overview.State{
		Version: 1,
		Patterns: map[string]*overview.Pattern{
			"ov:contract01": {
				ID:          "ov:contract01",
				Facet:       string(entry.Interaction),
				Kind:        overview.KindContract,
				Perspective: overview.PerspCrossSource,
				Lifecycle:   overview.Core,
				Text:        "Run isolated unit verification before proposing any release merge",
				Polarity:    overview.PolarityCheck,
				Hard:        true,
				HardSource:  overview.HardSourceUserConfirmed,
				EvidenceIDs: []string{eHardRule.ID},
				Created:     "2026-11-10",
				UpdatedAt:   "2026-12-08",
			},
			"ov:principle1": {
				ID:              "ov:principle1",
				Facet:           string(entry.Judgement),
				Kind:            overview.KindPrinciple,
				Perspective:     overview.PerspCrossSource,
				Lifecycle:       overview.Core,
				Text:            "Stage reversible incremental migrations rather than one-shot rewrites",
				DefaultContrast: "Switch the entire storage format in one big-bang rewrite",
				Dimension:       "decision",
				EvidenceIDs:     []string{ePrinciple.ID},
				Created:         "2026-11-10",
				UpdatedAt:       "2026-12-08",
			},
			"ov:workflow01": {
				ID:              "ov:workflow01",
				Facet:           string(entry.Workflow),
				Kind:            overview.KindPrinciple,
				Perspective:     overview.PerspCrossSource,
				Lifecycle:       overview.Core,
				Text:            "Split mechanical refactors from behavior changes in pull requests",
				DefaultContrast: "Bundle mechanical renames and logic changes into one large PR",
				Dimension:       "work_method",
				EvidenceIDs:     []string{eWorkflowLeaf.ID},
				Created:         "2026-11-10",
				UpdatedAt:       "2026-12-05",
			},
			"ov:profile001": {
				ID:          "ov:profile001",
				Facet:       string(entry.Persona),
				Kind:        overview.KindProfileCore,
				Perspective: overview.PerspCrossSource,
				Lifecycle:   overview.Core,
				Text:        "Checks architecture invariants before coding implementation details",
				EvidenceIDs: []string{ePersona.ID},
				Created:     "2026-11-17",
				UpdatedAt:   "2026-12-08",
			},
		},
		Weeks:  map[string]*overview.Run{},
		Months: map[string]*overview.Run{},
	}
	if b, merr := json.MarshalIndent(ov, "", "  "); merr != nil {
		t.Fatalf("marshal overview: %v", merr)
	} else if err := os.WriteFile(filepath.Join(dir, overview.File), b, 0o600); err != nil {
		t.Fatalf("write overview-state.json: %v", err)
	}

	ls := ledger.NewState()
	ls.Rules["lr-verify-01"] = &ledger.LedgerRule{
		ID:                 "lr-verify-01",
		Kind:               ledger.KindRule,
		Scope:              "global",
		Polarity:           "check",
		Text:               "Always run isolated unit verification before proposing a release merge",
		Status:             ledger.StatusProposed,
		Origin:             ledger.OriginExtracted,
		EvidenceIDs:        []string{eHardRule.ID},
		ViolationIDs:       []string{eHardRule.ID},
		PermissionPolarity: ledger.PermissionRestrictOrVerify,
		FirstSeen:          "2026-11-10",
		LastEvidenceAt:     "2026-12-10",
	}
	ls.Rules["lp-mig-0001"] = &ledger.LedgerRule{
		ID:                 "lp-mig-0001",
		Kind:               ledger.KindPrinciple,
		Scope:              "global",
		Text:               "Prefer reversible incremental migrations over single-shot rewrites",
		Status:             ledger.StatusActive,
		Origin:             ledger.OriginOverviewSynth,
		EvidenceIDs:        []string{ePrinciple.ID},
		PermissionPolarity: ledger.PermissionNeutral,
		FirstSeen:          "2026-11-10",
		LastEvidenceAt:     "2026-12-08",
	}
	if b, merr := json.MarshalIndent(ls, "", "  "); merr != nil {
		t.Fatalf("marshal ledger: %v", merr)
	} else if err := os.WriteFile(filepath.Join(dir, ledger.File), b, 0o600); err != nil {
		t.Fatalf("write ledger-state.json: %v", err)
	}

	return dir, ov, ls, multiIDs
}

func cloneOverviewState(t *testing.T, in *overview.State) *overview.State {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal overview clone: %v", err)
	}
	var out overview.State
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal overview clone: %v", err)
	}
	return &out
}

func mustJSONBytes(t *testing.T, label string, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %s: %v", label, err)
	}
	return b
}

// TestLazyEvidenceDualModeByteEquivalence verifies 100% byte-for-byte
// equivalence between eager (LazyEvidence=false) and serve-mode dehydrated
// (LazyEvidence=true, LazyLedgers=true, LazyMemberSummary=true,
// SlimServeEntries=true) across O(1) accessors, overview.RefreshWithOptions,
// portrait.Build, internal/ledger, exit-audit, and per_turn standing outputs,
// while also asserting zero permanent heap hydration and race-free concurrency.
func TestLazyEvidenceDualModeByteEquivalence(t *testing.T) {
	dir, baseOV, baseLS, multiIDs := buildSyntheticV5LazyEquivalenceDir(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	today := "2026-12-10"

	eagerStore, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence: false,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions eager: %v", err)
	}
	defer eagerStore.Close()

	lazyStore, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions lazy: %v", err)
	}
	defer lazyStore.Close()

	stEager := eagerStore.S
	stLazy := lazyStore.S

	// Sanity gate: guarantee lazy mode truly dehydrated every multi-row entry.
	if !stLazy.HasLazyEvidence() {
		t.Fatalf("expected stLazy.HasLazyEvidence() == true")
	}
	for _, id := range multiIDs {
		el := stLazy.Entries[id]
		ee := stEager.Entries[id]
		if el == nil || ee == nil {
			t.Fatalf("missing entry %s", id)
		}
		if !stLazy.IsEvidenceLazy(el) {
			t.Fatalf("entry %s not dehydrated in lazy mode", id)
		}
		if got := len(stLazy.EntryResidentEvidence(el)); got != 1 {
			t.Fatalf("entry %s resident evidence len = %d, want 1", id, got)
		}
		if got, want := stLazy.EntryEvidenceCount(el), len(ee.Evidence); got != want {
			t.Fatalf("entry %s EntryEvidenceCount = %d, want %d", id, got, want)
		}
	}

	// 1. Verify every O(1) State accessor matches eager mode on every entry.
	for _, id := range multiIDs {
		ee, el := stEager.Entries[id], stLazy.Entries[id]
		if stLazy.EntryHard(el) != stEager.EntryHard(ee) {
			t.Errorf("%s EntryHard mismatch: lazy=%v eager=%v", id, stLazy.EntryHard(el), stEager.EntryHard(ee))
		}
		if stLazy.EntryScore(el) != stEager.EntryScore(ee) {
			t.Errorf("%s EntryScore mismatch: lazy=%d eager=%d", id, stLazy.EntryScore(el), stEager.EntryScore(ee))
		}
		if stLazy.EntrySelfFact(el) != stEager.EntrySelfFact(ee) {
			t.Errorf("%s EntrySelfFact mismatch: lazy=%v eager=%v", id, stLazy.EntrySelfFact(el), stEager.EntrySelfFact(ee))
		}
		if stLazy.EntryPersonFact(el) != stEager.EntryPersonFact(ee) {
			t.Errorf("%s EntryPersonFact mismatch: lazy=%v eager=%v", id, stLazy.EntryPersonFact(el), stEager.EntryPersonFact(ee))
		}
		if stLazy.EntryIsUntrustedAgentOnly(el) != stEager.EntryIsUntrustedAgentOnly(ee) {
			t.Errorf("%s EntryIsUntrustedAgentOnly mismatch: lazy=%v eager=%v", id, stLazy.EntryIsUntrustedAgentOnly(el), stEager.EntryIsUntrustedAgentOnly(ee))
		}
		if stLazy.EntryClockOf(el) != stEager.EntryClockOf(ee) || stLazy.EntryClockOf(el) != entry.ClockOf(ee) {
			t.Errorf("%s EntryClockOf mismatch: lazy=%s eager=%s direct=%s", id, stLazy.EntryClockOf(el), stEager.EntryClockOf(ee), entry.ClockOf(ee))
		}
		if memsrc.StatusInState(stLazy, el) != memsrc.StatusInState(stEager, ee) {
			t.Errorf("%s memsrc.StatusInState mismatch: lazy=%q eager=%q", id, memsrc.StatusInState(stLazy, el), memsrc.StatusInState(stEager, ee))
		}
		if memsrc.RankInState(stLazy, el) != memsrc.RankInState(stEager, ee) {
			t.Errorf("%s memsrc.RankInState mismatch: lazy=%d eager=%d", id, memsrc.RankInState(stLazy, el), memsrc.RankInState(stEager, ee))
		}
		if stLazy.EntryHasDirectSelfCorrection(el) != stEager.EntryHasDirectSelfCorrection(ee) {
			t.Errorf("%s EntryHasDirectSelfCorrection mismatch", id)
		}
		if stLazy.EntryBand0ExclusionReason(el) != stEager.EntryBand0ExclusionReason(ee) {
			t.Errorf("%s EntryBand0ExclusionReason mismatch", id)
		}
		if stLazy.EntryPassesBand0SecondaryGate(el) != stEager.EntryPassesBand0SecondaryGate(ee) {
			t.Errorf("%s EntryPassesBand0SecondaryGate mismatch", id)
		}
		if stLazy.EntryAllHistoryEvidence(el) != stEager.EntryAllHistoryEvidence(ee) {
			t.Errorf("%s EntryAllHistoryEvidence mismatch", id)
		}
		if stLazy.EntryAllS3S4Evidence(el) != stEager.EntryAllS3S4Evidence(ee) {
			t.Errorf("%s EntryAllS3S4Evidence mismatch", id)
		}
		if stLazy.EntryEvidenceHasQuote(el) != stEager.EntryEvidenceHasQuote(ee) {
			t.Errorf("%s EntryEvidenceHasQuote mismatch", id)
		}
		if stLazy.EntryEvidenceMinDay(el) != stEager.EntryEvidenceMinDay(ee) {
			t.Errorf("%s EntryEvidenceMinDay mismatch: lazy=%q eager=%q", id, stLazy.EntryEvidenceMinDay(el), stEager.EntryEvidenceMinDay(ee))
		}
	}

	if got := memsrc.StatusInState(stLazy, stLazy.Entries["ent-cand-hard-1"]); got != "active" {
		t.Fatalf("ent-cand-hard-1 StatusInState under lazy serve mode = %q, want active", got)
	}
	if got := stLazy.EntryClockOf(stLazy.Entries["ent-clock-guardrail-1"]); got != entry.ClockGuardrail {
		t.Fatalf("ent-clock-guardrail-1 EntryClockOf = %q, want %q", got, entry.ClockGuardrail)
	}
	if got := stLazy.EntryClockOf(stLazy.Entries["ent-clock-ledger-1"]); got != entry.ClockGuardrail {
		t.Fatalf("ent-clock-ledger-1 EntryClockOf = %q, want %q", got, entry.ClockGuardrail)
	}
	if got := stLazy.EntryClockOf(stLazy.Entries["ent-clock-invalid-1"]); got != entry.ClockDeclaration {
		t.Fatalf("ent-clock-invalid-1 EntryClockOf = %q, want %q", got, entry.ClockDeclaration)
	}
	if cE, errE := entry.LegacyClaimsWithEvidence(stEager.Entries["ent-hist-noclaims-1"], stEager.EntryEvidence(stEager.Entries["ent-hist-noclaims-1"]), ""); errE != nil {
		t.Fatalf("LegacyClaimsWithEvidence eager: %v", errE)
	} else if cL, errL := entry.LegacyClaimsWithEvidence(stLazy.Entries["ent-hist-noclaims-1"], stLazy.EntryEvidence(stLazy.Entries["ent-hist-noclaims-1"]), ""); errL != nil {
		t.Fatalf("LegacyClaimsWithEvidence lazy: %v", errL)
	} else if !bytes.Equal(mustJSONBytes(t, "legacy-claims-eager", cE), mustJSONBytes(t, "legacy-claims-lazy", cL)) {
		t.Fatalf("LegacyClaimsWithEvidence byte mismatch on ent-hist-noclaims-1")
	}

	// 2. overview.RefreshWithOptions (both legacy off and applicability_merge on).
	for _, appMode := range []string{overview.ApplicabilityMergeOff, overview.ApplicabilityMergeOn} {
		ovEager := cloneOverviewState(t, baseOV)
		ovLazy := cloneOverviewState(t, baseOV)
		chEager := overview.RefreshWithOptions(stEager, ovEager, now, overview.RefreshOptions{ApplicabilityMerge: appMode})
		chLazy := overview.RefreshWithOptions(stLazy, ovLazy, now, overview.RefreshOptions{ApplicabilityMerge: appMode})
		if chEager != chLazy {
			t.Fatalf("overview.RefreshWithOptions(%s) changed mismatch: lazy=%v eager=%v", appMode, chLazy, chEager)
		}
		bEager := mustJSONBytes(t, "overview-eager-"+appMode, ovEager)
		bLazy := mustJSONBytes(t, "overview-lazy-"+appMode, ovLazy)
		if !bytes.Equal(bEager, bLazy) {
			t.Fatalf("overview.RefreshWithOptions(%s) byte mismatch:\neager=%s\nlazy =%s", appMode, string(bEager), string(bLazy))
		}
		// Ensure core_stable patterns were NOT silently demoted to candidate.
		for _, pid := range []string{"ov:contract01", "ov:principle1", "ov:workflow01", "ov:profile001"} {
			if p := ovLazy.Patterns[pid]; p == nil || !p.Used() {
				t.Fatalf("overview(%s) pattern %s unexpectedly demoted: %+v", appMode, pid, p)
			}
		}
	}

	// 3. portrait.Build byte equivalence.
	ptOpts := portrait.BuildOptions{Now: now, Lang: "en"}
	ptEager := portrait.Build(stEager, ptOpts)
	ptLazy := portrait.Build(stLazy, ptOpts)
	if bE, bL := mustJSONBytes(t, "portrait-eager", ptEager), mustJSONBytes(t, "portrait-lazy", ptLazy); !bytes.Equal(bE, bL) {
		t.Fatalf("portrait.Build byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}

	// 4. internal/ledger hydration, promotion, provenance, and S6 backflow manifest.
	lsEager := baseLS.Clone()
	lsLazy := baseLS.Clone()
	pol := ledger.DefaultPolicy()
	if nE, nL := ledger.HydrateState(lsEager, stEager), ledger.HydrateState(lsLazy, stLazy); nE != nL {
		t.Fatalf("ledger.HydrateState count mismatch: lazy=%d eager=%d", nL, nE)
	}
	mEager := lsEager.EvaluateAutoPromotions(stEager, today, pol)
	mLazy := lsLazy.EvaluateAutoPromotions(stLazy, today, pol)
	if bE, bL := mustJSONBytes(t, "ledger-promo-eager", mEager), mustJSONBytes(t, "ledger-promo-lazy", mLazy); !bytes.Equal(bE, bL) {
		t.Fatalf("ledger.EvaluateAutoPromotions byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}
	if bE, bL := mustJSONBytes(t, "ledger-state-eager", lsEager), mustJSONBytes(t, "ledger-state-lazy", lsLazy); !bytes.Equal(bE, bL) {
		t.Fatalf("ledger.State byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}
	for id := range lsEager.Rules {
		pE := ledger.CollectRuleProvenance(lsEager.Rules[id], stEager)
		pL := ledger.CollectRuleProvenance(lsLazy.Rules[id], stLazy)
		if bE, bL := mustJSONBytes(t, "prov-eager-"+id, pE), mustJSONBytes(t, "prov-lazy-"+id, pL); !bytes.Equal(bE, bL) {
			t.Fatalf("ledger.CollectRuleProvenance(%s) byte mismatch:\neager=%s\nlazy =%s", id, string(bE), string(bL))
		}
	}
	s6E := ledger.S6BackflowManifest(stEager, pol)
	s6L := ledger.S6BackflowManifest(stLazy, pol)
	if bE, bL := mustJSONBytes(t, "s6-eager", s6E), mustJSONBytes(t, "s6-lazy", s6L); !bytes.Equal(bE, bL) {
		t.Fatalf("ledger.S6BackflowManifest byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}

	// 5. exit-audit (runExitAuditWithLoadedState) byte equivalence under both claims_read=off and claims_read=on.
	for _, claimsMode := range []string{"off", "on"} {
		auditOpts := exitAuditOpts{
			State:         filepath.Join(dir, "state.json"),
			ClaimsRead:    claimsMode,
			Today:         today,
			Lang:          "en",
			ResidentBytes: memsrc.ApplicabilityMaxResidentBytes,
			List:          memsrc.StandingProfileApplicability,
		}
		repEager, _, err := runExitAuditWithLoadedState(auditOpts, stEager, dir, false)
		if err != nil {
			t.Fatalf("runExitAuditWithLoadedState(%s) eager: %v", claimsMode, err)
		}
		repLazy, _, err := runExitAuditWithLoadedState(auditOpts, stLazy, dir, false)
		if err != nil {
			t.Fatalf("runExitAuditWithLoadedState(%s) lazy: %v", claimsMode, err)
		}
		if bE, bL := mustJSONBytes(t, "exit-audit-eager-"+claimsMode, repEager), mustJSONBytes(t, "exit-audit-lazy-"+claimsMode, repLazy); !bytes.Equal(bE, bL) {
			t.Fatalf("exit-audit(%s) byte mismatch:\neager=%s\nlazy =%s", claimsMode, string(bE), string(bL))
		}
	}

	// 6. per_turn standing compilation & memory.entries page byte equivalence.
	ovRefE := cloneOverviewState(t, baseOV)
	ovRefL := cloneOverviewState(t, baseOV)
	overview.RefreshWithOptions(stEager, ovRefE, now, overview.RefreshOptions{})
	overview.RefreshWithOptions(stLazy, ovRefL, now, overview.RefreshOptions{})
	srcE := offlineExitSources{Overview: ovRefE, Ledger: lsEager, Portrait: ptEager}
	srcL := offlineExitSources{Overview: ovRefL, Ledger: lsLazy, Portrait: ptLazy}
	extrasE := offlineExitExtras(stEager, srcE, nil, today, pol)
	extrasL := offlineExitExtras(stLazy, srcL, nil, today, pol)
	if bE, bL := mustJSONBytes(t, "extras-eager", extrasE), mustJSONBytes(t, "extras-lazy", extrasL); !bytes.Equal(bE, bL) {
		t.Fatalf("offlineExitExtras byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}
	candsE, traceE := memsrc.CompileResidentWithOptions(stEager, extrasE, memsrc.ApplicabilityMaxResidentBytes, memsrc.CompileOptions{
		AsOfDay:         today,
		StandingProfile: memsrc.StandingProfileApplicability,
	})
	candsL, traceL := memsrc.CompileResidentWithOptions(stLazy, extrasL, memsrc.ApplicabilityMaxResidentBytes, memsrc.CompileOptions{
		AsOfDay:         today,
		StandingProfile: memsrc.StandingProfileApplicability,
	})
	if bE, bL := mustJSONBytes(t, "cands-eager", candsE), mustJSONBytes(t, "cands-lazy", candsL); !bytes.Equal(bE, bL) {
		t.Fatalf("per_turn CompileResidentWithOptions candidates byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}
	if bE, bL := mustJSONBytes(t, "trace-eager", traceE), mustJSONBytes(t, "trace-lazy", traceL); !bytes.Equal(bE, bL) {
		t.Fatalf("per_turn CompileResidentWithOptions trace byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}
	pageParams := memsrc.Params{
		Limit:           50,
		ResidentBytes:   memsrc.ApplicabilityMaxResidentBytes,
		AsOfDay:         today,
		StandingProfile: memsrc.StandingProfileApplicability,
	}
	pageE, countsE, err := memsrc.PageWith(stEager, nil, extrasE, pageParams)
	if err != nil {
		t.Fatalf("memsrc.PageWith eager: %v", err)
	}
	pageL, countsL, err := memsrc.PageWith(stLazy, nil, extrasL, pageParams)
	if err != nil {
		t.Fatalf("memsrc.PageWith lazy: %v", err)
	}
	if bE, bL := mustJSONBytes(t, "page-eager", pageE), mustJSONBytes(t, "page-lazy", pageL); !bytes.Equal(bE, bL) {
		t.Fatalf("memsrc.PageWith result byte mismatch:\neager=%s\nlazy =%s", string(bE), string(bL))
	}
	if countsE != countsL {
		t.Fatalf("memsrc.PageWith counts mismatch: lazy=%+v eager=%+v", countsL, countsE)
	}

	// 7. Zero permanent heap hydration: resident entries remain dehydrated (len == 1) after all read passes.
	for _, id := range multiIDs {
		el := stLazy.Entries[id]
		if !stLazy.IsEvidenceLazy(el) || len(stLazy.EntryResidentEvidence(el)) != 1 {
			t.Fatalf("entry %s was permanently hydrated on heap during read passes (lazy=%v residentLen=%d)",
				id, stLazy.IsEvidenceLazy(el), len(stLazy.EntryResidentEvidence(el)))
		}
	}

	// 8. Concurrent -race & transient-cache refcount stress test.
	wantOV := mustJSONBytes(t, "want-ov", func() *overview.State {
		c := cloneOverviewState(t, baseOV)
		overview.RefreshWithOptions(stEager, c, now, overview.RefreshOptions{})
		return c
	}())
	var wg sync.WaitGroup
	errCh := make(chan string, 16)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := 0; iter < 3; iter++ {
				ovCur := cloneOverviewState(t, baseOV)
				overview.RefreshWithOptions(stLazy, ovCur, now, overview.RefreshOptions{})
				if got, _ := json.Marshal(ovCur); !bytes.Equal(got, wantOV) {
					errCh <- "concurrent overview.RefreshWithOptions mismatch"
					return
				}
				rel := stLazy.AcquireEvidenceTransient()
				stLazy.PrefetchEvidenceTransient(multiIDs)
				total := 0
				stLazy.ForEachEntryEvidence(nil, func(_ *entry.Entry, evs []entry.Evidence) {
					total += len(evs)
				})
				rel()
				if total == 0 {
					errCh <- "concurrent ForEachEntryEvidence saw 0 rows"
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}
}

// TestLazyEvidenceV3ToV5HotUpgradeInProcessEquivalence reproduces the v3 -> v5 live upgrade path
// in a single serve process without restarting or reopening: after MigrateToSplit commits v5 and
// dehydrates hot entries, EntryEvidence, PrefetchEvidenceTransient, overview.RefreshWithOptions,
// and MutateEntry+Save must all remain 100% lossless and byte-equivalent to eager mode.
func TestLazyEvidenceV3ToV5HotUpgradeInProcessEquivalence(t *testing.T) {
	dir, baseOV, _, multiIDs := buildSyntheticV5LazyEquivalenceDir(t)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	// Convert the synthetic fixture into a v3 split layout on disk.
	reRep, err := store.RehydrateSplitWithOptions(dir, store.SplitRehydrateOptions{
		TargetVersion: store.SplitV3ReaderVersion,
	})
	if err != nil {
		t.Fatalf("RehydrateSplitWithOptions(v3): %v", err)
	}
	if !reRep.Rehydrated || reRep.MinReaderVersion != store.SplitV3ReaderVersion {
		t.Fatalf("expected v3 split fixture, got %+v", reRep)
	}

	// Capture eager baseline (LazyEvidence=false) before hot upgrade.
	eagerStore, err := store.OpenWithOptions(dir, store.OpenOptions{LazyEvidence: false})
	if err != nil {
		t.Fatalf("OpenWithOptions eager v3: %v", err)
	}
	eagerOVByMode := map[string][]byte{}
	eagerChByMode := map[string]bool{}
	eagerEvByID := map[string][]byte{}
	for _, id := range multiIDs {
		eagerEvByID[id] = mustJSONBytes(t, "eager-ev-"+id, eagerStore.S.EntryEvidence(eagerStore.S.Entries[id]))
	}
	for _, appMode := range []string{overview.ApplicabilityMergeOff, overview.ApplicabilityMergeOn} {
		ovE := cloneOverviewState(t, baseOV)
		eagerChByMode[appMode] = overview.RefreshWithOptions(eagerStore.S, ovE, now, overview.RefreshOptions{ApplicabilityMerge: appMode})
		eagerOVByMode[appMode] = mustJSONBytes(t, "eager-ov-"+appMode, ovE)
	}
	if err := eagerStore.Close(); err != nil {
		t.Fatalf("close eager store: %v", err)
	}

	// Open the v3 split store with full serve lazy options and hot-upgrade to v5 in-process.
	serveStore, err := store.OpenWithOptions(dir, store.OpenOptions{
		LazyEvidence:      true,
		LazyLedgers:       true,
		LazyMemberSummary: true,
		SlimServeEntries:  true,
	})
	if err != nil {
		t.Fatalf("OpenWithOptions lazy v3: %v", err)
	}
	defer serveStore.Close()
	if got := serveStore.SplitReaderVersionOnDisk(); got != store.SplitV3ReaderVersion {
		t.Fatalf("initial split version = %d, want %d", got, store.SplitV3ReaderVersion)
	}

	serveStore.Lock()
	migRep, err := serveStore.MigrateToSplit(store.SplitMigrateOptions{})
	serveStore.Unlock()
	if err != nil {
		t.Fatalf("MigrateToSplit(v3->v5): %v", err)
	}
	if !migRep.Migrated || serveStore.SplitReaderVersionOnDisk() != store.SplitReaderVersion {
		t.Fatalf("unexpected v3->v5 upgrade result: rep=%+v ver=%d", migRep, serveStore.SplitReaderVersionOnDisk())
	}

	// Do NOT restart or reopen: assert immediate post-upgrade lossless lazy reads in the same process.
	stLazy := serveStore.S
	if !stLazy.HasLazyEvidence() {
		t.Fatal("expected HasLazyEvidence() == true immediately after v3->v5 hot upgrade")
	}
	for _, id := range multiIDs {
		el := stLazy.Entries[id]
		if el == nil {
			t.Fatalf("missing entry %s after hot upgrade", id)
		}
		if !stLazy.IsEvidenceLazy(el) || len(stLazy.EntryResidentEvidence(el)) != 1 {
			t.Fatalf("entry %s not dehydrated after hot upgrade (lazy=%v resident=%d)", id, stLazy.IsEvidenceLazy(el), len(stLazy.EntryResidentEvidence(el)))
		}
		gotBytes := mustJSONBytes(t, "upgrade-ev-"+id, stLazy.EntryEvidence(el))
		if !bytes.Equal(gotBytes, eagerEvByID[id]) {
			t.Fatalf("EntryEvidence(%s) diverged after v3->v5 hot upgrade:\neager=%s\nlazy =%s", id, string(eagerEvByID[id]), string(gotBytes))
		}
	}

	// Assert PrefetchEvidenceTransient returns complete multi-row evidence immediately after upgrade.
	rel := stLazy.AcquireEvidenceTransient()
	stLazy.PrefetchEvidenceTransient(multiIDs)
	for _, id := range multiIDs {
		gotBytes := mustJSONBytes(t, "upgrade-prefetch-"+id, stLazy.EntryEvidence(stLazy.Entries[id]))
		if !bytes.Equal(gotBytes, eagerEvByID[id]) {
			rel()
			t.Fatalf("PrefetchEvidenceTransient(%s) diverged after hot upgrade", id)
		}
	}
	rel()

	// Immediately run overview.RefreshWithOptions on the same upgraded process: must be byte-identical to eager mode.
	for _, appMode := range []string{overview.ApplicabilityMergeOff, overview.ApplicabilityMergeOn} {
		ovL := cloneOverviewState(t, baseOV)
		chL := overview.RefreshWithOptions(stLazy, ovL, now, overview.RefreshOptions{ApplicabilityMerge: appMode})
		if chL != eagerChByMode[appMode] {
			t.Fatalf("post-upgrade overview.RefreshWithOptions(%s) changed mismatch: lazy=%v eager=%v", appMode, chL, eagerChByMode[appMode])
		}
		gotOV := mustJSONBytes(t, "upgrade-ov-"+appMode, ovL)
		if !bytes.Equal(gotOV, eagerOVByMode[appMode]) {
			t.Fatalf("post-upgrade overview.RefreshWithOptions(%s) byte mismatch:\neager=%s\nlazy =%s",
				appMode, string(eagerOVByMode[appMode]), string(gotOV))
		}
		for _, pid := range []string{"ov:contract01", "ov:principle1", "ov:workflow01", "ov:profile001"} {
			if p := ovL.Patterns[pid]; p == nil || !p.Used() {
				t.Fatalf("post-upgrade overview(%s) pattern %s unexpectedly demoted: %+v", appMode, pid, p)
			}
		}
	}

	// Immediately call MutateEntry + Save on an externalized entry: must hydrate cleanly and never trip save block.
	serveStore.Lock()
	mut := serveStore.MutateEntry("ent-hard-rule-1")
	if mut == nil || len(mut.Evidence) != 4 {
		serveStore.Unlock()
		t.Fatalf("post-upgrade MutateEntry(ent-hard-rule-1) got %d evidence rows, want 4", len(mut.Evidence))
	}
	mut.Text = "Always run isolated unit verification before proposing a release merge (updated)"
	err1 := serveStore.Save()
	err2 := serveStore.Save()
	serveStore.Unlock()
	if err1 != nil || err2 != nil {
		t.Fatalf("post-upgrade MutateEntry+Save failed (possible hydrateErr latch): err1=%v err2=%v", err1, err2)
	}
}
