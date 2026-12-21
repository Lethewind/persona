// Package memguard keeps a long-running Persona process inside the memory its container gives it, and leaves evidence
// behind when the process grows anyway (docs/operations/profiling.md "Memory guard").
//
// Start does two things. It sets the Go runtime's soft memory limit from the cgroup's memory limit when the
// environment sets none, the way extmgr gives every extension a GOMEMLIMIT (extension_resources.go): a growing heap
// turns into garbage-collection work before the kernel's OOM killer has to choose, and the process no longer takes its
// extensions down first. And it watches the process's memory once a minute: past a threshold it writes a heap profile
// and its goroutines' stacks to a local directory, at most once per cooldown, keeping the newest few. Nothing listens on
// a port, and the files hold function names, source lines and counts, no data the process handles.
//
//persona:layer library
package memguard

import (
	"context"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// The environment variables that tune the guard; each takes a non-negative integer, and 0 turns its part off.
// GOMEMLIMIT, when set, wins over all of them: the runtime has applied it already.
const (
	// EnvMemoryMB sets the soft memory limit in MiB instead of a share of the cgroup's limit.
	EnvMemoryMB = "PERSONA_MANAGER_MEMORY_MB"
	// EnvMemoryPercent is the share of the cgroup's memory limit the soft limit takes (1-95, default 60).
	EnvMemoryPercent = "PERSONA_MANAGER_MEMORY_PERCENT"
	// EnvSharedExtensions counts extension processes sharing this cgroup.
	EnvSharedExtensions = "PERSONA_MANAGER_SHARED_EXTENSIONS"
	// EnvSnapshotMB is the memory in use, in MiB, past which the guard writes a snapshot (default 75% of the soft
	// limit, or half the cgroup's limit when there is no soft limit).
	EnvSnapshotMB = "PERSONA_MANAGER_SNAPSHOT_MB"
)

const (
	mib               = 1 << 20
	defaultPercent    = 60
	maxPercent        = 95
	minSoftLimit      = 256 * mib
	cgroupFile        = "/proc/self/cgroup"
	cgroupRoot        = "/sys/fs/cgroup"
	noLimitDescriptor = "none"
)

// Start sets the soft memory limit and starts watching until ctx ends; role names the process in the snapshot files
// ("assistant"), dir is where they go (created when the first one is written). logf gets one line saying what was set
// and why, and one line per snapshot.
func Start(ctx context.Context, role, dir string, logf func(string, ...any)) {
	self, _ := os.ReadFile(cgroupFile)
	cgroup, _ := cgroupMemoryLimit(cgroupRoot, self, os.ReadFile)
	limit, why := softLimit(os.LookupEnv, cgroup, logf)
	if limit > 0 {
		debug.SetMemoryLimit(limit)
		if gc := sharedGC(os.LookupEnv, why); gc > 0 {
			debug.SetGCPercent(gc)
			logf("memguard: shared cgroup, GC target %d%%", gc)
		}
	}
	if current := debug.SetMemoryLimit(-1); current != math.MaxInt64 {
		limit = current
	}
	threshold, from := snapshotThreshold(os.LookupEnv, limit, cgroup, logf)
	logf("memguard: soft memory limit %s (%s; cgroup limit %s); snapshots past %s (%s)",
		sizeText(limit), why, sizeText(cgroup), sizeText(threshold), from)
	if threshold > 0 && dir != "" {
		go newWatcher(role, dir, threshold, logf).run(ctx)
	}
}

// softLimit is the soft memory limit to set, in bytes, and why; 0 sets none. cgroup is the cgroup's memory limit in
// bytes, 0 when there is none.
func softLimit(lookupEnv func(string) (string, bool), cgroup int64, logf func(string, ...any)) (int64, string) {
	if v, ok := lookupEnv("GOMEMLIMIT"); ok && strings.TrimSpace(v) != "" {
		return 0, "GOMEMLIMIT is set"
	}
	if mb, ok := envNumber(lookupEnv, EnvMemoryMB, math.MaxInt64/mib, logf); ok {
		if mb == 0 {
			return 0, EnvMemoryMB + "=0 turns it off"
		}
		return mb * mib, EnvMemoryMB
	}
	if cgroup <= 0 {
		return 0, "no cgroup memory limit"
	}
	percent, set := envNumber(lookupEnv, EnvMemoryPercent, maxPercent, logf)
	if !set {
		percent = defaultPercent
		if peers, ok := envNumber(lookupEnv, EnvSharedExtensions, math.MaxInt32, logf); ok && peers >= 2 {
			// Give the manager two shares and each peer one, bounded by
			// the same minimum usable heap as explicit percentages.
			percent = max(1, 200/(2+peers))
			return percentLimit(cgroup, percent), sharedDefault
		}
	}
	if percent == 0 {
		return 0, EnvMemoryPercent + "=0 turns it off"
	}
	return percentLimit(cgroup, percent), strconv.FormatInt(percent, 10) + "% of the cgroup limit"
}

const sharedDefault = "shared cgroup default"

func sharedGC(lookup func(string) (string, bool), policy string) int {
	if _, set := lookup("GOGC"); !set && policy == sharedDefault {
		return 50
	}
	return 0
}

func percentLimit(cgroup, percent int64) int64 {
	// A small container still gets a usable limit, never above 90% of the cgroup's.
	return max(cgroup/100*percent, min(minSoftLimit, cgroup/10*9))
}

// snapshotThreshold is the memory in use, in bytes, past which a snapshot is written, and why; 0 writes none. soft is
// the soft memory limit in force (0: none), cgroup the cgroup's limit (0: none).
func snapshotThreshold(lookupEnv func(string) (string, bool), soft, cgroup int64, logf func(string, ...any)) (int64, string) {
	if mb, ok := envNumber(lookupEnv, EnvSnapshotMB, math.MaxInt64/mib, logf); ok {
		if mb == 0 {
			return 0, EnvSnapshotMB + "=0 turns them off"
		}
		return mb * mib, EnvSnapshotMB
	}
	switch {
	case soft > 0:
		return soft / 4 * 3, "75% of the soft limit"
	case cgroup > 0:
		return cgroup / 2, "half the cgroup limit"
	}
	return 0, "no limit to measure against"
}

// envNumber is name's value as an integer in 0..most; false when it is unset, empty or invalid (logged).
func envNumber(lookupEnv func(string) (string, bool), name string, most int64, logf func(string, ...any)) (int64, bool) {
	raw, ok := lookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || v < 0 || v > most {
		logf("memguard: ignoring %s=%q (want an integer from 0 to %d)", name, raw, most)
		return 0, false
	}
	return v, true
}

// sizeText is n bytes in MiB for a log line, "none" for 0.
func sizeText(n int64) string {
	if n <= 0 {
		return noLimitDescriptor
	}
	return strconv.FormatInt(n/mib, 10) + " MiB"
}
