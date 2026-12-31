package kb

import (
	"cmp"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	scanBatch   = 1024
	scanWorkers = 8
)

type scanCandidate struct {
	d        *dirEnt
	path     string
	st       fileTime
	extra    bool
	position int
}

// Keep the archive order immutable. Each lane advances by one file per turn,
// so even the first worker group can reach every nonempty source.
type scanLanes struct {
	lanes [5][]scanCandidate
	turn  int
}

func (l *scanLanes) next(batch []*scanCandidate) []*scanCandidate {
	for idle := 0; idle < len(l.lanes) && len(batch) < scanBatch; {
		i := l.turn
		l.turn = (i + 1) % len(l.lanes)
		if len(l.lanes[i]) == 0 {
			idle++
			continue
		}
		batch = append(batch, &l.lanes[i][0])
		l.lanes[i] = l.lanes[i][1:]
		idle = 0
	}
	return batch
}

// Reorder only reads, preserving admission and row IDs in the shared view.
func (view *viewSelection) readOrder() []int {
	var l scanLanes
	for pos, i := range view.selected {
		d := view.entries[i]
		lane := 0
		if d.moment {
			lane = 3
		} else if !d.day {
			lane = 1 + searchLayerOf(d.rel)
		}
		l.lanes[lane] = append(l.lanes[lane], scanCandidate{d: d, st: view.stats[i], position: pos})
	}
	for _, lane := range l.lanes[1:] {
		sortByTime(lane)
	}
	var batch []*scanCandidate
	order := make([]int, 0, len(view.selected))
	for len(order) < len(view.selected) {
		batch = l.next(batch[:0])
		for _, c := range batch {
			order = append(order, c.position)
		}
	}
	return order
}

func sortByTime(lane []scanCandidate) {
	slices.SortFunc(lane, func(a, b scanCandidate) int {
		return cmp.Or(cmp.Compare(b.st.mod, a.st.mod), cmp.Compare(a.d.rel, b.d.rel))
	})
}

func (s *tieredScan) extraFiles(dirs []string, order searchOrder) ([]scanCandidate, int) {
	if len(dirs) == 0 {
		return nil, 0
	}
	seen := make(map[string]bool)
	for _, group := range [][]*dirEnt{order.files, order.days, order.moments} {
		for _, d := range group {
			seen[d.rel] = true
		}
	}
	var files []scanCandidate
	count := 0
	for _, dir := range dirs {
		if s.stopped() {
			break
		}
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if extraDirWalkHook != nil {
				extraDirWalkHook(path)
			}
			if s.stopped() {
				return fs.SkipAll
			}
			if err != nil {
				return err
			}
			if path == dir && !d.IsDir() {
				return ErrSearchIncomplete
			}
			if d.IsDir() {
				if path != dir && strings.HasPrefix(d.Name(), ".") {
					return fs.SkipDir
				}
				return nil
			}
			count++
			if !strings.HasSuffix(path, ".md") {
				return nil
			}
			rel, err := filepath.Rel(s.engine.Store.Dir, path)
			if err != nil || strings.HasPrefix(rel, "..") {
				if s.skipPath != nil && s.skipPath(path) {
					return nil
				}
				rel = filepath.ToSlash(path)
			} else {
				rel = filepath.ToSlash(rel)
				if !s.eligible(rel) {
					return nil
				}
			}
			if !seen[rel] {
				seen[rel] = true
				files = append(files, scanCandidate{d: &dirEnt{rel: rel, name: d.Name()}, path: path, extra: true})
			}
			return nil
		})
		if err != nil {
			s.stats.noteInterrupted()
			return nil, 0
		}
	}
	return files, count
}

