//go:build unix

package hubedge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestChildHandoverNestedTimeoutInvariant(t *testing.T) {
	// Default nested timeout chain MUST strictly satisfy:
	// 15s Hub/Node Hold < 20s child confirmed < 2m updateConfirmIn < 3m edge ConfirmWait.
	def := DefaultChildHandoverTimeouts()
	if def.Hold() != 15*time.Second || def.ChildConfirm() != 20*time.Second ||
		def.HubConfirm() != 2*time.Minute || def.EdgeConfirm() != 3*time.Minute {
		t.Fatalf("unexpected defaults: hold=%s child=%s hub=%s edge=%s",
			def.Hold(), def.ChildConfirm(), def.HubConfirm(), def.EdgeConfirm())
	}
	if err := ValidateChildHandoverTimeouts(def.Hold(), def.ChildConfirm(), def.HubConfirm(), def.EdgeConfirm()); err != nil {
		t.Fatalf("default nested timeouts failed validation: %v", err)
	}
	if defaultConfirmWait != DefaultEdgeConfirmWait {
		t.Fatalf("defaultConfirmWait = %s, want %s", defaultConfirmWait, DefaultEdgeConfirmWait)
	}

	badCases := []struct {
		name                             string
		hold, child, update, edgeConfirm time.Duration
	}{
		{"zero_hold", 0, 20 * time.Second, 2 * time.Minute, 3 * time.Minute},
		{"hold_eq_child", 20 * time.Second, 20 * time.Second, 2 * time.Minute, 3 * time.Minute},
		{"hold_gt_child", 25 * time.Second, 20 * time.Second, 2 * time.Minute, 3 * time.Minute},
		{"child_eq_hub", 15 * time.Second, 2 * time.Minute, 2 * time.Minute, 3 * time.Minute},
		{"hub_eq_edge", 15 * time.Second, 20 * time.Second, 3 * time.Minute, 3 * time.Minute},
		{"hub_gt_edge", 15 * time.Second, 20 * time.Second, 4 * time.Minute, 3 * time.Minute},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateChildHandoverTimeouts(tc.hold, tc.child, tc.update, tc.edgeConfirm); !errors.Is(err, ErrInvalidHandoverTimeouts) {
				t.Fatalf("ValidateChildHandoverTimeouts(%s,%s,%s,%s) = %v, want ErrInvalidHandoverTimeouts",
					tc.hold, tc.child, tc.update, tc.edgeConfirm, err)
			}
		})
	}
}

func TestChildHandoverEnvAndFlagOffNoOp(t *testing.T) {
	// Flag off: ChildHandoverEnv returns "", WithChildHandoverEnv strips stale env, InheritedChildHandoverSpec returns ok=false.
	t.Setenv(assistantwire.EnvHotHandover, "off")
	if got := ChildHandoverEnv(7, false); got != "" {
		t.Fatalf("flag off ChildHandoverEnv = %q, want empty", got)
	}
	if got := ChildHandoverEnv(7, true); got != "" {
		t.Fatalf("flag off ChildHandoverEnv(takeback) = %q, want empty", got)
	}
	base := []string{"FOO=bar", assistantwire.EnvManagerHandover + "=stale"}
	filtered := WithChildHandoverEnv(base, ChildHandoverEnv(7, false))
	if slices.Contains(filtered, assistantwire.EnvManagerHandover+"=7") || slices.Contains(filtered, assistantwire.EnvManagerHandover+"=stale") {
		t.Fatalf("flag off WithChildHandoverEnv leaked handover env: %v", filtered)
	}
	t.Setenv(assistantwire.EnvManagerHandover, "9:takeback")
	if gen, tb, ok := InheritedChildHandoverSpec(); ok || gen != 0 || tb {
		t.Fatalf("flag off InheritedChildHandoverSpec = (%d,%v,%v), want (0,false,false)", gen, tb, ok)
	}

	// Flag on: formats "<G+1>" for normal upgrade and "<G+1>:takeback" for rollback.
	t.Setenv(assistantwire.EnvHotHandover, "on")
	if got := ChildHandoverEnv(7, false); got != "7" {
		t.Fatalf("flag on ChildHandoverEnv(7, false) = %q, want 7", got)
	}
	if got := ChildHandoverEnv(7, true); got != "7:takeback" {
		t.Fatalf("flag on ChildHandoverEnv(7, true) = %q, want 7:takeback", got)
	}
	envNext := WithChildHandoverEnv(base, ChildHandoverEnv(8, false))
	if !slices.Contains(envNext, assistantwire.EnvManagerHandover+"=8") {
		t.Fatalf("expected PERSONA_MANAGER_HANDOVER=8 in %v", envNext)
	}
	envTB := WithChildHandoverEnv(envNext, ChildHandoverEnv(8, true))
	if !slices.Contains(envTB, assistantwire.EnvManagerHandover+"=8:takeback") || slices.Contains(envTB, assistantwire.EnvManagerHandover+"=8") {
		t.Fatalf("expected replaced PERSONA_MANAGER_HANDOVER=8:takeback in %v", envTB)
	}
	if gen, tb, ok := InheritedChildHandoverSpec(); !ok || gen != 9 || !tb {
		t.Fatalf("InheritedChildHandoverSpec = (%d,%v,%v), want (9,true,true)", gen, tb, ok)
	}
}

