package codexask

import (
	"testing"
	"time"
)

// TestThreadFilterMetaAccepts pins the cheap completed-index gate that runs
// before a rollout is opened or its public id registered: subagent, foreign
// directory and stale mtime are rejected on metadata alone, with the exact
// one-second boundary the node scanner used before the extraction (#33387).
func TestThreadFilterMetaAccepts(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()
	began := base.Add(-time.Minute)
	const waitCwd, resolvedCwd = "/w", "/resolved"
	f := NewThreadFilter("pane", waitCwd, resolvedCwd, began, nil, nil)

	// The freshness cutoff is began - 1s; equality is still fresh.
	cutoff := began.Add(-time.Second)

	cases := []struct {
		name  string
		sub   bool
		cwd   string
		mtime time.Time
		want  bool
	}{
		{"matching raw cwd and recent mtime", false, waitCwd, began.Add(30 * time.Second), true},
		{"matching resolved cwd", false, resolvedCwd, began, true},
		{"mtime exactly at cutoff is accepted", false, waitCwd, cutoff, true},
		{"mtime just before cutoff is stale", false, waitCwd, cutoff.Add(-time.Nanosecond), false},
		{"mtime far before began is stale", false, waitCwd, began.Add(-time.Hour), false},
		{"foreign cwd is rejected", false, "/other", began, false},
		{"subagent is rejected even when fresh and matching", true, waitCwd, began, false},
		{"subagent wins over every other match", true, resolvedCwd, began.Add(time.Hour), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := f.MetaAccepts(tc.sub, tc.cwd, tc.mtime); got != tc.want {
				t.Fatalf("MetaAccepts(sub=%v cwd=%q mtime=%v) = %v, want %v",
					tc.sub, tc.cwd, tc.mtime, got, tc.want)
			}
		})
	}
}

// TestSelectNewLazyThreadsDefersIOUntilMetadataPasses proves the P2 ordering
// regression from the SelectNewThreads extraction (#33387): a rollout rejected
// by subagent/cwd/mtime metadata never invokes the disk-read port (the node's
// codexThreadStart) or the registration port (the node's codexPublicID). Only
// the metadata-matching rollout reaches either port. No time.Sleep is used.
func TestSelectNewLazyThreadsDefersIOUntilMetadataPasses(t *testing.T) {
	began := time.Unix(1_700_000_000, 0).UTC().Add(-time.Minute)
	const cwd, resolved = "/w", "/resolved"
	f := NewThreadFilter("pane", cwd, resolved, began, nil, nil)
	fresh := began.Add(30 * time.Second)
	stale := began.Add(-time.Hour)

	// Each rejected rollout gets its own counters so a stray port call is
	// attributed to the exact metadata class that must skip it.
	type ports struct {
		reads      int
		registered int
	}
	mk := func(p *ports, id string, at time.Time, first string) LazyThread {
		return NewLazyThread(cwd, fresh, false,
			func() (time.Time, string) { p.reads++; return at, first },
			func() string { p.registered++; return id })
	}

	good := &ports{}
	sub := &ports{}
	foreign := &ports{}
	old := &ports{}

	lazy := []LazyThread{
		mk(good, "good", fresh, "make the tests pass"),
		NewLazyThread(cwd, fresh, true, // subagent: metadata rejects before either port
			func() (time.Time, string) { sub.reads++; return fresh, "sub" },
			func() string { sub.registered++; return "sub" }),
		NewLazyThread("/other", fresh, false, // foreign cwd
			func() (time.Time, string) { foreign.reads++; return fresh, "elsewhere" },
			func() string { foreign.registered++; return "foreign" }),
		NewLazyThread(cwd, stale, false, // stale mtime
			func() (time.Time, string) { old.reads++; return fresh, "old" },
			func() string { old.registered++; return "old" }),
	}

	got := SelectNewLazyThreads(lazy, f)
	if len(got) != 1 || got[0].ID() != "good" {
		t.Fatalf("SelectNewLazyThreads = %+v, want only good", got)
	}
	if good.reads != 1 || good.registered != 1 {
		t.Fatalf("matching rollout ports: reads=%d registered=%d, want 1/1", good.reads, good.registered)
	}
	for name, p := range map[string]*ports{"subagent": sub, "foreign-cwd": foreign, "stale-mtime": old} {
		if p.reads != 0 || p.registered != 0 {
			t.Fatalf("%s rollout invoked ports reads=%d registered=%d, want 0/0", name, p.reads, p.registered)
		}
	}
}
