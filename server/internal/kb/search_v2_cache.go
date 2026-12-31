package kb

import (
	"crypto/sha256"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Per view, bound both input and amplification (tiny lines, dense postings).
// Larger files and the rest of the archive stay searchable by the disk index.
const (
	v2MaxFiles      = 4096
	v2MaxBytes      = 4 << 20
	v2MaxRows       = 64 << 10 // zero-based posting IDs fit in uint16
	v2MaxTokens     = 768 << 10
	v2MaxCacheBytes = 64 << 20 // soft resident byte budget across cached views (slots[0] always kept)
)

type v2Cache struct {
	builds [2]v2Build
	purged chan struct{} // closed on purge, only allocated for queued readers
	mu     sync.Mutex

	sources map[fileStat]string
	bytes   int
	slots   [4]*v2Snapshot // most recently used first
}

// Bound transient storage independently of the number of readers.
// Builds with the same leading index queue together, without sharing
// results. A cache hit never waits for an unrelated build.
type v2Build struct {
	index int
	done  chan struct{}
}

// Caller holds mu. Wait on the matching build, or either if both are busy.
func (c *v2Cache) reserve(index int) (*v2Build, <-chan struct{}, <-chan struct{}) {
	var free *v2Build
	for i := range c.builds {
		b := &c.builds[i]
		if b.done == nil {
			free = b
		} else if b.index == index {
			return nil, b.done, nil
		}
	}
	if free == nil {
		return nil, c.builds[0].done, c.builds[1].done
	}
	*free = v2Build{index, make(chan struct{})}
	return free, nil, nil
}

func (c *v2Cache) finish(b *v2Build) {
	c.mu.Lock()
	defer c.mu.Unlock()
	close(b.done)
	*b = v2Build{}
}

// Keep a bounded handoff from the gram writer to avoid reading the same files again.
func (ix *searchIndex) rememberHybrid(epoch uint64, st fileStat, text string) {
	c := &ix.hybrid
	c.mu.Lock()
	defer c.mu.Unlock()
	if ix.purgeEpoch.Load() != epoch {
		return
	}
	if c.sources == nil {
		c.sources = make(map[fileStat]string)
	}
	if _, ok := c.sources[st]; !ok && c.bytes+len(text) <= v2MaxBytes && len(c.sources) < v2MaxFiles {
		c.sources[st] = text
		c.bytes += len(text)
	}
}

// File-local features have no authority to create an edge or a hit.
// Only the visible projection below assigns row IDs and posting lists.
type v2Parsed struct {
	stat         fileStat
	raw          string
	lowerBuf     string
	normBuf      string
	lines        []v2Line
	tokens       int
	private      []bool
	group        bool
	aliases      []v2Pair
	lineAliasMap map[uint32][]v2Pair
	hasAliases   bool
	isJSON       bool
	baseField    uint8
	memBytes     int64
}

type v2File struct {
	rel        string
	parsed     *v2Parsed
	hidden     []bool
	at         time.Time
	first, end int
}

func (f *v2File) metadata() string {
	if len(f.hidden) > 0 && strings.HasSuffix(f.rel, ".json") {
		return ""
	}
	return f.parsed.raw
}

type v2Snapshot struct {
	zone       *time.Location // the files' calendar dates were ranked in it
	rejected   map[fileStat]bool
	files      []v2File
	byPath     map[string]*v2Parsed
	rows       []v2Row
	fieldCount [v2LexFieldCount]int
	fieldTotal [v2LexFieldCount]int
	hasAliases bool

	// Lazy materialized indices (guarded by sync.Once for concurrent readers).
	lexOnce      sync.Once
	lex          *v2Lex
	lexBuilt     atomic.Bool
	graphOnce    sync.Once
	graph        *v2Graph
	literalOnce  sync.Once
	literalASCII [128][]uint64
	literalCount [128]int
	literalUni   map[rune][]uint16
	rarityOnce   sync.Once
	chatRarity   []float64

	baseBytes int64
	memBytes  atomic.Int64
}

func (x *v2Snapshot) estimatedBytes() int64 {
	if b := x.memBytes.Load(); b > 0 {
		return b
	}
	return x.baseBytes
}

func (c *v2Cache) trimBudgetLocked() {
	var total int64
	seen := make(map[*v2Parsed]struct{}, 64)
	for i, x := range c.slots {
		if x == nil {
			continue
		}
		// Count shared v2Parsed once across slots; always keep slots[0].
		snapBytes := x.estimatedBytes()
		for j := range x.files {
			p := x.files[j].parsed
			if _, ok := seen[p]; ok {
				snapBytes -= p.memBytes
			} else {
				seen[p] = struct{}{}
			}
		}
		if snapBytes < 0 {
			snapBytes = 0
		}
		if i > 0 && total+snapBytes > v2MaxCacheBytes {
			clear(c.slots[i:])
			break
		}
		total += snapBytes
	}
}

func (ix *searchIndex) publishHybrid(x *v2Snapshot, epoch uint64) {
	c := &ix.hybrid
	c.mu.Lock()
	defer c.mu.Unlock()
	if epoch != ix.purgeEpoch.Load() {
		return
	}
	n := slices.Index(c.slots[:], x)
	if n < 0 {
		n = len(c.slots) - 1
	}
	copy(c.slots[1:n+1], c.slots[:n])
	c.slots[0] = x
	c.trimBudgetLocked()
}

// The path predicate may close over mutable permissions. Check it afresh,
// and compare actual masks, never callback identities. The standard outward
// reader has an explicit policy and can reuse the file's private-line mask.
func (s *tieredScan) visibility(rel string, p *v2Parsed) []bool {
	// Even a stable record may refer to a newly restricted source. Check
	// the same raw record as the streaming scan on hits as well as misses.
	if !s.linkedTextVisible(rel, p.raw) {
		hidden := make([]bool, len(p.lines))
		for i := range hidden {
			hidden[i] = true
		}
		return hidden
	}
	if len(s.skips) == 0 {
		return nil
	}
	if s.coverage != nil && s.coverage.outward {
		return p.private
	}
	var hidden []bool
	for i := range p.lines {
		if lineSkipped(p.lineRaw(i), s.skips) {
			if hidden == nil {
				hidden = make([]bool, len(p.lines))
			}
			hidden[i] = true
		}
	}
	return hidden
}

// Do not let thousands of inactive chat profiles crowd out recent
// messages. Admit each day's group metadata before that group's first day.
func v2Order(order searchOrder) []*dirEnt {
	entries := make([]*dirEnt, 0, len(order.files)+len(order.days)+len(order.moments))
	meta := make(map[string]*dirEnt)
	for _, d := range order.files {
		switch d.kind() {
		case KindProject, KindTopic, KindPerson, KindDoc, KindMeeting:
			entries = append(entries, d)
		case KindChat:
			if d.name == "meta.json" {
				meta[d.id] = d
			}
		}
	}
	for _, day := range order.days {
		if d := meta[day.id]; d != nil {
			entries = append(entries, d)
			delete(meta, day.id)
		}
		entries = append(entries, day)
	}
	for _, d := range order.files {
		switch d.kind() {
		case KindProject, KindTopic, KindPerson, KindDoc, KindMeeting:
			continue
		case KindChat:
			if d.name == "meta.json" && meta[d.id] == nil {
				continue
			}
		}
		entries = append(entries, d)
	}
	return append(entries, order.moments...)
}

// Reuse the admission decision for stable archives. Files that exceeded
// a row or token limit need only a stat, not another parse to reject them.
// Recordings and recent writes require a content check on the slow path.
func (s *tieredScan) reuse(x *v2Snapshot, entries []*dirEnt, selected []int, stats []fileTime) ([]*dirEnt, bool) {
	if x.zone != s.zone || len(x.files)+len(x.rejected) != len(selected) || len(s.skips) > 0 && (s.coverage == nil || !s.coverage.outward) {
		return nil, false
	}
	var spill []*dirEnt
	n := 0
	for _, i := range selected {
		d := entries[i]
		st := fileStat{path: d.fullPath(s.engine.Store.Dir), mod: stats[i].mod, size: stats[i].size}
		if recordingViewFile(d.rel) || settling(st) || s.req.dirtyLogShard(d.rel) {
			return nil, false
		}
		if x.rejected[st] {
			spill = append(spill, d)
			continue
		}
		if n >= len(x.files) {
			return nil, false
		}
		f := &x.files[n]
		if f.parsed.stat != st || !slices.Equal(f.hidden, s.visibility(f.rel, f.parsed)) {
			return nil, false
		}
		if strings.HasPrefix(f.rel, KindRecording+"/") && !f.at.Equal(s.visibleRecency(f.rel, f.parsed.stat, f.metadata(), &hitJSON{})) {
			return nil, false
		}
		n++
	}
	return spill, n == len(x.files)
}

// Overflow belongs to this request, even on a cache hit.
type viewSelection struct {
	entries  []*dirEnt
	selected []int
	stats    []fileTime
	overflow []*dirEnt
}

func (s *tieredScan) selectView(messages bool) *viewSelection {
	e := s.engine
	walkStart := time.Now()
	order := s.hybridOrder(messages)
	s.req.order = order
	entries := v2Order(order)
	s.stats.walkRound(time.Since(walkStart), len(entries))
	s.rankDays(order.days)
	if s.recording == nil && (s.kindFilter == "" || s.kindFilter == KindRecording) {
		s.recording = e.Store.recordingSearchSourceContext(s.ctx)
		s.recording.shared = &e.find
	}
	workers := min(8, runtime.GOMAXPROCS(0))
	stats := make([]fileTime, len(entries))
	each(len(entries), workers, func(i int) {
		d := entries[i]
		if s.stopped() || !s.eligible(d.rel) {
			return
		}
		if recordingViewFile(d.rel) {
			raw := s.recording.get(d.id)[d.name]
			stats[i] = fileTime{size: int64(len(raw)), ok: raw != nil}
		} else {
			if s.req.directory != nil && !s.req.dirty[d.rel] {
				stats[i] = s.req.snap.stamp(d.rel)
				if stats[i].ok {
					return
				}
			}
			stats[i] = s.req.statCandidate(d.rel, d.fullPath(e.Store.Dir))
			s.stats.noteStat()
		}
	})
	if s.stopped() {
		return nil
	}
	var overflow []*dirEnt
	selected := make([]int, 0, min(len(entries), v2MaxFiles))
	remaining := int64(v2MaxBytes)
	olderDays := false
	for i, st := range stats {
		if !st.ok {
			continue
		}
		// Once a day exhausts the budget, keep the chronological tail
		// on disk even if a much older, smaller file happens to fit.
		if entries[i].day && st.size > remaining && st.size <= v2MaxBytes {
			olderDays = true
		}
		if len(selected) >= v2MaxFiles || st.size > remaining || entries[i].day && olderDays {
			overflow = append(overflow, entries[i])
			continue
		}
		selected = append(selected, i)
		remaining -= st.size
	}
	return &viewSelection{entries, selected, stats, overflow}
}

func (s *tieredScan) snapshot(messages bool, epoch uint64) (*v2Snapshot, []*dirEnt) {
	e := s.engine
	ix := &e.Store.search
	c := &ix.hybrid
	workers := min(scanWorkers, runtime.GOMAXPROCS(0))
	var view *viewSelection
	if h := s.req.handoff; h != nil && h.view != nil {
		view = h.view
		s.req.order = h.order
		s.req.dirty = h.disk.req.dirty
		s.rankDays(h.order.days)
		s.recording = h.recording
	} else {
		view = s.selectView(messages)
	}
	if view == nil {
		return nil, nil
	}
	entries, selected, stats, overflow := view.entries, view.selected, view.stats, view.overflow
	// The first selected index is only a scheduling hint. Even after waiting for
	// an identical selection, revalidate every file and visibility mask.
	// Keep arbitrary line predicates serialized as before.
	key := -1
	if len(selected) > 0 && (len(s.skips) == 0 || s.coverage != nil && s.coverage.outward) {
		key = selected[0]
	}
	var slots [4]*v2Snapshot
	for {
		c.mu.Lock()
		if ix.purgeEpoch.Load() != epoch {
			c.mu.Unlock()
			return nil, nil
		}
		slots = c.slots
		c.mu.Unlock()
		for _, x := range slots {
			if x == nil {
				break
			}
			if extra, ok := s.reuse(x, entries, selected, stats); ok {
				ix.publishHybrid(x, epoch)
				return x, append(overflow, extra...)
			}
		}
		c.mu.Lock()
		if ix.purgeEpoch.Load() != epoch {
			c.mu.Unlock()
			return nil, nil
		}
		if slots != c.slots {
			c.mu.Unlock()
			continue
		}
		ticket, first, second := c.reserve(key)
		// Subscribe under the same lock as the epoch check. A purge wakes
		// waiters without freeing tickets still owned by running builds.
		if ticket == nil && c.purged == nil {
			c.purged = make(chan struct{})
		}
		purged := c.purged
		c.mu.Unlock()
		if ticket != nil {
			defer c.finish(ticket)
			break
		}
		slots = [4]*v2Snapshot{} // Do not pin evicted views while queued.
		// Release the foreground scan slot while parked waiting for another build so
		// two same-key readers never starve hot hits or unrelated scopes.
		if !parkSearchSlot(s.ctx, purged, first, second) {
			return nil, nil
		}
	}
	files := make([]v2File, len(selected))
	// Keep small-file read buffers local to this build. Only the independent
	// replay-filtered string is retained beyond the read.
	var scratch sync.Pool
	readOrder := view.readOrder()
	each(len(selected), workers, func(pos int) {
		j := readOrder[pos]
		if s.stopped() {
			return
		}
		i := selected[j]
		d := entries[i]
		path := d.fullPath(e.Store.Dir)
		st := fileStat{path: path, mod: stats[i].mod, size: stats[i].size}
		var t *findText
		var ok bool
		if s.req.dirtyLogShard(d.rel) {
			t = s.readDirtyLogShard(path, stats[i])
			if t == nil {
				return
			}
			st.content = sha256.Sum256([]byte(t.raw))
		} else if prior := s.spill[d.rel]; prior != nil {
			if !recordingViewFile(d.rel) && (prior.stat.mod != st.mod || prior.stat.size != st.size) {
				return
			}
			t = prior
			st = t.stat
			if settling(st) {
				st.content = sha256.Sum256([]byte(t.raw))
			}
		} else if recordingViewFile(d.rel) {
			t, st, ok = e.searchText(path, s.gen, s.recording)
			if !ok {
				return
			}
		} else if settling(st) {
			// Recheck bytes even when two writes share a coarse mtime tick.
			t, ok = e.find.textAtObserved(path, s.gen, st, s.stats)
			if !ok || t.stat != st {
				return
			}
			st.content = sha256.Sum256([]byte(t.raw))
		}
		for _, x := range slots {
			if x == nil {
				break
			}
			if p := x.byPath[path]; p != nil && p.stat == st {
				files[j] = v2File{rel: d.rel, parsed: p}
				return
			}
		}
		if t == nil {
			c.mu.Lock()
			raw, found := c.sources[st]
			c.mu.Unlock()
			if !found {
				// The parsed cache owns this text. Do not retain a folded copy
				// in Find or repeat the path stat just checked by the walk.
				e.find.reads.Add(1)
				s.stats.noteDiskRead()
				readStart := time.Now()
				buf, _ := scratch.Get().([]byte)
				data, actual, stable, err := readStableInto(path, buf)
				s.stats.noteStat()
				if err != nil || !stable || actual != st {
					s.stats.readDone(readStart, false)
					return
				}
				s.stats.readDone(readStart, true)
				raw = string(searchableReplayText(path, data))
				if cap(data) <= 512<<10 {
					scratch.Put(data[:0])
				}
			}
			t = &findText{raw: raw}
		}
		if int64(len(t.raw)) > st.size {
			return
		}
		p := &v2Parsed{raw: t.raw, stat: st}
		files[j] = v2File{rel: d.rel, parsed: p}
	})
	// A deadline during I/O still leaves a bounded set of completed reads.
	// Hand it back to this request only. Never tokenize or publish a partial view.
	if s.stopped() {
		for _, f := range files {
			if p := f.parsed; p != nil {
				s.spill[f.rel] = newFindText(p.stat, p.raw)
			}
		}
		return nil, nil
	}
	// Reserve line storage in priority order before any parallel tokenization.
	// Four MiB of newline-heavy inputs must not allocate millions of rows.
	available := v2MaxRows
	var pending []int
	for i, f := range files {
		p := f.parsed
		if p == nil {
			continue
		}
		n := len(p.lines)
		if n == 0 {
			n = strings.Count(p.raw, "\n") + 1
		}
		if n > available {
			s.spill[f.rel] = newFindText(p.stat, p.raw)
			files[i].parsed = nil
			continue
		}
		available -= n
		if p.lines == nil {
			p.lines = make([]v2Line, n)
			pending = append(pending, i)
		}
	}
	failed := make([]bool, len(pending))
	each(len(pending), workers, func(j int) {
		f := &files[pending[j]]
		if !f.parsed.parse(f.rel) {
			failed[j] = true
		}
	})
	for j, bad := range failed {
		if bad {
			f := &files[pending[j]]
			s.spill[f.rel] = newFindText(f.parsed.stat, f.parsed.raw)
			f.parsed = nil
		}
	}
	// Recheck cancellation before publishing, even if all reads finished.
	var rejected map[fileStat]bool
	kept := files[:0]
	rows, tokens := 0, 0
	for i, f := range files {
		p := f.parsed
		if p == nil || tokens+p.tokens > v2MaxTokens {
			d := entries[selected[i]]
			if rejected == nil {
				rejected = make(map[fileStat]bool)
			}
			st := stats[selected[i]]
			if !settling(fileStat{mod: st.mod}) && !recordingViewFile(d.rel) && f.rel != "" {
				rejected[fileStat{path: d.fullPath(e.Store.Dir), mod: st.mod, size: st.size}] = true
			}
			if p != nil {
				s.spill[d.rel] = newFindText(p.stat, p.raw)
			}
			if f.rel != "" {
				overflow = append(overflow, d)
			} else {
				s.stats.noteInterrupted()
			}
			continue
		}
		rows += len(p.lines)
		tokens += p.tokens
		f.hidden = s.visibility(f.rel, p)
		kept = append(kept, f)
	}
	clear(files[len(kept):])
	if ix.purgeEpoch.Load() != epoch {
		return nil, nil
	}
	for _, x := range slots {
		if x == nil {
			break
		}
		if x.zone == s.zone && maps.Equal(x.rejected, rejected) && slices.EqualFunc(x.files, kept, func(a, b v2File) bool {
			return a.parsed == b.parsed && slices.Equal(a.hidden, b.hidden) &&
				(!strings.HasPrefix(a.rel, KindRecording+"/") || a.at.Equal(s.visibleRecency(a.rel, a.parsed.stat, a.metadata(), &hitJSON{})))
		}) {
			ix.publishHybrid(x, epoch)
			return x, overflow
		}
	}
	x := &v2Snapshot{zone: s.zone, rejected: rejected, files: kept, byPath: make(map[string]*v2Parsed, len(kept)), rows: make([]v2Row, 0, rows)}
	var baseBytes int64
	for i := range x.files {
		f := &x.files[i]
		p := f.parsed
		x.byPath[p.stat.path] = p
		baseBytes += p.memBytes
		f.first = len(x.rows)
		// The stored item may disqualify a stub. Only the visible metadata
		// contributes to recency, coverage and graph edges.
		if !strings.HasPrefix(f.rel, KindDoc+"/") || !isUntitledDocStubContent(f.rel, p.raw) {
			f.at = s.visibleRecency(f.rel, p.stat, f.metadata(), &hitJSON{})
			if p.hasAliases {
				if len(p.aliases) > 0 && len(f.hidden) == 0 {
					x.hasAliases = true
				}
			}
			for j := range p.lines {
				l := &p.lines[j]
				if l.textLen != 0 && (len(f.hidden) == 0 || !f.hidden[j]) {
					x.rows = append(x.rows, v2Row{fileIdx: uint16(i), lineIdx: uint32(j)})
					for field, n := range l.lengths {
						if n > 0 {
							x.fieldTotal[field] += int(n)
							x.fieldCount[field]++
						}
					}
					if l.flags&v2FlagHasAliases != 0 && l.flags&v2FlagPrivate == 0 {
						x.hasAliases = true
					}
				}
			}
		}
		f.end = len(x.rows)
	}
	baseBytes += int64(len(x.rows)) * 8
	x.baseBytes = baseBytes
	x.memBytes.Store(baseBytes)
	if !s.stopped() {
		ix.publishHybrid(x, epoch)
	}
	return x, overflow
}

// A plain literal may ask for alias expansion after seeing the hits.
// Retain at most one view's input. If that fills, determine the actual
// view membership and reduce everything else to bounded disk buckets.
type searchHandoffKey struct{}
type searchHandoff struct {
	texts            map[string]*findText
	bytes            int
	view             *viewSelection
	order            searchOrder
	recording        *recordingSearchCache
	selected, scored map[string]bool
	disk             *tieredScan
}

func newSearchHandoff(recording *recordingSearchCache) *searchHandoff {
	return &searchHandoff{texts: make(map[string]*findText), recording: recording}
}

func (h *searchHandoff) remember(s *tieredScan, rel string, t *findText) {
	if h.view == nil && (len(h.texts) >= v2MaxFiles || h.bytes+len(t.raw) > v2MaxBytes) {
		disk := *s
		disk.req = newSearchRequest(s.ctx, s.engine, s.kindFilter, s.req.messages, s.skipPath)
		disk.buckets = make(map[bucketKey]*searchBucket)
		disk.matched = 0
		if c := s.coverage; c != nil {
			disk.coverage = &searchCoverage{maxCount: c.maxCount, outward: c.outward, ids: []string{}}
		}
		h.view = disk.selectView(s.req.messages)
		if h.view == nil {
			return
		}
		h.order, h.recording, h.disk = disk.req.order, disk.recording, &disk
		h.selected, h.scored = make(map[string]bool), make(map[string]bool)
		for _, i := range h.view.selected {
			h.selected[h.view.entries[i].rel] = true
		}
		for _, d := range h.view.overflow {
			h.scored[d.rel] = false
			if old := h.texts[d.rel]; old != nil {
				disk.scanText(d.rel, old, true)
				h.scored[d.rel] = true
			}
		}
		for key := range h.texts {
			if !h.selected[key] {
				delete(h.texts, key)
			}
		}
	}
	if h.view != nil && !h.selected[rel] {
		if _, eligible := h.scored[rel]; !eligible {
			return
		}
		h.disk.scanText(rel, t, true)
		h.scored[rel] = true
		return
	}
	h.texts[rel] = t
	h.bytes += len(t.raw)
}
