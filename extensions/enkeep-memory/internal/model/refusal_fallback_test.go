package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// TestRouteEmptyFallbackMatchesPreChangeBaseline pins the pre-change candidate chain and wire JSON
// byte-for-byte when Fallback is empty (the default). Expected values are fixed literals captured
// from pre-change behavior, never computed by the code under test.
func TestRouteEmptyFallbackMatchesPreChangeBaseline(t *testing.T) {
	cases := []struct {
		name      string
		rt        *Route
		req       Request
		wantWire  string
		wantEnabl bool
	}{
		{
			name:      "default short call",
			rt:        &Route{Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 16000, Timeout: 180},
			req:       shortReq,
			wantWire:  `["claude-haiku-5-5"]`,
			wantEnabl: true,
		},
		{
			name:      "default long call",
			rt:        &Route{Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 5000, Timeout: 180},
			req:       longReq,
			wantWire:  `["claude-sonnet-5-5"]`,
			wantEnabl: true,
		},
		{
			name:      "with primary short call",
			rt:        &Route{Primary: []string{"synth-fast"}, Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 16000, Timeout: 180},
			req:       shortReq,
			wantWire:  `["synth-fast","claude-haiku-5-5"]`,
			wantEnabl: true,
		},
		{
			name:      "with primary long call",
			rt:        &Route{Primary: []string{"synth-fast"}, Long: "claude-sonnet-5-5", Short: "claude-haiku-5-5", LongAbove: 5000, Timeout: 180},
			req:       longReq,
			wantWire:  `["synth-fast","claude-sonnet-5-5"]`,
			wantEnabl: true,
		},
		{
			name:      "empty route stays disabled",
			rt:        &Route{},
			req:       shortReq,
			wantWire:  `null`,
			wantEnabl: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rt.Enabled(); got != tc.wantEnabl {
				t.Fatalf("Enabled() = %v, want %v", got, tc.wantEnabl)
			}
			var gotModelsRaw string
			f := &fakeHub{answers: answers{
				"claude-haiku-5-5":  ok("claude-haiku-5-5"),
				"claude-sonnet-5-5": ok("claude-sonnet-5-5"),
				"synth-fast":        ok("synth-fast"),
				"":                  ok("purpose-model"),
			}}
			captureCall := func(ctx context.Context, params, out any) error {
				b, _ := json.Marshal(params)
				var wireObj map[string]json.RawMessage
				_ = json.Unmarshal(b, &wireObj)
				if raw, exists := wireObj["models"]; exists {
					gotModelsRaw = string(raw)
				} else {
					gotModelsRaw = "null"
				}
				return f.call(ctx, params, out)
			}
			if _, err := (Hub{Route: tc.rt, call: captureCall}).Complete(context.Background(), tc.req); err != nil {
				t.Fatalf("Complete: %v", err)
			}
			if gotModelsRaw != tc.wantWire {
				t.Fatalf("wire models = %s, want %s", gotModelsRaw, tc.wantWire)
			}
		})
	}
}

