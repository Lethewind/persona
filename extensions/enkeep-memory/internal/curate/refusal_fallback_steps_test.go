package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// All fixtures in this file use fictional bakery, pottery kiln, and greenhouse scenarios.

type synthChainOutcome struct {
	refusedThenFormat bool
	fallbackAnswered  bool
	replyJSON         string
}

func makeRefusedThenFormatHub(t *testing.T, rt *model.Route, decide func(step, userText string, models []string) synthChainOutcome) model.Hub {
	t.Helper()
	type wireAttempt struct {
		Model   string  `json:"model"`
		Code    string  `json:"code"`
		Message string  `json:"message"`
		Seconds float64 `json:"seconds"`
	}
	return model.Hub{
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
			oc := decide(p.Label, userText, p.Models)
			if oc.refusedThenFormat {
				if len(p.Models) == 1 {
					return &ext.Error{
						Code:    wire.ModelErrorCodeModelRefused,
						Message: "model.complete: ai: the model declined to answer",
					}
				}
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
			cand := p.Models[0]
			var prior []wireAttempt
			if oc.fallbackAnswered && len(p.Models) > 1 {
				prior = []wireAttempt{{
					Model:   p.Models[0],
					Code:    wire.ModelErrorCodeModelRefused,
					Message: "model.complete: ai: the model declined to answer",
					Seconds: 1,
				}}
				cand = p.Models[1]
			}
			res := struct {
				wire.ModelCompleteResult
				Candidate string        `json:"candidate,omitempty"`
				Attempts  []wireAttempt `json:"attempts,omitempty"`
			}{
				ModelCompleteResult: wire.ModelCompleteResult{
					Text:       oc.replyJSON,
					JSON:       json.RawMessage(oc.replyJSON),
					Model:      cand,
					StopReason: "end_turn",
				},
				Candidate: cand,
				Attempts:  prior,
			}
			rb, _ := json.Marshal(res)
			return json.Unmarshal(rb, out)
		},
	}
}

func makeStepTestRoute(t *testing.T, now time.Time) *model.Route {
	t.Helper()
	return &model.Route{
		Short:    "synth-primary",
		Long:     "synth-primary",
		Fallback: []string{"synth-fallback"},
		Stats:    model.OpenStats(t.TempDir(), now),
		Now:      func() time.Time { return now },
	}
}

