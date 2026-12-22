package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// gated answers like the stub, except that while held its daily calls wait: a daily pass then sits in its run,
// holding the store's lock, as a real one does for minutes with a real model.
type gated struct {
	mu      sync.Mutex
	m       stub.Model
	hold    chan struct{} // nil: answer at once
	waiting chan struct{} // gets a value when a daily call starts waiting
	decline string        // a daily or memory call with this text is declined
}

func (g *gated) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	g.mu.Lock()
	hold := g.hold
	g.mu.Unlock()
	if hold != nil && r.Step == "daily" {
		select {
		case g.waiting <- struct{}{}:
		default:
		}
		<-hold
	}
	if g.decline != "" && (r.Step == "daily" || r.Step == "memory") && strings.Contains(r.User, g.decline) {
		return model.Response{}, fmt.Errorf("%w: model.complete: ai: the model declined to answer", model.ErrRefused)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m.Complete(ctx, r)
}

func viewText(t *testing.T, a *app) string {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		v, err := a.health(context.Background(), &ext.UIRequest{})
		if err != nil {
			done <- "error: " + err.Error()
			return
		}
		b, _ := json.Marshal(v)
		done <- string(b)
	}()
	select {
	case s := <-done:
		return s
	case <-time.After(3 * time.Second): // the hub gives up after 20 seconds; the page must not wait at all
		t.Fatal("the health page waits for the run in progress")
		return ""
	}
}

