package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sort"
	"strings"
	"time"
	"unsafe"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const bytesPerMiB = 1024.0 * 1024.0

func toMiB(b uint64) float64 { return float64(b) / bytesPerMiB }
func toMiBi(b int64) float64 { return float64(b) / bytesPerMiB }

// memprofStageSample records a point-in-time Go runtime + OS memory reading.
type memprofStageSample struct {
	Stage             string  `json:"stage"`
	ElapsedMs         int64   `json:"elapsed_ms"`
	HeapAllocBytes    uint64  `json:"heap_alloc_bytes"`
	HeapAllocMiB      float64 `json:"heap_alloc_mib"`
	HeapInuseBytes    uint64  `json:"heap_inuse_bytes"`
	HeapInuseMiB      float64 `json:"heap_inuse_mib"`
	HeapIdleBytes     uint64  `json:"heap_idle_bytes"`
	HeapIdleMiB       float64 `json:"heap_idle_mib"`
	HeapReleasedBytes uint64  `json:"heap_released_bytes"`
	HeapReleasedMiB   float64 `json:"heap_released_mib"`
	HeapSysBytes      uint64  `json:"heap_sys_bytes"`
	HeapSysMiB        float64 `json:"heap_sys_mib"`
	HeapIdleUnrelMiB  float64 `json:"heap_idle_unreleased_mib"`
	NonHeapSysMiB     float64 `json:"non_heap_sys_mib"`
	LinuxEquivRSSMiB  float64 `json:"linux_equiv_rss_mib"`
	StackInuseMiB     float64 `json:"stack_inuse_mib"`
	MSpanMCacheMiB    float64 `json:"mspan_mcache_mib"`
	SysBytes          uint64  `json:"sys_bytes"`
	SysMiB            float64 `json:"sys_mib"`
	TotalAllocMiB     float64 `json:"total_alloc_mib"`
	NextGCMiB         float64 `json:"next_gc_mib"`
	HeapObjects       uint64  `json:"heap_objects"`
	NumGC             uint32  `json:"num_gc"`
	GCCPUFraction     float64 `json:"gc_cpu_fraction"`
	VmRSSBytes        int64   `json:"vm_rss_bytes,omitempty"`
	VmRSSMiB          float64 `json:"vm_rss_mib,omitempty"`
	VmHWMBytes        int64   `json:"vm_hwm_bytes,omitempty"`
	VmHWMMiB          float64 `json:"vm_hwm_mib,omitempty"`
	Note              string  `json:"note,omitempty"`
}

func sampleMemprofStage(stage string, start time.Time, forceGC bool, note string) memprofStageSample {
	if forceGC {
		runtime.GC()
		runtime.GC()
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	rs := memguard.Sample()
	rss := rs.VmRSSBytes
	hwm := rs.VmHWMBytes
	if rss == 0 || hwm == 0 {
		osRSS, osHWM := readProcessOSMemory()
		if rss == 0 {
			rss = osRSS
		}
		if hwm == 0 {
			hwm = osHWM
		}
	}
	var idleUnrel uint64
	if ms.HeapIdle > ms.HeapReleased {
		idleUnrel = ms.HeapIdle - ms.HeapReleased
	}
	var nonHeapSys uint64
	if ms.Sys > ms.HeapSys {
		nonHeapSys = ms.Sys - ms.HeapSys
	}
	linuxEquiv := ms.HeapInuse + idleUnrel + nonHeapSys
	return memprofStageSample{
		Stage:             stage,
		ElapsedMs:         time.Since(start).Milliseconds(),
		HeapAllocBytes:    ms.HeapAlloc,
		HeapAllocMiB:      toMiB(ms.HeapAlloc),
		HeapInuseBytes:    ms.HeapInuse,
		HeapInuseMiB:      toMiB(ms.HeapInuse),
		HeapIdleBytes:     ms.HeapIdle,
		HeapIdleMiB:       toMiB(ms.HeapIdle),
		HeapReleasedBytes: ms.HeapReleased,
		HeapReleasedMiB:   toMiB(ms.HeapReleased),
		HeapSysBytes:      ms.HeapSys,
		HeapSysMiB:        toMiB(ms.HeapSys),
		HeapIdleUnrelMiB:  toMiB(idleUnrel),
		NonHeapSysMiB:     toMiB(nonHeapSys),
		LinuxEquivRSSMiB:  toMiB(linuxEquiv),
		StackInuseMiB:     toMiB(ms.StackInuse),
		MSpanMCacheMiB:    toMiB(ms.MSpanInuse + ms.MCacheInuse),
		SysBytes:          ms.Sys,
		SysMiB:            toMiB(ms.Sys),
		TotalAllocMiB:     toMiB(ms.TotalAlloc),
		NextGCMiB:         toMiB(ms.NextGC),
		HeapObjects:       ms.HeapObjects,
		NumGC:             ms.NumGC,
		GCCPUFraction:     ms.GCCPUFraction,
		VmRSSBytes:        rss,
		VmRSSMiB:          toMiBi(rss),
		VmHWMBytes:        hwm,
		VmHWMMiB:          toMiBi(hwm),
		Note:              note,
	}
}

// memprofSite summarizes live heap allocations attributed to one Go function/package from runtime.MemProfile.
type memprofSite struct {
	Function     string  `json:"function"`
	InUseBytes   int64   `json:"inuse_bytes"`
	InUseMiB     float64 `json:"inuse_mib"`
	InUseObjects int64   `json:"inuse_objects"`
	AllocBytes   int64   `json:"alloc_bytes"`
	AllocMiB     float64 `json:"alloc_mib"`
}

// scaleHeapSample applies Go runtime/pprof's exact Poisson sampling correction to runtime.MemProfileRecord counts.
func scaleHeapSample(count, size, rate int64) (int64, int64) {
	if count <= 0 || size <= 0 {
		return 0, 0
	}
	if rate <= 1 {
		return count, size
	}
	avgSize := float64(size) / float64(count)
	scale := 1.0 / (1.0 - math.Exp(-avgSize/float64(rate)))
	return int64(float64(count) * scale), int64(float64(size) * scale)
}

func captureMemProfileTop(limit int) (topFuncs []memprofSite, topPkgs []memprofSite, totalInUse int64) {
	runtime.GC()
	n, _ := runtime.MemProfile(nil, false)
	recs := make([]runtime.MemProfileRecord, n+64)
	n, ok := runtime.MemProfile(recs, false)
	if !ok {
		recs = make([]runtime.MemProfileRecord, n+256)
		n, _ = runtime.MemProfile(recs, false)
	}
	recs = recs[:n]
	rate := int64(runtime.MemProfileRate)

	byFunc := map[string]*memprofSite{}
	byPkg := map[string]*memprofSite{}

	pkgOf := func(fn string) string {
		if fn == "" {
			return "unknown"
		}
		// Keep package path + receiver prefix trimmed to package level.
		lastSlash := strings.LastIndexByte(fn, '/')
		dotIdx := strings.IndexByte(fn[lastSlash+1:], '.')
		if dotIdx < 0 {
			return fn
		}
		return fn[:lastSlash+1+dotIdx]
	}

	for i := range recs {
		r := &recs[i]
		inUseObjs, inUse := scaleHeapSample(r.InUseObjects(), r.InUseBytes(), rate)
		_, allocScaled := scaleHeapSample(r.AllocObjects, r.AllocBytes, rate)
		if inUse <= 0 && allocScaled <= 0 {
			continue
		}
		totalInUse += inUse
		stack := r.Stack()
		if len(stack) == 0 {
			continue
		}
		frames := runtime.CallersFrames(stack)
		fnName := "unknown"
		pkgName := "unknown"
		// Pick the deepest non-runtime enkeep-memory frame if present, else top frame.
		for {
			fr, more := frames.Next()
			if fr.Function != "" {
				if fnName == "unknown" {
					fnName = fr.Function
					pkgName = pkgOf(fr.Function)
				}
				if strings.Contains(fr.Function, "enkeep-memory") {
					fnName = fr.Function
					pkgName = pkgOf(fr.Function)
					break
				}
			}
			if !more {
				break
			}
		}
		if s := byFunc[fnName]; s != nil {
			s.InUseBytes += inUse
			s.InUseObjects += inUseObjs
			s.AllocBytes += allocScaled
		} else {
			byFunc[fnName] = &memprofSite{
				Function:     fnName,
				InUseBytes:   inUse,
				InUseObjects: inUseObjs,
				AllocBytes:   allocScaled,
			}
		}
		if s := byPkg[pkgName]; s != nil {
			s.InUseBytes += inUse
			s.InUseObjects += inUseObjs
			s.AllocBytes += allocScaled
		} else {
			byPkg[pkgName] = &memprofSite{
				Function:     pkgName,
				InUseBytes:   inUse,
				InUseObjects: inUseObjs,
				AllocBytes:   allocScaled,
			}
		}
	}

	collect := func(m map[string]*memprofSite) []memprofSite {
		out := make([]memprofSite, 0, len(m))
		for _, v := range m {
			v.InUseMiB = toMiBi(v.InUseBytes)
			v.AllocMiB = toMiBi(v.AllocBytes)
			out = append(out, *v)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].InUseBytes != out[j].InUseBytes {
				return out[i].InUseBytes > out[j].InUseBytes
			}
			return out[i].AllocBytes > out[j].AllocBytes
		})
		if limit > 0 && len(out) > limit {
			out = out[:limit]
		}
		return out
	}
	return collect(byFunc), collect(byPkg), totalInUse
}

func writeHeapProfileFile(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	runtime.GC()
	err = pprof.WriteHeapProfile(f)
	cerr := f.Close()
	if err != nil {
		return err
	}
	return cerr
}

// memprofSizeWalker estimates unique in-memory Go struct + slice + deduplicated string payload bytes.
type memprofSizeWalker struct {
	seenStr map[*byte]int
}

func newMemprofSizeWalker() *memprofSizeWalker {
	return &memprofSizeWalker{seenStr: make(map[*byte]int, 65536)}
}

func (w *memprofSizeWalker) str(s string) uint64 {
	if len(s) == 0 {
		return 0
	}
	p := unsafe.StringData(s)
	if prev, ok := w.seenStr[p]; ok {
		if len(s) <= prev {
			return 0
		}
		delta := uint64(len(s) - prev)
		w.seenStr[p] = len(s)
		return delta
	}
	w.seenStr[p] = len(s)
	return uint64(len(s))
}

func (w *memprofSizeWalker) strSlice(xs []string) uint64 {
	if xs == nil {
		return 0
	}
	b := uint64(cap(xs)) * uint64(unsafe.Sizeof(""))
	for _, s := range xs {
		b += w.str(s)
	}
	return b
}

func (w *memprofSizeWalker) storeEvidenceSlice(evs []store.Evidence) uint64 {
	if evs == nil {
		return 0
	}
	b := uint64(cap(evs)) * uint64(unsafe.Sizeof(store.Evidence{}))
	for i := range evs {
		e := &evs[i]
		b += w.str(e.Chat) + w.str(e.Day) + w.str(e.Speaker) + w.str(e.Role) + w.str(e.Quote)
	}
	return b
}

func (w *memprofSizeWalker) entryEvidenceSlice(evs []entry.Evidence) uint64 {
	if evs == nil {
		return 0
	}
	b := uint64(cap(evs)) * uint64(unsafe.Sizeof(entry.Evidence{}))
	for i := range evs {
		ev := &evs[i]
		b += w.str(ev.Source) + w.str(ev.Ref) + w.str(ev.Day) + w.str(ev.Speaker) +
			w.str(ev.Who) + w.str(ev.Role) + w.str(ev.Quote) + w.str(ev.QuoteRef) +
			w.str(string(ev.SessionClass)) + w.str(string(ev.Authority)) + w.str(ev.ReportedBy) +
			w.str(ev.Workspace) + w.str(ev.Space) + w.str(ev.SourceRev)
	}
	return b
}

