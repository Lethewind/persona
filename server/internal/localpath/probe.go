package localpath

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// A discovered Claude or Antigravity directory can sit on an offline mount or
// trigger a macOS folder-permission prompt whose open(2)/stat(2) never returns.
// Keep at most one probe per directory and bound blocked workers globally.
var dirProbeSlots = make(chan struct{}, 16)

const (
	dirProbeWait = 100 * time.Millisecond
	ListWait     = 300 * time.Millisecond
)

type dirProbeRun struct {
	done    chan struct{}
	started time.Time
	real    string
	ok      bool
}

type Probes struct {
	mu        sync.Mutex
	runs      map[string]*dirProbeRun
	probeWait time.Duration               // 0 uses dirProbeWait
	listWait  time.Duration               // 0 uses ListWait
	eval      func(string) (string, bool) // nil uses the caller's; tests only (SetEval)
}

func (i *Probes) ListBudget() time.Duration {
	if i == nil {
		return ListWait
	}
	i.mu.Lock()
	d := i.listWait
	i.mu.Unlock()
	if d > 0 {
		return d
	}
	return ListWait
}

func ProbeDirectory(dir string) (string, bool) {
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return "", false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", false
	}
	return real, true
}

// Readable verifies that dir is an accessible directory and resolves its physical path
// within deadline. Once a probe overruns its wait budget, later calls skip dir immediately
// without spawning additional blocked workers until the in-flight probe completes.
func (i *Probes) Readable(dir string, deadline time.Time, eval func(string) (string, bool)) (string, bool) {
	if dir == "" {
		return "", false
	}
	// The path as given, not filepath.Clean: Clean drops ".." lexically, before EvalSymlinks would follow a symlink
	// in front of it, and it drops a missing component that makes the path unusable ("gone/..").
	key := dir
	if i == nil {
		return eval(key)
	}
	i.mu.Lock()
	if i.eval != nil {
		eval = i.eval
	}
	if i.runs == nil {
		i.runs = make(map[string]*dirProbeRun)
	}
	probeWait := i.probeWait
	if probeWait <= 0 {
		probeWait = dirProbeWait
	}
	run := i.runs[key]
	if run != nil && time.Since(run.started) >= probeWait {
		i.mu.Unlock()
		return "", false
	}
	if run == nil {
		select {
		case dirProbeSlots <- struct{}{}:
		default:
			i.mu.Unlock()
			return "", false
		}

		run = &dirProbeRun{done: make(chan struct{}), started: time.Now()}
		i.runs[key] = run
		go func() {
			var real string
			var ok bool
			defer func() {
				<-dirProbeSlots
				i.mu.Lock()
				run.real = real
				run.ok = ok
				if i.runs[key] == run {
					delete(i.runs, key)
				}
				close(run.done)
				i.mu.Unlock()
			}()
			real, ok = eval(key)
		}()
	}
	i.mu.Unlock()

	if !WaitWithin(run.done, run.started, deadline, probeWait) {
		return "", false
	}
	return run.real, run.ok
}

// SetBudget sets the wait limits for one directory and a full listing.
func (i *Probes) SetBudget(single, list time.Duration) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.probeWait, i.listWait = single, list
}

// SetEval replaces how these probes read a directory, for tests; other Probes are unaffected.
func (i *Probes) SetEval(eval func(string) (string, bool)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.eval = eval
}

// Wait waits for the probes still in flight.
func (i *Probes) Wait() {
	i.mu.Lock()
	var waits []chan struct{}
	for _, run := range i.runs {
		waits = append(waits, run.done)
	}
	i.mu.Unlock()
	for _, done := range waits {
		<-done
	}
}

func WaitWithin(done <-chan struct{}, started, deadline time.Time, scanWait time.Duration) bool {
	now := time.Now()
	wait := min(scanWait-now.Sub(started), deadline.Sub(now))
	if wait <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}