func TestSlotSwitchRollbackHandoverControlMessageAndUnconfirmedTakeBack(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")

	// 1. Verify SwitchRollbackHandover sends MsgSwitch {Kind: rollback, HandoverGen: 42, HandoverTakeBack: true}.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() {
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
	})
	slot := &Slot{
		Name:     "b",
		out:      &lineWriter{w: outW},
		activate: make(chan struct{}),
		released: make(chan struct{}),
	}
	go func() {
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var m Msg
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				slot.receive(m)
			}
		}
		slot.release()
	}()

	gotCh := make(chan Msg, 1)
	go func() {
		sc := bufio.NewScanner(outR)
		if sc.Scan() {
			var m Msg
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				gotCh <- m
				_, _ = io.WriteString(inW, `{"t":"release"}`+"\n")
			}
		}
	}()
	if err := slot.SwitchRollbackHandover(t.Context(), "/bin/v1", "/bin/v2", 1, 42); err != nil {
		t.Fatalf("SwitchRollbackHandover: %v", err)
	}
	msg := <-gotCh
	if msg.T != MsgSwitch || msg.Kind != KindRollback || msg.Binary != "/bin/v1" || msg.Prev != "/bin/v2" ||
		msg.Expect != 1 || msg.HandoverGen != 42 || !msg.HandoverTakeBack {
		t.Fatalf("unexpected rollback MsgSwitch: %+v", msg)
	}

	// 2. Verify edge.unconfirmed() clears handoverGen after restoring previous binary with takeback=true.
	te, o := edgeFixture(t, "v1")
	requireNoError(t, os.MkdirAll(o.RunDir, 0o700))
	o.ConfirmWait = time.Second
	o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
		return o.Binary, true, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	e := &edge{
		ctx:                ctx,
		gate:               make(chan struct{}),
		held:               true,
		confirmBuild:       2,
		restoreBuild:       2,
		previousBuild:      1,
		confirmHandoverGen: 42,
		confirmBy:          time.NewTimer(time.Hour),
		retryBinary:        filepath.Join(te.dir, "v2"),
		o:                  o,
	}
	t.Cleanup(func() {
		cancel()
		requireNoError(t, e.stop())
		requireReaped(t, e.current())
	})
	if err := e.unconfirmed(); err != nil {
		t.Fatalf("unconfirmed() returned %v, want nil", err)
	}
	if e.confirmHandoverGen != 0 {
		t.Fatalf("confirmHandoverGen not cleared after rollback: got %d", e.confirmHandoverGen)
	}
	// P2-6: clearConfirm() MUST clear confirmHandoverGen as well.
	e.confirmHandoverGen = 77
	e.confirmBy = time.NewTimer(time.Hour)
	e.clearConfirm()
	if e.confirmHandoverGen != 0 || e.confirmBy != nil {
		t.Fatalf("clearConfirm() did not clear confirmHandoverGen=%d confirmBy=%v", e.confirmHandoverGen, e.confirmBy)
	}
	cur := e.current()
	if cur == nil || cur.hello.Build != 1 {
		t.Fatalf("active slot after rollback = %+v, want v1 build 1", cur)
	}
}

