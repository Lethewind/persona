package codexhierarchy

import (
	"path/filepath"
	"sync"
	"time"
)

const (
	projectCacheTTL   = 30 * time.Second
	projectCacheLimit = 512
	projectProbeWait  = 500 * time.Millisecond
)

var projectSlots = make(chan struct{}, 8)

type projectCacheEntry struct {
	root string
	at   time.Time
}

type projectRun struct {
	done    chan struct{}
	started time.Time
	real    string
	root    string
	ok      bool
}

// ProjectRoots caches repository-root resolution and single-flights slow probes.
// One instance belongs to a node; its lock and maps are private. The resolve
// function applies the caller's real-path and git policy.
type ProjectRoots struct {
	mu        sync.Mutex
	entries   map[string]projectCacheEntry
	rawToReal map[string]string
	pending   map[string]*projectRun
	probeWait time.Duration // 0 uses projectProbeWait
	resolve   func(clean string) (string, string)
}

var (
	defaultRoots     *ProjectRoots
	defaultRootsOnce sync.Once
)

// SharedProjectRoots returns the process-wide cache used by node connections.
// All nodes resolve real paths and git through the same local rules, so sharing
// preserves the former package-level cache across reconnects.
func SharedProjectRoots(resolve func(clean string) (string, string)) *ProjectRoots {
	defaultRootsOnce.Do(func() { defaultRoots = newProjectRoots(resolve) })
	return defaultRoots
}

// NewProjectRoots starts an empty root cache backed by resolve.
func newProjectRoots(resolve func(clean string) (string, string)) *ProjectRoots {
	return &ProjectRoots{
		entries:   make(map[string]projectCacheEntry),
		rawToReal: make(map[string]string),
		pending:   make(map[string]*projectRun),
		resolve:   resolve,
	}
}

// Resolve returns the repository root for cwd, using cache for this pass and
// the shared TTL cache across passes. A blocked directory falls back to its
// cleaned path after one bounded wait; a busy worker slot does not wait.
func (p *ProjectRoots) Resolve(cwd string, cache map[string]string) string {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return ""
	}
	clean := filepath.Clean(cwd)
	if root, ok := cache[clean]; ok {
		return root
	}
	p.mu.Lock()
	if real, ok := p.rawToReal[clean]; ok {
		if entry, cached := p.entries[real]; cached && time.Since(entry.at) < projectCacheTTL {
			p.mu.Unlock()
			cache[clean] = entry.root
			cache[real] = entry.root
			return entry.root
		}
	}
	if entry, cached := p.entries[clean]; cached && time.Since(entry.at) < projectCacheTTL {
		p.mu.Unlock()
		cache[clean] = entry.root
		return entry.root
	}
	probeWait := p.probeWait
	if probeWait <= 0 {
		probeWait = projectProbeWait
	}
	run := p.pending[clean]
	if run != nil && time.Since(run.started) >= probeWait {
		p.mu.Unlock()
		return clean
	}
	if run == nil {
		select {
		case projectSlots <- struct{}{}:
		default:
			p.mu.Unlock()
			return clean
		}
		resolve := p.resolve
		run = &projectRun{done: make(chan struct{}), started: time.Now()}
		p.pending[clean] = run
		go func() {
			var real, root string
			var ok bool
			defer func() {
				<-projectSlots
				p.mu.Lock()
				if ok {
					// Failures use the same short TTL: a later git init or restored directory
					// must become visible without restarting the node.
					if len(p.entries) >= projectCacheLimit {
						clear(p.entries)
						clear(p.rawToReal)
					}
					p.rawToReal[clean] = real
					p.entries[real] = projectCacheEntry{root: root, at: time.Now()}
					run.real, run.root, run.ok = real, root, true
				}
				if p.pending[clean] == run {
					delete(p.pending, clean)
				}
				close(run.done)
				p.mu.Unlock()
			}()
			real, root = resolve(clean)
			ok = true
		}()
	}
	p.mu.Unlock()

	remain := probeWait - time.Since(run.started)
	if remain <= 0 {
		select {
		case <-run.done:
			if run.ok {
				cache[clean] = run.root
				cache[run.real] = run.root
				return run.root
			}
		default:
		}
		return clean
	}
	timer := time.NewTimer(remain)
	defer timer.Stop()
	select {
	case <-run.done:
		if run.ok {
			cache[clean] = run.root
			cache[run.real] = run.root
			return run.root
		}
		return clean
	case <-timer.C:
		return clean
	}
}
