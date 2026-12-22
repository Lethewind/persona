package overview

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestOverviewSynthRefusedThenFormatSkipsFacetAndContinues verifies end-to-end through model.Hub +
// Route that when overview's single-candidate Medium call [Long] is refused on one facet,
// overview increments synth_refused, skips that facet, and continues to the remaining facet.
func TestOverviewSynthRefusedThenFormatSkipsFacetAndContinues(t *testing.T) {
	j1 := action("j1", entry.Judgement, "orchard", entry.SrcAssistant, "2026-11-09", "test soil drainage before planting pears")
	j2 := action("j2", entry.Judgement, "orchard", entry.SrcAsk, "2026-11-11", "check soil drainage before orchard rows")
	j3 := action("j3", entry.Judgement, "greenhouse", entry.SrcAgent, "2026-11-17", "verify drainage gravel in raised beds")
	j4 := action("j4", entry.Judgement, "greenhouse", entry.SrcAssistant, "2026-11-19", "measure bed drainage after heavy rain")
	jc1 := class("jc1", entry.Judgement, "check soil drainage first", j1, j2)
	jc2 := class("jc2", entry.Judgement, "verify raised-bed drainage", j3)
	jc3 := class("jc3", entry.Judgement, "measure rain drainage", j4)

	w1 := action("w1", entry.Workflow, "kiln", entry.SrcAssistant, "2026-11-09", "preheat brick kiln before stoneware glaze")
	w2 := action("w2", entry.Workflow, "kiln", entry.SrcAsk, "2026-11-11", "warm brick kiln slowly before firing")
	w3 := action("w3", entry.Workflow, "bakery", entry.SrcAgent, "2026-11-17", "preheat stone deck before sourdough loaves")
	w4 := action("w4", entry.Workflow, "bakery", entry.SrcAssistant, "2026-11-19", "check deck thermometer before baking rye")
	wc1 := class("wc1", entry.Workflow, "preheat kiln gradually", w1, w2)
	wc2 := class("wc2", entry.Workflow, "preheat hearth stone", w3)
	wc3 := class("wc3", entry.Workflow, "verify oven deck heat", w4)

	st := state(j1, j2, j3, j4, jc1, jc2, jc3, w1, w2, w3, w4, wc1, wc2, wc3)

	rt := &model.Route{
		Long:  "synth-unused-long",
		Short: "synth-unused-short",
		Stats: model.OpenStats(t.TempDir(), now),
		Now:   func() time.Time { return now },
	}
	var synthFacets []string
	var synthChains [][]string
	hub := model.Hub{
		Route: rt,
		TestCall: func(_ context.Context, params, out any) error {
			b, _ := json.Marshal(params)
			var p struct {
				Label    string `json:"label"`
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
				Models []string `json:"models"`
			}
			_ = json.Unmarshal(b, &p)
			userText := ""
			if len(p.Messages) > 0 {
				userText = p.Messages[0].Content
			}
			if p.Label == "overview_synth" {
				var in synthInput
				_ = json.Unmarshal([]byte(userText), &in)
				synthFacets = append(synthFacets, in.Facet)
				synthChains = append(synthChains, slices.Clone(p.Models))
				if in.Facet == string(entry.Judgement) {
					return &ext.Error{
						Code:    wire.ModelErrorCodeModelRefused,
						Message: "model.complete: declined",
					}
				}
			}
			reply := `{}`
			switch p.Label {
			case "overview_synth":
				reply = `{"patterns":[]}`
			case "overview_counter":
				reply = `{"verdicts":[]}`
			case "overview_merge":
				reply = `{"groups":[]}`
			case "overview_profile_core":
				reply = `{}`
			case "overview_reconcile":
				reply = `{}`
			}
			res := struct {
				wire.ModelCompleteResult
				Candidate string `json:"candidate,omitempty"`
			}{
				ModelCompleteResult: wire.ModelCompleteResult{
					Text:       reply,
					JSON:       json.RawMessage(reply),
					Model:      p.Models[0],
					StopReason: "end_turn",
				},
				Candidate: p.Models[0],
			}
			rb, _ := json.Marshal(res)
			return json.Unmarshal(rb, out)
		},
	}

	r := &Runner{
		M:     hub,
		Long:  "synth-long",
		Short: "synth-short",
		Lang:  "en",
		Now:   func() time.Time { return now },
	}
	s := newState()
	run, err := r.Weekly(context.Background(), st, s, "2026-W47", "")
	if err != nil {
		t.Fatalf("overview.Weekly aborted on refused+format judgement facet: %v", err)
	}
	if run.Counts["synth_refused"] != 1 {
		t.Fatalf("synth_refused = %d, want 1", run.Counts["synth_refused"])
	}
	if !slices.Contains(synthFacets, string(entry.Judgement)) || !slices.Contains(synthFacets, string(entry.Workflow)) {
		t.Fatalf("synthFacets = %v, want both judgement and workflow", synthFacets)
	}
	for i, ch := range synthChains {
		if !slices.Equal(ch, []string{"synth-long"}) {
			t.Fatalf("synth call[%d] chain = %v, want single candidate [synth-long]", i, ch)
		}
	}
}

