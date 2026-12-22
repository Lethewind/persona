package entry

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestClockOfWithFlagsMatchesClockOf(t *testing.T) {
	evMulti := []Evidence{
		{
			Source:    SrcChat,
			Ref:       "chats/conv-clock-1",
			Day:       "2026-11-10",
			N:         1,
			Who:       WhoSelf,
			Role:      "user",
			Authority: AuthDirectSelfStatement,
			Quote:     "Always verify storage invariants before switching modes.",
		},
		{
			Source:       SrcAgent,
			Ref:          "agents/session-clock-2",
			Day:          "2026-12-01",
			N:            2,
			Who:          "other",
			Role:         "assistant",
			SessionClass: SessionCodingAgent,
		},
	}

	cases := []struct {
		name string
		e    *Entry
		want ClockKind
	}{
		{
			name: "guardrail_exempt_unset_clock",
			e: &Entry{
				ID:              "ent-clock-guardrail-1",
				Facet:           Workflow,
				Grain:           Action,
				Type:            "rule",
				Status:          Stable,
				GuardrailExempt: true,
				Evidence:        evMulti,
			},
			want: ClockGuardrail,
		},
		{
			name: "ledger_ref_unset_clock",
			e: &Entry{
				ID:        "ent-clock-ledger-1",
				Facet:     Judgement,
				Grain:     Action,
				Type:      "principle",
				Status:    Stable,
				LedgerRef: "lr-verify-01",
				Evidence:  evMulti,
			},
			want: ClockGuardrail,
		},
		{
			name: "invalid_legacy_clock_falls_back",
			e: &Entry{
				ID:        "ent-clock-invalid-1",
				Facet:     Persona,
				Grain:     Action,
				Type:      "fact",
				Status:    Stable,
				Clock:     ClockKind("legacy-invalid"),
				LedgerRef: "lr-verify-02",
				Evidence:  evMulti,
			},
			want: ClockGuardrail,
		},
		{
			name: "invalid_legacy_clock_persona_self_fact",
			e: &Entry{
				ID:       "ent-clock-invalid-2",
				Facet:    Persona,
				Grain:    Action,
				Type:     "identity",
				Status:   Stable,
				Clock:    ClockKind("unknown-old"),
				Evidence: evMulti,
			},
			want: ClockDeclaration,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hasSelfFact := false
			hasDirectAuth := false
			for _, ev := range tc.e.Evidence {
				if SelfFactEvidenceMatch(ev) {
					hasSelfFact = true
				}
				if IsDirectSelfAuthorityEvidence(ev) {
					hasDirectAuth = true
				}
			}
			// Simulate dehydrated serve-mode entry holding only trailing representative row.
			dehydrated := tc.e.Clone()
			dehydrated.Evidence = dehydrated.Evidence[len(dehydrated.Evidence)-1:]

			gotOrig := ClockOf(tc.e)
			gotFlags := ClockOfWithFlags(dehydrated, hasSelfFact, hasDirectAuth)
			if gotOrig != tc.want {
				t.Fatalf("ClockOf = %q, want %q", gotOrig, tc.want)
			}
			if gotFlags != gotOrig {
				t.Fatalf("ClockOfWithFlags(dehydrated) = %q, want %q", gotFlags, gotOrig)
			}
		})
	}
}

func TestLegacyClaimsWithEvidenceMatchesLegacyClaims(t *testing.T) {
	histEvs := []Evidence{
		{
			Source:    SrcChat,
			Ref:       "chats/hist-1",
			Day:       "2025-04-10",
			N:         1,
			Who:       WhoSelf,
			Role:      "user",
			Authority: AuthDirectSelfStatement,
			Era:       EraHistory,
			Workspace: "Orchard",
		},
		{
			Source:    SrcAssistant,
			Ref:       "docs/hist-2",
			Day:       "2025-05-12",
			N:         2,
			Who:       WhoSelf,
			Role:      "user",
			Authority: AuthDirectSelfStatement,
			Era:       EraHistory,
			Workspace: "Harbor",
		},
		{
			Source:    SrcAsk,
			Ref:       "mail/hist-3",
			Day:       "2025-06-15",
			N:         3,
			Who:       WhoSelf,
			Role:      "user",
			Authority: AuthDirectSelfStatement,
			Era:       EraHistory,
			Workspace: "Meadow",
		},
	}
	mixedEvs := []Evidence{
		histEvs[0],
		{
			Source:    SrcChat,
			Ref:       "chats/live-1",
			Day:       "2026-11-10",
			N:         4,
			Who:       WhoSelf,
			Role:      "user",
			Authority: AuthDirectSelfStatement,
			Workspace: "Orchard",
		},
		{
			Source:    SrcChat,
			Ref:       "chats/live-2",
			Day:       "2026-12-01",
			N:         5,
			Who:       WhoSelf,
			Role:      "user",
			Authority: AuthDirectSelfStatement,
			Workspace: "Harbor",
		},
	}

	cases := []struct {
		name   string
		evs    []Evidence
		count  int
		wantTr int
	}{
		{name: "pure_history_multi_row", evs: histEvs, count: 3, wantTr: 0},
		{name: "mixed_history_and_live_with_truncated", evs: mixedEvs, count: 4, wantTr: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eager := &Entry{
				ID:       "ent-" + tc.name,
				Facet:    Workflow,
				Grain:    Action,
				Type:     "rule",
				Status:   Stable,
				Origin:   Behavior,
				Count:    tc.count,
				Scopes:   []Scope{{Kind: ScopeGlobal}},
				Evidence: tc.evs,
			}
			dehydrated := eager.Clone()
			dehydrated.Evidence = dehydrated.Evidence[len(dehydrated.Evidence)-1:]

			cEager, err := LegacyClaims(eager, "")
			if err != nil {
				t.Fatalf("LegacyClaims(eager): %v", err)
			}
			cLazy, err := LegacyClaimsWithEvidence(dehydrated, tc.evs, "")
			if err != nil {
				t.Fatalf("LegacyClaimsWithEvidence(dehydrated): %v", err)
			}
			if cLazy.Seen != ClaimsSeenDigest(tc.evs) {
				t.Fatalf("Seen mismatch: got %q want %q", cLazy.Seen, ClaimsSeenDigest(tc.evs))
			}
			if len(cLazy.G) != 1 || cLazy.G[0].Tr != tc.wantTr {
				t.Fatalf("Tr mismatch: got %+v want Tr=%d", cLazy.G, tc.wantTr)
			}
			bEager, err := json.Marshal(cEager)
			if err != nil {
				t.Fatalf("marshal eager: %v", err)
			}
			bLazy, err := json.Marshal(cLazy)
			if err != nil {
				t.Fatalf("marshal lazy: %v", err)
			}
			if !bytes.Equal(bEager, bLazy) {
				t.Fatalf("LegacyClaims JSON mismatch:\neager=%s\nlazy =%s", string(bEager), string(bLazy))
			}
		})
	}
}
