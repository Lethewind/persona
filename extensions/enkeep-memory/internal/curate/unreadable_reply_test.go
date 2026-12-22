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
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// All fixtures in this file use fictional orchard, bakery, pottery kiln, and greenhouse scenarios.

type unreadableReplyMode string

const (
	modeTruncatedEmpty    unreadableReplyMode = "truncated_empty"
	modeTruncatedFragment unreadableReplyMode = "truncated_fragment"
	modeValidJSONBadType  unreadableReplyMode = "valid_json_bad_type"
)

func makeUnreadableHub(rt *model.Route, decide func(step, userText string, models []string) (mode unreadableReplyMode, replyJSON string)) model.Hub {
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
			mode, replyJSON := decide(p.Label, userText, p.Models)
			switch mode {
			case modeTruncatedEmpty:
				data, _ := json.Marshal(wire.ModelInvalidOutput{
					Problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
					Text:    "",
				})
				return &ext.Error{
					Code:    wire.ModelErrorCodeInvalidOutput,
					Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)",
					Data:    data,
				}
			case modeTruncatedFragment:
				data, _ := json.Marshal(wire.ModelInvalidOutput{
					Problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
					Text:    `{"summary":[{"text":"Preheat the stone hearth before loading rye`,
				})
				return &ext.Error{
					Code:    wire.ModelErrorCodeInvalidOutput,
					Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)",
					Data:    data,
				}
			case modeValidJSONBadType:
				data, _ := json.Marshal(wire.ModelInvalidOutput{
					Problem: "$.observations: expected array",
					Text:    `{"observations":"not-an-array","summary":[]}`,
				})
				return &ext.Error{
					Code:    wire.ModelErrorCodeInvalidOutput,
					Message: "model.complete: $.observations: expected array",
					Data:    data,
				}
			}
			cand := "synth-primary"
			if len(p.Models) > 0 {
				cand = p.Models[0]
			}
			res := struct {
				wire.ModelCompleteResult
				Candidate string `json:"candidate,omitempty"`
			}{
				ModelCompleteResult: wire.ModelCompleteResult{
					Text:       replyJSON,
					JSON:       json.RawMessage(replyJSON),
					Model:      cand,
					StopReason: "end_turn",
				},
				Candidate: cand,
			}
			rb, _ := json.Marshal(res)
			return json.Unmarshal(rb, out)
		},
	}
}

func refusalToMap(t *testing.T, r store.Refusal) map[string]any {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal refusal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal refusal: %v", err)
	}
	return m
}

func makeSyntheticOrchardChat(id, name string, dayBase time.Time) (wire.KBEntry, wire.KBDetail) {
	meta, _ := json.Marshal(map[string]any{"id": id, "source": "persona", "kind": "assistant", "name": name, "mine": true})
	return wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: dayBase, Source: "persona", Extra: "assistant"},
		wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
}

// TestDailyUnreadableRepliesNeverMarkedDoneSplitAndRecover verifies that truncated empty text,
// non-JSON truncated fragments, and valid JSON objects with mismatched field types all trigger
// binary split in daily digestion, never write Done for unreadable leaves, keep refusal counters
// untouched, record content-free unreadable entries, render a separate report section, and
// recover only the skipped leaf on a subsequent forced rerun.
func TestDailyUnreadableRepliesNeverMarkedDoneSplitAndRecover(t *testing.T) {
	const day = "2026-06-02"
	const leafMarker = "SYNTH_RYE_TRUNC_14"

	modes := []unreadableReplyMode{
		modeTruncatedEmpty,
		modeTruncatedFragment,
		modeValidJSONBadType,
	}

	for _, mode := range modes {
		t.Run(string(mode), func(t *testing.T) {
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			dayBase := time.Date(2026, 6, 2, 9, 0, 0, 0, time.UTC)
			eBakery, dBakery := makeSyntheticOrchardChat("synth-bakery", "Synth Rye Bakery", dayBase)
			msgs := make([]wire.KBDayMessage, 16)
			for i := 0; i < 16; i++ {
				n := i + 1
				switch {
				case n == 14:
					msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("09:%02d 我: 酸面团进石窑前先核对蒸汽表 %s。", i, leafMarker)}
				case n%2 == 1:
					msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("09:%02d 我: 第 %d 批面团室温发酵。", i, n)}
				default:
					msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("09:%02d 助手: 已记下第 %d 批发酵时间。", i, n)}
				}
			}
			kb := &synthBackfillKB{
				day:     day,
				entries: []wire.KBEntry{eBakery},
				details: map[string]wire.KBDetail{"chats/synth-bakery": dBakery},
				days:    map[string]wire.KBDayResult{"synth-bakery@" + day: {Day: day, Messages: msgs}},
			}

			now := time.Date(2026, 6, 3, 3, 0, 0, 0, time.UTC)
			rt := &model.Route{
				Short: "synth-primary",
				Long:  "synth-primary",
				Stats: model.OpenStats(dir, now),
				Now:   func() time.Time { return now },
			}
			rt.Stats.Loc = time.UTC

			allowLeaf := false
			var mu sync.Mutex
			var rerunLines [][]int

			hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
				if step != "daily" {
					return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
				}
				var in schema.DailyInput
				_ = json.Unmarshal([]byte(userText), &in)
				ns := make([]int, len(in.Lines))
				for i, l := range in.Lines {
					ns[i] = l.N
				}
				mu.Lock()
				recovering := allowLeaf
				if recovering {
					rerunLines = append(rerunLines, ns)
				}
				mu.Unlock()
				if strings.Contains(userText, leafMarker) {
					if !recovering {
						return mode, ""
					}
					outObj := schema.DailyOutput{
						Observations: []schema.Observation{{
							Facet:      "workflow",
							Text:       "酸面团进石窑前先核对蒸汽表",
							Situation:  "酸面团进石窑前",
							Choice:     "先核对蒸汽表再入炉",
							Domain:     entry.Work,
							Confidence: "high",
							Impact:     schema.ObsImpact{Moment: "every_turn", Action: "装炉前检查蒸汽表"},
							Evidence:   []schema.Evidence{{N: 14, Quote: "酸面团进石窑前先核对蒸汽表"}},
						}},
					}
					rb, _ := json.Marshal(outObj)
					return "", string(rb)
				}
				return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
			})

			cfg := Defaults()
			cfg.Mode = "shadow"
			cfg.Language = "zh-Hans"
			cfg.AdmitAllBelowTokens = 0
			cfg.Graph = false
			cfg.ModelShort = "synth-primary"
			cfg.ModelLong = "synth-primary"

			c := &Curator{
				Src:     kb,
				Model:   hub,
				St:      st,
				Cfg:     cfg,
				Loc:     time.UTC,
				Now:     func() time.Time { return now },
				Live:    &Live{},
				Workers: 1,
			}

			run, err := c.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("RunDaily returned error (day stuck): %v", err)
			}
			if run.Counts["digest_errors"] != 0 || run.Counts["answer_unparsed"] != 0 {
				t.Fatalf("unexpected error/unparsed counts: %v", run.Counts)
			}
			if run.Counts["daily_refused"] != 0 || run.Counts["daily_refused_skipped"] != 0 || run.Counts["daily_refused_lines"] != 0 {
				t.Fatalf("unreadable reply polluted refusal counts: %v", run.Counts)
			}
			if run.Counts["digested"] != 2 {
				t.Fatalf("digested = %d, want 2 (1-8 and 9-12)", run.Counts["digested"])
			}
			if run.Counts["daily_split_calls"] != 5 {
				t.Fatalf("daily_split_calls = %d, want 5 (1-16, 1-8, 9-16, 9-12, 13-16)", run.Counts["daily_split_calls"])
			}

			// Verify 3 unreadable records: 1-16 split, 9-16 split, 13-16 skipped, all with cause="unreadable" and zero message text.
			if len(run.Refusals) != 3 {
				t.Fatalf("len(run.Refusals) = %d, want 3: %+v", len(run.Refusals), run.Refusals)
			}
			wantRanges := [][2]int{{1, 16}, {9, 16}, {13, 16}}
			wantOutcomes := []string{store.RefusalSplit, store.RefusalSplit, store.RefusalSkipped}
			for i, r := range run.Refusals {
				if r.From != wantRanges[i][0] || r.To != wantRanges[i][1] || r.Outcome != wantOutcomes[i] {
					t.Fatalf("Refusals[%d] = (%d-%d %s), want (%d-%d %s)", i, r.From, r.To, r.Outcome, wantRanges[i][0], wantRanges[i][1], wantOutcomes[i])
				}
				if strings.Contains(r.Reason, leafMarker) || strings.Contains(r.Reason, "酸面团") {
					t.Fatalf("unreadable record leaked message text: %+v", r)
				}
				m := refusalToMap(t, r)
				if m["cause"] != "unreadable" {
					t.Fatalf("Refusals[%d] JSON cause = %v, want %q", i, m["cause"], "unreadable")
				}
			}

			// Verify Done records exist ONLY for 1-8 and 9-12, NEVER for 13-16 or 1-16.
			var doneParts []string
			if err := c.St.RangeDone(func(d *store.Done) error {
				if d != nil && d.Step == "daily" && d.Day == day {
					doneParts = append(doneParts, d.Part)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			slices.Sort(doneParts)
			if !slices.Equal(doneParts, []string{"1-8", "9-12"}) {
				t.Fatalf("daily Done parts = %v, want [1-8 9-12] (unreadable leaf 13-16 must not be marked Done)", doneParts)
			}

			// Report must separate unreadable from refusals.
			if !strings.Contains(run.Report, "## 回复截断或不可解析") {
				t.Fatalf("report missing unreadable section:\n%s", run.Report)
			}
			if !strings.Contains(run.Report, "跳过 1 批（摘要没读 4 行）") {
				t.Fatalf("report missing unreadable skipped summary:\n%s", run.Report)
			}
			if strings.Contains(run.Report, "## 模型拒答") {
				t.Fatalf("report wrongly showed refusal section for unreadable-only run:\n%s", run.Report)
			}

			// Forced rerun recovers ONLY leaf 13-16 (1 call); siblings 1-8 and 9-12 replay with 0 calls.
			mu.Lock()
			allowLeaf = true
			mu.Unlock()
			if _, err := c.QueueRerun(day, day, "2026-06-03", true); err != nil {
				t.Fatalf("QueueRerun force: %v", err)
			}
			rerun, err := c.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("forced rerun RunDaily: %v", err)
			}
			mu.Lock()
			gotRerun := slices.Clone(rerunLines)
			mu.Unlock()
			if len(gotRerun) != 1 || !slices.Equal(gotRerun[0], []int{13, 14, 15, 16}) {
				t.Fatalf("forced rerun calls = %v, want single call [[13 14 15 16]]", gotRerun)
			}
			if rerun.Counts["digest_replayed"] != 2 || rerun.Counts["digested"] != 1 {
				t.Fatalf("forced rerun counts = %v, want digest_replayed=2 digested=1", rerun.Counts)
			}
		})
	}
}

