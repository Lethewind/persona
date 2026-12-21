package runtimereg

import (
	"os"
	"slices"
	"sort"

	"github.com/nwverse/persona/server/internal/osproc"
)

// CleanHostPIDs validates reported sibling host PIDs: positive, not the node
// itself, de-duplicated, capped at 16.
func CleanHostPIDs(pids []int, self int) []int {
	if len(pids) == 0 {
		return nil
	}
	out := make([]int, 0, min(len(pids), 16))
	for _, pid := range pids {
		if pid <= 1 || pid == self || slices.Contains(out, pid) {
			continue
		}
		out = append(out, pid)
		if len(out) >= 16 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IdentifyPIDs captures OS process start identities for reported sibling PIDs
// so an OS-recycled PID cannot match after the original host exits. Existing
// identities are reused while StillIs confirms the same process instance.
func IdentifyPIDs(pids []int, prev map[int]osproc.ProcIdentity, identify func(int) osproc.ProcIdentity, stillIs func(osproc.ProcIdentity, int) bool) map[int]osproc.ProcIdentity {
	if len(pids) == 0 {
		return nil
	}
	out := make(map[int]osproc.ProcIdentity, len(pids))
	for _, pid := range pids {
		if old, ok := prev[pid]; ok && old.Start != "" && stillIs(old, pid) {
			out[pid] = old
			continue
		}
		if id := identify(pid); id.Start != "" {
			out[pid] = id
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// PIDMatches reports whether pid still matches its captured identity, or is
// accepted without a captured identity.
func PIDMatches(pid int, procIDs map[int]osproc.ProcIdentity, stillIs func(osproc.ProcIdentity, int) bool) bool {
	if pid <= 1 {
		return false
	}
	if id, ok := procIDs[pid]; ok && id.Start != "" {
		return stillIs(id, pid)
	}
	return true
}

// CleanSessionPIDs validates a runtime's reported per-session worker PIDs
// (session_id -> pid) and inverts them into a 1:1 pid -> session_id map,
// dropping invalid, self, or colliding PIDs.
func CleanSessionPIDs(pids map[string]int, self int, validID func(string) bool) (byPID map[int]string, pidList []int) {
	if len(pids) == 0 {
		return nil, nil
	}
	sids := make([]string, 0, len(pids))
	for sid := range pids {
		sids = append(sids, sid)
	}
	sort.Strings(sids)
	byPID = make(map[int]string, min(len(sids), 256))
	collided := map[int]bool{}
	for _, sid := range sids {
		if sid == "" || !validID(sid) {
			continue
		}
		pid := pids[sid]
		if pid <= 1 || pid == self || collided[pid] {
			continue
		}
		if _, dup := byPID[pid]; dup {
			delete(byPID, pid)
			collided[pid] = true
			continue
		}
		byPID[pid] = sid
		if len(byPID) >= 256 {
			break
		}
	}
	if len(byPID) == 0 {
		return nil, nil
	}
	pidList = make([]int, 0, len(byPID))
	for pid := range byPID {
		pidList = append(pidList, pid)
	}
	return byPID, pidList
}

// DefaultSelfPID is the node process id used by the PID cleaners.
func DefaultSelfPID() int { return os.Getpid() }
