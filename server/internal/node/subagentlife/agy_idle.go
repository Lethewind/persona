// Antigravity ACP worker idle observation shares the node's process snapshots with the background-wait watch.
//
//persona:layer library
package subagentlife

import "time"

type agyIdleObservation struct {
	companion int
	at, since time.Time
}

// agyWorkerIdleSince shares the node's process snapshots. Any activity under a shared ACP worker
// resets the observation. The companion itself also does unrelated work, so its CPU is excluded.
func (w *Watch) WorkerIdleSince(companion, worker int, at time.Time, claudes func() []Claude) time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refreshLocked(at, claudes)
	last := w.agyIdle[worker]
	if last.companion == companion && last.at.Equal(w.at) {
		return last.since
	}
	current := agyIdleObservation{companion: companion, at: w.at}
	if agyWorkerQuiet(companion, worker, w.now, w.prev) {
		current.since = w.at.Add(-w.window)
		if last.companion == companion && last.at.Equal(current.since) && !last.since.IsZero() {
			current.since = last.since
		}
	}
	if w.agyIdle == nil {
		w.agyIdle = make(map[int]agyIdleObservation)
	}
	w.agyIdle[worker] = current
	return current.since
}

func agyWorkerQuiet(companion, worker int, now, prev map[int]ProcessRow) bool {
	if now[worker].ppid != companion || prev[worker].ppid != companion || now[worker].age < prev[worker].age {
		return false
	}
	current, previous := agyCommandProcesses(worker, now), agyCommandProcesses(worker, prev)
	if len(current) == 0 || len(current) != len(previous) {
		return false
	}
	for pid, proc := range current {
		prior, ok := previous[pid]
		if !ok || proc.cpu != prior.cpu || proc.age < prior.age || proc.ppid != prior.ppid || proc.args != prior.args {
			return false
		}
	}
	return true
}

func agyCommandProcesses(worker int, rows map[int]ProcessRow) map[int]ProcessRow {
	children := make(map[int][]int)
	for pid, row := range rows {
		children[row.ppid] = append(children[row.ppid], pid)
	}
	procs := make(map[int]ProcessRow)
	queue := children[worker]
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if _, seen := procs[pid]; seen || pid == worker {
			continue
		}
		procs[pid] = rows[pid]
		queue = append(queue, children[pid]...)
	}
	return procs
}