// TestDailyRefusalRecordsAndCountsPreserved pins that on a refusal-only day, refusal records omit
// "cause" in JSON, every existing counter key and value is preserved with daily_split_calls as the
// sole added key, and the refusal report section and live snapshot remain unchanged.
func TestDailyRefusalRecordsAndCountsPreserved(t *testing.T) {
	const day = "2026-06-04"
	const marker = "SYNTH_REFUSAL_INVARIANT_6"

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBase := time.Date(2026, 6, 4, 9, 0, 0, 0, time.UTC)
	eKiln, dKiln := makeSyntheticOrchardChat("synth-kiln", "Synth Brick Kiln", dayBase)
	msgs := make([]wire.KBDayMessage, 8)
	for i := 0; i < 8; i++ {
		n := i + 1
		if n == 6 {
			msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 我: 装窑前确认釉料浓度 %s。", i, marker)}
		} else if n%2 == 1 {
			msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 我: 第 %d 层留出排烟通道。", i, n)}
		} else {
			msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 助手: 已记录第 %d 层排法。", i, n)}
		}
	}
	kb := &synthBackfillKB{
		day:     day,
		entries: []wire.KBEntry{eKiln},
		details: map[string]wire.KBDetail{"chats/synth-kiln": dKiln},
		days:    map[string]wire.KBDayResult{"synth-kiln@" + day: {Day: day, Messages: msgs}},
	}
	now := time.Date(2026, 6, 5, 3, 0, 0, 0, time.UTC)
	rt := &model.Route{
		Short: "synth-primary",
		Long:  "synth-primary",
		Stats: model.OpenStats(dir, now),
		Now:   func() time.Time { return now },
	}
	hub := makeRefusedThenFormatHub(t, rt, func(step, userText string, _ []string) synthChainOutcome {
		if step == "daily" && strings.Contains(userText, marker) {
			return synthChainOutcome{refusedThenFormat: true}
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

	c := &Curator{
		Src:   kb,
		Model: hub,
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &Live{},
	}
	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	wantCounts := map[string]int{
		"commitments_due_soon":         0,
		"commitments_possibly_overdue": 0,
		"daily_refused":                1,
		"daily_refused_lines":          8,
		"daily_refused_skipped":        1,
		"daily_split_calls":            1,
		"exit_effective":               0,
		"exit_files_written":           3,
		"exit_rejected":                0,
		"exit_rewritten":               0,
		"model_calls":                  0,
		"profile_covered":              0,
		"profile_sources":              0,
		"signal_corrections":           0,
		"signal_digs":                  0,
		"signal_fold_bytes":            0,
		"signal_mined":                 0,
		"signal_new_entries":           0,
		"signal_recurrences":           0,
		"signal_segment_bytes":         0,
		"signal_user_msgs":             0,
		"triage_include":               1,
	}
	if len(run.Counts) != len(wantCounts) {
		t.Fatalf("run.Counts keys mismatch:\ngot:  %v\nwant: %v", run.Counts, wantCounts)
	}
	for k, wantV := range wantCounts {
		if gotV, ok := run.Counts[k]; !ok || gotV != wantV {
			t.Fatalf("run.Counts[%q] = (%d, present=%v), want %d (all=%v)", k, gotV, ok, wantV, run.Counts)
		}
	}
	if len(run.Refusals) != 1 {
		t.Fatalf("len(run.Refusals) = %d, want 1", len(run.Refusals))
	}
	for i, r := range run.Refusals {
		m := refusalToMap(t, r)
		if _, hasCause := m["cause"]; hasCause {
			t.Fatalf("Refusals[%d] must omit \"cause\" for refusal invariance, got %v", i, m)
		}
		if m["reason"] != "ai: the model declined to answer" {
			t.Fatalf("Refusals[%d] reason = %v, want %q", i, m["reason"], "ai: the model declined to answer")
		}
	}
	if !strings.Contains(run.Report, "## 模型拒答") || strings.Contains(run.Report, "## 回复截断或不可解析") {
		t.Fatalf("refusal-only report section mismatch:\n%s", run.Report)
	}
	if snap := c.Live.Snapshot(); snap == nil || snap.Daily == nil || snap.Daily.Skipped != 8 {
		t.Fatalf("snapshot daily skipped mismatch: %+v", snap)
	}
}

// TestWeeklyClusterMergeTypeMismatchFallsBackDeterministically pins the weekly.go:1021 fix:
// when the model returns a valid JSON object whose field types fail json.Unmarshal into
// schema.WeeklyOutput, consolidateItemsUnlocked must record the parse error and run
// deterministicMerges instead of silently dropping merges.
func TestWeeklyClusterMergeTypeMismatchFallsBackDeterministically(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 8, 4, 0, 0, 0, time.UTC)
	st.S.Items = map[string]*store.Item{
		"it-orchard-1": {
			ID:       "it-orchard-1",
			Class:    store.Fact,
			Claim:    "Prune apple tree water sprouts in late winter before buds swell",
			Status:   "candidate",
			Days:     []string{"2026-06-02"},
			Weeks:    []string{"2026-W23"},
			Sources:  2,
			Evidence: []store.Evidence{{Chat: "chats/orchard-a", Day: "2026-06-02", N: 1, Quote: "prune water sprouts"}, {Chat: "chats/orchard-b", Day: "2026-06-02", N: 2, Quote: "late winter pruning"}},
		},
		"it-orchard-2": {
			ID:       "it-orchard-2",
			Class:    store.Fact,
			Claim:    "Prune apple tree water sprouts in late winter before buds swell",
			Status:   "candidate",
			Days:     []string{"2026-06-03"},
			Weeks:    []string{"2026-W23"},
			Sources:  1,
			Evidence: []store.Evidence{{Chat: "chats/orchard-c", Day: "2026-06-03", N: 3, Quote: "prune sprouts late winter"}},
		},
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	rt := &model.Route{
		Short: "synth-primary",
		Long:  "synth-primary",
		Stats: model.OpenStats(dir, now),
		Now:   func() time.Time { return now },
	}
	// Valid JSON object whose "merges" field has wrong type (string instead of array): passes
	// fromInvalidOutput's JSON-object check (merr == nil) and fails json.Unmarshal into WeeklyOutput.
	hub := model.Hub{
		Route: rt,
		TestCall: func(_ context.Context, _, out any) error {
			data, _ := json.Marshal(wire.ModelInvalidOutput{
				Problem: "$.merges: expected array",
				Text:    `{"merges":"not-an-array","conflicts":[]}`,
			})
			return &ext.Error{
				Code:    wire.ModelErrorCodeInvalidOutput,
				Message: "model.complete: $.merges: expected array",
				Data:    data,
			}
		},
	}

	cfg := Defaults()
	cfg.Language = "en"
	c := &Curator{
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Model: hub,
	}
	run := newRunT()
	days := []string{"2026-06-01", "2026-06-02", "2026-06-03", "2026-06-04", "2026-06-05", "2026-06-06", "2026-06-07"}
	if err := c.consolidateItemsUnlocked(context.Background(), hub, "2026-W23", days, run, false); err != nil {
		t.Fatalf("consolidateItemsUnlocked: %v", err)
	}
	if run.Counts["merged"] != 1 {
		t.Fatalf("run.Counts[merged] = %d, want 1 (deterministicMerges fallback must run on JSON type mismatch)", run.Counts["merged"])
	}
	relItems, err := st.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	defer relItems()
	if st.S.Items["it-orchard-2"].Status != "merged" || st.S.Items["it-orchard-2"].MergedInto != "it-orchard-1" {
		t.Fatalf("duplicate item not deterministically merged: %+v", st.S.Items["it-orchard-2"])
	}
	if !slices.ContainsFunc(run.Notes, func(s string) bool { return strings.Contains(s, "周级合并：模型出错") }) {
		t.Fatalf("run.Notes missing weekly merge error note: %v", run.Notes)
	}
	var weeklyDone int
	if err := st.RangeDone(func(d *store.Done) error {
		if d != nil && d.Step == "weekly" {
			weeklyDone++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if weeklyDone != 0 {
		t.Fatalf("weekly Done count = %d, want 0 (unparseable reply must not be marked Done)", weeklyDone)
	}
}

// TestOtherCurateStepsHandleUnreadableOutput verifies every other curate step against truncated
// unreadable replies: triage/merge/abstract/review skip without aborting or advancing signatures,
// consolidate/cards halve and leave unreadable single items pending (not standalone), and
// seed_sensitive still aborts import.
func TestOtherCurateStepsHandleUnreadableOutput(t *testing.T) {
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)

	t.Run("triage_records_unreadable_without_refusal_count", func(t *testing.T) {
		c := lockedCurator(t)
		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(string, string, []string) (unreadableReplyMode, string) {
			return modeTruncatedEmpty, ""
		})
		u := &Unit{
			Ref:   "chats/synth-greenhouse",
			Day:   "2026-06-08",
			Meta:  kbsrc.Meta{ID: "synth-greenhouse", Name: "Synth Greenhouse", Kind: "group", Source: "lark"},
			Lines: []norm.Line{{N: 1, Time: "09:00", Speaker: "gardener-a", Body: "Vent roof panels at noon"}},
		}
		d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true}}
		run := newRunT()
		down := false
		var why error
		c.aiTriage(context.Background(), hub, u, &d, []string{"gardener-a"}, run, &down, &why)
		if down || why != nil {
			t.Fatalf("aiTriage marked model down: down=%v why=%v", down, why)
		}
		if d.Action != triage.DigestOnly {
			t.Fatalf("d.Action = %q, want %q", d.Action, triage.DigestOnly)
		}
		if run.Counts["triage_refused"] != 0 {
			t.Fatalf("triage_refused = %d, want 0", run.Counts["triage_refused"])
		}
		if len(run.Refusals) != 1 || run.Refusals[0].Step != "triage" || run.Refusals[0].Outcome != store.RefusalWeekly {
			t.Fatalf("run.Refusals = %+v, want 1 triage weekly record", run.Refusals)
		}
		if m := refusalToMap(t, run.Refusals[0]); m["cause"] != "unreadable" {
			t.Fatalf("triage record cause = %v, want unreadable", m["cause"])
		}
	})

	t.Run("consolidate_splits_unreadable_leaves_single_item_pending", func(t *testing.T) {
		c := lockedCurator(t)
		goodID := c.Observe(act(entry.Workflow, "Check cedar mulch depth before frost", "chats/orchard-1", "2026-06-02", "quote-1"), "t")
		badID := c.Observe(act(entry.Workflow, "Inspect graft tape SYNTH_CONS_UNREAD", "chats/orchard-2", "2026-06-03", "quote-2"), "t")

		allowBad := false
		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
			if step == "consolidate" && strings.Contains(userText, "SYNTH_CONS_UNREAD") && !allowBad {
				return modeTruncatedFragment, ""
			}
			if step == "consolidate" && strings.Contains(userText, "SYNTH_CONS_UNREAD") {
				return "", `{"decisions":[{"item":"a1","action":"new","reason":"orchard","new":{"key":"graft-tape","type":"check","text":"Inspect graft tape before spring sap rise"}}]}`
			}
			if step == "consolidate" {
				return "", `{"decisions":[{"item":"a1","action":"new","reason":"orchard","new":{"key":"mulch-depth","type":"check","text":"Check cedar mulch depth before frost"}}]}`
			}
			return "", `{}`
		})
		run := newRunT()
		if err := c.Consolidate(context.Background(), hub, "2026-06-04", run); err != nil {
			t.Fatalf("Consolidate returned error on unreadable: %v", err)
		}
		if run.Counts["consolidate_refused"] != 0 {
			t.Fatalf("consolidate_refused = %d, want 0", run.Counts["consolidate_refused"])
		}
		if run.Counts["consolidate_errors"] != 0 || run.Counts["consolidate_standalone"] != 0 ||
			run.Counts["consolidate_unreadable"] != 2 || run.Counts["consolidate_unreadable_pending"] != 1 {
			t.Fatalf("consolidate counts = %v, want errors=0 standalone=0 unreadable=2 pending=1", run.Counts)
		}
		rep := c.dailyReport("2026-06-04", run, store.Funnel{})
		if !strings.Contains(rep, "整理留待下轮：1 条因模型回复截断或不可解析未归档，将在下一轮重试。") {
			t.Fatalf("dailyReport missing unreadable pending line:\n%s", rep)
		}
		if strings.Contains(rep, "SYNTH_CONS_UNREAD") {
			t.Fatalf("dailyReport leaked pending item text:\n%s", rep)
		}
		if good := c.St.S.Entries[goodID]; good == nil || good.Parent == "" {
			t.Fatalf("good entry was not filed: %+v", good)
		}
		bad := c.St.S.Entries[badID]
		if bad == nil || !bad.Live() || bad.Parent != "" || slices.Contains(bad.Flags, flagStandalone) {
			t.Fatalf("unreadable single item must stay pending without flagStandalone, got %+v", bad)
		}

		// Next pass when model answers cleanly must file the previously unreadable item and omit the pending notice.
		allowBad = true
		run2 := newRunT()
		if err := c.Consolidate(context.Background(), hub, "2026-06-05", run2); err != nil {
			t.Fatalf("second Consolidate: %v", err)
		}
		if rep2 := c.dailyReport("2026-06-05", run2, store.Funnel{}); strings.Contains(rep2, "整理留待下轮") {
			t.Fatalf("clean dailyReport unexpectedly contained pending notice:\n%s", rep2)
		}
		if badAfter := c.St.S.Entries[badID]; badAfter == nil || badAfter.Parent == "" {
			t.Fatalf("pending unreadable item was not filed on next pass: %+v", badAfter)
		}
	})

	t.Run("consolidate_streaming_splits_unreadable_leaves_single_item_pending", func(t *testing.T) {
		c := lockedCurator(t)
		goodID := c.Observe(act(entry.Workflow, "Check greenhouse vent latch before wind", "chats/gh-1", "2026-06-02", "quote-g1"), "t")
		badID := c.Observe(act(entry.Workflow, "Grease potting wheel SYNTH_STREAM_UNREAD", "chats/gh-2", "2026-06-03", "quote-g2"), "t")

		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
			if step == "consolidate" && strings.Contains(userText, "SYNTH_STREAM_UNREAD") {
				return modeTruncatedFragment, ""
			}
			if step == "consolidate" {
				return "", `{"decisions":[{"item":"a1","action":"new","reason":"greenhouse","new":{"key":"vent-latch","type":"check","text":"Check greenhouse vent latch before wind"}}]}`
			}
			return "", `{}`
		})
		run := newRunT()
		j := &consJudge{c: c, m: hub, day: "2026-06-04", run: run}
		if err := j.judgeIDsStreaming(context.Background(), entry.Workflow, []string{goodID, badID}, nil, nil); err != nil {
			t.Fatalf("judgeIDsStreaming returned error on unreadable: %v", err)
		}
		if run.Counts["consolidate_refused"] != 0 || run.Counts["consolidate_standalone"] != 0 ||
			run.Counts["consolidate_unreadable"] != 2 || run.Counts["consolidate_unreadable_pending"] != 1 {
			t.Fatalf("streaming consolidate counts = %v, want refused=0 standalone=0 unreadable=2 pending=1", run.Counts)
		}
		if good := c.St.S.Entries[goodID]; good == nil || good.Parent == "" {
			t.Fatalf("streaming good entry was not filed: %+v", good)
		}
		if bad := c.St.S.Entries[badID]; bad == nil || !bad.Live() || bad.Parent != "" || slices.Contains(bad.Flags, flagStandalone) {
			t.Fatalf("streaming unreadable single item must stay pending without flagStandalone, got %+v", bad)
		}
	})

	t.Run("cards_splits_unreadable_leaves_single_item_pending", func(t *testing.T) {
		c := cardCurator(t)
		goodID := cardAct(c, pA, entry.PartFact, "responsibility", "Roasts barley malt on Mondays", "chats/mill-1", "2026-06-02", pA, false)
		badID := cardAct(c, pA, entry.PartFact, "responsibility", "Sieves rye flour SYNTH_CARD_UNREAD", "chats/mill-2", "2026-06-03", pA, false)

		allowBad := false
		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(_ string, userText string, _ []string) (unreadableReplyMode, string) {
			if strings.Contains(userText, "SYNTH_CARD_UNREAD") && !allowBad {
				return modeTruncatedEmpty, ""
			}
			if strings.Contains(userText, "SYNTH_CARD_UNREAD") {
				return "", `{"lines":[{"line":"","key":"rye","part":"fact","dim":"responsibility","text":"Sieves rye flour before stone milling","items":["a1"]}],"skip":[],"advice":""}`
			}
			return "", `{"lines":[{"line":"","key":"malt","part":"fact","dim":"responsibility","text":"Roasts barley malt on Mondays","items":["a1"]}],"skip":[],"advice":""}`
		})
		run := newRunT()
		c.RunCards(context.Background(), hub, "2026-06-08", run)
		if run.Counts["cards_refused"] != 0 {
			t.Fatalf("cards_refused = %d, want 0", run.Counts["cards_refused"])
		}
		if run.Counts["cards_errors"] != 0 || run.Counts["cards_people"] != 1 ||
			run.Counts["cards_unreadable"] != 2 || run.Counts["cards_unreadable_pending"] != 1 || run.Counts["consolidate_standalone"] != 0 {
			t.Fatalf("cards counts = %v, want errors=0 people=1 unreadable=2 pending=1 standalone=0", run.Counts)
		}
		wrep := c.weeklyReport("2026-W24", []string{"2026-06-08", "2026-06-09", "2026-06-10", "2026-06-11", "2026-06-12", "2026-06-13", "2026-06-14"}, run, nil)
		if !strings.Contains(wrep, "留待下轮：1 条因模型回复截断或不可解析未处理，将在下一轮重试。") {
			t.Fatalf("weeklyReport missing unreadable pending line:\n%s", wrep)
		}
		if strings.Contains(wrep, "SYNTH_CARD_UNREAD") {
			t.Fatalf("weeklyReport leaked pending card text:\n%s", wrep)
		}
		if good := c.St.S.Entries[goodID]; good == nil || good.Parent == "" {
			t.Fatalf("good card action was not folded: %+v", good)
		}
		if bad := c.St.S.Entries[badID]; bad == nil || !bad.Live() || bad.Parent != "" || slices.Contains(bad.Flags, flagStandalone) {
			t.Fatalf("unreadable card single item must stay pending without flagStandalone, got %+v", bad)
		}

		allowBad = true
		run2 := newRunT()
		c.RunCards(context.Background(), hub, "2026-06-09", run2)
		if badAfter := c.St.S.Entries[badID]; badAfter == nil || badAfter.Parent == "" {
			t.Fatalf("pending unreadable card item was not folded on next pass: %+v", badAfter)
		}
	})

	t.Run("cards_unlocked_splits_unreadable_leaves_single_item_pending", func(t *testing.T) {
		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(_ string, userText string, _ []string) (unreadableReplyMode, string) {
			if strings.Contains(userText, "SYNTH_CARD_UNLOCKED_UNREAD") {
				return modeTruncatedEmpty, ""
			}
			return "", `{"lines":[{"line":"","key":"barley","part":"fact","dim":"responsibility","text":"Checks barley moisture on Tuesdays","items":["a1"]}],"skip":[],"advice":""}`
		})
		c, _ := newCurator(t, hub, "review")
		c.St.Lock()
		c.Cards = PeopleCards{}
		goodID := cardAct(c, pA, entry.PartFact, "responsibility", "Checks barley moisture on Tuesdays", "chats/mill-u1", "2026-06-02", pA, false)
		badID := cardAct(c, pA, entry.PartFact, "responsibility", "Packs oat bran SYNTH_CARD_UNLOCKED_UNREAD", "chats/mill-u2", "2026-06-03", pA, false)
		c.St.Unlock()

		run := newRunT()
		if err := c.cardCallUnlocked(context.Background(), hub, pA, []string{pA}, []string{goodID, badID}, "2026-06-08", run); err != nil {
			t.Fatalf("cardCallUnlocked returned error on unreadable: %v", err)
		}
		if run.Counts["cards_refused"] != 0 || run.Counts["cards_unreadable"] != 2 ||
			run.Counts["cards_unreadable_pending"] != 1 || run.Counts["consolidate_standalone"] != 0 {
			t.Fatalf("cardCallUnlocked counts = %v, want refused=0 unreadable=2 pending=1 standalone=0", run.Counts)
		}
		c.St.Lock()
		defer c.St.Unlock()
		if good := c.St.S.Entries[goodID]; good == nil || good.Parent == "" {
			t.Fatalf("unlocked good card action was not folded: %+v", good)
		}
		if bad := c.St.S.Entries[badID]; bad == nil || !bad.Live() || bad.Parent != "" || slices.Contains(bad.Flags, flagStandalone) {
			t.Fatalf("unlocked unreadable card single item must stay pending without flagStandalone, got %+v", bad)
		}
	})

	t.Run("merge_chunked_unreadable_does_not_advance_group_sig", func(t *testing.T) {
		c := lockedCurator(t)
		const groupKey = "workflow:orchard"
		for i := 1; i <= 170; i++ {
			id := fmt.Sprintf("e-unr-%03d", i)
			c.St.S.Entries[id] = &entry.Entry{
				ID:       id,
				Facet:    entry.Workflow,
				Grain:    entry.Class,
				Type:     "orchard",
				Text:     fmt.Sprintf("Inspect nozzle #%03d before dawn misting", i),
				Status:   entry.Stable,
				Origin:   entry.Behavior,
				Count:    2,
				First:    "2026-06-01",
				Last:     "2026-06-07",
				Updated:  "2026-06-07T00:00:00Z",
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/orchard", Day: "2026-06-01", N: i, Who: entry.WhoSelf, Quote: fmt.Sprintf("nozzle #%03d", i)}},
			}
		}
		rt1 := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub1 := makeUnreadableHub(rt1, func(_ string, userText string, _ []string) (unreadableReplyMode, string) {
			if strings.Contains(userText, "nozzle #001") {
				return modeTruncatedEmpty, ""
			}
			return "", `{"kinds":[]}`
		})
		run1 := newRunT()
		if err := c.mergeClasses(context.Background(), hub1, run1); err != nil {
			t.Fatalf("run1 mergeClasses error: %v", err)
		}
		if run1.Counts["merge_refused"] != 0 || run1.Counts["merge_calls"] != 2 {
			t.Fatalf("run1 counts = %v, want merge_refused=0 merge_calls=2", run1.Counts)
		}
		if sig := c.St.S.MergeGroupSigs[groupKey]; sig != "" {
			t.Fatalf("run1 wrote MergeGroupSigs[%q] = %q despite unreadable chunk, want empty", groupKey, sig)
		}
		var sawFirst bool
		rt2 := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub2 := makeUnreadableHub(rt2, func(_ string, userText string, _ []string) (unreadableReplyMode, string) {
			if strings.Contains(userText, "nozzle #001") {
				sawFirst = true
			}
			return "", `{"kinds":[]}`
		})
		run2 := newRunT()
		if err := c.mergeClasses(context.Background(), hub2, run2); err != nil {
			t.Fatalf("run2 mergeClasses error: %v", err)
		}
		if run2.Counts["merge_calls"] != 3 || !sawFirst {
			t.Fatalf("run2 did not retry unreadable chunk: calls=%d sawFirst=%v", run2.Counts["merge_calls"], sawFirst)
		}
	})

	t.Run("abstract_and_review_skip_unreadable_without_refusal_count", func(t *testing.T) {
		c := lockedCurator(t)
		for i := 1; i <= 3; i++ {
			c.create(&entry.Entry{Facet: entry.Interaction, Grain: entry.Class, Type: "garden", Text: fmt.Sprintf("Greenhouse shade note %d", i), Status: entry.Stable}, "t")
			c.create(&entry.Entry{Facet: entry.Workflow, Grain: entry.Class, Type: "kiln", Text: fmt.Sprintf("Kiln glaze step %d", i), Status: entry.Stable}, "t")
		}
		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		var seenFacets []string
		hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
			if step == "review" {
				return modeTruncatedEmpty, ""
			}
			var in struct {
				Facet string `json:"facet"`
			}
			_ = json.Unmarshal([]byte(userText), &in)
			seenFacets = append(seenFacets, in.Facet)
			if in.Facet == string(entry.Interaction) {
				return modeTruncatedEmpty, ""
			}
			return "", `{"abstracts":[]}`
		})
		run := newRunT()
		if err := c.liftAbstracts(context.Background(), hub, run); err != nil {
			t.Fatalf("liftAbstracts aborted on unreadable: %v", err)
		}
		if run.Counts["abstract_refused"] != 0 || run.Counts["abstract_calls"] != 1 || !slices.Contains(seenFacets, string(entry.Workflow)) {
			t.Fatalf("liftAbstracts counts=%v seen=%v", run.Counts, seenFacets)
		}
		got, calls, refused, err := c.reviewPure(context.Background(), hub, `{"entries":[]}`)
		if err != nil || calls != 0 || refused != 0 || len(got) != 0 {
			t.Fatalf("reviewPure = (len=%d, calls=%d, refused=%d, err=%v), want (0, 0, 0, nil)", len(got), calls, refused, err)
		}
	})

	t.Run("seed_sensitive_still_aborts_import_on_unreadable", func(t *testing.T) {
		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(t.TempDir(), now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(string, string, []string) (unreadableReplyMode, string) {
			return modeTruncatedEmpty, ""
		})
		c, _ := newCurator(t, hub, "review")
		seedDoc := SeedFormat{
			Source: "notes",
			Items:  []SeedItem{{ID: "s1", Kind: "fact", Text: "Cedar benches get linseed oil each autumn", Confirmed: "2026-06-01"}},
		}
		_, err := c.ImportSeeds(context.Background(), seedDoc, true, 0)
		if err == nil {
			t.Fatal("ImportSeeds succeeded despite unreadable seed_sensitive reply, want error")
		}
		if errors.Is(err, model.ErrRefused) {
			t.Fatalf("unreadable seed_sensitive must not classify as ErrRefused: %v", err)
		}
		if len(c.St.S.Entries) != 0 {
			t.Fatalf("imported %d entries despite unreadable error, want 0", len(c.St.S.Entries))
		}
	})
}

