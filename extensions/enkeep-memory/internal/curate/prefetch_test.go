package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

// setTestPrefetchOpts overrides Curator.prefetchOpts for package-internal bounded-window tests
// and returns a cleanup callback restoring the prior value.
func setTestPrefetchOpts(c *Curator, opts prefetchOpts) func() {
	prev := c.prefetchOpts
	c.prefetchOpts = opts
	return func() {
		c.prefetchOpts = prev
	}
}

// waitProducer blocks until the prefetch producer has scanned all parts or ctx ends (test helper).
func (p *prefetchWindow) waitProducer(ctx context.Context) error {
	for {
		p.mu.Lock()
		done := p.producerDone || p.closed
		notify := p.prodNotify
		p.mu.Unlock()
		if done {
			return nil
		}
		select {
		case <-notify:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// locked makes the stub safe to call from several goroutines (it counts calls in a map) and counts what it was asked.
type locked struct {
	mu    sync.Mutex
	m     *stub.Model
	steps map[string]int
}

func (l *locked) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.steps == nil {
		l.steps = map[string]int{}
	}
	l.steps[r.Step]++
	return l.m.Complete(ctx, r)
}

// outcome is what a run produced, in a comparable form.
func outcome(t *testing.T, c *Curator) string {
	t.Helper()
	s := c.St.S
	for _, d := range s.Digests {
		slices.Sort(d.Items) // ingest walks the three classes in map order: the order of a digest's items is not stable
	}
	b, err := json.Marshal(map[string]any{"items": s.Items, "digests": s.Digests, "entries": s.Entries,
		"rejections": s.Rejections, "funnel": s.Funnel, "proposals": len(s.Proposals), "graph": s.Graph})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestWorkersSameResultAsSequential: with Workers=4 the daily pass makes its calls concurrently up front and still
// produces exactly the items, digests, memory and graph of the sequential pass; every call the model answered is
// metered once (usage calls = model calls), and the digests are not asked twice.
func TestWorkersSameResultAsSequential(t *testing.T) {
	ctx := context.Background()
	prefetchedCalls := 0
	run := func(workers int) (*Curator, *locked, int) {
		m := &locked{m: &stub.Model{}}
		c, _ := newCurator(t, m, "review")
		c.Cfg.StanceV2Mode = StanceV2Off
		c.Workers = workers
		c.Logf = func(format string, args ...any) {
			if strings.HasPrefix(format, "prefetched ") {
				prefetchedCalls += args[0].(int)
			}
		}
		calls := 0
		for _, day := range []string{"2026-11-03", "2026-11-04"} {
			r, err := c.RunDaily(ctx, day, false)
			if err != nil {
				t.Fatal(err)
			}
			calls += r.Counts["model_calls"]
		}
		return c, m, calls
	}
	seq, seqM, seqCalls := run(1)
	if prefetchedCalls != 0 {
		t.Errorf("Workers=1 prefetched %d calls", prefetchedCalls)
	}
	par, parM, parCalls := run(4)
	if prefetchedCalls < parM.steps["daily"] {
		t.Errorf("Workers=4 prefetched %d calls, fewer than the %d digests", prefetchedCalls, parM.steps["daily"])
	}
	if len(seq.St.S.Items) == 0 || len(seq.St.S.Digests) == 0 {
		t.Fatalf("the sample produced nothing: %d items, %d digests", len(seq.St.S.Items), len(seq.St.S.Digests))
	}
	if a, b := outcome(t, seq), outcome(t, par); a != b {
		i := 0
		for i < len(a) && i < len(b) && a[i] == b[i] {
			i++
		}
		t.Errorf("Workers=4 differs from Workers=1 at byte %d:\n…%s\n…%s", i, a[max(0, i-200):min(len(a), i+200)], b[max(0, i-200):min(len(b), i+200)])
	}
	if seqM.steps["daily"] != parM.steps["daily"] || seqM.steps["triage"] != parM.steps["triage"] {
		t.Errorf("calls: sequential %v, concurrent %v", seqM.steps, parM.steps)
	}
	total := func(m *locked) int {
		n := 0
		for _, v := range m.steps {
			n += v
		}
		return n
	}
	usage := func(c *Curator) int {
		n := 0
		for _, u := range c.St.S.Usage {
			n += u.Calls
		}
		return n
	}
	if seqCalls != total(seqM) || parCalls != total(parM) || usage(seq) != seqCalls || usage(par) != parCalls {
		t.Errorf("metering: sequential %d calls (model %d, usage %d), concurrent %d (model %d, usage %d)",
			seqCalls, total(seqM), usage(seq), parCalls, total(parM), usage(par))
	}
	// A rerun of an unchanged day asks nothing, concurrently or not.
	before := total(parM)
	if _, err := par.RunDaily(ctx, "2026-11-04", false); err != nil {
		t.Fatal(err)
	}
	if after := total(parM); after != before {
		t.Errorf("rerun made %d calls", after-before)
	}
}

// synthPrefetchKB is a minimal in-memory kbsrc.Source serving purely synthetic chats for prefetch tests.
type synthPrefetchKB struct {
	entries []wire.KBEntry
	lists   map[string][]wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *synthPrefetchKB) List(_ context.Context, kind string) ([]wire.KBEntry, error) {
	return s.lists[kind], nil
}
func (s *synthPrefetchKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := s.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (s *synthPrefetchKB) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if r, ok := s.days[chat+"@"+day]; ok {
		return r, nil
	}
	return wire.KBDayResult{Day: day}, nil
}
func (s *synthPrefetchKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return s.entries, nil
}
func (s *synthPrefetchKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (s *synthPrefetchKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Orchard Keeper"}, nil
}

func buildSynthOrchardKB(t *testing.T, day, prefix string, count int) *synthPrefetchKB {
	t.Helper()
	dayBase, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	dayBase = dayBase.Add(9 * time.Hour)
	kb := &synthPrefetchKB{
		entries: make([]wire.KBEntry, 0, count),
		details: make(map[string]wire.KBDetail, count),
		days:    make(map[string]wire.KBDayResult, count),
	}
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("%s-%03d", prefix, i)
		name := fmt.Sprintf("Orchard Plot %03d", i)
		meta, err := json.Marshal(map[string]any{
			"id":     id,
			"source": "synth",
			"kind":   "dm",
			"name":   name,
			"mine":   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		kb.entries = append(kb.entries, wire.KBEntry{
			Kind:    "chats",
			ID:      id,
			Name:    name,
			Updated: dayBase,
			Source:  "synth",
			Extra:   "dm",
		})
		kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
		kb.days[id+"@"+day] = wire.KBDayResult{
			Day: day,
			Messages: []wire.KBDayMessage{
				{N: 1, Text: fmt.Sprintf("09:00 我: 合成果园第 %03d 号地块上午完成灌溉检查。", i)},
				{N: 2, Text: fmt.Sprintf("09:01 园丁甲: 收到第 %03d 号地块灌溉记录。", i)},
			},
		}
	}
	return kb
}

type earlyAbortStubModel struct {
	prefix     string
	failOnUnit int
	failErr    error
	delay      time.Duration

	calls      atomic.Int64
	maxUnitIdx atomic.Int64
}

func (m *earlyAbortStubModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	}
	m.calls.Add(1)
	if r.Step != "daily" {
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	var in struct {
		Chat string `json:"chat"`
	}
	if err := json.Unmarshal([]byte(r.User), &in); err == nil {
		if rawIdx, ok := strings.CutPrefix(in.Chat, "chats/"+m.prefix+"-"); ok {
			if idx, err := strconv.Atoi(rawIdx); err == nil {
				for {
					prev := m.maxUnitIdx.Load()
					if int64(idx) <= prev || m.maxUnitIdx.CompareAndSwap(prev, int64(idx)) {
						break
					}
				}
				if m.failOnUnit > 0 && idx == m.failOnUnit && m.failErr != nil {
					return model.Response{}, m.failErr
				}
			}
		}
	}
	return model.Response{
		Text:      `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`,
		InTokens:  120,
		OutTokens: 40,
	}, nil
}

func newSynthPrefetchCurator(t *testing.T, kb kbsrc.Source, m model.Model, workers int) *Curator {
	t.Helper()
	now := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.S.Installed = now.UTC().Format(time.RFC3339)
	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.StanceV2Mode = StanceV2Off
	cfg.Graph = true
	cfg.Tiers = true
	cfg.AdmitAllBelowTokens = 0
	return &Curator{
		Src:     kb,
		Model:   m,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Now:     func() time.Time { return now },
		Workers: workers,
	}
}

// TestPrefetchWindowEarlyAbortBoundsCalls verifies that early initial aborts (model unavailable,
// gateway error at part 18, or background pause at unit 5) cap total model calls to the bounded
// window ahead of the consumer instead of running all N units up front.
func TestPrefetchWindowEarlyAbortBoundsCalls(t *testing.T) {
	const (
		day     = "2026-12-06"
		totalN  = 60
		workers = 4
		windowK = 3 * workers // default K = 3*W = 12
	)

	t.Run("err_unavailable_part_18", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kb := buildSynthOrchardKB(t, day, "orchard-dm", totalN)
		stubM := &earlyAbortStubModel{
			prefix:     "orchard-dm",
			failOnUnit: 18,
			failErr:    model.ErrUnavailable,
		}
		c := newSynthPrefetchCurator(t, kb, stubM, workers)

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, ErrModelDown) {
			t.Fatalf("RunDaily err = %v, want ErrModelDown", err)
		}
		// Hand-computed bound: 18 + K(12) + 1 live retry = 31.
		const maxCalls = 18 + windowK + 1
		if got := stubM.calls.Load(); got > maxCalls {
			t.Errorf("total model calls = %d, want <= %d (18 + K + 1)", got, maxCalls)
		}
		// Hand-computed lookahead bound: 18 + K(12) = 30.
		const maxLookahead = 18 + windowK
		if got := stubM.maxUnitIdx.Load(); got > maxLookahead {
			t.Errorf("max prefetched unit index = %d, want <= %d (must not dispatch far ahead of part 18)", got, maxLookahead)
		}
		// A pass stopped before its commit commits no Done record; the units it finished wait in its checkpoint.
		doneCount, derr := c.St.DoneCount()
		if derr != nil {
			t.Fatal(derr)
		}
		if doneCount != 0 {
			t.Errorf("done count = %d, want 0 (nothing committed before the stop)", doneCount)
		}
		if got := ckptUnitsDone(t, c, day); got != 17 {
			t.Errorf("checkpointed units = %d, want 17", got)
		}
	})

	t.Run("gateway_error_part_18", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kb := buildSynthOrchardKB(t, day, "orchard-dm", totalN)
		stubM := &earlyAbortStubModel{
			prefix:     "orchard-dm",
			failOnUnit: 18,
			failErr:    errors.New("synthetic gateway 502 error"),
		}
		c := newSynthPrefetchCurator(t, kb, stubM, workers)

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, ErrModelDown) {
			t.Fatalf("RunDaily err = %v, want ErrModelDown", err)
		}
		// Hand-computed bound: 18 + K(12) + 1 live retry = 31.
		const maxCalls = 18 + windowK + 1
		if got := stubM.calls.Load(); got > maxCalls {
			t.Errorf("total model calls = %d, want <= %d (18 + K + 1)", got, maxCalls)
		}
		// A pass stopped before its commit commits no Done record; the units it finished wait in its checkpoint.
		doneCount, derr := c.St.DoneCount()
		if derr != nil {
			t.Fatal(derr)
		}
		if doneCount != 0 {
			t.Errorf("done count = %d, want 0 (nothing committed before the stop)", doneCount)
		}
		if got := ckptUnitsDone(t, c, day); got != 17 {
			t.Errorf("checkpointed units = %d, want 17", got)
		}
	})

	t.Run("background_paused_unit_5", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kb := buildSynthOrchardKB(t, day, "orchard-dm", totalN)
		stubM := &earlyAbortStubModel{prefix: "orchard-dm"}
		c := newSynthPrefetchCurator(t, kb, stubM, workers)
		var pauseChecks atomic.Int64
		c.IsPaused = func() bool {
			return pauseChecks.Add(1) >= 5
		}

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, ErrBackgroundPaused) {
			t.Fatalf("RunDaily err = %v, want ErrBackgroundPaused", err)
		}
		// Hand-computed bound: 5 + K(12) = 17.
		const maxCalls = 5 + windowK
		if got := stubM.calls.Load(); got > maxCalls {
			t.Errorf("total model calls = %d, want <= %d (5 + K)", got, maxCalls)
		}
		// A pass stopped before its commit commits no Done record; the units it finished wait in its checkpoint.
		doneCount, derr := c.St.DoneCount()
		if derr != nil {
			t.Fatal(derr)
		}
		if doneCount != 0 {
			t.Errorf("done count = %d, want 0 (nothing committed before the stop)", doneCount)
		}
		if got := ckptUnitsDone(t, c, day); got != 5 {
			t.Errorf("checkpointed units = %d, want 5", got)
		}
	})
}

func canonicalJSONBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal canonical JSON: %v", err)
	}
	return out
}

func totalUsageCalls(c *Curator) int {
	n := 0
	for _, u := range c.St.S.Usage {
		n += u.Calls
	}
	return n
}

// TestPrefetchWindowHighWaterProbes injects atomic watermarks into a default bounded prefetch
// window over N=200 synthetic bakery units (W=4, default K=3*W=12) and verifies all three hard
// upper bounds (liveReqs <= W+1, bufferedResps <= K, inFlight <= W) plus non-vacuous concurrency
// and zero leaks on Close.
func TestPrefetchWindowHighWaterProbes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const (
		day     = "2026-12-06"
		totalN  = 200
		workers = 4
		windowK = 3 * workers // default K = 3*W = 12
	)
	kb := buildSynthOrchardKB(t, day, "bakery-dm", totalN)
	stubM := &earlyAbortStubModel{
		prefix: "bakery-dm",
		delay:  time.Millisecond,
	}
	c := newSynthPrefetchCurator(t, kb, stubM, workers)
	units, _, err := c.unitsWithStats(ctx, day)
	if err != nil {
		t.Fatal(err)
	}
	admitted := make([]triage.Decision, 0, len(units))
	byRef := make(map[string]*Unit, len(units))
	for i := range units {
		u := &units[i]
		byRef[u.Ref] = u
		shown := make(map[int]bool, len(u.Lines))
		for _, l := range u.Lines {
			shown[l.N] = true
		}
		admitted = append(admitted, triage.Decision{
			Chat:   u.Ref,
			Action: triage.Include,
			Tier:   triage.TierOwn,
			Shown:  shown,
		})
	}
	if len(admitted) != totalN {
		t.Fatalf("admitted = %d, want %d", len(admitted), totalN)
	}

	var probe prefetchProbe
	metered := &model.Metered{Model: stubM, Usage: c.St, Day: day}
	b := c.builder(day, []string{"Orchard Keeper"})
	k := &known{people: map[string]string{}, projects: map[string]string{}, byName: map[string][]string{}}
	// Leave windowSize=0 so the production default (K = 3*W = 12) is exercised directly.
	pw := c.newPrefetchWindow(ctx, day, metered, admitted, byRef, b, []string{"Orchard Keeper"}, k, nil, nil, nil, prefetchOpts{
		probe: &probe,
	})
	defer pw.Close()
	if pw.winSize != windowK {
		t.Fatalf("default winSize = %d, want %d (3*W)", pw.winSize, windowK)
	}

	for seq, d := range admitted {
		if seq < 25 {
			// Slow down initial consumption so workers fill the bounded result buffer and exercise concurrency.
			time.Sleep(2 * time.Millisecond)
		}
		u := byRef[d.Chat]
		req, _ := c.digestRequest(b, u, d, []string{"Orchard Keeper"}, k)
		if _, err := pw.Complete(ctx, req); err != nil {
			t.Fatalf("Complete(seq=%d): %v", seq, err)
		}
		pw.Advance(seq)
	}
	pw.Close()

	// Hand-computed bounds for W=4, default K=12: maxLiveReqs <= 5, maxBufferedResps <= 12, maxInFlight <= 4.
	if got := probe.maxLiveReqs.Load(); got < 1 || got > workers+1 {
		t.Errorf("maxLiveReqs = %d, want in [1, %d]", got, workers+1)
	}
	if got := probe.maxBufferedResps.Load(); got < 1 || got > windowK {
		t.Errorf("maxBufferedResps = %d, want in [1, %d]", got, windowK)
	}
	if got := probe.maxInFlight.Load(); got < 2 || got > workers {
		t.Errorf("maxInFlight = %d, want in [2, %d]", got, workers)
	}
	if probe.liveReqs.Load() != 0 || probe.bufferedResps.Load() != 0 || probe.inFlight.Load() != 0 {
		t.Errorf("non-zero live counters after Close: liveReqs=%d bufferedResps=%d inFlight=%d",
			probe.liveReqs.Load(), probe.bufferedResps.Load(), probe.inFlight.Load())
	}
	if pw.hits != totalN {
		t.Errorf("prefetch hits = %d, want %d", pw.hits, totalN)
	}
	if metered.Calls != totalN || stubM.calls.Load() != totalN || totalUsageCalls(c) != totalN {
		t.Errorf("calls mismatch: metered=%d stub=%d usage=%d want=%d",
			metered.Calls, stubM.calls.Load(), totalUsageCalls(c), totalN)
	}
}

type deterministicCarpentryModel struct {
	calls      atomic.Int64
	dailyCalls atomic.Int64
}

