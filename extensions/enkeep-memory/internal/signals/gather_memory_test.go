package signals

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// preBuiltItemsHub embeds hubapi.None and returns caller-supplied item slices
// directly with zero per-call allocation so allocation probes isolate gather/dig
// byte counting.
type preBuiltItemsHub struct {
	hubapi.None
	sessions []hubapi.Session
	folded   map[string][]hubapi.Item
	segments map[string][]hubapi.Item
}

func (h *preBuiltItemsHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return h.sessions, nil
}

func (h *preBuiltItemsHub) Items(_ context.Context, _, session string, q hubapi.ItemsQuery) ([]hubapi.Item, error) {
	if q.Through > 0 {
		return h.segments[session], nil
	}
	return h.folded[session], nil
}

type noopMineModel struct{}

func (noopMineModel) Complete(context.Context, model.Request) (model.Response, error) {
	return model.Response{Text: `{"entries":[]}`}, nil
}

// Equivalence test (must pass on both baseline and streaming byte counting):
// verifies gather FoldBytes and dig SegmentBytes match len(json.Marshal(...))
// across nil, empty non-nil, HTML-escaped, CJK, and Fold items.
func TestGatherAndDigExactByteCountsParity(t *testing.T) {
	day := "2026-08-15"
	at := func(min int) time.Time {
		return time.Date(2026, 8, 15, 9, min, 0, 0, time.UTC)
	}

	richFolded := []hubapi.Item{
		{ID: "u1", Seq: 1, At: at(1), Kind: kUser, Text: `Check <valve> & "pipe" > 0 核对果园水阀`},
		{
			ID: "fold:t2", Seq: 2, At: at(2), Kind: kFold,
			Fold: &hubapi.Fold{
				From: 2, To: 5, Calls: 3, Errors: 1, Known: true,
				Files: []string{"/orchard/shed.go", "/orchard/pump.go"},
				Tools: []string{"Bash", "Edit"},
			},
		},
		{ID: "n6", Seq: 6, At: at(6), Kind: kNotice, Text: "notice <tag>", Notice: "injected:test", Cut: true},
		{ID: "a7", Seq: 7, At: at(7), Kind: kAgent, Text: "Done checking valves."},
	}
	emptyNonNil := []hubapi.Item{}
	var nilItems []hubapi.Item

	richRaw, err := json.Marshal(richFolded)
	if err != nil {
		t.Fatal(err)
	}
	// Hand-checked exact lengths for nil ("null" = 4) and non-nil empty ("[]" = 2).
	const (
		wantNilBytes   = 4
		wantEmptyBytes = 2
	)
	wantFoldTotal := len(richRaw) + wantEmptyBytes + wantNilBytes

	hub := &preBuiltItemsHub{
		sessions: []hubapi.Session{
			{Machine: "m1", ID: "s-rich", Started: at(0), Updated: at(10)},
			{Machine: "m1", ID: "s-empty", Started: at(1), Updated: at(11)},
			{Machine: "m1", ID: "s-nil", Started: at(2), Updated: at(12)},
		},
		folded: map[string][]hubapi.Item{
			"s-rich":  richFolded,
			"s-empty": emptyNonNil,
			"s-nil":   nilItems,
		},
	}

	g, err := gather(context.Background(), Options{Hub: hub, Loc: time.UTC}, day, &side{})
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	if g.FoldBytes != wantFoldTotal {
		t.Fatalf("gather FoldBytes = %d, want %d (rich=%d empty=%d nil=%d)",
			g.FoldBytes, wantFoldTotal, len(richRaw), wantEmptyBytes, wantNilBytes)
	}

	// Verify dig ask() SegmentBytes matches len(json.Marshal(seg)) on an unfolded segment
	// containing HTML characters, Call IDs, Err flags, and Cut flags.
	segItems := []hubapi.Item{
		{ID: "tu2", Seq: 2, At: at(2), Kind: kToolUse, Tool: "Bash", Call: "c1", Text: `{"cmd":"echo <a&b>"}`},
		{ID: "tr3", Seq: 3, At: at(3), Kind: kToolResult, Call: "c1", Text: "err > 0 果园报警", Err: true, Cut: true},
	}
	segRaw, err := json.Marshal(segItems)
	if err != nil {
		t.Fatal(err)
	}
	hub.segments = map[string][]hubapi.Item{"s-rich": segItems}
	rec := &entry.Dig{ID: "d-parity", Signal: entry.SigRetry, Ref: "agents/m1/s-rich", Day: day, HitSeq: 2, FromSeq: 2, ThruSeq: 3}
	got := ask(context.Background(), &Options{Hub: hub, Model: noopMineModel{}, Lang: "en", Loc: time.UTC},
		g.Sessions[0], hit{Signal: entry.SigRetry, Ref: "agents/m1/s-rich", sess: g.Sessions[0], Seq: 2, What: "1 error"}, rec)
	if got.err != nil {
		t.Fatalf("ask: %v", got.err)
	}
	if got.bytes != len(segRaw) {
		t.Fatalf("ask SegmentBytes = %d, want %d", got.bytes, len(segRaw))
	}

	// Direct boundary check on jsonItemsBytes against hand-checked lengths and json.Marshal.
	if n := jsonItemsBytes(nil); n != wantNilBytes {
		t.Fatalf("jsonItemsBytes(nil) = %d, want %d", n, wantNilBytes)
	}
	if n := jsonItemsBytes([]hubapi.Item{}); n != wantEmptyBytes {
		t.Fatalf("jsonItemsBytes(empty) = %d, want %d", n, wantEmptyBytes)
	}
	if n := jsonItemsBytes(richFolded); n != len(richRaw) {
		t.Fatalf("jsonItemsBytes(richFolded) = %d, want %d", n, len(richRaw))
	}
	if n := jsonItemsBytes(segItems); n != len(segRaw) {
		t.Fatalf("jsonItemsBytes(segItems) = %d, want %d", n, len(segRaw))
	}

	// Year 10000 causes time.Time.MarshalJSON to fail; legacy `raw, _ := json.Marshal(items)`
	// yields len(raw) == 0 for the whole slice, so jsonItemsBytes must return 0 too.
	badYearItems := []hubapi.Item{
		{ID: "ok-1", Seq: 1, At: at(1), Kind: kUser, Text: "valid timestamp"},
		{ID: "bad-2", Seq: 2, At: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), Kind: kAgent, Text: "year 10000"},
	}
	if _, err := json.Marshal(badYearItems); err == nil {
		t.Fatal("expected json.Marshal to fail on year 10000 timestamp")
	}
	if n := jsonItemsBytes(badYearItems); n != 0 {
		t.Fatalf("jsonItemsBytes(year 10000) = %d, want 0 (whole slice returns 0 on encode error)", n)
	}
}