// TestHistoricalAnswerUnparsedForcedRerunRecovery constructs handwritten pre-fix historical state
// (Done records with Passed=0/Flagged=0/Reject=0 + bad raw files + answer/schema Rejections) across
// all three bad raw shapes (empty, truncated non-JSON fragment, valid JSON with wrong field type)
// plus two control units (valid empty observations, intact sibling with 1 observation). It verifies:
//   - Normal daily run does not scan raw files or re-send any historical chunks (0 calls).
//   - Forced rerun re-sends ONLY the 3 historically unparseable chunks, replays both controls with
//     0 calls, clears the 3 historical rejections, counts only digest_unparsed_requeued=3 without
//     polluting existing counters, and replays all 5 chunks with 0 calls on a subsequent forced rerun.
func TestHistoricalAnswerUnparsedForcedRerunRecovery(t *testing.T) {
	const day = "2026-05-12"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBase := time.Date(2026, 5, 12, 9, 0, 0, 0, time.UTC)

	type unitSpec struct {
		id         string
		name       string
		lineText   string
		rawContent string
		passed     int
		wantReSend bool
		addRej     bool
	}
	specs := []unitSpec{
		{
			id:         "orchard-empty-trunc",
			name:       "Orchard Empty Truncated",
			lineText:   "09:00 我: 苹果树冬剪前先给剪刀消毒。",
			rawContent: "",
			passed:     0,
			wantReSend: true,
			addRej:     true,
		},
		{
			id:         "orchard-frag-trunc",
			name:       "Orchard Fragment Truncated",
			lineText:   "09:05 我: 梨树疏果留在六月上旬完成。",
			rawContent: `{"summary":[{"text":"Thin pear clusters in early June`,
			passed:     0,
			wantReSend: true,
			addRej:     true,
		},
		{
			id:         "orchard-type-bad",
			name:       "Orchard Type Mismatch",
			lineText:   "09:10 我: 核桃林灌水前先看土壤湿度计。",
			rawContent: `{"observations":"not-an-array","summary":[]}`,
			passed:     0,
			wantReSend: true,
			addRej:     true,
		},
		{
			id:         "orchard-valid-empty",
			name:       "Orchard Valid Empty",
			lineText:   "09:15 我: 今天果园巡查一切正常。",
			rawContent: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`,
			passed:     0,
			wantReSend: false,
			addRej:     false,
		},
		{
			id:         "orchard-intact-sibling",
			name:       "Orchard Intact Sibling",
			lineText:   "09:20 我: 温室苗床夜间盖好保温帘。",
			rawContent: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[{"facet":"workflow","text":"温室苗床夜间盖好保温帘","situation":"温室夜间","choice":"盖好保温帘","domain":"work","confidence":"high","impact":{"moment":"every_turn","action":"夜间拉上保温帘"},"evidence":[{"n":1,"quote":"温室苗床夜间盖好保温帘"}]}]}`,
			passed:     1,
			wantReSend: false,
			addRej:     false,
		},
	}

	kb := &synthBackfillKB{
		day:     day,
		details: map[string]wire.KBDetail{},
		days:    map[string]wire.KBDayResult{},
	}
	for _, sp := range specs {
		e, d := makeSyntheticOrchardChat(sp.id, sp.name, dayBase)
		kb.entries = append(kb.entries, e)
		kb.details["chats/"+sp.id] = d
		kb.days[sp.id+"@"+day] = wire.KBDayResult{
			Day: day,
			Messages: []wire.KBDayMessage{
				{N: 1, Text: sp.lineText},
				{N: 2, Text: "09:30 助手: 好的，已记录。"},
			},
		}
	}

	now := time.Date(2026, 5, 13, 4, 0, 0, 0, time.UTC)
	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.AdmitAllBelowTokens = 0
	cfg.Graph = false
	cfg.ModelShort = "synth-primary"
	cfg.ModelLong = "synth-primary"

	// Hand-write legacy on-disk Done + raw/<key>.json + Rejection records exactly as old code wrote them.
	seedC := &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
	units, err := seedC.units(context.Background(), day)
	if err != nil {
		t.Fatalf("seed units: %v", err)
	}
	known := seedC.knownEntities(context.Background())
	specByRef := map[string]unitSpec{}
	for _, sp := range specs {
		specByRef["chats/"+sp.id] = sp
	}
	st.Lock()
	relDone, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	for i := range units {
		u := &units[i]
		sp := specByRef[u.Ref]
		dec := triage.Decision{Chat: u.Ref, Tier: triage.TierOwn, Shown: map[int]bool{1: true, 2: true}}
		key := dailyDoneKeyWithLang(seedC.language(), u, dec, known)
		rawName, err := st.PutRaw(key, []byte(sp.rawContent))
		if err != nil {
			relDone()
			st.Unlock()
			t.Fatal(err)
		}
		st.PutDone(&store.Done{
			Key:     key,
			Step:    "daily",
			Chat:    u.Ref,
			Day:     day,
			At:      "2026-05-12T23:59:00Z",
			Raw:     rawName,
			Prompt:  schema.DailyPrompt,
			Ruleset: schema.Ruleset,
			Tier:    triage.TierOwn,
			Shown:   []int{1, 2},
			Passed:  sp.passed,
			Flagged: 0,
			Reject:  0,
		})
		if sp.addRej {
			st.S.Rejections = append(st.S.Rejections, store.Rejection{
				Key:   key,
				Class: "answer",
				Code:  verify.Schema,
				Claim: "",
				Day:   day,
			})
		}
	}
	if err := st.Save(); err != nil {
		relDone()
		st.Unlock()
		t.Fatal(err)
	}
	relDone()
	st.Unlock()

	var mu sync.Mutex
	var calledChats []string
	rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(dir, now), Now: func() time.Time { return now }}
	hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
		if step == "daily" {
			var in schema.DailyInput
			_ = json.Unmarshal([]byte(userText), &in)
			mu.Lock()
			calledChats = append(calledChats, in.Chat)
			mu.Unlock()
		}
		return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
	})

	c := &Curator{
		Src:     kb,
		Model:   hub,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Workers: 4,
	}

	// 1. Normal daily run (NOT forced): must make 0 model calls and perform 0 history raw-scan requeues.
	normalRun, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("normal RunDaily: %v", err)
	}
	mu.Lock()
	normalCalls := slices.Clone(calledChats)
	calledChats = nil
	mu.Unlock()
	if len(normalCalls) != 0 {
		t.Fatalf("normal RunDaily unexpectedly called model for %v, want 0 calls", normalCalls)
	}
	if normalRun.Counts["digest_unchanged"] != 5 || normalRun.Counts["digested"] != 0 ||
		normalRun.Counts["digest_unparsed_requeued"] != 0 || normalRun.Counts["digest_raw_missing"] != 0 {
		t.Fatalf("normal RunDaily counts = %v, want unchanged=5 digested=0 unparsed_requeued=0 raw_missing=0", normalRun.Counts)
	}
	if len(st.S.Rejections) != 3 {
		t.Fatalf("normal RunDaily altered rejections: got %d, want 3", len(st.S.Rejections))
	}

	// 2. Forced rerun: must re-send ONLY the 3 unparseable chunks and replay valid-empty + intact sibling with 0 calls.
	if _, err := c.QueueRerun(day, day, "2026-05-13", true); err != nil {
		t.Fatalf("QueueRerun force: %v", err)
	}
	forcedRun, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("forced RunDaily: %v", err)
	}
	mu.Lock()
	forcedCalls := slices.Clone(calledChats)
	calledChats = nil
	mu.Unlock()
	slices.Sort(forcedCalls)
	wantCalls := []string{"chats/orchard-empty-trunc", "chats/orchard-frag-trunc", "chats/orchard-type-bad"}
	if !slices.Equal(forcedCalls, wantCalls) {
		t.Fatalf("forced rerun called %v, want %v", forcedCalls, wantCalls)
	}
	if forcedRun.Counts["digest_unparsed_requeued"] != 3 {
		t.Fatalf("digest_unparsed_requeued = %d, want 3 (counts=%v)", forcedRun.Counts["digest_unparsed_requeued"], forcedRun.Counts)
	}
	if forcedRun.Counts["digest_replayed"] != 2 || forcedRun.Counts["digested"] != 3 {
		t.Fatalf("forced rerun counts = %v, want digest_replayed=2 digested=3", forcedRun.Counts)
	}
	if forcedRun.Counts["digest_raw_missing"] != 0 || forcedRun.Counts["daily_refused"] != 0 ||
		forcedRun.Counts["daily_refused_skipped"] != 0 || forcedRun.Counts["answer_unparsed"] != 0 {
		t.Fatalf("forced rerun polluted existing counters: %v", forcedRun.Counts)
	}
	for _, r := range st.S.Rejections {
		if r.Class == "answer" && r.Code == verify.Schema && r.Day == day {
			t.Fatalf("stale historical answer/schema rejection was not cleared on recovery: %+v", r)
		}
	}

	// 3. Second forced rerun after recovery: all 5 units now replay cleanly with 0 model calls.
	if _, err := c.QueueRerun(day, day, "2026-05-14", true); err != nil {
		t.Fatalf("second QueueRerun force: %v", err)
	}
	secondRun, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("second forced RunDaily: %v", err)
	}
	mu.Lock()
	secondCalls := slices.Clone(calledChats)
	mu.Unlock()
	if len(secondCalls) != 0 || secondRun.Counts["digest_replayed"] != 5 || secondRun.Counts["digest_unparsed_requeued"] != 0 {
		t.Fatalf("second forced rerun: calls=%v counts=%v, want 0 calls and digest_replayed=5", secondCalls, secondRun.Counts)
	}
}

