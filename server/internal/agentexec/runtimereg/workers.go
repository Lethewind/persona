package runtimereg

import (
	"github.com/nwverse/persona/server/internal/osproc"
)

// ParentOf reports the parent process id of pid; the node supplies procinfo.Parent.
type ParentOf func(pid int) (int, error)

// StrictDescendant reports whether pid is a descendant of ancestor in the
// process tree. The node supplies its process-tree walker.
type StrictDescendant func(pid, ancestor int, parent ParentOf) bool

// WorkerAlive reports whether a retained closed worker is still an alive,
// correctly-attributed OS process. Captured start identities defeat PID reuse;
// without them the process tree must still chain to the runtime.
func WorkerAlive(wpid, runtimePID int, procID, runtimeProcID osproc.ProcIdentity, parent ParentOf, descendant StrictDescendant) bool {
	if wpid <= 0 || runtimePID <= 0 {
		return false
	}
	if procID.Start != "" {
		return procID.StillIs(wpid)
	}
	if runtimeProcID.Start != "" && !runtimeProcID.StillIs(runtimePID) {
		return false
	}
	return descendant(wpid, runtimePID, parent)
}

// SameRuntime reports whether a closed worker ran under the runtime identified
// by runtimePID/runtimeProcID.
func SameRuntime(runtimePID int, runtimeProcID osproc.ProcIdentity, closedRuntimePID int, closedRuntimeProcID osproc.ProcIdentity) bool {
	if closedRuntimePID <= 0 || closedRuntimePID != runtimePID {
		return false
	}
	return closedRuntimeProcID.Start == "" || runtimeProcID.Start == "" || closedRuntimeProcID == runtimeProcID
}
