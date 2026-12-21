package panebind

import "testing"

// ProcUnderParent walks parent links through a lookup closure over one shared
// table: the scan must not rebuild/copy the whole process map per candidate. The
// closure is the only table access, and the walk stays bounded.
func TestProcUnderParentCopyFreeWalk(t *testing.T) {
	// A chain 10 -> 11 -> 12 -> 13 -> 14 -> 1 (init).
	ppid := map[int]int{10: 1, 11: 10, 12: 11, 13: 12, 14: 13}
	lookups := 0
	parent := func(pid int) (int, bool) {
		lookups++
		p, ok := ppid[pid]
		return p, ok
	}

	cases := []struct {
		pid, ancestor int
		want          bool
	}{
		{12, 11, true},  // direct parent
		{14, 11, true},  // multi-hop ancestor
		{14, 13, true},  // direct parent
		{11, 14, false}, // descendant is not an ancestor
		{11, 11, false}, // a process is not its own ancestor
		{10, 11, false}, // above the init guard (ppid 1 stops)
		{99, 11, false}, // missing pid
	}
	for _, c := range cases {
		lookups = 0
		if got := ProcUnderParent(parent, c.pid, c.ancestor); got != c.want {
			t.Errorf("ProcUnderParent(%d, %d) = %v, want %v", c.pid, c.ancestor, got, c.want)
		}
		if c.want && lookups > 64 {
			t.Errorf("ProcUnderParent(%d,%d) used %d lookups, over the 64 bound", c.pid, c.ancestor, lookups)
		}
	}
}

// A parent chain longer than the 64-step bound terminates false instead of
// looping, matching ProcUnder. Ancestor 1 is 79 steps below pid 80, past the bound.
func TestProcUnderParentBound(t *testing.T) {
	ppid := map[int]int{}
	for i := 1; i <= 80; i++ {
		ppid[i] = i - 1
	}
	ppid[1] = 0 // below the <=1 guard, reached only past the bound
	if ProcUnderParent(func(pid int) (int, bool) { p, ok := ppid[pid]; return p, ok }, 80, 1) {
		t.Fatal("an over-long chain must stop at the 64-step bound, not report ancestry")
	}
}

// ProcUnder (the map-backed form) keeps the same answers after delegating to the
// closure walker.
func TestProcUnderMapDelegatesToParentWalker(t *testing.T) {
	procs := map[int]Proc{
		10: {PPID: 1},
		11: {PPID: 10},
		12: {PPID: 11},
		13: {PPID: 12},
	}
	if !ProcUnder(procs, 13, 11) {
		t.Fatal("13 should descend from 11")
	}
	if ProcUnder(procs, 11, 13) {
		t.Fatal("11 cannot descend from its descendant 13")
	}
	if ProcUnder(procs, 99, 11) {
		t.Fatal("missing pid must be false")
	}
}
