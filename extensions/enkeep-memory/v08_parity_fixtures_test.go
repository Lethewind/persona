package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

type parityFixtureFile struct {
	Schema       string               `json:"schema"`
	Description  string               `json:"description"`
	FixtureCount int                  `json:"fixture_count"`
	Fixtures     []parityFixtureEntry `json:"fixtures"`
}

type parityFixtureEntry struct {
	ID          string              `json:"id"`
	Category    string              `json:"category"`
	Description string              `json:"description"`
	Pool        []hubRawWireEntry   `json:"pool"`
	Turns       []parityFixtureTurn `json:"turns"`
}

type parityFixtureRecallCall struct {
	Tag      string `json:"tag"`
	Project  string `json:"project,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

type parityFixtureRecallExpect struct {
	IDs                  []string `json:"ids"`
	EffectiveProjectSlug *string  `json:"effective_project_slug,omitempty"`
	UsedBytesMax         int      `json:"used_bytes_max,omitempty"`
	ExactText            *string  `json:"exact_text,omitempty"`
}

type parityFixtureExpect struct {
	TurnGen              *uint64                     `json:"turn_gen,omitempty"`
	StandingIDs          []string                    `json:"standing_ids,omitempty"`
	EntityIDs            []string                    `json:"entity_ids,omitempty"`
	EntitySection        *string                     `json:"entity_section,omitempty"`
	LeaderProjectIDs     []string                    `json:"leader_project_ids,omitempty"`
	LeaderProjectSection *string                     `json:"leader_project_section,omitempty"`
	RecallResults        []parityFixtureRecallExpect `json:"recall_results,omitempty"`
	ZeroCrossChannelDups bool                        `json:"zero_cross_channel_dups,omitempty"`
}

type parityFixtureTurn struct {
	Session            string                    `json:"session"`
	EntryPoint         string                    `json:"entry_point"`
	Query              string                    `json:"query,omitempty"`
	Lang               string                    `json:"lang,omitempty"`
	Ack                bool                      `json:"ack,omitempty"`
	RecoveryOnly       bool                      `json:"recovery_only,omitempty"`
	BoundProjectSlug   string                    `json:"bound_project_slug,omitempty"`
	BoundProjectName   string                    `json:"bound_project_name,omitempty"`
	IncludeEntity      *bool                     `json:"include_entity,omitempty"`
	RulebookRules      []memsrc.RulebookRule     `json:"rulebook_rules,omitempty"`
	ExtraStandingIDs   []string                  `json:"extra_standing_ids,omitempty"`
	ExtraStandingTexts []string                  `json:"extra_standing_texts,omitempty"`
	SkipContext        bool                      `json:"skip_context,omitempty"`
	RecallCalls        []parityFixtureRecallCall `json:"recall_calls,omitempty"`
	Expect             parityFixtureExpect       `json:"expect"`
}

func TestV08SharedHubParityFixtures(t *testing.T) {
	path := filepath.Join("testdata", "recall-parity-fixtures.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc parityFixtureFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	if doc.Schema != "v08-hub-parity-fixtures-v1" {
		t.Fatalf("unexpected fixture schema %q, want v08-hub-parity-fixtures-v1", doc.Schema)
	}
	if len(doc.Fixtures) != 36 {
		t.Fatalf("fixture count = %d, want 36 (12 cross_channel_dedup + 10 hc3_turn_dedup_ledger + 14 hc4_project_matching)", len(doc.Fixtures))
	}
	if doc.FixtureCount != len(doc.Fixtures) {
		t.Fatalf("fixture_count=%d != len(fixtures)=%d", doc.FixtureCount, len(doc.Fixtures))
	}

	requiredCategories := map[string]int{
		"cross_channel_dedup":   0,
		"hc3_turn_dedup_ledger": 0,
		"hc4_project_matching":  0,
	}
	seenFixIDs := map[string]bool{}
	for _, fx := range doc.Fixtures {
		if fx.ID == "" {
			t.Fatal("fixture has empty id")
		}
		if seenFixIDs[fx.ID] {
			t.Fatalf("duplicate fixture id %q", fx.ID)
		}
		seenFixIDs[fx.ID] = true
		if _, ok := requiredCategories[fx.Category]; !ok {
			t.Fatalf("unexpected fixture category %q in %s", fx.Category, fx.ID)
		}
		requiredCategories[fx.Category]++
	}
	for cat, cnt := range requiredCategories {
		if cnt == 0 {
			t.Fatalf("missing required fixture category %q", cat)
		}
	}

	for _, fx := range doc.Fixtures {
		fx := fx
		t.Run(fx.ID, func(t *testing.T) {
			pool := make([]memsrc.Entry, 0, len(fx.Pool))
			for _, rawEntry := range fx.Pool {
				pool = append(pool, hubParseWireEntry(rawEntry))
			}

			ledger := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)

			for ti, turn := range fx.Turns {
				var ctxRes hubTurnContextResult
				if !turn.SkipContext {
					ctxRes = hubAssembleTurnContext(hubTurnContextRequest{
						Session:              turn.Session,
						EntryPoint:           turn.EntryPoint,
						Query:                turn.Query,
						Lang:                 turn.Lang,
						Ack:                  turn.Ack,
						RecoveryOnly:         turn.RecoveryOnly,
						BoundProjectSlug:     turn.BoundProjectSlug,
						BoundProjectName:     turn.BoundProjectName,
						IncludeEntitySection: turn.IncludeEntity,
						RulebookRules:        turn.RulebookRules,
						ExtraStandingIDs:     turn.ExtraStandingIDs,
						ExtraStandingTexts:   turn.ExtraStandingTexts,
						Pool:                 pool,
						Visible:              hubVisible,
					}, ledger)
				}

				if turn.Expect.TurnGen != nil && ctxRes.TurnGen != *turn.Expect.TurnGen {
					t.Errorf("turn %d: turn_gen=%d want %d", ti, ctxRes.TurnGen, *turn.Expect.TurnGen)
				}

				standIDs := entryIDList(ctxRes.StandingEntries)
				entIDs := entryIDList(ctxRes.EntityEntries)
				lprojIDs := entryIDList(ctxRes.LeaderProjEntries)

				if turn.Expect.StandingIDs != nil && !slices.Equal(standIDs, turn.Expect.StandingIDs) {
					t.Errorf("turn %d: standing_ids=%v want %v", ti, standIDs, turn.Expect.StandingIDs)
				}
				if turn.Expect.EntityIDs != nil && !slices.Equal(entIDs, turn.Expect.EntityIDs) {
					t.Errorf("turn %d: entity_ids=%v want %v", ti, entIDs, turn.Expect.EntityIDs)
				}
				if turn.Expect.EntitySection != nil && ctxRes.EntitySection != *turn.Expect.EntitySection {
					t.Errorf("turn %d: entity_section mismatch:\ngot:  %q\nwant: %q", ti, ctxRes.EntitySection, *turn.Expect.EntitySection)
				}
				if turn.Expect.LeaderProjectIDs != nil && !slices.Equal(lprojIDs, turn.Expect.LeaderProjectIDs) {
					t.Errorf("turn %d: leader_project_ids=%v want %v", ti, lprojIDs, turn.Expect.LeaderProjectIDs)
				}
				if turn.Expect.LeaderProjectSection != nil && ctxRes.LeaderProjSection != *turn.Expect.LeaderProjectSection {
					t.Errorf("turn %d: leader_project_section mismatch:\ngot:  %q\nwant: %q", ti, ctxRes.LeaderProjSection, *turn.Expect.LeaderProjectSection)
				}

				if len(turn.Expect.RecallResults) > 0 && len(turn.Expect.RecallResults) != len(turn.RecallCalls) {
					t.Fatalf("turn %d: recall_results count %d != recall_calls count %d",
						ti, len(turn.Expect.RecallResults), len(turn.RecallCalls))
				}

				var allRecallIDs []string
				for ci, rc := range turn.RecallCalls {
					maxB := rc.MaxBytes
					if maxB <= 0 {
						maxB = hubRecallMaxBytes
					}
					got := ledger.RecallWithLedger(hubRecallRequest{
						Session:          turn.Session,
						EntryPoint:       turn.EntryPoint,
						Tag:              rc.Tag,
						ExplicitProject:  rc.Project,
						BoundProjectSlug: turn.BoundProjectSlug,
						BoundProjectName: turn.BoundProjectName,
						Pool:             pool,
						Visible:          hubVisible,
						MaxBytes:         maxB,
					})
					if got.BudgetBytes != maxB {
						t.Errorf("turn %d call %d: budget=%d want unchanged %d", ti, ci, got.BudgetBytes, maxB)
					}
					if got.UsedBytes > maxB {
						t.Errorf("turn %d call %d: used_bytes=%d > budget %d", ti, ci, got.UsedBytes, maxB)
					}
					gotIDs := entryIDList(got.Hits)
					allRecallIDs = append(allRecallIDs, gotIDs...)
					if ci < len(turn.Expect.RecallResults) {
						exp := turn.Expect.RecallResults[ci]
						if !slices.Equal(gotIDs, exp.IDs) {
							t.Errorf("turn %d call %d: recall ids=%v want %v", ti, ci, gotIDs, exp.IDs)
						}
						if exp.EffectiveProjectSlug != nil && got.EffectiveProjectSlug != *exp.EffectiveProjectSlug {
							t.Errorf("turn %d call %d: effective_project_slug=%q want %q",
								ti, ci, got.EffectiveProjectSlug, *exp.EffectiveProjectSlug)
						}
						if exp.UsedBytesMax > 0 && got.UsedBytes > exp.UsedBytesMax {
							t.Errorf("turn %d call %d: used_bytes=%d > max %d", ti, ci, got.UsedBytes, exp.UsedBytesMax)
						}
						if exp.ExactText != nil && got.Text != *exp.ExactText {
							t.Errorf("turn %d call %d: recall exact_text mismatch:\ngot:  %q\nwant: %q", ti, ci, got.Text, *exp.ExactText)
						}
					}
				}

				if turn.Expect.ZeroCrossChannelDups {
					seen := map[string]string{}
					checkUnique := func(ch string, ids []string) {
						for _, id := range ids {
							if prev, dup := seen[id]; dup {
								t.Errorf("turn %d: cross-channel/within-turn duplicate ID %q in %s (already in %s)", ti, id, ch, prev)
							}
							seen[id] = ch
						}
					}
					checkUnique("standing", standIDs)
					checkUnique("entity", entIDs)
					checkUnique("leader_project", lprojIDs)
					checkUnique("recall", allRecallIDs)
				}
			}
		})
	}
}