// TestHistoricalUnparsedForcedRerunRespectsForget verifies the forget guarantee:
// after the KB deletes a forgotten source's content, Forget("orchard") scrubs only "orchard-*"
// derived records (leaving unrelated "bakery-01" and similar-prefix "orchard2-01" intact), and
// the transient ForgottenSources marker clears on quiescence, a subsequent forced rerun sends
// zero calls for the forgotten or BlockChats-blocked units while recovering the remaining units.
func TestHistoricalUnparsedForcedRerunRespectsForget(t *testing.T) {
	const day = "2026-05-13"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBase := time.Date(2026, 5, 13, 9, 0, 0, 0, time.UTC)

	eOrchard, dOrchard := makeSyntheticOrchardChat("orchard-01", "Orchard Forgotten", dayBase)
	eOrchard2, dOrchard2 := makeSyntheticOrchardChat("orchard2-01", "Orchard Two Similar Prefix", dayBase)
	eCedar, dCedar := makeSyntheticOrchardChat("cedar-01", "Cedar Blocked", dayBase)
	eBakery, dBakery := makeSyntheticOrchardChat("bakery-01", "Bakery Unforgotten", dayBase)

	kb := &synthBackfillKB{
		day:     day,
		entries: []wire.KBEntry{eOrchard, eOrchard2, eCedar, eBakery},
		details: map[string]wire.KBDetail{
			"chats/orchard-01":  dOrchard,
			"chats/orchard2-01": dOrchard2,
			"chats/cedar-01":    dCedar,
			"chats/bakery-01":   dBakery,
		},
		days: map[string]wire.KBDayResult{
			"orchard-01@" + day:  {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "09:00 我: 苹果园灌溉沟槽秋季清理。"}, {N: 2, Text: "09:01 助手: 收到。"}}},
			"orchard2-01@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "09:05 我: 二号果园防风网检查完毕。"}, {N: 2, Text: "09:06 助手: 收到。"}}},
			"cedar-01@" + day:    {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "09:10 我: 雪松工具棚通风口定期清灰。"}, {N: 2, Text: "09:11 助手: 收到。"}}},
			"bakery-01@" + day:   {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "09:15 我: 烘焙坊酸面团石窑预热检查。"}, {N: 2, Text: "09:16 助手: 收到。"}}},
		},
	}

	now := time.Date(2026, 5, 14, 4, 0, 0, 0, time.UTC)
	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.AdmitAllBelowTokens = 0
	cfg.Graph = false
	cfg.BlockChats = []string{"cedar-01"}
	cfg.ModelShort = "synth-primary"
	cfg.ModelLong = "synth-primary"

	seedC := &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
	units, err := seedC.units(context.Background(), day)
	if err != nil {
		t.Fatal(err)
	}
	known := seedC.knownEntities(context.Background())

	keysByRef := map[string]string{}
	st.Lock()
	relDone, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	for i := range units {
		u := &units[i]
		dec := triage.Decision{Chat: u.Ref, Tier: triage.TierOwn, Shown: map[int]bool{1: true, 2: true}}
		key := dailyDoneKeyWithLang(seedC.language(), u, dec, known)
		keysByRef[u.Ref] = key
		rawName, err := st.PutRaw(key, []byte(`{"summary":[{"text":"Truncated`))
		if err != nil {
			relDone()
			st.Unlock()
			t.Fatal(err)
		}
		st.PutDone(&store.Done{
			Key:     key,
			Step:    "daily",
			Chat:    u.Ref,
			Day:     day,
			At:      "2026-05-13T23:59:00Z",
			Raw:     rawName,
			Prompt:  schema.DailyPrompt,
			Ruleset: schema.Ruleset,
			Tier:    triage.TierOwn,
			Shown:   []int{1, 2},
		})
	}
	if err := st.Save(); err != nil {
		relDone()
		st.Unlock()
		t.Fatal(err)
	}
	relDone()
	st.Unlock()

	// Real kb.forgotten sequence: Hub deletes "orchard" from KB first, then notifies Forget("orchard").
	kb.entries = []wire.KBEntry{eOrchard2, eCedar, eBakery}
	delete(kb.details, "chats/orchard-01")
	delete(kb.days, "orchard-01@"+day)
	if _, err := seedC.Forget("orchard"); err != nil {
		t.Fatalf("Forget(orchard): %v", err)
	}

	// Verify Forget scrubbed orchard-01, cleared quiescent ForgottenSources, and preserved orchard2-01 + bakery-01.
	st.Lock()
	if len(st.S.ForgottenSources) != 0 {
		st.Unlock()
		t.Fatalf("ForgottenSources not cleared on quiescent Forget: %+v", st.S.ForgottenSources)
	}
	relCheck, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	_, hasOrchard, _ := st.DoneGet(keysByRef["chats/orchard-01"])
	_, hasOrchard2, _ := st.DoneGet(keysByRef["chats/orchard2-01"])
	_, hasBakery, _ := st.DoneGet(keysByRef["chats/bakery-01"])
	relCheck()
	st.Unlock()
	if hasOrchard || !hasOrchard2 || !hasBakery {
		t.Fatalf("prefix isolation mismatch after Forget(orchard): orchard=%v orchard2=%v bakery=%v, want false/true/true", hasOrchard, hasOrchard2, hasBakery)
	}

	var mu sync.Mutex
	var calledChats []string
	rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(dir, now), Now: func() time.Time { return now }}
	hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
		if step == "daily" {
			var in schema.DailyInput
			_ = json.Unmarshal([]byte(userText), &in)
			mu.Lock()
			calledChats = append(calledChats, in.Chat)
			mu.Unlock()
		}
		return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
	})

	c := &Curator{
		Src:     kb,
		Model:   hub,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Workers: 2,
	}
	// Normal daily run first confirms quiescent state and zero extra model calls.
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("normal RunDaily: %v", err)
	}
	mu.Lock()
	normalCalls := slices.Clone(calledChats)
	calledChats = nil
	mu.Unlock()
	if len(normalCalls) != 0 || len(st.S.ForgottenSources) != 0 {
		t.Fatalf("normal RunDaily after quiescent forget: calls=%v forgotten=%+v, want empty", normalCalls, st.S.ForgottenSources)
	}

	// Forced rerun after ForgottenSources is cleared must never re-send orchard-01 or cedar-01 and must recover bakery-01 + orchard2-01.
	if _, err := c.QueueRerun(day, day, "2026-05-14", true); err != nil {
		t.Fatalf("QueueRerun force: %v", err)
	}
	run, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("forced RunDaily: %v", err)
	}
	mu.Lock()
	gotCalls := slices.Clone(calledChats)
	mu.Unlock()
	slices.Sort(gotCalls)
	wantCalls := []string{"chats/bakery-01", "chats/orchard2-01"}
	if !slices.Equal(gotCalls, wantCalls) {
		t.Fatalf("forced rerun called %v, want %v (forgotten/blocked units must never be re-sent)", gotCalls, wantCalls)
	}
	if run.Counts["digest_unparsed_requeued"] != 2 || run.Counts["digest_raw_missing"] != 0 {
		t.Fatalf("counts = %v, want digest_unparsed_requeued=2 digest_raw_missing=0", run.Counts)
	}
	for _, e := range st.S.Entries {
		if e == nil {
			continue
		}
		for _, ev := range e.Evidence {
			if strings.HasPrefix(ev.Ref, "chats/orchard-") || strings.HasPrefix(ev.Ref, "chats/cedar-") {
				t.Fatalf("resurrected forgotten/blocked evidence: %+v", ev)
			}
		}
	}
}

