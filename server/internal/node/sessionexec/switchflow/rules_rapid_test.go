package switchflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidLauncherPickPartition(t *testing.T) {
	var launcherProceed, launcherStale, launcherCancel int
	rapid.Check(t, func(rt *rapid.T) {
		d := launcherPick{
			OwnLauncher:     rapid.SampledFrom([]string{"l1", "l2"}).Draw(rt, "lmOwn"),
			FromLauncher:    rapid.SampledFrom([]string{"", "l1", "l2"}).Draw(rt, "lmFrom"),
			Requested:       rapid.SampledFrom([]string{"l1", "l2"}).Draw(rt, "lmReq"),
			OffLauncher:     rapid.Bool().Draw(rt, "lmOff"),
			Checked:         rapid.Bool().Draw(rt, "lmChecked"),
			HasWaiting:      rapid.Bool().Draw(rt, "lmHasWait"),
			WaitingLauncher: rapid.SampledFrom([]string{"", "l1", "l2"}).Draw(rt, "lmWait"),
		}
		branch := decidePick(d)
		switch branch {
		case pickProceeds:
			launcherProceed++
		case pickStale:
			launcherStale++
		case pickCancels:
			launcherCancel++
		default:
			rt.Fatalf("unknown launcher modes branch %d", branch)
		}
		if d.FromLauncher != "" && d.FromLauncher != d.OwnLauncher && branch != pickStale {
			rt.Fatalf("stale FromLauncher %q != OwnLauncher %q yielded branch %d", d.FromLauncher, d.OwnLauncher, branch)
		}
	})
	if launcherProceed == 0 || launcherStale == 0 || launcherCancel == 0 {
		t.Fatalf("insufficient partition coverage: proceed=%d stale=%d cancel=%d", launcherProceed, launcherStale, launcherCancel)
	}
}

func TestHistoryIsolationAndUncodedErrors(t *testing.T) {
	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	// withEngineHistory must clone legs so post-call mutation cannot corrupt ctx.
	legs := []proto.EngineLeg{{SessionID: "s1", Agent: "claude", Until: base}}
	ctx := withEngineHistory(context.Background(), legs)
	legs[0].SessionID = "mutated"
	gotLegs, ok := EngineHistoryOf(ctx)
	if !ok || len(gotLegs) != 1 || gotLegs[0].SessionID != "s1" {
		t.Fatalf("WithEngineHistory aliased caller slice: got %+v", gotLegs)
	}

	if err := AsSwitchError(nil, nil); err != nil {
		t.Fatalf("AsSwitchError(nil, nil) = %v", err)
	}
	sampleErr := errors.New("boom")
	if err := AsSwitchError(sampleErr, nil); err != sampleErr {
		t.Fatalf("AsSwitchError(err, nil) = %v", err)
	}
}
