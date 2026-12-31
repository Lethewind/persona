package kb

import (
	"cmp"
	"context"
	"encoding/binary"
	"hash/crc32"
	"maps"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxSearchDirty         = 2048
	maxSearchSnapshotBytes = 48 << 20
	maxSourceHints         = 32768
)

type searchWatch struct {
	file   *os.File
	dirs   map[int32]string
	bytes  int
	change uint64
}

func (w *searchWatch) close() {
	if w != nil && w.file != nil {
		w.file.Close()
		w.file = nil
	}
}

// The writer publishes physical facts only. The view is usable only with
// the very same immutable segment/log snapshot and a live change stream.
type searchDirectory struct {
	snap            *searchSnap
	mutation, epoch uint64
	order           searchOrder
	hints           map[string]sourceHint
	mu              sync.Mutex
	watch           *searchWatch
	dirty           map[string]bool
}

func (s *searchSnap) stamp(name string) fileTime {
	if d := s.log[name]; d != nil {
		return fileTime{mod: d.mod, size: d.size, ok: true}
	}
	if r, ok := s.where.lookup(name); ok {
		return fileTime{mod: r.mod, size: r.size, ok: true}
	}
	return fileTime{}
}

func rankedEntry(rel string) *dirEnt {
	prefix, name := filepath.Split(rel)
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix != "" {
		start := 0
		for depth, part := range strings.Split(prefix, "/") {
			start += len(part)
			if !searchSubdir(&dirEnt{rel: rel[:start], name: part}, depth, "", true) {
				return nil
			}
			start++
		}
	}
	d := newDirEnt(prefix, name, false)
	if !d.file && !d.day {
		return nil
	}
	return &d
}

func (o *searchOrder) addRanked(d *dirEnt, kind string, messages bool) {
	if d == nil || kind != "" && !strings.HasPrefix(d.rel, kind+"/") {
		return
	}
	switch {
	case d.day:
		if messages && d.kind() == KindChat {
			o.days = append(o.days, d)
		}
	case d.moment:
		if kind == "" && strings.HasSuffix(d.name, ".md") {
			o.moments = append(o.moments, d)
		}
	case d.file:
		o.files = append(o.files, d)
	}
}

func (o *searchOrder) sortRanked() {
	slices.SortFunc(o.days, func(a, b *dirEnt) int { return cmp.Or(cmp.Compare(b.name, a.name), cmp.Compare(a.rel, b.rel)) })
	// Preserve the breadth-first directory order used for hybrid admission.
	slices.SortFunc(o.files, func(a, b *dirEnt) int {
		ad, bd := a.rel[:len(a.rel)-len(a.name)], b.rel[:len(b.rel)-len(b.name)]
		return cmp.Or(cmp.Compare(strings.Count(ad, "/"), strings.Count(bd, "/")), cmp.Compare(ad, bd), cmp.Compare(a.name, b.name))
	})
	slices.SortFunc(o.moments, func(a, b *dirEnt) int { return cmp.Compare(a.rel, b.rel) })
}

func (u *indexUpdate) publishDirectory(ents []*dirEnt, stats []fileTime) {
	if u.watch == nil || u.watch.file == nil || !u.man.Complete {
		return
	}
	v := &searchDirectory{snap: u.snap, epoch: u.epoch, mutation: u.e.Store.MutationVersion(), watch: u.watch, dirty: make(map[string]bool), hints: u.hints}
	used := 0
	for i, d := range ents {
		used += 128 + len(d.rel)
		if used > maxSearchSnapshotBytes {
			return
		}
		if !stats[i].ok || stats[i] != u.snap.stamp(d.rel) {
			v.dirty[d.rel] = true
			if len(v.dirty) > maxSearchDirty {
				return
			}
		}
		if rankedEntry(d.rel) != nil {
			v.order.addRanked(d, "", true)
		}
	}
	v.order.sortRanked()
	if !u.watch.drain(v.dirty) {
		return
	}
	u.watch = nil
	u.ix.replaceDirectory(v)
}

func (ix *searchIndex) replaceDirectory(v *searchDirectory) {
	if old := ix.directory.Swap(v); old != nil {
		old.mu.Lock()
		old.watch.close()
		old.mu.Unlock()
	}
}

