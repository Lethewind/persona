package overview

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestOverviewStepsHandleUnreadableOutputWithoutAdvancingContractsSig(t *testing.T) {
	t.Run("weekly_synth_skips_unreadable_facet_without_refusal_count", func(t *testing.T) {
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
		type wireAttempt struct {
			Model   string  `json:"model"`
			Code    string  `json:"code"`
			Message string  `json:"message"`
			Seconds float64 `json:"seconds"`
		}
		var synthFacets []string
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
				if len(p.Models) == 0 {
					return &ext.Error{
						Code:    wire.ModelErrorCodeModelFailed,
						Message: "unexpected legacy fallback for truncated reply",
					}
				}
				userText := ""
				if len(p.Messages) > 0 {
					userText = p.Messages[0].Content
				}
				if p.Label == "overview_synth" {
					var in synthInput
					_ = json.Unmarshal([]byte(userText), &in)
					synthFacets = append(synthFacets, in.Facet)
					if in.Facet == string(entry.Judgement) {
						data, _ := json.Marshal(struct {
							Attempts []wireAttempt `json:"attempts"`
						}{
							Attempts: []wireAttempt{
								{Model: p.Models[0], Code: wire.ModelErrorCodeInvalidOutput, Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)", Seconds: 1},
							},
						})
						return &ext.Error{
							Code:    "model_candidates_failed",
							Message: "model.complete: every candidate failed",
							Data:    data,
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
			t.Fatalf("overview.Weekly aborted on unreadable judgement facet: %v", err)
		}
		if run.Counts["synth_refused"] != 0 {
			t.Fatalf("synth_refused = %d, want 0 (unreadable must not increment refusal count)", run.Counts["synth_refused"])
		}
		if run.Counts["synth_unreadable"] != 1 {
			t.Fatalf("synth_unreadable = %d, want 1", run.Counts["synth_unreadable"])
		}
		if !slices.Contains(synthFacets, string(entry.Judgement)) || !slices.Contains(synthFacets, string(entry.Workflow)) {
			t.Fatalf("synthFacets = %v, want both judgement and workflow", synthFacets)
		}
		zhSec := Section(s, run, "zh-Hans")
		if !strings.Contains(zhSec, "本次有 1 个批次／分面因回复不可解析已跳过，可手动重跑该周期总览补齐。") {
			t.Fatalf("zh weekly Section missing unreadable skip notice:\n%s", zhSec)
		}
		enSec := Section(s, run, "en")
		if !strings.Contains(enSec, "1 batch(es)/facet(s) were skipped due to unreadable model replies; run the periodic overview manually to retry.") {
			t.Fatalf("en weekly Section missing unreadable skip notice:\n%s", enSec)
		}
	})

	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		t.Run("sync_contracts_unreadable_does_not_advance_sig_"+mode, func(t *testing.T) {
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
			st := state(
				makeRule("ru-1", "Check soil moisture before opening orchard drip valves", "check soil moisture first"),
				makeRule("ru-2", "Label every sourdough starter jar with flour ratio and date", "always date starter jars"),
				makeRule("ru-3", "Vent brick pottery kilns overnight before lifting shelves", "cool kiln before unloading"),
				makeRule("ru-4", "Weigh harvested apples by wooden crate before cellar shelving", "weigh crates before storage"),
			)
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

			type wireAttempt struct {
				Model   string  `json:"model"`
				Code    string  `json:"code"`
				Message string  `json:"message"`
				Seconds float64 `json:"seconds"`
			}
			makeRunner := func(unreadable bool) (*Runner, *int, *[]string) {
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
						if len(p.Models) == 0 {
							return &ext.Error{
								Code:    wire.ModelErrorCodeModelFailed,
								Message: "unexpected legacy fallback for truncated reply",
							}
						}
						if unreadable {
							data, _ := json.Marshal(struct {
								Attempts []wireAttempt `json:"attempts"`
							}{
								Attempts: []wireAttempt{
									{Model: p.Models[0], Code: wire.ModelErrorCodeInvalidOutput, Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)", Seconds: 1},
								},
							})
							return &ext.Error{
								Code:    "model_candidates_failed",
								Message: "model.complete: every candidate failed",
								Data:    data,
							}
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
								Text:      "Check garden and kiln conditions before starting each batch",
								Situation: "starting orchard or kiln work",
								Choice:    "check conditions first",
								Reason:    "shared check",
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
				return &Runner{
					M:                  hub,
					Long:               "synth-long",
					Short:              "synth-short",
					Lang:               "en",
					Now:                func() time.Time { return now },
					ApplicabilityMerge: mode,
				}, &calls, &seenRuleTexts
			}

			r1, calls1, _ := makeRunner(true)
			run1 := &Run{Period: "2026-W47", At: stamp(now), Counts: map[string]int{}}
			if _, err := r1.SyncContracts(context.Background(), st, s, run1, "", stamp(now)); err != nil {
				t.Fatalf("run1 SyncContracts error: %v", err)
			}
			if *calls1 != 1 || run1.Counts["contracts_refused"] != 0 || run1.Counts["contracts_unreadable"] != 1 || run1.Counts["contract_batches"] != 1 {
				t.Fatalf("run1 calls=%d counts=%v, want calls=1 contracts_refused=0 contracts_unreadable=1 contract_batches=1", *calls1, run1.Counts)
			}
			if s.ContractsSig != "" {
				t.Fatalf("run1 advanced ContractsSig to %q despite unreadable batch", s.ContractsSig)
			}

			// Run 2 on unchanged state MUST re-send all 4 rules and then advance ContractsSig.
			r2, calls2, seen2 := makeRunner(false)
			run2 := &Run{Period: "2026-W48", At: stamp(now), Counts: map[string]int{}}
			if _, err := r2.SyncContracts(context.Background(), st, s, run2, "", stamp(now)); err != nil {
				t.Fatalf("run2 SyncContracts error: %v", err)
			}
			if *calls2 != 1 || len(*seen2) != 4 || s.ContractsSig == "" {
				t.Fatalf("run2 calls=%d seen=%d sig=%q, want calls=1 seen=4 non-empty sig", *calls2, len(*seen2), s.ContractsSig)
			}
		})
	}

	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		t.Run("monthly_merge_skips_unreadable_facet_counts_and_renders_report_notice_"+mode, func(t *testing.T) {
			st := state()
			s := newState()
			s.Patterns["ov:j1"] = &Pattern{ID: "ov:j1", Facet: string(entry.Judgement), Text: "Inspect orchard gravel trenches before rain", Lifecycle: Core, Created: stamp(now), UpdatedAt: stamp(now)}
			s.Patterns["ov:j2"] = &Pattern{ID: "ov:j2", Facet: string(entry.Judgement), Text: "Check raised-bed drainage channels before rain", Lifecycle: Core, Created: stamp(now), UpdatedAt: stamp(now)}
			s.Patterns["ov:w1"] = &Pattern{ID: "ov:w1", Facet: string(entry.Workflow), Text: "Warm stone hearth gradually before loading rye", Lifecycle: Core, Created: stamp(now), UpdatedAt: stamp(now)}
			s.Patterns["ov:w2"] = &Pattern{ID: "ov:w2", Facet: string(entry.Workflow), Text: "Preheat deck brick slowly before baking loaves", Lifecycle: Core, Created: stamp(now), UpdatedAt: stamp(now)}

			rt := &model.Route{
				Long:  "synth-unused-long",
				Short: "synth-unused-short",
				Stats: model.OpenStats(t.TempDir(), now),
				Now:   func() time.Time { return now },
			}
			var mergeFacets []string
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
					if p.Label == "overview_merge" {
						var in mergeInput
						_ = json.Unmarshal([]byte(userText), &in)
						mergeFacets = append(mergeFacets, in.Facet)
						if in.Facet == string(entry.Judgement) {
							data, _ := json.Marshal(wire.ModelInvalidOutput{
								Problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
								Text:    "",
							})
							return &ext.Error{
								Code:    wire.ModelErrorCodeInvalidOutput,
								Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)",
								Data:    data,
							}
						}
					}
					reply := `{"groups":[]}`
					if p.Label == "overview_counter" {
						reply = `{"verdicts":[]}`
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
				M:                  hub,
				Long:               "synth-long",
				Short:              "synth-short",
				Lang:               "en",
				Now:                func() time.Time { return now },
				ApplicabilityMerge: mode,
			}
			run, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
			if err != nil {
				t.Fatalf("Monthly aborted on unreadable judgement facet: %v", err)
			}
			if run.Counts["merge_refused"] != 0 || run.Counts["merge_unreadable"] != 1 {
				t.Fatalf("monthly counts = %v, want merge_refused=0 merge_unreadable=1", run.Counts)
			}
			if !slices.Contains(mergeFacets, string(entry.Judgement)) || !slices.Contains(mergeFacets, string(entry.Workflow)) {
				t.Fatalf("mergeFacets = %v, want both judgement and workflow", mergeFacets)
			}
			zhSec := Section(s, run, "zh-Hans")
			if !strings.Contains(zhSec, "本次有 1 个批次／分面因回复不可解析已跳过，可手动重跑该周期总览补齐。") {
				t.Fatalf("zh monthly Section missing unreadable skip notice:\n%s", zhSec)
			}
			enSec := Section(s, run, "en")
			if !strings.Contains(enSec, "1 batch(es)/facet(s) were skipped due to unreadable model replies; run the periodic overview manually to retry.") {
				t.Fatalf("en monthly Section missing unreadable skip notice:\n%s", enSec)
			}

			// Negative control: refusal-only run must NOT emit the unreadable skip notice.
			refRun := &Run{Period: "2026-11", Calls: 2, Counts: map[string]int{"merge_refused": 1}}
			if sec := Section(s, refRun, "zh-Hans"); strings.Contains(sec, "回复不可解析") {
				t.Fatalf("refusal-only Section wrongly showed unreadable notice:\n%s", sec)
			}
			if sec := Section(s, refRun, "en"); strings.Contains(sec, "unreadable model replies") {
				t.Fatalf("refusal-only EN Section wrongly showed unreadable notice:\n%s", sec)
			}
		})
	}
}
