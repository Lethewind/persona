package kb

import (
	"cmp"
	"context"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
)

// rankedWalk is the order the last ranked walk gave, with the listings it was read from. An entry added, removed or
// renamed anywhere in the tree changes one of those directories, so while they all hold the order does too: a search
// needs one stat of each and neither gathers the files nor sorts the message days again. The listings are all charged
// to the cache; dropRankedLocked lets go of the order before one of them goes.
type rankedWalk struct {
	root, kind string
	messages   bool
	dirs       []*dirListing
	order      searchOrder
	bytes      int64
}

func (w *rankedWalk) held() int64 {
	if w == nil {
		return 0
	}
	return w.bytes
}

// currentRankedLocked returns the kept order if it answers this walk and none of its directories changed, and leaves
// the cache as that walk would. It stops at the first change: the walk takes the directories found unchanged by then
// as they are, so that few of them cost another stat. walkMu is held and the walk has begun.
func (c *findCache) currentRankedLocked(ctx context.Context, root, kind string, messages bool, workers int) (searchOrder, bool) {
	w := c.ranked
	if w == nil || w.root != root || w.kind != kind || w.messages != messages {
		return searchOrder{}, false
	}
	var changed atomic.Bool
	each(len(w.dirs), workers, func(i int) {
		if changed.Load() {
			return
		}
		if ctx.Err() != nil {
			changed.Store(true)
			return
		}
		l := w.dirs[i]
		if l.failed {
			changed.Store(true)
			return
		}
		if st := statFile(l.stat.path); !st.ok || st.mod != l.stat.mod || st.size != l.stat.size {
			changed.Store(true)
			return
		}
		l.checked = c.walkGen
	})
	if changed.Load() {
		return searchOrder{}, false
	}
	for _, l := range w.dirs {
		l.gen = c.walkGen
	}
	// Find lists directories this walk does not visit. Every one of w's is cached, so more than those means some.
	if kind == "" && messages && len(c.dirs) > len(w.dirs) {
		c.pruneDirsLocked(c.walkGen)
	}
	return w.order, true
}

// keepRankedLocked keeps a finished walk's order in place of the last one if every listing it points into is charged
// to the cache and the order fits in the budget next to them. The order kept has no spare capacity, so a caller that
// appends to it gets its own array.
func (c *findCache) keepRankedLocked(w *rankedWalk) {
	if c.incomplete {
		return
	}
	for _, l := range w.dirs {
		if l.failed {
			return
		}
	}
	c.dropRankedLocked()
	o := &w.order
	w.bytes = findWalkFixedBytes + int64(len(w.kind)) + 8*int64(cap(w.dirs)+cap(o.files)+cap(o.days)+cap(o.moments))
	need := c.dirBytes + c.walkBytes + w.bytes
	if need > c.dirsLimit() || c.dirCharge.reserve(cacheDirs, need) < need {
		c.dirCharge.reserve(cacheDirs, c.dirBytes+c.walkBytes)
		return
	}
	o.files, o.days, o.moments = slices.Clip(o.files), slices.Clip(o.days), slices.Clip(o.moments)
	for _, l := range w.dirs {
		l.ranked = true
	}
	c.ranked = w
	c.walkBytes += w.bytes
}

// dropRankedLocked lets go of the kept order and its share of walkBytes. The caller settles the charge.
func (c *findCache) dropRankedLocked() {
	w := c.ranked
	if w == nil {
		return
	}
	for _, l := range w.dirs {
		l.ranked = false
	}
	c.ranked = nil
	c.walkBytes -= w.bytes
}

// rankedFiles only needs directories that can contain kbSearchAllowed
// paths. Probe siblings together, sharing the regular walk's stat cache.
// Unlike the legacy walk it need not preserve a depth-first result order.
func (e *Engine) rankedFiles(kind string, messages bool) searchOrder {
	return e.rankedFilesContext(context.Background(), kind, messages)
}

// rankedFilesContext is rankedFiles with cancellation between directory probes. The shared walk lock is held only
// by this walk; a canceled probe releases it at the current depth instead of finishing the whole tree. The order may
// be shared with other searches: callers only read it.
func (e *Engine) rankedFilesContext(ctx context.Context, kind string, messages bool) searchOrder {
	var o searchOrder
	c := &e.find
	if !lockMutexContext(ctx, &c.walkMu) {
		return o
	}
	defer c.walkMu.Unlock()
	c.beginWalkLocked()
	workers := min(8, runtime.GOMAXPROCS(0))
	root := e.Store.Dir
	if kept, ok := c.currentRankedLocked(ctx, root, kind, messages, workers); ok {
		return kept
	}
	var visited []*dirListing
	dirs := []*dirEnt{{}}
	for depth := 0; len(dirs) > 0; depth++ {
		if ctx.Err() != nil {
			return o
		}
		listings := make([]*dirListing, len(dirs))
		paths := make([]string, len(dirs))
		each(len(dirs), workers, func(i int) {
			if ctx.Err() != nil {
				return
			}
			d := dirs[i]
			paths[i] = d.fullPath(root)
			if l := c.dirs[paths[i]]; l != nil && !l.failed && l.checked == c.walkGen {
				listings[i] = l
				return
			}
			listings[i] = e.probeDir(paths[i], d.rel)
		})
		if ctx.Err() != nil {
			return o
		}
		var next []*dirEnt
		visited = append(visited, listings...)
		for i, l := range listings {
			if l.failed {
				searchStatsFromContext(ctx).noteInterrupted()
				c.incomplete = true
				c.removeDirLocked(paths[i])
				c.dropRankedLocked()
				c.dropWalkLocked()
				c.dirCharge.reserve(cacheDirs, c.dirBytes)
				return searchOrder{}
			}
			if c.keepDir(paths[i], l) {
				c.walked = false
			}
			for j := range l.ents {
				d := &l.ents[j]
				switch {
				case d.dir:
					if searchSubdir(d, depth, kind, messages) {
						next = append(next, d)
					}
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
		}
		dirs = next
	}
	// A mixed walk with messages visits all searchable directories. A
	// scoped walk must not evict the unrelated kinds it did not visit.
	if kind == "" && messages {
		if c.pruneDirsLocked(c.walkGen) {
			c.walked = false
		}
	}
	slices.SortFunc(o.days, func(a, b *dirEnt) int {
		if a.name != b.name {
			return cmp.Compare(b.name, a.name)
		}
		return cmp.Compare(a.rel, b.rel)
	})
	w := &rankedWalk{root: root, kind: kind, messages: messages, dirs: visited, order: o}
	c.keepRankedLocked(w)
	return w.order
}

func searchSubdir(d *dirEnt, depth int, kind string, messages bool) bool {
	if strings.HasPrefix(d.name, ".") || d.name == "attachments" {
		return false
	}
	root, _, _ := strings.Cut(d.rel, "/")
	switch depth {
	case 0:
		if kind != "" && root != kind {
			return false
		}
		switch root {
		case KindDoc, KindMeeting, KindEvent, KindProject, KindTopic, KindPerson, KindChat, KindRecording, "moments":
			return true
		}
	case 1:
		switch root {
		case KindProject, KindTopic, KindPerson, KindChat, KindRecording:
			return true
		case "moments":
			return d.name == "posts"
		}
	case 2:
		return (messages && root == KindChat && d.name == "messages") ||
			(root == KindProject && d.name == projectLogArchiveDir)
	}
	return false
}
