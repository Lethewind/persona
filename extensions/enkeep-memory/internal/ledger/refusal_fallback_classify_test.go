package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestLedgerMapRefusedThenFormatSkipsBatchAndContinues verifies end-to-end through model.Hub +
// Route that when batch 1 fails with refused+format, ledger.Map skips that batch and continues to
// map batch 2 instead of aborting.
func TestLedgerMapRefusedThenFormatSkipsBatchAndContinues(t *testing.T) {
	gardenRules := []string{
		"Water young tomato starts at sunrise before greenhouse vents open",
		"Label every terracotta seed tray with variety name and sowing date",
		"Rinse rainwater cistern screens after autumn leaf fall",
		"Store cedar plant stakes dry on upper shed rafters over winter",
		"Prune basil flower buds early to encourage leafy side shoots",
		"Test compost bed moisture before turning outer mulch layers",
		"Vent cold frames whenever midday air rises above twenty degrees",
		"Keep pruning shears oiled and wiped clean between orchard rows",
		"Space garlic cloves evenly along raised south-facing loam beds",
		"Cover tender lettuce seedlings with frost cloth on clear nights",
		"Weigh weekly apple harvests by crate before cellar storage",
		"Rotate bean trellises to fresh beds at the start of spring",
		"Sift worm castings through quarter-inch mesh before potting",
		"Check drip irrigation emitters for mineral buildup each month",
		"Brush clay dust from glazed stoneware before kiln stacking",
		"Preheat stone baking hearth forty minutes before rye loaves",
	}

	st := &store.State{Entries: map[string]*entry.Entry{}}
	for i, text := range gardenRules {
		id := fmt.Sprintf("e-rf-%02d", i+1)
		st.Entries[id] = makeSyntheticEntry(id, text, entry.SelfReport)
	}

	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	rt := &model.Route{
		Short:    "synth-primary",
		Long:     "synth-primary",
		Fallback: []string{"synth-fallback"},
		Stats:    model.OpenStats(t.TempDir(), now),
		Now:      func() time.Time { return now },
	}

	type wireAttempt struct {
		Model   string  `json:"model"`
		Code    string  `json:"code"`
		Message string  `json:"message"`
		Seconds float64 `json:"seconds"`
	}
	callNum := 0
	var seenChains [][]string
	hub := model.Hub{
		Route: rt,
		TestCall: func(_ context.Context, params, out any) error {
			callNum++
			b, _ := json.Marshal(params)
			var p struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
				Models []string `json:"models"`
			}
			_ = json.Unmarshal(b, &p)
			seenChains = append(seenChains, slices.Clone(p.Models))
			if callNum == 1 {
				data, _ := json.Marshal(struct {
					Attempts []wireAttempt `json:"attempts"`
				}{
					Attempts: []wireAttempt{
						{
							Model:   p.Models[0],
							Code:    wire.ModelErrorCodeModelRefused,
							Message: "model.complete: declined",
							Seconds: 1,
						},
						{
							Model:   p.Models[1],
							Code:    wire.ModelErrorCodeInvalidOutput,
							Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)",
							Seconds: 2,
						},
					},
				})
				return &ext.Error{
					Code:    "model_candidates_failed",
					Message: "model.complete: every candidate failed",
					Data:    data,
				}
			}
			var in mapInput
			if len(p.Messages) > 0 {
				_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
			}
			mo := mapOutput{Merges: []mapMerge{}, Compacts: []mapCompact{}}
			for _, c := range in.Candidates {
				mo.Mappings = append(mo.Mappings, mapAssignment{
					EntryID:     c.ID,
					Action:      "new",
					Kind:        "rule",
					Polarity:    "check",
					Text:        c.Text,
					CompactText: "Check " + c.ID + " in greenhouse",
				})
			}
			replyBytes, _ := json.Marshal(mo)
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

	s := NewState()
	res, err := Map(context.Background(), st, s, MapOptions{
		Model:   hub,
		Lang:    "en",
		AsOfDay: "2026-11-20",
	})
	if err != nil {
		t.Fatalf("ledger.Map aborted on refused+format batch 1: %v", err)
	}
	if callNum != 2 {
		t.Fatalf("callNum = %d, want 2 (batch 1 refused+format skipped, batch 2 mapped)", callNum)
	}
	if res.Created != 1 || res.Refused != 1 || s.MappedRefused != 1 {
		t.Fatalf("res.Created=%d res.Refused=%d s.MappedRefused=%d, want 1/1/1", res.Created, res.Refused, s.MappedRefused)
	}
	if s.MappedSig != "" {
		t.Fatalf("s.MappedSig = %q after batch 1 refusal, want empty so skipped entries retry", s.MappedSig)
	}
	if rem := mapCandidates(st, s, defaultMapMaxCandidates); len(rem) != 15 {
		t.Fatalf("remaining unmapped candidates = %d, want 15", len(rem))
	}
	for i, ch := range seenChains {
		if !slices.Equal(ch, []string{"synth-primary", "synth-fallback"}) {
			t.Fatalf("call[%d] chain = %v, want [synth-primary synth-fallback]", i, ch)
		}
	}
}

