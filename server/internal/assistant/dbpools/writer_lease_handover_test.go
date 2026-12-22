package dbpools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
)

func registerTestParticipant(reg *writerlease.HandoverRegistry, state *atomic.Pointer[string]) {
	reg.Register(writerlease.NewParticipant("test_class_c",
		func(context.Context) (int, []byte, error) {
			v := ""
			if p := state.Load(); p != nil {
				v = *p
			}
			return 1, []byte(v), nil
		},
		func(_ context.Context, _ int, payload []byte) error {
			cp := string(payload)
			state.Store(&cp)
			return nil
		},
	))
}

func TestHotHandoverPostgresHappyPathZero503AndOverlayFlush(t *testing.T) {
	parentDB, childDB := twoManagerStores(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// 1. Parent acquires writer lease (epoch=1) and starts live WriterLeaseSession.
	parentLost := atomic.Int32{}
	parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-mgr", 5*time.Second, 20*time.Millisecond, time.Second, func() {
		parentLost.Add(1)
	}, nil)
	if err != nil {
		t.Fatalf("parent StartWriterLeaseSession: %v", err)
	}
	defer parentSess.StopAndRelease()
	startEpoch := parentSess.Epoch()
	if startEpoch <= 0 {
		t.Fatalf("parent epoch = %d, want > 0", startEpoch)
	}

	// Parent holds Class-C state + D3 active audio stream that finishes during Preflight deferral.
	var parentWatch writerlease.Watch
	releaseAudio, ok := parentWatch.EnterAudioStream()
	if !ok {
		t.Fatal("EnterAudioStream rejected before freeze")
	}
	var parentState atomic.Pointer[string]
	initVal := "class-c-payload-v1"
	parentState.Store(&initVal)
	registerTestParticipant(parentWatch.Handover(), &parentState)

	// Real bus.HandoverHold simulates Hub's 15s hold & FIFO replay during handover.
	var hubHold bus.HandoverHold
	defer hubHold.Close()

	var nodePhasesMu sync.Mutex
	var nodePhases []assistantwire.HandoverPhase
	var heldWaitersDone []chan error

	// Release the active D3 audio stream once preflight starts polling.
	var audioReleased atomic.Bool
	poolProbed := atomic.Bool{}

	coord := NewHandoverCoordinator(parentDB, parentSess, &parentWatch, "parent-mgr", 5*time.Second).
		WithForceEnabled(true).
		WithTimings(10*time.Millisecond, 2*time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 5*time.Second).
		WithPoolProbe(func(ctx context.Context) error {
			poolProbed.Store(true)
			var dummy any
			_, err := parentDB.Setting(ctx, "assistant.probe", &dummy)
			return err
		}).
		WithActiveAudioStreams(func() int {
			if !audioReleased.Swap(true) {
				go releaseAudio()
			}
			return 0
		}).
		WithHubNotifier(func(_ context.Context, msg assistantwire.ManagerHandover) error {
			switch {
			case msg.Phase.IsBegin():
				_ = hubHold.Begin("assistant", msg.Epoch, msg.ExpectedNextEpoch, time.Duration(msg.HoldMS)*time.Millisecond, nil)
				// Queue 3 concurrent requests onto Hub hold while handover is running.
				for range 3 {
					ch := make(chan error, 1)
					heldWaitersDone = append(heldWaitersDone, ch)
					go func(done chan error) {
						_, werr := hubHold.Wait(t.Context(), "assistant")
						done <- werr
					}(ch)
				}
				deadline := time.Now().Add(2 * time.Second)
				for hubHold.Stats("assistant").Waiters() < 3 {
					if time.Now().After(deadline) {
						t.Fatal("hub hold waiters did not register")
					}
					runtime.Gosched()
				}
			case msg.Phase.IsConfirmed():
				_ = hubHold.Confirm("assistant", msg.Epoch)
			case msg.Phase.IsAborted():
				_ = hubHold.Abort("assistant", msg.Epoch)
			}
			return nil
		}).
		WithNodesNotifier(func(_ context.Context, msg assistantwire.ManagerHandover) int {
			nodePhasesMu.Lock()
			nodePhases = append(nodePhases, msg.Phase)
			nodePhasesMu.Unlock()
			return 1
		}).
		WithSnapshotHooks(
			func(sctx context.Context, succTok, tbTok string) (int64, error) {
				return parentWatch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
			},
			func(sctx context.Context, gen int64) error {
				return parentWatch.Handover().MarkRolledBack(sctx, parentDB, gen)
			},
		)

	var childRes *ChildStageAResult
	var childWatch writerlease.Watch
	var childState atomic.Pointer[string]
	registerTestParticipant(childWatch.Handover(), &childState)
	var stageBArmed atomic.Bool
	var sawNonWhitelistedProbationErr atomic.Bool

	outcome, err := coord.RunParentHandover(ctx, func(childCtx context.Context, prep *PreparedHandover) error {
		// Parent MUST be frozen in DB already: writing with old parent lease fails with ErrWriterLeaseLost!
		if perr := parentDB.PutSetting(childCtx, "assistant.parent_stale_write", map[string]any{"bad": true}); !errors.Is(perr, db.ErrWriterLeaseLost) {
			t.Fatalf("frozen parent DB write err = %v, want ErrWriterLeaseLost", perr)
		}
		// Parent's background renewal must NOT have fired onLost (PauseRenewal prevented false loss!).
		if parentLost.Load() != 0 {
			t.Fatalf("parent onLost fired during handover! count=%d", parentLost.Load())
		}
		// New D3 audio streams MUST be rejected while frozen.
		if _, admitted := parentWatch.EnterAudioStream(); admitted {
			t.Fatal("D3 audio stream admitted while handover freeze is active")
		}

		// Launch child Stage-A Probation -> Verify -> Atomic Confirm.
		cfg := NewChildStageAConfig(childDB, "child-mgr", 5*time.Second, time.Second).
			WithForceEnabled(true).
			WithOverlayKeys("assistant.stage_a_boot").
			WithSnapshotHooks(
				func(rctx context.Context, gen int64) (string, string, bool, error) {
					st, tb, _, _, _, found, rerr := childWatch.Handover().ReadHandoverTokens(rctx, childDB, gen)
					return st, tb, found, rerr
				},
				func(rctx context.Context) (int64, error) {
					return childWatch.Handover().RestoreLatest(rctx, childDB, nil)
				},
				func(rctx context.Context, gen int64) error {
					return childWatch.Handover().ConfirmGeneration(rctx, childDB, gen)
				},
				func(rctx context.Context, gen int64) error {
					return childWatch.Handover().MarkRolledBack(rctx, childDB, gen)
				},
			).
			WithProbationHooks(
				func(_ context.Context, sess *WriterLeaseSession) error {
					// Child gate MUST be in enforced probation mode during Stage A.
					if !sess.Gate().Snapshot().State().IsProbation() {
						t.Fatalf("child gate state = %s, want probation", sess.Gate().Snapshot().State())
					}
					// Stage-B timers MUST NOT be armed yet!
					if stageBArmed.Load() {
						t.Fatal("Stage-B timers armed prematurely during Stage A")
					}
					// Class-C snapshot MUST already be restored in memory (without confirming generation yet!).
					if p := childState.Load(); p == nil || *p != initVal {
						t.Fatalf("child Class-C state = %v, want %q", p, initVal)
					}
					// Whitelisted write buffers into Stage-A overlay with ZERO PG writes.
					if err := childDB.PutSetting(t.Context(), "assistant.stage_a_boot", map[string]any{"booted": true}); err != nil {
						t.Fatalf("whitelisted Stage-A overlay write failed: %v", err)
					}
					// Non-whitelisted write MUST be rejected by Postgres with ErrWriterLeaseProbation!
					if nerr := childDB.PutSetting(t.Context(), "assistant.unlisted_mutation", map[string]any{"x": 1}); errors.Is(nerr, db.ErrWriterLeaseProbation) {
						sawNonWhitelistedProbationErr.Store(true)
					} else {
						t.Fatalf("non-whitelisted Stage-A write err = %v, want ErrWriterLeaseProbation", nerr)
					}
					return nil
				},
				func() bool { return true },
				nil,
				nil,
				func() { stageBArmed.Store(true) },
			).
			WithNotifiers(
				func(_ context.Context, msg assistantwire.ManagerHandover) error {
					_ = hubHold.Confirm("assistant", msg.Epoch)
					return nil
				},
				func(_ context.Context, msg assistantwire.ManagerHandover) int {
					nodePhasesMu.Lock()
					nodePhases = append(nodePhases, msg.Phase)
					nodePhasesMu.Unlock()
					return 1
				},
			)
		var rerr error
		childRes, rerr = RunChildStageA(childCtx, prep.Generation(), false, cfg)
		return rerr
	})
	if err != nil {
		t.Fatalf("RunParentHandover err = %v", err)
	}
	defer childRes.Session().StopAndRelease()

	if !poolProbed.Load() || !sawNonWhitelistedProbationErr.Load() || !stageBArmed.Load() {
		t.Fatalf("invariant flags: poolProbed=%v probationGuard=%v stageBArmed=%v",
			poolProbed.Load(), sawNonWhitelistedProbationErr.Load(), stageBArmed.Load())
	}
	if !outcome.Confirmed() || outcome.RolledBack() || outcome.Epoch() != startEpoch+1 || childRes.Epoch() != startEpoch+1 {
		t.Fatalf("unexpected outcome=%+v childEpoch=%d want epoch=%d", outcome, childRes.Epoch(), startEpoch+1)
	}
	if !childRes.Session().Gate().Snapshot().State().IsOpen() {
		t.Fatalf("child gate state after Confirm = %s, want open", childRes.Session().Gate().Snapshot().State())
	}
	// Overlay write flushed atomically to Postgres during Confirm!
	var persisted map[string]any
	found, err := childDB.Setting(ctx, "assistant.stage_a_boot", &persisted)
	if err != nil || !found || persisted["booted"] != true {
		t.Fatalf("flushed overlay setting = (found=%v val=%v err=%v), want booted=true", found, persisted, err)
	}
	// One-time tokens must be wiped from assistant.handover after Confirm!
	sTok, tTok, _, _, confirmed, okFound, err := childWatch.Handover().ReadHandoverTokens(ctx, childDB, outcome.Generation())
	if err != nil || !okFound || !confirmed || sTok != "" || tTok != "" {
		t.Fatalf("post-confirm tokens = (s=%q t=%q confirmed=%v found=%v err=%v), want wiped & confirmed",
			sTok, tTok, confirmed, okFound, err)
	}
	// All 3 Hub held waiters MUST have completed with 0 errors (0 503s!).
	for i, ch := range heldWaitersDone {
		select {
		case werr := <-ch:
			if werr != nil {
				t.Fatalf("held waiter %d err = %v, want nil (0 503s)", i, werr)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("held waiter %d did not resume after Confirm", i)
		}
	}
	// Nodes observed begin -> confirmed.
	nodePhasesMu.Lock()
	if len(nodePhases) != 2 || !nodePhases[0].IsBegin() || !nodePhases[1].IsConfirmed() {
		t.Fatalf("node phases = %v, want [begin confirmed]", nodePhases)
	}
	nodePhasesMu.Unlock()
}

