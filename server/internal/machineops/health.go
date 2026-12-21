package machineops

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/netdiag"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sysmon"
)

// HealthEvery is how long a sample may reuse the last machine health read.
const HealthEvery = 30 * time.Second

// healthWorkspaces is how many directories of the latest starts the disks are checked for.
const healthWorkspaces = 8

// healthMonitor caches the latest machine health read for the metrics loop and
// start refusals. Its concrete record stays unexported and is exposed through the
// HealthMonitor alias so the package adds no app-exported-record; Read/ReadDisk
// are exported injection seams for the node's white-box tests.
type healthMonitor struct {
	mu         sync.Mutex
	at         time.Time
	problems   []proto.MachineProblem
	disks      []proto.DiskSpace // the writable disks of the same read, for the hub's free-disk line
	workspaces []string          // the directories of the latest Agent starts, newest first
	// Read and ReadDisk read the system (sysmon.HealthDisks, sysmon.DiskProblem when nil); tests fake them.
	Read     func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace)
	ReadDisk func(dir, holds string) (proto.MachineProblem, bool)
}

// HealthMonitor is the construction alias for the unexported healthMonitor record.
type HealthMonitor = healthMonitor

// Readers returns the effective system readers, defaulting to the sysmon implementations.
func (h *HealthMonitor) Readers() (func([]sysmon.HealthPath) ([]proto.MachineProblem, []proto.DiskSpace), func(string, string) (proto.MachineProblem, bool)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	read, readDisk := h.Read, h.ReadDisk
	if read == nil {
		read = sysmon.HealthDisks
	}
	if readDisk == nil {
		readDisk = sysmon.DiskProblem
	}
	return read, readDisk
}

// HealthPaths are the directories whose disks matter, the most important first:
// Persona's runtime directory, the latest start directories, home, temp and, on
// Linux, the root filesystem.
func (h *HealthMonitor) Paths(home, data string) []sysmon.HealthPath {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if data == "" && home != "" {
		data = filepath.Join(home, ".persona")
	}
	h.mu.Lock()
	workspaces := slices.Clone(h.workspaces)
	h.mu.Unlock()
	return netdiag.HealthPaths(home, data, workspaces)
}

// Problems returns the health for the sample taken at now: read again when older than HealthEvery.
func (h *HealthMonitor) Problems(now time.Time, home, data string, logf func(string, ...any)) []proto.MachineProblem {
	h.mu.Lock()
	if !h.at.IsZero() && now.Sub(h.at) < HealthEvery {
		p := h.problems
		h.mu.Unlock()
		return p
	}
	h.mu.Unlock()
	return h.Refresh(now, home, data, logf)
}

// Disks are the writable disks the latest health read saw, with their free space.
func (h *HealthMonitor) Disks() []proto.DiskSpace {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.disks
}

// Refresh reads the health now, keeps it for the samples, and logs what appeared, changed or went away.
func (h *HealthMonitor) Refresh(now time.Time, home, data string, logf func(string, ...any)) []proto.MachineProblem {
	read, _ := h.Readers()
	got, disks := read(h.Paths(home, data))
	h.mu.Lock()
	before := h.problems
	h.problems, h.disks, h.at = got, disks, now
	h.mu.Unlock()
	for _, line := range netdiag.HealthChanges(before, got) {
		logf("%s", line)
	}
	return got
}

// NoteWorkspace puts dir first among the directories whose disk is checked.
func (h *HealthMonitor) NoteWorkspace(dir string) {
	if dir == "" {
		return
	}
	dir = filepath.Clean(dir)
	h.mu.Lock()
	defer h.mu.Unlock()
	ws := slices.DeleteFunc(h.workspaces, func(d string) bool { return d == dir })
	ws = append([]string{dir}, ws...)
	h.workspaces = ws[:min(len(ws), healthWorkspaces)]
}

// WorkspaceDirs returns the remembered start directories (test/inspection seam).
func (h *HealthMonitor) WorkspaceDirs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.workspaces)
}

// HealthChanges reports the health-log lines for problems that appeared, changed or went away.
func HealthChanges(before, after []proto.MachineProblem) []string {
	return netdiag.HealthChanges(before, after)
}

// HealthLine renders one health problem for the log.
func HealthLine(p proto.MachineProblem) string { return netdiag.HealthLine(p) }

// StartBlocking reports the critical problem that would break an Agent start in
// cwd, if any: a critical problem from the latest read, or a critical full disk
// under cwd itself. A relative cwd is ignored.
func (h *HealthMonitor) StartBlocking(ctx context.Context, cwd string, now time.Time, home, data string, logf func(string, ...any)) *proto.MachineProblem {
	if cwd != "" && !filepath.IsAbs(cwd) {
		cwd = "" // a launcher's own default directory: the home directory's disk speaks for it
	}
	h.NoteWorkspace(cwd)
	problems := h.Refresh(now, home, data, logf)
	for i := range problems {
		if problems[i].RefusesStarts() {
			p := problems[i]
			return &p
		}
	}
	if cwd != "" {
		_, readDisk := h.Readers()
		if p, ok := readDisk(cwd, proto.DiskHoldsWorkspace); ok && p.Severity == proto.ProblemCritical {
			return &p
		}
	}
	return nil
}