// TestLedgerMapRefusedDoesNotFreezeMappedSig verifies that when any batch in ledger.Map is skipped
// on refusal (either mixed refused+format or pure single-candidate refusal), MappedSig is not
// advanced so a subsequent unchanged non-forced run retries the skipped candidates and maps them.
func TestLedgerMapRefusedDoesNotFreezeMappedSig(t *testing.T) {
	orchardRules := []string{
		"Water young tomato starts at sunrise before greenhouse vents open",
		"Label every terracotta seed tray with variety name and sowing date",
		"Rinse rainwater cistern screens after autumn leaf fall",
		"Store cedar plant stakes dry on upper shed rafters over winter",
		"Prune basil flower buds early to encourage leafy side shoots",
		"Test compost bed moisture before turning outer mulch layers",
	}

	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	type wireAttempt struct {
		Model   string  `json:"model"`
		Code    string  `json:"code"`
		Message string  `json:"message"`
		Seconds float64 `json:"seconds"`
	}

	cases := []struct {
		name     string
		fallback []string
	}{
		{name: "refused_then_format", fallback: []string{"synth-fallback"}},
		{name: "pure_refusal", fallback: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &store.State{Entries: map[string]*entry.Entry{}}
			for i, text := range orchardRules {
				id := fmt.Sprintf("e-freeze-%02d", i+1)
				st.Entries[id] = makeSyntheticEntry(id, text, entry.SelfReport)
			}

			makeHub := func(refuse bool) (model.Hub, *int) {
				calls := 0
				rt := &model.Route{
					Short:    "synth-primary",
					Long:     "synth-primary",
					Fallback: tc.fallback,
					Stats:    model.OpenStats(t.TempDir(), now),
					Now:      func() time.Time { return now },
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
							if len(p.Models) == 1 {
								return &ext.Error{
									Code:    wire.ModelErrorCodeModelRefused,
									Message: "model.complete: declined",
								}
							}
							data, _ := json.Marshal(struct {
								Attempts []wireAttempt `json:"attempts"`
							}{
								Attempts: []wireAttempt{
									{Model: p.Models[0], Code: wire.ModelErrorCodeModelRefused, Message: "model.complete: declined", Seconds: 1},
									{Model: p.Models[1], Code: wire.ModelErrorCodeInvalidOutput, Message: "model.complete: cut off", Seconds: 2},
								},
							})
							return &ext.Error{
								Code:    "model_candidates_failed",
								Message: "model.complete: every candidate failed",
								Data:    data,
							}
						}
						var in mapInput
						if len(p.Messages) > 0 {
							_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
						}
						mo := mapOutput{Merges: []mapMerge{}, Compacts: []mapCompact{}}
						for _, c := range in.Candidates {
							mo.Mappings = append(mo.Mappings, mapAssignment{
								EntryID:     c.ID,
								Action:      "new",
								Kind:        "rule",
								Polarity:    "check",
								Text:        c.Text,
								CompactText: "Check " + c.ID + " in orchard",
							})
						}
						replyBytes, _ := json.Marshal(mo)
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
				return hub, &calls
			}

			s := NewState()
			hub1, calls1 := makeHub(true)
			res1, err := Map(context.Background(), st, s, MapOptions{
				Model:   hub1,
				Lang:    "en",
				AsOfDay: "2026-11-20",
			})
			if err != nil {
				t.Fatalf("run1 Map error: %v", err)
			}
			if *calls1 != 1 || res1.SkippedUnchanged || res1.Created != 0 || res1.Refused != 1 || s.MappedRefused != 1 {
				t.Fatalf("run1 unexpected: calls=%d skipped=%v created=%d refused=%d stateRefused=%d", *calls1, res1.SkippedUnchanged, res1.Created, res1.Refused, s.MappedRefused)
			}
			if s.MappedSig != "" {
				t.Fatalf("run1 advanced MappedSig to %q despite refused batch", s.MappedSig)
			}
			if rem := mapCandidates(st, s, defaultMapMaxCandidates); len(rem) != 6 {
				t.Fatalf("run1 remaining candidates = %d, want 6", len(rem))
			}

			// Run 2 on unchanged state with Force=false MUST NOT skip unchanged and MUST map all 6 candidates.
			hub2, calls2 := makeHub(false)
			res2, err := Map(context.Background(), st, s, MapOptions{
				Model:   hub2,
				Lang:    "en",
				AsOfDay: "2026-11-20",
			})
			if err != nil {
				t.Fatalf("run2 Map error: %v", err)
			}
			if res2.SkippedUnchanged {
				t.Fatal("run2 returned SkippedUnchanged=true after prior refusal")
			}
			if *calls2 != 1 || res2.Created != 6 || res2.Refused != 0 || s.MappedRefused != 0 {
				t.Fatalf("run2 calls=%d created=%d refused=%d stateRefused=%d, want 1/6/0/0", *calls2, res2.Created, res2.Refused, s.MappedRefused)
			}
			if s.MappedSig == "" {
				t.Fatal("run2 did not advance MappedSig after clean mapping")
			}
			if rem := mapCandidates(st, s, defaultMapMaxCandidates); len(rem) != 0 {
				t.Fatalf("run2 remaining candidates = %d, want 0", len(rem))
			}

			// Run 3 on unchanged state after a clean run MUST skip unchanged with 0 calls.
			hub3, calls3 := makeHub(false)
			res3, err := Map(context.Background(), st, s, MapOptions{
				Model:   hub3,
				Lang:    "en",
				AsOfDay: "2026-11-20",
			})
			if err != nil {
				t.Fatalf("run3 Map error: %v", err)
			}
			if !res3.SkippedUnchanged || *calls3 != 0 {
				t.Fatalf("run3 skipped=%v calls=%d, want true/0", res3.SkippedUnchanged, *calls3)
			}
		})
	}
}