func (w *memprofSizeWalker) entrySize(e *entry.Entry) (bodyBytes, evBytes uint64) {
	if e == nil {
		return 0, 0
	}
	bodyBytes = uint64(unsafe.Sizeof(*e)) + 48 // map entry + pointer overhead
	bodyBytes += w.str(e.ID) + w.str(string(e.Facet)) + w.str(string(e.Grain)) + w.str(e.Type) +
		w.str(e.Text) + w.str(e.Situation) + w.str(e.Choice) + w.str(e.Rejected) + w.str(e.Why) +
		w.str(e.Exception) + w.str(e.Object) + w.str(e.Pitfall) + w.str(e.Fix) + w.str(e.Default) +
		w.str(e.Person) + w.str(e.Part) + w.str(e.Subject) + w.str(e.Predicate) + w.str(e.Target) +
		w.str(e.Domain) + w.str(e.Sensitive) + w.str(e.OriginSpace) + w.str(e.Parent) +
		w.str(e.First) + w.str(e.Last) + w.str(string(e.Status)) + w.str(e.StatusAt) +
		w.str(e.Effective) + w.str(e.ValidFrom) + w.str(e.ValidTo) + w.str(string(e.Origin)) +
		w.str(e.OriginVersion) + w.str(string(e.MemoryClass)) + w.str(e.MergedInto) +
		w.str(e.Updated) + w.str(string(e.Clock)) + w.str(e.LedgerRef) + w.str(e.TrustLevel) +
		w.str(string(e.MemoryClassV06)) + w.str(e.IngestedAt)
	bodyBytes += w.str(e.Impact.Moment) + w.str(e.Impact.Action) + w.str(e.Impact.Object)
	bodyBytes += w.strSlice(e.Situations) + w.strSlice(e.CatsRemoved) + w.strSlice(e.Members) +
		w.strSlice(e.Counters) + w.strSlice(e.ActiveDays) + w.strSlice(e.Kinds) +
		w.strSlice(e.Flags) + w.strSlice(e.ObservedSceneTypes) + w.strSlice(e.ObservedUserWeeks)
	if e.Categories != nil {
		bodyBytes += uint64(cap(e.Categories)) * uint64(unsafe.Sizeof(entry.Category{}))
		for _, c := range e.Categories {
			bodyBytes += w.str(c.Name) + w.str(c.By)
		}
	}
	if e.Scopes != nil {
		bodyBytes += uint64(cap(e.Scopes)) * uint64(unsafe.Sizeof(entry.Scope{}))
		for _, sc := range e.Scopes {
			bodyBytes += w.str(sc.Kind) + w.str(sc.Name)
		}
	}
	if e.Verdicts != nil {
		bodyBytes += uint64(cap(e.Verdicts)) * uint64(unsafe.Sizeof(entry.Verdict{}))
		for _, v := range e.Verdicts {
			bodyBytes += w.str(v.Mark) + w.str(v.At) + w.str(v.By) + w.str(v.Note)
		}
	}
	if e.Commitment != nil {
		bodyBytes += uint64(unsafe.Sizeof(*e.Commitment)) +
			w.str(e.Commitment.From) + w.str(e.Commitment.To) + w.str(e.Commitment.What) + w.str(e.Commitment.Due) + w.str(e.Commitment.Done)
	}
	if e.Seed != nil {
		bodyBytes += uint64(unsafe.Sizeof(*e.Seed)) +
			w.str(e.Seed.Source) + w.str(e.Seed.ID) + w.str(e.Seed.Kind) + w.str(e.Seed.Category) +
			w.str(e.Seed.Confirmed) + w.str(e.Seed.Effective) + w.str(e.Seed.Expiring) + w.str(e.Seed.Imported) + w.str(e.Seed.Text)
	}
	if e.User != nil {
		bodyBytes += uint64(unsafe.Sizeof(*e.User)) + w.str(e.User.Text) + w.str(e.User.At)
	}
	if e.Export != nil {
		bodyBytes += uint64(unsafe.Sizeof(*e.Export)) + w.str(e.Export.Text) + w.str(e.Export.Basis) + w.str(e.Export.At) + w.str(e.Export.User)
	}
	if e.Leverage != nil {
		bodyBytes += uint64(unsafe.Sizeof(*e.Leverage)) + w.str(e.Leverage.Principle) + w.str(e.Leverage.Reach) + w.str(e.Leverage.Horizon) + w.str(e.Leverage.Dimension) + w.str(e.Leverage.Hint)
	}
	if ms := e.MemberSummary; ms != nil {
		bodyBytes += uint64(unsafe.Sizeof(*ms)) + w.str(ms.BackfillSpace) +
			w.strSlice(ms.BackfillCats) + w.strSlice(ms.DeadMembers) + w.strSlice(ms.GrandLineageIDs) + w.strSlice(ms.DeadCounters)
		if ms.PortraitQuotes != nil {
			bodyBytes += uint64(cap(ms.PortraitQuotes)) * uint64(unsafe.Sizeof(entry.MemberPortraitQuote{}))
			for i := range ms.PortraitQuotes {
				q := &ms.PortraitQuotes[i]
				bodyBytes += w.str(q.QuoteRef) + w.str(q.Quote) + w.str(q.Ref) + w.str(q.Day) + w.str(q.Source)
			}
		}
		if p := ms.People; p != nil {
			bodyBytes += uint64(unsafe.Sizeof(*p)) + w.strSlice(p.ReportedBy) + w.strSlice(p.FallbackSpeakers) + w.entryEvidenceSlice(p.TailQuotes)
		}
		if ov := ms.Overview; ov != nil {
			bodyBytes += uint64(unsafe.Sizeof(*ov)) + w.strSlice(ov.CorrDays) + w.strSlice(ov.CueDays) + w.strSlice(ov.CorrRefs)
			bodyBytes += uint64(cap(ov.Sources)) * uint64(unsafe.Sizeof(entry.MemberOverviewSource{}))
			for i := range ov.Sources {
				s := &ov.Sources[i]
				bodyBytes += w.str(s.Day) + w.str(s.Ref) + w.str(s.Group) + w.str(s.QuoteHash)
			}
			bodyBytes += uint64(cap(ov.Projects)) * uint64(unsafe.Sizeof(entry.MemberDayTag{}))
			for i := range ov.Projects {
				bodyBytes += w.str(ov.Projects[i].Name) + w.str(ov.Projects[i].MinDay)
			}
			bodyBytes += uint64(cap(ov.People)) * uint64(unsafe.Sizeof(entry.MemberDayTag{}))
			for i := range ov.People {
				bodyBytes += w.str(ov.People[i].Name) + w.str(ov.People[i].MinDay)
			}
		}
		if lg := ms.Ledger; lg != nil {
			bodyBytes += uint64(unsafe.Sizeof(*lg))
			bodyBytes += uint64(cap(lg.Leaves)) * uint64(unsafe.Sizeof(entry.MemberLeafEvent{}))
			for i := range lg.Leaves {
				lv := &lg.Leaves[i]
				bodyBytes += w.str(lv.Day) + w.str(lv.Ref) + w.str(lv.LeafID) + w.str(lv.SceneType) +
					w.str(lv.Domain) + w.str(lv.Workspace) + w.str(lv.QuoteRef) + w.str(lv.QuoteHash)
			}
			bodyBytes += uint64(cap(lg.ClassCands)) * uint64(unsafe.Sizeof(entry.MemberClassCand{}))
			for i := range lg.ClassCands {
				bodyBytes += w.str(lg.ClassCands[i].ID) + w.str(lg.ClassCands[i].Text)
			}
			if h := lg.Hydrate; h != nil {
				bodyBytes += uint64(unsafe.Sizeof(*h)) + w.strSlice(h.Days) + w.strSlice(h.Weeks) + w.strSlice(h.Scenes) +
					w.strSlice(h.Workspaces) + w.strSlice(h.QuoteIDs) + w.strSlice(h.DayPairs)
				bodyBytes += uint64(cap(h.DomainEvents)) * uint64(unsafe.Sizeof(entry.MemberDomainEvent{}))
				for i := range h.DomainEvents {
					bodyBytes += w.str(h.DomainEvents[i].Key) + w.str(h.DomainEvents[i].Domain)
				}
			}
		}
	}
	evBytes = w.entryEvidenceSlice(e.Evidence)
	return bodyBytes, evBytes
}

// memprofEntryBucket breaks down store.State.Entries by (status, grain).
type memprofEntryBucket struct {
	Status        string  `json:"status"`
	Grain         string  `json:"grain"`
	Count         int     `json:"count"`
	EvidenceCount int     `json:"evidence_count"`
	BodyMiB       float64 `json:"body_mib"`
	EvidenceMiB   float64 `json:"evidence_mib"`
	TotalMiB      float64 `json:"total_mib"`
}

// memprofModuleEstimate holds pointer-deduplicated Go struct/payload size estimates for one State module.
type memprofModuleEstimate struct {
	Module string  `json:"module"`
	Count  int     `json:"count"`
	EstMiB float64 `json:"est_mib"`
	Note   string  `json:"note,omitempty"`
}

// memprofDropStep records the EXACT Go heap bytes freed (ΔHeapAlloc & ΔHeapInuse after runtime.GC)
// when one live module or cold-storage tier is dropped sequentially.
type memprofDropStep struct {
	Step               string  `json:"step"`
	CountDropped       int     `json:"count_dropped,omitempty"`
	BeforeHeapAllocMiB float64 `json:"before_heap_alloc_mib"`
	AfterHeapAllocMiB  float64 `json:"after_heap_alloc_mib"`
	FreedHeapAllocMiB  float64 `json:"freed_heap_alloc_mib"`
	BeforeHeapInuseMiB float64 `json:"before_heap_inuse_mib"`
	AfterHeapInuseMiB  float64 `json:"after_heap_inuse_mib"`
	FreedHeapInuseMiB  float64 `json:"freed_heap_inuse_mib"`
}