func (s *Store) verifiedDirectory(snap *searchSnap) (*searchDirectory, map[string]bool, uint64) {
	ix := &s.search
	v := ix.directory.Load()
	state := ix.state.Load()
	if v == nil || v.snap != snap || state == nil || state.snap != snap || !state.man.Complete || !s.SearchIndexReadyCached() ||
		s.readOnly || v.epoch != ix.purgeEpoch.Load() || v.mutation != s.MutationVersion() || state.man.Format != indexFormat || state.man.Tables != indexTables ||
		statFile(filepath.Join(s.searchDir(), indexManifest)) != state.manStat {
		return nil, nil, 0
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.watch.drain(v.dirty) || v.mutation != s.MutationVersion() || ix.state.Load() != state {
		v.watch.close()
		return nil, nil, 0
	}
	return v, maps.Clone(v.dirty), v.watch.change
}

// Enumerate set bits only. Stale segments cannot reintroduce paths shadowed
// by newer segments or the log. Changed files still have to pass the walk's
// regular-file check for project log shards.
func (f *searchFilter) candidates(root, kind string, messages bool, dirty map[string]bool) searchOrder {
	var o searchOrder
	for name := range dirty {
		if !skipDirtyLogShard(root, name) {
			o.addRanked(rankedEntry(name), kind, messages)
		}
	}
	for name, d := range f.snap.log {
		if !dirty[name] && !f.skip(name, fileTime{mod: d.mod, size: d.size, ok: true}) {
			o.addRanked(rankedEntry(name), kind, messages)
		}
	}
	for i, set := range f.cand {
		docs := f.snap.segs[i].docs
		for j, word := range set {
			for ; word != 0; word &= word - 1 {
				id := j*64 + bits.TrailingZeros64(word)
				if id >= len(docs) {
					break
				}
				name := docs[id].name
				r, ok := f.snap.where.lookup(name)
				if ok && int(r.seg) == i && int(r.id) == id && f.snap.log[name] == nil && !dirty[name] {
					o.addRanked(rankedEntry(name), kind, messages)
				}
			}
		}
	}
	o.sortRanked()
	return o
}

type sourceHint struct {
	stamp    fileTime
	at       time.Time
	bodyless bool
	checksum uint32
}

func (h sourceHint) check(rel string) uint32 {
	var data [29]byte
	binary.LittleEndian.PutUint64(data[:], uint64(h.stamp.mod))
	binary.LittleEndian.PutUint64(data[8:], uint64(h.stamp.size))
	binary.LittleEndian.PutUint64(data[16:], uint64(h.at.Unix()))
	binary.LittleEndian.PutUint32(data[24:], uint32(h.at.Nanosecond()))
	if h.bodyless {
		data[28] = 1
	}
	return crc32.Update(crc32.Checksum(data[:], crcTable), crcTable, []byte(rel))
}

// Only item JSON reads its own date. Other non-recording files derive it
// from the physical stamp or the chat calendar. Never use a recording's
// file timestamp as a bound on a date supplied by a different file.
func sourceItem(rel string) bool {
	kind, _, ok := entryOf(rel)
	return ok && (kind == KindDoc || kind == KindMeeting || kind == KindEvent)
}

func makeSourceHint(rel string, st fileTime, text string) sourceHint {
	if !sourceItem(rel) {
		return sourceHint{}
	}
	var j hitJSON
	it, ok := j.decode(text)
	if !ok {
		return sourceHint{}
	}
	at := it.ModifiedAt
	if at.IsZero() {
		at = it.At
	}
	if at.IsZero() {
		at = time.Unix(0, st.mod)
	}
	it.Kind, _, _ = entryOf(rel)
	it.normalizeBody()
	h := sourceHint{stamp: st, at: at, bodyless: it.MetadataOnly()}
	h.checksum = h.check(rel)
	return h
}

// On reopening a disk index, rebuild the bounded date table from stable
// handles in the background. Never carry hints across unrelated snapshots.
func (u *indexUpdate) retainHints(ctx context.Context, ents []*dirEnt, stats []fileTime) error {
	if u.watch == nil || u.watch.file == nil {
		return nil
	}
	prev := u.ix.directory.Load()
	for i, d := range ents {
		if i%256 == 0 {
			if err := u.yield(ctx); err != nil {
				return err
			}
		}
		if len(u.hints) >= maxSourceHints {
			break
		}
		st := stats[i]
		if !st.ok || !sourceItem(d.rel) || st != u.snap.stamp(d.rel) || st.size > indexMaxFile {
			continue
		}
		if prev != nil && prev.snap == u.snap && prev.epoch == u.epoch {
			if h := prev.hints[d.rel]; h.stamp == st && h.checksum == h.check(d.rel) {
				u.hints[d.rel] = h
				continue
			}
		}
		if raw, _, ok := u.readLooked(d, st); ok {
			h := makeSourceHint(d.rel, st, string(searchableReplayText(d.rel, raw)))
			if h.stamp.ok {
				u.hints[d.rel] = h
			}
		}
	}
	return nil
}

func (r *searchRequest) indexedOrder(filter *searchFilter) bool {
	if filter == nil || filter.snap == nil || !allowDirectory(r.ctx) {
		return false
	}
	v, dirty, revision := r.engine.Store.verifiedDirectory(filter.snap)
	if v == nil {
		return false
	}
	recordDirectoryUse(r.ctx, v, revision)
	r.directory, r.dirty = v, dirty
	r.order = filter.candidates(r.engine.Store.Dir, r.kindFilter, r.messages, dirty)
	return true
}

func willAddRanked(d *dirEnt, kind string, messages bool) bool {
	if d == nil || kind != "" && !strings.HasPrefix(d.rel, kind+"/") {
		return false
	}
	switch {
	case d.day:
		return messages && d.kind() == KindChat
	case d.moment:
		return kind == "" && strings.HasSuffix(d.name, ".md")
	case d.file:
		return true
	}
	return false
}

func searchOrderHas(o *searchOrder, rel string) bool {
	i := strings.LastIndexByte(rel, '/')
	dir, name := rel[:i+1], rel[i+1:]
	switch {
	case under(rel, "/messages/") && strings.HasPrefix(rel, KindChat+"/"):
		_, found := slices.BinarySearchFunc(o.days, rel, func(d *dirEnt, target string) int {
			return cmp.Or(cmp.Compare(name, d.name), cmp.Compare(d.rel, target))
		})
		return found
	case under(rel, "/moments/posts/") && strings.HasSuffix(name, ".md"):
		_, found := slices.BinarySearchFunc(o.moments, rel, func(d *dirEnt, target string) int {
			return cmp.Compare(d.rel, target)
		})
		return found
	default:
		dirDepth := strings.Count(dir, "/")
		_, found := slices.BinarySearchFunc(o.files, rel, func(d *dirEnt, target string) int {
			dd := d.rel[:len(d.rel)-len(d.name)]
			return cmp.Or(cmp.Compare(strings.Count(dd, "/"), dirDepth), cmp.Compare(dd, dir), cmp.Compare(d.name, name))
		})
		return found
	}
}

// Hybrid lexical statistics depend on the entire visible corpus. Reuse
// physical observations but always run the caller's selection and masks.
func (s *tieredScan) hybridOrder(messages bool) searchOrder {
	store := s.engine.Store
	snap := store.search.current()
	if !allowDirectory(s.ctx) {
		return s.engine.rankedFilesContext(s.ctx, s.kindFilter, messages)
	}
	if v, dirty, revision := store.verifiedDirectory(snap); v != nil {
		recordDirectoryUse(s.ctx, v, revision)
		s.req.directory = v
		s.req.snap = snap
		s.req.dirty = dirty
		var o searchOrder
		if s.kindFilter == "" && messages {
			o = v.order
		} else {
			for _, d := range v.order.files {
				o.addRanked(d, s.kindFilter, messages)
			}
			if messages && (s.kindFilter == "" || s.kindFilter == KindChat) {
				o.days = v.order.days
			}
			if s.kindFilter == "" {
				o.moments = v.order.moments
			}
		}
		if len(dirty) > 0 {
			added := false
			removed := make(map[string]bool)
			for rel := range dirty {
				if s.kindFilter != "" && !strings.HasPrefix(rel, s.kindFilter+"/") {
					continue
				}
				present := searchOrderHas(&v.order, rel)
				if skipDirtyLogShard(store.Dir, rel) {
					if present {
						removed[rel] = true
					}
					continue
				}
				if present {
					continue
				}
				d := rankedEntry(rel)
				if !willAddRanked(d, s.kindFilter, messages) {
					continue
				}
				if !added {
					if s.kindFilter == "" && messages {
						o.files = slices.Clone(o.files)
					}
					o.days = slices.Clone(o.days)
					o.moments = slices.Clone(o.moments)
					added = true
				}
				o.addRanked(d, s.kindFilter, messages)
			}
			if len(removed) != 0 {
				// Only the unfiltered order can still share its files with v.
				if !added && s.kindFilter == "" && messages {
					o.files = slices.Clone(o.files)
				}
				o.files = slices.DeleteFunc(o.files, func(d *dirEnt) bool { return removed[d.rel] })
			}
			if added {
				o.sortRanked()
			}
		}
		return o
	}
	return s.engine.rankedFilesContext(s.ctx, s.kindFilter, messages)
}

// cannotRank reports that no strict hit of an unread file can enter its
// bucket, and whether the file is a bodyless item. Kept hits only improve
// during a scan, so a file that is out now stays out.
func (s *tieredScan) cannotRank(d *dirEnt, st fileTime) (excluded, bodyless bool) {
	kind, entity := searchEntity(d.rel)
	layer := searchLayerOf(d.rel)
	b := s.buckets[bucketKey{kind, layer}]
	if b == nil {
		return false, false
	}
	// Until the page is full a pending handoff wants every text that is read,
	// also those of an entity that has all the hits it may keep.
	if len(b.hits) < s.limit && (b.counts[entity] < s.entityCap || s.req.handoff != nil) {
		return false, false
	}
	score, at, bodyless := s.scoreBound(d, st)
	if score <= 0 {
		return false, false
	}
	best := tieredHit{Hit: Hit{Path: d.rel}, entity: entity, Layer: layer, Recency: at, Score: score}
	return b.replacement(best, s.limit, s.entityCap) < 0, bodyless
}

// scoreBound is the highest score a file can reach and the date it ranks by.
// A zero bound means "read". Dates are useful only for the same bytes
// that supplied the postings. Scrubbing or hiding a field can replace a
// source date with mtime, so a restricted projection cannot use that hint.
func (s *tieredScan) scoreBound(d *dirEnt, st fileTime) (float64, time.Time, bool) {
	if !st.ok || d.kind() == KindRecording || s.scrubText != nil || s.alias != nil || s.req.dirty[d.rel] {
		return 0, time.Time{}, false
	}
	at := time.Unix(0, st.mod)
	weight := fieldWeight(d.rel, "", s.ws)
	bodyless := false
	if strings.HasSuffix(d.name, ".json") {
		weight = 4 // title/name, the maximum in fieldWeight
		if sourceItem(d.rel) {
			v := s.req.directory
			if v == nil || s.filter == nil || v.snap != s.filter.snap || len(s.skips) != 0 || v.snap.stamp(d.rel) != st {
				return 0, time.Time{}, false
			}
			hint, ok := v.hints[d.rel]
			if !ok || hint.stamp != st || hint.at.IsZero() || hint.checksum != hint.check(d.rel) {
				return 0, time.Time{}, false
			}
			at, bodyless = hint.at, hint.bodyless
		}
	}
	return weight * searchDecay(s.now, at), at, bodyless
}

// A write while candidates are being verified can invalidate an exclusion.
// The request can bypass directory reuse for an explicit fresh walk.
type forceSearchWalk struct{}

func allowDirectory(ctx context.Context) bool {
	return ctx == nil || ctx.Value(forceSearchWalk{}) == nil
}

// Hybrid and streaming rounds acquire their directories serially, before
// starting scan workers. Retain the first observation across all rounds so
// a later acquisition cannot hide a write that invalidated earlier work.
type directoryUseKey struct{}

type directoryUse struct {
	directory *searchDirectory
	revision  uint64
	changed   bool
	refreshed bool
}

func recordDirectoryUse(ctx context.Context, v *searchDirectory, revision uint64) {
	use, _ := ctx.Value(directoryUseKey{}).(*directoryUse)
	if use == nil {
		return
	}
	if use.directory == nil {
		use.directory, use.revision = v, revision
	} else if use.directory != v || use.revision != revision {
		use.changed = true
	}
}

func (u *directoryUse) stale(store *Store) bool {
	if u.directory == nil {
		return false
	}
	current, _, revision := store.verifiedDirectory(u.directory.snap)
	return u.changed || current != u.directory || revision != u.revision
}
