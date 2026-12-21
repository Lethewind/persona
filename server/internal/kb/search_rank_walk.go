package kb

import (
	"cmp"
	"runtime"
	"slices"
	"strings"
)

// rankedFiles only needs directories that can contain kbSearchAllowed
// paths. Probe siblings together, sharing the regular walk's stat cache.
// Unlike the legacy walk it need not preserve a depth-first result order.
func (e *Engine) rankedFiles(kind string, messages bool) searchOrder {
	c := &e.find
	c.walkMu.Lock()
	defer c.walkMu.Unlock()
	c.walkGen++
	workers := min(8, runtime.GOMAXPROCS(0))
	var o searchOrder
	dirs := []*dirEnt{{}}
	for depth := 0; len(dirs) > 0; depth++ {
		listings := make([]*dirListing, len(dirs))
		paths := make([]string, len(dirs))
		each(len(dirs), workers, func(i int) {
			d := dirs[i]
			paths[i] = d.fullPath(e.Store.Dir)
			listings[i] = c.probeDir(paths[i], d.rel)
		})
		var next []*dirEnt
		for i, l := range listings {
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
		for dir, l := range c.dirs {
			if l.gen != c.walkGen {
				delete(c.dirs, dir)
				c.walked = false
			}
		}
	}
	slices.SortFunc(o.days, func(a, b *dirEnt) int {
		if a.name != b.name {
			return cmp.Compare(b.name, a.name)
		}
		return cmp.Compare(a.rel, b.rel)
	})
	return o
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
		return messages && root == KindChat && d.name == "messages"
	}
	return false
}