func estimateStateModules(s *store.State) (entriesBreakdown []memprofEntryBucket, modules []memprofModuleEstimate) {
	if s == nil {
		return nil, nil
	}
	w := newMemprofSizeWalker()

	type bkKey struct{ status, grain string }
	type bkAcc struct {
		count, evCnt       int
		bodyBytes, evBytes uint64
	}
	buckets := map[bkKey]*bkAcc{}
	var totalEntryBody, totalEntryEv uint64
	totalEvCnt := 0
	for id, e := range s.Entries {
		totalEntryBody += w.str(id)
		if e == nil {
			continue
		}
		bb, eb := w.entrySize(e)
		totalEntryBody += bb
		totalEntryEv += eb
		totalEvCnt += len(e.Evidence)
		k := bkKey{string(e.Status), string(e.Grain)}
		acc := buckets[k]
		if acc == nil {
			acc = &bkAcc{}
			buckets[k] = acc
		}
		acc.count++
		acc.evCnt += len(e.Evidence)
		acc.bodyBytes += bb
		acc.evBytes += eb
	}
	for k, acc := range buckets {
		entriesBreakdown = append(entriesBreakdown, memprofEntryBucket{
			Status:        k.status,
			Grain:         k.grain,
			Count:         acc.count,
			EvidenceCount: acc.evCnt,
			BodyMiB:       toMiB(acc.bodyBytes),
			EvidenceMiB:   toMiB(acc.evBytes),
			TotalMiB:      toMiB(acc.bodyBytes + acc.evBytes),
		})
	}
	sort.Slice(entriesBreakdown, func(i, j int) bool {
		return entriesBreakdown[i].TotalMiB > entriesBreakdown[j].TotalMiB
	})

	modules = append(modules,
		memprofModuleEstimate{Module: "entries_body", Count: len(s.Entries), EstMiB: toMiB(totalEntryBody)},
		memprofModuleEstimate{Module: "entries_evidence", Count: totalEvCnt, EstMiB: toMiB(totalEntryEv)},
	)

	// Digests
	var digBytes uint64
	for k, d := range s.Digests {
		digBytes += w.str(k) + 48
		if d == nil {
			continue
		}
		digBytes += uint64(unsafe.Sizeof(*d)) + w.str(d.Chat) + w.str(d.Day) + w.str(d.Key) + w.strSlice(d.Items)
		digBytes += uint64(cap(d.Points)) * uint64(unsafe.Sizeof(store.Point{}))
		for i := range d.Points {
			digBytes += w.str(d.Points[i].Text) + w.storeEvidenceSlice(d.Points[i].Evidence)
		}
	}
	modules = append(modules, memprofModuleEstimate{Module: "digests", Count: len(s.Digests), EstMiB: toMiB(digBytes)})

	// Graph
	var graphBytes uint64
	graphCnt := 0
	if s.Graph != nil {
		graphCnt = len(s.Graph.Nodes) + len(s.Graph.Assertions)
		for k, n := range s.Graph.Nodes {
			graphBytes += w.str(k) + 48
			if n == nil {
				continue
			}
			graphBytes += uint64(unsafe.Sizeof(*n)) + w.str(n.ID) + w.str(n.Type) + w.str(n.Name) +
				w.str(n.MergedInto) + w.str(n.Status) + w.str(n.Created) + w.str(n.LastSeen) + w.strSlice(n.Refs)
			for ak, av := range n.Attrs {
				graphBytes += w.str(ak) + w.str(av) + 48
			}
			graphBytes += uint64(cap(n.Aliases)) * uint64(unsafe.Sizeof(store.Alias{}))
			for _, al := range n.Aliases {
				graphBytes += w.str(al.Name) + w.str(al.From)
				if al.Evidence != nil {
					graphBytes += uint64(unsafe.Sizeof(*al.Evidence)) + w.str(al.Evidence.Chat) + w.str(al.Evidence.Day) +
						w.str(al.Evidence.Speaker) + w.str(al.Evidence.Role) + w.str(al.Evidence.Quote)
				}
			}
		}
		for k, a := range s.Graph.Assertions {
			graphBytes += w.str(k) + 48
			if a == nil {
				continue
			}
			graphBytes += uint64(unsafe.Sizeof(*a)) + w.str(a.ID) + w.str(a.S) + w.str(a.P) + w.str(a.O) +
				w.str(a.ValidFrom) + w.str(a.ValidTo) + w.str(a.Observed) + w.str(a.Status) + w.str(a.Confidence) +
				w.str(a.Source) + w.str(a.Supersedes) + w.str(a.Prompt) + w.str(a.Ruleset) +
				w.storeEvidenceSlice(a.Evidence) + w.strSlice(a.Flags)
			for ak, av := range a.Attrs {
				graphBytes += w.str(ak) + w.str(av) + 48
			}
		}
	}
	modules = append(modules, memprofModuleEstimate{Module: "graph", Count: graphCnt, EstMiB: toMiB(graphBytes)})

	// Contacts + Rhythm
	var contactBytes uint64
	for k, c := range s.Contacts {
		contactBytes += w.str(k) + 48
		if c == nil {
			continue
		}
		contactBytes += uint64(unsafe.Sizeof(*c)) + w.str(c.Person) + w.str(c.Name) + w.str(c.Source) +
			w.str(c.Manual) + w.str(c.First) + w.str(c.Last) + w.str(c.PortraitTier) + w.strSlice(c.Aliases) +
			uint64(len(c.Ties))*48
	}
	modules = append(modules, memprofModuleEstimate{Module: "contacts", Count: len(s.Contacts), EstMiB: toMiB(contactBytes)})

	// Rejections
	var rejBytes uint64
	rejBytes += uint64(cap(s.Rejections)) * uint64(unsafe.Sizeof(store.Rejection{}))
	for i := range s.Rejections {
		r := &s.Rejections[i]
		rejBytes += w.str(r.Key) + w.str(r.Class) + w.str(r.Code) + w.str(r.Claim) + w.str(r.Day)
	}
	modules = append(modules, memprofModuleEstimate{Module: "rejections", Count: len(s.Rejections), EstMiB: toMiB(rejBytes)})

	// Proposals
	var propBytes uint64
	propBytes += uint64(cap(s.Proposals)) * uint64(unsafe.Sizeof((*store.Proposal)(nil)))
	for _, p := range s.Proposals {
		if p == nil {
			continue
		}
		propBytes += uint64(unsafe.Sizeof(*p)) + w.str(p.ID) + w.str(p.Kind) + w.str(p.Risk) +
			w.str(p.Title) + w.str(p.Detail) + w.str(p.Target) + uint64(cap(p.Change)) +
			w.strSlice(p.Items) + w.storeEvidenceSlice(p.Evidence) + w.str(p.Key) +
			w.str(p.Status) + w.str(p.Verdict) + w.str(p.Created) + w.str(p.Shown) + w.str(p.Decided)
	}
	modules = append(modules, memprofModuleEstimate{Module: "proposals", Count: len(s.Proposals), EstMiB: toMiB(propBytes)})

	// Runs
	var runBytes uint64
	runBytes += uint64(cap(s.Runs)) * uint64(unsafe.Sizeof((*store.Run)(nil)))
	for _, r := range s.Runs {
		if r == nil {
			continue
		}
		runBytes += uint64(unsafe.Sizeof(*r)) + w.str(r.ID) + w.str(r.Kind) + w.str(r.Period) +
			w.str(r.Started) + w.str(r.Finished) + w.str(r.Report) + w.strSlice(r.Notes) +
			uint64(len(r.Counts))*48 + uint64(cap(r.Refusals))*uint64(unsafe.Sizeof(store.Refusal{}))
	}
	modules = append(modules, memprofModuleEstimate{Module: "runs", Count: len(s.Runs), EstMiB: toMiB(runBytes)})

	// Digs + Corrections + Readings
	var auxBytes uint64
	auxBytes += uint64(cap(s.Digs))*uint64(unsafe.Sizeof(entry.Dig{})) +
		uint64(cap(s.Corrections))*uint64(unsafe.Sizeof(entry.Correction{})) +
		uint64(cap(s.Readings))*uint64(unsafe.Sizeof(entry.Reading{}))
	for i := range s.Digs {
		auxBytes += w.str(s.Digs[i].Day) + w.str(s.Digs[i].Ref) + w.str(s.Digs[i].Decision) + w.str(s.Digs[i].Reason)
	}
	for i := range s.Corrections {
		auxBytes += w.str(s.Corrections[i].Entry) + w.str(s.Corrections[i].Quote) + w.str(s.Corrections[i].Prior) + w.str(s.Corrections[i].Day)
	}
	modules = append(modules, memprofModuleEstimate{
		Module: "digs_corrections_readings",
		Count:  len(s.Digs) + len(s.Corrections) + len(s.Readings),
		EstMiB: toMiB(auxBytes),
	})

	sort.Slice(modules, func(i, j int) bool { return modules[i].EstMiB > modules[j].EstMiB })
	return entriesBreakdown, modules
}

type memprofProdReport struct {
	GuardrailLimitMiB int                     `json:"guardrail_limit_mib"`
	GuardrailGOGC     int                     `json:"guardrail_gogc"`
	StateFileBytes    int64                   `json:"state_file_bytes"`
	StateFileMiB      float64                 `json:"state_file_mib"`
	Pool16KEntries    int                     `json:"pool_16k_entries"`
	Pool16KWithheld   int                     `json:"pool_16k_withheld"`
	Standing16KLines  int                     `json:"standing_16k_lines"`
	Stages            []memprofStageSample    `json:"stages"`
	EntriesBreakdown  []memprofEntryBucket    `json:"entries_breakdown"`
	ModuleEstimates   []memprofModuleEstimate `json:"module_estimates"`
	DropAblation      []memprofDropStep       `json:"drop_ablation"`
	SchemeBPrimeEst   memprofBPrimeSummary    `json:"scheme_b_prime_summary"`
	CacheClearCheck   *memprofCacheClearCheck `json:"cache_clear_check,omitempty"`
	SteadyTopFuncs    []memprofSite           `json:"steady_top_funcs"`
	SteadyTopPkgs     []memprofSite           `json:"steady_top_pkgs"`
	ProfileFiles      []string                `json:"profile_files,omitempty"`
}

type memprofCacheClearCheck struct {
	BeforePoolState     bool `json:"before_pool_state"`
	BeforeStandingState bool `json:"before_standing_state"`
	BeforeSkeletonGraph bool `json:"before_skeleton_graph"`
	AfterPoolState      bool `json:"after_pool_state"`
	AfterStandingState  bool `json:"after_standing_state"`
	AfterSkeletonGraph  bool `json:"after_skeleton_graph"`
	RetainedAfterClear  int  `json:"retained_after_clear"`
}

type memprofBPrimeSummary struct {
	FullSteadyLiveHeapMiB      float64 `json:"full_steady_live_heap_mib"`
	AfterPool1SlotMiB          float64 `json:"after_pool_drop_mib"`
	SavedByEvidenceExtMiB      float64 `json:"saved_by_evidence_ext_mib"`
	SavedByColdEntriesMiB      float64 `json:"saved_by_cold_entries_mib"`
	SavedByAutoCompact14dMiB   float64 `json:"saved_by_auto_compact_14d_mib"`
	SavedByPoolAndExtrasMiB    float64 `json:"saved_by_pool_and_extras_mib"`
	ProjectedBPrimeLiveHeapMiB float64 `json:"projected_b_prime_live_heap_mib"`
	ProjectedBPrimeGOGC50MiB   float64 `json:"projected_b_prime_gogc50_target_mib"`
	ProjectedBPrimeRSSLowMiB   float64 `json:"projected_b_prime_rss_low_mib"`
	ProjectedBPrimeRSSHighMiB  float64 `json:"projected_b_prime_rss_high_mib"`
	Meets180MiBTarget          bool    `json:"meets_180_mib_target"`
}

type memprofOfflineReport struct {
	GuardrailLimitMiB int                  `json:"guardrail_limit_mib"`
	GuardrailGOGC     int                  `json:"guardrail_gogc"`
	Budgets           []string             `json:"budgets"`
	Arms              []string             `json:"arms"`
	IncidentCount     int                  `json:"incident_count"`
	DayCount          int                  `json:"day_count"`
	Stages            []memprofStageSample `json:"stages"`
	PeakStage         memprofStageSample   `json:"peak_stage"`
	PeakHeapAllocMiB  float64              `json:"peak_heap_alloc_mib"`
	PeakHeapInuseMiB  float64              `json:"peak_heap_inuse_mib"`
	PeakSysMiB        float64              `json:"peak_sys_mib"`
	PeakVmRSSMiB      float64              `json:"peak_vm_rss_mib"`
	PeakVmHWMMiB      float64              `json:"peak_vm_hwm_mib"`
	PeakTopFuncs      []memprofSite        `json:"peak_top_funcs"`
	PeakTopPkgs       []memprofSite        `json:"peak_top_pkgs"`
	ProfileFiles      []string             `json:"profile_files,omitempty"`
}