// Order physical files by mtime. Ranking still uses the visible source date.
// Days already have a calendar order and need no eager stat.
func (s *tieredScan) lanes(o searchOrder, extra []scanCandidate) scanLanes {
	var l scanLanes
	lanes := &l.lanes
	lanes[0] = make([]scanCandidate, 0, len(o.days))
	for _, d := range o.days {
		lanes[0] = append(lanes[0], scanCandidate{d: d})
	}
	for pos, d := range o.files {
		i := 1 + searchLayerOf(d.rel)
		lanes[i] = append(lanes[i], scanCandidate{d: d, position: pos})
	}
	for _, d := range o.moments {
		lanes[3] = append(lanes[3], scanCandidate{d: d})
	}
	lanes[4] = extra
	for _, lane := range lanes[1:] {
		for start := 0; start < len(lane); start += scanBatch {
			if s.stopped() {
				return l
			}
			each(min(scanBatch, len(lane)-start), min(scanWorkers, runtime.GOMAXPROCS(0)), func(i int) {
				c := &lane[start+i]
				d := c.d
				if s.stopped() || recordingViewFile(d.rel) || !c.extra && !s.kindAllowed(d.rel) {
					return
				}
				if t := s.spill[d.rel]; t != nil {
					c.st = fileTime{mod: t.stat.mod, size: t.stat.size, ok: true}
					return
				}
				if !c.extra && s.req.directory != nil && !s.req.dirty[d.rel] {
					c.st = s.req.directory.snap.stamp(d.rel)
					if c.st.ok {
						return
					}
				}
				if c.path == "" {
					c.path = d.fullPath(s.engine.Store.Dir)
				}
				c.st = s.req.statCandidate(d.rel, c.path)
				if !s.stats.visibilityRedacted() {
					s.stats.noteStat()
				}
			})
		}
		sortByTime(lane)
	}
	return l
}

func (p *searchPlan) scan(order searchOrder, extraDirs []string) {
	s := p.stages[0]
	start := time.Now()
	extra, n := s.extraFiles(extraDirs, order)
	s.stats.walkRound(s.req.walkDuration+time.Since(start), len(order.files)+len(order.days)+len(order.moments)+n)
	s.req.walkDuration = 0
	start = time.Now()
	defer s.stats.scanDone(start)
	lanes := s.lanes(order, extra)
	batch := make([]*scanCandidate, 0, min(scanBatch, len(order.files)+len(order.days)+len(order.moments)+len(extra)))
	for !s.stopped() {
		batch = lanes.next(batch[:0])
		if len(batch) == 0 {
			return
		}
		p.scanBatch(batch)
	}
}

// Use one worker group across a batch. Merge the results in input order
// before issuing another group so no worker observes a changing cutoff.
func (p *searchPlan) scanBatch(batch []*scanCandidate) {
	s := p.stages[0]
	workers := min(scanWorkers, runtime.GOMAXPROCS(0))
	var group [scanWorkers]*scanCandidate
	var texts [scanWorkers]*findText
	var countOnly [scanWorkers]bool
	read := func(i int) { texts[i], countOnly[i] = s.readCandidate(group[i]) }
	var pending sync.WaitGroup
	var skipDate string
	sampledDay := false
	for len(batch) > 0 && !s.stopped() {
		n, days := 0, 0
		for len(batch) > 0 && n < workers {
			c := batch[0]
			d := c.d
			if d.day {
				if d.name == skipDate {
					batch = batch[1:]
					continue
				}
				b := s.buckets[bucketKey{KindChat, layerOriginal}]
				// A full chat bucket that rejects this date on the global cutoff
				// also rejects later paths of the same date (stable path ordering).
				if !s.dayCanRank(d) {
					if b != nil && len(b.hits) == s.limit {
						worst := b.hits[s.limit-1]
						at := s.dayRanks[d.name]
						if at.Before(worst.Recency) || at.Equal(worst.Recency) && d.rel >= worst.Path {
							skipDate = d.name
						}
					}
					batch = batch[1:]
					continue
				}
				// The first day can saturate an entity on its own. After that
				// first sample even one long conversation can use the pool.
				remaining := s.limit
				if b != nil {
					remaining -= len(b.hits)
				}
				if days > 0 && (days >= remaining || !sampledDay && slices.ContainsFunc(group[:n], func(prev *scanCandidate) bool { return prev.d.day && prev.d.id == d.id })) {
					break
				}
				days++
			}
			batch = batch[1:]
			if !c.extra && !s.kindAllowed(d.rel) {
				continue
			}
			group[n] = c
			n++
		}
		// n is already bounded by workers. Use the caller for one read
		// and reuse the barrier instead of creating a scheduler per group.
		for i := 1; i < n; i++ {
			pending.Go(func() { read(i) })
		}
		if n > 0 {
			read(0)
		}
		pending.Wait()
		sampledDay = sampledDay || days > 0
		for i, t := range texts[:n] {
			if t == nil {
				continue
			}
			rel := group[i].d.rel
			p.consume(rel, t, !countOnly[i])
			if h := s.req.handoff; h != nil && s.req.ready {
				// A full bucket cannot need plain-query alias expansion.
				kind, _ := searchEntity(rel)
				if b := s.buckets[bucketKey{kind, searchLayerOf(rel)}]; b != nil && len(b.hits) >= s.limit {
					s.req.handoff = nil
				} else {
					h.remember(s, rel, t)
				}
			}
		}
	}
}