// TestOverviewSyncContractsRefusedDoesNotFreezeContractsSig verifies that both legacy SyncContracts
// and syncContractsScoped do not advance ContractsSig when any batch is skipped due to refusal
// (whether mixed refused+format or pure refusal), so the next unchanged run retries that batch.
func TestOverviewSyncContractsRefusedDoesNotFreezeContractsSig(t *testing.T) {
	makeRule := func(id, text, quote string) *entry.Entry {
		return &entry.Entry{
			ID:       id,
			Facet:    entry.Interaction,
			Grain:    entry.Action,
			Type:     "correction",
			Text:     text,
			Status:   entry.Stable,
			Origin:   entry.SelfReport,
			Tagged:   true,
			First:    "2026-11-18",
			Last:     "2026-11-20",
			Updated:  "2026-11-20T00:00:00Z",
			Count:    3,
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chat/" + id, Day: "2026-11-19", Who: entry.WhoSelf, Role: "user", Quote: quote}},
		}
	}

	cases := []struct {
		name        string
		mode        string
		pureRefusal bool
	}{
		{name: "legacy_passthrough_refusal", mode: ApplicabilityMergeOff, pureRefusal: false},
		{name: "legacy_wire_refusal", mode: ApplicabilityMergeOff, pureRefusal: true},
		{name: "scoped_passthrough_refusal", mode: ApplicabilityMergeOn, pureRefusal: false},
		{name: "scoped_wire_refusal", mode: ApplicabilityMergeOn, pureRefusal: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := state(
				makeRule("rc-1", "Check soil moisture before opening orchard drip valves", "check soil moisture first"),
				makeRule("rc-2", "Label every sourdough starter jar with flour ratio and date", "always date starter jars"),
				makeRule("rc-3", "Vent brick pottery kilns overnight before lifting shelves", "cool kiln before unloading"),
				makeRule("rc-4", "Weigh harvested apples by wooden crate before cellar shelving", "weigh crates before storage"),
			)

			// Seed an existing live contract so len(existingAll) > 0 activates ContractsSig skipping.
			s := newState()
			s.Patterns["ov:existing-orchard"] = &Pattern{
				ID:        "ov:existing-orchard",
				Facet:     string(entry.Interaction),
				Kind:      KindContract,
				Polarity:  PolarityCheck,
				Text:      "Check greenhouse thermometer before misting seedlings",
				Lifecycle: Core,
				Created:   stamp(now),
				UpdatedAt: stamp(now),
			}

			makeRunner := func(refuse bool) (*Runner, *int, *[]string) {
				calls := 0
				var seenRuleTexts []string
				rt := &model.Route{
					Long:  "synth-unused-long",
					Short: "synth-unused-short",
					Stats: model.OpenStats(t.TempDir(), now),
					Now:   func() time.Time { return now },
				}
				hub := model.Hub{
					Route: rt,
					TestCall: func(_ context.Context, params, out any) error {
						calls++
						b, _ := json.Marshal(params)
						var p struct {
							Messages []struct {
								Content string `json:"content"`
							} `json:"messages"`
							Models []string `json:"models"`
						}
						_ = json.Unmarshal(b, &p)
						if refuse {
							if tc.pureRefusal {
								return &ext.Error{
									Code:    wire.ModelErrorCodeModelRefused,
									Message: "model.complete: declined",
								}
							}
							res := struct {
								wire.ModelCompleteResult
								Candidate string `json:"candidate,omitempty"`
							}{
								ModelCompleteResult: wire.ModelCompleteResult{
									Model:      p.Models[0],
									StopReason: "refusal",
								},
								Candidate: p.Models[0],
							}
							rb, _ := json.Marshal(res)
							return json.Unmarshal(rb, out)
						}
						var in contractInput
						if len(p.Messages) > 0 {
							_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
						}
						var rids []string
						for _, rl := range in.Rules {
							rids = append(rids, rl.ID)
							seenRuleTexts = append(seenRuleTexts, rl.Text)
						}
						replyObj := contractOutput{
							Contracts: []contractProposal{{
								Rules:     rids,
								Polarity:  PolarityCheck,
								Text:      "Check garden and studio conditions before starting each batch",
								Situation: "starting orchard or kiln work",
								Choice:    "check conditions first",
								Reason:    "shared studio check",
							}},
						}
						replyBytes, _ := json.Marshal(replyObj)
						res := struct {
							wire.ModelCompleteResult
							Candidate string `json:"candidate,omitempty"`
						}{
							ModelCompleteResult: wire.ModelCompleteResult{
								Text:       string(replyBytes),
								JSON:       json.RawMessage(replyBytes),
								Model:      p.Models[0],
								StopReason: "end_turn",
							},
							Candidate: p.Models[0],
						}
						rb, _ := json.Marshal(res)
						return json.Unmarshal(rb, out)
					},
				}
				r := &Runner{
					M:                  hub,
					Long:               "synth-long",
					Short:              "synth-short",
					Lang:               "en",
					Now:                func() time.Time { return now },
					ApplicabilityMerge: tc.mode,
				}
				return r, &calls, &seenRuleTexts
			}

			r1, calls1, _ := makeRunner(true)
			run1 := &Run{Period: "2026-W47", At: stamp(now), Counts: map[string]int{}}
			if _, err := r1.SyncContracts(context.Background(), st, s, run1, "", stamp(now)); err != nil {
				t.Fatalf("run1 SyncContracts error: %v", err)
			}
			if *calls1 != 1 || run1.Counts["contracts_refused"] != 1 || run1.Counts["contract_batches"] != 1 {
				t.Fatalf("run1 calls=%d counts=%v, want calls=1 contracts_refused=1 contract_batches=1", *calls1, run1.Counts)
			}
			if s.ContractsSig != "" {
				t.Fatalf("run1 advanced ContractsSig to %q despite refused batch", s.ContractsSig)
			}

			// Run 2 on unchanged state MUST NOT skip unchanged and MUST send all 4 rules in the batch.
			r2, calls2, seen2 := makeRunner(false)
			run2 := &Run{Period: "2026-W48", At: stamp(now), Counts: map[string]int{}}
			if _, err := r2.SyncContracts(context.Background(), st, s, run2, "", stamp(now)); err != nil {
				t.Fatalf("run2 SyncContracts error: %v", err)
			}
			if run2.Counts["contracts_skipped_unchanged"] != 0 {
				t.Fatalf("run2 contracts_skipped_unchanged = %d, want 0", run2.Counts["contracts_skipped_unchanged"])
			}
			if *calls2 != 1 || run2.Counts["contract_batches"] != 1 || run2.Counts["contracts_refused"] != 0 {
				t.Fatalf("run2 calls=%d counts=%v, want calls=1 contract_batches=1 contracts_refused=0", *calls2, run2.Counts)
			}
			wantRuleTexts := []string{
				"Check soil moisture before opening orchard drip valves",
				"Label every sourdough starter jar with flour ratio and date",
				"Vent brick pottery kilns overnight before lifting shelves",
				"Weigh harvested apples by wooden crate before cellar shelving",
			}
			if len(*seen2) != 4 {
				t.Fatalf("run2 sent %d rules (%v), want 4", len(*seen2), *seen2)
			}
			for _, want := range wantRuleTexts {
				if !slices.Contains(*seen2, want) {
					t.Fatalf("run2 model input missing rule %q; saw %v", want, *seen2)
				}
			}
			if s.ContractsSig == "" {
				t.Fatal("run2 did not advance ContractsSig after clean pass")
			}

			// Run 3 on unchanged state after a clean pass MUST skip unchanged with 0 calls.
			r3, calls3, _ := makeRunner(false)
			run3 := &Run{Period: "2026-W49", At: stamp(now), Counts: map[string]int{}}
			if _, err := r3.SyncContracts(context.Background(), st, s, run3, "", stamp(now)); err != nil {
				t.Fatalf("run3 SyncContracts error: %v", err)
			}
			if run3.Counts["contracts_skipped_unchanged"] != 1 || *calls3 != 0 {
				t.Fatalf("run3 skipped=%d calls=%d, want 1/0", run3.Counts["contracts_skipped_unchanged"], *calls3)
			}
		})
	}
}
