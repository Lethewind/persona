package codexdaemon

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidRetryBookSchedule models the node endpoint retry book against an
// independent oracle: the wait schedule is exactly codex.RetryWait minus the
// half-tick slack, and a changed socket print or spec makes the endpoint due
// immediately. It is the property behind the moved TestCodexRetryBackoff
// table, generated across arbitrary failure counts and elapsed times.
func TestRapidRetryBookSchedule(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		fails := rapid.IntRange(1, 12).Draw(t, "fails")
		elapsed := time.Duration(rapid.Int64Range(0, int64(2*time.Minute)).Draw(t, "elapsed-ns"))
		base := time.Unix(1_700_000_000, 0)
		spec := proto.CodexServer{ID: "srv", Endpoint: "unix:///h/sock"}
		print := "print-1"

		b := NewRetryBook()
		b.Begin(spec.ID, spec, base, print)
		// Record `fails` ended attempts: Begin starts one, End increments.
		for i := 0; i < fails; i++ {
			b.End(spec.ID, spec, false)
		}
		now := base.Add(elapsed)

		wantWait := codex.RetryWait(fails) - codex.RetrySlack
		wantDue := elapsed >= wantWait
		if got := b.Due(spec.ID, spec, now, print); got != wantDue {
			t.Fatalf("fails=%d elapsed=%v: Due=%v want %v (wait=%v)", fails, elapsed, got, wantDue, wantWait)
		}
		// An unchanged book with a different socket print is always due.
		if !b.Due(spec.ID, spec, now, "print-2") {
			t.Fatalf("changed print must be due immediately at fails=%d", fails)
		}
		// A different spec (same id) is always due.
		other := spec
		other.Endpoint = "unix:///h/other"
		if !b.Due(spec.ID, other, now, print) {
			t.Fatalf("changed spec must be due immediately at fails=%d", fails)
		}
		// A successful end clears the book: the next attempt starts at 1.
		b.End(spec.ID, spec, true)
		if b.Has(spec.ID) {
			t.Fatal("successful handshake must clear the retry entry")
		}
	})
}

// TestRapidRejectLogCadence models the refusal log against an independent
// oracle over a random sequence of refusals: a line is emitted for the first
// refusal and then only for the first refusal at/after RejectEvery from the
// previous line; the pending count matches the oracle's unreleased total.
func TestRapidRejectLogCadence(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		steps := rapid.IntRange(1, 80).Draw(t, "steps")
		at := time.Unix(1_700_000_000, 0)

		log := NewRejectLog()
		var lastLine time.Time
		pending := 0
		seenFirst := false
		for i := 0; i < steps; i++ {
			at = at.Add(time.Duration(rapid.IntRange(1, 400).Draw(t, "sec")) * time.Second)
			lines := log.NoteRejected("ep", 401, at)
			for _, line := range lines {
				if line == "" {
					t.Fatal("empty log line")
				}
			}
			// Independent oracle.
			switch {
			case !seenFirst:
				if len(lines) != 1 {
					t.Fatalf("first refusal emitted %d lines", len(lines))
				}
				seenFirst = true
				lastLine = at
				pending = 0
			case at.Sub(lastLine) >= RejectEvery:
				if len(lines) != 1 {
					t.Fatalf("due refusal emitted %d lines at step %d", len(lines), i)
				}
				lastLine = at
				pending = 0
			default:
				if len(lines) != 0 {
					t.Fatalf("early refusal emitted %d lines at step %d", len(lines), i)
				}
				pending++
			}
		}
		if got := log.PendingCount("ep"); got != pending {
			t.Fatalf("pending=%d want oracle %d", got, pending)
		}
	})
}