func (m *deterministicCarpentryModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.calls.Add(1)
	if r.Step != "daily" {
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	m.dailyCalls.Add(1)
	var in struct {
		Chat  string `json:"chat"`
		Lines []struct {
			N int `json:"n"`
		} `json:"lines"`
	}
	_ = json.Unmarshal([]byte(r.User), &in)
	if strings.HasPrefix(in.Chat, "recordings/") || len(in.Lines) == 0 {
		return model.Response{
			Text:      `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`,
			InTokens:  120,
			OutTokens: 40,
		}, nil
	}
	resp := map[string]any{
		"summary":    []any{},
		"facts":      []any{},
		"mentions":   []any{},
		"assertions": []any{},
		"observations": []any{
			map[string]any{
				"facet":      "workflow",
				"type":       "habit",
				"text":       fmt.Sprintf("用户在木工坊记录 %s 中坚持先校水平再下锯", in.Chat),
				"situation":  "木工下锯前",
				"choice":     "先校水平再下锯",
				"domain":     "work",
				"confidence": "high",
				"impact":     map[string]any{"moment": "every_turn", "action": fmt.Sprintf("针对 %s 先校水平再下锯", in.Chat)},
				"evidence":   []any{map[string]any{"n": in.Lines[0].N, "quote": "先校水平再下锯"}},
			},
		},
	}
	b, _ := json.Marshal(resp)
	return model.Response{Text: string(b), InTokens: 180, OutTokens: 90}, nil
}

// TestPrefetchWindowByteIdenticalOnDiskArtifacts proves that a tiered daily pass with Workers=4
// produces byte-for-byte identical state.json, done-index.jsonl, events.jsonl, and raw/* files
// compared to Workers=1, with identical model call counts and usage accounting.
func TestPrefetchWindowByteIdenticalOnDiskArtifacts(t *testing.T) {
	const day = "2026-12-06"
	updated := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	buildKB := func() *synthPrefetchKB {
		kb := &synthPrefetchKB{
			lists:   map[string][]wire.KBEntry{},
			details: map[string]wire.KBDetail{},
			days:    map[string]wire.KBDayResult{},
		}
		for i := 1; i <= 20; i++ {
			id := fmt.Sprintf("carpentry-dm-%03d", i)
			name := fmt.Sprintf("Carpentry Bench %03d", i)
			meta, _ := json.Marshal(map[string]any{"id": id, "source": "synth", "kind": "dm", "name": name, "mine": true})
			kb.entries = append(kb.entries, wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: updated, Source: "synth", Extra: "dm"})
			kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
			kb.days[id+"@"+day] = wire.KBDayResult{
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: fmt.Sprintf("09:00 我: 木工坊第 %03d 号记录，切料前一定先校水平再下锯。", i)},
					{N: 2, Text: fmt.Sprintf("09:01 木匠乙: 收到第 %03d 号记录。", i)},
				},
			}
		}
		for i := 1; i <= 3; i++ {
			id := fmt.Sprintf("carpentry-grp-%02d", i)
			name := fmt.Sprintf("Carpentry Guild %02d", i)
			meta, _ := json.Marshal(map[string]any{"id": id, "source": "synth", "kind": "group", "name": name, "mine": true})
			kb.entries = append(kb.entries, wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: updated, Source: "synth", Extra: "group"})
			kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
			kb.days[id+"@"+day] = wire.KBDayResult{
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: fmt.Sprintf("10:00 我: 群组第 %02d 号工位坚持先校水平再下锯。", i)},
					{N: 2, Text: fmt.Sprintf("10:01 木匠丙: 明白第 %02d 号工位。", i)},
				},
			}
		}
		re, rd := makeSynthRecordingFixture("carpentry-rec-01", "Carpentry Shop Recording", day, updated)
		kb.entries = append(kb.entries, re)
		kb.lists["recordings"] = []wire.KBEntry{re}
		kb.details["recordings/"+re.ID] = rd
		return kb
	}

	runOnce := func(workers int) (*Curator, string, *deterministicCarpentryModel, int) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		dir := t.TempDir()
		// Activate tiered done-index.jsonl so the test exercises real done-index persistence and comparison.
		if err := os.WriteFile(filepath.Join(dir, "done-index.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		st.Now = func() time.Time { return now }
		st.S.Installed = now.UTC().Format(time.RFC3339)
		if !st.HasDoneIndex() {
			t.Fatal("expected tiered done-index.jsonl to be active")
		}
		m := &deterministicCarpentryModel{}
		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.StanceV2Mode = StanceV2Off
		cfg.Graph = true
		cfg.Tiers = true
		cfg.AdmitAllBelowTokens = 0
		c := &Curator{
			Src:     buildKB(),
			Model:   m,
			St:      st,
			Cfg:     cfg,
			Loc:     time.UTC,
			Now:     func() time.Time { return now },
			Workers: workers,
		}
		run, err := c.RunDaily(ctx, day, false)
		if err != nil {
			t.Fatalf("RunDaily(workers=%d): %v", workers, err)
		}
		return c, dir, m, run.Counts["model_calls"]
	}

	seqC, seqDir, seqM, seqCalls := runOnce(1)
	parC, parDir, parM, parCalls := runOnce(4)

	const wantUnits = 24
	if seqM.dailyCalls.Load() != wantUnits || parM.dailyCalls.Load() != wantUnits {
		t.Fatalf("daily calls mismatch: seq=%d par=%d want=%d", seqM.dailyCalls.Load(), parM.dailyCalls.Load(), wantUnits)
	}
	if seqCalls != parCalls ||
		seqCalls != int(seqM.calls.Load()) || parCalls != int(parM.calls.Load()) ||
		totalUsageCalls(seqC) != seqCalls || totalUsageCalls(parC) != parCalls {
		t.Fatalf("total calls mismatch: seq=%d(stub=%d,usage=%d) par=%d(stub=%d,usage=%d)",
			seqCalls, seqM.calls.Load(), totalUsageCalls(seqC),
			parCalls, parM.calls.Load(), totalUsageCalls(parC))
	}
	if a, b := outcome(t, seqC), outcome(t, parC); a != b {
		t.Fatalf("outcome(W=4) != outcome(W=1)")
	}
	// done-index.jsonl and events.jsonl are compared raw byte-for-byte; state.json is streamed in
	// Go map iteration order by store.encodeStateStream, so verify identical raw byte length plus
	// byte-for-byte equality after key-sorted canonical JSON re-encoding (preserving all slice orders).
	for _, rel := range []string{"done-index.jsonl", "events.jsonl"} {
		a, err := os.ReadFile(filepath.Join(seqDir, rel))
		if err != nil {
			t.Fatalf("read seq %s: %v", rel, err)
		}
		b, err := os.ReadFile(filepath.Join(parDir, rel))
		if err != nil {
			t.Fatalf("read par %s: %v", rel, err)
		}
		if len(a) == 0 {
			t.Fatalf("expected non-empty %s artifact", rel)
		}
		if !bytes.Equal(a, b) {
			i := 0
			for i < len(a) && i < len(b) && a[i] == b[i] {
				i++
			}
			t.Errorf("artifact %s differs between Workers=1 (%d bytes) and Workers=4 (%d bytes) at byte %d:\n...%s\n...%s",
				rel, len(a), len(b), i, a[max(0, i-120):min(len(a), i+120)], b[max(0, i-120):min(len(b), i+120)])
		}
	}
	seqState, err := os.ReadFile(filepath.Join(seqDir, "state.json"))
	if err != nil {
		t.Fatalf("read seq state.json: %v", err)
	}
	parState, err := os.ReadFile(filepath.Join(parDir, "state.json"))
	if err != nil {
		t.Fatalf("read par state.json: %v", err)
	}
	if len(seqState) == 0 || len(seqState) != len(parState) {
		t.Fatalf("state.json raw length seq=%d par=%d", len(seqState), len(parState))
	}
	if ca, cb := canonicalJSONBytes(t, seqState), canonicalJSONBytes(t, parState); !bytes.Equal(ca, cb) {
		i := 0
		for i < len(ca) && i < len(cb) && ca[i] == cb[i] {
			i++
		}
		t.Errorf("canonical state.json differs between Workers=1 and Workers=4 at byte %d:\n...%s\n...%s",
			i, ca[max(0, i-120):min(len(ca), i+120)], cb[max(0, i-120):min(len(cb), i+120)])
	}
	seqRawEntries, err := os.ReadDir(filepath.Join(seqDir, "raw"))
	if err != nil {
		t.Fatalf("readdir seq raw: %v", err)
	}
	parRawEntries, err := os.ReadDir(filepath.Join(parDir, "raw"))
	if err != nil {
		t.Fatalf("readdir par raw: %v", err)
	}
	if len(seqRawEntries) != wantUnits || len(parRawEntries) != wantUnits {
		t.Fatalf("raw file count seq=%d par=%d want=%d", len(seqRawEntries), len(parRawEntries), wantUnits)
	}
	seqNames := make([]string, len(seqRawEntries))
	parNames := make([]string, len(parRawEntries))
	for i := range seqRawEntries {
		seqNames[i] = seqRawEntries[i].Name()
		parNames[i] = parRawEntries[i].Name()
	}
	sort.Strings(seqNames)
	sort.Strings(parNames)
	if !slices.Equal(seqNames, parNames) {
		t.Fatalf("raw filenames differ: %v vs %v", seqNames, parNames)
	}
	for _, name := range seqNames {
		a, err := os.ReadFile(filepath.Join(seqDir, "raw", name))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(parDir, "raw", name))
		if err != nil {
			t.Fatal(err)
		}
		if len(a) == 0 || !bytes.Equal(a, b) {
			t.Errorf("raw/%s differs between Workers=1 and Workers=4", name)
		}
	}
}

type learnPredicateStubModel struct {
	calls atomic.Int64
}