type memprofDailyParity struct {
	MatchPending          bool   `json:"match_pending"`
	MatchCandidateMatches bool   `json:"match_candidate_matches"`
	MatchHitSetSHA256     bool   `json:"match_hit_set_sha256"`
	MatchColdKeep         bool   `json:"match_cold_keep"`
	MatchSelectCold       bool   `json:"match_select_cold"`
	StreamPending         int    `json:"stream_pending"`
	RefPending            int    `json:"ref_pending"`
	StreamMatches         int    `json:"stream_matches"`
	RefMatches            int    `json:"ref_matches"`
	StreamHitSetSHA256    string `json:"stream_hit_set_sha256"`
	RefHitSetSHA256       string `json:"ref_hit_set_sha256"`
	StreamColdKeepCount   int    `json:"stream_cold_keep_count"`
	RefColdKeepCount      int    `json:"ref_cold_keep_count"`
	StreamColdKeepSHA256  string `json:"stream_cold_keep_sha256"`
	RefColdKeepSHA256     string `json:"ref_cold_keep_sha256"`
	StreamSelectColdCount int    `json:"stream_select_cold_count"`
	RefSelectColdCount    int    `json:"ref_select_cold_count"`
	StreamSelectSHA256    string `json:"stream_select_sha256"`
	RefSelectSHA256       string `json:"ref_select_sha256"`
	AllEqual              bool   `json:"all_equal"`
}

type memprofDailyReport struct {
	GuardrailLimitMiB      int                  `json:"guardrail_limit_mib"`
	GuardrailGOGC          int                  `json:"guardrail_gogc"`
	StreamingColdPass      bool                 `json:"streaming_cold_pass"`
	HotEntries             int                  `json:"hot_entries"`
	FullEntriesAfterCold   int                  `json:"full_entries_after_cold"`
	ColdEntriesLoaded      int                  `json:"cold_entries_loaded"`
	ColdEntriesOnDisk      int                  `json:"cold_entries_on_disk"`
	ColdBatchesRead        int                  `json:"cold_batches_read"`
	ColdEntriesScanned     int                  `json:"cold_entries_scanned"`
	MaxBatchEntries        int                  `json:"max_batch_entries"`
	DoneLoaded             int                  `json:"done_loaded"`
	ItemsLoaded            int                  `json:"items_loaded"`
	PendingActions         int                  `json:"pending_actions"`
	CandidateMatches       int                  `json:"candidate_matches"`
	HitSetSHA256           string               `json:"hit_set_sha256,omitempty"`
	ColdKeepCount          int                  `json:"cold_keep_count"`
	DrySelectCold          int                  `json:"dry_select_cold"`
	Parity                 *memprofDailyParity  `json:"parity,omitempty"`
	Stages                 []memprofStageSample `json:"stages"`
	PeakStage              memprofStageSample   `json:"peak_stage"`
	PeakHeapAllocMiB       float64              `json:"peak_heap_alloc_mib"`
	PeakHeapInuseMiB       float64              `json:"peak_heap_inuse_mib"`
	PeakLinuxEquivRSSMiB   float64              `json:"peak_linux_equiv_rss_mib"`
	PeakSysMiB             float64              `json:"peak_sys_mib"`
	PeakVmRSSMiB           float64              `json:"peak_vm_rss_mib"`
	PeakVmHWMMiB           float64              `json:"peak_vm_hwm_mib"`
	TriggersUnfreeze240MiB bool                 `json:"triggers_unfreeze_240mib"`
	PeakTopFuncs           []memprofSite        `json:"peak_top_funcs"`
	PeakTopPkgs            []memprofSite        `json:"peak_top_pkgs"`
	ProfileFiles           []string             `json:"profile_files,omitempty"`
}

type memprofFullReport struct {
	Mode        string                `json:"mode"`
	GOOS        string                `json:"goos"`
	GOARCH      string                `json:"goarch"`
	GoVersion   string                `json:"go_version"`
	PromoteMode string                `json:"promote_mode"`
	Prod        *memprofProdReport    `json:"prod,omitempty"`
	Daily       *memprofDailyReport   `json:"daily,omitempty"`
	Offline     *memprofOfflineReport `json:"offline,omitempty"`
	Claims      *memprofClaimsReport  `json:"claims,omitempty"`
}

