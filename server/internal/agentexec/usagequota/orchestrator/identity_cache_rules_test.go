package orchestrator_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
)

// TestCachedAgyUserStatusRefreshesOnBackwardClockStep is the B-class case moved
// verbatim in intent from the node root's usagewindows_agy_cli_test.go (#33387,
// W10-1b4). The root drove the global agyIdentityCache plus the agyLocalUserStatus
// hook; here the same state machine runs over the typed IdentityCache port with a
// fake loader and a controlled clock. The three call-count/ok assertions are kept
// exactly, including the backward wall-clock jump that must re-probe.
func TestCachedAgyUserStatusRefreshesOnBackwardClockStep(t *testing.T) {
	cache := orchestrator.NewIdentityCache()

	calls := 0
	load := func() (orchestrator.Identity, bool) {
		calls++
		return orchestrator.NewIdentity(
			"owner@example.com",
			"Pro",
			usagequota.AgyAccountKey("owner@example.com"),
		), true
	}

	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	if _, ok := cache.Get(t0, 5*time.Minute, load); !ok || calls != 1 {
		t.Fatalf("initial probe: ok=%v calls=%d", ok, calls)
	}
	// Normal forward read within TTL hits cache.
	if _, ok := cache.Get(t0.Add(time.Minute), 5*time.Minute, load); !ok || calls != 1 {
		t.Fatalf("forward within TTL: ok=%v calls=%d, want cached (1 call)", ok, calls)
	}
	// Backward wall-clock jump must not serve a future-stamped entry indefinitely.
	if _, ok := cache.Get(t0.Add(-time.Minute), 5*time.Minute, load); !ok || calls != 2 {
		t.Fatalf("backward clock jump: ok=%v calls=%d, want re-probe (2 calls)", ok, calls)
	}
}

// TestIdentityCacheRemembersFailureForTTL pins the negative-cache half of the
// state machine: a failed probe is cached as an unusable entry for the TTL and a
// later fresh read does not re-invoke the loader; invalidation forces a retry.
func TestIdentityCacheRemembersFailureForTTL(t *testing.T) {
	cache := orchestrator.NewIdentityCache()
	calls := 0
	load := func() (orchestrator.Identity, bool) {
		calls++
		return orchestrator.Identity{}, false
	}
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	if id, ok := cache.Get(t0, time.Minute, load); ok || id.Name() != "" || calls != 1 {
		t.Fatalf("failed probe: id=%+v ok=%v calls=%d", id, ok, calls)
	}
	if _, ok := cache.Get(t0.Add(30*time.Second), time.Minute, load); ok || calls != 1 {
		t.Fatalf("failed probe cached: ok=%v calls=%d, want no retry within TTL", ok, calls)
	}
	cache.Invalidate()
	if _, ok := cache.Get(t0.Add(31*time.Second), time.Minute, load); ok || calls != 2 {
		t.Fatalf("after invalidate: ok=%v calls=%d, want one more probe", ok, calls)
	}
}
