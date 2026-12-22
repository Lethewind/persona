package memguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// cgroupTree is a fake cgroup tree: path to contents.
type cgroupTree map[string]string

func (f cgroupTree) read(name string) ([]byte, error) {
	if v, ok := f[filepath.ToSlash(name)]; ok {
		return []byte(v), nil
	}
	return nil, fs.ErrNotExist
}

// env is a fake environment.
type env map[string]string

func (e env) lookup(name string) (string, bool) {
	v, ok := e[name]
	return v, ok
}

// logs collects log lines.
type logs []string

func (l *logs) logf(format string, args ...any) { *l = append(*l, fmt.Sprintf(format, args...)) }

func TestCgroupMemoryLimit(t *testing.T) {
	for _, c := range []struct {
		name  string
		self  string
		files cgroupTree
		want  int64
		found bool
	}{
		{"v2 container namespace reads the root", "0::/\n", cgroupTree{"/cg/memory.max": "2147483648\n"}, 2 << 30, true},
		{"v2 nested takes the tightest on the way up", "0::/a/b\n", cgroupTree{
			"/cg/memory.max": "max", "/cg/a/memory.max": "1073741824", "/cg/a/b/memory.max": "max\n",
		}, 1 << 30, true},
		{"v2 child tighter than parent", "0::/a/b", cgroupTree{"/cg/a/memory.max": "1073741824", "/cg/a/b/memory.max": "536870912"}, 512 << 20, true},
		{"v2 parent tighter than finite child", "0::/a/b", cgroupTree{
			"/cg/memory.max": "max", "/cg/a/memory.max": "512", "/cg/a/b/memory.max": "1024",
		}, 512, true},
		{"v2 finite child under unlimited root", "0::/a", cgroupTree{
			"/cg/memory.max": "max", "/cg/a/memory.max": "4096",
		}, 4096, true},
		{"v2 skip missing zero and sentinel limits", "0::/a/b/c", cgroupTree{
			"/cg/memory.max": "1024", "/cg/a/memory.max": "0", "/cg/a/b/memory.max": "1152921504606846976",
		}, 1024, true},
		{"v2 all files missing", "0::/a/b", nil, 0, false},
		{"v1 nested parent tighter than child", "4:memory:/a/b", cgroupTree{
			"/cg/memory/a/memory.limit_in_bytes": "1024", "/cg/memory/a/b/memory.limit_in_bytes": "2048",
		}, 1024, true},
		{"hybrid prefers v1 even when v2 is tighter", "0::/a\n4:memory:/b", cgroupTree{
			"/cg/a/memory.max": "512", "/cg/memory/b/memory.limit_in_bytes": "1024",
		}, 1024, true},
		{"reject parent traversal", "0::/a/../b", cgroupTree{"/cg/b/memory.max": "512", "/cg/memory.max": "1024"}, 0, false},
		{"reject v1 escape", "4:memory:/../../a", cgroupTree{"/cg/memory/memory.limit_in_bytes": "1024"}, 0, false},
		{"v2 no limit anywhere", "0::/a", cgroupTree{"/cg/a/memory.max": "max", "/cg/memory.max": "max"}, 0, false},
		{"v1 memory controller", "5:cpu,cpuacct:/x\n4:memory:/docker/abc\n0::/", cgroupTree{
			"/cg/memory/memory.limit_in_bytes":            "805306368",
			"/cg/memory/docker/abc/memory.limit_in_bytes": "9223372036854771712",
			"/cg/memory.max":                              "1073741824",
		}, 768 << 20, true},
		{"v1 unlimited", "4:memory:/", cgroupTree{"/cg/memory/memory.limit_in_bytes": "9223372036854771712"}, 0, false},
		{"nonsense and zero are no limit", "0::/a", cgroupTree{"/cg/a/memory.max": "lots", "/cg/memory.max": "0"}, 0, false},
		{"no cgroup file (macOS)", "", cgroupTree{"/cg/memory.max": "1073741824"}, 0, false},
		{"relative path", "0::a", cgroupTree{"/cg/memory.max": "1073741824"}, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, found := CgroupMemoryLimit("/cg", []byte(c.self), c.files.read)
			if got != c.want || found != c.found {
				t.Fatalf("got %d %v, want %d %v", got, found, c.want, c.found)
			}
		})
	}
}

