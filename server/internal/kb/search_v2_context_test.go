package kb

import (
	"context"
	"testing"
)

// A canceled search and a reader with its own scrubbed text leave no shared view behind.
func TestHybridViewAdmission(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "projects/tree/summary.md", "copper leaves")
	published := func() bool { return e.Store.search.hybrid.slots[0] != nil }

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	report := searchReport{Query: "copper leaves", Words: words("copper leaves")}
	if _, ok := e.searchHybrid(ctx, e.Store.search.purgeEpoch.Load(), report, nil, "", true, 5, nil, nil); ok || published() {
		t.Fatal("a canceled search must hand over to the streaming path and publish nothing")
	}

	same := func(_, raw string) string { return raw }
	if _, total, _, _, _ := e.SearchCoverageScoped("copper leaves", "", true, 5, nil, same); total == 0 || published() {
		t.Fatal("a scrubbing reader must search without publishing", total)
	}

	if _, total, _, _, _ := e.SearchCoverage("copper leaves", "", true, 5, nil); total == 0 || !published() {
		t.Fatal("an ordinary search publishes its view", total)
	}
}
