package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Equal-scale synthetic corpus for three-stage daily memory measurement:
// 950 units total (680 single-part admitted DMs + 20 two-part admitted DMs + 250 dropped muted
// broadcast groups) -> 700 admitted units -> 720 daily model calls.
// Uses only public Curator / kbsrc / model / store entrypoints so this file can be copied verbatim
// onto baseline commits for apples-to-apples before/after comparison.
const (
	benchSinglePartUnits = 680
	benchTwoPartUnits    = 20
	benchDroppedUnits    = 250
	benchTotalUnits      = benchSinglePartUnits + benchTwoPartUnits + benchDroppedUnits // 950
	benchAdmittedUnits   = benchSinglePartUnits + benchTwoPartUnits                     // 700
	benchDailyCalls      = benchSinglePartUnits + 2*benchTwoPartUnits                   // 720
)

type benchSynthKB struct {
	day     string
	updated time.Time
	entries []wire.KBEntry
}

func newBenchSynthKB(day string) *benchSynthKB {
	updated := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	entries := make([]wire.KBEntry, 0, benchTotalUnits)
	for i := 1; i <= benchSinglePartUnits; i++ {
		id := fmt.Sprintf("orchard-dm-%04d", i)
		entries = append(entries, wire.KBEntry{
			Kind: "chats", ID: id, Name: fmt.Sprintf("Orchard Bench DM %04d", i),
			Updated: updated, Source: "synth", Extra: "dm",
		})
	}
	for i := 1; i <= benchTwoPartUnits; i++ {
		id := fmt.Sprintf("bakery-long-%04d", i)
		entries = append(entries, wire.KBEntry{
			Kind: "chats", ID: id, Name: fmt.Sprintf("Bakery Bench Long %04d", i),
			Updated: updated, Source: "synth", Extra: "dm",
		})
	}
	for i := 1; i <= benchDroppedUnits; i++ {
		id := fmt.Sprintf("bulletin-drop-%04d", i)
		entries = append(entries, wire.KBEntry{
			Kind: "chats", ID: id, Name: fmt.Sprintf("Orchard Bulletin %04d", i),
			Updated: updated, Source: "synth", Extra: "group",
		})
	}
	return &benchSynthKB{day: day, updated: updated, entries: entries}
}

func (k *benchSynthKB) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }

func (k *benchSynthKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if kind != "chats" {
		return wire.KBDetail{}, kbsrc.ErrNotFound
	}
	var meta map[string]any
	switch {
	case strings.HasPrefix(id, "orchard-dm-"), strings.HasPrefix(id, "bakery-long-"):
		meta = map[string]any{"id": id, "source": "synth", "kind": "dm", "name": "Bench " + id, "mine": true}
	case strings.HasPrefix(id, "bulletin-drop-"):
		meta = map[string]any{"id": id, "source": "synth", "kind": "group", "name": "Bench " + id, "muted": true}
	default:
		return wire.KBDetail{}, kbsrc.ErrNotFound
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return wire.KBDetail{}, err
	}
	return wire.KBDetail{Kind: kind, ID: id, Meta: raw}, nil
}

func (k *benchSynthKB) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if day != k.day {
		return wire.KBDayResult{}, kbsrc.ErrNotFound
	}
	id := strings.TrimPrefix(chat, "chats/")
	nLines := 100
	dropped := false
	switch {
	case strings.HasPrefix(id, "orchard-dm-"):
		nLines = 100 // ~8,900 tokens <= dailyBatchTokens (12,000) -> 1 part
	case strings.HasPrefix(id, "bakery-long-"):
		nLines = 160 // ~14,240 tokens > dailyBatchTokens (12,000), core 10,000 -> 2 parts
	case strings.HasPrefix(id, "bulletin-drop-"):
		nLines = 50
		dropped = true
	default:
		return wire.KBDayResult{}, kbsrc.ErrNotFound
	}
	msgs := make([]wire.KBDayMessage, nLines)
	for ln := 1; ln <= nLines; ln++ {
		hh := 8 + (ln/60)%12
		mm := ln % 60
		if dropped {
			// Single sender in a muted group hits triage RNoise deterministically (0 model calls).
			msgs[ln-1] = wire.KBDayMessage{
				N: ln,
				Text: fmt.Sprintf("%02d:%02d Orchard Bulletin: Synthetic notice %s line %03d: shed inventory tally, "+
					"crate slat counts, trellis tension check, watering schedule reminder, cellar temperature note, "+
					"greenhouse vent status, seed tray check, and packing twine log for plot sector %d.",
					hh, mm, id, ln, ln%7),
			}
			continue
		}
		spk := "Keeper"
		if ln%2 == 1 {
			spk = "我"
		}
		msgs[ln-1] = wire.KBDayMessage{
			N: ln,
			Text: fmt.Sprintf("%02d:%02d %s: Orchard ledger bench entry %s line %03d: inspect wooden crate slats, "+
				"moisture gauges, trellis wire tension, cellar shelf tags, seed tray airflow, barrel bungs, "+
				"greenhouse vents, harvest tally sheets, packing twine spools, and cold-frame latches before "+
				"afternoon dispatch across plot sector %d.",
				hh, mm, spk, id, ln, ln%7),
		}
	}
	return wire.KBDayResult{Day: day, Messages: msgs}, nil
}