func TestSoftLimit(t *testing.T) {
	const gib = int64(1) << 30
	for _, c := range []struct {
		name    string
		env     env
		cgroup  int64
		want    int64
		why     string
		ignored bool
	}{
		{"GOMEMLIMIT wins", env{"GOMEMLIMIT": "900MiB", EnvMemoryMB: "100"}, 2 * gib, 0, "GOMEMLIMIT is set", false},
		{"explicit MiB without a cgroup", env{EnvMemoryMB: "1500"}, 0, 1500 * mib, EnvMemoryMB, false},
		{"explicit zero turns it off", env{EnvMemoryMB: "0"}, 2 * gib, 0, EnvMemoryMB + "=0 turns it off", false},
		{"no cgroup, nothing set", env{}, 0, 0, "no cgroup memory limit", false},
		{"default 60% of the cgroup", env{}, 2 * gib, 2 * gib / 100 * 60, "60% of the cgroup limit", false},
		{"percent override", env{EnvMemoryPercent: "80"}, 2 * gib, 2 * gib / 100 * 80, "80% of the cgroup limit", false},
		{"percent zero turns it off", env{EnvMemoryPercent: "0"}, 2 * gib, 0, EnvMemoryPercent + "=0 turns it off", false},
		{"percent above the most is ignored", env{EnvMemoryPercent: "99"}, 2 * gib, 2 * gib / 100 * 60, "60% of the cgroup limit", true},
		{"invalid MiB is ignored", env{EnvMemoryMB: "-3"}, 2 * gib, 2 * gib / 100 * 60, "60% of the cgroup limit", true},
		{"a small container keeps the floor", env{}, 300 * mib, minSoftLimit, "60% of the cgroup limit", false},
		{"a tiny container stays under 90%", env{}, 200 * mib, 200 * mib / 10 * 9, "60% of the cgroup limit", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var l logs
			got, why := softLimit(c.env.lookup, c.cgroup, l.logf)
			if got != c.want || why != c.why {
				t.Fatalf("got %d (%s), want %d (%s)", got, why, c.want, c.why)
			}
			if c.ignored != (len(l) == 1 && strings.Contains(l[0], "ignoring")) {
				t.Fatalf("logs %q, want an ignored value logged: %v", l, c.ignored)
			}
		})
	}
}

func TestSnapshotThreshold(t *testing.T) {
	for _, c := range []struct {
		name         string
		env          env
		soft, cgroup int64
		want         int64
	}{
		{"75% of the soft limit", env{}, 1000 * mib, 2000 * mib, 750 * mib},
		{"half the cgroup without a soft limit", env{}, 0, 2000 * mib, 1000 * mib},
		{"explicit MiB", env{EnvSnapshotMB: "640"}, 1000 * mib, 0, 640 * mib},
		{"explicit zero turns snapshots off", env{EnvSnapshotMB: "0"}, 1000 * mib, 2000 * mib, 0},
		{"nothing to measure against", env{}, 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var l logs
			if got, _ := snapshotThreshold(c.env.lookup, c.soft, c.cgroup, l.logf); got != c.want {
				t.Fatalf("got %d, want %d", got, c.want)
			}
		})
	}
}

// snapshots lists dir's file names, sorted.
func snapshots(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

// Below the threshold nothing is written; past it a heap profile and the goroutines' stacks are (readable by the user
// alone, in a directory of the user's own) with one log line; within the cooldown nothing more is, after it the next one
// is; and the directory keeps the newest five snapshots while leaving other files alone.
func TestWatcherWritesSnapshotsWithCooldownAndKeepsTheNewest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "diagnostics")
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	use := usage{inUse: 100 * mib, live: 60 * mib, goroutines: 40}
	var l logs
	w := &watcher{dir: dir, role: "assistant", pid: 7, threshold: 512 * mib, now: func() time.Time { return now },
		read: func() usage { return use }, write: writeSnapshot, logf: l.logf}

	w.step()
	if got := snapshots(t, dir); len(got) != 0 || len(l) != 0 {
		t.Fatalf("below the threshold: files %v, logs %q", got, l)
	}

	use.inUse = 600 * mib
	w.step()
	want := []string{"20261205T100000Z-assistant-7.goroutines.txt", "20261205T100000Z-assistant-7.heap.pprof"}
	if got := snapshots(t, dir); !slices.Equal(got, want) {
		t.Fatalf("past the threshold: files %v, want %v", got, want)
	}
	if len(l) != 1 || !strings.Contains(l[0], "600 MiB in use") || !strings.Contains(l[0], "20261205T100000Z-assistant-7") || strings.Contains(l[0], dir) {
		t.Fatalf("log %q: want the sizes and the snapshot's name, not its directory", l)
	}
	for _, name := range want {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("directory: %v %v", info, err)
	}
	stacks, err := os.ReadFile(filepath.Join(dir, want[0]))
	if err != nil || !strings.Contains(string(stacks), "goroutine profile:") {
		t.Fatalf("goroutine summary %q: %v", stacks, err)
	}

	now = now.Add(cooldown - time.Second)
	w.step()
	if got := snapshots(t, dir); len(got) != 2 {
		t.Fatalf("within the cooldown: %v", got)
	}

	other := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(other, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 6 {
		now = now.Add(cooldown)
		w.step()
	}
	got := snapshots(t, dir)
	if len(got) != 2*keep+1 || !slices.Contains(got, "notes.txt") || slices.Contains(got, want[1]) {
		t.Fatalf("after seven snapshots: %v, want the newest %d and notes.txt", got, keep)
	}
	if last := l[len(l)-1]; !strings.Contains(last, "removed 1 older") {
		t.Fatalf("last log %q", last)
	}
}

