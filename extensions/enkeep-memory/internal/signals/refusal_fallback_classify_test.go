package signals

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestSignalsCorrectRefusedThenFormatSplitsAndRecordsPerCandidateReason verifies end-to-end
// through model.Hub + Route that a refused+truncated fallback failure splits the batch down to
// single candidates, recovers the safe candidate, and writes a content-free RefusedCandidate
// carrying both candidate names and per-candidate failure reasons.
func TestSignalsCorrectRefusedThenFormatSplitsAndRecordsPerCandidateReason(t *testing.T) {
	const refusedMarker = "SYNTH_SIG_REFUSE_OVEN"
	dir := t.TempDir()
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	rt := &model.Route{
		Short:    "synth-primary",
		Long:     "synth-primary",
		Fallback: []string{"synth-fallback"},
		Stats:    model.OpenStats(dir, now),
		Now:      func() time.Time { return now },
	}
	rt.Stats.Loc = time.UTC

	type wireAttempt struct {
		Model   string  `json:"model"`
		Code    string  `json:"code"`
		Message string  `json:"message"`
		Seconds float64 `json:"seconds"`
	}
	var seenChains [][]string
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
			if p.Label == "signals_correct" {
				seenChains = append(seenChains, slices.Clone(p.Models))
				if strings.Contains(userText, refusedMarker) {
					data, _ := json.Marshal(struct {
						Attempts []wireAttempt `json:"attempts"`
					}{
						Attempts: []wireAttempt{
							{
								Model:   p.Models[0],
								Code:    wire.ModelErrorCodeModelRefused,
								Message: "model.complete: ai: the model declined to answer",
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
				reply := `{"verdicts":[{"i":0,"correction":true,"issue_key":"synth-ferment-timer","issue_text":"Always set a sourdough fermentation timer"}]}`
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
			}
			reply := `{"groups":[]}`
			if p.Label == "signals_dig" {
				reply = `{"decisions":[]}`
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

	st := &store.State{Entries: map[string]*entry.Entry{}}
	res, err := Run(context.Background(), st, day, Options{
		Hub:     synthCorrectionHub("synth-sess-fallback", "不要再忘记给酸面包发酵计时", "不要再跳过烤盘预热步骤 "+refusedMarker),
		Model:   hub,
		Lang:    "zh-Hans",
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Dir:     dir,
		Workers: 1,
	})
	if err != nil {
		t.Fatalf("signals.Run failed: %v", err)
	}
	if res.Corrections != 0 {
		t.Fatalf("Corrections = %d, want 0 (refused batch skipped without splitting)", res.Corrections)
	}
	if res.RefusedBatches != 1 || res.RefusedSkipped != 2 {
		t.Fatalf("RefusedBatches=%d RefusedSkipped=%d, want 1/2", res.RefusedBatches, res.RefusedSkipped)
	}
	if len(res.Refusals) != 1 {
		t.Fatalf("len(res.Refusals) = %d, want 1: %+v", len(res.Refusals), res.Refusals)
	}
	if res.Refusals[0].Outcome != store.RefusalSkipped {
		t.Fatalf("res.Refusals outcomes = %+v", res.Refusals)
	}
	if res.Refusals[0].Reason != "synth-primary: refused; synth-fallback: format" {
		t.Fatalf("res.Refusals[0].Reason = %q, want %q", res.Refusals[0].Reason, "synth-primary: refused; synth-fallback: format")
	}
	for i, ch := range seenChains {
		if !slices.Equal(ch, []string{"synth-primary", "synth-fallback"}) {
			t.Fatalf("call[%d] chain = %v, want [synth-primary synth-fallback]", i, ch)
		}
	}
	pending, err := Refused(dir)
	if err != nil {
		t.Fatalf("Refused(dir): %v", err)
	}
	if len(pending) != 2 {
		t.Fatalf("len(pending) = %d, want 2: %+v", len(pending), pending)
	}
	if !slices.Equal(pending[0].Models, []string{"synth-primary", "synth-fallback"}) {
		t.Fatalf("pending[0].Models = %v, want [synth-primary synth-fallback]", pending[0].Models)
	}
	if pending[0].Reason != "synth-primary: refused; synth-fallback: format" {
		t.Fatalf("pending[0].Reason = %q, want %q", pending[0].Reason, "synth-primary: refused; synth-fallback: format")
	}
	rawSignals, err := os.ReadFile(filepath.Join(dir, "signals.json"))
	if err != nil {
		t.Fatalf("ReadFile signals.json: %v", err)
	}
	if strings.Contains(string(rawSignals), refusedMarker) || strings.Contains(string(rawSignals), "烤盘预热") {
		t.Fatalf("signals.json leaked message text:\n%s", string(rawSignals))
	}
}
