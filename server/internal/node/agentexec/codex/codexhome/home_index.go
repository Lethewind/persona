package codexhome

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
)

// ScanSlots bounds blocked filesystem workers across every node connection.
var homeScanSlots = make(chan struct{}, ScanSlots)

// ScanRun is one in-flight home scan or probe. Its identity is shared with a
// rollout refresh so snapshot gates can tell the refresh's own index run from
// another reader's. Fields are private to the owner.
type ScanRun struct {
	done    chan struct{}
	started time.Time
	ok      bool
	absent  bool
}

type homeScan struct {
	run    *ScanRun
	fresh  time.Time
	ok     bool
	absent bool
	misses int
}

// HomeFailure describes why a bounded home read could not verify the home.
// It carries the observed runs for the eventual unavailable log.
type HomeFailure struct {
	reason  string
	scan    *ScanRun
	probe   *ScanRun
	refresh *refreshFacts
	holder  string
	held    time.Duration
}

type refreshFacts struct {
	started      time.Time
	previousRows int // -1 when there was no previous snapshot
	run          *ScanRun
}

// NewHomeFailure is a classified failure with no observed run yet.
func NewHomeFailure(reason string) HomeFailure { return HomeFailure{reason: reason} }

// Reason is the stable unavailable reason ("" when the home was usable).
func (f HomeFailure) Reason() string { return f.reason }

// WithReason replaces the classified reason at a caller-owned decision point.
func (f HomeFailure) WithReason(reason string) HomeFailure {
	f.reason = reason
	return f
}

// WithLock records brief rollout-cache contention observed beside the failure.
func (f HomeFailure) WithLock(holder string, held time.Duration) HomeFailure {
	f.holder, f.held = holder, held
	return f
}

// WithRefresh attaches the rollout refresh observed beside the failure.
func (f HomeFailure) WithRefresh(started time.Time, previousRows int, run *ScanRun) HomeFailure {
	f.refresh = &refreshFacts{started: started, previousRows: previousRows, run: run}
	if f.scan == nil {
		f.scan = run
	}
	return f
}

// HasRefresh reports whether a refresh was attached.
func (f HomeFailure) HasRefresh() bool { return f.refresh != nil }

// WithScanRun attaches the refresh's index run when the current index has none.
func (f HomeFailure) WithScanRun(run *ScanRun) HomeFailure {
	if f.scan == nil {
		f.scan = run
	}
	return f
}

// RefreshRun returns the index run attached to the observed refresh.
func (f HomeFailure) RefreshRun() *ScanRun {
	if f.refresh == nil {
		return nil
	}
	return f.refresh.run
}

// RefreshStarted returns the in-flight refresh start carried by the failure.
func (f HomeFailure) RefreshStarted() time.Time {
	if f.refresh == nil {
		return time.Time{}
	}
	return f.refresh.started
}

// RefreshRows is the completed row count behind the refresh (-1: no snapshot).
func (f HomeFailure) RefreshRows() int {
	if f.refresh == nil {
		return -1
	}
	return f.refresh.previousRows
}

// HasScan reports whether a scan run was observed.
func (f HomeFailure) HasScan() bool { return f.scan != nil }

// ScanRun returns the observed scan run identity for snapshot gates.
func (f HomeFailure) ScanRun() *ScanRun { return f.scan }

// ScanStarted and ProbeStarted return the observed run starts for logging.
func (f HomeFailure) ScanStarted() time.Time {
	if f.scan != nil {
		return f.scan.started
	}
	return time.Time{}
}

func (f HomeFailure) ProbeStarted() time.Time {
	if f.probe != nil {
		return f.probe.started
	}
	return time.Time{}
}

// Holder and Held describe the contending rollout cache lock.
func (f HomeFailure) Holder() string      { return f.holder }
func (f HomeFailure) Held() time.Duration { return f.held }

// HomeIndex owns per-home scan/probe state, freshness and absent backoff.
// Its zero value is ready; maps are initialized on first write.
type HomeIndex struct {
	mu           sync.Mutex
	homes        map[string]*homeScan
	probes       map[string]*ScanRun
	scanWait     time.Duration // 0 uses DefaultScanWait
	listWait     time.Duration // 0 uses DefaultListWait
	refreshGrace time.Duration // 0 uses DefaultGrace
}

// NewHomeIndex starts an empty index with explicit budgets. Zero values use
// the package defaults.
func NewHomeIndex(scanWait, listWait, refreshGrace time.Duration) *HomeIndex {
	return &HomeIndex{scanWait: scanWait, listWait: listWait, refreshGrace: refreshGrace}
}

// ListBudget is the list-pass filesystem budget.
func (i *HomeIndex) ListBudget() time.Duration {
	if i == nil {
		return DefaultListWait
	}
	i.mu.Lock()
	d := i.listWait
	i.mu.Unlock()
	return Budget(d, DefaultListWait)
}

