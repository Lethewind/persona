package curate

import (
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Live is what a page reads while a run holds the store's lock (a daily pass holds it for its whole run, tens of
// minutes with a real model): the run's progress, and a snapshot of what the health page shows, taken whenever the
// state last settled. Its own lock is only held to copy a value in or out, so reading it never waits for a run.
// A nil Live (a trial, tests) keeps nothing.
type Live struct {
	mu          sync.Mutex
	seq         uint64
	prog        *Progress
	snap        *Snapshot
	readRefused ReadRefusedStatus
}

// ReadRefusedStatus records the latest per-pass count of conversations skipped because the platform
// explicitly refused reading them, so status tools and pages surface skips without waiting for a run lock.
type ReadRefusedStatus struct {
	DailyDay     string
	DailySkipped int
	FastDay      string
	FastSkipped  int
}

// Progress is the run in progress.
type Progress struct {
	Kind       string // daily | weekly
	Period     string
	Stage      string // 分拣 | 摘要 | S01_items_age..S12_synth_post_weekly
	Done       int    // units/batches of the stage done (the current one included)
	Total      int
	Unit       string // the unit or group being processed
	Refused    int    // batches the model declined so far
	Started    time.Time
	StageNum   int  // 1..12 for weekly stage machine
	StageTotal int  // 12 for weekly stage machine
	Paused     bool // true if paused cleanly at a checkpoint boundary
}

// Snapshot is the pages' data as of At.
type Snapshot struct {
	Seq            uint64
	At             time.Time
	State          *store.State             // a copy of the whole state, for the main page and the overview card; never changed
	Profile        *profile.Summary         // the last built user profile summary, read-only
	RetiredSources map[string]bool          // immutable explicit-retired map (ref -> false) built once under store lock in Publish()
	Stances        []entry.StanceExportView // immutable read-only stance/domain_principle views built once under store lock in Publish()
	StancesGen     uint64                   // monotonic generation bumped when stances-state.json changes
	FunnelDay      string
	FunnelToks     map[string]int // decision → estimated tokens
	Daily          *RunBrief      // the last finished daily run
}

// RunBrief is a finished run as the health page shows it.
type RunBrief struct {
	Period             string
	Finished           string
	Refusals           []store.Refusal
	Skipped            int // lines not read because the model declined them
	ReadRefusedSkipped int // conversations skipped because the platform refused reading them
}

func (l *Live) begin(kind, period string, now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.prog = &Progress{Kind: kind, Period: period, Started: now}
	l.mu.Unlock()
}

func (l *Live) end() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.prog = nil
	l.mu.Unlock()
}

// progress changes the progress of the run in progress, if any.
func (l *Live) progress(f func(p *Progress)) {
	if l == nil {
		return
	}
	l.mu.Lock()
	if l.prog != nil {
		f(l.prog)
	}
	l.mu.Unlock()
}

// Progress is a copy of the run in progress; ok is false when none is.
func (l *Live) Progress() (p Progress, ok bool) {
	if l == nil {
		return Progress{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.prog == nil {
		return Progress{}, false
	}
	return *l.prog, true
}

// Snapshot is the last one taken, nil before the first. It is not changed afterwards: a new one replaces it.
func (l *Live) Snapshot() *Snapshot {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.snap
}

// SetReadRefused records the latest non-zero read-refused skip count for pass ("daily" or "fast").
// A later round with 0 skips does not overwrite a previously recorded non-zero count in status views.
func (l *Live) SetReadRefused(pass, day string, skipped int) {
	if l == nil || skipped <= 0 {
		return
	}
	l.mu.Lock()
	switch pass {
	case "daily":
		l.readRefused.DailyDay = day
		l.readRefused.DailySkipped = skipped
	case "fast":
		l.readRefused.FastDay = day
		l.readRefused.FastSkipped = skipped
	}
	l.mu.Unlock()
}

// ReadRefused returns a copy of the latest daily and fast-path read-refused skip counts.
func (l *Live) ReadRefused() ReadRefusedStatus {
	if l == nil {
		return ReadRefusedStatus{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.readRefused
}

// Publish takes a new lightweight Copy-on-Write projection snapshot of the state for the pages.
// Call it with the store's lock held: after a run, after a source is forgotten, after the user changed something
// from a page, and once at start.
func (c *Curator) Publish() {
	if c.Live == nil || (c.St != nil && c.St.TxnActive()) {
		return // a daily pass in flight: the pages keep the committed snapshot until its commit
	}
	now := c.now()
	s := &Snapshot{At: now}
	st := c.St.ReadProjection(now)
	s.State = st
	s.RetiredSources = c.buildRetiredSourcesLocked()
	s.Stances, s.StancesGen = c.buildStancesSnapshotLocked()
	if ps, err := profile.Load(c.St.Dir); err == nil && ps != nil {
		s.Profile = ps
	} else {
		s.Profile = profile.BuildWith(st, c.ProfileInput, c.now(), c.language())
	}
	if maxDay, toks := c.St.S.LatestFunnel(); maxDay != "" {
		s.FunnelDay = maxDay
		s.FunnelToks = toks
	}
	for i := len(c.St.S.Runs) - 1; i >= 0; i-- {
		if r := c.St.S.Runs[i]; r.Kind == "daily" && !r.DryRun && r.Finished != "" {
			s.Daily = &RunBrief{Period: r.Period, Finished: r.Finished, Refusals: slices.Clone(r.Refusals),
				Skipped: r.Counts["daily_refused_lines"], ReadRefusedSkipped: r.Counts["read_refused_skipped"]}
			break
		}
	}
	c.Live.mu.Lock()
	c.Live.seq++
	s.Seq = c.Live.seq
	c.Live.snap = s
	c.Live.mu.Unlock()
	if c.St != nil {
		c.St.LiveDelta().ClearOverlayCache()
	}
	if c.OnPublish != nil {
		// OnPublish must stay O(1) and non-blocking (invalidate caches + enqueue async work) so Publish()
		// never performs full scans or disk I/O while the caller holds c.St.Lock().
		c.OnPublish(s.State)
	}
}