// TestHistoricalUnparsedRecoveryPreservesNewRejectionsAndClearsChangedGranularity verifies that
// post-batch stale rejection cleanup clears only historical answer/schema rejections (including
// under changed split granularity) and never wipes newly written rejections from the recovered answer.
func TestHistoricalUnparsedRecoveryPreservesNewRejectionsAndClearsChangedGranularity(t *testing.T) {
	t.Run("same_granularity_preserves_fact_and_obs_rejections", func(t *testing.T) {
		const day = "2026-05-15"
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		dayBase := time.Date(2026, 5, 15, 9, 0, 0, 0, time.UTC)
		eFact, dFact := makeSyntheticOrchardChat("orchard-rej-fact", "Orchard Fact Reject", dayBase)
		eObs, dObs := makeSyntheticOrchardChat("orchard-rej-obs", "Orchard Obs Reject", dayBase)
		kb := &synthBackfillKB{
			day:     day,
			entries: []wire.KBEntry{eFact, eObs},
			details: map[string]wire.KBDetail{
				"chats/orchard-rej-fact": dFact,
				"chats/orchard-rej-obs":  dObs,
			},
			days: map[string]wire.KBDayResult{
				"orchard-rej-fact@" + day: {Day: day, Messages: []wire.KBDayMessage{
					{N: 1, Text: "09:00 我: 苹果酒桶在秋霜前检查密封塞。"},
					{N: 2, Text: "09:01 助手: 好的，已记下。"},
				}},
				"orchard-rej-obs@" + day: {Day: day, Messages: []wire.KBDayMessage{
					{N: 1, Text: "09:05 我: 陶窑降温后再开炉门检查釉面。"},
					{N: 2, Text: "09:06 助手: 好的，已记下。"},
				}},
			},
		}

		now := time.Date(2026, 5, 16, 4, 0, 0, 0, time.UTC)
		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.Language = "zh-Hans"
		cfg.AdmitAllBelowTokens = 0
		cfg.Graph = false
		cfg.ModelShort = "synth-primary"
		cfg.ModelLong = "synth-primary"

		seedC := &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
		units, err := seedC.units(context.Background(), day)
		if err != nil {
			t.Fatal(err)
		}
		known := seedC.knownEntities(context.Background())

		keysByRef := map[string]string{}
		st.Lock()
		relDone, err := st.AcquireDone()
		if err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		for i := range units {
			u := &units[i]
			dec := triage.Decision{Chat: u.Ref, Tier: triage.TierOwn, Shown: map[int]bool{1: true, 2: true}}
			key := dailyDoneKeyWithLang(seedC.language(), u, dec, known)
			keysByRef[u.Ref] = key
			rawName, err := st.PutRaw(key, []byte(""))
			if err != nil {
				relDone()
				st.Unlock()
				t.Fatal(err)
			}
			st.PutDone(&store.Done{
				Key:     key,
				Step:    "daily",
				Chat:    u.Ref,
				Day:     day,
				At:      "2026-05-15T23:59:00Z",
				Raw:     rawName,
				Prompt:  schema.DailyPrompt,
				Ruleset: schema.Ruleset,
				Tier:    triage.TierOwn,
				Shown:   []int{1, 2},
			})
			st.S.Rejections = append(st.S.Rejections, store.Rejection{
				Key:   key,
				Class: "answer",
				Code:  verify.Schema,
				Day:   day,
			})
		}
		if err := st.Save(); err != nil {
			relDone()
			st.Unlock()
			t.Fatal(err)
		}
		relDone()
		st.Unlock()

		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(dir, now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
			if step != "daily" {
				return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
			}
			var in schema.DailyInput
			_ = json.Unmarshal([]byte(userText), &in)
			if in.Chat == "chats/orchard-rej-fact" {
				return "", `{"summary":[],"facts":[{"claim":"秋霜前检查苹果酒桶密封塞","kind":"decision","moment":"task_start","impact":"检查密封塞","domain":"work","evidence":[{"n":1,"quote":"这段引文并不存在于原文里"}],"confidence":"high"}],"mentions":[],"assertions":[],"observations":[]}`
			}
			return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[{"facet":"workflow","text":"陶窑降温后再开炉门检查釉面","situation":"陶窑降温后","choice":"再开炉门","domain":"work","confidence":"high","impact":{"moment":"task_start","action":"降温后再开炉门"},"evidence":[{"n":1,"quote":"这段引文并不存在于原文里"}]}]}`
		})

		c := &Curator{Src: kb, Model: hub, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }, Workers: 1}
		if _, err := c.QueueRerun(day, day, "2026-05-16", true); err != nil {
			t.Fatal(err)
		}
		run, err := c.RunDaily(context.Background(), day, false)
		if err != nil {
			t.Fatalf("forced RunDaily: %v", err)
		}
		if run.Counts["answer_nonconforming"] != 0 {
			t.Fatalf("test fixture must conform to DailySchema, got answer_nonconforming=%d", run.Counts["answer_nonconforming"])
		}
		if run.Counts["obs_rejected"] != 1 {
			t.Fatalf("obs_rejected = %d, want 1", run.Counts["obs_rejected"])
		}
		for _, r := range st.S.Rejections {
			if r.Class == "answer" && r.Code == verify.Schema {
				t.Fatalf("old answer/schema rejection was not cleared: %+v", r)
			}
		}

		keyFact := keysByRef["chats/orchard-rej-fact"]
		keyObs := keysByRef["chats/orchard-rej-obs"]

		st.Lock()
		relDone2, err := st.AcquireDone()
		if err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		doneFact, okFact, err := st.DoneGet(keyFact)
		relDone2()
		st.Unlock()
		if err != nil || !okFact || doneFact == nil {
			t.Fatalf("DoneGet(keyFact) = (%+v, %v, %v)", doneFact, okFact, err)
		}
		if doneFact.Reject != 1 {
			t.Fatalf("doneFact.Reject = %d, want 1", doneFact.Reject)
		}
		var factRejs, obsRejs []store.Rejection
		for _, r := range st.S.Rejections {
			switch r.Key {
			case keyFact:
				factRejs = append(factRejs, r)
			case keyObs:
				obsRejs = append(obsRejs, r)
			}
		}
		if len(factRejs) != doneFact.Reject || len(factRejs) != 1 || factRejs[0].Class != store.Fact || factRejs[0].Code != verify.QuoteNotFound {
			t.Fatalf("fact rejections = %+v (Done.Reject=%d), want 1 preserved fact/%s rejection", factRejs, doneFact.Reject, verify.QuoteNotFound)
		}
		if len(obsRejs) != 1 || obsRejs[0].Class != "obs:workflow" || obsRejs[0].Code != verify.QuoteNotFound {
			t.Fatalf("obs rejections = %+v, want 1 preserved obs:workflow/%s rejection", obsRejs, verify.QuoteNotFound)
		}
	})

	t.Run("changed_granularity_clears_old_key_unparsed_and_keeps_new_key_rejection", func(t *testing.T) {
		const day = "2026-05-16"
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		dayBase := time.Date(2026, 5, 16, 9, 0, 0, 0, time.UTC)
		eSplit, dSplit := makeSyntheticOrchardChat("orchard-split-rec", "Orchard Split Recovery", dayBase)
		msgs := make([]wire.KBDayMessage, 16)
		allShown := map[int]bool{}
		shownList := make([]int, 16)
		for i := 0; i < 16; i++ {
			n := i + 1
			allShown[n] = true
			shownList[i] = n
			if n%2 == 1 {
				msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("09:%02d 我: 第 %d 号果园喷头压力正常。", i, n)}
			} else {
				msgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("09:%02d 助手: 已记下第 %d 号喷头。", i, n)}
			}
		}
		kb := &synthBackfillKB{
			day:     day,
			entries: []wire.KBEntry{eSplit},
			details: map[string]wire.KBDetail{"chats/orchard-split-rec": dSplit},
			days:    map[string]wire.KBDayResult{"orchard-split-rec@" + day: {Day: day, Messages: msgs}},
		}

		now := time.Date(2026, 5, 17, 4, 0, 0, 0, time.UTC)
		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.Language = "zh-Hans"
		cfg.AdmitAllBelowTokens = 0
		cfg.Graph = false
		cfg.ModelShort = "synth-primary"
		cfg.ModelLong = "synth-primary"

		seedC := &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
		units, err := seedC.units(context.Background(), day)
		if err != nil {
			t.Fatal(err)
		}
		known := seedC.knownEntities(context.Background())
		u0 := &units[0]
		oldKey := dailyDoneKeyWithLang(seedC.language(), u0, triage.Decision{Chat: u0.Ref, Tier: triage.TierOwn, Shown: allShown}, known)

		firstHalfShown := map[int]bool{}
		for n := 1; n <= 8; n++ {
			firstHalfShown[n] = true
		}
		firstHalfKey := dailyDoneKeyWithLang(seedC.language(), u0, triage.Decision{Chat: u0.Ref, Tier: triage.TierOwn, Shown: firstHalfShown}, known)

		st.Lock()
		relDone, err := st.AcquireDone()
		if err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		rawName, err := st.PutRaw(oldKey, []byte(`{"summary":[{"text":"Cut`))
		if err != nil {
			relDone()
			st.Unlock()
			t.Fatal(err)
		}
		st.PutDone(&store.Done{
			Key:     oldKey,
			Step:    "daily",
			Chat:    u0.Ref,
			Day:     day,
			At:      "2026-05-16T23:59:00Z",
			Raw:     rawName,
			Prompt:  schema.DailyPrompt,
			Ruleset: schema.Ruleset,
			Tier:    triage.TierOwn,
			Shown:   shownList,
		})
		st.S.Rejections = append(st.S.Rejections, store.Rejection{
			Key:   oldKey,
			Class: "answer",
			Code:  verify.Schema,
			Day:   day,
		})
		if err := st.Save(); err != nil {
			relDone()
			st.Unlock()
			t.Fatal(err)
		}
		relDone()
		st.Unlock()

		rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(dir, now), Now: func() time.Time { return now }}
		hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
			if step != "daily" {
				return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
			}
			var in schema.DailyInput
			_ = json.Unmarshal([]byte(userText), &in)
			if len(in.Lines) == 16 {
				return modeTruncatedEmpty, ""
			}
			if len(in.Lines) == 8 && in.Lines[0].N == 1 {
				return "", `{"summary":[],"facts":[{"claim":"果园喷头压力每月巡检","kind":"decision","moment":"task_start","impact":"巡检压力","domain":"work","evidence":[{"n":1,"quote":"不存在于第一段的引文"}],"confidence":"high"}],"mentions":[],"assertions":[],"observations":[]}`
			}
			return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
		})

		c := &Curator{Src: kb, Model: hub, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }, Workers: 1}
		if _, err := c.QueueRerun(day, day, "2026-05-17", true); err != nil {
			t.Fatal(err)
		}
		run, err := c.RunDaily(context.Background(), day, false)
		if err != nil {
			t.Fatalf("forced RunDaily: %v", err)
		}
		if run.Counts["digested"] != 2 || run.Counts["digest_unparsed_requeued"] != 1 {
			t.Fatalf("counts = %v, want digested=2 digest_unparsed_requeued=1", run.Counts)
		}
		var oldKeyRejs, newHalfRejs []store.Rejection
		for _, r := range st.S.Rejections {
			switch r.Key {
			case oldKey:
				oldKeyRejs = append(oldKeyRejs, r)
			case firstHalfKey:
				newHalfRejs = append(newHalfRejs, r)
			}
		}
		if len(oldKeyRejs) != 0 {
			t.Fatalf("old-granularity key %s rejection was not cleared: %+v", oldKey, oldKeyRejs)
		}
		st.Lock()
		relDone2, err := st.AcquireDone()
		if err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		doneHalf, okHalf, err := st.DoneGet(firstHalfKey)
		relDone2()
		st.Unlock()
		if err != nil || !okHalf || doneHalf == nil || doneHalf.Reject != 1 {
			t.Fatalf("DoneGet(firstHalfKey) = (%+v, %v, %v), want Reject=1", doneHalf, okHalf, err)
		}
		if len(newHalfRejs) != 1 || newHalfRejs[0].Class != store.Fact || newHalfRejs[0].Code != verify.QuoteNotFound {
			t.Fatalf("new-granularity rejections = %+v, want 1 preserved fact/%s rejection", newHalfRejs, verify.QuoteNotFound)
		}
	})
}