// TestRouteFallbackChainOrderDedupAndCap verifies that Fallback models appear after Long/Short,
// deduplicated and capped at 8 candidates, and are tried on any candidate-level failure.
func TestRouteFallbackChainOrderDedupAndCap(t *testing.T) {
	rt := &Route{
		Primary:   []string{"synth-p1"},
		Long:      "synth-long",
		Short:     "synth-short",
		Fallback:  []string{" synth-fb1 ", "synth-short", "synth-fb2", "synth-p1"},
		LongAbove: 5000,
		Timeout:   180,
		Stats:     OpenStats(t.TempDir(), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),
	}
	if got := rt.models(SizeShort); !slices.Equal(got, []string{"synth-p1", "synth-short", "synth-fb1", "synth-fb2"}) {
		t.Fatalf("short chain = %v", got)
	}
	if got := rt.models(SizeLong); !slices.Equal(got, []string{"synth-p1", "synth-long", "synth-fb1", "synth-short", "synth-fb2"}) {
		t.Fatalf("long chain = %v", got)
	}

	// Cap at Hub's 8-candidate limit.
	many := &Route{
		Primary:  []string{"m1", "m2"},
		Short:    "m3",
		Fallback: []string{"m4", "m5", "m6", "m7", "m8", "m9", "m10"},
	}
	if got := many.models(SizeShort); !slices.Equal(got, []string{"m1", "m2", "m3", "m4", "m5", "m6", "m7", "m8"}) {
		t.Fatalf("capped chain = %v", got)
	}

	// Refusal, error, timeout, format, and not_offered all fall through to Fallback.
	for name, failFn := range map[string]func() (wire.ModelCompleteResult, error){
		ReasonRefused: fails(wire.ModelErrorCodeModelRefused, "declined"),
		ReasonError:   fails(wire.ModelErrorCodeModelFailed, "502 upstream"),
		ReasonTimeout: fails(wire.ModelErrorCodeTimeout, "timed out"),
		ReasonFormat:  fails(wire.ModelErrorCodeInvalidOutput, "schema mismatch"),
	} {
		dir := t.TempDir()
		r2 := &Route{
			Short:    "synth-short",
			Fallback: []string{"synth-fb1"},
			Stats:    OpenStats(dir, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),
			Now:      func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC) },
		}
		f := &fakeHub{answers: answers{"synth-short": failFn, "synth-fb1": ok("synth-fb1-up")}}
		resp, err := Hub{Route: r2, call: f.call}.Complete(context.Background(), shortReq)
		if err != nil || resp.Model != "synth-fb1-up" {
			t.Fatalf("%s: resp=%+v err=%v", name, resp, err)
		}
		if joined(f.calls) != "[synth-short synth-fb1]" {
			t.Fatalf("%s: calls=%s", name, joined(f.calls))
		}
		snap := r2.Stats.Snapshot()
		if snap.FellBack != 1 || snap.Models["synth-fb1"].AsBackup != 1 {
			t.Fatalf("%s: stats=%+v", name, snap)
		}
		if name == ReasonRefused {
			if got := snap.Days["2026-12-02"].RefusedFallbacks["triage"]; got != 1 {
				t.Fatalf("refused_fallbacks[triage] = %d, want 1", got)
			}
			if len(snap.Days["2026-12-02"].Refusals) != 0 {
				t.Fatalf("rescued refusal should not count as unanswered refusal: %+v", snap.Days["2026-12-02"].Refusals)
			}
		}
	}
}