func runMemprofProd(stateDir, promoteMode, outDir string, applyServeGuard, writePprof bool) (*memprofProdReport, error) {
	t0 := time.Now()
	stateFile := filepath.Join(stateDir, "state.json")
	fi, err := os.Stat(stateFile)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", stateFile, err)
	}
	rep := &memprofProdReport{
		StateFileBytes: fi.Size(),
		StateFileMiB:   toMiBi(fi.Size()),
	}

	if applyServeGuard {
		memguard.Apply(memguard.Config{LimitMiB: memguard.DefaultLimitMiB, GOGC: memguard.DefaultGOGC})
		memguard.PrepareStartupLimit(max(fi.Size(), store.StartupStateBytes(stateDir)))
		rep.GuardrailLimitMiB = memguard.DefaultLimitMiB
		rep.GuardrailGOGC = memguard.DefaultGOGC
	} else {
		st := memguard.Current()
		rep.GuardrailLimitMiB = st.LimitMiB
		rep.GuardrailGOGC = st.GOGC
	}

	memsrc.ClearPagePoolCache()
	rep.Stages = append(rep.Stages, sampleMemprofStage("00_baseline_empty", t0, true, "before store.Open"))

	// Stage 1: store.Open (exact production startup streaming decode + InternStrings).
	st, err := store.Open(stateDir)
	if err != nil {
		return nil, fmt.Errorf("store.Open: %w", err)
	}
	if applyServeGuard {
		memguard.ConvergeAfterStartup()
	}
	rep.Stages = append(rep.Stages, sampleMemprofStage("01_store_open_post_decode", t0, false, fmt.Sprintf("entries=%d digests=%d", len(st.S.Entries), len(st.S.Digests))))
	rep.Stages = append(rep.Stages, sampleMemprofStage("01b_store_open_post_gc", t0, true, "live heap after store.Open"))
	if writePprof && outDir != "" {
		p := filepath.Join(outDir, "prod-01-store-open.heap.pprof")
		if writeHeapProfileFile(p) == nil {
			rep.ProfileFiles = append(rep.ProfileFiles, filepath.Base(p))
		}
	}

	// Stage 2: load production sidecars (ledger, overview, portrait, profile).
	var led *ledger.State
	if lh, err := ledger.Open(stateDir); err == nil && lh != nil {
		led = lh.Snapshot()
	}
	var ov *overview.State
	if oh, err := overview.Open(stateDir); err == nil && oh != nil {
		ov = oh.Snapshot()
	}
	pt, _ := portrait.LoadExisting(stateDir)
	prof, _ := profile.Load(stateDir)
	rep.Stages = append(rep.Stages, sampleMemprofStage("02_sidecars_loaded", t0, true, "ledger+overview+portrait+profile"))

	// Stage 3: ReadProjection (kept live alongside st.S, exact production Publish() steady state).
	proj := st.ReadProjection(time.Now())
	rep.Stages = append(rep.Stages, sampleMemprofStage("03_read_projection", t0, true, "st.S + CoW ReadProjection live"))
	if writePprof && outDir != "" {
		p := filepath.Join(outDir, "prod-02-projection.heap.pprof")
		if writeHeapProfileFile(p) == nil {
			rep.ProfileFiles = append(rep.ProfileFiles, filepath.Base(p))
		}
	}

	// Stage 4: build extras + CompileResident (16K).
	var extras []memsrc.Extra
	if ov != nil {
		extras = overview.ExitsWithState(overview.ExitStateFor(proj, false), ov)
	}
	asOfDay := latestActiveDay(proj)
	var carrier memsrc.Extra
	if led != nil {
		carrier.LedgerItems = led.ExportResidentWithPolicy(proj, asOfDay, ledgerPolicyFor(promoteMode))
	}
	if pt != nil {
		pv := pt.ExportView()
		if pv.BioOverview != "" || len(pv.Claims) > 0 {
			carrier.Portrait = &pv
		}
	}
	if len(proj.Contacts) > 0 {
		carrier.PersonPortraits = exportPersonPortraitsFromStateWithClaims(proj, asOfDay, 0, "zh-Hans", true, sharedClaimsInput{}, nil)
	}
	if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil || len(carrier.PersonPortraits) > 0 {
		extras = append(extras, carrier)
	}
	standingCands, standingTraces := memsrc.CompileResidentWithOptions(proj, extras, evalBudgetMax, memsrc.CompileOptions{AsOfDay: asOfDay})
	rep.Standing16KLines = len(standingCands)
	rep.Stages = append(rep.Stages, sampleMemprofStage("04_compile_standing_16k", t0, true, fmt.Sprintf("standing_lines=%d traces=%d", len(standingCands), len(standingTraces))))

	// Stage 5: HubPageWith 16K (populates pagePoolCache slot 1).
	_, cnt16k, err := memsrc.HubPageWith(proj, prof, extras, memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         hubRecallPageLimit,
		ResidentBytes: evalBudgetMax,
		AsOfDay:       asOfDay,
	})
	if err != nil {
		return nil, fmt.Errorf("HubPageWith 16K: %w", err)
	}
	rep.Pool16KEntries = cnt16k.Entries
	rep.Pool16KWithheld = cnt16k.Withheld
	rep.Stages = append(rep.Stages, sampleMemprofStage("05_hub_page_pool_16k", t0, false, fmt.Sprintf("pool=%d withheld=%d", cnt16k.Entries, cnt16k.Withheld)))
	rep.Stages = append(rep.Stages, sampleMemprofStage("05b_hub_page_pool_16k_gc", t0, true, "1-slot pagePoolCache live"))
	if writePprof && outDir != "" {
		p := filepath.Join(outDir, "prod-03-pool16k.heap.pprof")
		if writeHeapProfileFile(p) == nil {
			rep.ProfileFiles = append(rep.ProfileFiles, filepath.Base(p))
		}
	}

	// Stage 6: HubPageWith 4K (shares compact poolBase with 16K and adds room view slot 2).
	_, cnt4k, err := memsrc.HubPageWith(proj, prof, extras, memsrc.Params{
		Contribution:  memorySourceID,
		Limit:         hubRecallPageLimit,
		ResidentBytes: evalBudget4K,
		AsOfDay:       asOfDay,
	})
	if err != nil {
		return nil, fmt.Errorf("HubPageWith 4K: %w", err)
	}
	rep.Stages = append(rep.Stages, sampleMemprofStage("06_hub_page_pool_4k_2slots", t0, false, fmt.Sprintf("pool4k=%d", cnt4k.Entries)))
	steadySample := sampleMemprofStage("07_prod_steady_post_gc", t0, true, "full prod steady state (st + proj + sidecars + 2-slot poolCache)")
	rep.Stages = append(rep.Stages, steadySample)

	// Capture live allocation-site profile at full production steady state before any ablation drops.
	rep.SteadyTopFuncs, rep.SteadyTopPkgs, _ = captureMemProfileTop(20)
	if writePprof && outDir != "" {
		p := filepath.Join(outDir, "prod-04-steady.heap.pprof")
		if writeHeapProfileFile(p) == nil {
			rep.ProfileFiles = append(rep.ProfileFiles, filepath.Base(p))
		}
	}

	// Pointer-deduplicated deep-size walker on pristine st.S.
	rep.EntriesBreakdown, rep.ModuleEstimates = estimateStateModules(st.S)

	// Sequential GC-measured drop ablation: measures EXACT Go heap MiB freed per component and cold-storage cut.
	latestDay := latestActiveDay(st.S)
	cutoff14d := dayShift(latestDay, -14)
	cutoff30d := dayShift(latestDay, -30)

	var prevAlloc, prevInuse uint64 = steadySample.HeapAllocBytes, steadySample.HeapInuseBytes
	recordDrop := func(step string, count int) memprofDropStep {
		runtime.GC()
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		freedAlloc := float64(int64(prevAlloc)-int64(ms.HeapAlloc)) / bytesPerMiB
		freedInuse := float64(int64(prevInuse)-int64(ms.HeapInuse)) / bytesPerMiB
		ds := memprofDropStep{
			Step:               step,
			CountDropped:       count,
			BeforeHeapAllocMiB: toMiB(prevAlloc),
			AfterHeapAllocMiB:  toMiB(ms.HeapAlloc),
			FreedHeapAllocMiB:  freedAlloc,
			BeforeHeapInuseMiB: toMiB(prevInuse),
			AfterHeapInuseMiB:  toMiB(ms.HeapInuse),
			FreedHeapInuseMiB:  freedInuse,
		}
		prevAlloc, prevInuse = ms.HeapAlloc, ms.HeapInuse
		rep.DropAblation = append(rep.DropAblation, ds)
		return ds
	}

	// Keep references explicitly alive until each respective drop step.
	runtime.KeepAlive(st)
	runtime.KeepAlive(proj)
	runtime.KeepAlive(extras)
	runtime.KeepAlive(standingCands)
	runtime.KeepAlive(standingTraces)
	runtime.KeepAlive(led)
	runtime.KeepAlive(ov)
	runtime.KeepAlive(pt)
	runtime.KeepAlive(prof)

	// Populate recall.skelCache on proj.Graph too so ClearPagePoolCache verifies all three snapshot caches.
	if proj.Graph != nil && len(proj.Graph.Nodes) > 0 {
		_ = recall.SkeletonNeighbors(proj, []string{"_"}, 1)
	}
	beforePool, beforeStanding, beforeSkel := memsrc.CacheRetained()

	memsrc.ClearPagePoolCache()
	afterPool, afterStanding, afterSkel := memsrc.CacheRetained()
	retainedAfter := 0
	if afterPool {
		retainedAfter++
	}
	if afterStanding {
		retainedAfter++
	}
	if afterSkel {
		retainedAfter++
	}
	rep.CacheClearCheck = &memprofCacheClearCheck{
		BeforePoolState:     beforePool,
		BeforeStandingState: beforeStanding,
		BeforeSkeletonGraph: beforeSkel,
		AfterPoolState:      afterPool,
		AfterStandingState:  afterStanding,
		AfterSkeletonGraph:  afterSkel,
		RetainedAfterClear:  retainedAfter,
	}
	dPool := recordDrop("drop_pagePoolCache_2slots", 2)

	extras = nil
	standingCands = nil
	standingTraces = nil
	dExtras := recordDrop("drop_extras_and_standing", rep.Standing16KLines)

	proj = nil
	// All package-level snapshot caches (pagePoolCache, standingCache, recall.skelCache) were synchronously cleared
	// by memsrc.ClearPagePoolCache() above without any dummy queries.
	_ = recordDrop("drop_read_projection_and_pkg_caches", 1)

	led = nil
	ov = nil
	pt = nil
	prof = nil
	_ = recordDrop("drop_sidecars_ledger_ov_pt_prof", 4)

	// Auto-compact digests older than 14 days.
	digOld := 0
	if cutoff14d != "" {
		for k, d := range st.S.Digests {
			if d == nil || (d.Day != "" && d.Day < cutoff14d) {
				delete(st.S.Digests, k)
				digOld++
			}
		}
	}
	dDigOld := recordDrop("drop_digests_older_than_14d", digOld)

	digRem := len(st.S.Digests)
	st.S.Digests = nil
	_ = recordDrop("drop_digests_remaining", digRem)

	rejCnt := len(st.S.Rejections)
	st.S.Rejections = nil
	_ = recordDrop("drop_rejections", rejCnt)

	propCnt := len(st.S.Proposals)
	st.S.Proposals = nil
	_ = recordDrop("drop_proposals", propCnt)

	runCnt := len(st.S.Runs)
	st.S.Runs = nil
	_ = recordDrop("drop_runs", runCnt)

	auxCnt := len(st.S.Digs) + len(st.S.Corrections) + len(st.S.Readings) + len(st.S.SpeakerChecks) + len(st.S.Applied)
	st.S.Digs = nil
	st.S.Corrections = nil
	st.S.Readings = nil
	st.S.SpeakerChecks = nil
	st.S.Applied = nil
	_ = recordDrop("drop_digs_corrections_readings_aux", auxCnt)

	graphCnt := 0
	if st.S.Graph != nil {
		graphCnt = len(st.S.Graph.Nodes) + len(st.S.Graph.Assertions)
	}
	st.S.Graph = nil
	_ = recordDrop("drop_graph", graphCnt)

	contactCnt := len(st.S.Contacts)
	st.S.Contacts = nil
	st.S.Rhythm = nil
	st.S.PersonMerges = nil
	_ = recordDrop("drop_contacts_rhythm", contactCnt)

	// Cold-storage cut 1: externalize all Entry.Evidence slices into evidence-v1.seg.
	evTotal := 0
	for _, e := range st.S.Entries {
		if e != nil && len(e.Evidence) > 0 {
			evTotal += len(e.Evidence)
			e.Evidence = nil
		}
	}
	dEv := recordDrop("drop_entries_evidence_externalize", evTotal)

	// Cold-storage cut 2: cold-tier retired, dormant, and candidate > 30d into entries-cold-v1.seg.
	retCnt := 0
	for id, e := range st.S.Entries {
		if e != nil && e.Status == entry.Retired {
			delete(st.S.Entries, id)
			retCnt++
		}
	}
	dRet := recordDrop("drop_entries_retired", retCnt)

	dormCnt := 0
	for id, e := range st.S.Entries {
		if e != nil && e.Status == entry.Dormant {
			delete(st.S.Entries, id)
			dormCnt++
		}
	}
	dDorm := recordDrop("drop_entries_dormant", dormCnt)

	candOldCnt := 0
	for id, e := range st.S.Entries {
		if e != nil && e.Status == entry.Candidate && !e.Pinned && e.LedgerRef == "" && cutoff30d != "" && e.Last != "" && e.Last < cutoff30d {
			delete(st.S.Entries, id)
			candOldCnt++
		}
	}
	dCandOld := recordDrop("drop_entries_candidate_older_30d", candOldCnt)

	candHotCnt := 0
	for id, e := range st.S.Entries {
		if e != nil && e.Status == entry.Candidate {
			delete(st.S.Entries, id)
			candHotCnt++
		}
	}
	_ = recordDrop("drop_entries_candidate_recent_30d", candHotCnt)

	stableCnt := len(st.S.Entries)
	st.S.Entries = nil
	_ = recordDrop("drop_entries_stable_shifting_and_map", stableCnt)

	st.S = nil
	st = nil
	_ = recordDrop("drop_remaining_state_metadata", 1)

	// Summarize cold-storage projection based purely on measured GC-drop deltas.
	savedEv := max(0.0, dEv.FreedHeapAllocMiB)
	savedCold := max(0.0, dRet.FreedHeapAllocMiB) + max(0.0, dDorm.FreedHeapAllocMiB) + max(0.0, dCandOld.FreedHeapAllocMiB)
	savedCompact := max(0.0, dDigOld.FreedHeapAllocMiB)
	// Pool optimization (1-slot + admission-tier only) saves roughly half of 2-slot poolCache.
	savedPoolHalf := max(0.0, dPool.FreedHeapAllocMiB) * 0.5
	projLive := steadySample.HeapAllocMiB - savedEv - savedCold - savedCompact - savedPoolHalf
	if projLive < 0 {
		projLive = 0
	}
	// Under GOGC=50, GC target heap is 1.5x live heap; add ~25-35 MiB non-heap runtime + stacks + binary RSS overhead.
	projTarget := projLive * 1.5
	projRSSLow := projLive*1.25 + 25.0
	projRSSHigh := projTarget + 35.0
	rep.SchemeBPrimeEst = memprofBPrimeSummary{
		FullSteadyLiveHeapMiB:      steadySample.HeapAllocMiB,
		AfterPool1SlotMiB:          dPool.AfterHeapAllocMiB,
		SavedByEvidenceExtMiB:      savedEv,
		SavedByColdEntriesMiB:      savedCold,
		SavedByAutoCompact14dMiB:   savedCompact,
		SavedByPoolAndExtrasMiB:    max(0.0, dPool.FreedHeapAllocMiB) + max(0.0, dExtras.FreedHeapAllocMiB),
		ProjectedBPrimeLiveHeapMiB: projLive,
		ProjectedBPrimeGOGC50MiB:   projTarget,
		ProjectedBPrimeRSSLowMiB:   projRSSLow,
		ProjectedBPrimeRSSHighMiB:  projRSSHigh,
		Meets180MiBTarget:          projRSSHigh < 180.0,
	}

	debug.FreeOSMemory()
	return rep, nil
}

func hashStringSet(m map[string]bool) string {
	ks := make([]string, 0, len(m))
	for k, ok := range m {
		if ok {
			ks = append(ks, k)
		}
	}
	sort.Strings(ks)
	return hashStringSlice(ks)
}