func TestHotHandoverPostgresAutomaticTakeBackAtEveryFailureStep(t *testing.T) {
	t.Run("pre_adopt_spawn_failure", func(t *testing.T) {
		parentDB, _ := twoManagerStores(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-pre", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()
		startEpoch := parentSess.Epoch()

		var watch writerlease.Watch
		var hubHold bus.HandoverHold
		defer hubHold.Close()
		var heldCh chan error

		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-pre", 5*time.Second).
			WithForceEnabled(true).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithHubNotifier(func(_ context.Context, msg assistantwire.ManagerHandover) error {
				if msg.Phase.IsBegin() {
					_ = hubHold.Begin("assistant", msg.Epoch, msg.ExpectedNextEpoch, 5*time.Second, nil)
					heldCh = make(chan error, 1)
					go func() {
						_, werr := hubHold.Wait(t.Context(), "assistant")
						heldCh <- werr
					}()
					deadline := time.Now().Add(2 * time.Second)
					for hubHold.Stats("assistant").Waiters() < 1 && time.Now().Before(deadline) {
						runtime.Gosched()
					}
				} else if msg.Phase.IsAborted() {
					_ = hubHold.Abort("assistant", msg.Epoch)
				}
				return nil
			}).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return watch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				func(sctx context.Context, gen int64) error {
					return watch.Handover().MarkRolledBack(sctx, parentDB, gen)
				},
			)

		spawnErr := errors.New("execve: no such file")
		outcome, err := coord.RunParentHandover(ctx, func(_ context.Context, _ *PreparedHandover) error {
			return spawnErr
		})
		if !errors.Is(err, spawnErr) {
			t.Fatalf("err = %v, want %v", err, spawnErr)
		}
		if outcome.Confirmed() || !outcome.RolledBack() || outcome.Epoch() != startEpoch+1 {
			t.Fatalf("pre-adopt rollback outcome = %+v, want rolledBack epoch=%d", outcome, startEpoch+1)
		}
		// Parent resumed with new lease, gate open, D3 reopened, Hub waiter unblocked with 0 503s!
		if parentSess.Epoch() != startEpoch+1 || !parentSess.Gate().Snapshot().State().IsOpen() {
			t.Fatalf("parent post-takeback epoch=%d gate=%s", parentSess.Epoch(), parentSess.Gate().Snapshot().State())
		}
		if err := parentDB.PutSetting(ctx, "assistant.post_takeback_ok", map[string]any{"ok": true}); err != nil {
			t.Fatalf("parent write after pre-adopt TakeBack failed: %v", err)
		}
		if werr := <-heldCh; werr != nil {
			t.Fatalf("held request after pre-adopt TakeBack err = %v, want nil (0 503)", werr)
		}
		if rel, ok := watch.EnterAudioStream(); !ok {
			t.Fatal("D3 admission not reopened after TakeBack")
		} else {
			rel()
		}
	})

	t.Run("post_adopt_stage_a_failure_and_overlay_discard", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-post", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()
		startEpoch := parentSess.Epoch()

		var watch writerlease.Watch
		var hubHold bus.HandoverHold
		defer hubHold.Close()

		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-post", 5*time.Second).
			WithForceEnabled(true).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithHubNotifier(func(_ context.Context, msg assistantwire.ManagerHandover) error {
				if msg.Phase.IsBegin() {
					_ = hubHold.Begin("assistant", msg.Epoch, msg.ExpectedNextEpoch, 5*time.Second, nil)
				} else if msg.Phase.IsAborted() {
					_ = hubHold.Abort("assistant", msg.Epoch)
				}
				return nil
			}).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return watch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				func(sctx context.Context, gen int64) error {
					return watch.Handover().MarkRolledBack(sctx, parentDB, gen)
				},
			)

		var leakedProbLease *db.ManagerWriterLease
		outcome, err := coord.RunParentHandover(ctx, func(childCtx context.Context, prep *PreparedHandover) error {
			cfg := NewChildStageAConfig(childDB, "child-bad", 5*time.Second, time.Second).
				WithForceEnabled(true).
				WithOverlayKeys("assistant.discarded_overlay").
				WithSnapshotHooks(
					func(rctx context.Context, gen int64) (string, string, bool, error) {
						st, tb, _, _, _, found, rerr := watch.Handover().ReadHandoverTokens(rctx, childDB, gen)
						return st, tb, found, rerr
					},
					nil, nil, nil,
				).
				WithProbationHooks(
					func(_ context.Context, sess *WriterLeaseSession) error {
						leakedProbLease = sess.Handle().Current()
						// Child buffers an overlay write in Stage A, then fails self-check!
						return childDB.PutSetting(t.Context(), "assistant.discarded_overlay", map[string]any{"dirty": true})
					},
					nil, nil,
					func(_ context.Context, _ *WriterLeaseSession) error {
						return errors.New("stage-a self-check failed")
					},
					nil,
				)
			_, rerr := RunChildStageA(childCtx, prep.Generation(), false, cfg)
			return rerr
		})
		if !errors.Is(err, ErrHandoverStageAVerifyFailed) {
			t.Fatalf("err = %v, want ErrHandoverStageAVerifyFailed", err)
		}
		// Epoch advanced startEpoch -> startEpoch+1 (adopt) -> startEpoch+2 (TakeBack)!
		if !outcome.RolledBack() || outcome.Epoch() != startEpoch+2 {
			t.Fatalf("post-adopt rollback outcome = %+v, want rolledBack epoch=%d", outcome, startEpoch+2)
		}
		if parentSess.Epoch() != startEpoch+2 || !parentSess.Gate().Snapshot().State().IsOpen() {
			t.Fatalf("parent epoch=%d gate=%s", parentSess.Epoch(), parentSess.Gate().Snapshot().State())
		}
		// Child's buffered overlay write MUST have been discarded (NOT persisted in Postgres!).
		var dirty map[string]any
		found, serr := parentDB.Setting(ctx, "assistant.discarded_overlay", &dirty)
		if serr != nil || found {
			t.Fatalf("discarded overlay leaked into Postgres: found=%v val=%v err=%v", found, dirty, serr)
		}
		// Failed child MUST be permanently fenced in Postgres and on Hub!
		if cerr := childDB.ConfirmManagerWriterLease(ctx, leakedProbLease, nil); !errors.Is(cerr, db.ErrWriterLeaseLost) {
			t.Fatalf("failed child late Confirm err = %v, want ErrWriterLeaseLost", cerr)
		}
		if ok, high := hubHold.CheckWriterEpoch("assistant", leakedProbLease.Epoch); ok || high != startEpoch+2 {
			t.Fatalf("Hub watermark did not fence failed child epoch %d: high=%d ok=%v", leakedProbLease.Epoch, high, ok)
		}
		// Parent writes work normally at e+2!
		if err := parentDB.PutSetting(ctx, "assistant.parent_resumed_e2", map[string]any{"epoch": startEpoch + 2}); err != nil {
			t.Fatalf("parent write at e+2 failed: %v", err)
		}
	})

	t.Run("confirm_timeout_triggers_takeback_and_fences_late_child", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-to", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()
		startEpoch := parentSess.Epoch()

		var watch writerlease.Watch
		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-to", 5*time.Second).
			WithForceEnabled(true).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 60*time.Millisecond).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return watch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				func(sctx context.Context, gen int64) error {
					return watch.Handover().MarkRolledBack(sctx, parentDB, gen)
				},
			)

		var adoptedLease *db.ManagerWriterLease
		outcome, err := coord.RunParentHandover(ctx, func(childCtx context.Context, prep *PreparedHandover) error {
			// Child adopts probation lease, then stalls until childCtx (60ms confirm budget) expires.
			l, aerr := childDB.AdoptManagerWriterLease(db.Control(childCtx), "child-stalled", prep.SuccessorToken(), 5*time.Second)
			if aerr != nil {
				return aerr
			}
			adoptedLease = l
			<-childCtx.Done()
			return childCtx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("confirm timeout err = %v, want context.DeadlineExceeded", err)
		}
		if !outcome.RolledBack() || outcome.Epoch() != startEpoch+2 {
			t.Fatalf("timeout rollback outcome = %+v, want rolledBack epoch=%d", outcome, startEpoch+2)
		}
		// Late Confirm from stalled child MUST be rejected with ErrWriterLeaseLost.
		if cerr := childDB.ConfirmManagerWriterLease(ctx, adoptedLease, nil); !errors.Is(cerr, db.ErrWriterLeaseLost) {
			t.Fatalf("stalled child late Confirm err = %v, want ErrWriterLeaseLost", cerr)
		}
	})

	t.Run("drain_timeout_aborts_cleanly_pre_lease", func(t *testing.T) {
		parentDB, _ := twoManagerStores(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-drain", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()
		startEpoch := parentSess.Epoch()

		var watch writerlease.Watch
		var resumed atomic.Bool
		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-drain", 5*time.Second).
			WithForceEnabled(true).
			WithTimings(10*time.Millisecond, time.Second, 25*time.Millisecond, 5*time.Second, 30*time.Second, time.Second).
			WithDrainers(
				func(dctx context.Context) bool {
					<-dctx.Done()
					return false
				},
				nil, nil, nil,
			).
			WithResumeAfterAbort(func(context.Context) { resumed.Store(true) })

		if _, err := coord.FreezeAndPrepare(ctx); !errors.Is(err, ErrHandoverDrainTimeout) {
			t.Fatalf("drain timeout err = %v, want ErrHandoverDrainTimeout", err)
		}
		if !resumed.Load() || parentSess.Epoch() != startEpoch || !parentSess.Gate().Snapshot().State().IsOpen() {
			t.Fatalf("parent did not thaw cleanly after drain timeout: resumed=%v epoch=%d gate=%s",
				resumed.Load(), parentSess.Epoch(), parentSess.Gate().Snapshot().State())
		}
	})
}

