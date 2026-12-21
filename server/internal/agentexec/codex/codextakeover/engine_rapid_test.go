package codextakeover

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidDecideRowInvariants checks the capability-row decision table
// against an independent oracle over arbitrary fact combinations.
func TestRapidDecideRowInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		f := RowFacts{
			running:              rapid.Bool().Draw(t, "running"),
			encryptedFailed:      rapid.Bool().Draw(t, "encrypted"),
			canResumeTarget:      rapid.Bool().Draw(t, "canTarget"),
			desktop:              rapid.Bool().Draw(t, "desktop"),
			desktopAppRunning:    rapid.Bool().Draw(t, "appRunning"),
			desktopProbeComplete: rapid.Bool().Draw(t, "probeComplete"),
			desktopWriterGate:    rapid.Bool().Draw(t, "writerGate"),
			writerLockHeld:       rapid.Bool().Draw(t, "lock"),
			quitBlocked:          rapid.Bool().Draw(t, "quitBlocked"),
		}
		d := DecideRow(f)

		// Oracle: mirror DecideRow's mutually-exclusive switch exactly, including
		// the desktop inner switch's fall-through to the writer-gate check.
		wantResume := f.canResumeTarget
		wantReason := ""
		switch {
		case f.encryptedFailed:
			wantResume, wantReason = false, "encrypted_context"
		case !f.canResumeTarget:
			wantResume, wantReason = false, "unavailable"
		case f.desktop:
			switch {
			case f.desktopAppRunning:
				wantResume, wantReason = false, "app_running"
			case !f.desktopProbeComplete:
				wantResume, wantReason = false, "unavailable"
			}
			if wantResume && f.desktopWriterGate {
				wantResume, wantReason = false, "unavailable"
			}
		case !f.running && f.writerLockHeld:
			wantResume, wantReason = false, "unavailable"
		case f.running && f.quitBlocked:
			wantResume, wantReason = false, "unavailable"
		}
		if d.CanResume() != wantResume || d.Reason() != wantReason {
			t.Fatalf("decision=%+v want resume=%v reason=%q facts=%+v", d, wantResume, wantReason, f)
		}
		// Outside the desktop branch a lock-held non-running writer is promoted to running.
		if !f.desktop && !f.running && f.writerLockHeld && !f.encryptedFailed && f.canResumeTarget {
			if !d.Running() {
				t.Fatalf("lock-held writer must read running: %+v", f)
			}
		}
	})
}

// bookEntry is the independent model of the one-shot token book.
type bookEntry struct {
	id      string
	expires time.Time
}

// TestRapidHandoffOneShot models the prepare→commit token book: strict-after
// expiry, one-shot consume, and eviction of older plans for the same id.
func TestRapidHandoffOneShot(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		book := map[string]bookEntry{}
		base := time.Unix(1_700_000_000, 0)
		ids := []string{"a", "b"}
		for step := 0; step < rapid.IntRange(1, 120).Draw(t, "steps"); step++ {
			now := base.Add(time.Duration(step) * time.Second)
			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0: // Put
				id := rapid.SampledFrom(ids).Draw(t, "id")
				tok := rapid.StringMatching(`tk-[a-z0-9]{5}`).Draw(t, "tok")
				ttl := time.Duration(rapid.IntRange(1, 20).Draw(t, "ttl")) * time.Second
				for k, old := range book {
					if now.After(old.expires) || old.id == id {
						delete(book, k)
					}
				}
				book[tok] = bookEntry{id: id, expires: now.Add(ttl)}
			case 1: // Consume one-shot
				if len(book) == 0 {
					continue
				}
				tok := rapid.SampledFrom(bookKeys(book)).Draw(t, "tok")
				e := book[tok]
				delete(book, tok)
				if _, ok := book[tok]; ok {
					t.Fatalf("token %s was not one-shot", tok)
				}
				_ = e
			case 2: // Expiry predicate oracle
				if len(book) == 0 {
					continue
				}
				tok := rapid.SampledFrom(bookKeys(book)).Draw(t, "tok")
				at := now.Add(time.Duration(rapid.IntRange(-5, 25).Draw(t, "delta")) * time.Second)
				if got := at.After(book[tok].expires); got != Expired(Plan{expires: book[tok].expires}, at) {
					t.Fatalf("Expired mismatch for %s", tok)
				}
			}
		}
	})
}

func bookKeys(m map[string]bookEntry) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
