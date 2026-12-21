package orchestrator_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidRestoreFreshnessOracle drives the restore filter over random
// sample ages and compares against an independent freshness predicate.
func TestRapidRestoreFreshnessOracle(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
		accounts := map[string]proto.UsageNodeAccount{}
		wantKept := map[string]proto.UsageNodeAccount{}
		n := rapid.IntRange(1, 12).Draw(rt, "sources")
		for i := range n {
			source := "s" + string(rune('a'+i))
			// Minute-precision age around the exact 72h boundary and the +5m
			// future bound, so off-by-one mutations are observable.
			var ageMinutes int64
			switch rapid.IntRange(0, 4).Draw(rt, "age-kind") {
			case 0:
				ageMinutes = 4320 // exactly MaxAge
			case 1:
				ageMinutes = 4321 // just past
			case 2:
				ageMinutes = -5 // exactly the future slack edge
			case 3:
				ageMinutes = -6 // beyond future slack
			default:
				ageMinutes = rapid.Int64Range(-300, 4400).Draw(rt, "ageMinutes")
			}
			sampled := now.Add(-time.Duration(ageMinutes) * time.Minute)
			a := proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{SampledAt: sampled}, SourceKey: source}
			accounts[source] = a
			// Independent freshness oracle (must not call SampleValid, which
			// is the code under mutation).
			fresh := !sampled.IsZero() && now.Sub(sampled) <= orchestrator.MaxAge &&
				!sampled.After(now.Add(5*time.Minute))
			if fresh {
				wantKept[source] = a
			}
		}
		data, err := json.Marshal(accounts)
		if err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "windows.json"), data, 0o600); err != nil {
			rt.Fatal(err)
		}
		st := orchestrator.NewStore(dir)
		st.Path = filepath.Join(dir, "windows.json")
		res := st.Restore(now)
		if !res.Usable {
			rt.Fatal("valid json must be usable")
		}
		if len(res.Accounts) != len(wantKept) {
			rt.Fatalf("kept %d want %d (removed %d)", len(res.Accounts), len(wantKept), res.Removed)
		}
		for k := range wantKept {
			if _, ok := res.Accounts[k]; !ok {
				rt.Fatalf("fresh source %s dropped", k)
			}
		}
	})
}

// TestRapidSetAccountsDirtyConservation checks the dirty/inferred transition
// against an independent equality oracle over random account maps.
func TestRapidSetAccountsDirtyConservation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st := orchestrator.NewStore(t.TempDir())
		kept := map[string]proto.UsageNodeAccount{}
		next := map[string]proto.UsageNodeAccount{}
		n := rapid.IntRange(0, 8).Draw(rt, "n")
		for i := range n {
			k := "k" + string(rune('a'+i))
			keep := proto.UsageNodeAccount{SourceKey: k}
			if rapid.Bool().Draw(rt, "keep") {
				kept[k] = keep
			}
			acct := proto.UsageNodeAccount{SourceKey: k}
			if rapid.Bool().Draw(rt, "changed") {
				acct.AccountLabel = "label" + k
			}
			next[k] = acct
		}
		dirty := rapid.Bool().Draw(rt, "dirty")
		inferred := rapid.Bool().Draw(rt, "inferred")
		nd, ni, changed := st.SetAccounts(kept, next, time.Now(), dirty, inferred)
		wantChanged := false
		for k, v := range next {
			kv, ok := kept[k]
			if !ok || !reflect.DeepEqual(kv, v) {
				wantChanged = true
			}
		}
		if changed != wantChanged {
			rt.Fatalf("changed=%v want %v", changed, wantChanged)
		}
		if nd != (dirty || wantChanged) {
			rt.Fatalf("dirty=%v want %v", nd, dirty || wantChanged)
		}
		_ = ni
	})
}

// TestRapidRefreshShouldStart is a truth-table oracle for the round gate.
func TestRapidRefreshShouldStart(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		off := rapid.Bool().Draw(rt, "off")
		active := rapid.Bool().Draw(rt, "active")
		ctxErr := rapid.Bool().Draw(rt, "ctxErr")
		var err error
		if ctxErr {
			err = errors.New("canceled")
		}
		got := orchestrator.ShouldStart(off, active, err)
		want := orchestrator.RefreshStart
		if off || active || ctxErr {
			want = orchestrator.RefreshSkip
		}
		if got != want {
			rt.Fatalf("ShouldStart(%v,%v,%v)=%d want %d", off, active, ctxErr, got, want)
		}
	})
}