func hashStringSlice(xs []string) string {
	h := sha256.New()
	for _, x := range xs {
		_, _ = h.Write([]byte(x))
		_, _ = h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// runMemprofDaily measures heap and OS peak memory across a strictly read-only, zero-model Daily consolidation
// lifecycle matching production RunDaily: AcquireDone -> AcquireItems during Digest, immediate release
// of digest-only sidecars before Consolidation, bounded-batch Streaming Cold Pass (no AcquireCold), streaming
// coldKeepIDs + SelectColdStreaming, and post-pass reclaim, while hot ReadProjection and 4K/16K page pool remain
// live throughout (exact serve steady state).
func runMemprofDaily(stateDir, promoteMode, outDir string, applyServeGuard, writePprof, verifyParity bool) (*memprofDailyReport, error) {
	t0 := time.Now()
	stateFile := filepath.Join(stateDir, "state.json")
	fi, err := os.Stat(stateFile)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", stateFile, err)
	}
	rep := &memprofDailyReport{}
	if applyServeGuard {
		memguard.Apply(memguard.Config{LimitMiB: memguard.DefaultLimitMiB, GOGC: memguard.DefaultGOGC})
		memguard.PrepareStartupLimit(max(fi.Size(), store.StartupStateBytes(stateDir)))
		rep.GuardrailLimitMiB = memguard.DefaultLimitMiB
		rep.GuardrailGOGC = memguard.DefaultGOGC
	} else {
		mg := memguard.Current()
		rep.GuardrailLimitMiB = mg.LimitMiB
		rep.GuardrailGOGC = mg.GOGC
	}

	var peakSample memprofStageSample
	capturePeakSite := func(s memprofStageSample) {
		if s.HeapInuseBytes >= peakSample.HeapInuseBytes {
			peakSample = s
			rep.PeakStage = s
			rep.PeakTopFuncs, rep.PeakTopPkgs, _ = captureMemProfileTop(20)
			if writePprof && outDir != "" {
				p := filepath.Join(outDir, "daily-peak.heap.pprof")
				if writeHeapProfileFile(p) == nil && !containsStr(rep.ProfileFiles, filepath.Base(p)) {
					rep.ProfileFiles = append(rep.ProfileFiles, filepath.Base(p))
				}
			}
		}
	}
	record := func(stage string, forceGC bool, note string) memprofStageSample {
		s := sampleMemprofStage(stage, t0, forceGC, note)
		rep.Stages = append(rep.Stages, s)
		if s.HeapAllocMiB > rep.PeakHeapAllocMiB {
			rep.PeakHeapAllocMiB = s.HeapAllocMiB
		}
		if s.HeapInuseMiB > rep.PeakHeapInuseMiB {
			rep.PeakHeapInuseMiB = s.HeapInuseMiB
		}
		if s.LinuxEquivRSSMiB > rep.PeakLinuxEquivRSSMiB {
			rep.PeakLinuxEquivRSSMiB = s.LinuxEquivRSSMiB
		}
		if s.SysMiB > rep.PeakSysMiB {
			rep.PeakSysMiB = s.SysMiB
		}
		if s.VmRSSMiB > rep.PeakVmRSSMiB {
			rep.PeakVmRSSMiB = s.VmRSSMiB
		}
		if s.VmHWMMiB > rep.PeakVmHWMMiB {
			rep.PeakVmHWMMiB = s.VmHWMMiB
		}
		if s.HeapInuseBytes >= peakSample.HeapInuseBytes {
			peakSample = s
			rep.PeakStage = s
		}
		return s
	}

	memsrc.ClearPagePoolCache()
	record("00_daily_baseline_empty", true, "before store.Open")

	// Stage 1: bring process into exact production serve steady state before Daily starts.
	st, err := store.Open(stateDir)
	if err != nil {
		return nil, fmt.Errorf("store.Open: %w", err)
	}
	// Guarantee strictly read-only execution: NoEvents disables sidecar/retier disk writes on release.
	st.NoEvents = true
	if applyServeGuard {
		memguard.ConvergeAfterStartup()
	}
	rep.HotEntries = len(st.S.Entries)
	if man := st.ColdManifest(); man != nil {
		rep.ColdEntriesOnDisk = man.Counts.Entries
	}
	rep.FullEntriesAfterCold = rep.HotEntries
	rep.ColdEntriesLoaded = 0

	var led *ledger.State
	if lh, err := ledger.Open(stateDir); err == nil && lh != nil {
		led = lh.Snapshot()
	}
	var ov *overview.State
	if oh, err := overview.Open(stateDir); err == nil && oh != nil {
		ov = oh.Snapshot()
	}
	pt, _ := portrait.LoadExisting(stateDir)
	prof, _ := profile.Load(stateDir)

	st.Lock()
	proj := st.ReadProjection(time.Now())
	st.Unlock()
	asOfDay := latestActiveDay(proj)

	var extras []memsrc.Extra
	if ov != nil {
		extras = overview.ExitsWithState(overview.ExitStateFor(proj, false), ov)
	}
	var carrier memsrc.Extra
	if led != nil {
		carrier.LedgerItems = led.ExportResidentWithPolicy(proj, asOfDay, ledgerPolicyFor(promoteMode))
	}
	if pt != nil {
		pv := pt.ExportView()
		if pv.BioOverview != "" || len(pv.Claims) > 0 {
			carrier.Portrait = &pv
		}
	}
	if len(proj.Contacts) > 0 {
		carrier.PersonPortraits = exportPersonPortraitsFromStateWithClaims(proj, asOfDay, 0, "zh-Hans", true, sharedClaimsInput{}, nil)
	}
	if len(carrier.LedgerItems) > 0 || carrier.Portrait != nil || len(carrier.PersonPortraits) > 0 {
		extras = append(extras, carrier)
	}
	for _, budget := range []int{evalBudgetMax, evalBudget4K} {
		if _, _, err := memsrc.HubPageWith(proj, prof, extras, memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         hubRecallPageLimit,
			ResidentBytes: budget,
			AsOfDay:       asOfDay,
		}); err != nil {
			return nil, fmt.Errorf("HubPageWith %d: %w", budget, err)
		}
	}
	record("01_prod_steady_pre_daily", true, fmt.Sprintf("hot=%d cold_disk=%d proj+4K/16K pool live", rep.HotEntries, rep.ColdEntriesOnDisk))

	// Stage 2-3: RunDaily Stage 2 digest sidecar sequence (AcquireDone -> AcquireItems) while proj stays live,
	// then release both digest-only sidecars right before Stage 3 consolidation (matching RunDaily).
	st.Lock()
	relDone, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		return nil, fmt.Errorf("AcquireDone: %w", err)
	}
	rep.DoneLoaded, _ = st.DoneCount()
	sDone := record("02_daily_acquire_done", false, fmt.Sprintf("done=%d", rep.DoneLoaded))
	capturePeakSite(sDone)

	relItems, err := st.AcquireItems()
	if err != nil {
		relDone()
		st.Unlock()
		return nil, fmt.Errorf("AcquireItems: %w", err)
	}
	rep.ItemsLoaded = len(st.S.Items)
	sItems := record("03_daily_acquire_items", false, fmt.Sprintf("items=%d", rep.ItemsLoaded))
	capturePeakSite(sItems)

	// Stage 3b: release digest-only sidecars before streaming consolidation (exact RunDaily Stage 2->3 boundary).
	relItems()
	relDone()
	if st.HasColdTier() && !st.ColdLoaded() {
		runtime.GC()
	}
	record("03b_daily_release_digest_sidecars", false, "Items+Done released before streaming consolidation")

	// Stage 4: streaming read-only Daily consolidation pass (0 AcquireCold, 0 mutations, 0 model calls).
	passStats := curate.SimulateDailyReadOnlyPassDetailed(st.S, asOfDay)
	rep.StreamingColdPass = passStats.Streaming
	rep.PendingActions = passStats.PendingActions
	rep.CandidateMatches = passStats.CandidateMatches
	rep.HitSetSHA256 = passStats.HitSetSHA256
	rep.ColdBatchesRead = passStats.ColdBatchesRead
	rep.ColdEntriesScanned = passStats.ColdEntriesScanned
	rep.MaxBatchEntries = passStats.MaxBatchEntries
	sCons := record("04_daily_streaming_consolidate_no_gc", false,
		fmt.Sprintf("streaming=%v pending=%d matches=%d batches=%d max_batch=%d",
			passStats.Streaming, passStats.PendingActions, passStats.CandidateMatches, passStats.ColdBatchesRead, passStats.MaxBatchEntries))
	capturePeakSite(sCons)
	record("04b_daily_streaming_consolidate_post_gc", true, "post streaming daily read-only consolidate")

	// Stage 5: streaming coldKeepIDs + SelectColdStreaming (0 AcquireCold, 0 mutations).
	keep := coldKeepIDs(st.S, led, ov, pt, coldKeepLangs("zh-Hans"))
	rep.ColdKeepCount = len(keep)
	sel, err := store.SelectColdStreaming(st.S, asOfDay, keep)
	if err != nil {
		st.Unlock()
		return nil, fmt.Errorf("SelectColdStreaming: %w", err)
	}
	rep.DrySelectCold = len(sel.Cold)
	sSel := record("05_daily_streaming_select_no_gc", false,
		fmt.Sprintf("keep=%d select_cold=%d hot_entries=%d", rep.ColdKeepCount, rep.DrySelectCold, len(st.S.Entries)))
	capturePeakSite(sSel)
	record("05b_daily_streaming_select_post_gc", true, "post streaming coldKeepIDs + SelectColdStreaming")

	streamKeepHash := hashStringSet(keep)
	streamSelHash := hashStringSlice(sel.Cold)

	// Keep prod steady structures alive across the entire Daily pass, matching real serve.
	runtime.KeepAlive(proj)
	runtime.KeepAlive(extras)
	runtime.KeepAlive(led)
	runtime.KeepAlive(ov)
	runtime.KeepAlive(pt)
	runtime.KeepAlive(prof)

	st.Unlock()
	keep = nil
	sel = store.ColdSelection{}
	proj = nil
	extras = nil
	memsrc.ClearPagePoolCache()
	st = nil
	memguard.Reclaim("daily")

	// Re-open hot-only steady state to verify post-Daily return to steady heap.
	stPost, err := store.Open(stateDir)
	if err == nil {
		stPost.NoEvents = true
		projPost := stPost.ReadProjection(time.Now())
		record("06_daily_post_reclaim_hot_steady", true, fmt.Sprintf("hot=%d after daily release + reclaim", len(projPost.Entries)))
		runtime.KeepAlive(projPost)
		runtime.KeepAlive(stPost)
	} else {
		record("06_daily_post_reclaim", true, "after daily release + reclaim")
	}

	rep.TriggersUnfreeze240MiB = rep.PeakVmHWMMiB >= 240.0 || rep.PeakLinuxEquivRSSMiB >= 240.0

	// Optional parity check (only when explicitly requested; runs after memory sampling so it never affects peaks).
	if verifyParity {
		stRef, rerr := store.Open(stateDir)
		if rerr != nil {
			return nil, fmt.Errorf("parity store.Open: %w", rerr)
		}
		stRef.NoEvents = true
		stRef.Lock()
		relRef, aerr := stRef.AcquireCold()
		if aerr != nil {
			stRef.Unlock()
			return nil, fmt.Errorf("parity AcquireCold: %w", aerr)
		}
		refStats := curate.SimulateDailyReadOnlyPassDetailed(stRef.S, asOfDay)
		refKeep := coldKeepIDs(stRef.S, led, ov, pt, coldKeepLangs("zh-Hans"))
		refSel := store.SelectCold(stRef.S, asOfDay, refKeep)
		relRef()
		stRef.Unlock()
		refKeepHash := hashStringSet(refKeep)
		refSelHash := hashStringSlice(refSel.Cold)
		p := &memprofDailyParity{
			MatchPending:          passStats.PendingActions == refStats.PendingActions,
			MatchCandidateMatches: passStats.CandidateMatches == refStats.CandidateMatches,
			MatchHitSetSHA256:     passStats.HitSetSHA256 == refStats.HitSetSHA256,
			MatchColdKeep:         len(refKeep) == rep.ColdKeepCount && streamKeepHash == refKeepHash,
			MatchSelectCold:       len(refSel.Cold) == rep.DrySelectCold && streamSelHash == refSelHash,
			StreamPending:         passStats.PendingActions,
			RefPending:            refStats.PendingActions,
			StreamMatches:         passStats.CandidateMatches,
			RefMatches:            refStats.CandidateMatches,
			StreamHitSetSHA256:    passStats.HitSetSHA256,
			RefHitSetSHA256:       refStats.HitSetSHA256,
			StreamColdKeepCount:   rep.ColdKeepCount,
			RefColdKeepCount:      len(refKeep),
			StreamColdKeepSHA256:  streamKeepHash,
			RefColdKeepSHA256:     refKeepHash,
			StreamSelectColdCount: rep.DrySelectCold,
			RefSelectColdCount:    len(refSel.Cold),
			StreamSelectSHA256:    streamSelHash,
			RefSelectSHA256:       refSelHash,
		}
		p.AllEqual = p.MatchPending && p.MatchCandidateMatches && p.MatchHitSetSHA256 && p.MatchColdKeep && p.MatchSelectCold
		rep.Parity = p
	}

	debug.FreeOSMemory()
	return rep, nil
}