func (m *learnPredicateStubModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.calls.Add(1)
	if r.Step != "daily" {
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	var in struct {
		Chat string `json:"chat"`
	}
	_ = json.Unmarshal([]byte(r.User), &in)
	// First two units emit the same unlearned relation predicate ("calibrates") so unit 2 promotes
	// it into b.Reg.Predicates concurrently with the background prefetch producer.
	if in.Chat == "chats/orchard-race-001" || in.Chat == "chats/orchard-race-002" {
		resp := map[string]any{
			"summary":      []any{},
			"facts":        []any{},
			"mentions":     []any{},
			"observations": []any{},
			"assertions": []any{
				map[string]any{
					"s":          "Orchard Keeper",
					"p":          "calibrates",
					"o":          "Bench Scale",
					"confidence": "high",
					"evidence":   []any{map[string]any{"n": 1, "quote": "灌溉检查"}},
				},
			},
		}
		b, _ := json.Marshal(resp)
		return model.Response{Text: string(b), InTokens: 150, OutTokens: 60}, nil
	}
	return model.Response{
		Text:      `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`,
		InTokens:  100,
		OutTokens: 30,
	}, nil
}

// TestPrefetchWindowRaceStateAndSave runs W=4, N=50 with on-disk Store.Save after every unit,
// SeenSessions provenance, recording lexicon, and a mid-Stage-2 learned graph predicate that
// mutates b.Reg.Predicates under -race.
func TestPrefetchWindowRaceStateAndSave(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const day = "2026-12-06"
	kb := buildSynthOrchardKB(t, day, "orchard-race", 49)
	updated := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	re, rd := makeSynthRecordingFixture("orchard-rec-01", "Orchard Recording", day, updated)
	kb.entries = append(kb.entries, re)
	kb.lists = map[string][]wire.KBEntry{"recordings": {re}}
	kb.details["recordings/"+re.ID] = rd

	stubM := &learnPredicateStubModel{}
	c := newSynthPrefetchCurator(t, kb, stubM, 4)
	c.St.S.SeenSessions = map[string]*store.SeenSession{
		"synth-agent-1": {Project: "/synth/orchard-workspace"},
	}

	run, err := c.RunDaily(ctx, day, false)
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if run.Counts["digested"] != 50 {
		t.Errorf("digested = %d, want 50", run.Counts["digested"])
	}
	if run.Counts["graph_type_learned"] < 1 {
		t.Errorf("graph_type_learned = %d, want >= 1 (must exercise concurrent b.Reg.Predicates mutation)", run.Counts["graph_type_learned"])
	}
	gotStub := int(stubM.calls.Load())
	if run.Counts["model_calls"] != gotStub || totalUsageCalls(c) != gotStub {
		t.Errorf("usage accounting mismatch: run=%d usage=%d stub=%d", run.Counts["model_calls"], totalUsageCalls(c), gotStub)
	}
}

// TestPrefetchWindowRaceUsageAndDone exercises concurrent DoneHas (producer) vs PutDone/Save
// (consumer) on tiered done-index.jsonl under -race, and verifies exact Usage accounting on
// both full completion and mid-pass pause (Close accounting unconsumed completed slots).
func TestPrefetchWindowRaceUsageAndDone(t *testing.T) {
	const (
		day     = "2026-12-06"
		totalN  = 40
		workers = 4
		windowK = 3 * workers // default K = 3*W = 12
	)

	t.Run("tiered_done_preseeded_and_concurrent_putdone", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "done-index.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		kb := buildSynthOrchardKB(t, day, "orchard-done", totalN)
		stubM := &earlyAbortStubModel{prefix: "orchard-done"}
		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.StanceV2Mode = StanceV2Off
		cfg.Graph = true
		cfg.Tiers = true
		cfg.AdmitAllBelowTokens = 0
		now := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)
		c := &Curator{
			Src:     kb,
			Model:   stubM,
			St:      st,
			Cfg:     cfg,
			Loc:     time.UTC,
			Now:     func() time.Time { return now },
			Workers: workers,
		}
		// Pre-seed the first 10 units as Done and flush to done-index.jsonl.
		units, _, err := c.unitsWithStats(ctx, day)
		if err != nil {
			t.Fatal(err)
		}
		k := &known{people: map[string]string{}, projects: map[string]string{}, byName: map[string][]string{}}
		for i := 0; i < 10; i++ {
			u := &units[i]
			shown := make(map[int]bool, len(u.Lines))
			for _, l := range u.Lines {
				shown[l.N] = true
			}
			d := triage.Decision{Chat: u.Ref, Shown: shown, Tier: triage.TierOwn}
			key := dailyDoneKeyWithLang(c.language(), u, d, k)
			c.St.PutDone(&store.Done{Key: key, Step: "daily", Chat: u.Ref, Day: day})
		}
		if err := c.St.Save(); err != nil {
			t.Fatal(err)
		}

		run, err := c.RunDaily(ctx, day, false)
		if err != nil {
			t.Fatalf("RunDaily: %v", err)
		}
		if run.Counts["digested"] != 30 || run.Counts["digest_unchanged"] != 10 {
			t.Errorf("counts digested=%d unchanged=%d, want 30 and 10", run.Counts["digested"], run.Counts["digest_unchanged"])
		}
		if run.Counts["model_calls"] != 30 || stubM.calls.Load() != 30 || totalUsageCalls(c) != 30 {
			t.Errorf("metering mismatch: run=%d stub=%d usage=%d want=30",
				run.Counts["model_calls"], stubM.calls.Load(), totalUsageCalls(c))
		}
	})

	t.Run("pause_close_accounts_unconsumed_completed_usage", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		kb := buildSynthOrchardKB(t, day, "orchard-pause-u", totalN)
		stubM := &earlyAbortStubModel{prefix: "orchard-pause-u", delay: time.Millisecond}
		c := newSynthPrefetchCurator(t, kb, stubM, workers)
		var checks atomic.Int64
		c.IsPaused = func() bool {
			return checks.Add(1) >= 15
		}

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, ErrBackgroundPaused) {
			t.Fatalf("RunDaily err = %v, want ErrBackgroundPaused", err)
		}
		gotStub := int(stubM.calls.Load())
		if gotStub > 15+windowK {
			t.Errorf("stub calls = %d, want <= %d", gotStub, 15+windowK)
		}
		if gotUsage := totalUsageCalls(c); gotUsage != gotStub {
			t.Errorf("S.Usage calls = %d, want exact match with stub calls %d (Close must account unconsumed completed slots)", gotUsage, gotStub)
		}
		// A pass stopped before its commit commits no Done record; the units it finished wait in its checkpoint.
		doneCount, derr := c.St.DoneCount()
		if derr != nil {
			t.Fatal(derr)
		}
		if doneCount != 0 {
			t.Errorf("done count = %d, want 0 (nothing committed before the stop)", doneCount)
		}
		if got := ckptUnitsDone(t, c, day); got != 15 {
			t.Errorf("checkpointed units = %d, want 15", got)
		}
	})
}

type sequencedDupKeyStubModel struct {
	mu          sync.Mutex
	calls       int
	perKeyCalls map[string]int
	targetCalls int
	allDone     chan struct{}
	allDoneOnce sync.Once
	delay       time.Duration
}

func (m *sequencedDupKeyStubModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	}
	rk := requestKey(r)
	var in struct {
		Chat string `json:"chat"`
	}
	_ = json.Unmarshal([]byte(r.User), &in)

	m.mu.Lock()
	if m.perKeyCalls == nil {
		m.perKeyCalls = map[string]int{}
	}
	m.calls++
	m.perKeyCalls[rk]++
	occ := m.perKeyCalls[rk]
	total := m.calls
	m.mu.Unlock()

	if m.targetCalls > 0 && total >= m.targetCalls && m.allDone != nil {
		m.allDoneOnce.Do(func() { close(m.allDone) })
	}
	tag := fmt.Sprintf(`{"slot_tag":"%s#%d","observations":[]}`, in.Chat, occ)
	return model.Response{Text: tag, InTokens: 110, OutTokens: 35}, nil
}

func (m *sequencedDupKeyStubModel) snapshot() (total int, distinct int, perKey map[string]int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make(map[string]int, len(m.perKeyCalls))
	for k, v := range m.perKeyCalls {
		cp[k] = v
	}
	return m.calls, len(m.perKeyCalls), cp
}

type dupKeyTrackingCarpentryModel struct {
	mu          sync.Mutex
	calls       atomic.Int64
	dailyCalls  atomic.Int64
	perKeyCalls map[string]int
	pairBarrier bool
	pairWait    map[string]chan struct{}
}

func (m *dupKeyTrackingCarpentryModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.calls.Add(1)
	if r.Step != "daily" {
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	m.dailyCalls.Add(1)
	rk := requestKey(r)
	var waitCh chan struct{}
	var releaseCh chan struct{}
	m.mu.Lock()
	if m.perKeyCalls == nil {
		m.perKeyCalls = map[string]int{}
	}
	m.perKeyCalls[rk]++
	cnt := m.perKeyCalls[rk]
	if m.pairBarrier {
		if m.pairWait == nil {
			m.pairWait = map[string]chan struct{}{}
		}
		switch cnt {
		case 1:
			waitCh = make(chan struct{})
			m.pairWait[rk] = waitCh
		case 2:
			releaseCh = m.pairWait[rk]
			delete(m.pairWait, rk)
		}
	}
	m.mu.Unlock()

	if releaseCh != nil {
		close(releaseCh)
	}
	if waitCh != nil {
		select {
		case <-waitCh:
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		case <-time.After(3 * time.Second):
			return model.Response{}, fmt.Errorf("duplicate-key pair barrier timed out for %s", rk)
		}
	}

	var in struct {
		Chat string `json:"chat"`
	}
	_ = json.Unmarshal([]byte(r.User), &in)
	num := strings.TrimPrefix(in.Chat, "chats/carpentry-dup-")
	resp := fmt.Sprintf(`{
		"summary": [],
		"facts": [],
		"mentions": [],
		"assertions": [],
		"observations": [{
			"facet": "workflow",
			"type": "practice",
			"text": "木工坊第 %s 号工位在切料前先校水平再下锯",
			"situation": "木工坊第 %s 号工位准备切料时",
			"choice": "先校水平再下锯",
			"domain": "work",
			"confidence": "high",
			"impact": {"moment": "task_start", "action": "切料前先校准水平仪", "object": "工位%s"},
			"evidence": [{"n": 1, "quote": "切料前一定先校水平再下锯"}]
		}]
	}`, num, num, num)
	return model.Response{Text: resp, InTokens: 150, OutTokens: 60}, nil
}

func (m *dupKeyTrackingCarpentryModel) distinctDailyKeys() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.perKeyCalls)
}

