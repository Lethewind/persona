package ledger

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestLedgerMapUnreadableOutputHalvesAndFallsBackDeterministically(t *testing.T) {
	cases := []struct {
		name    string
		problem string
		badText string
	}{
		{
			name:    "truncated_empty",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			badText: "",
		},
		{
			name:    "truncated_fragment",
			problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
			badText: `{"mappings":[{"entry_id":"e-unr-2","action":"new","text":"Label apple cider`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e1 := makeSyntheticEntry("e-unr-1", "Check kiln flue damper before lighting birch wood", entry.SelfReport)
			e2 := makeSyntheticEntry("e-unr-2", "Label apple cider carboys with pressing date and orchard row", entry.SelfReport)
			st := &store.State{
				Entries: map[string]*entry.Entry{
					e1.ID: e1,
					e2.ID: e2,
				},
			}
			s := NewState()
			now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
			rt := &model.Route{
				Short: "synth-primary",
				Long:  "synth-primary",
				Stats: model.OpenStats(t.TempDir(), now),
				Now:   func() time.Time { return now },
			}

			var callSizes []int
			hub := model.Hub{
				Route: rt,
				TestCall: func(_ context.Context, params, out any) error {
					b, _ := json.Marshal(params)
					var p struct {
						Messages []struct {
							Content string `json:"content"`
						} `json:"messages"`
						Models []string `json:"models"`
					}
					_ = json.Unmarshal(b, &p)
					var in mapInput
					if len(p.Messages) > 0 {
						_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
					}
					callSizes = append(callSizes, len(in.Candidates))
					if len(in.Candidates) > 1 || (len(in.Candidates) == 1 && in.Candidates[0].ID == e2.ID) {
						data, _ := json.Marshal(wire.ModelInvalidOutput{
							Problem: tc.problem,
							Text:    tc.badText,
						})
						return &ext.Error{
							Code:    wire.ModelErrorCodeInvalidOutput,
							Message: "model.complete: " + tc.problem,
							Data:    data,
						}
					}
					reply := `{"mappings":[{"entry_id":"e-unr-1","action":"new","text":"Check kiln flue damper before lighting birch wood","compact_text":"Check kiln flue damper before lighting"}],"merges":[],"compacts":[]}`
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

			res, err := Map(context.Background(), st, s, MapOptions{
				Model:     hub,
				Lang:      "en",
				AsOfDay:   "2026-06-08",
				BatchSize: 2,
			})
			if err != nil {
				t.Fatalf("Map failed on unreadable output: %v", err)
			}
			if !slices.Equal(callSizes, []int{2, 1, 1}) {
				t.Fatalf("callSizes = %v, want [2 1 1] (halved on unreadable output)", callSizes)
			}
			if res.Refused != 0 {
				t.Fatalf("res.Refused = %d, want 0 (unreadable must not count as refusal)", res.Refused)
			}
			if len(res.LinkedRefs) != 2 {
				t.Fatalf("LinkedRefs = %+v, want both candidates accounted", res.LinkedRefs)
			}
			if s.MappedSig == "" {
				t.Fatal("MappedSig empty after deterministic fallback")
			}
		})
	}
}
