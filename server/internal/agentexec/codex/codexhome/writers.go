package codexhome

import (
	"maps"
	"runtime"
	"slices"
)

// WriterSnapshot identifies the discovery used by one session list. The
// registry protects it with the same lock as the process and rollout maps.
type WriterSnapshot struct {
	scan       uint64
	incomplete bool
}

func (s WriterSnapshot) Incomplete(latest uint64, listed *WriterSnapshot) bool {
	return s.incomplete || s.scan != latest || listed != nil && *listed != s
}

type WriterScan = writerScan
type writerScan struct {
	scan                    uint64
	Holders, Endpoints      map[string]string
	CanQuit, Stdio, Desktop map[string]bool
	Procs                   map[string]int
	Homes                   []string
}

func NewWriterScan(seq uint64) WriterScan {
	return writerScan{scan: seq, Holders: map[string]string{}, Endpoints: map[string]string{}, CanQuit: map[string]bool{}, Stdio: map[string]bool{}, Desktop: map[string]bool{}, Procs: map[string]int{}}
}

// Observe counts even excluded homes, so they cannot be pruned while running.
func (w *writerScan) Observe(home string, blocked, desktop bool, endpoint string) {
	w.Procs[home]++
	if !slices.Contains(w.Homes, home) {
		w.Homes = append(w.Homes, home)
	}
	if blocked {
		return
	}
	if desktop {
		w.Desktop[home] = true
	}
	if endpoint == "stdio://" {
		w.Stdio[home] = true
	}
}

func (w writerScan) Hold(id, home, endpoint string, terminal bool) {
	if endpoint == "" {
		w.Holders[id] = "Codex"
	} else {
		w.Holders[id] = "app-server"
	}
	if shared := ResolvedEndpoint(home, endpoint, ControlEndpoint(home)); shared != "" {
		w.Endpoints[id] = shared
	}
	old, seen := w.CanQuit[id]
	w.CanQuit[id] = (!seen || old) && endpoint == "" && runtime.GOOS != "windows" && terminal
}

// Finish only accepts the latest discovery. Partial scans can retain evidence
// against takeover, never old endpoints, pane bindings or permission to quit.
func (w writerScan) Finish(latest uint64, complete bool, previous map[string]string, stdio, desktop map[string]bool, procs map[string]int) (WriterSnapshot, bool) {
	if latest != w.scan {
		return WriterSnapshot{}, false
	}
	if !complete {
		for id, holder := range previous {
			if w.Holders[id] == "" {
				w.Holders[id] = holder
			}
		}
		for id := range w.Holders {
			w.CanQuit[id] = false
		}
		maps.Copy(w.Stdio, stdio)
		maps.Copy(w.Desktop, desktop)
		for home, count := range procs {
			w.Procs[home] = max(count, w.Procs[home])
		}
	}
	return WriterSnapshot{scan: w.scan, incomplete: !complete}, true
}
