package extmgr

// Triggered property tests for PR 1's built-in auto-handoff foundation:
// eligibility (zero silent install), first-handoff version ordering, candidate
// state precedence and rollback/skip/block transitions. Pure and deterministic:
// no time.Sleep, goroutines, database or wall clock. Oracles are written from
// the stated invariants, not copied from the implementation.

import (
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"pgregory.net/rapid"
)

func allEligibleFacts() autoHandoffFacts {
	return autoHandoffFacts{
		OptedIn: true, PersistedRow: true, Enabled: true, Finalized: true,
		BootstrapOK: true, NoPendingGrant: true, NotSuperseded: true, ModuleOn: true, NotReadOnly: true,
	}
}

// Every one of the nine fail-closed facts is necessary: flipping any single
// fact to its rejected value must make eligibility false.
func TestRapidAutoHandoffEligibilityConjunction(t *testing.T) {
	keys := []string{"optedIn", "persistedRow", "enabled", "finalized", "bootstrapOK",
		"noPendingGrant", "notSuperseded", "moduleOn", "notReadOnly"}
	rapid.Check(t, func(rt *rapid.T) {
		for _, bad := range keys {
			f := allEligibleFacts()
			switch bad {
			case "optedIn":
				f.OptedIn = false
			case "persistedRow":
				f.PersistedRow = false
			case "enabled":
				f.Enabled = false
			case "finalized":
				f.Finalized = false
			case "bootstrapOK":
				f.BootstrapOK = false
			case "noPendingGrant":
				f.NoPendingGrant = false
			case "notSuperseded":
				f.NotSuperseded = false
			case "moduleOn":
				f.ModuleOn = false
			case "notReadOnly":
				f.NotReadOnly = false
			}
			if AutoHandoffAllowed(f) {
				rt.Fatalf("negative fact %s was accepted as an automatic candidate", bad)
			}
		}
		if !AutoHandoffAllowed(allEligibleFacts()) {
			rt.Fatal("the fully finalized, opted-in row must be eligible")
		}
	})
}

// Randomized combinations never admit a row missing any required fact, and a
// row with all nine facts set is always eligible.
func TestRapidAutoHandoffEligibilityRandomFacts(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := autoHandoffFacts{
			OptedIn:        rapid.Bool().Draw(rt, "optedIn"),
			PersistedRow:   rapid.Bool().Draw(rt, "persistedRow"),
			Enabled:        rapid.Bool().Draw(rt, "enabled"),
			Finalized:      rapid.Bool().Draw(rt, "finalized"),
			BootstrapOK:    rapid.Bool().Draw(rt, "bootstrapOK"),
			NoPendingGrant: rapid.Bool().Draw(rt, "noPendingGrant"),
			NotSuperseded:  rapid.Bool().Draw(rt, "notSuperseded"),
			ModuleOn:       rapid.Bool().Draw(rt, "moduleOn"),
			NotReadOnly:    rapid.Bool().Draw(rt, "notReadOnly"),
		}
		want := f.OptedIn && f.PersistedRow && f.Enabled && f.Finalized && f.BootstrapOK &&
			f.NoPendingGrant && f.NotSuperseded && f.ModuleOn && f.NotReadOnly
		if got := AutoHandoffAllowed(f); got != want {
			rt.Fatalf("eligibility = %v, want conjunction %v for %+v", got, want, f)
		}
	})
}

// The first handoff accepts every non-empty market version regardless of
// ordering; after cutover only a strictly newer SemVer is accepted.
func TestRapidHandoffVersionOrdering(t *testing.T) {
	versions := rapid.SampledFrom([]string{"0.0.1", "1.0.0", "1.2.3", "2.0.0", "10.2.1", "0.9.9", "v1.2.3", "bad", ""})
	rapid.Check(t, func(rt *rapid.T) {
		market := versions.Draw(rt, "market")
		installed := versions.Draw(rt, "installed")
		first := rapid.Bool().Draw(rt, "firstHandoff")
		got := HandoffVersionAccepted(first, market, installed)
		if first {
			want := market != ""
			if got != want {
				rt.Fatalf("first handoff acceptance = %v, want %v (market=%q)", got, want, market)
			}
			return
		}
		// Post-cutover: for two parseable SemVer strings the oracle is an
		// independent strict comparison; the helper's own unparsable edge
		// conventions are pinned separately below.
		mv, mErr := extension.ParseVersion(market)
		iv, iErr := extension.ParseVersion(installed)
		if mErr == nil && iErr == nil {
			want := mv.Compare(iv) > 0
			if got != want {
				rt.Fatalf("post-cutover acceptance = %v, want strict Compare=%v (%s vs %s)", got, want, market, installed)
			}
		} else if market != "" {
			// The implementation delegates to NewerVersion for malformed input;
			// pin that delegation rather than inventing a new convention.
			if got != extension.NewerVersion(market, installed) {
				rt.Fatalf("malformed pair must delegate to NewerVersion (%s vs %s)", market, installed)
			}
		} else if got {
			rt.Fatal("empty market version accepted after cutover")
		}
	})
}