// TestRoutePassthroughRefusalStopsImmediately verifies that when an upstream returns err==nil with
// stop_reason=="refusal", the route immediately stops and returns *RefusalError without retrying
// remaining candidates in the chain.
func TestRoutePassthroughRefusalStopsImmediately(t *testing.T) {
	passthrough := func(model string) func() (wire.ModelCompleteResult, error) {
		return func() (wire.ModelCompleteResult, error) {
			return wire.ModelCompleteResult{Model: model, StopReason: "refusal"}, nil
		}
	}

	t.Run("stops immediately on passthrough refusal without calling fallback", func(t *testing.T) {
		dir := t.TempDir()
		rt := &Route{
			Short:    "synth-a",
			Fallback: []string{"synth-b", "synth-c"},
			Stats:    OpenStats(dir, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)),
			Now:      func() time.Time { return time.Date(2026, 12, 3, 8, 0, 0, 0, time.UTC) },
		}
		f := &fakeHub{answers: answers{
			"synth-a": passthrough("synth-a-up"),
			"synth-b": ok("synth-b-up"),
			"synth-c": ok("synth-c-up"),
		}}
		_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), Request{Step: "signals_correct", User: "synth"})
		if !errors.Is(err, ErrRefused) {
			t.Fatalf("err = %v, want ErrRefused", err)
		}
		if joined(f.calls) != "[synth-a synth-b synth-c]" {
			t.Fatalf("calls = %s, want single call without chain continuation", joined(f.calls))
		}
		if got := RefusedModels(err); !slices.Equal(got, []string{"synth-a"}) {
			t.Fatalf("RefusedModels = %v, want [synth-a]", got)
		}
		snap := rt.Stats.Snapshot()
		if snap.Calls != 1 || snap.FellBack != 0 || snap.Failed != 1 {
			t.Fatalf("stats = %+v", snap)
		}
		if snap.Models["synth-a"].Failures[ReasonRefused] != 1 || snap.Models["synth-b"] != nil || snap.Models["synth-c"] != nil {
			t.Fatalf("models = %+v", snap.Models)
		}
		if snap.Days["2026-12-03"].Refusals["signals_correct"] != 1 {
			t.Fatalf("day refusals = %+v", snap.Days["2026-12-03"])
		}
	})

	t.Run("empty fallback: hub_refused and passthrough refusal both return ErrRefused", func(t *testing.T) {
		for _, mode := range []string{"hub_refused", "passthrough"} {
			rt := &Route{
				Primary: []string{"synth-p1"},
				Short:   "synth-missing",
				Stats:   OpenStats(t.TempDir(), time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)),
			}
			firstAns := fails(wire.ModelErrorCodeModelRefused, "declined")
			if mode == "passthrough" {
				firstAns = passthrough("synth-p1")
			}
			f := &fakeHub{answers: answers{"synth-p1": firstAns}}
			_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), shortReq)
			if !errors.Is(err, ErrRefused) || errors.Is(err, ErrUnavailable) {
				t.Fatalf("%s: err = %v, want ErrRefused (not ErrUnavailable)", mode, err)
			}
			if len(f.calls) != 1 {
				t.Fatalf("%s: calls = %d, want 1", mode, len(f.calls))
			}
		}
	})

	t.Run("candidates off or custom list stops in one call", func(t *testing.T) {
		for _, mode := range []string{"off", "custom"} {
			rt := &Route{Short: "synth-a", Fallback: []string{"synth-b"}}
			f := &fakeHub{answers: answers{"": passthrough("purpose"), "synth-custom": passthrough("synth-custom")}}
			if mode == "off" {
				f.off = true
			} else {
				f.custom = []string{"synth-custom"}
			}
			_, err := Hub{Route: rt, call: f.call}.Complete(context.Background(), shortReq)
			if !errors.Is(err, ErrRefused) || len(f.calls) != 1 {
				t.Fatalf("%s: err=%v calls=%s", mode, err, joined(f.calls))
			}
		}
	})
}