// TestRevalidateSkipsUnparseableRaw verifies that Revalidate skips daily Done records whose stored
// raw answer cannot be parsed (leaving their Ruleset untouched and adding no duplicate answer/schema
// rejection or answer_unparsed count) while still replaying valid raw records.
func TestRevalidateSkipsUnparseableRaw(t *testing.T) {
	const day = "2026-05-18"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBase := time.Date(2026, 5, 18, 9, 0, 0, 0, time.UTC)
	eBad, dBad := makeSyntheticOrchardChat("orchard-rev-bad", "Orchard Revalidate Bad", dayBase)
	eGood, dGood := makeSyntheticOrchardChat("orchard-rev-good", "Orchard Revalidate Good", dayBase)
	kb := &synthBackfillKB{
		day:     day,
		entries: []wire.KBEntry{eBad, eGood},
		details: map[string]wire.KBDetail{
			"chats/orchard-rev-bad":  dBad,
			"chats/orchard-rev-good": dGood,
		},
		days: map[string]wire.KBDayResult{
			"orchard-rev-bad@" + day:  {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "09:00 我: 葡萄架铁丝拉紧检查。"}, {N: 2, Text: "09:01 助手: 收到。"}}},
			"orchard-rev-good@" + day: {Day: day, Messages: []wire.KBDayMessage{{N: 1, Text: "09:05 我: 梨园滴灌管清洗完毕。"}, {N: 2, Text: "09:06 助手: 收到。"}}},
		},
	}

	now := time.Date(2026, 5, 19, 4, 0, 0, 0, time.UTC)
	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.Graph = false

	const oldRuleset = "ruleset/old-0"
	c := &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
	st.Lock()
	relDone, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	badRaw, err := st.PutRaw("rev-bad-key", []byte(`{"summary":[{"text":"Cut off`))
	if err != nil {
		relDone()
		st.Unlock()
		t.Fatal(err)
	}
	goodRaw, err := st.PutRaw("rev-good-key", []byte(`{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`))
	if err != nil {
		relDone()
		st.Unlock()
		t.Fatal(err)
	}
	st.PutDone(&store.Done{
		Key:     "rev-bad-key",
		Step:    "daily",
		Chat:    "chats/orchard-rev-bad",
		Day:     day,
		At:      "2026-05-18T23:59:00Z",
		Raw:     badRaw,
		Prompt:  schema.DailyPrompt,
		Ruleset: oldRuleset,
		Tier:    triage.TierOwn,
		Shown:   []int{1, 2},
	})
	st.PutDone(&store.Done{
		Key:     "rev-good-key",
		Step:    "daily",
		Chat:    "chats/orchard-rev-good",
		Day:     day,
		At:      "2026-05-18T23:59:00Z",
		Raw:     goodRaw,
		Prompt:  schema.DailyPrompt,
		Ruleset: oldRuleset,
		Tier:    triage.TierOwn,
		Shown:   []int{1, 2},
	})
	st.S.Rejections = append(st.S.Rejections, store.Rejection{
		Key:   "rev-bad-key",
		Class: "answer",
		Code:  verify.Schema,
		Day:   day,
	})
	if err := st.Save(); err != nil {
		relDone()
		st.Unlock()
		t.Fatal(err)
	}
	relDone()
	st.Unlock()

	replayed, err := c.Revalidate(context.Background())
	if err != nil {
		t.Fatalf("Revalidate: %v", err)
	}
	if replayed != 1 {
		t.Fatalf("replayed = %d, want 1 (only rev-good-key; unparseable rev-bad-key must be skipped)", replayed)
	}
	if len(st.S.Rejections) != 1 {
		t.Fatalf("len(st.S.Rejections) = %d, want 1 (must not append duplicate answer/schema rejection): %+v", len(st.S.Rejections), st.S.Rejections)
	}
	st.Lock()
	relDone2, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	gotBad, okBad, errBad := st.DoneGet("rev-bad-key")
	gotGood, okGood, errGood := st.DoneGet("rev-good-key")
	relDone2()
	st.Unlock()
	if errBad != nil || !okBad || gotBad == nil || gotBad.Ruleset != oldRuleset {
		t.Fatalf("rev-bad-key Done = (%+v, %v, %v), want Ruleset unchanged %q", gotBad, okBad, errBad, oldRuleset)
	}
	if errGood != nil || !okGood || gotGood == nil || gotGood.Ruleset != schema.Ruleset {
		t.Fatalf("rev-good-key Done = (%+v, %v, %v), want Ruleset updated to %q", gotGood, okGood, errGood, schema.Ruleset)
	}
}