func runMemprofOffline(stateDir, casesPath, budgetsSpec, armsSpec, promoteMode, standingAlloc, outDir string, includeOverview, writePprof bool) (*memprofOfflineReport, error) {
	t0 := time.Now()
	memguard.Apply(memguard.OfflineConfig(nil))
	mg := memguard.Current()
	memsrc.ClearPagePoolCache()

	var budgets []string
	for _, bs := range strings.Split(budgetsSpec, ",") {
		b := 0
		fmt.Sscan(strings.TrimSpace(bs), &b)
		if b > 0 {
			budgets = append(budgets, fmt.Sprint(b))
		}
	}
	if len(budgets) == 0 {
		budgets = []string{"4096", "16384"}
	}
	var arms []string
	for _, a := range strings.Split(armsSpec, ",") {
		if a = strings.TrimSpace(a); a != "" {
			arms = append(arms, a)
		}
	}
	if len(arms) == 0 {
		arms = []string{"resident", armDecisionsQuerySim}
	}

	set, err := readCollabSetFile(casesPath)
	if err != nil {
		return nil, fmt.Errorf("read -cases: %w", err)
	}
	byDay := map[string][]collabIncident{}
	for _, x := range set.Incidents {
		byDay[x.Day] = append(byDay[x.Day], x)
	}
	var days []string
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)

	rep := &memprofOfflineReport{
		GuardrailLimitMiB: mg.LimitMiB,
		GuardrailGOGC:     mg.GOGC,
		Budgets:           budgets,
		Arms:              arms,
		IncidentCount:     len(set.Incidents),
		DayCount:          len(days),
	}

	var peakSample memprofStageSample
	record := func(stage string, forceGC bool, note string) memprofStageSample {
		s := sampleMemprofStage(stage, t0, forceGC, note)
		rep.Stages = append(rep.Stages, s)
		if s.HeapAllocMiB > rep.PeakHeapAllocMiB {
			rep.PeakHeapAllocMiB = s.HeapAllocMiB
		}
		if s.HeapInuseMiB > rep.PeakHeapInuseMiB {
			rep.PeakHeapInuseMiB = s.HeapInuseMiB
		}
		if s.SysMiB > rep.PeakSysMiB {
			rep.PeakSysMiB = s.SysMiB
		}
		if s.VmRSSMiB > rep.PeakVmRSSMiB {
			rep.PeakVmRSSMiB = s.VmRSSMiB
		}
		if s.VmHWMMiB > rep.PeakVmHWMMiB {
			rep.PeakVmHWMMiB = s.VmHWMMiB
		}
		if s.HeapInuseBytes >= peakSample.HeapInuseBytes {
			peakSample = s
			rep.PeakStage = s
		}
		return s
	}

	record("00_offline_baseline", true, "before readState")

	// Exact hardeval collab-run loader (readState uses os.ReadFile + json.Unmarshal without InternStrings!).
	st, err := readState(filepath.Join(stateDir, "state.json"))
	if err != nil {
		return nil, fmt.Errorf("readState: %w", err)
	}
	record("01_readState_no_gc", false, fmt.Sprintf("entries=%d (os.ReadFile+json.Unmarshal, no InternStrings)", len(st.Entries)))
	record("01b_readState_post_gc", true, "live heap after readState")

	ls, err := loadLedgerFile(filepath.Join(stateDir, "ledger-state.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	pt, err := loadPortraitFile(filepath.Join(stateDir, "portrait.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var ov *overview.State
	if includeOverview {
		ov, _, _ = heInputs(filepath.Join(stateDir, "overview-state.json"), "")
	}
	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: true,
		SourceState:            st,
		PromoteMode:            promoteMode,
	}

	// Stage 2: computeCollabV05Summary (exact collabRun call).
	_ = computeCollabV05Summary(st, ov, nil, byDay, days, v05)
	record("02_computeCollabV05Summary_no_gc", false, fmt.Sprintf("days=%d", len(days)))
	record("02b_computeCollabV05Summary_post_gc", true, "after v05 summary")

	// Stage 3: collabNames(st).
	names := collabNames(st)
	record("03_collabNames", false, fmt.Sprintf("names=%d", len(names)))

	// Stage 4: exact budget -> arm -> day loop (0 model calls).
	dqPools := newDQPoolCache(nil)
	resCache := newCollabResidentCache()
	memsByDay := map[string]map[string]string{}
	samples := map[string]string{}
	peakCaptured := false
	var peakHeapSeen uint64

	for _, bk := range budgets {
		budget := 0
		fmt.Sscan(bk, &budget)
		for _, arm := range arms {
			for i, d := range days {
				memguard.EnsureHeadroomThrottled()
				dayF := collabDayFilter(byDay[d])
				mems := memsByDay[bk+"/"+d]
				if mems == nil {
					mems = collabMemoriesShared(resCache, st, ov, nil, dayF, d, budget, v05, standingAlloc)
					memsByDay[bk+"/"+d] = mems
				}
				samples[bk+"/"+arm+"/"+d] = mems[arm]
				sMem := record(fmt.Sprintf("04_loop_%s_%s_%s_mems", bk, arm, d), false, "after collabMemoriesForRun")
				if arm == armDecisionsQuerySim {
					pool := dqPools.get(bk+"/"+d, func() []memsrc.Entry {
						return collabHubPoolAllWithV05(st, ov, dayF, d, budget, v05)
					})
					sPool := record(fmt.Sprintf("04_loop_%s_%s_%s_dqpool", bk, arm, d), false, fmt.Sprintf("dqPool=%d", len(pool)))
					if sPool.HeapInuseBytes > peakHeapSeen {
						peakHeapSeen = sPool.HeapInuseBytes
						rep.PeakTopFuncs, rep.PeakTopPkgs, _ = captureMemProfileTop(20)
						peakCaptured = true
						if writePprof && outDir != "" {
							p := filepath.Join(outDir, "offline-peak.heap.pprof")
							if writeHeapProfileFile(p) == nil && !containsStr(rep.ProfileFiles, filepath.Base(p)) {
								rep.ProfileFiles = append(rep.ProfileFiles, filepath.Base(p))
							}
						}
					}
				} else if sMem.HeapInuseBytes > peakHeapSeen && i == len(days)-1 {
					peakHeapSeen = sMem.HeapInuseBytes
					rep.PeakTopFuncs, rep.PeakTopPkgs, _ = captureMemProfileTop(20)
					peakCaptured = true
				}
			}
		}
	}
	if !peakCaptured {
		rep.PeakTopFuncs, rep.PeakTopPkgs, _ = captureMemProfileTop(20)
	}
	record("05_offline_end_no_gc", false, fmt.Sprintf("samples=%d dq_builds=%d", len(samples), dqPools.builds))
	record("05b_offline_end_post_gc", true, "live heap at end of offline loop")
	runtime.KeepAlive(names)
	runtime.KeepAlive(samples)
	runtime.KeepAlive(dqPools)
	memsrc.ClearPagePoolCache()
	return rep, nil
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// memprofCmd executes real Go heap & RSS attribution for production loading and/or offline hardeval slicing
// on a read-only copy of a state directory (0 model calls, 0 production behavior changes).
func memprofCmd(args []string) error {
	fs := flag.NewFlagSet("memprof", flag.ContinueOnError)
	stateDir := fs.String("state-dir", "", "path to a read-only copy of a snapshot state directory (required)")
	mode := fs.String("mode", "prod", "profiling mode: prod | daily | offline | both | all | claims")
	memguardMode := fs.String("memguard", "auto", "memguard policy: auto (serve for prod, offline for offline) | serve | offline | none")
	casesPath := fs.String("cases", "", "path to collab.json (required for -mode offline or both)")
	budgetsSpec := fs.String("budgets", "4096,16384", "budgets for offline profiling")
	armsSpec := fs.String("arms", "resident,decisions-query-sim", "arms for offline profiling")
	standingAllocFlag := fs.String("standing-alloc", standingAllocV06, "standing allocator for offline profiling: v05 | v06")
	includeOverview := fs.Bool("include-overview", false, "include overview-state.json in offline profiling (default false = strict zero-leak)")
	writePprof := fs.Bool("write-pprof", true, "write .heap.pprof files into -out")
	dailyVerifyParity := fs.Bool("daily-verify-parity", false, "after daily memprof, verify 100% parity against full AcquireCold reference pass")
	outDir := fs.String("out", "", "optional directory to write memprof-<label>.{json,md} and .heap.pprof files")
	label := fs.String("label", "run", "output report label")
	promoteModeFlag := addPromoteModeFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*stateDir) == "" {
		return errors.New("-state-dir is required (use a temporary copy of the snapshot directory)")
	}
	m := strings.ToLower(strings.TrimSpace(*mode))
	if m != "prod" && m != "daily" && m != "offline" && m != "both" && m != "all" && m != "claims" {
		return fmt.Errorf("invalid -mode %q (want prod, daily, offline, both, all, or claims)", *mode)
	}
	if (m == "offline" || m == "both" || m == "all") && strings.TrimSpace(*casesPath) == "" {
		return errors.New("-cases is required when -mode is offline, both, or all")
	}
	promoteMode, err := resolvePromoteMode(*promoteModeFlag)
	if err != nil {
		return err
	}
	standingAlloc, err := parseStandingAlloc(*standingAllocFlag, evalModeV06)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*outDir) != "" {
		if err := os.MkdirAll(*outDir, 0o700); err != nil {
			return err
		}
	}

	rep := memprofFullReport{
		Mode:        m,
		GOOS:        runtime.GOOS,
		GOARCH:      runtime.GOARCH,
		GoVersion:   runtime.Version(),
		PromoteMode: promoteMode,
	}

	if m == "prod" || m == "both" || m == "all" {
		applyServe := *memguardMode == "auto" || *memguardMode == "serve"
		pr, err := runMemprofProd(*stateDir, promoteMode, *outDir, applyServe, *writePprof)
		if err != nil {
			return err
		}
		rep.Prod = pr
	}
	if m == "daily" || m == "all" {
		applyServe := *memguardMode == "auto" || *memguardMode == "serve"
		dr, err := runMemprofDaily(*stateDir, promoteMode, *outDir, applyServe, *writePprof, *dailyVerifyParity)
		if err != nil {
			return err
		}
		rep.Daily = dr
	}
	if m == "offline" || m == "both" || m == "all" {
		or, err := runMemprofOffline(*stateDir, *casesPath, *budgetsSpec, *armsSpec, promoteMode, standingAlloc, *outDir, *includeOverview, *writePprof)
		if err != nil {
			return err
		}
		rep.Offline = or
	}
	if m == "claims" {
		applyServe := *memguardMode == "auto" || *memguardMode == "serve"
		cr, err := runMemprofClaims(*stateDir, applyServe)
		if err != nil {
			return err
		}
		rep.Claims = cr
	}

	md := formatMemprofMarkdown(rep, *label)
	if dir := strings.TrimSpace(*outDir); dir != "" {
		b, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "memprof-"+*label+".json"), b, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "memprof-"+*label+".md"), []byte(md), 0o600); err != nil {
			return err
		}
	}
	fmt.Print(md)
	return nil
}

