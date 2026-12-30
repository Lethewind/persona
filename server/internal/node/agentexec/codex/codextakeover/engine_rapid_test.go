package codextakeover

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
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

// TestRapidHandoffOneShot checks the token book against an independent model: one attempt per token, only for its own
// session and in time, and a newer plan of a session replaces its older one.
func TestRapidHandoffOneShot(t *testing.T) {
	type entry struct {
		id, plan string
		expires  time.Time
	}
	rapid.Check(t, func(t *rapid.T) {
		var book Book[string]
		model, tokens := map[string]entry{}, []string{"tk-1", "tk-2", "tk-3"}
		base := time.Unix(1_700_000_000, 0)
		for step := range rapid.IntRange(1, 80).Draw(t, "steps") {
			now := base.Add(time.Duration(step) * time.Second)
			tok := rapid.SampledFrom(tokens).Draw(t, "tok")
			id := rapid.SampledFrom([]string{"a", "b"}).Draw(t, "id")
			if rapid.Bool().Draw(t, "issue") {
				for k, old := range model {
					if now.After(old.expires) || old.id == id {
						delete(model, k)
					}
				}
				e := entry{id, rapid.StringMatching(`p-[a-z]{4}`).Draw(t, "plan"), now.Add(time.Duration(rapid.IntRange(0, 20).Draw(t, "ttl")) * time.Second)}
				model[tok] = e
				book.Issue(tok, id, e.plan, now, e.expires)
				continue
			}
			want, ok := model[tok]
			ok = ok && want.id == id && !now.After(want.expires)
			delete(model, tok)
			if got, took := book.Consume(tok, id, now); took != ok || took && got != want.plan {
				t.Fatalf("consume %s of %s = %q, %v; want %+v, %v", tok, id, got, took, want, ok)
			}
			if _, again := book.Consume(tok, id, now); again {
				t.Fatalf("token %s authorized a second attempt", tok)
			}
		}
	})
}

// A confirmation covers what the user was shown, and nothing more.
func TestUncovered(t *testing.T) {
	for _, tc := range []struct {
		plan    proto.CodexTakeover
		confirm bool
		want    string
	}{
		{proto.CodexTakeover{CanResume: true}, false, ""},
		{proto.CodexTakeover{Reason: "app_running"}, true, "app_running"},
		{proto.CodexTakeover{Reason: "encrypted_context"}, true, "continue_only"},
		{proto.CodexTakeover{CanResume: true, AppOwned: true, Running: true}, false, "app_confirmation_required"},
		{proto.CodexTakeover{CanResume: true, Running: true}, false, "confirmation_required"},
		{proto.CodexTakeover{CanResume: true, AppOwned: true, Running: true}, true, ""},
	} {
		if got := Uncovered(tc.plan, tc.confirm); got != tc.want {
			t.Errorf("Uncovered(%+v, %v) = %q, want %q", tc.plan, tc.confirm, got, tc.want)
		}
	}
}