// TestForcedDayOnlyUnparsedRawWithBoundedPrefetchWindow verifies the combination of bounded-window
// streaming prefetch (Workers > 1) and a forced-rerun day whose ONLY stored Done records have
// unparseable raw files (keys empty, missingRawKeys empty, unparsedRawKeys non-empty):
//   - dailyForcedPlanWithLang must not early-return; producer prefetches both bad-raw chunks with
//     skipped_done=0 and stays partSeq-aligned with the consumer.
//   - Direct recovery preserves new fact rejections and clears old answer/schema rejections.
//   - Split recovery (16 -> 1-8 + 9-16) clears old-granularity answer/schema rejections.
//   - A follow-up forced rerun with Workers > 1 skips all 3 recovered parts (0 calls, skipped_done=3).
func TestForcedDayOnlyUnparsedRawWithBoundedPrefetchWindow(t *testing.T) {
	const day = "2026-05-22"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBase := time.Date(2026, 5, 22, 9, 0, 0, 0, time.UTC)

	eDirect, dDirect := makeSyntheticOrchardChat("orchard-pw-direct", "Orchard Window Direct", dayBase)
	eSplit, dSplit := makeSyntheticOrchardChat("orchard-pw-split", "Orchard Window Split", dayBase)

	splitMsgs := make([]wire.KBDayMessage, 16)
	splitShown := map[int]bool{}
	splitShownList := make([]int, 16)
	for i := 0; i < 16; i++ {
		n := i + 1
		splitShown[n] = true
		splitShownList[i] = n
		if n%2 == 1 {
			splitMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 我: 第 %d 号果园雨水阀巡检记录。", i, n)}
		} else {
			splitMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("10:%02d 助手: 已记录第 %d 号阀门。", i, n)}
		}
	}

	kb := &synthBackfillKB{
		day:     day,
		entries: []wire.KBEntry{eDirect, eSplit},
		details: map[string]wire.KBDetail{
			"chats/orchard-pw-direct": dDirect,
			"chats/orchard-pw-split":  dSplit,
		},
		days: map[string]wire.KBDayResult{
			"orchard-pw-direct@" + day: {Day: day, Messages: []wire.KBDayMessage{
				{N: 1, Text: "09:00 我: 温室苗床喷雾喷嘴每周清洗一次。"},
				{N: 2, Text: "09:01 助手: 好的，已记下。"},
			}},
			"orchard-pw-split@" + day: {Day: day, Messages: splitMsgs},
		},
	}

	now := time.Date(2026, 5, 23, 4, 0, 0, 0, time.UTC)
	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.AdmitAllBelowTokens = 0
	cfg.Graph = false
	cfg.ModelShort = "synth-primary"
	cfg.ModelLong = "synth-primary"

	seedC := &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
	units, err := seedC.units(context.Background(), day)
	if err != nil {
		t.Fatal(err)
	}
	known := seedC.knownEntities(context.Background())

	var keyDirect, keySplitAll string
	st.Lock()
	relDone, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	for i := range units {
		u := &units[i]
		var dec triage.Decision
		var shown []int
		var badRaw string
		if u.Ref == "chats/orchard-pw-direct" {
			dec = triage.Decision{Chat: u.Ref, Tier: triage.TierOwn, Shown: map[int]bool{1: true, 2: true}}
			shown = []int{1, 2}
			badRaw = ""
		} else {
			dec = triage.Decision{Chat: u.Ref, Tier: triage.TierOwn, Shown: splitShown}
			shown = splitShownList
			badRaw = `{"summary":[{"text":"Truncated`
		}
		key := dailyDoneKeyWithLang(seedC.language(), u, dec, known)
		if u.Ref == "chats/orchard-pw-direct" {
			keyDirect = key
		} else {
			keySplitAll = key
		}
		rawName, err := st.PutRaw(key, []byte(badRaw))
		if err != nil {
			relDone()
			st.Unlock()
			t.Fatal(err)
		}
		st.PutDone(&store.Done{
			Key:     key,
			Step:    "daily",
			Chat:    u.Ref,
			Day:     day,
			At:      "2026-05-22T23:59:00Z",
			Raw:     rawName,
			Prompt:  schema.DailyPrompt,
			Ruleset: schema.Ruleset,
			Tier:    triage.TierOwn,
			Shown:   shown,
		})
		st.S.Rejections = append(st.S.Rejections, store.Rejection{
			Key:   key,
			Class: "answer",
			Code:  verify.Schema,
			Day:   day,
		})
	}
	if err := st.Save(); err != nil {
		relDone()
		st.Unlock()
		t.Fatal(err)
	}
	relDone()
	st.Unlock()

	var mu sync.Mutex
	var dailyCalls int
	var logs []string
	rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(dir, now), Now: func() time.Time { return now }}
	hub := makeUnreadableHub(rt, func(step, userText string, _ []string) (unreadableReplyMode, string) {
		if step != "daily" {
			return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
		}
		mu.Lock()
		dailyCalls++
		mu.Unlock()
		var in schema.DailyInput
		_ = json.Unmarshal([]byte(userText), &in)
		if in.Chat == "chats/orchard-pw-direct" {
			return "", `{"summary":[],"facts":[{"claim":"温室苗床喷嘴按周维护","kind":"decision","moment":"every_turn","impact":"清洗喷嘴","domain":"work","evidence":[{"n":1,"quote":"不存在于原文中的引文"}],"confidence":"high"}],"mentions":[],"assertions":[],"observations":[{"facet":"workflow","text":"温室苗床喷雾喷嘴每周清洗一次","situation":"温室每周维护","choice":"清洗苗床喷雾喷嘴","domain":"work","confidence":"high","impact":{"moment":"every_turn","action":"按周清洗喷雾喷嘴"},"evidence":[{"n":1,"quote":"温室苗床喷雾喷嘴每周清洗一次"}]}]}`
		}
		if len(in.Lines) == 16 {
			return modeTruncatedEmpty, ""
		}
		return "", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
	})

	c := &Curator{
		Src:     kb,
		Model:   hub,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Workers: 4,
		Logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	}

	if _, err := c.QueueRerun(day, day, "2026-05-23", true); err != nil {
		t.Fatal(err)
	}
	run1, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("forced RunDaily with bounded prefetch: %v", err)
	}
	if run1.Counts["digest_unparsed_requeued"] != 2 || run1.Counts["digested"] != 3 ||
		run1.Counts["digest_replayed"] != 0 || run1.Counts["daily_split_calls"] != 3 {
		t.Fatalf("run1 counts = %v, want unparsed_requeued=2 digested=3 replayed=0 split_calls=3", run1.Counts)
	}
	mu.Lock()
	run1Logs := slices.Clone(logs)
	logs = nil
	dailyCalls = 0
	mu.Unlock()
	if !slices.ContainsFunc(run1Logs, func(s string) bool {
		return strings.Contains(s, "prefetched ") && strings.Contains(s, "(skipped_done=0)")
	}) {
		t.Fatalf("run1 logs missing bounded prefetch summary with skipped_done=0: %v", run1Logs)
	}

	// Verify old answer/schema rejections for BOTH keys are cleared while keyDirect's new fact rejection stays.
	var directRejs, splitOldRejs []store.Rejection
	for _, r := range st.S.Rejections {
		if r.Class == "answer" && r.Code == verify.Schema {
			t.Fatalf("stale answer/schema rejection survived bounded-window recovery: %+v", r)
		}
		switch r.Key {
		case keyDirect:
			directRejs = append(directRejs, r)
		case keySplitAll:
			splitOldRejs = append(splitOldRejs, r)
		}
	}
	if len(splitOldRejs) != 0 {
		t.Fatalf("old-granularity keySplitAll rejection not cleared: %+v", splitOldRejs)
	}
	st.Lock()
	relDone2, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	doneDirect, okDirect, errDirect := st.DoneGet(keyDirect)
	relDone2()
	st.Unlock()
	if errDirect != nil || !okDirect || doneDirect == nil || doneDirect.Reject != 1 {
		t.Fatalf("DoneGet(keyDirect) = (%+v, %v, %v), want Reject=1", doneDirect, okDirect, errDirect)
	}
	if len(directRejs) != 1 || directRejs[0].Class != store.Fact || directRejs[0].Code != verify.QuoteNotFound {
		t.Fatalf("keyDirect rejections = %+v, want 1 preserved fact/%s rejection", directRejs, verify.QuoteNotFound)
	}

	// Second forced rerun with Workers=4 must replay all 3 recovered parts with 0 model calls and skipped_done=3.
	if _, err := c.QueueRerun(day, day, "2026-05-24", true); err != nil {
		t.Fatal(err)
	}
	run2, err := c.RunDaily(context.Background(), day, false)
	if err != nil {
		t.Fatalf("second forced RunDaily: %v", err)
	}
	mu.Lock()
	run2Calls := dailyCalls
	run2Logs := slices.Clone(logs)
	mu.Unlock()
	if run2Calls != 0 || run2.Counts["digest_replayed"] != 3 || run2.Counts["digest_unparsed_requeued"] != 0 {
		t.Fatalf("run2 calls=%d counts=%v, want 0 calls and digest_replayed=3 unparsed_requeued=0", run2Calls, run2.Counts)
	}
	if !slices.ContainsFunc(run2Logs, func(s string) bool {
		return strings.Contains(s, "prefetched ") && strings.Contains(s, "(skipped_done=3)")
	}) {
		t.Fatalf("run2 logs missing bounded prefetch summary with skipped_done=3: %v", run2Logs)
	}
}
