package ledger

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Synthetic, generic fixtures only.

func TestMapSchemaClosedScenarioEnum(t *testing.T) {
	var doc map[string]any
	if err := json.Unmarshal(mapSchema, &doc); err != nil {
		t.Fatalf("map schema is not valid JSON: %v", err)
	}
	for _, section := range []string{"mappings", "merges", "compacts"} {
		items := doc["properties"].(map[string]any)[section].(map[string]any)["items"].(map[string]any)
		props := items["properties"].(map[string]any)
		if _, ok := props["situation"]; !ok {
			t.Fatalf("%s schema lacks optional situation", section)
		}
		tags := props["scenario_tags"].(map[string]any)
		if tags["maxItems"].(float64) != entry.MaxScenarioTags {
			t.Fatalf("%s scenario_tags maxItems = %v, want %d", section, tags["maxItems"], entry.MaxScenarioTags)
		}
		itemsSchema := tags["items"].(map[string]any)
		rawEnum := itemsSchema["enum"].([]any)
		got := make([]string, 0, len(rawEnum))
		for _, v := range rawEnum {
			got = append(got, v.(string))
		}
		if !reflect.DeepEqual(got, entry.Scenarios) {
			t.Fatalf("%s scenario enum = %v, want %v", section, got, entry.Scenarios)
		}
	}
}