func (k *benchSynthKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return k.entries, nil
}

func (k *benchSynthKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func (k *benchSynthKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Orchard Keeper"}, nil
}

type benchSynthModel struct {
	dailyCalls atomic.Int64
	totalCalls atomic.Int64
	replyPad   string
}

func newBenchSynthModel() *benchSynthModel {
	// ~6 KiB synthetic summary payload per daily reply so response memory reflects realistic
	// multi-kilobyte structured JSON without triggering rewrites or consolidation bloat.
	var sb strings.Builder
	for i := 1; i <= 18; i++ {
		if i > 1 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb,
			`{"topic":"sector-%02d","text":"Synthetic orchard bench note %02d verifying crate slats, trellis tension, moisture gauges, cellar shelf labels, seed tray airflow, greenhouse vents, barrel bungs, and twine spools before dispatch."}`,
			i, i)
	}
	return &benchSynthModel{replyPad: sb.String()}
}

func (m *benchSynthModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	m.totalCalls.Add(1)
	if r.Step != "daily" {
		switch r.Step {
		case "consolidate":
			return model.Response{Text: `{"decisions":[]}`, InTokens: 20, OutTokens: 10}, nil
		case "abstract":
			return model.Response{Text: `{"abstracts":[]}`, InTokens: 20, OutTokens: 10}, nil
		case "review":
			return model.Response{Text: `{"answers":[]}`, InTokens: 20, OutTokens: 10}, nil
		case "merge":
			return model.Response{Text: `{"kinds":[]}`, InTokens: 20, OutTokens: 10}, nil
		default:
			return model.Response{Text: `{}`, InTokens: 20, OutTokens: 10}, nil
		}
	}
	select {
	case <-time.After(200 * time.Microsecond):
	case <-ctx.Done():
		return model.Response{}, ctx.Err()
	}
	n := m.dailyCalls.Add(1)
	resp := fmt.Sprintf(`{"summary":[%s],"facts":[],"practices":[],"knowledge":[],"mentions":[],"assertions":[],"observations":[]}`, m.replyPad)
	return model.Response{Text: resp, InTokens: 8900, OutTokens: 1200 + int(n%17)}, nil
}

type stageMemPeak struct {
	vmRSS     uint64
	heapInuse uint64
}

func (p *stageMemPeak) record(rss, heap uint64) {
	if rss > p.vmRSS {
		p.vmRSS = rss
	}
	if heap > p.heapInuse {
		p.heapInuse = heap
	}
}

func benchReadProcMemBytes() (vmHWM, vmRSS uint64) {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		var kb uint64
		if _, err := fmt.Sscanf(line, "VmHWM:\t%d kB", &kb); err == nil {
			vmHWM = kb * 1024
		}
		if _, err := fmt.Sscanf(line, "VmRSS:\t%d kB", &kb); err == nil {
			vmRSS = kb * 1024
		}
	}
	return vmHWM, vmRSS
}

func benchToMiB(bytes uint64) float64 {
	return float64(bytes) / (1024 * 1024)
}