// Invalidate makes the next caller rescan home unless a run is already active.
func (i *HomeIndex) Invalidate(home string) {
	i.mu.Lock()
	if s := i.homes[home]; s != nil && s.run == nil {
		s.fresh = time.Time{}
	}
	i.mu.Unlock()
}

// Forget drops all scan and probe state for removed homes. The caller must not
// hold the registry lock; index state has its own lock order.
func (i *HomeIndex) Forget(homes []string) {
	i.mu.Lock()
	for _, h := range homes {
		delete(i.homes, h)
		delete(i.probes, h)
	}
	i.mu.Unlock()
}

// KnownAbsent reports whether a fresh bounded scan confirmed home absent.
func (i *HomeIndex) KnownAbsent(home string) bool {
	if i == nil || home == "" {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.homes[home]
	return s != nil && s.ok && s.absent && time.Now().Before(s.fresh)
}

// Stalled reports whether home already has an over-budget scan or probe.
func (i *HomeIndex) Stalled(home string) bool {
	if i == nil || home == "" {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	scanWait := Budget(i.scanWait, DefaultScanWait)
	now := time.Now()
	if s := i.homes[home]; s != nil && s.run != nil && Overdue(s.run.started, now, scanWait) {
		return true
	}
	if p := i.probes[home]; p != nil && Overdue(p.started, now, scanWait) {
		return true
	}
	return false
}

// CanUseSnapshotForScan reports whether the observed run may reuse a snapshot.
func (i *HomeIndex) CanUseSnapshotForScan(home string, run *ScanRun) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.homes[home]
	if s == nil {
		return false
	}
	return CanUseSnapshotForScan(VerifiedHome(s.ok, s.absent, i.probes[home] != nil), s.run == run,
		time.Since(run.started), Budget(i.refreshGrace, DefaultGrace))
}

// CanUseSnapshotForBusyCache gates snapshot reuse during brief cache lock contention.
func (i *HomeIndex) CanUseSnapshotForBusyCache(home string, held time.Duration) bool {
	if i == nil {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	s := i.homes[home]
	grace := Budget(i.refreshGrace, DefaultGrace)
	var runAge time.Duration
	hasRun := s != nil && s.run != nil
	if hasRun {
		runAge = time.Since(s.run.started)
	}
	return CanUseSnapshotForBusyCache(VerifiedHome(s != nil && s.ok, s != nil && s.absent, i.probes[home] != nil), held, runAge, grace, hasRun)
}

// RolloutSnapshotFailure classifies an in-flight refresh against index state.
func (i *HomeIndex) RolloutSnapshotFailure(home string, refreshStarted time.Time, previousRows int, indexRun *ScanRun) HomeFailure {
	failure := HomeFailure{refresh: &refreshFacts{started: refreshStarted, previousRows: previousRows, run: indexRun}}
	if previousRows < 0 {
		failure.reason = EvaluateRefreshSnapshot(false, SnapshotFacts{})
		return failure
	}
	if i == nil {
		failure.reason = ReasonNoIndexSnapshot
		return failure
	}
	i.mu.Lock()
	now := time.Now()
	s := i.homes[home]
	failure.probe = i.probes[home]
	if s != nil {
		failure.scan = s.run
	}
	var freshUntil time.Time
	var runStart time.Time
	hasRun := s != nil && s.run != nil
	if s != nil {
		freshUntil = s.fresh
	}
	if hasRun {
		runStart = s.run.started
	}
	facts := NewSnapshotFacts(
		now, refreshStarted, Budget(i.refreshGrace, DefaultGrace), Budget(i.scanWait, DefaultScanWait),
		s != nil, s != nil && s.ok, s != nil && s.absent, freshUntil,
		failure.probe != nil, hasRun, runStart, hasRun && s.run == indexRun)
	i.mu.Unlock()
	failure.reason = EvaluateRefreshSnapshot(true, facts)
	return failure
}

// UnavailableObservation fills the current scan/probe and returns the start
// times used by the log line. The caller owns the per-cache rate-limit gate.
func (i *HomeIndex) UnavailableObservation(home string, failure HomeFailure) (HomeFailure, time.Time, time.Time) {
	if i != nil {
		i.mu.Lock()
		if s := i.homes[home]; failure.scan == nil && s != nil {
			failure.scan = s.run
		}
		if failure.probe == nil {
			failure.probe = i.probes[home]
		}
		i.mu.Unlock()
	}
	return failure, failure.ScanStarted(), failure.ProbeStarted()
}

// Available waits only for the first short look. Once a scan overruns its
// budget, later lists pass it immediately. A completed scan is used next list.
func (i *HomeIndex) Available(home string, deadline time.Time, scan func() (time.Duration, bool)) bool {
	ok, _, _ := i.Scan(home, deadline, func(*ScanRun, int) (time.Duration, bool, bool) {
		freshFor, ok := scan()
		return freshFor, ok, false
	}, nil)
	return ok
}

// Scan indexes home within deadline. fn receives the run and the previous
// consecutive misses; the returned duration is how long a present home stays
// fresh. warmTitles optionally starts the title warm after a successful scan.
func (i *HomeIndex) Scan(home string, deadline time.Time, fn func(*ScanRun, int) (time.Duration, bool, bool), warmTitles func() <-chan struct{}) (ok, absent bool, failure HomeFailure) {
	i.mu.Lock()
	if i.homes == nil {
		i.homes = make(map[string]*homeScan)
	}
	s := i.homes[home]
	if s == nil {
		s = &homeScan{}
		i.homes[home] = s
	}
	now := time.Now()
	scanWait := Budget(i.scanWait, DefaultScanWait)
	if p := i.probes[home]; p != nil {
		reason := ReasonProbeRunning
		if now.Sub(p.started) >= scanWait {
			reason = ReasonStall
		}
		i.mu.Unlock()
		return false, false, HomeFailure{reason: reason, probe: p}
	}
	if now.Before(s.fresh) {
		ok, absent := s.ok, s.absent
		i.mu.Unlock()
		return ok, absent, HomeFailure{reason: CompletedReason(ok)}
	}
	var firstTitles <-chan struct{}
	if s.run == nil {
		select {
		case homeScanSlots <- struct{}{}:
		default:
			i.mu.Unlock()
			return false, false, HomeFailure{reason: ReasonWorkerSlotsBusy}
		}
		prevMisses := s.misses
		run := &ScanRun{done: make(chan struct{}), started: now}
		s.run = run
		go func() {
			defer func() { <-homeScanSlots }()
			freshFor, ok, absent := fn(run, prevMisses)
			if ok && !absent && warmTitles != nil {
				firstTitles = warmTitles()
			}
			run.ok = ok
			run.absent = absent
			i.mu.Lock()
			completion := ApplyScanResult(ok, absent, freshFor, prevMisses, time.Now())
			s.fresh = completion.FreshUntil
			s.misses = completion.Misses
			s.ok = ok
			s.absent = absent
			if s.run == run {
				s.run = nil
			}
			close(run.done)
			i.mu.Unlock()
		}()
	}
	run := s.run
	i.mu.Unlock()
	if !localpath.WaitWithin(run.done, run.started, deadline, scanWait) {
		return false, false, HomeFailure{reason: WaitReason(run.started, deadline, scanWait), scan: run}
	}
	if firstTitles != nil {
		localpath.WaitWithin(firstTitles, run.started, deadline, scanWait)
	}
	return run.ok, run.absent, HomeFailure{reason: CompletedReason(run.ok)}
}

// Probe runs one read-only filesystem probe in the shared bounded worker pool
// without mutating the thread registry. A blocked scan or probe for home makes
// the caller return immediately, so stuck workers never accumulate per home.
func (i *HomeIndex) Probe(home string, deadline time.Time, fn func() []string) ([]string, bool) {
	out, failure := i.ProbeWithFailure(home, deadline, fn)
	return out, failure.reason == ""
}

// ProbeWithFailure is Probe with the classified wait failure.
func (i *HomeIndex) ProbeWithFailure(home string, deadline time.Time, fn func() []string) ([]string, HomeFailure) {
	i.mu.Lock()
	scanWait := Budget(i.scanWait, DefaultScanWait)
	if s := i.homes[home]; s != nil && s.run != nil {
		run := s.run
		i.mu.Unlock()
		if !localpath.WaitWithin(run.done, run.started, deadline, scanWait) {
			return nil, HomeFailure{reason: WaitReason(run.started, deadline, scanWait), scan: run}
		}
		if !run.ok {
			return nil, HomeFailure{reason: ReasonError}
		}
		i.mu.Lock()
	}
	if i.probes == nil {
		i.probes = make(map[string]*ScanRun)
	}
	if p := i.probes[home]; p != nil {
		reason := ReasonProbeRunning
		if time.Since(p.started) >= scanWait {
			reason = ReasonStall
		}
		i.mu.Unlock()
		return nil, HomeFailure{reason: reason, probe: p}
	}
	select {
	case homeScanSlots <- struct{}{}:
	default:
		i.mu.Unlock()
		return nil, HomeFailure{reason: ReasonWorkerSlotsBusy}
	}
	run := &ScanRun{done: make(chan struct{}), started: time.Now()}
	i.probes[home] = run
	i.mu.Unlock()
	var out []string
	go func() {
		defer func() { <-homeScanSlots }()
		out = fn()
		i.mu.Lock()
		if i.probes[home] == run {
			delete(i.probes, home)
		}
		close(run.done)
		i.mu.Unlock()
	}()
	if !localpath.WaitWithin(run.done, run.started, deadline, scanWait) {
		return nil, HomeFailure{reason: WaitReason(run.started, deadline, scanWait), probe: run}
	}
	return out, HomeFailure{}
}