func TestRunChildHandoverSwitchPass2Regressions(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")

	// 1. D3 active-audio deferral on non-forced update (idle=true) returns ErrBusy instead of cold-switching!
	var abortCalled bool
	err := RunChildHandoverSwitch(t.Context(), &Slot{}, "/bin/v2", 2, true, true,
		func() bool { return false },
		func(_ context.Context, method string, _ any, _ any) error {
			if method == assistantwire.MethodManagerHandoverAbort {
				abortCalled = true
				return nil
			}
			return errors.New("manager hot handover preflight: active audio stream deferral timed out")
		},
		nil, nil,
	)
	if !errors.Is(err, ErrBusy) || abortCalled {
		t.Fatalf("D3 deferral err = %v abortCalled=%v, want ErrBusy/false", err, abortCalled)
	}

	// 2. Prepare error while Hub is already holding MUST trigger abortChild + abortLocalHold fallback.
	var prepAbortCalled, localFallback bool
	err = RunChildHandoverSwitch(t.Context(), &Slot{}, "/bin/v2", 2, true, true,
		func() bool { return true },
		func(_ context.Context, method string, _ any, _ any) error {
			if method == assistantwire.MethodManagerHandoverAbort {
				prepAbortCalled = true
				return errors.New("child unreachable")
			}
			return context.DeadlineExceeded
		},
		func() { localFallback = true },
		nil,
	)
	if !errors.Is(err, ErrBusy) || !prepAbortCalled || !localFallback {
		t.Fatalf("prepare-while-holding: err=%v prepAbort=%v localFallback=%v", err, prepAbortCalled, localFallback)
	}

	// 3. Switch failure after prepare MUST invoke abortChild with prepared generation and release hold.
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() { _ = inR.Close(); _ = inW.Close(); _ = outR.Close(); _ = outW.Close() })
	slot := &Slot{Name: "a", out: &lineWriter{w: outW}, activate: make(chan struct{}), released: make(chan struct{})}
	go func() {
		sc := bufio.NewScanner(inR)
		for sc.Scan() {
			var m Msg
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				slot.receive(m)
			}
		}
		slot.release()
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		if sc.Scan() {
			raw, _ := json.Marshal(Msg{T: MsgSwitchFailed, Reason: "new slot crashed"})
			_, _ = inW.Write(append(raw, '\n'))
		}
	}()
	var gotGen int64
	err = RunChildHandoverSwitch(t.Context(), slot, "/bin/v2", 2, true, true,
		func() bool { return true },
		func(_ context.Context, method string, params, out any) error {
			if method == assistantwire.MethodManagerHandoverPrepare {
				*(out.(*assistantwire.ManagerHandoverPrepareReply)) = assistantwire.ManagerHandoverPrepareReply{OK: true, Generation: 9}
				return nil
			}
			gotGen = params.(assistantwire.ManagerHandoverAbortRequest).Generation
			return nil
		},
		nil, nil,
	)
	if err == nil || gotGen != 9 {
		t.Fatalf("switch-failure abort: err=%v gotGen=%d, want non-nil err and gen=9", err, gotGen)
	}
}

