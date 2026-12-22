package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/signals"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestConfigModelFallbackBaselineAndRoute pins the default route (empty models, nil Route)
// and verifies model_fallback parsing and slice isolation.
func TestConfigModelFallbackBaselineAndRoute(t *testing.T) {
	d := Defaults()
	if len(d.ModelFallback) != 0 || d.ModelLong != "" || d.ModelShort != "" {
		t.Fatalf("Defaults() model fields = long:%q short:%q fallback:%v, want all empty", d.ModelLong, d.ModelShort, d.ModelFallback)
	}
	if rt := d.Route(); rt != nil {
		t.Fatalf("default route with empty models = %+v, want nil", rt)
	}

	c, err := ParseConfig([]byte(`{"model_long":"synth-long","model_short":"synth-short","model_fallback":["synth-fb-1","synth-fb-2"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.ModelFallback, []string{"synth-fb-1", "synth-fb-2"}) {
		t.Fatalf("ModelFallback = %v", c.ModelFallback)
	}
	rt2 := c.Route()
	if rt2 == nil || rt2.Long != "synth-long" || rt2.Short != "synth-short" ||
		!slices.Equal(rt2.Fallback, []string{"synth-fb-1", "synth-fb-2"}) || rt2.LongAbove != 16000 || rt2.Timeout != 180 {
		t.Fatalf("Route() = %+v", rt2)
	}
	// Mutating Config after Route() must not affect the built immutable Route.
	c.ModelFallback[0] = "mutated"
	if rt2.Fallback[0] != "synth-fb-1" {
		t.Fatalf("Route().Fallback aliased Config slice: %v", rt2.Fallback)
	}
}

type synthBackfillKB struct {
	day     string
	entries []wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *synthBackfillKB) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (s *synthBackfillKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := s.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (s *synthBackfillKB) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if r, ok := s.days[chat+"@"+day]; ok {
		return r, nil
	}
	return wire.KBDayResult{Day: day}, nil
}
func (s *synthBackfillKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return s.entries, nil
}
func (s *synthBackfillKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (s *synthBackfillKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Synth Owner"}, nil
}

type synthSignalsHub struct {
	hubapi.None
	sessions []hubapi.Session
	items    map[string][]hubapi.Item
}

func (h *synthSignalsHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return h.sessions, nil
}
func (h *synthSignalsHub) Items(_ context.Context, _, session string, _ hubapi.ItemsQuery) ([]hubapi.Item, error) {
	return h.items[session], nil
}
func (h *synthSignalsHub) Interactions(context.Context, hubapi.InteractionsQuery) ([]hubapi.Interaction, error) {
	return nil, nil
}
func (h *synthSignalsHub) Todos(context.Context, time.Time) ([]hubapi.Todo, error) { return nil, nil }
func (h *synthSignalsHub) Memories(context.Context, bool) ([]hubapi.MemoryFile, error) {
	return nil, nil
}

type recordedDailyCall struct {
	chat   string
	lines  []int
	models []string
}

// buildBackfillFixture creates an isolated synthetic day (2026-05-15) whose stored Done answers all
// carry an earlier prompt version (daily/20, below current schema.DailyPrompt):
//   - chats/synth-alpha (lines 1..6): digested whole under daily/20
//   - chats/synth-beta (lines 1..16): split under daily/20 where 1..8 and 9..12 succeeded under daily/20,
//     while leaf 13..16 was refused and skipped (no Done record for 1..16, 9..16, or 13..16)
//   - signals session agents/synth-host/synth-sess: msg seq 2 already kept in State.Corrections;
//     msg seq 4 refused in a prior run and recorded content-free in signals.json.
func buildBackfillFixture(t *testing.T, fallback []string) (*Curator, *model.Route, *[]recordedDailyCall, *sync.Mutex, string) {
	t.Helper()
	const rerunDay = "2026-05-15"
	const priorPrompt = "daily/20"
	const leafRefuseMarker = "SYNTH_LEAF_REFUSE_14"
	const corrRefuseMarker = "SYNTH_CORR_REFUSE_04"

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dayBase := time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC)

	makeChat := func(id, name string) (wire.KBEntry, wire.KBDetail) {
		meta, _ := json.Marshal(map[string]any{"id": id, "source": "persona", "kind": "assistant", "name": name, "mine": true})
		return wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: dayBase, Source: "persona", Extra: "assistant"},
			wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
	}
	eAlpha, dAlpha := makeChat("synth-alpha", "Synth Alpha Garden")
	eBeta, dBeta := makeChat("synth-beta", "Synth Beta Bakery")

	alphaMsgs := []wire.KBDayMessage{
		{N: 1, Text: "10:00 我: 以后给迷迭香浇水前先确认表土已干透。"},
		{N: 2, Text: "10:01 助手: 好的，浇水前先确认表土干燥。"},
		{N: 3, Text: "10:02 我: 薄荷每天早上晒两小时太阳。"},
		{N: 4, Text: "10:03 助手: 收到，已记录光照安排。"},
		{N: 5, Text: "10:04 我: 花盆底托不要积水。"},
		{N: 6, Text: "10:05 助手: 明白，保持底托干燥。"},
	}
	betaMsgs := make([]wire.KBDayMessage, 16)
	for i := 0; i < 16; i++ {
		n := i + 1
		if n == 14 {
			betaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 我: 以后烘烤酸面包前一律预热烤箱 %s。", i, leafRefuseMarker)}
		} else if n%2 == 1 {
			betaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 我: 烘焙步骤 %d 保持室温发酵。", i, n)}
		} else {
			betaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 助手: 收到步骤 %d 的说明。", i, n)}
		}
	}
	kb := &synthBackfillKB{
		day:     rerunDay,
		entries: []wire.KBEntry{eAlpha, eBeta},
		details: map[string]wire.KBDetail{"chats/synth-alpha": dAlpha, "chats/synth-beta": dBeta},
		days: map[string]wire.KBDayResult{
			"synth-alpha@" + rerunDay: {Day: rerunDay, Messages: alphaMsgs},
			"synth-beta@" + rerunDay:  {Day: rerunDay, Messages: betaMsgs},
		},
	}

	sigHub := &synthSignalsHub{
		sessions: []hubapi.Session{{ID: "synth-sess", Machine: "synth-host", Started: dayBase, Updated: dayBase.Add(time.Hour), Assistant: true}},
		items: map[string][]hubapi.Item{
			"synth-sess": {
				{Seq: 1, At: dayBase.Add(1 * time.Minute), Kind: "agent", Text: "Synth Alpha draft 1"},
				{Seq: 2, At: dayBase.Add(2 * time.Minute), Kind: "user", Text: "不要再给多肉植物每天浇水"},
				{Seq: 3, At: dayBase.Add(3 * time.Minute), Kind: "agent", Text: "Synth Alpha draft 2"},
				{Seq: 4, At: dayBase.Add(4 * time.Minute), Kind: "user", Text: "不要再忘记发酵计时 " + corrRefuseMarker},
			},
		},
	}

	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.AdmitAllBelowTokens = 0
	cfg.Graph = false
	cfg.ModelLong = "claude-sonnet-5-5"
	cfg.ModelShort = "claude-haiku-5-5"
	cfg.ModelFallback = slices.Clone(fallback)

	now := time.Date(2026, 5, 20, 5, 0, 0, 0, time.UTC)
	rt := cfg.Route()
	rt.Stats = model.OpenStats(dir, now)
	rt.Stats.Loc = time.UTC
	rt.Now = func() time.Time { return now }

	var mu sync.Mutex
	var dailyCalls []recordedDailyCall

	wireCall := func(_ context.Context, params, out any) error {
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

		if p.Label == "daily" {
			var in schema.DailyInput
			_ = json.Unmarshal([]byte(userText), &in)
			ns := make([]int, len(in.Lines))
			for i, l := range in.Lines {
				ns[i] = l.N
			}
			mu.Lock()
			dailyCalls = append(dailyCalls, recordedDailyCall{chat: in.Chat, lines: ns, models: slices.Clone(p.Models)})
			mu.Unlock()
		}

		// Simulate Hub trying candidate models in order: primary refuses leafRefuseMarker and corrRefuseMarker,
		// while fallback model "synth-fb" answers cleanly.
		type attemptWire struct {
			Model   string  `json:"model"`
			Code    string  `json:"code"`
			Message string  `json:"message"`
			Seconds float64 `json:"seconds"`
		}
		var attempts []attemptWire
		var lastErr error
		for _, cand := range p.Models {
			isPrimary := cand != "synth-fb"
			if isPrimary && (strings.Contains(userText, leafRefuseMarker) || strings.Contains(userText, corrRefuseMarker)) {
				errMsg := "model.complete: ai: the model declined to answer"
				lastErr = &ext.Error{Code: wire.ModelErrorCodeModelRefused, Message: errMsg}
				attempts = append(attempts, attemptWire{Model: cand, Code: wire.ModelErrorCodeModelRefused, Message: errMsg, Seconds: 1})
				continue
			}
			replyText := `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
			switch p.Label {
			case "daily":
				if strings.Contains(userText, leafRefuseMarker) {
					outObj := schema.DailyOutput{
						Summary: []schema.Point{},
						Observations: []schema.Observation{{
							Facet:      "interaction",
							Text:       "烘烤酸面包前必须先预热烤箱",
							Situation:  "准备烘烤酸面包",
							Choice:     "烘烤前先预热烤箱",
							Domain:     entry.Work,
							Confidence: "high",
							Impact:     schema.ObsImpact{Moment: "every_turn", Action: "给酸面包食谱步骤时先提示预热烤箱"},
							Evidence:   []schema.Evidence{{N: 14, Quote: "烘烤酸面包前一律预热烤箱"}},
						}},
					}
					rb, _ := json.Marshal(outObj)
					replyText = string(rb)
				}
			case "signals_correct":
				var in struct {
					Messages []struct {
						I    int    `json:"i"`
						Text string `json:"text"`
					} `json:"messages"`
				}
				_ = json.Unmarshal([]byte(userText), &in)
				type v struct {
					I          int    `json:"i"`
					Correction bool   `json:"correction"`
					IssueKey   string `json:"issue_key"`
					IssueText  string `json:"issue_text"`
				}
				vs := make([]v, 0, len(in.Messages))
				for _, m := range in.Messages {
					vs = append(vs, v{I: m.I, Correction: true, IssueKey: fmt.Sprintf("synth-corr-%d", m.I), IssueText: "发酵计时提醒要求"})
				}
				rb, _ := json.Marshal(map[string]any{"verdicts": vs})
				replyText = string(rb)
			case "signals_issues":
				replyText = `{"groups":[]}`
			case "signals_dig":
				replyText = `{"decisions":[]}`
			case "consolidate":
				var in struct {
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
				}
				_ = json.Unmarshal([]byte(userText), &in)
				type dec struct {
					Item   string `json:"item"`
					Action string `json:"action"`
					Reason string `json:"reason"`
				}
				ds := make([]dec, 0, len(in.Items))
				for _, it := range in.Items {
					ds = append(ds, dec{Item: it.ID, Action: "standalone", Reason: "synth"})
				}
				rb, _ := json.Marshal(map[string]any{"decisions": ds})
				replyText = string(rb)
			case "export_rewrite":
				replyText = `{"items":[]}`
			case "export_emptiness":
				replyText = `{"verdicts":[]}`
			case "profile_synth":
				replyText = `{"summary":"Synth Owner gardening and baking summary."}`
			}
			res := struct {
				wire.ModelCompleteResult
				Candidate string        `json:"candidate,omitempty"`
				Attempts  []attemptWire `json:"attempts,omitempty"`
			}{
				ModelCompleteResult: wire.ModelCompleteResult{Text: replyText, Model: cand, StopReason: "end_turn"},
				Candidate:           cand,
				Attempts:            attempts,
			}
			rb, _ := json.Marshal(res)
			return json.Unmarshal(rb, out)
		}
		if len(p.Models) == 1 {
			return lastErr
		}
		data, _ := json.Marshal(map[string]any{"attempts": attempts})
		return &ext.Error{Code: "model_candidates_failed", Message: "model.complete: every candidate failed", Data: data}
	}

	c := &Curator{
		Src:     kb,
		Hub:     sigHub,
		Model:   model.Hub{Extension: "enkeep-memory", Route: rt, TestCall: wireCall},
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Workers: 4, // exercises both prefetch and sequential daily paths
	}

	// Seed prior-prompt (daily/20) Done records matching exact line signatures:
	// - synth-alpha: whole unit (1..6)
	// - synth-beta: split sub-batches 1..8 and 9..12 (leaf 13..16 intentionally missing -> previously refused/skipped)
	seedPriorDone := func(chatID string, msgs []wire.KBDayMessage, fromN, toN int, part string, answer string) {
		u := &Unit{Ref: "chats/" + chatID, Entity: "chats", Day: rerunDay, Meta: kbsrc.Meta{ID: chatID, Kind: "assistant", Name: chatID}}
		d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
		for _, m := range msgs {
			l := voice.Relabel(norm.Parse(m.N, m.Text))
			u.Lines = append(u.Lines, l)
			if m.N >= fromN && m.N <= toN {
				d.Shown[m.N] = true
			}
		}
		sig := dailyLineSignature(u, d, nil, dailyKind(u))
		key := hash("daily", u.Ref, rerunDay, sig, priorPrompt, "zh-Hans")[:20]
		rawPath, rerr := st.PutRaw(key, []byte(answer))
		if rerr != nil {
			t.Fatal(rerr)
		}
		shown := make([]int, 0, toN-fromN+1)
		for n := fromN; n <= toN; n++ {
			shown = append(shown, n)
		}
		st.PutDone(&store.Done{
			Key:     key,
			Step:    "daily",
			Chat:    u.Ref,
			Day:     rerunDay,
			At:      "2026-05-16T03:30:00Z",
			Raw:     rawPath,
			Shown:   shown,
			Prompt:  priorPrompt,
			Ruleset: schema.Ruleset,
			Part:    part,
			Tier:    triage.TierOwn,
		})
	}
	alphaAnswer, _ := json.Marshal(schema.DailyOutput{
		Summary: []schema.Point{},
		Observations: []schema.Observation{{
			Facet:      "interaction",
			Text:       "给迷迭香浇水前先确认表土干透",
			Situation:  "照顾迷迭香盆栽",
			Choice:     "浇水前先确认表土干透",
			Domain:     entry.Work,
			Confidence: "high",
			Impact:     schema.ObsImpact{Moment: "every_turn", Action: "提醒浇迷迭香前先检查表土是否干透"},
			Evidence:   []schema.Evidence{{N: 1, Quote: "给迷迭香浇水前先确认表土已干透"}},
		}},
	})
	emptyAnswer := `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
	seedPriorDone("synth-alpha", alphaMsgs, 1, 6, "", string(alphaAnswer))
	seedPriorDone("synth-beta", betaMsgs, 1, 8, "1-8", emptyAnswer)
	seedPriorDone("synth-beta", betaMsgs, 9, 12, "9-12", emptyAnswer)

	// Seed prior signals state so:
	// - seq 2 is already kept in st.Corrections
	// - seq 4 is refused on its own single-item call and leaves a content-free RefusedCandidate in signals.json.
	priorRoute := &model.Route{Short: "claude-haiku-5-5"}
	keptOnlyHub := &synthSignalsHub{
		sessions: sigHub.sessions,
		items: map[string][]hubapi.Item{
			"synth-sess": sigHub.items["synth-sess"][:2],
		},
	}
	if _, err := signals.Run(context.Background(), st.S, rerunDay, signals.Options{
		Hub:   keptOnlyHub,
		Model: model.Hub{Route: priorRoute, TestCall: wireCall},
		Lang:  "zh-Hans",
		Loc:   time.UTC,
		Now:   func() time.Time { return dayBase.Add(time.Hour) },
		Dir:   dir,
	}); err != nil {
		t.Fatalf("seed prior kept signals.Run: %v", err)
	}
	priorRes, err := signals.Run(context.Background(), st.S, rerunDay, signals.Options{
		Hub:   sigHub,
		Model: model.Hub{Route: priorRoute, TestCall: wireCall},
		Lang:  "zh-Hans",
		Loc:   time.UTC,
		Now:   func() time.Time { return dayBase.Add(2 * time.Hour) },
		Dir:   dir,
	})
	if err != nil {
		t.Fatalf("seed prior signals.Run: %v", err)
	}
	if priorRes.RefusedSkipped != 1 || len(st.S.Corrections) != 1 {
		t.Fatalf("prior signals seed unexpected: res=%+v corrections=%d", priorRes, len(st.S.Corrections))
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	// Reset dailyCalls recorded during setup (should already be empty).
	mu.Lock()
	dailyCalls = nil
	mu.Unlock()

	return c, rt, &dailyCalls, &mu, dir
}

// TestForcedRerunCrossPromptBackfillOnlyRefusedLeafAndSignals verifies cross-prompt forced-rerun backfill:
//  1. With model_fallback set: forced rerun of an older-prompt (daily/20) day on current schema.DailyPrompt replays
//     all stored daily/20 units and split sub-batches with zero model calls (preserving daily/20
//     provenance), keeps prefetch cache hits when replay updates ledger-state.json, calls the model
//     ONLY for the single previously-refused leaf (lines 13..16), does not duplicate already-kept
//     corrections, and re-judges + clears the previously-refused candidate.
//  2. Control with empty model_fallback: calls ONLY the single refused leaf (lines 13..16) exactly
//     twice (prefetch + sequential batch) with the exact single baseline model, skips it again, and
//     leaves the refused correction trace intact without duplicating kept corrections.
//  3. Control without force: re-extracts the whole day with current schema.DailyPrompt (unchanged).
//  4. Current-prompt split children beat an older-prompt whole parent.
//  5. A prior-prompt Done key whose raw answer file is missing on disk is treated as unmatched,
//     re-sent to the model, and counted in run.Counts, run.Notes, model-routes.json, and CostLines.
//  6. Misaligned historical batch boundaries re-send the whole chunk cleanly without dropping lines.
func TestForcedRerunCrossPromptBackfillOnlyRefusedLeafAndSignals(t *testing.T) {
	const rerunDay = "2026-05-15"

	t.Run("with fallback model recovers only refused leaf and refused correction", func(t *testing.T) {
		c, rt, dailyCalls, mu, dir := buildBackfillFixture(t, []string{"synth-fb"})
		ledgerPath := filepath.Join(dir, ledger.File)
		if _, err := os.Stat(ledgerPath); !os.IsNotExist(err) {
			t.Fatalf("expected no ledger-state.json before Stage 2, got err=%v", err)
		}
		if _, err := c.QueueRerun(rerunDay, rerunDay, "2026-05-20", true); err != nil {
			t.Fatalf("QueueRerun force: %v", err)
		}
		run, err := c.RunDaily(context.Background(), rerunDay, false)
		if err != nil {
			t.Fatalf("RunDaily: %v", err)
		}
		// Prove Stage 2 replay genuinely created/wrote ledger-state.json while the ledger snapshot kept
		// prefetch request keys stable (exact single daily call below).
		if fi, err := os.Stat(ledgerPath); err != nil || fi.Size() == 0 {
			t.Fatalf("expected Stage 2 replay to write non-empty ledger-state.json, stat=%v err=%v", fi, err)
		}

		mu.Lock()
		gotDaily := slices.Clone(*dailyCalls)
		mu.Unlock()
		if len(gotDaily) != 1 {
			t.Fatalf("daily model calls = %d (%+v), want exactly 1 (only the skipped leaf)", len(gotDaily), gotDaily)
		}
		if gotDaily[0].chat != "chats/synth-beta" || !slices.Equal(gotDaily[0].lines, []int{13, 14, 15, 16}) {
			t.Fatalf("daily call = %+v, want chats/synth-beta lines [13 14 15 16]", gotDaily[0])
		}
		if !slices.Equal(gotDaily[0].models, []string{"claude-sonnet-5-5", "synth-fb"}) {
			t.Fatalf("daily wire models = %v, want [claude-sonnet-5-5 synth-fb]", gotDaily[0].models)
		}

		if run.Counts["digest_replayed"] != 3 || run.Counts["digest_replayed_prior_prompt"] != 3 || run.Counts["digested"] != 1 {
			t.Fatalf("digest counts = %v, want replayed=3 prior_prompt=3 digested=1", run.Counts)
		}

		// Verify prior daily/20 entry kept its daily/20 OriginVersion while newly extracted leaf carries schema.DailyPrompt.
		var sawPrior, sawNew bool
		for _, e := range c.St.S.Entries {
			if e == nil {
				continue
			}
			if e.Text == "给迷迭香浇水前先确认表土干透" {
				sawPrior = true
				if e.OriginVersion != "daily/20@"+schema.Ruleset {
					t.Fatalf("replayed entry OriginVersion = %q, want daily/20@%s", e.OriginVersion, schema.Ruleset)
				}
			}
			if e.Text == "烘烤酸面包前必须先预热烤箱" {
				sawNew = true
				if e.OriginVersion != schema.DailyPrompt+"@"+schema.Ruleset {
					t.Fatalf("new leaf entry OriginVersion = %q, want %s@%s", e.OriginVersion, schema.DailyPrompt, schema.Ruleset)
				}
			}
		}
		if !sawPrior || !sawNew {
			t.Fatalf("expected both replayed prior entry (%v) and newly recovered leaf entry (%v)", sawPrior, sawNew)
		}

		// Corrections: 1 already kept was NOT duplicated; 1 previously refused was re-judged and recovered.
		if len(c.St.S.Corrections) != 2 || run.Counts["signal_corrections"] != 1 {
			t.Fatalf("corrections total=%d new=%d, want 2/1 (%+v)", len(c.St.S.Corrections), run.Counts["signal_corrections"], c.St.S.Corrections)
		}
		pending, err := signals.Refused(dir)
		if err != nil || len(pending) != 0 {
			t.Fatalf("pending refused after recovery = %+v err=%v, want empty", pending, err)
		}
		// Day must not be stamped as digested with current schema.DailyPrompt when prior-prompt Done was replayed.
		if slices.Contains(c.St.S.Reruns, rerunDay+"@"+schema.DailyPrompt) {
			t.Fatalf("State.Reruns unexpectedly contains %s@%s", rerunDay, schema.DailyPrompt)
		}

		snap := rt.Stats.Snapshot()
		dc := snap.Days["2026-05-20"]
		if dc == nil || dc.RefusedFallbacks["daily"] != 1 || dc.RefusedFallbacks["signals_correct"] != 1 {
			t.Fatalf("day refused_fallbacks = %+v, want daily=1 signals_correct=1", dc)
		}
	})

	t.Run("empty fallback control sends only refused leaf with single baseline model", func(t *testing.T) {
		c, rt, dailyCalls, mu, dir := buildBackfillFixture(t, nil)
		if _, err := c.QueueRerun(rerunDay, rerunDay, "2026-05-20", true); err != nil {
			t.Fatalf("QueueRerun force: %v", err)
		}
		run, err := c.RunDaily(context.Background(), rerunDay, false)
		if err != nil {
			t.Fatalf("RunDaily: %v", err)
		}

		mu.Lock()
		gotDaily := slices.Clone(*dailyCalls)
		mu.Unlock()
		// Prefetch calls the refused leaf once and returns ErrRefused directly to the consumer without re-sending.
		// Pin exact call count = 1, ONLY for the missing leaf [13 14 15 16] with exact single baseline model.
		if len(gotDaily) != 1 {
			t.Fatalf("control daily calls = %d (%+v), want exactly 1 (prefetch refusal must not retry)", len(gotDaily), gotDaily)
		}
		for _, dc := range gotDaily {
			if dc.chat != "chats/synth-beta" || !slices.Equal(dc.lines, []int{13, 14, 15, 16}) {
				t.Fatalf("control daily call touched non-leaf lines: %+v", dc)
			}
			if !slices.Equal(dc.models, []string{"claude-sonnet-5-5"}) {
				t.Fatalf("empty fallback wire models = %v, want [claude-sonnet-5-5]", dc.models)
			}
		}
		if run.Counts["digest_replayed"] != 3 || run.Counts["digest_replayed_prior_prompt"] != 3 || run.Counts["digested"] != 0 {
			t.Fatalf("control digest counts = %v", run.Counts)
		}
		if run.Counts["daily_refused"] != 1 || run.Counts["daily_refused_skipped"] != 1 || run.Counts["daily_refused_lines"] != 4 {
			t.Fatalf("control daily refusal counts = %v", run.Counts)
		}
		if run.Counts["signals_correct_refused"] != 1 || run.Counts["signals_correct_refused_skipped"] != 1 {
			t.Fatalf("control signals refusal counts = %v", run.Counts)
		}
		if len(c.St.S.Corrections) != 1 {
			t.Fatalf("already-kept correction count changed: %d", len(c.St.S.Corrections))
		}
		pending, err := signals.Refused(dir)
		if err != nil || len(pending) != 1 || !slices.Equal(pending[0].Models, []string{"claude-haiku-5-5"}) {
			t.Fatalf("control pending refused = %+v err=%v", pending, err)
		}
		if !slices.ContainsFunc(run.Refusals, func(r store.Refusal) bool {
			return r.Step == "signals_correct" && r.Outcome == store.RefusalSkipped
		}) {
			t.Fatalf("run.Refusals missing signals_correct skipped record: %+v", run.Refusals)
		}
		snap := rt.Stats.Snapshot()
		if dc := snap.Days["2026-05-20"]; dc == nil || dc.Refusals["daily"] != 1 || dc.Refusals["signals_correct"] != 1 {
			t.Fatalf("control day refusals = %+v, want daily=1 signals_correct=1", dc)
		}
	})

	t.Run("non-forced rerun keeps re-extracting whole day under current prompt", func(t *testing.T) {
		c, _, dailyCalls, mu, _ := buildBackfillFixture(t, []string{"synth-fb"})
		// Do NOT add rerunDay to ForceReruns: normal prompt-upgrade rerun path.
		run, err := c.RunDaily(context.Background(), rerunDay, false)
		if err != nil {
			t.Fatalf("RunDaily non-forced: %v", err)
		}
		mu.Lock()
		gotDaily := slices.Clone(*dailyCalls)
		mu.Unlock()
		if len(gotDaily) != 2 || run.Counts["digest_replayed"] != 0 || run.Counts["digest_replayed_prior_prompt"] != 0 {
			t.Fatalf("non-forced rerun: calls=%d (%+v) counts=%v, want 2 calls and 0 replayed", len(gotDaily), gotDaily, run.Counts)
		}
	})

	t.Run("current prompt split children beat older prompt whole parent", func(t *testing.T) {
		c, _, dailyCalls, mu, _ := buildBackfillFixture(t, []string{"synth-fb"})
		// Reconstruct synth-beta messages to seed BOTH a daily/20 whole parent (1..16) AND newer schema.DailyPrompt
		// split children (1..8 and 9..12), leaving 13..16 missing.
		betaDay, err := c.Src.Day(context.Background(), "synth-beta", rerunDay)
		if err != nil {
			t.Fatal(err)
		}
		seedBeta := func(prompt string, fromN, toN int, part, answer string) {
			u := &Unit{Ref: "chats/synth-beta", Entity: "chats", Day: rerunDay, Meta: kbsrc.Meta{ID: "synth-beta", Kind: "assistant", Name: "synth-beta"}}
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
			for _, m := range betaDay.Messages {
				l := voice.Relabel(norm.Parse(m.N, m.Text))
				u.Lines = append(u.Lines, l)
				if m.N >= fromN && m.N <= toN {
					d.Shown[m.N] = true
				}
			}
			sig := dailyLineSignature(u, d, nil, dailyKind(u))
			key := hash("daily", u.Ref, rerunDay, sig, prompt, "zh-Hans")[:20]
			rawPath, rerr := c.St.PutRaw(key, []byte(answer))
			if rerr != nil {
				t.Fatal(rerr)
			}
			shown := make([]int, 0, toN-fromN+1)
			for n := fromN; n <= toN; n++ {
				shown = append(shown, n)
			}
			c.St.PutDone(&store.Done{
				Key: key, Step: "daily", Chat: u.Ref, Day: rerunDay, At: "2026-05-16T04:00:00Z",
				Raw: rawPath, Shown: shown, Prompt: prompt, Ruleset: schema.Ruleset, Part: part, Tier: triage.TierOwn,
			})
		}
		oldParentAns, _ := json.Marshal(schema.DailyOutput{
			Summary: []schema.Point{},
			Observations: []schema.Observation{{
				Facet:      "interaction",
				Text:       "旧版本整块记录不该覆盖新版子块",
				Situation:  "发酵面团",
				Choice:     "旧版本整块记录",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "按旧版本整块步骤提示发酵温度"},
				Evidence:   []schema.Evidence{{N: 1, Quote: "烘焙步骤 1 保持室温发酵"}},
			}},
		})
		newChildAns, _ := json.Marshal(schema.DailyOutput{
			Summary: []schema.Point{},
			Observations: []schema.Observation{{
				Facet:      "interaction",
				Text:       "新版子块记录优先于旧版整块",
				Situation:  "发酵面团",
				Choice:     "新版子块记录",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "按新版子块步骤提示室温发酵"},
				Evidence:   []schema.Evidence{{N: 1, Quote: "烘焙步骤 1 保持室温发酵"}},
			}},
		})
		emptyAnswer := `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
		seedBeta("daily/20", 1, 16, "", string(oldParentAns))
		seedBeta(schema.DailyPrompt, 1, 8, "1-8", string(newChildAns))
		seedBeta(schema.DailyPrompt, 9, 12, "9-12", emptyAnswer)
		if err := c.St.Save(); err != nil {
			t.Fatal(err)
		}

		if _, err := c.QueueRerun(rerunDay, rerunDay, "2026-05-20", true); err != nil {
			t.Fatalf("QueueRerun force: %v", err)
		}
		run, err := c.RunDaily(context.Background(), rerunDay, false)
		if err != nil {
			t.Fatalf("RunDaily: %v", err)
		}
		mu.Lock()
		gotDaily := slices.Clone(*dailyCalls)
		mu.Unlock()
		if len(gotDaily) != 1 || gotDaily[0].chat != "chats/synth-beta" || !slices.Equal(gotDaily[0].lines, []int{13, 14, 15, 16}) {
			t.Fatalf("daily calls = %+v, want single call for chats/synth-beta [13 14 15 16]", gotDaily)
		}
		// synth-alpha replays daily/20 (1 prior_prompt); synth-beta 1-8 and 9-12 replay schema.DailyPrompt (0 prior_prompt).
		if run.Counts["digest_replayed"] != 3 || run.Counts["digest_replayed_prior_prompt"] != 1 || run.Counts["digested"] != 1 {
			t.Fatalf("digest counts = %v, want replayed=3 prior_prompt=1 digested=1", run.Counts)
		}
		var sawNewChild, sawOldParent bool
		for _, e := range c.St.S.Entries {
			if e == nil {
				continue
			}
			if e.Text == "新版子块记录优先于旧版整块" {
				sawNewChild = true
				if e.OriginVersion != schema.DailyPrompt+"@"+schema.Ruleset {
					t.Fatalf("new child OriginVersion = %q, want %s@%s", e.OriginVersion, schema.DailyPrompt, schema.Ruleset)
				}
			}
			if e.Text == "旧版本整块记录不该覆盖新版子块" {
				sawOldParent = true
			}
		}
		if !sawNewChild || sawOldParent {
			t.Fatalf("expected current-prompt child (%v) and no older parent regression (%v)", sawNewChild, sawOldParent)
		}
	})

	t.Run("missing raw file for prior and current prompt done re-sends and counts in cost line", func(t *testing.T) {
		const dayMiss = "2026-05-15"
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		dayBase := time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC)
		makeChat := func(id, name string) (wire.KBEntry, wire.KBDetail) {
			meta, _ := json.Marshal(map[string]any{"id": id, "source": "persona", "kind": "assistant", "name": name, "mine": true})
			return wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: dayBase, Source: "persona", Extra: "assistant"},
				wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
		}
		eAlpha, dAlpha := makeChat("synth-alpha", "Synth Alpha Garden")
		eBeta, dBeta := makeChat("synth-beta", "Synth Beta Bakery")
		alphaMsgs := []wire.KBDayMessage{
			{N: 1, Text: "10:00 我: 给罗勒浇水前先确认表土干燥。"},
			{N: 2, Text: "10:01 助手: 收到，先检查表土。"},
			{N: 3, Text: "10:02 我: 花盆放在朝南窗台。"},
			{N: 4, Text: "10:03 助手: 好的，记下窗台位置。"},
			{N: 5, Text: "10:04 我: 每周施一次稀薄液肥。"},
			{N: 6, Text: "10:05 助手: 明白。"},
		}
		betaMsgs := make([]wire.KBDayMessage, 16)
		for i := 0; i < 16; i++ {
			n := i + 1
			if n%2 == 1 {
				betaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 我: 揉面步骤 %d 保持低温。", i, n)}
			} else {
				betaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("11:%02d 助手: 收到步骤 %d。", i, n)}
			}
		}
		kb := &synthBackfillKB{
			day:     dayMiss,
			entries: []wire.KBEntry{eAlpha, eBeta},
			details: map[string]wire.KBDetail{"chats/synth-alpha": dAlpha, "chats/synth-beta": dBeta},
			days: map[string]wire.KBDayResult{
				"synth-alpha@" + dayMiss: {Day: dayMiss, Messages: alphaMsgs},
				"synth-beta@" + dayMiss:  {Day: dayMiss, Messages: betaMsgs},
			},
		}
		seedDone := func(chatID string, msgs []wire.KBDayMessage, prompt string, fromN, toN int, part string, deleteRaw bool) {
			u := &Unit{Ref: "chats/" + chatID, Entity: "chats", Day: dayMiss, Meta: kbsrc.Meta{ID: chatID, Kind: "assistant", Name: chatID}}
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
			var shown []int
			for _, m := range msgs {
				u.Lines = append(u.Lines, voice.Relabel(norm.Parse(m.N, m.Text)))
				if m.N >= fromN && m.N <= toN {
					d.Shown[m.N] = true
					shown = append(shown, m.N)
				}
			}
			sig := dailyLineSignature(u, d, nil, dailyKind(u))
			key := hash("daily", u.Ref, dayMiss, sig, prompt, "zh-Hans")[:20]
			rawPath, rerr := st.PutRaw(key, []byte(`{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`))
			if rerr != nil {
				t.Fatal(rerr)
			}
			st.PutDone(&store.Done{
				Key: key, Step: "daily", Chat: u.Ref, Day: dayMiss, At: "2026-05-16T03:30:00Z",
				Raw: rawPath, Shown: shown, Prompt: prompt, Ruleset: schema.Ruleset, Part: part, Tier: triage.TierOwn,
			})
			if deleteRaw {
				if err := os.Remove(filepath.Join(dir, "raw", filepath.Base(rawPath))); err != nil {
					t.Fatal(err)
				}
			}
		}
		// 1) synth-alpha [1..6]: ONLY prior prompt (daily/20) Done with missing raw.
		seedDone("synth-alpha", alphaMsgs, "daily/20", 1, 6, "", true)
		// 2) synth-beta [1..8]: ONLY current prompt (schema.DailyPrompt) Done with missing raw.
		seedDone("synth-beta", betaMsgs, schema.DailyPrompt, 1, 8, "1-8", true)
		// 3) synth-beta [9..12]: intact prior prompt (daily/20) -> replayed; [13..16]: never answered.
		seedDone("synth-beta", betaMsgs, "daily/20", 9, 12, "9-12", false)
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}

		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.Language = "zh-Hans"
		cfg.AdmitAllBelowTokens = 0
		cfg.Graph = false
		cfg.ModelLong = "synth-long"
		cfg.ModelShort = "synth-short"
		now := time.Date(2026, 5, 20, 5, 0, 0, 0, time.UTC)
		rt := cfg.Route()
		rt.Stats = model.OpenStats(dir, now)
		rt.Stats.Loc = time.UTC
		rt.Now = func() time.Time { return now }

		var mu sync.Mutex
		var gotDaily []recordedDailyCall
		c := &Curator{
			Src: kb,
			Model: model.Hub{
				Extension: "enkeep-memory",
				Route:     rt,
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
					if p.Label == "daily" && len(p.Messages) > 0 {
						var in schema.DailyInput
						_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
						ns := make([]int, len(in.Lines))
						for i, l := range in.Lines {
							ns[i] = l.N
						}
						mu.Lock()
						gotDaily = append(gotDaily, recordedDailyCall{chat: in.Chat, lines: ns, models: slices.Clone(p.Models)})
						mu.Unlock()
					}
					cand := "claude-sonnet-5-5"
					if len(p.Models) > 0 {
						cand = p.Models[0]
					}
					res := struct {
						wire.ModelCompleteResult
						Candidate string `json:"candidate,omitempty"`
					}{
						ModelCompleteResult: wire.ModelCompleteResult{
							Text: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`, Model: cand, StopReason: "end_turn",
						},
						Candidate: cand,
					}
					rb, _ := json.Marshal(res)
					return json.Unmarshal(rb, out)
				},
			},
			St:      st,
			Cfg:     cfg,
			Loc:     time.UTC,
			Now:     func() time.Time { return now },
			Workers: 4,
		}
		if _, err := c.QueueRerun(dayMiss, dayMiss, "2026-05-20", true); err != nil {
			t.Fatalf("QueueRerun force: %v", err)
		}
		run, err := c.RunDaily(context.Background(), dayMiss, false)
		if err != nil {
			t.Fatalf("RunDaily: %v", err)
		}
		mu.Lock()
		calls := slices.Clone(gotDaily)
		mu.Unlock()
		if len(calls) != 3 {
			t.Fatalf("daily calls = %d (%+v), want 3 (synth-alpha [1..6], synth-beta [1..8], synth-beta [13..16])", len(calls), calls)
		}
		var sawAlpha, sawBeta18, sawBeta1316 bool
		for _, dc := range calls {
			if dc.chat == "chats/synth-alpha" && slices.Equal(dc.lines, []int{1, 2, 3, 4, 5, 6}) {
				sawAlpha = true
			}
			if dc.chat == "chats/synth-beta" && slices.Equal(dc.lines, []int{1, 2, 3, 4, 5, 6, 7, 8}) {
				sawBeta18 = true
			}
			if dc.chat == "chats/synth-beta" && slices.Equal(dc.lines, []int{13, 14, 15, 16}) {
				sawBeta1316 = true
			}
		}
		if !sawAlpha || !sawBeta18 || !sawBeta1316 {
			t.Fatalf("expected synth-alpha [1..6], synth-beta [1..8], and synth-beta [13..16], got %+v", calls)
		}
		if run.Counts["digest_raw_missing"] != 2 || run.Counts["digested"] != 3 || run.Counts["digest_replayed"] != 1 || run.Counts["digest_replayed_prior_prompt"] != 1 {
			t.Fatalf("counts = %v, want raw_missing=2 digested=3 replayed=1 prior_prompt=1", run.Counts)
		}
		if !slices.ContainsFunc(run.Notes, func(s string) bool { return strings.Contains(s, "缺失原始答复") }) {
			t.Fatalf("run.Notes missing missing-raw notice: %v", run.Notes)
		}
		snap := rt.Stats.Snapshot()
		if dc := snap.Days["2026-05-20"]; dc == nil || dc.MissingRaw != 2 {
			t.Fatalf("model-routes day missing_raw = %+v, want 2", dc)
		}
		if line0 := snap.CostLines("2026-05-20")[0]; !strings.Contains(line0, "missing raw re-sent: 2.") {
			t.Fatalf("CostLines[0] = %q, want missing raw re-sent: 2.", line0)
		}
	})

	t.Run("initial ledger snapshot prevents duplicate call independent of unit order", func(t *testing.T) {
		const dayDelta = "2026-05-15"
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		dayBase := time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC)
		meta, _ := json.Marshal(map[string]any{"id": "synth-delta", "source": "persona", "kind": "assistant", "name": "Synth Delta Tea", "mine": true})
		eDelta := wire.KBEntry{Kind: "chats", ID: "synth-delta", Name: "Synth Delta Tea", Updated: dayBase, Source: "persona", Extra: "assistant"}
		dDelta := wire.KBDetail{Kind: "chats", ID: "synth-delta", Meta: meta}
		deltaMsgs := make([]wire.KBDayMessage, 16)
		for i := 0; i < 16; i++ {
			n := i + 1
			if n == 1 {
				deltaMsgs[i] = wire.KBDayMessage{N: n, Text: "15:00 我: 每次泡红茶前先温烫茶壶。"}
			} else if n%2 == 1 {
				deltaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("15:%02d 我: 冲泡步骤 %d 控制水温。", i, n)}
			} else {
				deltaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("15:%02d 助手: 收到冲泡步骤 %d。", i, n)}
			}
		}
		kb := &synthBackfillKB{
			day:     dayDelta,
			entries: []wire.KBEntry{eDelta},
			details: map[string]wire.KBDetail{"chats/synth-delta": dDelta},
			days:    map[string]wire.KBDayResult{"synth-delta@" + dayDelta: {Day: dayDelta, Messages: deltaMsgs}},
		}
		// Single unit chats/synth-delta: dailyForcedPlan ALWAYS processes 1..8 before 9..12 before 13..16,
		// independent of triage.Order. Replaying 1..8 writes a new rule to ledger-state.json mid-Stage-2.
		seedDelta := func(fromN, toN int, part, answer string) {
			u := &Unit{Ref: "chats/synth-delta", Entity: "chats", Day: dayDelta, Meta: kbsrc.Meta{ID: "synth-delta", Kind: "assistant", Name: "synth-delta"}}
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
			var shown []int
			for _, m := range deltaMsgs {
				u.Lines = append(u.Lines, voice.Relabel(norm.Parse(m.N, m.Text)))
				if m.N >= fromN && m.N <= toN {
					d.Shown[m.N] = true
					shown = append(shown, m.N)
				}
			}
			sig := dailyLineSignature(u, d, nil, dailyKind(u))
			key := hash("daily", u.Ref, dayDelta, sig, "daily/20", "zh-Hans")[:20]
			rawPath, rerr := st.PutRaw(key, []byte(answer))
			if rerr != nil {
				t.Fatal(rerr)
			}
			st.PutDone(&store.Done{
				Key: key, Step: "daily", Chat: u.Ref, Day: dayDelta, At: "2026-05-16T03:30:00Z",
				Raw: rawPath, Shown: shown, Prompt: "daily/20", Ruleset: schema.Ruleset, Part: part, Tier: triage.TierOwn,
			})
		}
		replayObsAns, _ := json.Marshal(schema.DailyOutput{
			Summary: []schema.Point{},
			Observations: []schema.Observation{{
				Facet:      "interaction",
				Text:       "每次泡红茶前先温烫茶壶",
				Situation:  "准备泡红茶",
				Choice:     "泡茶前先温烫茶壶",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "给红茶冲泡步骤时先提示温烫茶壶"},
				Evidence:   []schema.Evidence{{N: 1, Quote: "每次泡红茶前先温烫茶壶"}},
			}},
		})
		seedDelta(1, 8, "1-8", string(replayObsAns))
		seedDelta(9, 12, "9-12", `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`)
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}

		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.Language = "zh-Hans"
		cfg.AdmitAllBelowTokens = 0
		cfg.Graph = false
		var mu sync.Mutex
		var dailyUsers []string
		c := &Curator{
			Src: kb,
			Model: model.Hub{
				Route: cfg.Route(),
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
					if p.Label == "daily" && len(p.Messages) > 0 {
						mu.Lock()
						dailyUsers = append(dailyUsers, p.Messages[0].Content)
						mu.Unlock()
					}
					cand := "claude-sonnet-5-5"
					if len(p.Models) > 0 {
						cand = p.Models[0]
					}
					res := struct {
						wire.ModelCompleteResult
						Candidate string `json:"candidate,omitempty"`
					}{
						ModelCompleteResult: wire.ModelCompleteResult{
							Text: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`, Model: cand, StopReason: "end_turn",
						},
						Candidate: cand,
					}
					rb, _ := json.Marshal(res)
					return json.Unmarshal(rb, out)
				},
			},
			St:      st,
			Cfg:     cfg,
			Loc:     time.UTC,
			Now:     func() time.Time { return time.Date(2026, 5, 20, 5, 0, 0, 0, time.UTC) },
			Workers: 4,
		}
		if got := c.ledgerDigest(); got != "" {
			t.Fatalf("expected empty pre-Stage-2 ledger digest, got %q", got)
		}
		if _, err := c.QueueRerun(dayDelta, dayDelta, "2026-05-20", true); err != nil {
			t.Fatal(err)
		}
		run, err := c.RunDaily(context.Background(), dayDelta, false)
		if err != nil {
			t.Fatalf("RunDaily delta: %v", err)
		}
		mu.Lock()
		gotUsers := slices.Clone(dailyUsers)
		mu.Unlock()
		if len(gotUsers) != 1 {
			t.Fatalf("daily calls = %d, want 1 (Stage-2 ledger snapshot must prevent prefetch miss)", len(gotUsers))
		}
		if strings.Contains(gotUsers[0], `"ledger_digest"`) {
			t.Fatalf("prefetched daily request should not contain ledger_digest before replay")
		}
		if run.Counts["digest_replayed"] != 2 || run.Counts["digested"] != 1 {
			t.Fatalf("counts = %v, want replayed=2 digested=1", run.Counts)
		}
		// Prove live ledgerDigest changed during Stage 2 replay (so without the Stage-2 snapshot,
		// sequential digestRequestWithLexicon for 13..16 produces a different requestKey and would miss prefetch).
		if liveDigest := c.ledgerDigest(); liveDigest == "" {
			t.Fatal("expected 1..8 replay to populate ledger-state.json with a non-empty digest")
		}
		uDelta := &Unit{Ref: "chats/synth-delta", Entity: "chats", Day: dayDelta, Meta: kbsrc.Meta{ID: "synth-delta", Kind: "assistant", Name: "Synth Delta Tea"}}
		dLeaf := triage.Decision{Chat: uDelta.Ref, Shown: map[int]bool{13: true, 14: true, 15: true, 16: true}, Tier: triage.TierOwn}
		for _, m := range deltaMsgs {
			uDelta.Lines = append(uDelta.Lines, voice.Relabel(norm.Parse(m.N, m.Text)))
		}
		b := c.builder(dayDelta, []string{"Synth Owner"})
		emptySnap := ""
		reqSnap, _ := c.digestRequestWithLexiconAndLedger(b, uDelta, dLeaf, []string{"Synth Owner"}, nil, nil, &emptySnap)
		reqLive, _ := c.digestRequestWithLexicon(b, uDelta, dLeaf, []string{"Synth Owner"}, nil, nil)
		if !strings.Contains(reqLive.User, `"ledger_digest"`) {
			t.Fatal("expected un-snapshotted request for 13..16 to include ledger_digest after 1..8 replay")
		}
		if requestKey(reqLive) == requestKey(reqSnap) {
			t.Fatal("expected un-snapshotted requestKey to diverge from prefetched requestKey (proving snapshot avoided a 2nd call)")
		}
	})

	t.Run("changed batch boundary re-sends whole chunk cleanly", func(t *testing.T) {
		const dayGamma = "2026-05-15"
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		dayBase := time.Date(2026, 5, 15, 10, 0, 0, 0, time.UTC)
		meta, _ := json.Marshal(map[string]any{"id": "synth-gamma", "source": "persona", "kind": "assistant", "name": "Synth Gamma Pottery", "mine": true})
		eGamma := wire.KBEntry{Kind: "chats", ID: "synth-gamma", Name: "Synth Gamma Pottery", Updated: dayBase, Source: "persona", Extra: "assistant"}
		dGamma := wire.KBDetail{Kind: "chats", ID: "synth-gamma", Meta: meta}
		gammaMsgs := make([]wire.KBDayMessage, 12)
		for i := 0; i < 12; i++ {
			n := i + 1
			if n%2 == 1 {
				gammaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("14:%02d 我: 陶艺步骤 %d 保持匀速拉坯。", i, n)}
			} else {
				gammaMsgs[i] = wire.KBDayMessage{N: n, Text: fmt.Sprintf("14:%02d 助手: 收到陶艺步骤 %d。", i, n)}
			}
		}
		kb := &synthBackfillKB{
			day:     dayGamma,
			entries: []wire.KBEntry{eGamma},
			details: map[string]wire.KBDetail{"chats/synth-gamma": dGamma},
			days:    map[string]wire.KBDayResult{"synth-gamma@" + dayGamma: {Day: dayGamma, Messages: gammaMsgs}},
		}
		// Seed daily/20 Done records under misaligned historical batch boundaries (1..5 and 6..12),
		// which do not match any node in the binary split tree of 1..12 ({1..6, 7..12}, {1..3, 4..6, ...}).
		for _, rng := range [][2]int{{1, 5}, {6, 12}} {
			u := &Unit{Ref: "chats/synth-gamma", Entity: "chats", Day: dayGamma, Meta: kbsrc.Meta{ID: "synth-gamma", Kind: "assistant", Name: "synth-gamma"}}
			d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}, Tier: triage.TierOwn}
			var shown []int
			for _, m := range gammaMsgs {
				u.Lines = append(u.Lines, voice.Relabel(norm.Parse(m.N, m.Text)))
				if m.N >= rng[0] && m.N <= rng[1] {
					d.Shown[m.N] = true
					shown = append(shown, m.N)
				}
			}
			sig := dailyLineSignature(u, d, nil, dailyKind(u))
			key := hash("daily", u.Ref, dayGamma, sig, "daily/20", "zh-Hans")[:20]
			rawPath, rerr := st.PutRaw(key, []byte(`{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`))
			if rerr != nil {
				t.Fatal(rerr)
			}
			st.PutDone(&store.Done{
				Key: key, Step: "daily", Chat: u.Ref, Day: dayGamma, At: "2026-05-16T03:30:00Z",
				Raw: rawPath, Shown: shown, Prompt: "daily/20", Ruleset: schema.Ruleset, Part: fmt.Sprintf("%d-%d", rng[0], rng[1]), Tier: triage.TierOwn,
			})
		}
		if err := st.Save(); err != nil {
			t.Fatal(err)
		}
		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.Language = "zh-Hans"
		cfg.AdmitAllBelowTokens = 0
		cfg.Graph = false
		var mu sync.Mutex
		var calls [][]int
		c := &Curator{
			Src: kb,
			Model: model.Hub{
				Route: cfg.Route(),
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
					if p.Label == "daily" && len(p.Messages) > 0 {
						var in schema.DailyInput
						_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
						ns := make([]int, len(in.Lines))
						for i, l := range in.Lines {
							ns[i] = l.N
						}
						mu.Lock()
						calls = append(calls, ns)
						mu.Unlock()
					}
					cand := "claude-sonnet-5-5"
					if len(p.Models) > 0 {
						cand = p.Models[0]
					}
					res := struct {
						wire.ModelCompleteResult
						Candidate string `json:"candidate,omitempty"`
					}{
						ModelCompleteResult: wire.ModelCompleteResult{
							Text: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`, Model: cand, StopReason: "end_turn",
						},
						Candidate: cand,
					}
					rb, _ := json.Marshal(res)
					return json.Unmarshal(rb, out)
				},
			},
			St:      st,
			Cfg:     cfg,
			Loc:     time.UTC,
			Now:     func() time.Time { return time.Date(2026, 5, 20, 5, 0, 0, 0, time.UTC) },
			Workers: 4,
		}
		if _, err := c.QueueRerun(dayGamma, dayGamma, "2026-05-20", true); err != nil {
			t.Fatal(err)
		}
		run, err := c.RunDaily(context.Background(), dayGamma, false)
		if err != nil {
			t.Fatalf("RunDaily gamma: %v", err)
		}
		mu.Lock()
		gotCalls := slices.Clone(calls)
		mu.Unlock()
		wantLines := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
		if len(gotCalls) != 1 || !slices.Equal(gotCalls[0], wantLines) {
			t.Fatalf("misaligned batch calls = %v, want single whole-chunk call %v", gotCalls, wantLines)
		}
		if run.Counts["digested"] != 1 || run.Counts["digest_replayed"] != 0 {
			t.Fatalf("misaligned batch counts = %v, want digested=1 replayed=0", run.Counts)
		}
	})
}