func TestHotHandoverChildTakeBackModeAndFlagOffNoOp(t *testing.T) {
	parentDB, takebackDB := twoManagerStores(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// 1. Flag off -> Preflight, RunChildStageA return ErrHotHandoverDisabled; StartMainWriterLeaseSession ignores handover env.
	t.Setenv(assistantwire.EnvHotHandover, "off")
	t.Setenv(assistantwire.EnvManagerHandover, "99")

	start, err := StartMainWriterLeaseSession(ctx, parentDB, parentDB, "parent-off", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
	if err != nil {
		t.Fatalf("StartMainWriterLeaseSession with flag off: %v", err)
	}
	sess := start.Session()
	defer sess.StopAndRelease()
	if start.HandoverGen() != 0 || start.InProbation() || start.TakeBack() || sess.Handle().Current().Probation {
		t.Fatalf("flag off should do normal acquire: gen=%d inProb=%v tb=%v leaseProb=%v",
			start.HandoverGen(), start.InProbation(), start.TakeBack(), sess.Handle().Current().Probation)
	}

	var watch writerlease.Watch
	coordOff := NewHandoverCoordinator(parentDB, sess, &watch, "parent-off", 5*time.Second)
	if err := coordOff.Preflight(ctx); !errors.Is(err, ErrHotHandoverDisabled) {
		t.Fatalf("Preflight with flag off = %v, want ErrHotHandoverDisabled", err)
	}
	if _, err := RunChildStageA(ctx, 1, false, NewChildStageAConfig(takebackDB, "child-off", 5*time.Second, time.Second)); !errors.Is(err, ErrHotHandoverDisabled) {
		t.Fatalf("RunChildStageA with flag off = %v, want ErrHotHandoverDisabled", err)
	}

	// 2. Child-mode <G+1>:takeback drill: parent prepares handover, child crashes after Adopt,
	//    then a freshly restarted parent starts with takeBack=true and reclaims epoch e+2 cleanly!
	t.Setenv(assistantwire.EnvHotHandover, "on")
	coord := NewHandoverCoordinator(parentDB, sess, &watch, "parent-off", 5*time.Second).
		WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
		WithSnapshotHooks(
			func(sctx context.Context, succTok, tbTok string) (int64, error) {
				return watch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, sess.Epoch(), "v1", succTok, tbTok, nil)
			},
			func(sctx context.Context, gen int64) error {
				return watch.Handover().MarkRolledBack(sctx, parentDB, gen)
			},
		)
	prep, err := coord.FreezeAndPrepare(ctx)
	if err != nil {
		t.Fatalf("FreezeAndPrepare: %v", err)
	}
	if _, err := takebackDB.AdoptManagerWriterLease(db.Control(ctx), "doomed-child", prep.SuccessorToken(), 5*time.Second); err != nil {
		t.Fatalf("doomed child Adopt: %v", err)
	}
	sess.SetSkipRelease(true)

	tbCfg := NewChildStageAConfig(takebackDB, "restored-parent", 5*time.Second, time.Second).
		WithSnapshotHooks(
			func(rctx context.Context, g int64) (string, string, bool, error) {
				st, tb, _, _, _, found, rerr := watch.Handover().ReadHandoverTokens(rctx, takebackDB, g)
				return st, tb, found, rerr
			},
			func(rctx context.Context) (int64, error) {
				return watch.Handover().RestoreLatest(rctx, takebackDB, nil)
			},
			nil,
			func(rctx context.Context, g int64) error {
				return watch.Handover().MarkRolledBack(rctx, takebackDB, g)
			},
		)
	tbRes, err := RunChildStageA(ctx, prep.Generation(), true, tbCfg)
	if err != nil {
		t.Fatalf("RunChildStageA(takeBack=true): %v", err)
	}
	defer tbRes.Session().StopAndRelease()
	if !tbRes.TookBack() || tbRes.Epoch() != prep.FromEpoch()+2 || tbRes.Session().Handle().Current().Probation {
		t.Fatalf("unexpected child takeback result: tookBack=%v epoch=%d want=%d probation=%v",
			tbRes.TookBack(), tbRes.Epoch(), prep.FromEpoch()+2, tbRes.Session().Handle().Current().Probation)
	}
}

type ambiguousHandoverStore struct {
	HandoverLeaseStore
	failOnce atomic.Bool
}

func (s *ambiguousHandoverStore) HandoverManagerWriterLease(ctx context.Context, cur *db.ManagerWriterLease, successorToken, takeBackToken string, handoverTTL time.Duration) error {
	if err := s.HandoverLeaseStore.HandoverManagerWriterLease(ctx, cur, successorToken, takeBackToken, handoverTTL); err != nil {
		return err
	}
	if s.failOnce.Swap(false) {
		return errors.New("simulated post-commit transport reset")
	}
	return nil
}

func TestHotHandoverPass1RegressionsPostgres(t *testing.T) {
	t.Run("P0_1_env_consumed_once_and_missing_or_expired_falls_back", func(t *testing.T) {
		store, _ := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		t.Setenv(assistantwire.EnvManagerHandover, "42")

		start, err := StartMainWriterLeaseSession(t.Context(), store, store, "mgr-fallback", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatalf("StartMainWriterLeaseSession fallback err = %v, want nil", err)
		}
		defer start.Session().StopAndRelease()
		if start.InProbation() || start.TakeBack() || start.HandoverGen() != 0 {
			t.Fatalf("expected clean fallback, got gen=%d prob=%v tb=%v", start.HandoverGen(), start.InProbation(), start.TakeBack())
		}
		if got := os.Getenv(assistantwire.EnvManagerHandover); got != "" {
			t.Fatalf("PERSONA_MANAGER_HANDOVER was not unset on consumption: %q", got)
		}
	})

	t.Run("P0_2_child_takeback_binds_lease_and_restores_class_c_before_mark_rolled_back", func(t *testing.T) {
		parentDB, tbDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-p02", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var parentWatch writerlease.Watch
		var parentState atomic.Pointer[string]
		wantVal := "class-c-must-survive-takeback"
		parentState.Store(&wantVal)
		registerTestParticipant(parentWatch.Handover(), &parentState)

		coord := NewHandoverCoordinator(parentDB, parentSess, &parentWatch, "parent-p02", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return parentWatch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				func(sctx context.Context, gen int64) error {
					return parentWatch.Handover().MarkRolledBack(sctx, parentDB, gen)
				},
			)
		prep, err := coord.FreezeAndPrepare(ctx)
		if err != nil {
			t.Fatalf("FreezeAndPrepare: %v", err)
		}
		// Child adopts then crashes.
		if _, err := tbDB.AdoptManagerWriterLease(db.Control(ctx), "doomed-child-p02", prep.SuccessorToken(), 5*time.Second); err != nil {
			t.Fatalf("child Adopt: %v", err)
		}
		parentSess.SetSkipRelease(true)

		// TakeBack starts via StartMainWriterLeaseSession with <G+1>:takeback.
		t.Setenv(assistantwire.EnvManagerHandover, assistantwire.FormatHandoverSpec(prep.Generation(), true))
		tbStart, err := StartMainWriterLeaseSession(ctx, tbDB, tbDB, "parent-p02-reborn", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatalf("StartMainWriterLeaseSession(takeback): %v", err)
		}
		defer tbStart.Session().StopAndRelease()
		if !tbStart.TakeBack() || tbStart.InProbation() || tbStart.HandoverGen() != prep.Generation() {
			t.Fatalf("unexpected takeback start: %+v", tbStart)
		}
		if tbStart.Session().Epoch() != prep.FromEpoch()+2 {
			t.Fatalf("takeback epoch = %d, want %d", tbStart.Session().Epoch(), prep.FromEpoch()+2)
		}

		// Snapshot MUST NOT be rolled_back yet, so RestoreLatest restores ALL Class-C state!
		var tbWatch writerlease.Watch
		var restoredState atomic.Pointer[string]
		registerTestParticipant(tbWatch.Handover(), &restoredState)
		gen, err := tbWatch.Handover().RestoreLatest(ctx, tbDB, nil)
		if err != nil || gen != prep.Generation() {
			t.Fatalf("RestoreLatest after takeback start: gen=%d err=%v (want gen=%d)", gen, err, prep.Generation())
		}
		if p := restoredState.Load(); p == nil || *p != wantVal {
			t.Fatalf("Class-C payload lost on takeback: got %v, want %q", p, wantVal)
		}
		// Now FinishTakeBackSnapshot marks rolled_back=true and wipes tokens under fenced lease!
		FinishTakeBackSnapshot(tbDB, tbStart.HandoverGen(), nil)
		sTok, tTok, _, rolledBack, _, found, err := tbWatch.Handover().ReadHandoverTokens(ctx, tbDB, prep.Generation())
		if err != nil || !found || !rolledBack || sTok != "" || tTok != "" {
			t.Fatalf("post-FinishTakeBackSnapshot tokens = (s=%q t=%q rb=%v found=%v err=%v)", sTok, tTok, rolledBack, found, err)
		}

		// NotifyTakeBackAborted sends aborted at epoch e+2.
		var sentPhase assistantwire.HandoverPhase
		var sentEpoch int64
		NotifyTakeBackAborted(ctx, tbStart.Session(), tbStart.HandoverGen(), func(_ context.Context, msg assistantwire.ManagerHandover) error {
			sentPhase = msg.Phase
			sentEpoch = msg.Epoch
			return nil
		}, nil, nil)
		if !sentPhase.IsAborted() || sentEpoch != prep.FromEpoch()+2 {
			t.Fatalf("NotifyTakeBackAborted sent phase=%s epoch=%d, want aborted/%d", sentPhase, sentEpoch, prep.FromEpoch()+2)
		}
	})

	t.Run("P0_3_audited_overlay_blocks_handover_key_and_closes_zombie_probation_socket", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-p03", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var parentWatch writerlease.Watch
		coord := NewHandoverCoordinator(parentDB, parentSess, &parentWatch, "parent-p03", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return parentWatch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				nil,
			)
		prep, err := coord.FreezeAndPrepare(ctx)
		if err != nil {
			t.Fatalf("FreezeAndPrepare: %v", err)
		}
		parentSess.SetSkipRelease(true)

		t.Setenv(assistantwire.EnvManagerHandover, assistantwire.FormatHandoverSpec(prep.Generation(), false))
		childStart, err := StartMainWriterLeaseSession(ctx, childDB, childDB, "child-p03", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatalf("child StartMainWriterLeaseSession: %v", err)
		}
		defer childStart.Session().StopAndRelease()
		if !childStart.InProbation() {
			t.Fatal("expected child in probation")
		}

		// Audited overlay MUST block assistant.handover and assistant.modules with ErrWriterLeaseProbation,
		// and assistant.writer_lease MUST remain fenced (ErrWriterLeaseLost or ErrWriterLeaseProbation).
		for _, forbidden := range []string{writerlease.HandoverSettingKey, "assistant.modules"} {
			if perr := childDB.PutSetting(ctx, forbidden, map[string]any{"x": 1}); !errors.Is(perr, db.ErrWriterLeaseProbation) {
				t.Fatalf("Stage-A write to %q err = %v, want ErrWriterLeaseProbation", forbidden, perr)
			}
		}
		if perr := childDB.PutSetting(ctx, db.ManagerWriterLeaseKey, map[string]any{"x": 1}); !errors.Is(perr, db.ErrWriterLeaseLost) && !errors.Is(perr, db.ErrWriterLeaseProbation) {
			t.Fatalf("Stage-A write to %q err = %v, want ErrWriterLeaseLost or ErrWriterLeaseProbation", db.ManagerWriterLeaseKey, perr)
		}
		// Audited whitelisted key buffers in overlay without hitting PG.
		if perr := childDB.PutSetting(ctx, "hub.warm_machines", map[string]any{"m1": true}); perr != nil {
			t.Fatalf("whitelisted overlay write hub.warm_machines err = %v", perr)
		}

		// ConfirmMainProbation where notifyHub fails AFTER DB Confirm -> MUST call closeProbationConn!
		var closedProb atomic.Bool
		if err := ConfirmMainProbation(ctx, childDB, childStart.Session(), childStart.HandoverGen(), childStart.HandoverGen(),
			func(cctx context.Context, g int64) error {
				return parentWatch.Handover().ConfirmGeneration(cctx, childDB, g)
			},
			func(context.Context, assistantwire.ManagerHandover) error { return errors.New("hub rpc broken") },
			func() { closedProb.Store(true) },
			nil, nil,
		); err != nil {
			t.Fatalf("ConfirmMainProbation: %v", err)
		}
		if !closedProb.Load() {
			t.Fatal("closeProbationConn was NOT invoked when notifyHub(confirmed) failed after DB Confirm")
		}
		// Verify overlay write flushed to PG atomically.
		var warm map[string]any
		found, err := childDB.Setting(ctx, "hub.warm_machines", &warm)
		if err != nil || !found || warm["m1"] != true {
			t.Fatalf("flushed hub.warm_machines = (%v, %v, %v), want m1=true", found, warm, err)
		}
	})

	t.Run("P1_1_P2_1_pause_renewal_pauses_wake_guard_and_cancels_slow_renew", func(t *testing.T) {
		store, _ := twoManagerStores(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var lost atomic.Int32
		sess, err := StartWriterLeaseSession(ctx, store, "parent-pause", 5*time.Second, 20*time.Millisecond, time.Second, func() {
			lost.Add(1)
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer sess.StopAndRelease()

		sess.PauseRenewal()
		// While paused, LeaseWakeGuard and ObserveWriteLeaseErrPaused MUST NOT fire onLost!
		if err := sess.VerifyWake(ctx); err != nil {
			t.Fatalf("VerifyWake while paused err = %v, want nil", err)
		}
		var reclaimStarted atomic.Bool
		ObserveWriteLeaseErrPaused(ctx, store, sess.Handle().Current(), 5*time.Second, time.Second, sess.RenewPaused(),
			func() bool { reclaimStarted.Store(true); return true }, func() {}, func(fn func()) { fn() }, sess.TriggerLost, nil)
		if reclaimStarted.Load() || lost.Load() != 0 || !sess.Gate().Snapshot().State().IsOpen() {
			t.Fatalf("paused session falsely tripped reclaim=%v lost=%d gate=%s", reclaimStarted.Load(), lost.Load(), sess.Gate().Snapshot().State())
		}
		// P1-2: While renewal is paused, SwapLeaseAndRefreshAt(..., extended=false) MUST NOT extend fence until,
		// whereas extended=true extends based on pre-call renewStartedAt.
		f := sess.Fence()
		f.mu.Lock()
		beforeUntil := f.until
		f.mu.Unlock()
		cur := *sess.Handle().Current()
		sess.SwapLeaseAndRefreshAt(&cur, time.Now().Add(time.Hour), false)
		sess.PauseRenewal()
		f.mu.Lock()
		afterNoExtend := f.until
		f.mu.Unlock()
		if afterNoExtend.After(time.Now().Add(time.Minute)) {
			t.Fatalf("SwapLeaseAndRefreshAt(extended=false) unexpectedly extended fence until from %v to %v", beforeUntil, afterNoExtend)
		}
		preCall := time.Now()
		sess.SwapLeaseAndRefreshAt(&cur, preCall, true)
		f.mu.Lock()
		afterExtend := f.until
		f.mu.Unlock()
		if afterExtend.Before(preCall.Add(3*time.Second)) || afterExtend.After(preCall.Add(4*time.Second)) {
			t.Fatalf("SwapLeaseAndRefreshAt(extended=true) fence until = %v (want ~preCall+3.33s from %v)", afterExtend, preCall)
		}
		sess.ResumeRenewal()
	})

	t.Run("P1_4_P1_5_P2_2_hub_begin_error_toctou_reloop_and_ambiguous_handover_recovery", func(t *testing.T) {
		// P1-4: SendManagerHandover rejects OK=false or Held=false on begin.
		if err := SendManagerHandover(t.Context(), func(_ context.Context, _ string, _ any, reply any) error {
			*(reply.(*assistantwire.ManagerHandoverReply)) = assistantwire.ManagerHandoverReply{OK: false}
			return nil
		}, assistantwire.ManagerHandover{Phase: assistantwire.HandoverPhaseBegin, Epoch: 1}); err == nil {
			t.Fatal("SendManagerHandover accepted OK=false")
		}
		if err := SendManagerHandover(t.Context(), func(_ context.Context, _ string, _ any, reply any) error {
			*(reply.(*assistantwire.ManagerHandoverReply)) = assistantwire.ManagerHandoverReply{OK: true, Held: false}
			return nil
		}, assistantwire.ManagerHandover{Phase: assistantwire.HandoverPhaseBegin, Epoch: 1}); err == nil {
			t.Fatal("SendManagerHandover accepted Held=false on begin")
		}

		// P1-4: FreezeAndPrepare thaws cleanly when Hub begin fails.
		store, _ := twoManagerStores(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		sess, err := StartWriterLeaseSession(ctx, store, "parent-p14", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer sess.StopAndRelease()
		var watch writerlease.Watch
		var resumed atomic.Bool
		coord := NewHandoverCoordinator(store, sess, &watch, "parent-p14", 5*time.Second).
			WithForceEnabled(true).
			WithTimings(10*time.Millisecond, time.Second, time.Second, 5*time.Second, 30*time.Second, time.Second).
			WithHubNotifier(func(context.Context, assistantwire.ManagerHandover) error {
				return errors.New("hub refused hold")
			}).
			WithResumeAfterAbort(func(context.Context) { resumed.Store(true) })
		if _, err := coord.FreezeAndPrepare(ctx); err == nil {
			t.Fatal("FreezeAndPrepare succeeded despite Hub begin error")
		}
		if !resumed.Load() || !sess.Gate().Snapshot().State().IsOpen() || watch.D3Closed() {
			t.Fatalf("parent failed to thaw after Hub begin error: resumed=%v gate=%s d3Closed=%v",
				resumed.Load(), sess.Gate().Snapshot().State(), watch.D3Closed())
		}

		// P1-5: TOCTOU audio race re-loops within remaining d3MaxDefer budget and succeeds once audio drains.
		var calls atomic.Int32
		coordTOCTOU := NewHandoverCoordinator(store, sess, &watch, "parent-p14", 5*time.Second).
			WithForceEnabled(true).
			WithTimings(10*time.Millisecond, time.Second, time.Second, 5*time.Second, 30*time.Second, time.Second).
			WithActiveAudioStreams(func() int {
				// 1st call (Preflight): 0; 2nd call (post-CloseD3Admission TOCTOU check): 1 -> forces thaw & re-loop;
				// 3rd+ calls: 0 -> succeeds!
				if calls.Add(1) == 2 {
					return 1
				}
				return 0
			})
		prep, err := coordTOCTOU.FreezeAndPrepare(ctx)
		if err != nil {
			t.Fatalf("TOCTOU re-loop FreezeAndPrepare failed: %v", err)
		}
		if calls.Load() < 3 {
			t.Fatalf("expected TOCTOU re-loop (>=3 audio checks), got %d", calls.Load())
		}
		if _, err := coordTOCTOU.TakeBack(ctx, prep, "cleanup"); err != nil {
			t.Fatalf("cleanup TakeBack: %v", err)
		}

		// P2-2: Ambiguous post-commit transport error from HandoverManagerWriterLease recovers via TakeBack!
		ambStore := &ambiguousHandoverStore{HandoverLeaseStore: store}
		ambStore.failOnce.Store(true)
		startEp := sess.Epoch()
		coordAmb := NewHandoverCoordinator(ambStore, sess, &watch, "parent-p14", 5*time.Second).
			WithForceEnabled(true).
			WithTimings(10*time.Millisecond, time.Second, time.Second, 5*time.Second, 30*time.Second, time.Second)
		if _, err := coordAmb.FreezeAndPrepare(ctx); err == nil {
			t.Fatal("expected ambiguous handover error")
		}
		if sess.Epoch() != startEp+1 {
			t.Fatalf("ambiguous handover did not recover via pre-adopt TakeBack: epoch=%d, want %d", sess.Epoch(), startEp+1)
		}
		// Parent MUST still be able to write to PG without self-fencing!
		if err := store.PutSetting(ctx, "assistant.after_ambiguous_recovery", map[string]any{"ok": true}); err != nil {
			t.Fatalf("parent DB write after ambiguous handover recovery failed: %v", err)
		}
	})

	t.Run("P0_4_handover_controller_live_rpc_prepare_abort_and_confirm_e2e", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-ctrl", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var parentWatch writerlease.Watch
		coord := NewHandoverCoordinator(parentDB, parentSess, &parentWatch, "parent-ctrl", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return parentWatch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				func(sctx context.Context, gen int64) error {
					return parentWatch.Handover().MarkRolledBack(sctx, parentDB, gen)
				},
			)
		ctrl := NewHandoverController(coord)

		// 1. Live RPC manager.handover.prepare -> prepares generation 1.
		rawPrep, _ := json.Marshal(assistantwire.ManagerHandoverPrepareRequest{Reason: "child_update"})
		out, handled, err := HandleHandoverControlRPC(ctrl, ctx, assistantwire.MethodManagerHandoverPrepare, rawPrep)
		if err != nil || !handled {
			t.Fatalf("prepare RPC: handled=%v err=%v", handled, err)
		}
		prepReply := out.(assistantwire.ManagerHandoverPrepareReply)
		if !prepReply.OK || prepReply.Generation <= 0 || !ctrl.Prepared() {
			t.Fatalf("prepare reply = %+v prepared=%v", prepReply, ctrl.Prepared())
		}

		// 2. Live RPC manager.handover.abort -> rolls back cleanly via TakeBack (epoch +2).
		rawAbort, _ := json.Marshal(assistantwire.ManagerHandoverAbortRequest{Generation: prepReply.Generation, Reason: "switch_failed"})
		out, handled, err = HandleHandoverControlRPC(ctrl, ctx, assistantwire.MethodManagerHandoverAbort, rawAbort)
		if err != nil || !handled {
			t.Fatalf("abort RPC: handled=%v err=%v", handled, err)
		}
		abortReply := out.(assistantwire.ManagerHandoverAbortReply)
		if !abortReply.OK || abortReply.Epoch != prepReply.FromEpoch+1 || ctrl.Prepared() {
			t.Fatalf("abort reply = %+v prepared=%v (want epoch=%d)", abortReply, ctrl.Prepared(), prepReply.FromEpoch+1)
		}

		// 3. Second prepare -> real child StartMainWriterLeaseSession -> ConfirmMainProbation!
		out, _, err = HandleHandoverControlRPC(ctrl, ctx, assistantwire.MethodManagerHandoverPrepare, rawPrep)
		if err != nil {
			t.Fatalf("second prepare RPC: %v", err)
		}
		prep2 := out.(assistantwire.ManagerHandoverPrepareReply)
		t.Setenv(assistantwire.EnvManagerHandover, assistantwire.FormatHandoverSpec(prep2.Generation, false))
		childStart, err := StartMainWriterLeaseSession(ctx, childDB, childDB, "child-ctrl", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatalf("child StartMainWriterLeaseSession: %v", err)
		}
		defer childStart.Session().StopAndRelease()
		if err := ConfirmMainProbation(ctx, childDB, childStart.Session(), childStart.HandoverGen(), childStart.HandoverGen(),
			func(cctx context.Context, g int64) error {
				return parentWatch.Handover().ConfirmGeneration(cctx, childDB, g)
			},
			nil, nil, nil, nil,
		); err != nil {
			t.Fatalf("ConfirmMainProbation: %v", err)
		}
		if childStart.Session().Epoch() != prep2.FromEpoch+1 || !childStart.Session().Gate().Snapshot().State().IsOpen() {
			t.Fatalf("child final state epoch=%d gate=%s", childStart.Session().Epoch(), childStart.Session().Gate().Snapshot().State())
		}
	})

	t.Run("P2_takeback_lease_lost_triggers_onLost_and_wraps_err", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var lost atomic.Int32
		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-tblost", 5*time.Second, 20*time.Millisecond, time.Second, func() {
			lost.Add(1)
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var watch writerlease.Watch
		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-tblost", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, time.Second, 5*time.Second, 30*time.Second, time.Second)
		out, err := coord.RunParentHandover(ctx, func(cctx context.Context, prep *PreparedHandover) error {
			// Child adopts AND confirms, so parent's TakeBack token is permanently invalidated (ErrWriterLeaseLost)!
			l, aerr := childDB.AdoptManagerWriterLease(db.Control(cctx), "child-confirmed-first", prep.SuccessorToken(), 5*time.Second)
			if aerr != nil {
				return aerr
			}
			if cerr := childDB.ConfirmManagerWriterLease(db.Control(cctx), l, nil); cerr != nil {
				return cerr
			}
			return errors.New("parent falsely thought child failed")
		})
		if out.RolledBack() || !errors.Is(err, ErrHandoverTakeBackFailed) || !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("RunParentHandover takeback lost: out=%+v err=%v", out, err)
		}
		if lost.Load() != 1 || !parentSess.Gate().Snapshot().State().IsFenced() {
			t.Fatalf("lost parent did not trigger onLost/fence: lost=%d gate=%s", lost.Load(), parentSess.Gate().Snapshot().State())
		}
	})
}

func TestHandoverRestoreFailureAbortsProbationAndPreservesTakeBackReplayPostgres(t *testing.T) {
	t.Run("probation_participant_restore_failure_aborts_stage_a_and_allows_parent_takeback_replay", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-w51b1", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var parentWatch writerlease.Watch
		var parentA, parentB atomic.Pointer[string]
		valA, valB := "class-c-alpha", "class-c-beta"
		parentA.Store(&valA)
		parentB.Store(&valB)
		registerTestParticipant(parentWatch.Handover(), &parentA)
		parentWatch.Handover().Register(writerlease.NewParticipant("second_class_c",
			func(context.Context) (int, []byte, error) { return 1, []byte(*parentB.Load()), nil },
			func(_ context.Context, _ int, p []byte) error { s := string(p); parentB.Store(&s); return nil },
		))

		coord := NewHandoverCoordinator(parentDB, parentSess, &parentWatch, "parent-w51b1", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return parentWatch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				func(sctx context.Context, gen int64) error {
					return parentWatch.Handover().MarkRolledBack(sctx, parentDB, gen)
				},
			)
		prep, err := coord.FreezeAndPrepare(ctx)
		if err != nil {
			t.Fatalf("FreezeAndPrepare: %v", err)
		}

		// Child adopts probation lease and buffers a whitelisted overlay write.
		t.Setenv(assistantwire.EnvManagerHandover, assistantwire.FormatHandoverSpec(prep.Generation(), false))
		childStart, err := StartMainWriterLeaseSession(ctx, childDB, childDB, "child-w51b1", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatalf("child StartMainWriterLeaseSession: %v", err)
		}
		if !childStart.InProbation() || childStart.HandoverGen() != prep.Generation() {
			t.Fatalf("expected child probation gen=%d, got %+v", prep.Generation(), childStart)
		}
		if err := childDB.PutSetting(ctx, "hub.warm_machines", map[string]any{"should_not_flush": true}); err != nil {
			t.Fatalf("child overlay write: %v", err)
		}

		// Register one good and one failing participant on the child, then run SettleMainHandoverRestore.
		errReject := errors.New("corrupt class-c participant payload")
		var childWatch writerlease.Watch
		var childA atomic.Pointer[string]
		registerTestParticipant(childWatch.Handover(), &childA)
		childWatch.Handover().Register(writerlease.NewParticipant("second_class_c", nil, func(context.Context, int, []byte) error {
			return errReject
		}))

		var confirmCalled atomic.Bool
		restoredGen, rerr := SettleMainHandoverRestore(ctx, childDB, childDB, childStart.Session(), childStart,
			func(rctx context.Context) (int64, error) {
				return childWatch.Handover().RestoreLatest(rctx, childDB, nil)
			},
			func(context.Context, int64) error { confirmCalled.Store(true); return nil },
			nil,
		)
		if restoredGen != 0 || !errors.Is(rerr, ErrHandoverStageAVerifyFailed) || !errors.Is(rerr, errReject) {
			t.Fatalf("SettleMainHandoverRestore(probation fail) = (%d, %v), want (0, ErrHandoverStageAVerifyFailed + %v)", restoredGen, rerr, errReject)
		}
		if confirmCalled.Load() {
			t.Fatal("confirmSnapshot must not run on failed probation restore")
		}
		if !childStart.Session().Gate().Snapshot().State().IsFenced() {
			t.Fatalf("child gate after failed restore = %s, want fenced", childStart.Session().Gate().Snapshot().State())
		}
		if !childStart.Session().RenewPaused().Load() {
			t.Fatal("child renewal was NOT paused on probation restore abort (P2)")
		}
		// Defense-in-depth TTL check: real Postgres expires_at MUST stay >= 20s childDeadline even after a shorter 5s renewal!
		probe := *childStart.Session().Handle().Current()
		if err := childDB.RenewManagerWriterLease(ctx, &probe, 5*time.Second); err != nil {
			t.Fatalf("probe RenewManagerWriterLease(5s): %v", err)
		}
		if rem := time.Until(probe.ExpiresAt); rem < DefaultHandoverChildConfirmTimeout {
			t.Fatalf("Postgres probation lease remaining TTL after 5s renew = %s, want >= %s", rem, DefaultHandoverChildConfirmTimeout)
		}
		// Child exits (StopAndRelease leaves probation lease unreleased due to SkipRelease=true).
		childStart.Session().StopAndRelease()

		// Overlay write MUST NOT have flushed to Postgres.
		var warm map[string]any
		if found, err := parentDB.Setting(ctx, "hub.warm_machines", &warm); err != nil || found {
			t.Fatalf("aborted child overlay leaked to Postgres: found=%v val=%v err=%v", found, warm, err)
		}

		// Snapshot MUST still be unconfirmed and un-rolled-back so parent TakeBack can replay ALL Class-C state!
		_, tbTok, _, rolledBack, confirmed, found, err := parentWatch.Handover().ReadHandoverTokens(ctx, parentDB, prep.Generation())
		if err != nil || !found || confirmed || rolledBack || tbTok == "" {
			t.Fatalf("snapshot mutated after failed probation restore: found=%v confirmed=%v rolledBack=%v hasTB=%v err=%v",
				found, confirmed, rolledBack, tbTok != "", err)
		}

		// Parent TakeBack reclaims e+2 cleanly, and a fresh healthy registry replays BOTH Class-C participants!
		var replayWatch writerlease.Watch
		var replayA, replayB atomic.Pointer[string]
		registerTestParticipant(replayWatch.Handover(), &replayA)
		replayWatch.Handover().Register(writerlease.NewParticipant("second_class_c", nil, func(_ context.Context, _ int, p []byte) error {
			s := string(p)
			replayB.Store(&s)
			return nil
		}))
		gotGen, err := replayWatch.Handover().RestoreLatest(ctx, parentDB, nil)
		if err != nil || gotGen != prep.Generation() {
			t.Fatalf("replay RestoreLatest after aborted probation = (%d, %v), want (%d, nil)", gotGen, err, prep.Generation())
		}
		if *replayA.Load() != valA || *replayB.Load() != valB {
			t.Fatalf("replayed Class-C = (%q, %q), want (%q, %q)", *replayA.Load(), *replayB.Load(), valA, valB)
		}
		tbLease, err := coord.TakeBack(ctx, prep, "child_restore_failed")
		if err != nil || tbLease.Epoch != prep.FromEpoch()+2 {
			t.Fatalf("parent TakeBack after child restore abort: lease=%+v err=%v", tbLease, err)
		}
	})

	t.Run("confirm_main_probation_refuses_unrestored_or_mismatched_generation", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-cm", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var watch writerlease.Watch
		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-cm", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return watch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				nil,
			)
		prep, err := coord.FreezeAndPrepare(ctx)
		if err != nil {
			t.Fatalf("FreezeAndPrepare: %v", err)
		}
		parentSess.SetSkipRelease(true)

		t.Setenv(assistantwire.EnvManagerHandover, assistantwire.FormatHandoverSpec(prep.Generation(), false))
		childStart, err := StartMainWriterLeaseSession(ctx, childDB, childDB, "child-cm", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatalf("child StartMainWriterLeaseSession: %v", err)
		}
		defer childStart.Session().StopAndRelease()

		var confirmSnapCalled, hubNotified atomic.Bool
		err = ConfirmMainProbation(ctx, childDB, childStart.Session(), childStart.HandoverGen(), 0,
			func(context.Context, int64) error { confirmSnapCalled.Store(true); return nil },
			func(context.Context, assistantwire.ManagerHandover) error { hubNotified.Store(true); return nil },
			nil, nil, nil,
		)
		if !errors.Is(err, ErrHandoverStageAVerifyFailed) {
			t.Fatalf("ConfirmMainProbation(restoredGen=0) err = %v, want ErrHandoverStageAVerifyFailed", err)
		}
		if confirmSnapCalled.Load() || hubNotified.Load() {
			t.Fatalf("ConfirmMainProbation ran side effects on unrestored snapshot: confirmSnap=%v hubNotified=%v",
				confirmSnapCalled.Load(), hubNotified.Load())
		}
		if !childStart.Session().Gate().Snapshot().State().IsFenced() {
			t.Fatalf("gate = %s, want fenced", childStart.Session().Gate().Snapshot().State())
		}
		if !childStart.Session().Handle().Current().Probation {
			t.Fatal("lease probation flag was cleared despite ConfirmMainProbation refusal")
		}
	})

	t.Run("takeback_restore_failure_preserves_snapshot_and_subsequent_restore_marks_rolled_back", func(t *testing.T) {
		parentDB, tbDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-tb-fail", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var parentWatch writerlease.Watch
		var parentState atomic.Pointer[string]
		wantVal := "class-c-takeback-preserve"
		parentState.Store(&wantVal)
		registerTestParticipant(parentWatch.Handover(), &parentState)

		coord := NewHandoverCoordinator(parentDB, parentSess, &parentWatch, "parent-tb-fail", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return parentWatch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				func(sctx context.Context, gen int64) error {
					return parentWatch.Handover().MarkRolledBack(sctx, parentDB, gen)
				},
			)
		prep, err := coord.FreezeAndPrepare(ctx)
		if err != nil {
			t.Fatalf("FreezeAndPrepare: %v", err)
		}
		if _, err := tbDB.AdoptManagerWriterLease(db.Control(ctx), "doomed-child-tb", prep.SuccessorToken(), 5*time.Second); err != nil {
			t.Fatalf("doomed child Adopt: %v", err)
		}
		parentSess.SetSkipRelease(true)

		// TakeBack starts cleanly with <G+1>:takeback.
		t.Setenv(assistantwire.EnvManagerHandover, assistantwire.FormatHandoverSpec(prep.Generation(), true))
		tbStart, err := StartMainWriterLeaseSession(ctx, tbDB, tbDB, "parent-tb-reborn", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatalf("StartMainWriterLeaseSession(takeback): %v", err)
		}
		defer tbStart.Session().StopAndRelease()

		// 1. Failing participant Restore -> SettleMainHandoverRestore returns error AND does NOT mark rolled_back!
		errPart := errors.New("takeback participant rejected payload")
		var badWatch writerlease.Watch
		badWatch.Handover().Register(writerlease.NewParticipant("test_class_c", nil, func(context.Context, int, []byte) error {
			return errPart
		}))
		gen, rerr := SettleMainHandoverRestore(ctx, tbDB, tbDB, tbStart.Session(), tbStart,
			func(rctx context.Context) (int64, error) { return badWatch.Handover().RestoreLatest(rctx, tbDB, nil) },
			nil, nil,
		)
		if gen != 0 || !errors.Is(rerr, errPart) {
			t.Fatalf("SettleMainHandoverRestore(takeback fail) = (%d, %v), want (0, %v)", gen, rerr, errPart)
		}
		_, _, _, rolledBack, confirmed, found, err := parentWatch.Handover().ReadHandoverTokens(ctx, tbDB, prep.Generation())
		if err != nil || !found || rolledBack || confirmed {
			t.Fatalf("takeback restore failure mutated snapshot: found=%v rolledBack=%v confirmed=%v err=%v", found, rolledBack, confirmed, err)
		}

		// 2. Subsequent healthy TakeBack restore succeeds, restores Class-C state, AND marks rolled_back=true + wipes tokens!
		var okWatch writerlease.Watch
		var okState atomic.Pointer[string]
		registerTestParticipant(okWatch.Handover(), &okState)
		gen, rerr = SettleMainHandoverRestore(ctx, tbDB, tbDB, tbStart.Session(), tbStart,
			func(rctx context.Context) (int64, error) { return okWatch.Handover().RestoreLatest(rctx, tbDB, nil) },
			nil, nil,
		)
		if rerr != nil || gen != prep.Generation() {
			t.Fatalf("SettleMainHandoverRestore(takeback ok) = (%d, %v), want (%d, nil)", gen, rerr, prep.Generation())
		}
		if p := okState.Load(); p == nil || *p != wantVal {
			t.Fatalf("restored takeback Class-C state = %v, want %q", p, wantVal)
		}
		sTok, tTok, _, rolledBack, _, found, err := parentWatch.Handover().ReadHandoverTokens(ctx, tbDB, prep.Generation())
		if err != nil || !found || !rolledBack || sTok != "" || tTok != "" {
			t.Fatalf("post-success takeback tokens = (s=%q t=%q rb=%v found=%v err=%v)", sTok, tTok, rolledBack, found, err)
		}
	})

	t.Run("normal_startup_non_handover_preserves_fail_open_behavior", func(t *testing.T) {
		store, _ := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "off")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		start, err := StartMainWriterLeaseSession(ctx, store, store, "mgr-normal", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer start.Session().StopAndRelease()

		gen, err := SettleMainHandoverRestore(ctx, store, store, start.Session(), start,
			func(context.Context) (int64, error) { return 0, errors.New("corrupt leftover snapshot") },
			nil, nil,
		)
		if err != nil || gen != 0 {
			t.Fatalf("normal startup restore error should be fail-open: got (%d, %v), want (0, nil)", gen, err)
		}
		if !start.Session().Gate().Snapshot().State().IsOpen() {
			t.Fatalf("normal startup gate = %s, want open", start.Session().Gate().Snapshot().State())
		}
	})

	t.Run("run_child_stage_a_takeback_restore_failure_does_not_mark_rolled_back", func(t *testing.T) {
		parentDB, tbDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-csa-tb", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var watch writerlease.Watch
		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-csa-tb", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return watch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				nil,
			)
		prep, err := coord.FreezeAndPrepare(ctx)
		if err != nil {
			t.Fatalf("FreezeAndPrepare: %v", err)
		}
		parentSess.SetSkipRelease(true)

		var markCalled atomic.Bool
		errFail := errors.New("restore boom")
		tbCfg := NewChildStageAConfig(tbDB, "restored-csa-tb", 5*time.Second, time.Second).
			WithSnapshotHooks(
				func(rctx context.Context, g int64) (string, string, bool, error) {
					st, tb, _, _, _, found, rerr := watch.Handover().ReadHandoverTokens(rctx, tbDB, g)
					return st, tb, found, rerr
				},
				func(context.Context) (int64, error) { return 0, errFail },
				nil,
				func(context.Context, int64) error { markCalled.Store(true); return nil },
			)
		if _, err := RunChildStageA(ctx, prep.Generation(), true, tbCfg); !errors.Is(err, errFail) {
			t.Fatalf("RunChildStageA(takeBack=true, restore fail) err = %v, want %v", err, errFail)
		}
		if markCalled.Load() {
			t.Fatal("markRolledBack must NOT run when RunChildStageA(takeBack=true) snapshot restore fails")
		}
	})

	t.Run("missing_zero_and_previous_gen_mismatch_abort_probation_takeback_and_run_child_stage_a", func(t *testing.T) {
		parentDB, childDB := twoManagerStores(t)
		t.Setenv(assistantwire.EnvHotHandover, "on")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		parentSess, err := StartWriterLeaseSession(ctx, parentDB, "parent-mismatch", 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer parentSess.StopAndRelease()

		var watch writerlease.Watch
		// Capture gen 1 first so gen 2 has a valid Previous generation (gen 1).
		if _, err := watch.Handover().CaptureAndSave(ctx, parentDB, parentSess.Epoch(), "v0", nil); err != nil {
			t.Fatalf("seed gen 1: %v", err)
		}
		coord := NewHandoverCoordinator(parentDB, parentSess, &watch, "parent-mismatch", 5*time.Second).
			WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
			WithSnapshotHooks(
				func(sctx context.Context, succTok, tbTok string) (int64, error) {
					return watch.Handover().CaptureAndSaveWithTokens(sctx, parentDB, parentSess.Epoch(), "v1", succTok, tbTok, nil)
				},
				nil,
			)
		prep, err := coord.FreezeAndPrepare(ctx)
		if err != nil || prep.Generation() != 2 {
			t.Fatalf("FreezeAndPrepare: prep=%+v err=%v (want gen=2)", prep, err)
		}
		parentSess.SetSkipRelease(true)

		// 1. SettleMainHandoverRestore in probation: (0, nil) and (1 != 2, nil) MUST both abort & pause renewal.
		for _, tc := range []struct {
			name   string
			retGen int64
		}{
			{"probation_zero_missing", 0},
			{"probation_previous_gen_mismatch", 1},
		} {
			probSess := StartAdoptedWriterLeaseSession(ctx, childDB, &db.ManagerWriterLease{Epoch: 2, Probation: true}, true, 5*time.Second, time.Second, nil, nil)
			ls := MainLeaseStart{session: probSess, handoverGen: 2, inProbation: true}
			gotGen, rerr := SettleMainHandoverRestore(ctx, childDB, childDB, probSess, ls,
				func(context.Context) (int64, error) { return tc.retGen, nil }, nil, nil)
			if gotGen != 0 || !errors.Is(rerr, ErrHandoverStageAVerifyFailed) || !probSess.Gate().Snapshot().State().IsFenced() || !probSess.RenewPaused().Load() {
				probSess.StopWithoutRelease()
				t.Fatalf("%s: gen=%d err=%v gate=%s paused=%v", tc.name, gotGen, rerr, probSess.Gate().Snapshot().State(), probSess.RenewPaused().Load())
			}
			probSess.StopWithoutRelease()
		}

		// 2. SettleMainHandoverRestore in takeback: (0, nil) and (1 != 2, nil) MUST return error & NOT mark rolled_back!
		for _, tc := range []struct {
			name   string
			retGen int64
		}{
			{"takeback_zero_missing", 0},
			{"takeback_previous_gen_mismatch", 1},
		} {
			ls := MainLeaseStart{handoverGen: 2, takeBack: true}
			gotGen, rerr := SettleMainHandoverRestore(ctx, childDB, childDB, nil, ls,
				func(context.Context) (int64, error) { return tc.retGen, nil }, nil, nil)
			if gotGen != 0 || rerr == nil {
				t.Fatalf("%s: gen=%d err=%v, want (0, non-nil)", tc.name, gotGen, rerr)
			}
			_, _, _, rolledBack, confirmed, found, err := watch.Handover().ReadHandoverTokens(ctx, parentDB, 2)
			if err != nil || !found || rolledBack || confirmed {
				t.Fatalf("%s mutated snapshot: found=%v rb=%v conf=%v err=%v", tc.name, found, rolledBack, confirmed, err)
			}
		}

		// 3. RunChildStageA(probation): error chain (%w) preserved AND (0, nil) / (prevGen != handoverGen, nil) abort probation!
		sentinel := errors.New("sentinel-restore-boom")
		runFreshHandover := func(t *testing.T, label string) (*db.DB, *db.DB, *writerlease.Watch, int64) {
			t.Helper()
			pDB, cDB := twoManagerStores(t)
			pSess, serr := StartWriterLeaseSession(ctx, pDB, "parent-"+label, 5*time.Second, 20*time.Millisecond, time.Second, nil, nil)
			if serr != nil {
				t.Fatalf("%s StartWriterLeaseSession: %v", label, serr)
			}
			t.Cleanup(pSess.StopAndRelease)
			var w writerlease.Watch
			if _, serr := w.Handover().CaptureAndSave(ctx, pDB, pSess.Epoch(), "v0", nil); serr != nil {
				t.Fatalf("%s seed gen 1: %v", label, serr)
			}
			c := NewHandoverCoordinator(pDB, pSess, &w, "parent-"+label, 5*time.Second).
				WithTimings(10*time.Millisecond, time.Second, 2*time.Second, 5*time.Second, 30*time.Second, 2*time.Second).
				WithSnapshotHooks(
					func(sctx context.Context, succTok, tbTok string) (int64, error) {
						return w.Handover().CaptureAndSaveWithTokens(sctx, pDB, pSess.Epoch(), "v1", succTok, tbTok, nil)
					},
					nil,
				)
			pr, perr := c.FreezeAndPrepare(ctx)
			if perr != nil || pr.Generation() != 2 {
				t.Fatalf("%s FreezeAndPrepare: pr=%+v err=%v", label, pr, perr)
			}
			pSess.SetSkipRelease(true)
			return pDB, cDB, &w, pr.Generation()
		}
		for _, tc := range []struct {
			name    string
			retGen  int64
			retErr  error
			wantErr error
		}{
			{"probation_err_chain", 0, sentinel, sentinel},
			{"probation_zero_missing", 0, nil, ErrHandoverStageAVerifyFailed},
			{"probation_previous_gen_mismatch", 1, nil, ErrHandoverStageAVerifyFailed},
		} {
			pDB, cDB, w, gen := runFreshHandover(t, tc.name)
			cfg := NewChildStageAConfig(cDB, "child-"+tc.name, 5*time.Second, time.Second).
				WithSnapshotHooks(
					func(rctx context.Context, g int64) (string, string, bool, error) {
						st, tb, _, _, _, found, rerr := w.Handover().ReadHandoverTokens(rctx, cDB, g)
						return st, tb, found, rerr
					},
					func(context.Context) (int64, error) { return tc.retGen, tc.retErr },
					nil, nil,
				)
			_, rerr := RunChildStageA(ctx, gen, false, cfg)
			if !errors.Is(rerr, ErrHandoverStageAVerifyFailed) || !errors.Is(rerr, tc.wantErr) {
				t.Fatalf("RunChildStageA(%s) err = %v, want ErrHandoverStageAVerifyFailed + %v", tc.name, rerr, tc.wantErr)
			}
			// Snapshot MUST stay unconfirmed & un-rolled-back so TakeBack can recover!
			_, _, _, rolledBack, confirmed, found, readErr := w.Handover().ReadHandoverTokens(ctx, pDB, gen)
			if readErr != nil || !found || rolledBack || confirmed {
				t.Fatalf("RunChildStageA(%s) mutated snapshot: found=%v rb=%v conf=%v err=%v", tc.name, found, rolledBack, confirmed, readErr)
			}
		}

		// 4. ConfirmMainProbation with nil lease MUST fail closed with ErrHandoverNoActiveLease & pause renewal!
		nilSess := StartAdoptedWriterLeaseSession(ctx, childDB, nil, true, 5*time.Second, time.Second, nil, nil)
		defer nilSess.StopWithoutRelease()
		if err := ConfirmMainProbation(ctx, childDB, nilSess, 2, 2, nil, nil, nil, nil, nil); !errors.Is(err, ErrHandoverNoActiveLease) {
			t.Fatalf("ConfirmMainProbation(nil lease) err = %v, want ErrHandoverNoActiveLease", err)
		}
		if !nilSess.Gate().Snapshot().State().IsFenced() || !nilSess.RenewPaused().Load() {
			t.Fatalf("ConfirmMainProbation(nil lease) did not fence/pause: gate=%s paused=%v",
				nilSess.Gate().Snapshot().State(), nilSess.RenewPaused().Load())
		}

		// 5. RunChildStageA(takeBack=true) with (0, nil) and (1 != 2, nil) returns mismatch error & skips markRolledBack!
		for _, tc := range []struct {
			name   string
			retGen int64
		}{
			{"takeback_stagea_zero_missing", 0},
			{"takeback_stagea_previous_gen_mismatch", 1},
		} {
			pDB, cDB, w, gen := runFreshHandover(t, tc.name)
			var markCalled atomic.Bool
			tbCfg := NewChildStageAConfig(cDB, "tb-"+tc.name, 5*time.Second, time.Second).
				WithSnapshotHooks(
					func(rctx context.Context, g int64) (string, string, bool, error) {
						st, tb, _, _, _, found, rerr := w.Handover().ReadHandoverTokens(rctx, cDB, g)
						return st, tb, found, rerr
					},
					func(context.Context) (int64, error) { return tc.retGen, nil },
					nil,
					func(context.Context, int64) error { markCalled.Store(true); return nil },
				)
			_, rerr := RunChildStageA(ctx, gen, true, tbCfg)
			if rerr == nil || !strings.Contains(rerr.Error(), "generation mismatch") {
				t.Fatalf("RunChildStageA(%s) err = %v, want generation mismatch error", tc.name, rerr)
			}
			if markCalled.Load() {
				t.Fatalf("RunChildStageA(%s) called markRolledBack despite missing/mismatched generation", tc.name)
			}
			_, _, _, rolledBack, confirmed, found, readErr := w.Handover().ReadHandoverTokens(ctx, pDB, gen)
			if readErr != nil || !found || rolledBack || confirmed {
				t.Fatalf("RunChildStageA(%s) mutated snapshot: found=%v rb=%v conf=%v err=%v", tc.name, found, rolledBack, confirmed, readErr)
			}
		}
	})
}