type scriptedDigModel struct {
	mineReply func(req model.Request) (model.Response, error)
}

func (m scriptedDigModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	if req.Step == "signals_dig" {
		return model.Response{Text: `{"decisions":[{"h":0,"dig":true,"reason":"inspect bench error","from_seq":2,"through_seq":4}]}`}, nil
	}
	if req.Step == "signals_mine" && m.mineReply != nil {
		return m.mineReply(req)
	}
	return model.Response{Text: `{}`}, nil
}

// Verifies st.Sources["tools/segments"].Lines stays exact across all four ask()
// return paths (early empty calls+words, mine error, mine answer parse error,
// and success with quote verification) as well as ErrPaused atomic rollback.
func TestDigSourcesLinesAcrossAllAskReturnPaths(t *testing.T) {
	day := "2026-08-15"
	dayStart := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return dayStart.Add(9*time.Hour + time.Duration(sec)*time.Second) }

	runDigCase := func(t *testing.T, seg []hubapi.Item, sessItems []hubapi.Item, mineFn func(model.Request) (model.Response, error), wantLines int, wantDecision string, wantEntries int) {
		t.Helper()
		sess := &session{
			Session: hubapi.Session{Machine: "m1", ID: "s-lines", Title: "Greenhouse Bench", Started: at(0), Updated: at(30)},
			Ref:     "agents/m1/s-lines",
			Source:  entry.SrcAgent,
			Items:   sessItems,
			start:   dayStart,
			end:     dayStart.AddDate(0, 0, 1),
		}
		hub := &preBuiltItemsHub{segments: map[string][]hubapi.Item{"s-lines": seg}}
		g := &gathered{Day: day, Start: dayStart, End: dayStart.AddDate(0, 0, 1), Sessions: []*session{sess}}
		st := &store.State{Entries: map[string]*entry.Entry{}}
		res := &Result{Hits: map[string]int{}}
		var observed int
		o := Options{
			Hub:   hub,
			Model: scriptedDigModel{mineReply: mineFn},
			Lang:  "en",
			Loc:   time.UTC,
			Now:   func() time.Time { return at(60) },
			Observe: func(e *entry.Entry, _ string) string {
				observed++
				return fmt.Sprintf("e-mined-%d", observed)
			},
			Workers: 1,
		}
		hits := []hit{{Signal: entry.SigRetry, Ref: sess.Ref, sess: sess, Seq: 2, What: "1 error in 2 calls"}}
		if err := dig(context.Background(), &o, st, g, hits, res); err != nil {
			t.Fatalf("dig: %v", err)
		}
		if len(st.Digs) != 1 || st.Digs[0].Decision != wantDecision {
			t.Fatalf("st.Digs = %+v, want single Decision=%q", st.Digs, wantDecision)
		}
		if len(res.Mined) != wantEntries {
			t.Fatalf("res.Mined = %v, want %d entries", res.Mined, wantEntries)
		}
		segRaw, err := json.Marshal(seg)
		if err != nil {
			t.Fatalf("marshal seg: %v", err)
		}
		wantBytes := len(segRaw)
		src := st.Sources[entry.SrcTools+"/segments"]
		if src == nil || src.Units != 1 || src.Lines != wantLines || src.Bytes != wantBytes {
			t.Fatalf("st.Sources[tools/segments] = %+v, want Units=1 Lines=%d Bytes=%d", src, wantLines, wantBytes)
		}
	}

	foldSessItems := []hubapi.Item{
		{ID: "u1", Seq: 1, At: at(1), Kind: kUser, Text: "Please check orchard valve gauge"},
		{ID: "f2", Seq: 2, At: at(2), Kind: kFold, Fold: &hubapi.Fold{From: 2, To: 4, Calls: 2, Errors: 1, Known: true}},
		{ID: "a5", Seq: 5, At: at(5), Kind: kAgent, Text: "Valve gauge inspected"},
	}
	normalSeg := []hubapi.Item{
		{ID: "tu2", Seq: 2, At: at(2), Kind: kToolUse, Tool: "Bash", Call: "c1", Text: `{"cmd":"check-valve"}`},
		{ID: "tr3", Seq: 3, At: at(3), Kind: kToolResult, Call: "c1", Text: "valve pressure drop detected", Err: true},
		{ID: "th4", Seq: 4, At: at(4), Kind: hubapi.KindThinking, Text: "checking pressure reading"},
	}
	// Shown set for normalSeg + foldSessItems: seq 1 (u1), 5 (a5), 2 (tu2), 3 (tr3), 4 (th4) = 5 items.

	// 1. Early return: no calls and no ctxLines, only thinking items in seg.
	t.Run("early_return_no_calls_no_words", func(t *testing.T) {
		onlyFold := []hubapi.Item{
			{ID: "f2", Seq: 2, At: at(2), Kind: kFold, Fold: &hubapi.Fold{From: 2, To: 4, Calls: 2, Errors: 1, Known: true}},
		}
		onlyThinkSeg := []hubapi.Item{
			{ID: "th2", Seq: 2, At: at(2), Kind: hubapi.KindThinking, Text: "silent thinking 1"},
			{ID: "th3", Seq: 3, At: at(3), Kind: hubapi.KindThinking, Text: "silent thinking 2"},
		}
		runDigCase(t, onlyThinkSeg, onlyFold, func(model.Request) (model.Response, error) {
			t.Fatal("signals_mine must not be called on early return")
			return model.Response{}, nil
		}, 2, DecDig, 0)
	})

	// 2. Mine model error: non-paused error still records Lines for bytes>0.
	t.Run("mine_model_error_preserves_lines", func(t *testing.T) {
		runDigCase(t, normalSeg, foldSessItems, func(model.Request) (model.Response, error) {
			return model.Response{}, errors.New("simulated upstream timeout")
		}, 5, DecSkip, 0)
	})

	// 3. Mine answer JSON parse error: still records Lines for bytes>0.
	t.Run("mine_answer_parse_error_preserves_lines", func(t *testing.T) {
		runDigCase(t, normalSeg, foldSessItems, func(model.Request) (model.Response, error) {
			return model.Response{Text: "{not-valid-json"}, nil
		}, 5, DecSkip, 0)
	})

	// 4. Success path: quote verification succeeds against retained shown item and Lines stays 5.
	t.Run("success_keeps_referenced_quote_and_lines", func(t *testing.T) {
		runDigCase(t, normalSeg, foldSessItems, func(model.Request) (model.Response, error) {
			return model.Response{Text: `{"entries":[{"facet":"tools","kind":"pitfall","object":"valve-gauge","text":"Check orchard valve gauge before opening line","pitfall":"valve pressure drop","seq":3,"quote":"valve pressure drop detected"}]}`}, nil
		}, 5, DecDig, 1)
	})

	// 5. ErrPaused atomic rollback: dig returns model.ErrPaused without mutating st.Digs or st.Sources.
	t.Run("err_paused_rolls_back_atomically", func(t *testing.T) {
		sess := &session{
			Session: hubapi.Session{Machine: "m1", ID: "s-paused", Title: "Greenhouse Bench", Started: at(0), Updated: at(30)},
			Ref:     "agents/m1/s-paused",
			Source:  entry.SrcAgent,
			Items:   foldSessItems,
			start:   dayStart,
			end:     dayStart.AddDate(0, 0, 1),
		}
		hub := &preBuiltItemsHub{segments: map[string][]hubapi.Item{"s-paused": normalSeg}}
		g := &gathered{Day: day, Start: dayStart, End: dayStart.AddDate(0, 0, 1), Sessions: []*session{sess}}
		st := &store.State{Entries: map[string]*entry.Entry{}}
		res := &Result{Hits: map[string]int{}}
		o := Options{
			Hub: hub,
			Model: scriptedDigModel{mineReply: func(model.Request) (model.Response, error) {
				return model.Response{}, &model.PausedError{Message: "model_paused"}
			}},
			Lang:    "en",
			Loc:     time.UTC,
			Now:     func() time.Time { return at(60) },
			Workers: 1,
		}
		hits := []hit{{Signal: entry.SigRetry, Ref: sess.Ref, sess: sess, Seq: 2, What: "1 error"}}
		err := dig(context.Background(), &o, st, g, hits, res)
		if !errors.Is(err, model.ErrPaused) {
			t.Fatalf("dig err = %v, want model.ErrPaused", err)
		}
		if len(st.Digs) != 0 || len(st.Sources) != 0 {
			t.Fatalf("ErrPaused must keep st.Digs and st.Sources empty, got digs=%d sources=%v", len(st.Digs), st.Sources)
		}
	})
}