func TestMapNewRuleMetaAndEffort(t *testing.T) {
	tests := []struct {
		name       string
		effort     string
		wantEffort string
	}{
		{name: "default low", wantEffort: "low"},
		{name: "explicit minimal", effort: "minimal", wantEffort: "minimal"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := makeSyntheticEntry("e-meta-new",
				"Record the verification result before closing a synthetic task", entry.SelfReport)
			st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
			var efforts []string
			m := &rawMapModel{fn: func(_ context.Context, _ int, r model.Request, in mapInput) (string, error) {
				efforts = append(efforts, r.Effort)
				if len(in.Candidates) != 1 {
					t.Fatalf("candidates = %d, want 1", len(in.Candidates))
				}
				out := mapOutput{
					Mappings: []mapAssignment{{
						EntryID:       in.Candidates[0].ID,
						Action:        "new",
						Kind:          "rule",
						Polarity:      "check",
						Text:          in.Candidates[0].Text,
						CompactText:   "Verify the output against the checklist and record the result",
						Situation:     "when closing a verification task",
						ScenarioTags:  []string{"verify_gate", "汇报", "not_a_code"},
						CounterAction: "skip the final checklist",
					}},
					Merges:   []mapMerge{},
					Compacts: []mapCompact{},
				}
				b, _ := json.Marshal(out)
				return string(b), nil
			}}
			s := NewState()
			res, err := Map(context.Background(), st, s, MapOptions{
				Model:   m,
				Lang:    "en",
				AsOfDay: "2026-12-14",
				Effort:  tc.effort,
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if len(efforts) != 1 || efforts[0] != tc.wantEffort {
				t.Fatalf("request efforts = %v, want [%s]", efforts, tc.wantEffort)
			}
			r := s.Resolve(res.LinkedRefs[e.ID])
			if r == nil {
				t.Fatalf("created rule not found; linked=%v", res.LinkedRefs)
			}
			if r.Situation != "when closing a verification task" {
				t.Fatalf("Situation = %q", r.Situation)
			}
			if want := []string{entry.ScenarioVerifyGate, entry.ScenarioReport}; !reflect.DeepEqual(r.ScenarioTags, want) {
				t.Fatalf("ScenarioTags = %v, want %v", r.ScenarioTags, want)
			}
		})
	}
}

func TestMapUserEditedRuleMetaLock(t *testing.T) {
	for _, existingTags := range [][]string{nil, {entry.ScenarioDispatch}} {
		name := "empty tags supplemented"
		if len(existingTags) > 0 {
			name = "existing tags preserved"
		}
		t.Run(name, func(t *testing.T) {
			st := &store.State{Entries: map[string]*entry.Entry{}}
			s := NewState()
			ar := Record(s, ObservationEvent{
				EntryID:       "e-locked-meta-source",
				Text:          "Preserve the exact user boundary",
				Day:           "2026-12-01",
				Origin:        OriginUserAuthored,
				UserConfirmed: true,
			}, "2026-12-01")
			r := s.Resolve(ar.RuleID)
			s.EditRuleText(r.ID, "Locked user wording", "2026-12-01")
			r.Exception = ""
			r.Situation = "locked situation"
			r.ScenarioTags = append([]string(nil), existingTags...)

			e := makeSyntheticEntry("e-locked-meta-candidate",
				"Provide a new observation that attaches to the locked rule", entry.SelfReport)
			e.Exception = "candidate exception must not leak into the locked rule"
			e.Situation = "candidate situation must not replace the locked one"
			st.Entries[e.ID] = e

			var sawExisting bool
			m := &rawMapModel{fn: func(_ context.Context, _ int, _ model.Request, in mapInput) (string, error) {
				for _, old := range in.Existing {
					if old.ID != r.ID {
						continue
					}
					sawExisting = true
					if old.Situation != "locked situation" {
						t.Errorf("existing situation sent to model = %q", old.Situation)
					}
					if !reflect.DeepEqual(old.ScenarioTags, existingTags) {
						t.Errorf("existing tags sent to model = %v, want %v", old.ScenarioTags, existingTags)
					}
				}
				out := mapOutput{
					Mappings: []mapAssignment{{
						EntryID:      e.ID,
						Action:       "attach",
						RuleID:       r.ID,
						Rel:          "reinforce",
						Situation:    "model situation must not win",
						ScenarioTags: []string{entry.ScenarioReport},
					}},
					Merges: []mapMerge{},
					Compacts: []mapCompact{{
						RuleID:       r.ID,
						CompactText:  "model compact wording must not win",
						Situation:    "another model situation",
						ScenarioTags: []string{entry.ScenarioSchedule},
					}},
				}
				b, _ := json.Marshal(out)
				return string(b), nil
			}}

			if _, err := Map(context.Background(), st, s, MapOptions{
				Model: m, Lang: "en", AsOfDay: "2026-12-14", Force: true,
			}); err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if !sawExisting {
				t.Fatal("locked rule was not included in existing input")
			}
			if r.Text != "Locked user wording" || r.CompactText != "Locked user wording" {
				t.Fatalf("user wording changed: text=%q compact=%q", r.Text, r.CompactText)
			}
			if r.Situation != "locked situation" {
				t.Fatalf("user situation changed to %q", r.Situation)
			}
			if r.Exception != "" {
				t.Fatalf("empty user exception was filled from candidate: %q", r.Exception)
			}
			wantTags := existingTags
			if len(existingTags) == 0 {
				wantTags = []string{entry.ScenarioReport}
			}
			if !reflect.DeepEqual(r.ScenarioTags, wantTags) {
				t.Fatalf("ScenarioTags = %v, want %v", r.ScenarioTags, wantTags)
			}
		})
	}
}

func TestMapDeterministicFallbackInheritsCandidateSituation(t *testing.T) {
	e := makeSyntheticEntry("e-meta-offline", "Check the synthetic release checklist before reporting completion", entry.SelfReport)
	e.Situation = "when a synthetic release is ready for verification"
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	s := NewState()
	res, err := Map(context.Background(), st, s, MapOptions{Lang: "en", AsOfDay: "2026-12-14"})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	r := s.Resolve(res.LinkedRefs[e.ID])
	if r == nil {
		t.Fatalf("fallback rule missing: %+v", res)
	}
	if r.Situation != e.Situation {
		t.Fatalf("Situation = %q, want inherited %q", r.Situation, e.Situation)
	}
}

func TestMapUserEditedExceptionProtectedAcrossBatchesAndMerge(t *testing.T) {
	for _, variant := range []string{"drop_exception", "merge_exception"} {
		t.Run(variant, func(t *testing.T) {
			st := &store.State{Entries: map[string]*entry.Entry{}}
			for _, id := range []string{"e-batch-a", "e-batch-b"} {
				e := makeSyntheticEntry(id, "Synthetic candidate for protected merge testing", entry.SelfReport)
				e.Exception = "candidate exception must not reach a user-edited rule"
				st.Entries[id] = e
			}
			s := NewState()
			keep := &LedgerRule{
				ID: "lr-keep-locked", Kind: KindRule, Scope: "global", Status: StatusActive,
				Text: "Locked user text", CompactText: "Locked user compact",
				Situation: "locked situation", Exception: "", UserEdited: true,
				Origin: OriginUserAuthored, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-10",
			}
			drop := &LedgerRule{
				ID: "lr-drop-merge", Kind: KindRule, Scope: "global", Status: StatusProposed,
				Text: "Synthetic duplicate rule", Origin: OriginExtracted,
				FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-10",
			}
			if variant == "drop_exception" {
				drop.Exception = "drop exception must not be copied"
			}
			s.Rules[keep.ID] = keep
			s.Rules[drop.ID] = drop

			var seenExceptions []string
			m := &rawMapModel{fn: func(_ context.Context, call int, _ model.Request, in mapInput) (string, error) {
				for _, old := range in.Existing {
					if old.ID == keep.ID {
						seenExceptions = append(seenExceptions, old.Exception)
					}
				}
				out := mapOutput{Merges: []mapMerge{}, Compacts: []mapCompact{}}
				for _, c := range in.Candidates {
					out.Mappings = append(out.Mappings, mapAssignment{EntryID: c.ID, Action: "skip"})
				}
				if call == 1 {
					mg := mapMerge{KeepID: keep.ID, DropIDs: []string{drop.ID}, Reason: "synthetic duplicate"}
					if variant == "merge_exception" {
						mg.Exception = "merge exception must not be written"
					}
					out.Merges = append(out.Merges, mg)
				}
				b, _ := json.Marshal(out)
				return string(b), nil
			}}

			if _, err := Map(context.Background(), st, s, MapOptions{
				Model: m, Lang: "en", AsOfDay: "2026-12-14", BatchSize: 1, Force: true,
			}); err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if len(seenExceptions) != 2 || seenExceptions[0] != "" || seenExceptions[1] != "" {
				t.Fatalf("protected exception leaked between batches: %v", seenExceptions)
			}
			if keep.Text != "Locked user text" || keep.CompactText != "Locked user compact" ||
				keep.Situation != "locked situation" || keep.Exception != "" {
				t.Fatalf("user-edited keep changed: %+v", keep)
			}
			if drop.Status != StatusRetired {
				t.Fatalf("test merge did not run: drop status = %q", drop.Status)
			}
		})
	}
}

func TestEnrichSharpenProposalsAddsStructuredDraftOnlyForRepeatedViolations(t *testing.T) {
	r := &LedgerRule{ViolationCount: 2, Situation: "when a verification gate is closed"}
	props := []RuleProposal{
		{Kind: PropRuleSharpen, Detail: "base sharpen detail"},
		{Kind: PropRulePromoteHard, Detail: "leave this proposal alone"},
	}
	enrichSharpenProposals(props, r, "", "skip the evidence check")
	if !strings.Contains(props[0].Detail, "触发情境：when a verification gate is closed") {
		t.Fatalf("sharpen detail lacks situation: %q", props[0].Detail)
	}
	if !strings.Contains(props[0].Detail, "反例动作草稿：skip the evidence check") {
		t.Fatalf("sharpen detail lacks counter action: %q", props[0].Detail)
	}
	if props[1].Detail != "leave this proposal alone" {
		t.Fatalf("unrelated proposal changed: %q", props[1].Detail)
	}

	low := []RuleProposal{{Kind: PropRuleSharpen, Detail: "unchanged"}}
	enrichSharpenProposals(low, &LedgerRule{ViolationCount: 1}, "situation", "action")
	if low[0].Detail != "unchanged" {
		t.Fatalf("low-frequency proposal changed: %q", low[0].Detail)
	}
}