// The health page opens while a daily pass holds the state: it shows the last snapshot and the run's progress,
// and, once the pass is done, the batches the model declined.
func TestHealthPageDuringARun(t *testing.T) {
	fx, err := kbsrc.LoadFixture("testdata/sample")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &gated{waiting: make(chan struct{}, 1), decline: "限流上限"}
	cfg := curate.Defaults()
	cfg.AdmitAllBelowTokens = 0
	a := &app{c: &curate.Curator{Src: fx, Model: g, St: st, Cfg: cfg, Loc: time.UTC, Live: &curate.Live{}}}
	st.Lock()
	a.c.Publish()
	st.Unlock()
	ctx := context.Background()
	if _, err := a.c.RunDaily(ctx, "2026-11-03", false); err != nil {
		t.Fatal(err)
	}
	page := viewText(t, a)
	for _, s := range []string{"分拣 2026-11-03", "模型拒答 2026-11-03", "Orchard 项目群", "3–7（5 行）", "跳过（这几行没读）"} {
		if !strings.Contains(page, s) {
			t.Errorf("after the run the page does not show %q: %s", s, page)
		}
	}
	if strings.Contains(page, "整理中") {
		t.Errorf("nothing runs, the page says it does: %s", page)
	}

	hold := make(chan struct{})
	g.mu.Lock()
	g.hold = hold
	g.mu.Unlock()
	if !a.start(ctx, "daily", "2026-11-04") {
		t.Fatal("the run did not start")
	}
	select {
	case <-g.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the run never reached a daily call")
	}
	page = viewText(t, a)
	for _, s := range []string{"整理中", "正在整理：日级 2026-11-04 · 摘要 1/", "分拣 2026-11-03", "模型拒答 2026-11-03"} {
		if !strings.Contains(page, s) {
			t.Errorf("during the run the page does not show %q: %s", s, page)
		}
	}
	g.mu.Lock()
	g.hold = nil
	g.mu.Unlock()
	close(hold)
	deadline := time.Now().Add(10 * time.Second)
	for {
		a.mu.Lock()
		running := a.running
		a.mu.Unlock()
		if running == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the run did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	page = viewText(t, a)
	if !strings.Contains(page, "分拣 2026-11-04") || strings.Contains(page, "整理中") {
		t.Errorf("after the second run the page is not the new snapshot: %s", page)
	}
}

// TestHealthPageShowsLedgerMapRefusedCount verifies that when weekly ledger mapping skips a batch
// on refusal, the refusal count persists to ledger-state.json, renders on the health page across a
// restart, and clears automatically after the next successful mapping pass.
func TestHealthPageShowsLedgerMapRefusedCount(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	gardenRules := []string{
		"Water young tomato starts at sunrise before greenhouse vents open",
		"Label every terracotta seed tray with variety name and sowing date",
		"Rinse rainwater cistern screens after autumn leaf fall",
		"Store cedar plant stakes dry on upper shed rafters over winter",
	}
	for i, text := range gardenRules {
		id := fmt.Sprintf("e-hl-%02d", i+1)
		st.S.Entries[id] = &entry.Entry{
			ID:      id,
			Facet:   entry.Interaction,
			Grain:   entry.Class,
			Type:    "rule",
			Text:    text,
			Status:  entry.Stable,
			Origin:  entry.SelfReport,
			Count:   3,
			First:   "2026-11-10",
			Last:    "2026-11-18",
			Updated: "2026-11-18T00:00:00Z",
		}
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 8, 13, 45, 0, 0, time.UTC)
	type wireAttempt struct {
		Model   string  `json:"model"`
		Code    string  `json:"code"`
		Message string  `json:"message"`
		Seconds float64 `json:"seconds"`
	}
	makeHub := func(refuse bool) model.Hub {
		rt := &model.Route{
			Short:    "synth-primary",
			Long:     "synth-primary",
			Fallback: []string{"synth-fallback"},
			Stats:    model.OpenStats(t.TempDir(), now),
			Now:      func() time.Time { return now },
		}
		return model.Hub{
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
				if refuse {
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
				var in struct {
					Candidates []struct {
						ID   string `json:"id"`
						Text string `json:"text"`
					} `json:"candidates"`
				}
				if len(p.Messages) > 0 {
					_ = json.Unmarshal([]byte(p.Messages[0].Content), &in)
				}
				type mapping struct {
					EntryID     string `json:"entry_id"`
					Action      string `json:"action"`
					Kind        string `json:"kind"`
					Polarity    string `json:"polarity"`
					Text        string `json:"text"`
					CompactText string `json:"compact_text"`
				}
				outObj := struct {
					Mappings []mapping `json:"mappings"`
					Merges   []any     `json:"merges"`
					Compacts []any     `json:"compacts"`
				}{Merges: []any{}, Compacts: []any{}}
				for _, c := range in.Candidates {
					outObj.Mappings = append(outObj.Mappings, mapping{
						EntryID:     c.ID,
						Action:      "new",
						Kind:        "rule",
						Polarity:    "check",
						Text:        c.Text,
						CompactText: "Check " + c.ID + " in greenhouse",
					})
				}
				replyBytes, _ := json.Marshal(outObj)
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
	}

	ctx := context.Background()
	a1 := &app{c: &curate.Curator{Model: makeHub(true), St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}}}
	st.Lock()
	a1.c.Publish()
	st.Unlock()
	a1.openLedger(dir)

	res1, err := a1.runLedgerMap(ctx, "2026-11-20", false, false)
	if err != nil {
		t.Fatalf("run1 runLedgerMap error: %v", err)
	}
	if res1 == nil || res1.SkippedUnchanged || res1.Created != 0 || res1.Refused != 1 {
		t.Fatalf("run1 unexpected result: %+v", res1)
	}

	// Reopen from disk to prove the refusal count is persisted and visible on the health page.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a2 := &app{c: &curate.Curator{Model: makeHub(false), St: st2, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}}}
	st2.Lock()
	a2.c.Publish()
	st2.Unlock()
	a2.openLedger(dir)

	hv1, err := a2.health(ctx, &ext.UIRequest{})
	if err != nil {
		t.Fatalf("health render 1 error: %v", err)
	}
	if err := wire.CheckView(hv1); err != nil {
		t.Fatalf("health view 1 failed CheckView: %v", err)
	}
	hb1, _ := json.Marshal(hv1)
	for _, want := range []string{"总账映射拒答", "拒答 1 批", "最近一次总账映射（2026-11-20）有 1 批被模型拒答、未能处理，将在下次每周整理时重试。"} {
		if !strings.Contains(string(hb1), want) {
			t.Errorf("health page after refused ledger map missing %q: %s", want, string(hb1))
		}
	}

	// Run 2 with Force=false and unchanged store MUST retry and clear the health refusal row.
	res2, err := a2.runLedgerMap(ctx, "2026-11-20", false, false)
	if err != nil {
		t.Fatalf("run2 runLedgerMap error: %v", err)
	}
	if res2 == nil || res2.SkippedUnchanged || res2.Created != 4 || res2.Refused != 0 {
		t.Fatalf("run2 unexpected result: %+v", res2)
	}
	hv2, err := a2.health(ctx, &ext.UIRequest{})
	if err != nil {
		t.Fatalf("health render 2 error: %v", err)
	}
	if err := wire.CheckView(hv2); err != nil {
		t.Fatalf("health view 2 failed CheckView: %v", err)
	}
	hb2, _ := json.Marshal(hv2)
	if strings.Contains(string(hb2), "总账映射拒答") {
		t.Errorf("health page still shows ledger map refusal after clean pass: %s", string(hb2))
	}
}
