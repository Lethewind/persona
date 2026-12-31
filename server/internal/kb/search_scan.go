package kb

import (
	"cmp"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const (
	scanBatch   = 1024
	scanWorkers = 8
	// A group is what is read between two merges. It starts at one file per worker and doubles while nothing
	// matches: without hits there is no cutoff to refresh, and a merge every few files only idles the workers.
	scanGroupFiles = 128
	scanGroupBytes = 4 << 20 // a group that holds this much text starts no further read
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
	workers := min(scanWorkers, runtime.GOMAXPROCS(0))
	g := scanGroup{scan: s, workers: workers, size: workers}
	g.readNext = g.readUnlessFull
	for !s.stopped() {
		batch = lanes.next(batch[:0])
		if len(batch) == 0 {
			return
		}
		p.scanBatch(batch, &g)
	}
}

// scanGroup is the files read between two merges, its slices reused by the next one.
type scanGroup struct {
	scan         *tieredScan
	readNext     func(i int) // readUnlessFull, bound once: groups of a single file are common
	files        []*scanCandidate
	got          []groupRead // of files; all zero between groups, so no text outlives its merge
	workers      int
	size         int // how many files the next group takes
	quiet        int // texts read since the last match
	texts, bytes atomic.Int64
}

type groupRead struct {
	text            *findText
	countOnly, done bool
}

// read reads the group's files and returns those it left unread, always the last ones. A match among the first
// files can make the others useless, so a group reads ahead no more texts than were read without a match before it.
// Neither that nor the bytes held can be told from the files: the index may exclude any of them, and the size of a
// day is not known. Hence the check before each read, which only the reads already under way escape.
func (g *scanGroup) read() []*scanCandidate {
	n := len(g.files)
	g.got = slices.Grow(g.got[:0], n)[:n]
	g.texts.Store(0)
	g.bytes.Store(0)
	each(n, g.workers, g.readNext)
	for n > 0 && !g.got[n-1].done {
		n--
	}
	// A worker can take a file, and find the group full only after another has read a later one.
	for i := range n {
		if !g.got[i].done {
			g.readFile(i)
		}
	}
	left := g.files[n:]
	g.files, g.got = g.files[:n], g.got[:n]
	return left
}

func (g *scanGroup) readUnlessFull(i int) {
	if i < g.workers || g.texts.Load() < int64(g.workers+g.quiet) && g.bytes.Load() < scanGroupBytes {
		g.readFile(i)
	}
}

func (g *scanGroup) readFile(i int) {
	t, countOnly := g.scan.readCandidate(g.files[i])
	g.got[i] = groupRead{text: t, countOnly: countOnly, done: true}
	if t != nil {
		g.texts.Add(1)
		g.bytes.Add(int64(len(t.raw)))
	}
}

// merged sizes the next group: back to one file per worker as soon as something matched.
func (g *scanGroup) merged(matched, short bool) {
	switch {
	case matched:
		g.size, g.quiet = g.workers, 0
	case short:
		g.size = max(g.workers, len(g.files))
		g.quiet += int(g.texts.Load())
	default:
		g.size = min(2*g.size, scanGroupFiles)
		g.quiet += int(g.texts.Load())
	}
	clear(g.got)
}

// Use one worker group across a batch. Merge the results in input order
// before issuing another group so no worker observes a changing cutoff.
func (p *searchPlan) scanBatch(batch []*scanCandidate, g *scanGroup) {
	s := p.stages[0]
	all := batch
	var skipDate string
	sampledDay := false
	for len(batch) > 0 && !s.stopped() {
		days := 0
		g.files = g.files[:0]
		for len(batch) > 0 && len(g.files) < g.size {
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
				// A group that grew follows a run without matches and reads
				// ahead no further than that run plus one text per worker, so
				// the free slots do not limit it.
				remaining := s.limit
				if b != nil {
					remaining -= len(b.hits)
				}
				if days > 0 && (g.size <= g.workers && days >= remaining || !sampledDay && slices.ContainsFunc(g.files, func(prev *scanCandidate) bool { return prev.d.day && prev.d.id == d.id })) {
					break
				}
				days++
			}
			batch = batch[1:]
			if !c.extra && !s.kindAllowed(d.rel) {
				continue
			}
			g.files = append(g.files, c)
		}
		left := g.read()
		batch = all[len(all)-len(batch)-len(left):]
		copy(batch, left)
		matched := s.matched
		for i, c := range g.files {
			d, t := c.d, g.got[i].text
			sampledDay = sampledDay || d.day
			if t == nil {
				continue
			}
			rel := d.rel
			// An earlier file of this group may have moved the cutoff past a day.
			if !d.day || s.dayCanRank(d) {
				p.consume(rel, t, !g.got[i].countOnly)
			}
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
		g.merged(s.matched != matched, len(left) > 0)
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
			kind, _ := searchEntity(d.rel)
			if b := s.buckets[bucketKey{kind, searchLayerOf(d.rel)}]; b != nil && len(b.hits) >= s.limit {
				if score, bodyless := s.scoreBound(d, st); score > 0 && score < b.hits[s.limit-1].Score {
					if s.coverage == nil || s.coverage.full() && (!bodyless || len(s.coverage.ids) >= maxBodylessIDs) {
						return nil, false
					}
					countOnly = true
				}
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
