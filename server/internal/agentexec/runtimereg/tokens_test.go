package runtimereg_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

// TestDefaultOriginStartTTLIsSessionStartBudget pins the origin start
// attestation TTL to the five-minute session start budget. The W9-B2a sink
// briefly carried a 30-second placeholder, which expired cold starts and the
// agy cold-start gate before the in-flight attestation finished.
func TestDefaultOriginStartTTLIsSessionStartBudget(t *testing.T) {
	if runtimereg.DefaultOriginStartTTL != 5*time.Minute {
		t.Fatalf("DefaultOriginStartTTL = %v, want 5m", runtimereg.DefaultOriginStartTTL)
	}
	if want := nodeproto.SessionStartSeconds * time.Second; runtimereg.DefaultOriginStartTTL != want {
		t.Fatalf("DefaultOriginStartTTL = %v, want the session start budget %v", runtimereg.DefaultOriginStartTTL, want)
	}
}