// A write that fails is logged and still starts the cooldown: a full disk is not tried every minute.
func TestWatcherLogsAFailedSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	var l logs
	writes := 0
	w := &watcher{dir: t.TempDir(), role: "assistant", pid: 7, threshold: 1, now: func() time.Time { return now },
		read: func() usage { return usage{inUse: mib} }, logf: l.logf,
		write: func(string) error { writes++; return errors.New("disk full") }}
	w.step()
	w.step()
	if writes != 1 || len(l) != 1 || !strings.Contains(l[0], "snapshot failed: disk full") {
		t.Fatalf("writes %d, logs %q", writes, l)
	}
}

func TestReadUsageReadsTheRuntime(t *testing.T) {
	runtime.GC() // the live heap is measured by a collection
	u := readUsage()
	if u.inUse == 0 || u.live == 0 || u.goroutines == 0 || u.live > u.inUse {
		t.Fatalf("usage %+v", u)
	}
}

// Pruning only counts files named the way a watcher names them.
func TestSnapshotStem(t *testing.T) {
	for name, want := range map[string]bool{
		"20261205T100000Z-assistant-7.heap.pprof":     true,
		"20261205T100000Z-assistant-7.goroutines.txt": true,
		"20261205T100000Z-assistant-7.cpu.pprof":      false,
		"assistant-7-20261205T100000Z.heap.pprof":     false,
		"20261205T100000Z-assistant-x.heap.pprof":     false,
		"20261205T100000Z-7.heap.pprof":               false,
		"2026-12-05T10:00:00Z-assistant-7.heap.pprof": false,
		"notes.txt": false,
	} {
		if stem, ok := snapshotStem(name); ok != want || ok && stem != "20261205T100000Z-assistant-7" {
			t.Errorf("%s: %q %v, want %v", name, stem, ok, want)
		}
	}
}

func TestSharedContainerBudget(t *testing.T) {
	const size = 4000 * mib
	for _, tc := range []struct {
		e       env
		percent int64
		gc      int
	}{
		{env{EnvSharedExtensions: "1"}, 60, 0},
		{env{EnvSharedExtensions: "2"}, 50, 50},
		{env{EnvSharedExtensions: "3"}, 40, 50},
		{env{EnvSharedExtensions: "3", "GOGC": "off"}, 40, 0},
		{env{EnvSharedExtensions: "3", "GOGC": "80"}, 40, 0},
		{env{EnvSharedExtensions: "3", EnvMemoryPercent: "55"}, 55, 0},
		{env{EnvSharedExtensions: "3", EnvMemoryMB: "1000"}, 25, 0},
		{env{EnvSharedExtensions: "3", EnvMemoryMB: "0"}, 0, 0},
		{env{EnvSharedExtensions: "3", "GOMEMLIMIT": "1GiB"}, 0, 0},
		{env{EnvSharedExtensions: "invalid"}, 60, 0},
	} {
		limit, policy := softLimit(tc.e.lookup, size, t.Logf)
		if limit != size/100*tc.percent || sharedGC(tc.e.lookup, policy) != tc.gc {
			t.Errorf("%v: limit=%d policy=%q", tc.e, limit, policy)
		}
	}
}