// TestPrefetchWindowRaceDuplicateRequestKey verifies strict FIFO ordering, exact hit counts,
// race-free locking under duplicate requestKeys, and RunDaily equivalence when duplicate
// (Ref, Day, Lines) entries actually produce identical requestKeys.
func TestPrefetchWindowRaceDuplicateRequestKey(t *testing.T) {
	const day = "2026-12-06"

	// Subtest 1: Deterministic FIFO ordering & hit counts with all duplicate slots simultaneously
	// buffered in byKey[rk] before the consumer pops them. Fails immediately if byKey overwrites
	// slots instead of queuing FIFO or pops LIFO.
	t.Run("same_request_key_fifo_order_and_hits", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		const (
			uniqueChats = 4
			dupsPerChat = 3
			totalSlots  = uniqueChats * dupsPerChat // 12
		)
		kb := buildSynthOrchardKB(t, day, "orchard-dupkey", uniqueChats)
		allDone := make(chan struct{})
		stubM := &sequencedDupKeyStubModel{
			targetCalls: totalSlots,
			allDone:     allDone,
		}
		// W=1 ensures the single worker runs slots strictly in producer seq order (#1 -> #2 -> #3)
		// while K=12 holds all 12 slots (3 per duplicate requestKey) in byKey simultaneously before
		// the consumer pops any of them.
		c := newSynthPrefetchCurator(t, kb, stubM, 1)
		units, _, err := c.unitsWithStats(ctx, day)
		if err != nil {
			t.Fatal(err)
		}
		admitted := make([]triage.Decision, 0, totalSlots)
		byRef := make(map[string]*Unit, uniqueChats)
		for i := range units {
			u := &units[i]
			byRef[u.Ref] = u
			shown := make(map[int]bool, len(u.Lines))
			for _, l := range u.Lines {
				shown[l.N] = true
			}
			dec := triage.Decision{Chat: u.Ref, Action: triage.Include, Tier: triage.TierOwn, Shown: shown}
			for range dupsPerChat {
				admitted = append(admitted, dec)
			}
		}
		var probe prefetchProbe
		metered := &model.Metered{Model: stubM, Usage: c.St, Day: day}
		b := c.builder(day, []string{"Orchard Keeper"})
		k := &known{people: map[string]string{}, projects: map[string]string{}, byName: map[string][]string{}}
		pw := c.newPrefetchWindow(ctx, day, metered, admitted, byRef, b, []string{"Orchard Keeper"}, k, nil, nil, nil, prefetchOpts{
			windowSize: totalSlots,
			probe:      &probe,
		})
		defer pw.Close()

		// Wait until all 12 slots are produced and completed so every duplicate key has 3 buffered
		// responses simultaneously resident in byKey[rk] before the consumer begins popping.
		if err := pw.waitProducer(ctx); err != nil {
			t.Fatalf("waitProducer: %v", err)
		}
		select {
		case <-allDone:
		case <-ctx.Done():
			t.Fatal("timed out waiting for all duplicate-key prefetch slots to complete")
		}

		// Verify genuine requestKey duplication at the model boundary (4 distinct keys x 3 calls = 12).
		totalCalls, distinctKeys, perKey := stubM.snapshot()
		if totalCalls != 12 || distinctKeys != 4 {
			t.Fatalf("stub observed calls=%d distinctKeys=%d, want 12 and 4", totalCalls, distinctKeys)
		}
		for rk, cnt := range perKey {
			if cnt != 3 {
				t.Fatalf("requestKey %s called %d times, want 3", rk, cnt)
			}
		}

		// Consume all 12 slots and assert hand-written exact FIFO order (#1, #2, #3) for every chat.
		for ci := 0; ci < uniqueChats; ci++ {
			baseSeq := ci * dupsPerChat
			u := byRef[admitted[baseSeq].Chat]
			req, _ := c.digestRequest(b, u, admitted[baseSeq], []string{"Orchard Keeper"}, k)
			wantTags := []string{
				fmt.Sprintf(`{"slot_tag":"%s#1","observations":[]}`, u.Ref),
				fmt.Sprintf(`{"slot_tag":"%s#2","observations":[]}`, u.Ref),
				fmt.Sprintf(`{"slot_tag":"%s#3","observations":[]}`, u.Ref),
			}
			for occ := 0; occ < dupsPerChat; occ++ {
				resp, err := pw.Complete(ctx, req)
				if err != nil {
					t.Fatalf("Complete(%s occ=%d): %v", u.Ref, occ+1, err)
				}
				pw.Advance(baseSeq + occ)
				if resp.Text != wantTags[occ] {
					t.Fatalf("FIFO mismatch for %s occ=%d: got %s, want %s", u.Ref, occ+1, resp.Text, wantTags[occ])
				}
			}
		}
		pw.Close()

		finalCalls, _, _ := stubM.snapshot()
		if pw.hits != 12 || metered.Calls != 12 || finalCalls != 12 || totalUsageCalls(c) != 12 {
			t.Errorf("duplicate key counts: hits=%d metered=%d stub=%d usage=%d, want all 12",
				pw.hits, metered.Calls, finalCalls, totalUsageCalls(c))
		}
		if probe.liveReqs.Load() != 0 || probe.bufferedResps.Load() != 0 || probe.inFlight.Load() != 0 {
			t.Errorf("non-zero live counters after Close: live=%d buf=%d inflight=%d",
				probe.liveReqs.Load(), probe.bufferedResps.Load(), probe.inFlight.Load())
		}
	})

	// Subtest 2: Concurrent producer/workers/consumer racing on duplicate requestKeys under W=4, K=12.
	// Catches unlocked byKey map access under -race and catches slot overwrites via exact hit count
	// and complete distinct-response coverage per duplicate key.
	t.Run("same_request_key_concurrent_fifo_race", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		const (
			uniqueChats = 6
			dupsPerChat = 3
			totalSlots  = uniqueChats * dupsPerChat // 18
		)
		kb := buildSynthOrchardKB(t, day, "orchard-duprace", uniqueChats)
		stubM := &sequencedDupKeyStubModel{delay: time.Millisecond}
		c := newSynthPrefetchCurator(t, kb, stubM, 4)
		units, _, err := c.unitsWithStats(ctx, day)
		if err != nil {
			t.Fatal(err)
		}
		admitted := make([]triage.Decision, 0, totalSlots)
		byRef := make(map[string]*Unit, uniqueChats)
		for i := range units {
			u := &units[i]
			byRef[u.Ref] = u
			shown := make(map[int]bool, len(u.Lines))
			for _, l := range u.Lines {
				shown[l.N] = true
			}
			dec := triage.Decision{Chat: u.Ref, Action: triage.Include, Tier: triage.TierOwn, Shown: shown}
			for range dupsPerChat {
				admitted = append(admitted, dec)
			}
		}
		var probe prefetchProbe
		metered := &model.Metered{Model: stubM, Usage: c.St, Day: day}
		b := c.builder(day, []string{"Orchard Keeper"})
		k := &known{people: map[string]string{}, projects: map[string]string{}, byName: map[string][]string{}}
		pw := c.newPrefetchWindow(ctx, day, metered, admitted, byRef, b, []string{"Orchard Keeper"}, k, nil, nil, nil, prefetchOpts{
			probe: &probe,
		})
		defer pw.Close()

		for ci := 0; ci < uniqueChats; ci++ {
			baseSeq := ci * dupsPerChat
			u := byRef[admitted[baseSeq].Chat]
			req, _ := c.digestRequest(b, u, admitted[baseSeq], []string{"Orchard Keeper"}, k)
			gotTags := make([]string, 0, dupsPerChat)
			for occ := 0; occ < dupsPerChat; occ++ {
				resp, err := pw.Complete(ctx, req)
				if err != nil {
					t.Fatalf("Complete(%s occ=%d): %v", u.Ref, occ+1, err)
				}
				pw.Advance(baseSeq + occ)
				gotTags = append(gotTags, resp.Text)
			}
			sort.Strings(gotTags)
			wantSorted := []string{
				fmt.Sprintf(`{"slot_tag":"%s#1","observations":[]}`, u.Ref),
				fmt.Sprintf(`{"slot_tag":"%s#2","observations":[]}`, u.Ref),
				fmt.Sprintf(`{"slot_tag":"%s#3","observations":[]}`, u.Ref),
			}
			if !slices.Equal(gotTags, wantSorted) {
				t.Fatalf("duplicate key responses for %s = %v, want %v", u.Ref, gotTags, wantSorted)
			}
		}
		pw.Close()

		totalCalls, distinctKeys, perKey := stubM.snapshot()
		if totalCalls != 18 || distinctKeys != 6 {
			t.Fatalf("stub observed calls=%d distinctKeys=%d, want 18 and 6", totalCalls, distinctKeys)
		}
		for rk, cnt := range perKey {
			if cnt != 3 {
				t.Fatalf("requestKey %s called %d times, want 3", rk, cnt)
			}
		}
		if pw.hits != 18 || metered.Calls != 18 || totalUsageCalls(c) != 18 {
			t.Errorf("concurrent duplicate key counts: hits=%d metered=%d usage=%d, want all 18",
				pw.hits, metered.Calls, totalUsageCalls(c))
		}
		if probe.liveReqs.Load() != 0 || probe.bufferedResps.Load() != 0 || probe.inFlight.Load() != 0 {
			t.Errorf("non-zero live counters after Close: live=%d buf=%d inflight=%d",
				probe.liveReqs.Load(), probe.bufferedResps.Load(), probe.inFlight.Load())
		}
	})

	// Subtest 3: End-to-end RunDaily with genuinely duplicate (Ref, Day, Lines) KB entries (6 unique
	// chats each emitted twice = 12 admitted units sharing only 6 distinct requestKeys). Verifies
	// that duplicate requestKeys actually reach prefetchWindow during RunDaily, that evicted second
	// occurrences are cleanly accounted on the main goroutine, and that persisted state matches W=1.
	t.Run("duplicate_content_daily_equivalence", func(t *testing.T) {
		buildDupKB := func() *synthPrefetchKB {
			updated := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
			kb := &synthPrefetchKB{
				details: map[string]wire.KBDetail{},
				days:    map[string]wire.KBDayResult{},
			}
			for i := 1; i <= 6; i++ {
				id := fmt.Sprintf("carpentry-dup-%03d", i)
				name := fmt.Sprintf("Carpentry Bench %02d", i)
				meta, _ := json.Marshal(map[string]any{"id": id, "source": "synth", "kind": "dm", "name": name, "mine": true})
				entryRec := wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: updated, Source: "synth", Extra: "dm"}
				// Emit each chat twice back-to-back so RunDaily receives genuinely identical
				// (u.Ref, u.Day, u.Lines) units producing identical requestKeys.
				kb.entries = append(kb.entries, entryRec, entryRec)
				kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
				kb.days[id+"@"+day] = wire.KBDayResult{
					Day: day,
					Messages: []wire.KBDayMessage{
						{N: 1, Text: fmt.Sprintf("09:00 我: 木工坊第 %03d 号工位，切料前一定先校水平再下锯。", i)},
						{N: 2, Text: "09:01 木匠乙: 收到。"},
					},
				}
			}
			return kb
		}

		runW := func(w int, pairBarrier bool) (*Curator, *dupKeyTrackingCarpentryModel, *store.Run, *prefetchProbe) {
			runCtx, runCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer runCancel()
			m := &dupKeyTrackingCarpentryModel{pairBarrier: pairBarrier}
			c := newSynthPrefetchCurator(t, buildDupKB(), m, w)
			var probe prefetchProbe
			t.Cleanup(setTestPrefetchOpts(c, prefetchOpts{probe: &probe}))
			run, err := c.RunDaily(runCtx, day, false)
			if err != nil {
				t.Fatalf("RunDaily(W=%d): %v", w, err)
			}
			return c, m, run, &probe
		}
		seqC, seqM, seqRun, _ := runW(1, false)
		// Paired barrier holds the first call of each duplicate requestKey until its adjacent
		// duplicate slot is dispatched, deterministically forcing all 12 calls through prefetchWindow
		// before the consumer marks Done on the first occurrence (no sleep-based timing).
		parC, parM, parRun, parProbe := runW(4, true)

		if seqRun.Counts["digested"] != 6 || seqRun.Counts["digest_unchanged"] != 6 {
			t.Fatalf("W=1 counts digested=%d unchanged=%d, want 6 and 6", seqRun.Counts["digested"], seqRun.Counts["digest_unchanged"])
		}
		if parRun.Counts["digested"] != 6 || parRun.Counts["digest_unchanged"] != 6 {
			t.Fatalf("W=4 counts digested=%d unchanged=%d, want 6 and 6", parRun.Counts["digested"], parRun.Counts["digest_unchanged"])
		}
		if seqM.distinctDailyKeys() != 6 || seqM.dailyCalls.Load() != 6 {
			t.Fatalf("W=1 distinctDailyKeys=%d dailyCalls=%d, want 6 and 6", seqM.distinctDailyKeys(), seqM.dailyCalls.Load())
		}
		if parM.distinctDailyKeys() != 6 {
			t.Fatalf("W=4 distinctDailyKeys=%d, want 6 (proving genuine duplicate requestKeys)", parM.distinctDailyKeys())
		}
		if got := parM.dailyCalls.Load(); got != 12 {
			t.Fatalf("W=4 dailyCalls=%d, want exactly 12 (2 calls per each of 6 duplicate requestKeys)", got)
		}
		if parRun.Counts["model_calls"] != int(parM.calls.Load()) || totalUsageCalls(parC) != int(parM.calls.Load()) {
			t.Fatalf("W=4 usage accounting mismatch: run=%d stub=%d usage=%d",
				parRun.Counts["model_calls"], parM.calls.Load(), totalUsageCalls(parC))
		}
		if parProbe.liveReqs.Load() != 0 || parProbe.bufferedResps.Load() != 0 || parProbe.inFlight.Load() != 0 {
			t.Errorf("non-zero live probe counters after RunDaily: live=%d buf=%d inflight=%d",
				parProbe.liveReqs.Load(), parProbe.bufferedResps.Load(), parProbe.inFlight.Load())
		}
		if parProbe.maxLiveReqs.Load() > 5 || parProbe.maxBufferedResps.Load() > 12 || parProbe.maxInFlight.Load() > 4 {
			t.Errorf("watermark exceeded: maxLive=%d maxBuf=%d maxInFlight=%d",
				parProbe.maxLiveReqs.Load(), parProbe.maxBufferedResps.Load(), parProbe.maxInFlight.Load())
		}
		if outcome(t, seqC) != outcome(t, parC) {
			t.Fatal("duplicate-requestKey outcome differs between Workers=1 and Workers=4")
		}
	})
}