// TestDailyRefusedThenFormatSplitsAndFinishes reproduces the refused+truncated fallback failure
// end-to-end through Curator.RunDaily: the day splits refused units, retries the full candidate
// chain on each slice (allowing fallback to succeed once a slice shrinks), records content-free
// per-candidate reasons on leaves that still fail, and completes without setting modelDown.
func TestDailyRefusedThenFormatSplitsAndFinishes(t *testing.T) {
	const day = "2026-05-18"
	const bakeryMarker = "SYNTH_BAKERY_REFUSE_14"
	const kilnMarker = "SYNTH_KILN_REFUSE_6"

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBase := time.Date(2026, 5, 18, 9, 0, 0, 0, time.UTC)

	makeChat := func(id, name string) (wire.KBEntry, wire.KBDetail) {
		meta, _ := json.Marshal(map[string]any{"id": id, "source": "persona", "kind": "assistant", "name": name, "mine": true})
		return wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: dayBase, Source: "persona", Extra: "assistant"},
			wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
	}
	eBakery, dBakery := makeChat("synth-bakery", "Synth Sourdough Bakery")
	eKiln, dKiln := makeChat("synth-kiln", "Synth Pottery Kiln")

	bakeryMsgs := make([]wire.KBDayMessage, 16)
	for i := 0; i < 16; i++ {
		n := i + 1
		switch {
		case n == 14:
			bakeryMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 我: 酸面包进炉前先预热石板 %s。", i, bakeryMarker)}
		case n%2 == 1:
			bakeryMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 我: 第 %d 步面团在室温醒发。", i, n)}
		default:
			bakeryMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 助手: 已记下第 %d 步醒发时间。", i, n)}
		}
	}
	kilnMsgs := make([]wire.KBDayMessage, 8)
	for i := 0; i < 8; i++ {
		n := i + 1
		switch {
		case n == 6:
			kilnMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 我: 陶窑装坯前先测湿度 %s。", i, kilnMarker)}
		case n%2 == 1:
			kilnMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 我: 第 %d 层架板留出通风缝隙。", i, n)}
		default:
			kilnMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 助手: 已记下第 %d 层摆法。", i, n)}
		}
	}
	kb := &synthBackfillKB{
		day:     day,
		entries: []wire.KBEntry{eBakery, eKiln},
		details: map[string]wire.KBDetail{"chats/synth-bakery": dBakery, "chats/synth-kiln": dKiln},
		days: map[string]wire.KBDayResult{
			"synth-bakery@" + day: {Day: day, Messages: bakeryMsgs},
			"synth-kiln@" + day:   {Day: day, Messages: kilnMsgs},
		},
	}

	now := time.Date(2026, 5, 19, 3, 30, 0, 0, time.UTC)
	rt := &model.Route{
		Short:    "synth-primary",
		Long:     "synth-primary",
		Fallback: []string{"synth-fallback"},
		Stats:    model.OpenStats(dir, now),
		Now:      func() time.Time { return now },
	}
	rt.Stats.Loc = time.UTC

	var mu sync.Mutex
	var dailyChains [][]string

	hub := makeRefusedThenFormatHub(t, rt, func(step, userText string, models []string) synthChainOutcome {
		if step == "daily" {
			mu.Lock()
			dailyChains = append(dailyChains, slices.Clone(models))
			mu.Unlock()
			if strings.Contains(userText, bakeryMarker) {
				return synthChainOutcome{refusedThenFormat: true}
			}
			if strings.Contains(userText, kilnMarker) {
				// Fallback answers the kiln unit cleanly while bakery is skipped on refusal.
				outObj := schema.DailyOutput{
					Summary: []schema.Point{},
					Observations: []schema.Observation{{
						Facet:      "workflow",
						Text:       "陶窑装坯前先测湿度",
						Situation:  "陶窑装坯前",
						Choice:     "先测湿度再装坯",
						Domain:     entry.Work,
						Confidence: "high",
						Impact:     schema.ObsImpact{Moment: "every_turn", Action: "装窑检查清单里先核对湿度"},
						Evidence:   []schema.Evidence{{N: 6, Quote: "陶窑装坯前先测湿度"}},
					}},
				}
				rb, _ := json.Marshal(outObj)
				return synthChainOutcome{fallbackAnswered: true, replyJSON: string(rb)}
			}
		}
		return synthChainOutcome{replyJSON: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`}
	})

	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.AdmitAllBelowTokens = 0
	cfg.Graph = false
	cfg.ModelShort = "synth-primary"
	cfg.ModelLong = "synth-primary"
	cfg.ModelFallback = []string{"synth-fallback"}

	c := &Curator{
		Src:     kb,
		Model:   hub,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Workers: 2,
	}

	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("RunDaily returned error (day stuck on modelDown): %v", err)
	}
	if run.Counts["digest_errors"] != 0 {
		t.Fatalf("digest_errors = %d, want 0", run.Counts["digest_errors"])
	}
	if run.Counts["daily_refused_skipped"] != 1 || run.Counts["daily_refused_lines"] != 16 {
		t.Fatalf("refusal skip counts = %v, want daily_refused_skipped=1 daily_refused_lines=16", run.Counts)
	}
	if run.Counts["digested"] == 0 {
		t.Fatalf("digested = 0, want non-zero digested parts: %v", run.Counts)
	}
	var skipped []store.Refusal
	for _, r := range run.Refusals {
		if strings.Contains(r.Reason, bakeryMarker) || strings.Contains(r.Reason, "酸面包") {
			t.Fatalf("refusal record leaked message content: %+v", r)
		}
		if r.Outcome == store.RefusalSkipped {
			skipped = append(skipped, r)
		}
	}
	if len(skipped) != 1 {
		t.Fatalf("skipped refusals = %+v, want exactly 1", skipped)
	}
	if skipped[0].Unit != "chats/synth-bakery" || skipped[0].From != 1 || skipped[0].To != 16 || skipped[0].Reason != "synth-primary: refused; synth-fallback: format" {
		t.Fatalf("skipped refusal = %+v, want chats/synth-bakery 1-16 reason %q", skipped[0], "synth-primary: refused; synth-fallback: format")
	}
	mu.Lock()
	gotChains := slices.Clone(dailyChains)
	mu.Unlock()
	if len(gotChains) == 0 {
		t.Fatal("expected daily model calls")
	}
	for i, ch := range gotChains {
		if !slices.Equal(ch, []string{"synth-primary", "synth-fallback"}) {
			t.Fatalf("daily call[%d] chain = %v, want [synth-primary synth-fallback]", i, ch)
		}
	}
	snap := rt.Stats.Snapshot()
	dc := snap.Days["2026-05-19"]
	if dc == nil || dc.Refusals["daily"] == 0 || dc.RefusedFallbacks["daily"] < 1 {
		t.Fatalf("day refusal stats = %+v, want refusals[daily]>0 and refused_fallbacks[daily]>=1", dc)
	}
}

// TestTriageRefusedThenFormatRecordsAndContinues proves aiTriage records a RefusalWeekly entry
// with per-candidate failure reasons instead of treating refused+format as a generic model error.
func TestTriageRefusedThenFormatRecordsAndContinues(t *testing.T) {
	c := lockedCurator(t)
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	rt := makeStepTestRoute(t, now)
	hub := makeRefusedThenFormatHub(t, rt, func(string, string, []string) synthChainOutcome {
		return synthChainOutcome{refusedThenFormat: true}
	})
	u := &Unit{
		Ref:   "chats/synth-pottery",
		Day:   "2026-12-08",
		Meta:  kbsrc.Meta{ID: "synth-pottery", Name: "Synth Pottery Guild", Kind: "group", Source: "lark"},
		Lines: []norm.Line{{N: 1, Time: "10:00", Speaker: "baker-a", Body: "Kiln shelf inspection log"}},
	}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}}
	run := newRunT()
	down := false
	var why error
	c.aiTriage(context.Background(), hub, u, &d, []string{"baker-a"}, run, &down, &why)
	if down || why != nil {
		t.Fatalf("aiTriage marked model down: down=%v why=%v", down, why)
	}
	if d.Action != triage.DigestOnly {
		t.Fatalf("d.Action = %q, want %q", d.Action, triage.DigestOnly)
	}
	if run.Counts["triage_refused"] != 1 {
		t.Fatalf("triage_refused = %d, want 1", run.Counts["triage_refused"])
	}
	if len(run.Refusals) != 1 || run.Refusals[0].Step != "triage" || run.Refusals[0].Outcome != store.RefusalWeekly ||
		run.Refusals[0].Reason != "synth-primary: refused; synth-fallback: format" {
		t.Fatalf("run.Refusals = %+v", run.Refusals)
	}
}

// TestConsolidateRefusedThenFormatSplitsToStandalone proves Consolidate halves batches on
// refused+format, files the safe item, and moves the single refused item to standalone without error.
func TestConsolidateRefusedThenFormatSplitsToStandalone(t *testing.T) {
	c := lockedCurator(t)
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	rt := makeStepTestRoute(t, now)
	c.Observe(act(entry.Workflow, "Check ceramic kiln vents before firing", "chats/kiln-1", "2026-11-02", "quote-kiln-1"), "t")
	c.Observe(act(entry.Workflow, "Log glaze batch density SYNTH_CONS_REFUSE", "chats/kiln-2", "2026-11-03", "quote-kiln-2"), "t")

	hub := makeRefusedThenFormatHub(t, rt, func(step, userText string, _ []string) synthChainOutcome {
		if step == "consolidate" && strings.Contains(userText, "SYNTH_CONS_REFUSE") {
			return synthChainOutcome{refusedThenFormat: true}
		}
		if step == "consolidate" {
			return synthChainOutcome{
				replyJSON: `{"decisions":[{"item":"a1","action":"new","reason":"kiln","new":{"key":"kiln-vents","type":"check","text":"Check ceramic kiln vents before firing"}}]}`,
			}
		}
		return synthChainOutcome{replyJSON: `{}`}
	})

	run := newRunT()
	if err := c.Consolidate(context.Background(), hub, "2026-11-04", run); err != nil {
		t.Fatalf("Consolidate returned error: %v", err)
	}
	if run.Counts["consolidate_refused"] != 1 {
		t.Fatalf("consolidate_refused = %d, want 1 (refusal skips batch without splitting)", run.Counts["consolidate_refused"])
	}
	if run.Counts["consolidate_errors"] != 0 {
		t.Fatalf("consolidate_errors = %d, want 0", run.Counts["consolidate_errors"])
	}
	if run.Counts["consolidate_standalone"] != 2 {
		t.Fatalf("consolidate_standalone = %d, want 2", run.Counts["consolidate_standalone"])
	}
}

// TestCardsRefusedThenFormatSplitsToStandalone proves both cardCall and cardCallUnlocked split
// refused+format batches and fall back to standalone on the single refused item instead of failing.
func TestCardsRefusedThenFormatSplitsToStandalone(t *testing.T) {
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)

	t.Run("locked_RunCards", func(t *testing.T) {
		c := cardCurator(t)
		cardAct(c, pA, entry.PartFact, "responsibility", "Roasts espresso beans on Tuesdays", "chats/roast-1", "2026-11-02", pA, false)
		cardAct(c, pA, entry.PartFact, "responsibility", "Grinds cardamom pods SYNTH_CARD_REFUSE", "chats/roast-2", "2026-11-03", pA, false)

		rt := makeStepTestRoute(t, now)
		hub := makeRefusedThenFormatHub(t, rt, func(_ string, userText string, _ []string) synthChainOutcome {
			if strings.Contains(userText, "SYNTH_CARD_REFUSE") {
				return synthChainOutcome{refusedThenFormat: true}
			}
			return synthChainOutcome{
				replyJSON: `{"lines":[{"line":"","key":"roast","part":"fact","dim":"responsibility","text":"Roasts espresso beans on Tuesdays","items":["a1"]}],"skip":[],"advice":""}`,
			}
		})
		run := newRunT()
		c.RunCards(context.Background(), hub, "2026-11-08", run)
		if run.Counts["cards_refused"] != 1 {
			t.Fatalf("cards_refused = %d, want 1 (refusal skips batch without splitting)", run.Counts["cards_refused"])
		}
		if run.Counts["cards_errors"] != 0 {
			t.Fatalf("cards_errors = %d, want 0", run.Counts["cards_errors"])
		}
		if run.Counts["cards_people"] != 1 {
			t.Fatalf("cards_people = %d, want 1", run.Counts["cards_people"])
		}
	})

	t.Run("unlocked_cardCallUnlocked", func(t *testing.T) {
		c, _ := newCurator(t, nil, "review")
		c.Cards = PeopleCards{}
		c.St.Lock()
		c.St.S.Contacts[pA] = &entry.Contact{Person: pA, Name: "baker-b", Score: 9, First: "2026-11-01", Last: "2026-11-05"}
		id1 := cardAct(c, pA, entry.PartFact, "responsibility", "Bakes rye loaves on Thursdays", "chats/roast-3", "2026-11-02", pA, false)
		id2 := cardAct(c, pA, entry.PartFact, "responsibility", "Checks yeast jars SYNTH_CARD_REFUSE", "chats/roast-4", "2026-11-03", pA, false)
		c.St.Unlock()

		rt := makeStepTestRoute(t, now)
		hub := makeRefusedThenFormatHub(t, rt, func(_ string, userText string, _ []string) synthChainOutcome {
			if strings.Contains(userText, "SYNTH_CARD_REFUSE") {
				return synthChainOutcome{refusedThenFormat: true}
			}
			return synthChainOutcome{
				replyJSON: `{"lines":[{"line":"","key":"rye","part":"fact","dim":"responsibility","text":"Bakes rye loaves on Thursdays","items":["a1"]}],"skip":[],"advice":""}`,
			}
		})
		run := newRunT()
		if err := c.cardCallUnlocked(context.Background(), hub, pA, []string{pA}, []string{id1, id2}, "2026-11-08", run); err != nil {
			t.Fatalf("cardCallUnlocked returned error: %v", err)
		}
		if run.Counts["cards_refused"] != 1 {
			t.Fatalf("cards_refused = %d, want 1 (refusal skips batch without splitting)", run.Counts["cards_refused"])
		}
	})
}

// TestMergeRefusedThenFormatSkipsGroupAndContinues proves mergeClasses skips a refused+format batch
// and continues processing remaining batches in the same wave instead of returning waveErr.
func TestMergeRefusedThenFormatSkipsGroupAndContinues(t *testing.T) {
	c := lockedCurator(t)
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	c.create(&entry.Entry{Facet: entry.Interaction, Grain: entry.Class, Type: "garden", Text: "Water fern roots before misting leaves", Status: entry.Stable}, "t")
	c.create(&entry.Entry{Facet: entry.Interaction, Grain: entry.Class, Type: "garden", Text: "Shade fern pots during midday heat", Status: entry.Stable}, "t")
	c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: "kiln", Text: "Stack stoneware bowls with spacer rings", Status: entry.Stable}, "t")
	c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: "kiln", Text: "Cool brick kiln overnight before unloading", Status: entry.Stable}, "t")

	rt := makeStepTestRoute(t, now)
	var mu sync.Mutex
	var seenFacets []string
	hub := makeRefusedThenFormatHub(t, rt, func(_ string, userText string, _ []string) synthChainOutcome {
		var in struct {
			Facet string `json:"facet"`
		}
		_ = json.Unmarshal([]byte(userText), &in)
		mu.Lock()
		seenFacets = append(seenFacets, in.Facet)
		mu.Unlock()
		if in.Facet == string(entry.Interaction) {
			return synthChainOutcome{refusedThenFormat: true}
		}
		return synthChainOutcome{replyJSON: `{"kinds":[]}`}
	})

	run := newRunT()
	if err := c.mergeClasses(context.Background(), hub, run); err != nil {
		t.Fatalf("mergeClasses aborted on refused+format: %v", err)
	}
	if run.Counts["merge_refused"] != 1 || run.Counts["merge_calls"] != 1 {
		t.Fatalf("merge counts = %v, want merge_refused=1 merge_calls=1", run.Counts)
	}
	mu.Lock()
	gotFacets := slices.Clone(seenFacets)
	mu.Unlock()
	if !slices.Contains(gotFacets, string(entry.Workflow)) {
		t.Fatalf("workflow batch was not processed after interaction refusal: seen=%v", gotFacets)
	}
}

// TestMergeChunkedLargeGroupRefusedDoesNotFreezeGroupSig proves that when a large non-People merge
// group is split into multiple chunks (> mergeBatch=80) and an earlier chunk is skipped on refusal
// (either mixed refused+format or pure single-candidate refusal, within the same wave or across
// waves), succeeding on the final chunk never writes MergeGroupSigs for the group, so the next
// weekly pass retries the group instead of freezing it.
func TestMergeChunkedLargeGroupRefusedDoesNotFreezeGroupSig(t *testing.T) {
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	cases := []struct {
		name        string
		groupType   string
		groupKey    string
		count       int
		fallback    []string
		wantChunks  int
		seedOldSig  bool
		firstMarker string
	}{
		{
			name:        "refused_then_format_same_wave",
			groupType:   "greenhouse",
			groupKey:    "workflow:greenhouse",
			count:       170,
			fallback:    []string{"synth-fallback"},
			wantChunks:  3,
			seedOldSig:  true,
			firstMarker: "valve #001",
		},
		{
			name:        "pure_refusal_cross_wave",
			groupType:   "orchard",
			groupKey:    "workflow:orchard",
			count:       410,
			fallback:    nil,
			wantChunks:  6,
			seedOldSig:  false,
			firstMarker: "graft #001",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := lockedCurator(t)
			for i := 1; i <= tc.count; i++ {
				id := fmt.Sprintf("e-lg-%03d", i)
				label := fmt.Sprintf("valve #%03d", i)
				if tc.groupType == "orchard" {
					label = fmt.Sprintf("graft #%03d", i)
				}
				c.St.S.Entries[id] = &entry.Entry{
					ID:       id,
					Facet:    entry.Workflow,
					Grain:    entry.Class,
					Type:     tc.groupType,
					Text:     fmt.Sprintf("Inspect %s before morning irrigation", label),
					Status:   entry.Stable,
					Origin:   entry.Behavior,
					Count:    2,
					First:    "2026-11-01",
					Last:     "2026-11-10",
					Updated:  "2026-11-10T00:00:00Z",
					Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/garden", Day: "2026-11-01", N: i, Who: entry.WhoSelf, Quote: "check " + label}},
				}
			}
			if tc.seedOldSig {
				c.St.S.MergeGroupSigs = map[string]string{tc.groupKey: "stale-prior-sig"}
			}

			rt1 := &model.Route{
				Short:    "synth-primary",
				Long:     "synth-primary",
				Fallback: tc.fallback,
				Stats:    model.OpenStats(t.TempDir(), now),
				Now:      func() time.Time { return now },
			}
			hub1 := makeRefusedThenFormatHub(t, rt1, func(_ string, userText string, _ []string) synthChainOutcome {
				if strings.Contains(userText, tc.firstMarker) {
					return synthChainOutcome{refusedThenFormat: true}
				}
				return synthChainOutcome{replyJSON: `{"kinds":[]}`}
			})
			run1 := newRunT()
			if err := c.mergeClasses(context.Background(), hub1, run1); err != nil {
				t.Fatalf("run1 mergeClasses error: %v", err)
			}
			if run1.Counts["merge_refused"] != 1 || run1.Counts["merge_calls"] != tc.wantChunks-1 {
				t.Fatalf("run1 counts = %v, want merge_refused=1 merge_calls=%d", run1.Counts, tc.wantChunks-1)
			}
			if sig := c.St.S.MergeGroupSigs[tc.groupKey]; sig != "" {
				t.Fatalf("run1 wrote MergeGroupSigs[%q] = %q despite refused chunk #0, want empty", tc.groupKey, sig)
			}

			// Run 2 on unchanged state with an answering model MUST re-send all chunks of the group.
			rt2 := &model.Route{
				Short:    "synth-primary",
				Long:     "synth-primary",
				Fallback: tc.fallback,
				Stats:    model.OpenStats(t.TempDir(), now),
				Now:      func() time.Time { return now },
			}
			var run2Calls int
			var sawRefusedChunk bool
			var mu sync.Mutex
			hub2 := makeRefusedThenFormatHub(t, rt2, func(_ string, userText string, _ []string) synthChainOutcome {
				mu.Lock()
				run2Calls++
				if strings.Contains(userText, tc.firstMarker) {
					sawRefusedChunk = true
				}
				mu.Unlock()
				return synthChainOutcome{replyJSON: `{"kinds":[]}`}
			})
			run2 := newRunT()
			if err := c.mergeClasses(context.Background(), hub2, run2); err != nil {
				t.Fatalf("run2 mergeClasses error: %v", err)
			}
			if run2.Counts["merge_groups_skipped"] != 0 {
				t.Fatalf("run2 merge_groups_skipped = %d, want 0", run2.Counts["merge_groups_skipped"])
			}
			if run2Calls != tc.wantChunks || run2.Counts["merge_calls"] != tc.wantChunks {
				t.Fatalf("run2 calls=%d merge_calls=%d, want %d", run2Calls, run2.Counts["merge_calls"], tc.wantChunks)
			}
			if !sawRefusedChunk {
				t.Fatalf("run2 model inputs never contained previously refused chunk marker %q", tc.firstMarker)
			}
			if c.St.S.MergeGroupSigs[tc.groupKey] == "" {
				t.Fatalf("run2 did not persist MergeGroupSigs[%q] after all chunks succeeded", tc.groupKey)
			}

			// Run 3 on unchanged state after a clean run MUST hit MergeGroupSigs with 0 calls.
			run3 := newRunT()
			if err := c.mergeClasses(context.Background(), hub2, run3); err != nil {
				t.Fatalf("run3 mergeClasses error: %v", err)
			}
			if run3.Counts["merge_groups_skipped"] != 1 || run3.Counts["merge_calls"] != 0 {
				t.Fatalf("run3 counts = %v, want merge_groups_skipped=1 merge_calls=0", run3.Counts)
			}
		})
	}
}

// TestAbstractRefusedThenFormatSkipsFacetAndContinues proves liftAbstracts skips a refused+format
// facet and continues to the next facet instead of aborting.
func TestAbstractRefusedThenFormatSkipsFacetAndContinues(t *testing.T) {
	c := lockedCurator(t)
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	for i := 1; i <= 3; i++ {
		c.create(&entry.Entry{Facet: entry.Interaction, Grain: entry.Class, Type: "garden", Text: fmt.Sprintf("Greenhouse misting note %d", i), Status: entry.Stable}, "t")
		c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: "kiln", Text: fmt.Sprintf("Pottery firing step %d", i), Status: entry.Stable}, "t")
	}

	rt := makeStepTestRoute(t, now)
	var seenFacets []string
	hub := makeRefusedThenFormatHub(t, rt, func(_ string, userText string, _ []string) synthChainOutcome {
		var in struct {
			Facet string `json:"facet"`
		}
		_ = json.Unmarshal([]byte(userText), &in)
		seenFacets = append(seenFacets, in.Facet)
		if in.Facet == string(entry.Interaction) {
			return synthChainOutcome{refusedThenFormat: true}
		}
		return synthChainOutcome{replyJSON: `{"abstracts":[]}`}
	})

	run := newRunT()
	if err := c.liftAbstracts(context.Background(), hub, run); err != nil {
		t.Fatalf("liftAbstracts aborted on refused+format: %v", err)
	}
	if run.Counts["abstract_refused"] != 1 || run.Counts["abstract_calls"] != 1 {
		t.Fatalf("abstract counts = %v, want abstract_refused=1 abstract_calls=1", run.Counts)
	}
	if !slices.Contains(seenFacets, string(entry.Workflow)) {
		t.Fatalf("workflow facet skipped after interaction refusal: seen=%v", seenFacets)
	}
}

// TestReviewPureRefusedThenFormatSkipsAndReturnsNil proves reviewPure treats refused+format as a
// skipped refusal (refused=1, err=nil) instead of aborting the review stage.
func TestReviewPureRefusedThenFormatSkipsAndReturnsNil(t *testing.T) {
	c := lockedCurator(t)
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	rt := makeStepTestRoute(t, now)
	hub := makeRefusedThenFormatHub(t, rt, func(string, string, []string) synthChainOutcome {
		return synthChainOutcome{refusedThenFormat: true}
	})
	got, calls, refused, err := c.reviewPure(context.Background(), hub, `{"entries":[]}`)
	if err != nil {
		t.Fatalf("reviewPure returned error on refused+format: %v", err)
	}
	if calls != 0 || refused != 1 || len(got) != 0 {
		t.Fatalf("reviewPure = (len=%d, calls=%d, refused=%d), want (0, 0, 1)", len(got), calls, refused)
	}
}

// TestSeedSensitiveRefusedThenFormatAbortsImport pins the conservative safety invariant: when
// seed_sensitive fails with a refusal (single candidate or refused+format chain), ImportSeeds
// aborts and imports zero entries.
func TestSeedSensitiveRefusedThenFormatAbortsImport(t *testing.T) {
	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	seedDoc := SeedFormat{
		Source: "notes",
		Items: []SeedItem{
			{ID: "s1", Kind: "fact", Text: "Greenhouse cedar benches need linseed oil each autumn", Confirmed: "2026-03-01"},
		},
	}

	t.Run("refused_then_format_chain_aborts_with_ErrRefused", func(t *testing.T) {
		rt := makeStepTestRoute(t, now)
		hub := makeRefusedThenFormatHub(t, rt, func(string, string, []string) synthChainOutcome {
			return synthChainOutcome{refusedThenFormat: true}
		})
		c, _ := newCurator(t, hub, "review")
		_, err := c.ImportSeeds(context.Background(), seedDoc, true, 0)
		if err == nil {
			t.Fatal("ImportSeeds succeeded despite refusal, want error")
		}
		if !errors.Is(err, model.ErrRefused) {
			t.Fatalf("errors.Is(err, model.ErrRefused) = false, got %v", err)
		}
		if !strings.Contains(err.Error(), "nothing imported") {
			t.Fatalf("err = %q, want 'nothing imported'", err.Error())
		}
		if len(c.St.S.Entries) != 0 {
			t.Fatalf("imported %d entries despite refusal, want 0", len(c.St.S.Entries))
		}
	})

	t.Run("single_candidate_refused_aborts_with_ErrRefused", func(t *testing.T) {
		rt := &model.Route{
			Short: "claude-haiku-5-5",
			Long:  "claude-sonnet-5-5",
			Stats: model.OpenStats(t.TempDir(), now),
			Now:   func() time.Time { return now },
		}
		hub := makeRefusedThenFormatHub(t, rt, func(string, string, []string) synthChainOutcome {
			return synthChainOutcome{refusedThenFormat: true}
		})
		c, _ := newCurator(t, hub, "review")
		_, err := c.ImportSeeds(context.Background(), seedDoc, true, 0)
		if err == nil {
			t.Fatal("ImportSeeds succeeded despite single-candidate refusal, want error")
		}
		if !errors.Is(err, model.ErrRefused) {
			t.Fatalf("errors.Is(err, model.ErrRefused) = false, got %v", err)
		}
		if len(c.St.S.Entries) != 0 {
			t.Fatalf("imported %d entries despite refusal, want 0", len(c.St.S.Entries))
		}
	})
}