// Structural retention probe: verifies ask() shrinks got.shown to only the
// items referenced by got.entries across all return paths while preserving
// the full pre-shrink shownCount.
func TestAskShrinksShownToReferencedEntries(t *testing.T) {
	day := "2026-08-15"
	dayStart := time.Date(2026, 8, 15, 0, 0, 0, 0, time.UTC)
	at := func(sec int) time.Time { return dayStart.Add(9*time.Hour + time.Duration(sec)*time.Second) }

	seg := make([]hubapi.Item, 0, 500)
	seg = append(seg,
		hubapi.Item{ID: "tu-1", Seq: 1, At: at(1), Kind: kToolUse, Tool: "Bash", Call: "c1", Text: `{"cmd":"check-kiln"}`},
		hubapi.Item{ID: "tr-2", Seq: 2, At: at(2), Kind: kToolResult, Call: "c1", Text: "kiln thermocouple drifted", Err: true},
	)
	for i := 3; i <= 500; i++ {
		seg = append(seg, hubapi.Item{
			ID:   fmt.Sprintf("th-%d", i),
			Seq:  i,
			At:   at(i),
			Kind: hubapi.KindThinking,
			Text: "pottery kiln log entry",
		})
	}
	hub := &preBuiltItemsHub{segments: map[string][]hubapi.Item{"s-shrink": seg}}
	sess := &session{
		Session: hubapi.Session{Machine: "m1", ID: "s-shrink", Title: "Pottery Kiln", Started: at(0), Updated: at(600)},
		Ref:     "agents/m1/s-shrink",
		Source:  entry.SrcAgent,
		Items:   []hubapi.Item{{ID: "u-0", Seq: 0, At: at(0), Kind: kUser, Text: "Inspect pottery kiln"}},
		start:   dayStart,
		end:     dayStart.AddDate(0, 0, 1),
	}
	rec := &entry.Dig{ID: "d-shrink", Signal: entry.SigRetry, Ref: sess.Ref, Day: day, HitSeq: 1, FromSeq: 1, ThruSeq: 500}
	h := hit{Signal: entry.SigRetry, Ref: sess.Ref, sess: sess, Seq: 1, What: "1 error"}

	t.Run("zero_mined_entries_drops_shown_map", func(t *testing.T) {
		got := ask(context.Background(), &Options{Hub: hub, Model: noopMineModel{}, Lang: "en", Loc: time.UTC}, sess, h, rec)
		if got.err != nil {
			t.Fatalf("ask: %v", got.err)
		}
		if len(got.shown) != 0 {
			t.Fatalf("len(got.shown) = %d with 0 mined entries, want 0", len(got.shown))
		}
		if got.shownCount != 501 {
			t.Fatalf("got.shownCount = %d, want 501", got.shownCount)
		}
	})

	t.Run("one_mined_entry_keeps_only_referenced_seq", func(t *testing.T) {
		m := scriptedDigModel{mineReply: func(model.Request) (model.Response, error) {
			return model.Response{Text: `{"entries":[{"facet":"tools","kind":"pitfall","object":"kiln","text":"Recalibrate kiln sensor","pitfall":"thermocouple drift","seq":2,"quote":"kiln thermocouple drifted"}]}`}, nil
		}}
		got := ask(context.Background(), &Options{Hub: hub, Model: m, Lang: "en", Loc: time.UTC}, sess, h, rec)
		if got.err != nil {
			t.Fatalf("ask: %v", got.err)
		}
		if len(got.shown) != 1 {
			t.Fatalf("len(got.shown) = %d with 1 mined entry, want 1", len(got.shown))
		}
		if got.shownCount != 501 {
			t.Fatalf("got.shownCount = %d, want 501", got.shownCount)
		}
		if _, ok := got.shown[2]; !ok {
			t.Fatalf("got.shown missing referenced seq 2: %+v", got.shown)
		}
	})

	t.Run("mine_error_drops_shown_map", func(t *testing.T) {
		m := scriptedDigModel{mineReply: func(model.Request) (model.Response, error) {
			return model.Response{}, errors.New("simulated failure")
		}}
		got := ask(context.Background(), &Options{Hub: hub, Model: m, Lang: "en", Loc: time.UTC}, sess, h, rec)
		if got.err == nil {
			t.Fatal("expected error from ask")
		}
		if len(got.shown) != 0 {
			t.Fatalf("len(got.shown) = %d on mine error, want 0", len(got.shown))
		}
		if got.shownCount != 501 {
			t.Fatalf("got.shownCount = %d on mine error, want 501", got.shownCount)
		}
	})

	t.Run("mine_parse_error_drops_shown_map", func(t *testing.T) {
		m := scriptedDigModel{mineReply: func(model.Request) (model.Response, error) {
			return model.Response{Text: "{broken-json"}, nil
		}}
		got := ask(context.Background(), &Options{Hub: hub, Model: m, Lang: "en", Loc: time.UTC}, sess, h, rec)
		if got.err == nil {
			t.Fatal("expected parse error from ask")
		}
		if len(got.shown) != 0 {
			t.Fatalf("len(got.shown) = %d on parse error, want 0", len(got.shown))
		}
		if got.shownCount != 501 {
			t.Fatalf("got.shownCount = %d on parse error, want 501", got.shownCount)
		}
	})

	t.Run("early_return_drops_shown_map", func(t *testing.T) {
		onlyThink := []hubapi.Item{
			{ID: "th-1", Seq: 1, At: at(1), Kind: hubapi.KindThinking, Text: "silent 1"},
			{ID: "th-2", Seq: 2, At: at(2), Kind: hubapi.KindThinking, Text: "silent 2"},
		}
		earlyHub := &preBuiltItemsHub{segments: map[string][]hubapi.Item{"s-early": onlyThink}}
		earlySess := &session{
			Session: hubapi.Session{Machine: "m1", ID: "s-early", Title: "Pottery Kiln", Started: at(0), Updated: at(10)},
			Ref:     "agents/m1/s-early",
			Source:  entry.SrcAgent,
			start:   dayStart,
			end:     dayStart.AddDate(0, 0, 1),
		}
		earlyRec := &entry.Dig{ID: "d-early", Signal: entry.SigRetry, Ref: earlySess.Ref, Day: day, HitSeq: 1, FromSeq: 1, ThruSeq: 2}
		earlyHit := hit{Signal: entry.SigRetry, Ref: earlySess.Ref, sess: earlySess, Seq: 1, What: "1 error"}
		got := ask(context.Background(), &Options{Hub: earlyHub, Model: noopMineModel{}, Lang: "en", Loc: time.UTC}, earlySess, earlyHit, earlyRec)
		if got.err != nil {
			t.Fatalf("early ask: %v", got.err)
		}
		if len(got.shown) != 0 {
			t.Fatalf("len(got.shown) = %d on early return, want 0", len(got.shown))
		}
		if got.shownCount != 2 {
			t.Fatalf("got.shownCount = %d on early return, want 2", got.shownCount)
		}
	})
}
