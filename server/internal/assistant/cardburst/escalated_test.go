package cardburst

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestEscalateAndDecisionPushLevels(t *testing.T) {
	for why, want := range map[string]string{
		WhyIrreversible: "P0", WhyVisible: "P0", WhyOnlyOwnerKnow: "P0",
		WhyPriority: "P1", WhyAcceptance: "P1", "": "P1",
	} {
		if got := EscalateLevel(why, false); got != want {
			t.Errorf("EscalateLevel(%q, false) = %s, want %s", why, got, want)
		}
		if got := EscalateLevel(why, true); got != "P0" {
			t.Errorf("EscalateLevel(%q, true) = %s", why, got)
		}
	}
	wantDec := map[string]string{
		WhyPriority: assistantwire.LevelP1, WhyIrreversible: assistantwire.LevelP0,
		WhyVisible: assistantwire.LevelP0, WhyAcceptance: assistantwire.LevelP0,
		WhyOnlyOwnerKnow: assistantwire.LevelP0, "": assistantwire.LevelP0,
	}
	for _, why := range WhyOwners {
		if _, ok := wantDec[why]; !ok {
			t.Errorf("why_owner %q missing push level", why)
		}
	}
	for why, want := range wantDec {
		if got := DecisionPushLevel(why); got != want {
			t.Errorf("DecisionPushLevel(%q) = %q, want %q", why, got, want)
		}
	}

	now := time.Now()
	snap := PruneAndSnapshotEscalated(now, time.Hour, time.Hour, 2, 2,
		func(keep func(string, string, time.Time, bool, string, string, string, bool) bool) {
			keep("live", "t1", now.Add(-time.Minute), false, "", "", "", false)
			keep("old", "t2", now.Add(-3*time.Hour), false, "", "", "", false)
		},
		func(keep func(string, time.Time) bool) {
			keep("fp1", now.Add(-time.Minute))
			keep("old", now.Add(-3*time.Hour))
		},
	)
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var stored EscalatedSnapshot
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	gotIDs := map[string]bool{}
	gotFPs := map[string]time.Time{}
	RestoreEscalated(stored, now, time.Hour, time.Hour,
		func(id string) bool { return gotIDs[id] },
		func(id, _ string, _ time.Time, explicit bool, _, _, _ string, _ bool) { gotIDs[id] = explicit },
		func(fp string) bool { _, ok := gotFPs[fp]; return ok },
		func(fp string, at time.Time) { gotFPs[fp] = at },
	)
	if !gotIDs["live"] || len(gotIDs) != 1 || len(gotFPs) != 1 {
		t.Fatalf("RestoreEscalated = ids:%+v fps:%+v", gotIDs, gotFPs)
	}
}