type cancelAtUnitModel struct {
	prefix       string
	cancelOnUnit int
	cancelFn     context.CancelFunc
	calls        atomic.Int64
}

func (m *cancelAtUnitModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.calls.Add(1)
	if r.Step != "daily" {
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	var in struct {
		Chat string `json:"chat"`
	}
	if err := json.Unmarshal([]byte(r.User), &in); err == nil {
		if rawIdx, ok := strings.CutPrefix(in.Chat, "chats/"+m.prefix+"-"); ok {
			if idx, err := strconv.Atoi(rawIdx); err == nil {
				if idx == m.cancelOnUnit && m.cancelFn != nil {
					m.cancelFn()
				}
				if idx >= m.cancelOnUnit {
					<-ctx.Done()
					return model.Response{}, ctx.Err()
				}
			}
		}
	}
	return model.Response{
		Text:      `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`,
		InTokens:  100,
		OutTokens: 30,
	}, nil
}

// TestPrefetchWindowDeadlockEarlyExitNoGoroutineLeak verifies that early exits at part 5 (model
// error, background pause, and context cancellation with blocking workers) unblock all select
// statements, return within the 5s timeout, drain probe counters to 0, and leak no goroutines.
func TestPrefetchWindowDeadlockEarlyExitNoGoroutineLeak(t *testing.T) {
	const (
		day     = "2026-12-06"
		totalN  = 40
		workers = 4
	)

	assertSettled := func(t *testing.T, baseGoroutines int, probe *prefetchProbe) {
		t.Helper()
		if probe.liveReqs.Load() != 0 || probe.bufferedResps.Load() != 0 || probe.inFlight.Load() != 0 {
			t.Errorf("non-zero live probe counters after early exit: liveReqs=%d bufferedResps=%d inFlight=%d",
				probe.liveReqs.Load(), probe.bufferedResps.Load(), probe.inFlight.Load())
		}
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if runtime.NumGoroutine() <= baseGoroutines+2 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Errorf("goroutine leak after early exit: got %d, base was %d", runtime.NumGoroutine(), baseGoroutines)
	}

	t.Run("error_at_part_5", func(t *testing.T) {
		baseG := runtime.NumGoroutine()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kb := buildSynthOrchardKB(t, day, "orchard-exit", totalN)
		stubM := &earlyAbortStubModel{prefix: "orchard-exit", failOnUnit: 5, failErr: model.ErrUnavailable}
		c := newSynthPrefetchCurator(t, kb, stubM, workers)
		var probe prefetchProbe
		t.Cleanup(setTestPrefetchOpts(c, prefetchOpts{probe: &probe}))

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, ErrModelDown) {
			t.Fatalf("RunDaily err = %v, want ErrModelDown", err)
		}
		assertSettled(t, baseG, &probe)
	})

	t.Run("paused_at_part_5", func(t *testing.T) {
		baseG := runtime.NumGoroutine()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		kb := buildSynthOrchardKB(t, day, "orchard-exit", totalN)
		stubM := &earlyAbortStubModel{prefix: "orchard-exit", delay: time.Millisecond}
		c := newSynthPrefetchCurator(t, kb, stubM, workers)
		var checks atomic.Int64
		c.IsPaused = func() bool { return checks.Add(1) >= 5 }
		var probe prefetchProbe
		t.Cleanup(setTestPrefetchOpts(c, prefetchOpts{probe: &probe}))

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, ErrBackgroundPaused) {
			t.Fatalf("RunDaily err = %v, want ErrBackgroundPaused", err)
		}
		assertSettled(t, baseG, &probe)
	})

	t.Run("ctx_cancel_at_part_5", func(t *testing.T) {
		baseG := runtime.NumGoroutine()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runCtx, runCancel := context.WithCancel(ctx)
		defer runCancel()

		kb := buildSynthOrchardKB(t, day, "orchard-exit", totalN)
		stubM := &cancelAtUnitModel{
			prefix:       "orchard-exit",
			cancelOnUnit: 5,
			cancelFn:     runCancel,
		}
		c := newSynthPrefetchCurator(t, kb, stubM, workers)
		var probe prefetchProbe
		t.Cleanup(setTestPrefetchOpts(c, prefetchOpts{probe: &probe}))

		_, err := c.RunDaily(runCtx, day, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunDaily err = %v, want context.Canceled", err)
		}
		assertSettled(t, baseG, &probe)
	})
}

type refusalAndRewriteStubModel struct {
	prefix        string
	refuseUnits   map[int]bool
	rewriteUnits  map[int]bool
	delay         time.Duration
	okCalls       atomic.Int64
	inFlight      atomic.Int64
	maxConcurrent atomic.Int64
}