func (s *tieredScan) readCandidate(c *scanCandidate) (*findText, bool) {
	if s.stopped() {
		return nil, false
	}
	d, path, st := c.d, c.path, c.st
	if path == "" {
		path = d.fullPath(s.engine.Store.Dir)
	}
	countOnly := false
	if !c.extra {
		if d.day && s.filter != nil {
			if s.req.directory != nil && !s.req.dirty[d.rel] {
				st = s.req.directory.snap.stamp(d.rel)
			}
			if !st.ok {
				st = statFile(path)
				if !s.stats.visibilityRedacted() {
					s.stats.noteStat()
				}
			}
		}
		if s.filter != nil && st.ok && !s.req.dirty[d.rel] && s.filter.skip(d.rel, st) {
			s.stats.noteIndexExcluded()
			return nil, false
		}
		state := &searchFileState{}
		if s.req.ready && !d.day && !d.moment && c.position < len(s.req.fileStates) && s.req.order.files[c.position] == d {
			state = &s.req.fileStates[c.position]
			state.st = st
		}
		if !s.req.scopeAllowed(d.rel, state, true) {
			return nil, false
		}
		if st.ok && s.stats.visibilityRedacted() {
			s.stats.noteStat()
		}
		if !d.day && s.mode == fallbackNone {
			if excluded, bodyless := s.cannotRank(d, st); excluded {
				if s.coverage == nil || s.coverage.full() && (!bodyless || len(s.coverage.ids) >= maxBodylessIDs) {
					return nil, false
				}
				countOnly = true
			}
		}
	}
	if s.req.dirtyLogShard(d.rel) {
		return s.readDirtyLogShard(path, st), false
	}
	if t, ok := s.spill[d.rel]; ok {
		return t, countOnly
	}
	start := time.Now()
	var t *findText
	var ok bool
	if st.ok {
		t, ok = s.engine.find.textAtObserved(path, s.gen, fileStat{path: path, mod: st.mod, size: st.size}, s.stats)
		countOnly = countOnly && ok && t.stat.mod == st.mod && t.stat.size == st.size
	} else {
		t, _, ok = s.engine.searchTextAtRel(path, d.rel, s.gen, s.recording, s.stats)
	}
	s.stats.readDone(start, ok)
	if !ok && (c.extra || !recordingViewFile(d.rel) && !s.req.dirty[d.rel]) {
		s.stats.noteInterrupted()
	}
	return t, countOnly
}

// A directory revision can add candidates after enumeration. Only visit
// newly eligible paths. Changes to already consumed files cannot safely
// be reconciled with bounded, pruned buckets and must remain incomplete.
func (p *searchPlan) refresh(order searchOrder) {
	s := p.stages[0]
	u, _ := s.ctx.Value(directoryUseKey{}).(*directoryUse)
	if u == nil || u.directory == nil || s.stopped() {
		return
	}
	v, dirty, revision := s.engine.Store.verifiedDirectory(u.directory.snap)
	if v != u.directory || u.changed || revision == u.revision {
		return
	}
	p.refreshDelta(order, u, dirty, revision)
}

// An observed revision must either be covered or explicitly reported as
// incomplete, even when the parent deadline has not fired yet.
func (p *searchPlan) refreshDelta(order searchOrder, u *directoryUse, dirty map[string]bool, revision uint64) {
	s := p.stages[0]
	if deadline, ok := s.ctx.Deadline(); ok && time.Until(deadline) < ForegroundSearchBudget/2 {
		s.stats.noteInterrupted()
		return
	}
	var delta searchOrder
	for _, group := range [][]*dirEnt{order.files, order.days, order.moments} {
		for _, d := range group {
			if dirty[d.rel] {
				s.stats.noteInterrupted()
				delete(dirty, d.rel)
			}
		}
	}
	for rel := range dirty {
		if !skipDirtyLogShard(s.engine.Store.Dir, rel) {
			delta.addRanked(rankedEntry(rel), s.kindFilter, s.req.messages)
		}
	}
	delta.sortRanked()
	for _, stage := range p.stages {
		stage.rankDays(delta.days)
	}
	s.req.dirty = dirty
	u.revision = revision
	u.refreshed = true
	p.scan(delta, nil)
}
