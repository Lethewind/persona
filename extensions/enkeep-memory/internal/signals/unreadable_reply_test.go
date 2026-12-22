package signals

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSignalsCorrectUnreadableSplitsRecordsAndReruns(t *testing.T) {
	const badMarker = "SYNTH_SIG_UNREAD_OVEN"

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
			name:    "valid_json_wrong_field_type",
			problem: "$.verdicts: expected array",
			badText: `{"verdicts":"not-an-array"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Date(2026, 6, 8, 13, 45, 0, 0, time.UTC)
			rt := &model.Route{
				Short: "synth-primary",
				Long:  "synth-primary",
				Stats: model.OpenStats(dir, now),
				Now:   func() time.Time { return now },
			}
			rt.Stats.Loc = time.UTC

			allowBad := false
			var rerunCalls int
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
						if allowBad {
							rerunCalls++
						}
						if strings.Contains(userText, badMarker) && !allowBad {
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
						reply := `{"verdicts":[{"i":0,"correction":true,"issue_key":"synth-kiln-timer","issue_text":"Always check kiln cooling timer"}]}`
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
			srcHub := synthCorrectionHub("synth-sess-unreadable", "不要再忘记检查面包发酵计时", "不要再跳过石窑预热检查 "+badMarker)
			res, err := Run(context.Background(), st, day, Options{
				Hub:     srcHub,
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
			if res.Corrections != 1 {
				t.Fatalf("Corrections = %d, want 1", res.Corrections)
			}
			if res.RefusedBatches != 0 || res.RefusedSkipped != 0 {
				t.Fatalf("unreadable polluted refusal counters: RefusedBatches=%d RefusedSkipped=%d, want 0/0", res.RefusedBatches, res.RefusedSkipped)
			}
			if len(res.Refusals) != 2 {
				t.Fatalf("len(res.Refusals) = %d, want 2 (split + skipped): %+v", len(res.Refusals), res.Refusals)
			}
			for i, r := range res.Refusals {
				rb, _ := json.Marshal(r)
				var m map[string]any
				_ = json.Unmarshal(rb, &m)
				if m["cause"] != "unreadable" {
					t.Fatalf("res.Refusals[%d] cause = %v, want unreadable", i, m["cause"])
				}
			}

			rawSignals, err := os.ReadFile(filepath.Join(dir, "signals.json"))
			if err != nil {
				t.Fatalf("ReadFile signals.json: %v", err)
			}
			if strings.Contains(string(rawSignals), badMarker) || strings.Contains(string(rawSignals), "石窑预热") {
				t.Fatalf("signals.json leaked message content:\n%s", string(rawSignals))
			}
			var sideDoc struct {
				Refused map[string]map[string]any `json:"refused"`
			}
			if err := json.Unmarshal(rawSignals, &sideDoc); err != nil {
				t.Fatalf("unmarshal signals.json: %v", err)
			}
			if len(sideDoc.Refused) != 1 {
				t.Fatalf("signals.json refused entries = %d, want 1", len(sideDoc.Refused))
			}
			for _, rec := range sideDoc.Refused {
				if rec["cause"] != "unreadable" {
					t.Fatalf("signals.json refused entry cause = %v, want unreadable", rec["cause"])
				}
			}

			// Rerun on the same day must re-send ONLY the single unjudged unreadable candidate and clear it.
			allowBad = true
			res2, err := Run(context.Background(), st, day, Options{
				Hub:     srcHub,
				Model:   hub,
				Lang:    "zh-Hans",
				Loc:     time.UTC,
				Now:     func() time.Time { return now },
				Dir:     dir,
				Workers: 1,
			})
			if err != nil {
				t.Fatalf("rerun signals.Run failed: %v", err)
			}
			if rerunCalls != 1 || res2.Corrections != 1 {
				t.Fatalf("rerun calls=%d corrections=%d, want 1/1", rerunCalls, res2.Corrections)
			}
			pending, err := Refused(dir)
			if err != nil {
				t.Fatalf("Refused(dir): %v", err)
			}
			if len(pending) != 0 {
				t.Fatalf("unreadable candidate not cleared after recovery: %+v", pending)
			}
		})
	}
}

func TestSignalsRefusalRecordsAndCountsPreserved(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 6, 8, 14, 0, 0, 0, time.UTC)
	rt := &model.Route{
		Short: "synth-primary",
		Long:  "synth-primary",
		Stats: model.OpenStats(dir, now),
		Now:   func() time.Time { return now },
	}
	hub := model.Hub{
		Route: rt,
		TestCall: func(_ context.Context, _, _ any) error {
			return &ext.Error{
				Code:    wire.ModelErrorCodeModelRefused,
				Message: "model.complete: ai: the model declined to answer",
			}
		},
	}
	st := &store.State{Entries: map[string]*entry.Entry{}}
	res, err := Run(context.Background(), st, day, Options{
		Hub:     synthCorrectionHub("synth-sess-refusal-inv", "不要再忘记给果园喷灌阀计时"),
		Model:   hub,
		Lang:    "zh-Hans",
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Dir:     dir,
		Workers: 1,
	})
	if err != nil {
		t.Fatalf("signals.Run: %v", err)
	}
	if res.RefusedBatches != 1 || res.RefusedSkipped != 1 || res.SplitCalls != 1 {
		t.Fatalf("refusal counts = batches:%d skipped:%d splitCalls:%d, want 1/1/1", res.RefusedBatches, res.RefusedSkipped, res.SplitCalls)
	}
	rawSignals, err := os.ReadFile(filepath.Join(dir, "signals.json"))
	if err != nil {
		t.Fatalf("ReadFile signals.json: %v", err)
	}
	var sideDoc struct {
		Refused map[string]map[string]any `json:"refused"`
	}
	if err := json.Unmarshal(rawSignals, &sideDoc); err != nil {
		t.Fatalf("unmarshal signals.json: %v", err)
	}
	if len(sideDoc.Refused) != 1 {
		t.Fatalf("signals.json refused len = %d, want 1", len(sideDoc.Refused))
	}
	for _, rec := range sideDoc.Refused {
		if _, hasCause := rec["cause"]; hasCause {
			t.Fatalf("refusal candidate must omit \"cause\" to preserve refusal record format: %+v", rec)
		}
	}
}
