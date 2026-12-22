package ledger

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestLedgerEnsureProvenanceCacheClearsPollutedAndIsIdempotent(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
		},
		Entries: map[string]*entry.Entry{
			"e-rule": {
				ID:     "e-rule",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Status: entry.Stable,
				Evidence: []entry.Evidence{
					{
						Source:    entry.SrcAgent,
						Ref:       "agents/host-a/ses-auto",
						Day:       "2026-12-02", // 2026-W49 (polluted)
						Who:       entry.WhoSelf,
						Role:      "user",
						Authority: entry.AuthDirectSelfStatement,
						Quote:     "Automated task prompt",
					},
					{
						Source:       entry.SrcAssistant,
						Ref:          "chats/c1",
						Day:          "2026-12-09", // 2026-W50 (genuine)
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Always keep schema migrations idempotent",
					},
				},
			},
		},
	}

	ls := NewState()
	ls.Rules["lr-1"] = &LedgerRule{
		ID:                 "lr-1",
		Kind:               KindRule,
		Scope:              "global",
		Status:             StatusActive,
		Text:               "Always keep schema migrations idempotent",
		EvidenceIDs:        []string{"e-rule"},
		HydratedWeeks:      []string{"2026-W49", "2026-W50"},
		HydratedSceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
		PromotionBasis: &PromotionBasis{
			ISOWeeks:   2,
			SceneTypes: []string{entry.SceneAgentWorkflow, entry.SceneAssistantChat},
			Method:     "2w2s_relaxed",
		},
	}

	rep1 := EnsureProvenanceCache(ls, st)
	if rep1.Skipped || rep1.RulesUpdated != 1 || rep1.PromotionBasesUpdated != 1 {
		t.Fatalf("first EnsureProvenanceCache = %+v", rep1)
	}
	if ls.Version != StateVersion {
		t.Fatalf("ledger.State.Version changed to %d, want %d", ls.Version, StateVersion)
	}
	if ls.ProvenanceCacheVersion != CurrentProvenanceCacheVersion {
		t.Fatalf("ProvenanceCacheVersion = %d, want %d", ls.ProvenanceCacheVersion, CurrentProvenanceCacheVersion)
	}
	r := ls.Rules["lr-1"]
	if !slices.Equal(r.HydratedWeeks, []string{"2026-W50"}) {
		t.Fatalf("HydratedWeeks = %v, want [2026-W50]", r.HydratedWeeks)
	}
	if !slices.Equal(r.HydratedSceneTypes, []string{entry.SceneAssistantChat}) {
		t.Fatalf("HydratedSceneTypes = %v, want [%s]", r.HydratedSceneTypes, entry.SceneAssistantChat)
	}
	if r.PromotionBasis == nil || r.PromotionBasis.ISOWeeks != 1 || !slices.Equal(r.PromotionBasis.SceneTypes, []string{entry.SceneAssistantChat}) {
		t.Fatalf("PromotionBasis not recomputed cleanly: %+v", r.PromotionBasis)
	}

	// Second call must be a strict zero-work no-op.
	rep2 := EnsureProvenanceCache(ls, st)
	if !rep2.Skipped || rep2.RulesUpdated != 0 {
		t.Fatalf("second EnsureProvenanceCache was not a no-op: %+v", rep2)
	}
}
