package node

import "github.com/nwverse/persona/server/internal/node/codexrewrite"

// Only file names of the selected processes are retained. A failed scan cannot
// establish the absence of a writer, even when some descriptors were readable.
func scanOpenRollouts(processes []codexProcess) (map[int][]string, bool) {
	pids := make([]int, 0, len(processes))
	for _, p := range processes {
		if p.pid > 0 {
			pids = append(pids, p.pid)
		}
	}
	return codexrewrite.ScanOpenRollouts(pids, func() (map[int][]string, bool) { return scanOpenRolloutsOS(processes) })
}

func (n *Node) writersIncomplete(pass *codexListPass) bool {
	if n.codices == nil {
		return false
	}
	r := n.codices
	r.mu.Lock()
	defer r.mu.Unlock()
	if pass == nil {
		return r.writers.Incomplete(r.writerScan, nil)
	}
	return r.writers.Incomplete(r.writerScan, pass.writers)
}