// The malformed-version edge conventions are explicit contracts of
// extension.NewerVersion, since the version gate reuses it after cutover.
func TestRapidHandoffVersionMalformedEdges(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		market := rapid.SampledFrom([]string{"bad", "", "v1"}).Draw(rt, "market")
		installed := rapid.SampledFrom([]string{"1.0.0", "bad", ""}).Draw(rt, "installed")
		got := HandoffVersionAccepted(false, market, installed)
		want := extension.NewerVersion(market, installed)
		if got != want {
			rt.Fatalf("edge acceptance %v != NewerVersion %v for %q vs %q", got, want, market, installed)
		}
	})
}

// Candidate state precedence is total: the highest-priority true fact decides,
// and no state can be both a blocking failure and an available upgrade.
func TestRapidCandidateStatePrecedence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		f := candidateFacts{
			NoPackage:      rapid.Bool().Draw(rt, "noPackage"),
			Incompatible:   rapid.Bool().Draw(rt, "incompatible"),
			Blocked:        rapid.Bool().Draw(rt, "blocked"),
			SkippedVersion: rapid.Bool().Draw(rt, "skipped"),
			Disabled:       rapid.Bool().Draw(rt, "disabled"),
			Rename:         rapid.Bool().Draw(rt, "rename"),
			AutoOff:        rapid.Bool().Draw(rt, "autoOff"),
			NeedsConsent:   rapid.Bool().Draw(rt, "needsConsent"),
			BundleConsent:  rapid.Bool().Draw(rt, "bundleConsent"),
			Failed:         rapid.Bool().Draw(rt, "failed"),
			Busy:           rapid.Bool().Draw(rt, "busy"),
		}
		got := CandidateState(f)
		switch {
		case f.NoPackage || f.Incompatible:
			if got != upgradeIncompatible {
				rt.Fatalf("incompatible must win, got %q", got)
			}
		case f.Blocked:
			if got != upgradeFailed {
				rt.Fatalf("blocked slot must surface as failed, got %q", got)
			}
		case f.SkippedVersion:
			if got != upgradeSkipped {
				rt.Fatalf("skipped version must win, got %q", got)
			}
		case f.Disabled:
			if got != upgradeOff {
				rt.Fatalf("disabled must pause, got %q", got)
			}
		case f.Rename:
			want := upgradeNeedsConsent
			if f.AutoOff {
				want = upgradeOff
			}
			if got != want {
				rt.Fatalf("rename precedence wrong: %q want %q", got, want)
			}
		case f.NeedsConsent || f.BundleConsent:
			if got != upgradeNeedsConsent {
				rt.Fatalf("consent needed, got %q", got)
			}
		case f.AutoOff:
			if got != upgradeOff {
				rt.Fatalf("auto-off must win over failed/busy, got %q", got)
			}
		case f.Failed:
			if got != upgradeFailed {
				rt.Fatalf("failed must be retried-state, got %q", got)
			}
		case f.Busy:
			if got != upgradeWaitingIdle {
				rt.Fatalf("busy must wait, got %q", got)
			}
		default:
			if got != upgradeAvailable {
				rt.Fatalf("all-clear must be available, got %q", got)
			}
		}
	})
}

// Rollback transitions are exclusive and persistent: clean rollback skips the
// version; commit/restore failures block the slot; uncertainty only fails the
// attempt; confirmation clears blocks; supersession writes nothing.
func TestRapidRollbackTransitions(t *testing.T) {
	verdicts := []int{watchConfirmed, watchRolledBack, watchUncertain, watchRollbackFailed, watchRestoreFailed, watchSuperseded}
	rapid.Check(t, func(rt *rapid.T) {
		v := rapid.SampledFrom(verdicts).Draw(rt, "verdict")
		tr := RollbackTransition(v)
		switch v {
		case watchRolledBack:
			if tr.SkipVersion != "*" || tr.BlockReason != "" || tr.MarkFailed || tr.ClearBlock {
				rt.Fatalf("clean rollback transition wrong: %+v", tr)
			}
		case watchRestoreFailed:
			if tr.BlockReason != blockedRestoreFailed || tr.SkipVersion != "" {
				rt.Fatalf("restore failure must block without skipping: %+v", tr)
			}
		case watchRollbackFailed:
			if tr.BlockReason != blockedRollbackFailed || tr.SkipVersion != "" {
				rt.Fatalf("commit failure must block without skipping: %+v", tr)
			}
		case watchUncertain:
			if !tr.MarkFailed || tr.BlockReason != "" || tr.SkipVersion != "" {
				rt.Fatalf("uncertain startup must only mark failed: %+v", tr)
			}
		case watchConfirmed:
			if !tr.ClearBlock || tr.BlockReason != "" {
				rt.Fatalf("confirmed upgrade must clear block: %+v", tr)
			}
		default:
			if tr != (rollbackTransition{}) {
				rt.Fatalf("superseded verdict must record nothing: %+v", tr)
			}
		}
	})
}
