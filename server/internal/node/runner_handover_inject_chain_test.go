//go:build !windows

package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

// TestVerifyInjectionRollsBackAndRecovers exercises the rollback path at the node wiring level: with the explicit
// drill switch set, the taking-over image's Resume fails at Verify with the injected synthetic mismatch, the update
// stays unconfirmed and its report records the rollback; the watchdog-restored previous image then takes the same
// generation back with TakeBack (which does not run the Verify hook), the runner and conversation are fully
// recovered, and a new turn reaches the same CLI. All data is synthetic and local.
func TestVerifyInjectionRollsBackAndRecovers(t *testing.T) {
	t.Setenv(handover.VerifyFaultEnv, "1")
	resetRunnerHandover(t)
	dir, err := os.MkdirTemp("", "handover-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	a := residentFixture(t, dir, "v1")
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLI, 0o700)
	id := newUUID()
	p, err := a.n.spawnClaude(id, t.TempDir(), "claude", false, false, cliExec())
	if err != nil {
		t.Fatal(err)
	}
	if p.runner == nil {
		t.Fatal("the synthetic conversation is not runner-hosted")
	}
	a.n.mu.Lock()
	a.n.processes.Register(id, "", p)
	a.n.mu.Unlock()
	if err := p.control(ctx, map[string]any{"subtype": "set_permission_mode", "mode": "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.stdin.Write([]byte(`{"type":"user"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "first turn answered on the old image", func() bool { return deltaHellos(a) >= 1 })
	meta := p.runner.meta

	runnerHandover.Lock()
	runnerHandover.dataDir = dir
	runnerHandover.Unlock()
	if err := recordHotCommit(dir, "u-fault", "v2", "v1"); err != nil {
		t.Fatal(err)
	}
	recordRunnersOnce(a.n.keeper())
	exitHot(t, a, "u-fault")

	store := handover.NewStore(runnerHandoverStoreDir(dir))
	snap, err := store.Current()
	if err != nil || snap.Generation != 1 || snap.Update != "u-fault" || len(snap.Entries) != 1 {
		t.Fatalf("generation written at the exit: %+v (%v)", snap, err)
	}
	if !(osproc.ProcIdentity{Start: meta.StartTime}).StillIs(meta.PID) {
		t.Fatal("the hot exit stopped the runner instead of handing it over")
	}
	if committed, _ := store.Committed(); committed != 0 {
		t.Fatalf("generation committed before the new image took it: %d", committed)
	}

	// The new image (the candidate image under test) starts and runs Resume with the injected Verify fault.
	runnerHandover.Lock()
	runnerHandover.dataDir = ""
	runnerHandover.Unlock()
	b := residentFixture(t, dir, "v2")
	adoptOrReclaimRunnersIn(ctx, dir, "v2", func(string, ...any) {})
	b.n.installRunnerAdoptions()
	br := b.n.handoverReport()
	if br == nil || br.Outcome != sessionhost.OutcomeRolledBack || br.FailedStage != sessionhost.StageVerify {
		t.Fatalf("the injected mismatch must roll the Resume back at Verify: %+v", br)
	}
	if !strings.Contains(br.Cause, handover.VerifyFaultEnv) {
		t.Fatalf("the rollback cause %q does not name the injection switch", br.Cause)
	}
	if err := runnerHandoverConfirmable("v2"); !errors.Is(err, errRunnerHandoverIncomplete) {
		t.Fatalf("node.update.confirm must stay refused after the injected rollback: %v", err)
	}
	if committed, _ := store.Committed(); committed != 0 {
		t.Fatalf("the failed Resume must not commit generation 1: %d", committed)
	}

	// The update watchdog restores the previous image (version v1); its TakeBack recovers the same generation.
	c := residentFixture(t, dir, "v1")
	adoptOrReclaimRunnersIn(ctx, dir, "v1", func(string, ...any) {})
	c.n.installRunnerAdoptions()
	again := c.n.keeper().adopt(c.n)
	c.n.resumeAssistants(again)
	if len(again) != 1 || again[0].id != id {
		t.Fatalf("the restored image adopted %v, want the synthetic conversation %s", again, id)
	}
	cr := c.n.handoverReport()
	if cr == nil || cr.Outcome != sessionhost.OutcomeRolledBack || cr.Generation != 1 ||
		cr.Before != 1 || cr.Reattached != 1 || cr.FailedStage != "" {
		t.Fatalf("the restored image's TakeBack report %+v", cr)
	}
	if committed, _ := store.Committed(); committed != 1 {
		t.Fatalf("the TakeBack must commit generation 1 after recovery: %d", committed)
	}
	q := again[0]
	if _, err := q.stdin.Write([]byte(`{"type":"user"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	cliWait(t, "a turn through the restored image", func() bool { return deltaHellos(c) >= 1 })

	q.stop()
	select {
	case <-q.exited:
	case <-ctx.Done():
		t.Fatal("the recovered conversation did not stop")
	}
	waitWithin(t, 15*time.Second, "runner gone and its names removed", func() bool {
		_, err := os.Stat(runnerRecordPath(dir, id))
		return errors.Is(err, os.ErrNotExist) && !(osproc.ProcIdentity{Start: meta.StartTime}).StillIs(meta.PID)
	})
}