func TestUnconfirmedRollbackPropagatesHandoverTakeBackEnv(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")

	te, o := edgeFixture(t, "v1")
	requireNoError(t, os.MkdirAll(o.RunDir, 0o700))
	restored := slotScript(t, te.dir, "restored-v1", `
printf '%s' "$PERSONA_MANAGER_HANDOVER" > "$0.handover_env"
printf '%s\n' '{"t":"hello","proto":1,"build":1}' '{"t":"standby"}' >&4
if [ "$PERSONA_HUB_SLOT_ROLE" = standby ]; then IFS= read -r frame <&3 || exit 1; fi
printf '%s\n' '{"t":"ready"}' >&4
IFS= read -r frame <&3
`)
	o.ConfirmWait = time.Second
	o.RestoreUpdate = func(build int64, cause error) (string, bool, error) {
		return restored, true, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	e := &edge{
		ctx:                ctx,
		gate:               make(chan struct{}),
		held:               true,
		confirmBuild:       2,
		restoreBuild:       2,
		previousBuild:      1,
		confirmHandoverGen: 42,
		confirmBy:          time.NewTimer(time.Hour),
		o:                  o,
	}
	t.Cleanup(func() {
		cancel()
		requireNoError(t, e.stop())
		requireReaped(t, e.current())
	})

	if err := e.unconfirmed(); err != nil {
		t.Fatalf("unconfirmed() returned %v, want nil", err)
	}
	raw, err := os.ReadFile(restored + ".handover_env")
	if err != nil {
		t.Fatalf("read handover env capture: %v", err)
	}
	if got := strings.TrimSpace(string(raw)); got != "42:takeback" {
		t.Fatalf("restored binary received PERSONA_MANAGER_HANDOVER=%q, want %q", got, "42:takeback")
	}
}

func TestChildProbationTrackerFailFastAndConfirmedRespawn(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")
	t.Setenv(assistantwire.EnvManagerHandover, "7")

	// 1. One-shot probation child exits before confirming -> halts respawn, aborts hold, wakes confirm immediately!
	var tr ChildProbationTracker
	wakeCh := tr.Wake()
	var holdAborted bool
	halted := tr.ShouldHaltRespawn(true, "7", errors.New("exit status 1"), 0, false, func() { holdAborted = true }, nil)
	if !halted || !holdAborted {
		t.Fatalf("ShouldHaltRespawn = (%v, holdAborted=%v), want (true, true)", halted, holdAborted)
	}
	select {
	case <-wakeCh:
	default:
		t.Fatal("Wake() channel was not closed immediately on MarkFailed")
	}
	confirmed, why := tr.EvaluateConfirmStep(time.Now(), 7, time.Now().Add(20*time.Second), true, false, false)
	if confirmed || why == "" {
		t.Fatalf("EvaluateConfirmStep after probation exit = (%v, %q), want (false, non-empty rollback reason)", confirmed, why)
	}

	// 2. Confirmed child later crashing MUST NOT halt respawn (normal supervision restarts it).
	var trOK ChildProbationTracker
	confirmed, why = trOK.EvaluateConfirmStep(time.Now(), 7, time.Now().Add(20*time.Second), true, true, false)
	if !confirmed || why != "" || !trOK.Confirmed() {
		t.Fatalf("EvaluateConfirmStep(confirmed) = (%v, %q, trOK.Confirmed=%v)", confirmed, why, trOK.Confirmed())
	}
	if trOK.ShouldHaltRespawn(true, "7", errors.New("later crash"), 1, false, nil, nil) {
		t.Fatal("ShouldHaltRespawn halted respawn after child had already confirmed")
	}
	if trOK.WakeIf(false) != nil {
		t.Fatal("WakeIf(false) must return nil channel")
	}

	// 3. TakeBack spec ("7:takeback") or non-slot mode (canRollback=false) MUST NOT halt respawn.
	var trTB ChildProbationTracker
	if trTB.ShouldHaltRespawn(true, "7:takeback", errors.New("exit 1"), 0, false, nil, nil) {
		t.Fatal("takeback spec must not halt respawn")
	}
	if trTB.ShouldHaltRespawn(false, "7", errors.New("exit 1"), 0, false, nil, nil) {
		t.Fatal("non-slot mode (canRollback=false) must not halt respawn")
	}
}

func TestChildProbationTrackerCASMutualExclusion(t *testing.T) {
	// 1. MarkConfirmed wins first -> ShouldHaltRespawn MUST return false and NEVER call abortHold.
	var trConf ChildProbationTracker
	if !trConf.MarkConfirmed() {
		t.Fatal("MarkConfirmed on pending tracker = false, want true")
	}
	var abortCalls atomic.Int32
	if trConf.ShouldHaltRespawn(true, "7", errors.New("exit 1"), 0, false, func() { abortCalls.Add(1) }, nil) {
		t.Fatal("ShouldHaltRespawn returned true after MarkConfirmed won")
	}
	if abortCalls.Load() != 0 {
		t.Fatalf("abortHold called %d times after MarkConfirmed won, want 0", abortCalls.Load())
	}
	if failed, _ := trConf.Failed(); failed || !trConf.Confirmed() {
		t.Fatalf("unexpected state after MarkConfirmed won: failed=%v confirmed=%v", failed, trConf.Confirmed())
	}

	// 2. MarkFailed wins first -> EvaluateConfirmStep MUST return confirmed=false + rollbackReason,
	// and MarkConfirmed MUST return false.
	var trFail ChildProbationTracker
	if !trFail.MarkFailed("restore failed") {
		t.Fatal("MarkFailed on pending tracker = false, want true")
	}
	if trFail.MarkConfirmed() {
		t.Fatal("MarkConfirmed succeeded after MarkFailed won")
	}
	confirmed, why := trFail.EvaluateConfirmStep(time.Now(), 7, time.Now().Add(20*time.Second), true, true, false)
	if confirmed || !strings.Contains(why, "restore failed") {
		t.Fatalf("EvaluateConfirmStep after MarkFailed = (%v, %q), want (false, containing %q)", confirmed, why, "restore failed")
	}

	// 3. Deadline expiration locks failed terminal state -> MarkConfirmed returns false, and subsequent
	// ShouldHaltRespawn returns true without invoking abortHold again.
	var trDeadline ChildProbationTracker
	now := time.Now()
	confirmed, why = trDeadline.EvaluateConfirmStep(now, 7, now.Add(-time.Second), true, false, true)
	if confirmed || !strings.Contains(why, "did not confirm within") {
		t.Fatalf("EvaluateConfirmStep(deadline) = (%v, %q), want (false, timeout reason)", confirmed, why)
	}
	if trDeadline.MarkConfirmed() {
		t.Fatal("MarkConfirmed succeeded after deadline locked failed state")
	}
	var deadlineAbortCalls atomic.Int32
	if !trDeadline.ShouldHaltRespawn(true, "7", errors.New("exit 1"), 0, false, func() { deadlineAbortCalls.Add(1) }, nil) {
		t.Fatal("ShouldHaltRespawn returned false after deadline already locked failed state")
	}
	if deadlineAbortCalls.Load() != 0 {
		t.Fatalf("ShouldHaltRespawn called abortHold %d times after deadline already failed, want 0", deadlineAbortCalls.Load())
	}

	// 4. Concurrent -race stress test (200 rounds): ShouldHaltRespawn vs EvaluateConfirmStep MUST be strictly
	// mutually exclusive (never halt && confirmed, never !halt && !confirmed, abortHold called <= 1 time and only when halt wins).
	for round := range 200 {
		var tr ChildProbationTracker
		var abortCount atomic.Int32
		start := make(chan struct{})
		var halt, conf bool
		var rollbackWhy string
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			halt = tr.ShouldHaltRespawn(true, "7", errors.New("exit 1"), 0, false, func() { abortCount.Add(1) }, nil)
		}()
		go func() {
			defer wg.Done()
			<-start
			conf, rollbackWhy = tr.EvaluateConfirmStep(now, 7, now.Add(20*time.Second), true, true, false)
		}()
		close(start)
		wg.Wait()

		if halt == conf {
			t.Fatalf("round %d violated CAS mutual exclusion: halt=%v confirmed=%v why=%q aborts=%d",
				round, halt, conf, rollbackWhy, abortCount.Load())
		}
		failed, _ := tr.Failed()
		if conf {
			if rollbackWhy != "" || abortCount.Load() != 0 || !tr.Confirmed() || failed {
				t.Fatalf("round %d confirmed inconsistent: why=%q aborts=%d confirmed=%v failed=%v",
					round, rollbackWhy, abortCount.Load(), tr.Confirmed(), failed)
			}
		} else {
			if rollbackWhy == "" || abortCount.Load() != 1 || tr.Confirmed() || !failed {
				t.Fatalf("round %d failed inconsistent: why=%q aborts=%d confirmed=%v failed=%v",
					round, rollbackWhy, abortCount.Load(), tr.Confirmed(), failed)
			}
		}
	}
}
