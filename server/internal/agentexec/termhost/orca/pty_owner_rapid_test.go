package orca

import (
	"testing"

	"pgregory.net/rapid"
)

// oraclePtyOwner is an independently written reference for PtyOwner. It encodes
// the same contract declaratively — walk the parent chain, return the nearest
// ancestor whose terminal differs from the target's — but builds the chain as a
// slice with an explicit cycle guard instead of reusing the implementation's
// 64-iteration loop. It is the independent oracle for the randomized
// differential below.
func oraclePtyOwner(tree map[int]PSNode, pid int) int {
	target, ok := tree[pid]
	if !ok {
		return 0
	}
	if target.tty == "" || target.tty == "??" {
		return 0
	}
	chain := make([]int, 0, 64)
	cur := pid
	for len(chain) < 64 {
		p := tree[cur].ppid
		node, exists := tree[p]
		if !exists || p == cur {
			return 0
		}
		for _, seen := range chain {
			if seen == p {
				return 0 // parent cycle: the owner can never be resolved
			}
		}
		chain = append(chain, p)
		if node.tty != target.tty {
			return p
		}
		cur = p
	}
	return 0
}

func ownerIsAncestor(tree map[int]PSNode, target, owner int) bool {
	cur := target
	for i := 0; i < 64; i++ {
		p := tree[cur].ppid
		if _, ok := tree[p]; !ok || p == cur {
			return false
		}
		if p == owner {
			return true
		}
		cur = p
	}
	return false
}

// TestRapidPtyOwnerDifferential generates arbitrary process trees — broken
// parent links, self loops and cycles, missing pids, empty/"??" terminals and
// repeated tty labels — and checks PtyOwner against the independent oracle,
// plus the structural contract that every positive owner is a real ancestor on
// a different terminal. Zero time.Sleep.
func TestRapidPtyOwnerDifferential(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(1, 24).Draw(t, "nodes")
		ttyLabels := []string{"", "??", "ttys001", "ttys002", "ttyS0", "pts/0"}
		tree := make(map[int]PSNode, n)
		pids := make([]int, 0, n)
		for i := 0; i < n; i++ {
			pid := i + 1
			pids = append(pids, pid)
			parentKind := rapid.IntRange(0, 3).Draw(t, "parentKind")
			var ppid int
			switch parentKind {
			case 0:
				ppid = 0
			case 1:
				ppid = rapid.IntRange(1, n).Draw(t, "ppid")
			case 2:
				ppid = rapid.IntRange(n+1, n+5).Draw(t, "missingPpid")
			default:
				ppid = rapid.IntRange(0, n).Draw(t, "anyPidOrZero")
			}
			tty := ttyLabels[rapid.IntRange(0, len(ttyLabels)-1).Draw(t, "tty")]
			tree[pid] = PSNode{ppid: ppid, tty: tty}
		}
		var target int
		if rapid.Bool().Draw(t, "missingTarget") {
			target = rapid.IntRange(n+1, n+9).Draw(t, "missingTargetPid")
		} else {
			target = pids[rapid.IntRange(0, len(pids)-1).Draw(t, "target")]
		}

		got := PtyOwner(tree, target)
		want := oraclePtyOwner(tree, target)
		if got != want {
			t.Fatalf("PtyOwner(%d) = %d, independent oracle = %d; tree=%v", target, got, want, tree)
		}
		// Determinism: a second evaluation is identical.
		if again := PtyOwner(tree, target); again != got {
			t.Fatalf("PtyOwner(%d) nondeterministic: %d then %d", target, got, again)
		}
		if got != 0 {
			owner, ok := tree[got]
			if !ok {
				t.Fatalf("owner %d is not a node in the tree", got)
			}
			if targetNode, present := tree[target]; present && owner.tty == targetNode.tty {
				t.Fatalf("owner %d shares the target terminal %q", got, owner.tty)
			}
			if !ownerIsAncestor(tree, target, got) {
				t.Fatalf("owner %d is not an ancestor of target %d", got, target)
			}
		}
	})
}

// chainWithDifferentOwner builds target pid 1 on "t0" with a same-terminal
// ancestor chain. diffDepth is the 1-indexed ancestor whose terminal first
// differs; ancestors before it stay on "t0".
func chainWithDifferentOwner(diffDepth int) map[int]PSNode {
	const maxAncestor = 66
	tree := map[int]PSNode{1: {ppid: 101, tty: "t0"}}
	for k := 1; k <= maxAncestor; k++ {
		pid := 100 + k
		ppid := 0
		if k < maxAncestor {
			ppid = 100 + k + 1
		}
		tty := "t0"
		if k == diffDepth {
			tty = "t1"
		}
		tree[pid] = PSNode{ppid: ppid, tty: tty}
	}
	return tree
}

// TestPtyOwnerDepthBoundary pins the 64-ancestor walk cap: the 64th ancestor is
// still inspected (and can own the pty), but the 65th is not.
func TestPtyOwnerDepthBoundary(t *testing.T) {
	if got := PtyOwner(chainWithDifferentOwner(64), 1); got != 164 {
		t.Fatalf("64th ancestor on another tty: owner = %d, want 164", got)
	}
	if got := PtyOwner(chainWithDifferentOwner(65), 1); got != 0 {
		t.Fatalf("65th ancestor is beyond the 64-step cap: owner = %d, want 0", got)
	}
}