// BenchmarkDailyThreeStageMemory runs one complete synthetic daily pass (950 units, 700 admitted,
// 720 daily model calls, Workers=4) covering read+triage, prefetch, and sequential digest through
// Curator.RunDaily. It splits memory sampling at the "stage read+triage done:" boundary shared
// identically by both batch and streaming implementations (no production hooks) and reports:
//   - read_triage_{vmrss,heapinuse}_MiB (Stage 1: read + triage)
//   - post_triage_{vmrss,heapinuse}_MiB (after triage: prefetch + sequential digest + post-digest)
//   - total_vmhwm_MiB (single process-lifetime VmHWM peak) and total_{vmrss,heapinuse}_MiB
//
// Intended for explicit manual invocation with -benchtime=1x; default go test skips benchmarks.
func BenchmarkDailyThreeStageMemory(b *testing.B) {
	const (
		day     = "2026-12-06"
		workers = 4
	)
	now := time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)

	var (
		lastTriage     stageMemPeak
		lastPostTriage stageMemPeak
		lastTotal      stageMemPeak
		lastTotalHWM   uint64
		lastUnits      int
		lastAdm        int
		lastCalls      int64
	)

	runtime.GC()
	debug.FreeOSMemory()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		dir := b.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			b.Fatalf("store.Open: %v", err)
		}
		kb := newBenchSynthKB(day)
		stubM := newBenchSynthModel()
		cfg := Defaults()
		cfg.Mode = "shadow"
		cfg.Language = "en"
		cfg.Graph = true
		cfg.Tiers = true
		cfg.AdmitAllBelowTokens = 0
		cfg.BackfillDays = 0

		var (
			mu          sync.Mutex
			phase       int32 // 0 = read+triage, 1 = post-triage (prefetch + digest)
			sawBoundary atomic.Bool
			triagePeak  stageMemPeak
			postPeak    stageMemPeak
			totalPeak   stageMemPeak
			totalHWM    uint64
		)
		sample := func(ph int32) {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			hwm, rss := benchReadProcMemBytes()
			mu.Lock()
			if hwm > totalHWM {
				totalHWM = hwm
			}
			totalPeak.record(rss, ms.HeapInuse)
			if ph == 0 {
				triagePeak.record(rss, ms.HeapInuse)
			} else {
				postPeak.record(rss, ms.HeapInuse)
			}
			mu.Unlock()
		}

		c := &Curator{
			Src:     kb,
			Model:   stubM,
			St:      st,
			Cfg:     cfg,
			Loc:     time.UTC,
			Now:     func() time.Time { return now },
			Live:    &Live{},
			Workers: workers,
			Logf: func(format string, args ...any) {
				msg := fmt.Sprintf(format, args...)
				if strings.Contains(msg, "stage read+triage done:") {
					sample(0)
					sawBoundary.Store(true)
					atomic.StoreInt32(&phase, 1)
					sample(1)
				}
			},
		}

		stopSample := make(chan struct{})
		sampleDone := make(chan struct{})
		go func() {
			defer close(sampleDone)
			tk := time.NewTicker(5 * time.Millisecond)
			defer tk.Stop()
			for {
				sample(atomic.LoadInt32(&phase))
				select {
				case <-stopSample:
					return
				case <-tk.C:
				}
			}
		}()

		sample(0)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		_, err = c.RunDaily(ctx, day, false)
		cancel()
		sample(atomic.LoadInt32(&phase))
		close(stopSample)
		<-sampleDone

		if err != nil {
			_ = st.Close()
			b.Fatalf("RunDaily: %v", err)
		}
		if !sawBoundary.Load() {
			_ = st.Close()
			b.Fatal("did not observe \"stage read+triage done:\" phase boundary log")
		}
		funnel := st.S.Funnel[day]
		unitsTotal := 0
		for _, n := range funnel.Sources {
			unitsTotal += n
		}
		admittedTotal := funnel.Admitted
		dailyCalls := stubM.dailyCalls.Load()
		_ = st.Close()

		if unitsTotal != benchTotalUnits || admittedTotal != benchAdmittedUnits || dailyCalls != benchDailyCalls {
			b.Fatalf("synthetic scale mismatch: units=%d admitted=%d dailyCalls=%d, want %d / %d / %d",
				unitsTotal, admittedTotal, dailyCalls, benchTotalUnits, benchAdmittedUnits, benchDailyCalls)
		}

		lastTriage, lastPostTriage, lastTotal, lastTotalHWM = triagePeak, postPeak, totalPeak, totalHWM
		lastUnits, lastAdm, lastCalls = unitsTotal, admittedTotal, dailyCalls
	}

	b.ReportMetric(benchToMiB(lastTriage.vmRSS), "read_triage_vmrss_MiB")
	b.ReportMetric(benchToMiB(lastTriage.heapInuse), "read_triage_heapinuse_MiB")

	b.ReportMetric(benchToMiB(lastPostTriage.vmRSS), "post_triage_vmrss_MiB")
	b.ReportMetric(benchToMiB(lastPostTriage.heapInuse), "post_triage_heapinuse_MiB")

	b.ReportMetric(benchToMiB(lastTotalHWM), "total_vmhwm_MiB")
	b.ReportMetric(benchToMiB(lastTotal.vmRSS), "total_vmrss_MiB")
	b.ReportMetric(benchToMiB(lastTotal.heapInuse), "total_heapinuse_MiB")

	b.ReportMetric(float64(lastUnits), "units")
	b.ReportMetric(float64(lastAdm), "admitted")
	b.ReportMetric(float64(lastCalls), "daily_calls")
}
