package ai

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
)

func TestBreakerSnapshotsSanitizedAndStates(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	const secretKey = "sk-super-secret-breaker-test-key"
	k := modelGateID("chat", "https://api.breaker-test.example/v1", secretKey, "gpt-test")
	g := sharedGate(k, "https://api.breaker-test.example/v1")
	t.Cleanup(func() { gates.Delete(k) })

	g.mu.Lock()
	g.held, g.since, g.pause = true, t0, Pause{Reason: ReasonQuota, Until: t0.Add(10 * time.Minute)}
	g.mu.Unlock()

	snaps := BreakerSnapshots(t0.Add(time.Minute))
	found := false
	for _, s := range snaps {
		if strings.Contains(s.Scope(), secretKey) || strings.Contains(s.Reason(), secretKey) {
			t.Fatalf("snapshot leaked secret key: %+v", s)
		}
		if s.Scope() == "api.breaker-test.example:gpt-test" {
			found = true
			if s.State() != breakerreg.StatePaused || s.Reason() != ReasonQuota {
				t.Fatalf("paused snapshot=%+v", s)
			}
		}
	}
	if !found {
		t.Fatalf("missing active gate snapshot in %+v", snaps)
	}

	// Past pause.Until transitions to half_open awaiting recovery probe.
	snaps = BreakerSnapshots(t0.Add(15 * time.Minute))
	for _, s := range snaps {
		if s.Scope() == "api.breaker-test.example:gpt-test" && s.State() != breakerreg.StateHalfOpen {
			t.Fatalf("expected half_open past pause, got %+v", s)
		}
	}

	// Defense-in-depth: strip userinfo/query/fragment from malformed URL hosts.
	if got := sanitizeGateScope("https://user:topsecret@relay.example/v1?api_key=leak#frag"); got != "relay.example" {
		t.Fatalf("sanitizeGateScope(url) = %q, want relay.example", got)
	}
	if got := sanitizeGateScope("bad://user:topsecret@relay.example:8443/v1?token=leak#frag"); strings.Contains(got, "topsecret") || strings.Contains(got, "leak") || strings.Contains(got, "frag") {
		t.Fatalf("sanitizeGateScope(malformed) leaked sensitive parts: %q", got)
	}
}