func formatMemprofMarkdown(rep memprofFullReport, label string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# enkeep-memory memprof (%s)\n\n", label)
	fmt.Fprintf(&b, "- mode: `%s` | platform: `%s/%s` | go: `%s` | promote_mode: `%s`\n",
		rep.Mode, rep.GOOS, rep.GOARCH, rep.GoVersion, rep.PromoteMode)

	if p := rep.Prod; p != nil {
		fmt.Fprintf(&b, "\n## Production loading path (`GOMEMLIMIT=%d MiB`, `GOGC=%d`)\n\n", p.GuardrailLimitMiB, p.GuardrailGOGC)
		fmt.Fprintf(&b, "- `state.json` disk size: **%.2f MiB** | `hubPool(16K)`: %d entries (%d withheld) | standing(16K): %d lines\n",
			p.StateFileMiB, p.Pool16KEntries, p.Pool16KWithheld, p.Standing16KLines)
		fmt.Fprintf(&b, "\n### Stage-by-stage memory progression\n\n")
		fmt.Fprintf(&b, "| stage | ms | HeapAlloc (MiB) | HeapInuse (MiB) | LinuxEquivRSS (MiB) | Sys (MiB) | NextGC (MiB) | NumGC | VmRSS (MiB) | VmHWM (MiB) | note |\n|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|\n")
		for _, s := range p.Stages {
			fmt.Fprintf(&b, "| `%s` | %d | %.2f | %.2f | %.2f | %.2f | %.2f | %d | %.2f | %.2f | %s |\n",
				s.Stage, s.ElapsedMs, s.HeapAllocMiB, s.HeapInuseMiB, s.LinuxEquivRSSMiB, s.SysMiB, s.NextGCMiB, s.NumGC, s.VmRSSMiB, s.VmHWMMiB, s.Note)
		}

		fmt.Fprintf(&b, "\n### Entries breakdown by (status, grain) [pointer-deduplicated walker]\n\n")
		fmt.Fprintf(&b, "| status | grain | entries | evidence | body (MiB) | evidence (MiB) | total (MiB) |\n|---|---|---:|---:|---:|---:|---:|\n")
		for _, bk := range p.EntriesBreakdown {
			fmt.Fprintf(&b, "| `%s` | `%s` | %d | %d | %.2f | %.2f | %.2f |\n",
				bk.Status, bk.Grain, bk.Count, bk.EvidenceCount, bk.BodyMiB, bk.EvidenceMiB, bk.TotalMiB)
		}

		fmt.Fprintf(&b, "\n### Sequential GC-measured drop ablation (exact freed live HeapAlloc/HeapInuse)\n\n")
		fmt.Fprintf(&b, "| drop step | count | before Alloc (MiB) | after Alloc (MiB) | freed Alloc (MiB) | freed Inuse (MiB) |\n|---|---:|---:|---:|---:|---:|\n")
		for _, d := range p.DropAblation {
			fmt.Fprintf(&b, "| `%s` | %d | %.2f | %.2f | **%.2f** | %.2f |\n",
				d.Step, d.CountDropped, d.BeforeHeapAllocMiB, d.AfterHeapAllocMiB, d.FreedHeapAllocMiB, d.FreedHeapInuseMiB)
		}

		bp := p.SchemeBPrimeEst
		fmt.Fprintf(&b, "\n### Cold-storage tiering viability summary (from measured GC drops)\n\n")
		fmt.Fprintf(&b, "| metric | MiB |\n|---|---:|\n")
		fmt.Fprintf(&b, "| full prod steady live HeapAlloc | %.2f |\n", bp.FullSteadyLiveHeapMiB)
		fmt.Fprintf(&b, "| saved by externalizing Evidence (`evidence-v1.seg`) | %.2f |\n", bp.SavedByEvidenceExtMiB)
		fmt.Fprintf(&b, "| saved by cold-tiering retired + dormant + candidate>30d (`entries-cold-v1.seg`) | %.2f |\n", bp.SavedByColdEntriesMiB)
		fmt.Fprintf(&b, "| saved by auto-compact digests (>14d) | %.2f |\n", bp.SavedByAutoCompact14dMiB)
		fmt.Fprintf(&b, "| projected tiered live HeapAlloc | **%.2f** |\n", bp.ProjectedBPrimeLiveHeapMiB)
		fmt.Fprintf(&b, "| projected tiered GOGC=50 heap target (1.5x) | %.2f |\n", bp.ProjectedBPrimeGOGC50MiB)
		fmt.Fprintf(&b, "| projected tiered steady VmRSS range | **%.1f – %.1f** (meets <180: %v) |\n", bp.ProjectedBPrimeRSSLowMiB, bp.ProjectedBPrimeRSSHighMiB, bp.Meets180MiBTarget)

		if len(p.SteadyTopFuncs) > 0 {
			fmt.Fprintf(&b, "\n### Top live allocation sites at steady state (`runtime.MemProfile`)\n\n")
			fmt.Fprintf(&b, "| function | inuse (MiB) | objects | cumulative alloc (MiB) |\n|---|---:|---:|---:|\n")
			for _, f := range p.SteadyTopFuncs[:min(12, len(p.SteadyTopFuncs))] {
				fmt.Fprintf(&b, "| `%s` | %.2f | %d | %.2f |\n", f.Function, f.InUseMiB, f.InUseObjects, f.AllocMiB)
			}
		}
	}

	if d := rep.Daily; d != nil {
		fmt.Fprintf(&b, "\n## Daily consolidation path (`GOMEMLIMIT=%d MiB`, `GOGC=%d`, read-only / 0 model calls)\n\n", d.GuardrailLimitMiB, d.GuardrailGOGC)
		fmt.Fprintf(&b, "- streaming_cold_pass: `%v` | hot entries: %d | cold on disk: %d (loaded: %d) | batches: %d (max_batch: %d) | `Done`: %d | `Items`: %d | pending: %d | matches: %d | dry `SelectCold`: %d (keep: %d)\n",
			d.StreamingColdPass, d.HotEntries, d.ColdEntriesOnDisk, d.ColdEntriesLoaded, d.ColdBatchesRead, d.MaxBatchEntries, d.DoneLoaded, d.ItemsLoaded, d.PendingActions, d.CandidateMatches, d.DrySelectCold, d.ColdKeepCount)
		if d.HitSetSHA256 != "" {
			fmt.Fprintf(&b, "- hit_set_sha256: `%s`\n", d.HitSetSHA256)
		}
		if d.Parity != nil {
			fmt.Fprintf(&b, "- parity vs full `AcquireCold`: **all_equal=`%v`** (pending=%v matches=%v hit_set=%v keep=%v select_cold=%v)\n",
				d.Parity.AllEqual, d.Parity.MatchPending, d.Parity.MatchCandidateMatches, d.Parity.MatchHitSetSHA256, d.Parity.MatchColdKeep, d.Parity.MatchSelectCold)
		}
		fmt.Fprintf(&b, "- **peaks**: HeapAlloc **%.2f MiB**, HeapInuse **%.2f MiB**, LinuxEquivRSS **%.2f MiB**, Sys **%.2f MiB**, VmRSS **%.2f MiB**, VmHWM **%.2f MiB** (peak stage: `%s`, triggers the memory-yield threshold >=240 MiB: `%v`)\n",
			d.PeakHeapAllocMiB, d.PeakHeapInuseMiB, d.PeakLinuxEquivRSSMiB, d.PeakSysMiB, d.PeakVmRSSMiB, d.PeakVmHWMMiB, d.PeakStage.Stage, d.TriggersUnfreeze240MiB)

		fmt.Fprintf(&b, "\n### Daily stage-by-stage memory progression\n\n")
		fmt.Fprintf(&b, "| stage | ms | HeapAlloc (MiB) | HeapInuse (MiB) | LinuxEquivRSS (MiB) | Sys (MiB) | NumGC | VmRSS (MiB) | VmHWM (MiB) | note |\n|---|---:|---:|---:|---:|---:|---:|---:|---:|---|\n")
		for _, s := range d.Stages {
			fmt.Fprintf(&b, "| `%s` | %d | %.2f | %.2f | %.2f | %.2f | %d | %.2f | %.2f | %s |\n",
				s.Stage, s.ElapsedMs, s.HeapAllocMiB, s.HeapInuseMiB, s.LinuxEquivRSSMiB, s.SysMiB, s.NumGC, s.VmRSSMiB, s.VmHWMMiB, s.Note)
		}

		if len(d.PeakTopFuncs) > 0 {
			fmt.Fprintf(&b, "\n### Top live allocation sites at Daily peak (`runtime.MemProfile`)\n\n")
			fmt.Fprintf(&b, "| function | inuse (MiB) | objects | cumulative alloc (MiB) |\n|---|---:|---:|---:|\n")
			for _, f := range d.PeakTopFuncs[:min(12, len(d.PeakTopFuncs))] {
				fmt.Fprintf(&b, "| `%s` | %.2f | %d | %.2f |\n", f.Function, f.InUseMiB, f.InUseObjects, f.AllocMiB)
			}
		}
	}

	if o := rep.Offline; o != nil {
		fmt.Fprintf(&b, "\n## Offline hardeval slicing path (`GOMEMLIMIT=%d MiB`, `GOGC=%d`)\n\n", o.GuardrailLimitMiB, o.GuardrailGOGC)
		fmt.Fprintf(&b, "- budgets: `%s` | arms: `%s` | incidents: %d across %d days\n",
			strings.Join(o.Budgets, ","), strings.Join(o.Arms, ","), o.IncidentCount, o.DayCount)
		fmt.Fprintf(&b, "- **peaks**: HeapAlloc **%.2f MiB**, HeapInuse **%.2f MiB**, Sys **%.2f MiB**, VmRSS **%.2f MiB**, VmHWM **%.2f MiB** (peak stage: `%s`)\n",
			o.PeakHeapAllocMiB, o.PeakHeapInuseMiB, o.PeakSysMiB, o.PeakVmRSSMiB, o.PeakVmHWMMiB, o.PeakStage.Stage)

		fmt.Fprintf(&b, "\n### Key offline stages\n\n")
		fmt.Fprintf(&b, "| stage | ms | HeapAlloc (MiB) | HeapInuse (MiB) | Sys (MiB) | TotalAlloc (MiB) | NumGC | VmRSS (MiB) | VmHWM (MiB) |\n|---|---:|---:|---:|---:|---:|---:|---:|---:|\n")
		for _, s := range o.Stages {
			// Print summary stages + every first/last day + peak stage to keep table concise.
			if !strings.HasPrefix(s.Stage, "04_loop_") || s.Stage == o.PeakStage.Stage ||
				strings.Contains(s.Stage, "_dqpool") {
				fmt.Fprintf(&b, "| `%s` | %d | %.2f | %.2f | %.2f | %.2f | %d | %.2f | %.2f |\n",
					s.Stage, s.ElapsedMs, s.HeapAllocMiB, s.HeapInuseMiB, s.SysMiB, s.TotalAllocMiB, s.NumGC, s.VmRSSMiB, s.VmHWMMiB)
			}
		}

		if len(o.PeakTopFuncs) > 0 {
			fmt.Fprintf(&b, "\n### Top live allocation sites at offline peak (`runtime.MemProfile`)\n\n")
			fmt.Fprintf(&b, "| function | inuse (MiB) | objects | cumulative alloc (MiB) |\n|---|---:|---:|---:|\n")
			for _, f := range o.PeakTopFuncs[:min(12, len(o.PeakTopFuncs))] {
				fmt.Fprintf(&b, "| `%s` | %.2f | %d | %.2f |\n", f.Function, f.InUseMiB, f.InUseObjects, f.AllocMiB)
			}
		}
	}

	if c := rep.Claims; c != nil {
		fmt.Fprintf(&b, "\n## Per-group claims memory profile (read-only)\n\n")
		fmt.Fprintf(&b, "- entries scanned: %d (existing claims: %d, legacy frozen for estimate: %d, refused: %d)\n",
			c.EntriesScanned, c.ExistingClaims, c.FrozenForEst, c.FreezeRefused)
		fmt.Fprintf(&b, "- totals: groups=%d (max/entry=%d), coords=%d, units=%d, sightings=%d\n",
			c.TotalGroups, c.MaxGroupsEntry, c.TotalCoords, c.TotalUnits, c.TotalSightings)
		fmt.Fprintf(&b, "- footprint: JSON **%.2f MiB** (%d B), live HeapAlloc delta **%.2f MiB** (%d B), HeapInuse delta **%.2f MiB**, within 15 MiB budget: **%v**\n",
			c.ClaimsJSONMiB, c.ClaimsJSONBytes, c.HeapDeltaMiB, c.HeapDeltaBytes, c.InuseDeltaMiB, c.Within15MiB)
		fmt.Fprintf(&b, "- event archive: active=%d B, segments=%d (gz=%d B, raw=%d B), span=`%s`..`%s`\n",
			c.EventArchive.ActiveBytes, c.EventArchive.ArchiveSegments, c.EventArchive.ArchiveGzBytes, c.EventArchive.ArchiveRawBytes,
			c.EventArchive.OldestAt, c.EventArchive.NewestAt)
	}
	return b.String()
}