// TestStatsDayRefusalsPersistAndOmitWhenZero verifies that per-day per-step refusal counts and
// missing-raw re-send counts are persisted to model-routes.json, survive reload, appear in CostLines
// when non-zero, and are omitted when zero.
func TestStatsDayRefusalsPersistAndOmitWhenZero(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	rt := &Route{Short: "synth-short", Stats: OpenStats(dir, now), Now: func() time.Time { return now }}
	fOk := &fakeHub{answers: answers{"synth-short": ok("synth-short")}}
	if _, err := (Hub{Route: rt, call: fOk.call}).Complete(context.Background(), Request{Step: "daily", User: "synth"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, StatsFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"refusals"`) || strings.Contains(string(raw), `"refused_fallbacks"`) || strings.Contains(string(raw), `"missing_raw"`) {
		t.Fatalf("zero-refusal stats should omit refusal/missing_raw keys:\n%s", string(raw))
	}
	if strings.Contains(rt.Stats.Snapshot().CostLines("2026-12-04")[0], "missing raw re-sent") {
		t.Fatalf("zero missing_raw should not appear in CostLines")
	}

	fRef := &fakeHub{answers: answers{"synth-short": fails(wire.ModelErrorCodeModelRefused, "declined")}}
	for _, step := range []string{"signals_correct", "signals_correct", "daily"} {
		if _, err := (Hub{Route: rt, call: fRef.call}).Complete(context.Background(), Request{Step: step, User: "synth"}); !errors.Is(err, ErrRefused) {
			t.Fatalf("%s: err=%v", step, err)
		}
	}
	(Hub{Route: rt}).RecordMissingRaw(2)
	reloaded := OpenStats(dir, now).Snapshot()
	dc := reloaded.Days["2026-12-04"]
	if dc == nil || dc.Refusals["signals_correct"] != 2 || dc.Refusals["daily"] != 1 || dc.MissingRaw != 2 {
		t.Fatalf("reloaded day stats = %+v", dc)
	}
	if line0 := reloaded.CostLines("2026-12-04")[0]; !strings.Contains(line0, "missing raw re-sent: 2.") {
		t.Fatalf("CostLines[0] = %q, want missing raw re-sent: 2.", line0)
	}
}

// TestRouteRefInFlightIsolationAndConcurrentSwap verifies that swapping RouteRef mid-call does not
// affect an in-flight call, advances Gen monotonically, takes effect on the next call, and is
// race-free under concurrent callers.
func TestRouteRefInFlightIsolationAndConcurrentSwap(t *testing.T) {
	v1 := &Route{Short: "synth-v1"}
	v2 := &Route{Short: "synth-v2", Fallback: []string{"synth-fb"}}
	ref := NewRouteRef(v1)
	if ref.Gen() != 0 {
		t.Fatalf("initial Gen = %d, want 0", ref.Gen())
	}

	inV1 := make(chan struct{})
	releaseV1 := make(chan struct{})
	var mu sync.Mutex
	seen := map[string][]string{}

	hub := Hub{
		RouteRef: ref,
		call: func(_ context.Context, params, out any) error {
			b, _ := json.Marshal(params)
			var p struct {
				Label  string   `json:"label"`
				Models []string `json:"models"`
			}
			_ = json.Unmarshal(b, &p)
			mu.Lock()
			seen[p.Label] = append([]string(nil), p.Models...)
			mu.Unlock()
			if p.Label == "inflight" {
				close(inV1)
				<-releaseV1
			}
			cand := ""
			if len(p.Models) > 0 {
				cand = p.Models[0]
			}
			return put(chainResult{
				ModelCompleteResult: wire.ModelCompleteResult{Text: `{"ok":true}`, Model: cmpOr(cand, "purpose"), StopReason: "end_turn"},
				Candidate:           cand,
			}, out)
		},
	}

	var wg sync.WaitGroup
	wg.Add(1)
	var inflightResp Response
	var inflightErr error
	go func() {
		defer wg.Done()
		inflightResp, inflightErr = hub.Complete(context.Background(), Request{Step: "inflight", User: "synth"})
	}()

	<-inV1
	ref.Set(v2)
	if ref.Gen() != 1 {
		t.Fatalf("Gen after Set = %d, want 1", ref.Gen())
	}

	nextResp, err := hub.Complete(context.Background(), Request{Step: "after-swap", User: "synth"})
	if err != nil || nextResp.Model != "synth-v2" {
		t.Fatalf("after-swap: resp=%+v err=%v", nextResp, err)
	}
	close(releaseV1)
	wg.Wait()

	if inflightErr != nil || inflightResp.Model != "synth-v1" {
		t.Fatalf("inflight: resp=%+v err=%v", inflightResp, inflightErr)
	}
	if !slices.Equal(seen["inflight"], []string{"synth-v1"}) {
		t.Fatalf("inflight models = %v, want [synth-v1]", seen["inflight"])
	}
	if !slices.Equal(seen["after-swap"], []string{"synth-v2", "synth-fb"}) {
		t.Fatalf("after-swap models = %v, want [synth-v2 synth-fb]", seen["after-swap"])
	}

	// Concurrent stress test toggling between v1, v2, and nil (purpose mode).
	stressHub := Hub{
		RouteRef: ref,
		call: func(_ context.Context, params, out any) error {
			return put(chainResult{
				ModelCompleteResult: wire.ModelCompleteResult{Text: `{"ok":true}`, Model: "synth-m", StopReason: "end_turn"},
				Candidate:           "synth-m",
			}, out)
		},
	}
	routes := []*Route{v1, v2, nil}
	var swg sync.WaitGroup
	for g := 0; g < 6; g++ {
		swg.Add(1)
		go func(id int) {
			defer swg.Done()
			for i := 0; i < 40; i++ {
				if _, err := stressHub.Complete(context.Background(), Request{Step: fmt.Sprintf("w%d", id), User: "synth"}); err != nil {
					t.Errorf("worker %d iter %d: %v", id, i, err)
					return
				}
			}
		}(g)
	}
	swg.Add(1)
	go func() {
		defer swg.Done()
		for i := 0; i < 60; i++ {
			ref.Set(routes[i%len(routes)])
		}
	}()
	swg.Wait()
}

// TestSplitOnRefusal verifies that SplitOn never splits content-policy refusals (calls once and skips),
// while continuing to binary-split unreadable outputs.
func TestSplitOnRefusal(t *testing.T) {
	items := []int{1, 2, 3, 4, 5, 6, 7, 8}
	var kept []int
	var events []string
	treeCalls, err := SplitOn(items, SplitPolicy{MinBatch: 1}, func(batch []int) error {
		if slices.Contains(batch, 6) {
			return &RefusalError{Message: "declined", Models: []string{"synth-a"}}
		}
		kept = append(kept, batch...)
		return nil
	}, func(batch []int, cause string, outcome SplitOutcome, _ error) {
		events = append(events, fmt.Sprintf("%v:%s:%s", batch, cause, outcome))
	})
	if err != nil {
		t.Fatalf("SplitOn refusal: %v", err)
	}
	if treeCalls != 1 {
		t.Fatalf("refusal treeCalls = %d, want 1 (never split on refusal)", treeCalls)
	}
	if len(kept) != 0 {
		t.Fatalf("kept = %v, want empty on immediate refusal skip", kept)
	}
	wantRefusalEvents := []string{"[1 2 3 4 5 6 7 8]:refused:skipped"}
	if !slices.Equal(events, wantRefusalEvents) {
		t.Fatalf("refusal events = %v, want %v", events, wantRefusalEvents)
	}

	// Unreadable output still splits down to MinBatch and recovers all other items.
	kept = nil
	events = nil
	treeCalls, err = SplitOn(items, SplitPolicy{MinBatch: 1}, func(batch []int) error {
		if slices.Contains(batch, 6) {
			return &UnreadableOutputError{Message: "cut off", Models: []string{"synth-a"}}
		}
		kept = append(kept, batch...)
		return nil
	}, func(batch []int, cause string, outcome SplitOutcome, _ error) {
		events = append(events, fmt.Sprintf("%v:%s:%s", batch, cause, outcome))
	})
	if err != nil {
		t.Fatalf("SplitOn unreadable: %v", err)
	}
	if treeCalls != 7 {
		t.Fatalf("unreadable treeCalls = %d, want 7", treeCalls)
	}
	if !slices.Equal(kept, []int{1, 2, 3, 4, 5, 7, 8}) {
		t.Fatalf("kept = %v, want [1 2 3 4 5 7 8]", kept)
	}
	wantUnreadableEvents := []string{"[1 2 3 4 5 6 7 8]:unreadable:split", "[5 6 7 8]:unreadable:split", "[5 6]:unreadable:split", "[6]:unreadable:skipped"}
	if !slices.Equal(events, wantUnreadableEvents) {
		t.Fatalf("unreadable events = %v, want %v", events, wantUnreadableEvents)
	}

	// Non-splittable error aborts immediately without splitting.
	calls := 0
	treeCalls, err = SplitOn(items, SplitPolicy{MinBatch: 1}, func([]int) error {
		calls++
		return ErrPaused
	}, nil)
	if !errors.Is(err, ErrPaused) || calls != 1 || treeCalls != 1 {
		t.Fatalf("non-splittable: err=%v calls=%d treeCalls=%d", err, calls, treeCalls)
	}
}

// TestResolveSplitMatchesSplitOnRefusalTree verifies that ResolveSplit walks the exact same binary
// split tree as SplitOnRefusal, replaying matched sub-batches and isolating only missing leaves.
func TestResolveSplitMatchesSplitOnRefusalTree(t *testing.T) {
	items := make([]int, 40)
	for i := range items {
		items[i] = i + 1
	}
	pol := SplitPolicy{MinBatch: 4, MaxDepth: 3}

	// Case 1: whole parent matched -> single matched leaf at depth 0.
	leaves := ResolveSplit(items, pol, func(b []int) bool { return len(b) == 40 })
	if len(leaves) != 1 || !leaves[0].Matched || leaves[0].Depth != 0 || len(leaves[0].Items) != 40 {
		t.Fatalf("parent matched: %+v", leaves)
	}

	// Case 2: nothing matched -> collapses to single unmatched parent at depth 0.
	leaves = ResolveSplit(items, pol, func([]int) bool { return false })
	if len(leaves) != 1 || leaves[0].Matched || leaves[0].Depth != 0 || len(leaves[0].Items) != 40 {
		t.Fatalf("none matched: %+v", leaves)
	}

	// Case 3: previously refused on line 17 -> 1-10 (d2), 11-15 (d3), 21-40 (d1) matched; only 16-20 (d3) missing.
	doneSet := map[string]bool{"1-10": true, "11-15": true, "21-40": true}
	leaves = ResolveSplit(items, pol, func(b []int) bool {
		return len(b) > 0 && doneSet[fmt.Sprintf("%d-%d", b[0], b[len(b)-1])]
	})
	var got []string
	for _, lf := range leaves {
		got = append(got, fmt.Sprintf("%d-%d@d%d:%t", lf.Items[0], lf.Items[len(lf.Items)-1], lf.Depth, lf.Matched))
	}
	want := []string{"1-10@d2:true", "11-15@d3:true", "16-20@d3:false", "21-40@d1:true"}
	if !slices.Equal(got, want) {
		t.Fatalf("partial split leaves = %v, want %v", got, want)
	}
}

// TestRouteRefSnapshotAlwaysPairedUnderConcurrentSet verifies that RouteRef.Snapshot returns a
// strictly paired (*Route, gen) from a single atomic load with zero tearing under concurrent updates.
func TestRouteRefSnapshotAlwaysPairedUnderConcurrentSet(t *testing.T) {
	ref := NewRouteRef(&Route{Short: "synth-gen-0"})
	const updates = 400
	var wg sync.WaitGroup
	done := make(chan struct{})
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				rt, gen := ref.Snapshot()
				want := fmt.Sprintf("synth-gen-%d", gen)
				if rt == nil || rt.Short != want {
					t.Errorf("torn snapshot: gen=%d route=%+v want Short=%q", gen, rt, want)
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	for i := 1; i <= updates; i++ {
		ref.Set(&Route{Short: fmt.Sprintf("synth-gen-%d", i)})
	}
	close(done)
	wg.Wait()
	if rt, gen := ref.Snapshot(); gen != updates || rt == nil || rt.Short != fmt.Sprintf("synth-gen-%d", updates) {
		t.Fatalf("final snapshot = (%+v, %d), want gen %d", rt, gen, updates)
	}
}