func (m *refusalAndRewriteStubModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	recordWatermark(&m.inFlight, &m.maxConcurrent, 1)
	defer recordWatermark(&m.inFlight, &m.maxConcurrent, -1)

	if m.delay > 0 {
		select {
		case <-time.After(m.delay):
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		}
	}
	if r.Step == "rewrite" {
		var in schema.RewriteInput
		if err := json.Unmarshal([]byte(r.User), &in); err != nil {
			return model.Response{}, err
		}
		var out schema.RewriteOutput
		for _, it := range in.Items {
			fields := make(map[string]string, len(it.Fields))
			for k, v := range it.Fields {
				fields[k] = strings.ReplaceAll(v, "我", "用户")
			}
			out.Items = append(out.Items, schema.RewriteItem{I: it.I, Fields: fields})
		}
		b, _ := json.Marshal(out)
		m.okCalls.Add(1)
		return model.Response{Text: string(b), InTokens: 40, OutTokens: 30}, nil
	}
	if r.Step != "daily" {
		m.okCalls.Add(1)
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	var in struct {
		Chat  string `json:"chat"`
		Lines []struct {
			N int `json:"n"`
		} `json:"lines"`
	}
	_ = json.Unmarshal([]byte(r.User), &in)
	idx := 0
	if rawIdx, ok := strings.CutPrefix(in.Chat, "chats/"+m.prefix+"-"); ok {
		idx, _ = strconv.Atoi(rawIdx)
	}
	if m.refuseUnits[idx] && len(in.Lines) > 4 {
		return model.Response{}, &model.UnreadableOutputError{Message: fmt.Sprintf("synthetic unreadable on %s (%d lines)", in.Chat, len(in.Lines))}
	}
	if m.rewriteUnits[idx] && len(in.Lines) > 0 {
		resp := map[string]any{
			"summary":    []any{},
			"facts":      []any{},
			"mentions":   []any{},
			"assertions": []any{},
			"observations": []any{
				map[string]any{
					"facet":      "workflow",
					"type":       "habit",
					"text":       fmt.Sprintf("我要求木工坊第 %03d 号工位先校水平再下锯", idx),
					"situation":  "下锯前",
					"choice":     "先校水平再下锯",
					"domain":     "work",
					"confidence": "high",
					"impact":     map[string]any{"moment": "every_turn", "action": "先校水平再下锯"},
					"evidence":   []any{map[string]any{"n": in.Lines[0].N, "quote": "先校水平再下锯"}},
				},
			},
		}
		b, _ := json.Marshal(resp)
		m.okCalls.Add(1)
		return model.Response{Text: string(b), InTokens: 120, OutTokens: 60}, nil
	}
	m.okCalls.Add(1)
	return model.Response{
		Text:      `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`,
		InTokens:  100,
		OutTokens: 30,
	}, nil
}

func buildMultiLineSynthKB(t *testing.T, day, prefix string, count, linesPerUnit int) *synthPrefetchKB {
	t.Helper()
	dayBase, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	dayBase = dayBase.Add(9 * time.Hour)
	kb := &synthPrefetchKB{
		entries: make([]wire.KBEntry, 0, count),
		details: make(map[string]wire.KBDetail, count),
		days:    make(map[string]wire.KBDayResult, count),
	}
	for i := 1; i <= count; i++ {
		id := fmt.Sprintf("%s-%03d", prefix, i)
		name := fmt.Sprintf("Workshop Bench %03d", i)
		meta, _ := json.Marshal(map[string]any{"id": id, "source": "synth", "kind": "dm", "name": name, "mine": true})
		kb.entries = append(kb.entries, wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: dayBase, Source: "synth", Extra: "dm"})
		kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
		msgs := make([]wire.KBDayMessage, 0, linesPerUnit)
		for ln := 1; ln <= linesPerUnit; ln++ {
			msgs = append(msgs, wire.KBDayMessage{
				N:    ln,
				Text: fmt.Sprintf("09:%02d 我: 第 %03d 号工位第 %02d 步坚持先校水平再下锯。", ln%60, i, ln),
			})
		}
		kb.days[id+"@"+day] = wire.KBDayResult{Day: day, Messages: msgs}
	}
	return kb
}

// TestPrefetchWindowDeadlockRefusalSplitAndRewrite verifies that a tight window (W=2, K=2) never
// stalls when 3-level SplitOnRefusal (8 leaf sub-parts per refused unit) and live rewrite calls
// bypass the window, because Advance(seq) actively evicts old slots and releases their credits.
func TestPrefetchWindowDeadlockRefusalSplitAndRewrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const (
		day     = "2026-12-06"
		totalN  = 30
		workers = 2
		windowK = 2
	)
	kb := buildMultiLineSynthKB(t, day, "carpentry-split", totalN, 32)
	stubM := &refusalAndRewriteStubModel{
		prefix:       "carpentry-split",
		refuseUnits:  map[int]bool{3: true, 10: true, 20: true},
		rewriteUnits: map[int]bool{5: true, 15: true},
	}
	c := newSynthPrefetchCurator(t, kb, stubM, workers)
	var probe prefetchProbe
	t.Cleanup(setTestPrefetchOpts(c, prefetchOpts{windowSize: windowK, probe: &probe}))

	run, err := c.RunDaily(ctx, day, false)
	if err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	// 3 units x (1 root + 2 halves + 4 quarters + 8 leaves = 15 split calls) = 45 split calls.
	if run.Counts["daily_split_calls"] < 21 {
		t.Errorf("daily_split_calls = %d, want >= 21 (3 units x 3-level unreadable binary split)", run.Counts["daily_split_calls"])
	}
	if run.Counts["rewrite_calls"] < 2 {
		t.Errorf("rewrite_calls = %d, want >= 2", run.Counts["rewrite_calls"])
	}
	if got := probe.maxBufferedResps.Load(); got > windowK {
		t.Errorf("maxBufferedResps = %d, want <= %d", got, windowK)
	}
	if got := probe.maxLiveReqs.Load(); got > workers+1 {
		t.Errorf("maxLiveReqs = %d, want <= %d", got, workers+1)
	}
	if got := probe.maxInFlight.Load(); got > workers {
		t.Errorf("maxInFlight = %d, want <= %d", got, workers)
	}
	if probe.liveReqs.Load() != 0 || probe.bufferedResps.Load() != 0 || probe.inFlight.Load() != 0 {
		t.Errorf("non-zero live probe counters after RunDaily: live=%d buf=%d inflight=%d",
			probe.liveReqs.Load(), probe.bufferedResps.Load(), probe.inFlight.Load())
	}
	if run.Counts["model_calls"] != int(stubM.okCalls.Load()) {
		t.Errorf("model_calls = %d, want %d", run.Counts["model_calls"], stubM.okCalls.Load())
	}
}

// TestPrefetchWindowDeadlockSharedLimiterContention verifies that prefetch workers and live
// consumer SplitOnRefusal sub-parts sharing a tight model.Limiter complete without circular wait
// or deadlock both when Limiter.Concurrent == W and when Limiter.Concurrent < W.
func TestPrefetchWindowDeadlockSharedLimiterContention(t *testing.T) {
	for _, tc := range []struct {
		name       string
		concurrent int
	}{
		{name: "limiter_equal_workers", concurrent: 2},
		{name: "limiter_below_workers", concurrent: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			const (
				day     = "2026-12-06"
				totalN  = 16
				workers = 2
				windowK = 2
			)
			kb := buildMultiLineSynthKB(t, day, "pottery-lim", totalN, 16)
			rawStub := &refusalAndRewriteStubModel{
				prefix:      "pottery-lim",
				refuseUnits: map[int]bool{2: true, 6: true, 11: true},
				delay:       5 * time.Millisecond,
			}
			lim := &model.Limiter{Concurrent: tc.concurrent, PerMinute: 1000, Window: time.Minute}
			limited := model.Limited{Model: rawStub, Limit: lim}

			c := newSynthPrefetchCurator(t, kb, limited, workers)
			var probe prefetchProbe
			t.Cleanup(setTestPrefetchOpts(c, prefetchOpts{windowSize: windowK, probe: &probe}))

			run, err := c.RunDaily(ctx, day, false)
			if err != nil {
				t.Fatalf("RunDaily under shared Limiter(concurrent=%d): %v", tc.concurrent, err)
			}
			if got := rawStub.maxConcurrent.Load(); got > int64(tc.concurrent) {
				t.Errorf("maxConcurrent at stub = %d, want <= %d (Limiter.Concurrent)", got, tc.concurrent)
			}
			// 3 units x (1 root + 2 halves + 4 leaves = 7 split calls for 16->8->4) = 21 split calls.
			if run.Counts["daily_split_calls"] < 9 {
				t.Errorf("daily_split_calls = %d, want >= 9", run.Counts["daily_split_calls"])
			}
			if got := probe.maxBufferedResps.Load(); got > windowK {
				t.Errorf("maxBufferedResps = %d, want <= %d", got, windowK)
			}
			if got := probe.maxInFlight.Load(); got > workers {
				t.Errorf("maxInFlight = %d, want <= %d", got, workers)
			}
			if run.Counts["model_calls"] != int(rawStub.okCalls.Load()) {
				t.Errorf("model_calls = %d, want %d", run.Counts["model_calls"], rawStub.okCalls.Load())
			}
		})
	}
}

type ledgerWriteMidPassStubModel struct {
	calls                atomic.Int64
	dailyCalls           atomic.Int64
	stateDir             string
	ledgerNow            func() *ledger.State // the pass's current ledger (staged until its commit)
	checkMidPassTiming   bool
	midPassVerifiedCount atomic.Int64
	nonEmptyReqDigests   atomic.Int64
	mu                   sync.Mutex
	timingErrs           []string
}

func (m *ledgerWriteMidPassStubModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	m.calls.Add(1)
	if r.Step != "daily" {
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	m.dailyCalls.Add(1)
	var in struct {
		Chat         string `json:"chat"`
		LedgerDigest string `json:"ledger_digest"`
	}
	_ = json.Unmarshal([]byte(r.User), &in)
	if in.LedgerDigest != "" {
		m.nonEmptyReqDigests.Add(1)
	}
	if m.checkMidPassTiming && in.Chat != "chats/persona-garden-001" {
		var errMsg string
		// The first unit's ledger change is the pass's own until its commit: staged, not on the disk.
		if _, serr := os.Stat(filepath.Join(m.stateDir, ledger.File)); serr == nil {
			errMsg = fmt.Sprintf("%s: ledger-state.json written before the commit", in.Chat)
		} else if liveDigest := m.ledgerNow().Digest(ledger.DefaultDigestMaxRules); liveDigest == "" {
			errMsg = fmt.Sprintf("%s: the pass's staged ledger digest is empty at mid-pass call", in.Chat)
		} else if in.LedgerDigest != "" {
			errMsg = fmt.Sprintf("%s: request carried mid-pass ledger_digest %q instead of pre-Stage-2 empty snapshot", in.Chat, in.LedgerDigest)
		} else {
			m.midPassVerifiedCount.Add(1)
		}
		if errMsg != "" {
			m.mu.Lock()
			m.timingErrs = append(m.timingErrs, errMsg)
			m.mu.Unlock()
		}
	}
	if in.Chat == "chats/persona-garden-001" {
		resp := `{
			"summary": [],
			"facts": [],
			"mentions": [],
			"assertions": [],
			"observations": [{
				"facet": "interaction",
				"type": "rule",
				"text": "移栽番茄苗前必须先把苗床浇透，不要在正午移栽",
				"situation": "移栽番茄苗",
				"choice": "先把苗床浇透再移栽",
				"domain": "work",
				"confidence": "high",
				"impact": {"moment": "report", "action": "移栽番茄苗前先把苗床浇透"},
				"evidence": [{"n": 1, "quote": "必须先把苗床浇透"}]
			}]
		}`
		return model.Response{Text: resp, InTokens: 150, OutTokens: 80}, nil
	}
	return model.Response{
		Text:      `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`,
		InTokens:  100,
		OutTokens: 30,
	}, nil
}

// TestPrefetchWindowSingleDayLedgerSnapshot verifies that a normal (non-forced) single-day
// RunDaily shares one pre-Stage-2 ledgerDigest snapshot across Workers=1 and Workers=4, so a
// ledger rule written by unit 1 never invalidates prefetched requestKeys for units 2..6.
func TestPrefetchWindowSingleDayLedgerSnapshot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const day = "2026-12-06"
	buildKB := func() *synthPrefetchKB {
		updated := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
		kb := &synthPrefetchKB{
			details: map[string]wire.KBDetail{},
			days:    map[string]wire.KBDayResult{},
		}
		for i := 1; i <= 6; i++ {
			id := fmt.Sprintf("persona-garden-%03d", i)
			name := fmt.Sprintf("Garden Assistant %03d", i)
			meta, _ := json.Marshal(map[string]any{"id": id, "source": "persona", "kind": "assistant", "name": name, "mine": true})
			kb.entries = append(kb.entries, wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: updated, Source: "persona", Extra: "assistant"})
			kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
			text := fmt.Sprintf("10:00 我: 苗床常规巡检第 %03d 号记录。", i)
			if i == 1 {
				text = "10:00 我: 移栽番茄苗前必须先把苗床浇透，不能在正午移栽"
			}
			kb.days[id+"@"+day] = wire.KBDayResult{
				Day: day,
				Messages: []wire.KBDayMessage{
					{N: 1, Text: text},
					{N: 2, Text: "10:01 助手: 明白了。"},
				},
			}
		}
		return kb
	}

	runW := func(w int) (*Curator, *ledgerWriteMidPassStubModel, string) {
		m := &ledgerWriteMidPassStubModel{}
		c := newSynthPrefetchCurator(t, buildKB(), m, w)
		c.Cfg.Mode = "review"
		m.stateDir = c.St.Dir
		m.ledgerNow = c.loadLedger
		m.checkMidPassTiming = w == 1
		var prefetchedLog string
		c.Logf = func(format string, args ...any) {
			if strings.HasPrefix(format, "prefetched ") {
				prefetchedLog = fmt.Sprintf(format, args...)
			}
		}
		if _, err := c.RunDaily(ctx, day, false); err != nil {
			t.Fatalf("RunDaily(W=%d): %v", w, err)
		}
		return c, m, prefetchedLog
	}

	c1, m1, _ := runW(1)
	c4, m4, pfLog := runW(4)

	if len(m1.timingErrs) > 0 {
		t.Fatalf("W=1 mid-pass ledger snapshot timing errors:\n%s", strings.Join(m1.timingErrs, "\n"))
	}
	if got := m1.midPassVerifiedCount.Load(); got != 5 {
		t.Fatalf("W=1 mid-pass ledger timing checks verified = %d, want 5 (units 2..6 after unit 1 staged its ledger change)", got)
	}
	if got := m1.nonEmptyReqDigests.Load(); got != 0 {
		t.Errorf("W=1 requests with non-empty ledger_digest = %d, want 0 (pre-Stage-2 empty snapshot)", got)
	}
	if got := m4.nonEmptyReqDigests.Load(); got != 0 {
		t.Errorf("W=4 requests with non-empty ledger_digest = %d, want 0 (pre-Stage-2 empty snapshot)", got)
	}
	if liveDigest := c4.ledgerDigest(); liveDigest == "" {
		t.Fatal("expected unit 1's ledger change in ledger-state.json after the commit")
	}
	if m1.dailyCalls.Load() != 6 || m4.dailyCalls.Load() != 6 || m1.calls.Load() != m4.calls.Load() {
		t.Errorf("model calls W=1:(daily=%d total=%d) W=4:(daily=%d total=%d), want daily=6 and equal totals",
			m1.dailyCalls.Load(), m1.calls.Load(), m4.dailyCalls.Load(), m4.calls.Load())
	}
	if !strings.HasPrefix(pfLog, "prefetched 6 of 6 calls") {
		t.Errorf("unexpected prefetch log: %q", pfLog)
	}
	if outcome(t, c1) != outcome(t, c4) {
		t.Fatal("outcome differs between Workers=1 and Workers=4 with single-day ledger snapshot")
	}
	b1, err := os.ReadFile(filepath.Join(c1.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	b4, err := os.ReadFile(filepath.Join(c4.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(b1) == 0 || len(b1) != len(b4) {
		t.Fatalf("state.json raw length W=1:%d W=4:%d", len(b1), len(b4))
	}
	if ca, cb := canonicalJSONBytes(t, b1), canonicalJSONBytes(t, b4); !bytes.Equal(ca, cb) {
		i := 0
		for i < len(ca) && i < len(cb) && ca[i] == cb[i] {
			i++
		}
		t.Errorf("canonical state.json differs between Workers=1 and Workers=4 at byte %d:\n...%s\n...%s",
			i, ca[max(0, i-120):min(len(ca), i+120)], cb[max(0, i-120):min(len(cb), i+120)])
	}
}

// TestPrefetchWindowCloseSummaryLogFormat pins the exact literal format of the Close() summary
// log line emitted with zero-valued Curator.prefetchOpts (production path), verifying the stable
// prefix and the three appended integer peak watermarks without timing-dependent pre-seeded Done
// skips (skipped_done counting is covered deterministically by TestPrefetchEarlyDoneHasSkips077).
func TestPrefetchWindowCloseSummaryLogFormat(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const (
		day     = "2026-12-06"
		workers = 4
	)
	kb := buildSynthOrchardKB(t, day, "pottery-log", 10)
	m := &earlyAbortStubModel{prefix: "pottery-log"}
	c := newSynthPrefetchCurator(t, kb, m, workers)
	// Leave c.prefetchOpts strictly zero-valued (production path; no test probe injected).

	var prefetchedLines []string
	c.Logf = func(format string, args ...any) {
		if strings.HasPrefix(format, "prefetched ") {
			prefetchedLines = append(prefetchedLines, fmt.Sprintf(format, args...))
		}
	}

	if _, err := c.RunDaily(ctx, day, false); err != nil {
		t.Fatalf("RunDaily: %v", err)
	}
	if len(prefetchedLines) != 1 {
		t.Fatalf("prefetched summary lines = %d (%v), want exactly 1", len(prefetchedLines), prefetchedLines)
	}

	re := regexp.MustCompile(`^prefetched 10 of 10 calls with 4 workers in [0-9]+\.[0-9]s \(skipped_done=0\) max_live_reqs=([0-9]+) max_buffered_resps=([0-9]+) max_in_flight=([0-9]+)$`)
	matches := re.FindStringSubmatch(prefetchedLines[0])
	if matches == nil {
		t.Fatalf("prefetched summary log format mismatch:\n got=%q\nwant=%s", prefetchedLines[0], re.String())
	}
	maxLive, _ := strconv.Atoi(matches[1])
	maxBuf, _ := strconv.Atoi(matches[2])
	maxInFlight, _ := strconv.Atoi(matches[3])
	if maxLive < 1 || maxLive > workers+1 {
		t.Errorf("logged max_live_reqs = %d, want in [1, %d] (line=%q)", maxLive, workers+1, prefetchedLines[0])
	}
	if maxBuf < 1 || maxBuf > 3*workers {
		t.Errorf("logged max_buffered_resps = %d, want in [1, %d] (line=%q)", maxBuf, 3*workers, prefetchedLines[0])
	}
	if maxInFlight < 1 || maxInFlight > workers {
		t.Errorf("logged max_in_flight = %d, want in [1, %d] (line=%q)", maxInFlight, workers, prefetchedLines[0])
	}
}

// ckptUnitsDone counts the units day's checkpoint records as finished (Stage 2's unit lines).
func ckptUnitsDone(t *testing.T, c *Curator, day string) int {
	t.Helper()
	n := 0
	path := filepath.Join(DailyCheckpointDir(c.St.Dir, day), dailyStage2File)
	if _, _, err := readDailyJSONL(path, func(r dailyCkptRecord) {
		if r.Kind == "unit" {
			n++
		}
	}); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return n
}
