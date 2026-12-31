package placement

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func advanceFakeClock(d time.Duration) {
	tm := time.NewTimer(d)
	defer tm.Stop()
	<-tm.C
}

func waitOrDone(ctx context.Context, d time.Duration) bool {
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return false
	case <-ctx.Done():
		return true
	}
}

func TestResolveSlowCandidatePolicyDefaultsOff(t *testing.T) {
	if p := ResolveSlowCandidatePolicy(nil); p.Enabled() {
		t.Fatalf("nil config must default off: %+v", p)
	}
	if p := ResolveSlowCandidatePolicy(&assistantwire.SlowCandidateBackoffConfig{}); p.Enabled() {
		t.Fatalf("zero config must default off: %+v", p)
	}
	p := ResolveSlowCandidatePolicy(&assistantwire.SlowCandidateBackoffConfig{Enabled: true})
	if !p.Enabled() || p.ProbeTimeout() != DefaultSlowCandidateProbeTimeout ||
		p.Cooldown() != DefaultSlowCandidateCooldown || p.MaxCandidates() != DefaultSlowCandidateMaxCandidates {
		t.Fatalf("enabled defaults = %+v", p)
	}
	custom := ResolveSlowCandidatePolicy(&assistantwire.SlowCandidateBackoffConfig{
		Enabled: true, ProbeTimeoutMS: 900, CooldownSeconds: 20, MaxCandidates: 4,
	})
	if custom.ProbeTimeout() != 900*time.Millisecond || custom.Cooldown() != 20*time.Second || custom.MaxCandidates() != 4 {
		t.Fatalf("custom policy = %+v", custom)
	}
}

func TestCooldownBookPerTaskMachineIsolationExpiryAndLockFreeEmptyPath(t *testing.T) {
	var book CooldownBook
	t0 := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	// Empty book must take the lock-free fast path without contending on mu.
	book.mu.Lock()
	book.ClearTask("todo-empty")
	if _, hot := book.CoolingDown("todo-empty", "host-1", t0); hot {
		book.mu.Unlock()
		t.Fatal("empty book reported hot")
	}
	if book.Len() != 0 {
		book.mu.Unlock()
		t.Fatalf("empty book Len = %d", book.Len())
	}
	book.mu.Unlock()

	book.Mark("todo-a", "host-1", t0, 45*time.Second)
	if _, hot := book.CoolingDown("todo-a", "host-1", t0.Add(44*time.Second)); !hot {
		t.Fatal("todo-a/host-1 must remain in cooldown before expiry")
	}
	if _, hot := book.CoolingDown("todo-b", "host-1", t0.Add(10*time.Second)); hot {
		t.Fatal("cooldown on todo-a must not block todo-b on the same host")
	}
	if _, hot := book.CoolingDown("todo-a", "host-2", t0.Add(10*time.Second)); hot {
		t.Fatal("cooldown on host-1 must not block host-2 for the same task")
	}
	if _, hot := book.CoolingDown("todo-a", "host-1", t0.Add(45*time.Second)); hot {
		t.Fatal("cooldown must expire at t0+ttl")
	}
	if book.Len() != 0 {
		t.Fatalf("expired entry must be pruned, len=%d", book.Len())
	}

	book.Mark("todo-a", "host-1", t0, 45*time.Second)
	book.Mark("todo-b", "host-1", t0, 45*time.Second)
	book.ClearTask("todo-a")
	if _, hot := book.CoolingDown("todo-a", "host-1", t0.Add(time.Second)); hot {
		t.Fatal("ClearTask must remove todo-a cooldown")
	}
	if _, hot := book.CoolingDown("todo-b", "host-1", t0.Add(time.Second)); !hot {
		t.Fatal("ClearTask(todo-a) must preserve todo-b cooldown")
	}
	book.ClearTask("todo-b")
	if book.Len() != 0 {
		t.Fatalf("cleared book Len = %d, want 0", book.Len())
	}
	// Once drained back to zero, the lock-free fast path applies again.
	book.mu.Lock()
	book.ClearTask("todo-b")
	book.mu.Unlock()
}

func TestAssignFailureOutcomeSafetyBoundaries(t *testing.T) {
	safe := NewAssignFailureOutcome(true, false, false, false, false, false)
	if !safe.SafeToFailover() || !safe.ShouldCoolDown() {
		t.Fatalf("pre-workspace read-only timeout must allow failover and cooldown: %+v", safe)
	}
	for _, tc := range []struct {
		name         string
		outcome      AssignFailureOutcome
		wantFailover bool
		wantCooldown bool
	}{
		{"non-timeout", NewAssignFailureOutcome(false, false, false, false, false, false), false, false},
		{"confirmed refusal", NewAssignRefusalOutcome(false, false, false), true, false},
		{"refusal with version conflict", NewAssignRefusalOutcome(true, false, false), false, false},
		{"refusal with parent cancel", NewAssignRefusalOutcome(false, true, false), false, false},
		{"refusal with budget exhausted", NewAssignRefusalOutcome(false, false, true), false, false},
		{"workspace touched", NewAssignFailureOutcome(true, true, false, false, false, false), false, false},
		{"commit attempted", NewAssignFailureOutcome(true, false, true, false, false, false), false, false},
		{"version conflict", NewAssignFailureOutcome(true, false, false, true, false, false), false, false},
		{"parent canceled", NewAssignFailureOutcome(true, false, false, false, true, false), false, false},
		{"budget exhausted", NewAssignFailureOutcome(true, false, false, false, false, true), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.outcome.SafeToFailover(); got != tc.wantFailover {
				t.Fatalf("SafeToFailover = %v, want %v", got, tc.wantFailover)
			}
			if got := tc.outcome.ShouldCoolDown(); got != tc.wantCooldown {
				t.Fatalf("ShouldCoolDown = %v, want %v", got, tc.wantCooldown)
			}
		})
	}
	if WorkspacePrepared(false, false, false) {
		t.Fatal("unprepared workspace reported prepared")
	}
	if !WorkspacePrepared(true, false, false) || !WorkspacePrepared(false, true, false) || !WorkspacePrepared(false, false, true) {
		t.Fatal("created, reused, or node-dispatched workspace must report prepared")
	}
}

func TestRunSlowCandidateFallbackSynctestScenarios(t *testing.T) {
	basePolicy := ResolveSlowCandidatePolicy(&assistantwire.SlowCandidateBackoffConfig{
		Enabled: true, ProbeTimeoutMS: 2500, CooldownSeconds: 45, MaxCandidates: 3,
	})

	t.Run("slow leader cools down and fast runner-up wins once", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var book CooldownBook
			t0 := time.Now()
			parent := context.Background()
			assignCtx, cancel := context.WithTimeout(parent, 8*time.Second)
			defer cancel()

			var probed, assigned, timeouts []string
			res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-1",
				[]string{"host-a", "host-b", "host-c"}, nil, false, basePolicy, &book, nil,
				func(id string) { timeouts = append(timeouts, id) },
				func(probeCtx context.Context, id string, _ bool) ProbeCandidateResult {
					probed = append(probed, id)
					dl, ok := probeCtx.Deadline()
					if !ok || dl.After(t0.Add(8*time.Second)) {
						t.Fatalf("probe deadline %v exceeds overall 8s deadline", dl)
					}
					if id == "host-a" {
						<-probeCtx.Done()
						return NewProbeCandidateResult(false, false, true)
					}
					waitOrDone(probeCtx, 20*time.Millisecond)
					return NewProbeCandidateResult(true, false, false)
				},
				func(_ context.Context, id string, _ time.Duration) AssignCandidateResult {
					assigned = append(assigned, id)
					return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
				})
			if !res.Assigned() || res.ChosenMachine() != "host-b" {
				t.Fatalf("result = %+v, want assigned host-b", res)
			}
			if !slices.Equal(probed, []string{"host-a", "host-b"}) || !slices.Equal(assigned, []string{"host-b"}) {
				t.Fatalf("probed=%v assigned=%v", probed, assigned)
			}
			if !slices.Equal(timeouts, []string{"host-a"}) {
				t.Fatalf("timeouts=%v, want [host-a]", timeouts)
			}
			if book.Len() != 0 {
				t.Fatalf("successful assignment must clear task cooldowns, len=%d", book.Len())
			}
		})
	})

	t.Run("all candidates timeout enter cooldown and fresh retry skips then succeeds after expiry", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var book CooldownBook
			t0 := time.Now()
			parent := context.Background()
			assignCtx, cancel := context.WithTimeout(parent, 8*time.Second)
			defer cancel()

			var assigned []string
			res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-2",
				[]string{"host-a", "host-b", "host-c"}, nil, false, basePolicy, &book, nil, nil,
				func(probeCtx context.Context, _ string, _ bool) ProbeCandidateResult {
					<-probeCtx.Done()
					return NewProbeCandidateResult(false, false, true)
				},
				func(_ context.Context, id string, _ time.Duration) AssignCandidateResult {
					assigned = append(assigned, id)
					return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
				})
			if res.Assigned() || !res.AnyTimedOut() || len(assigned) != 0 {
				t.Fatalf("all-timeout result = %+v assigned=%v", res, assigned)
			}
			if time.Since(t0) > 8*time.Second {
				t.Fatalf("elapsed %v exceeded 8s budget", time.Since(t0))
			}
			for _, id := range []string{"host-a", "host-b", "host-c"} {
				if _, hot := book.CoolingDown("todo-2", id, time.Now()); !hot {
					t.Fatalf("%s must be in cooldown right after pass 1", id)
				}
			}

			// Second attempt at +30s with a fresh valid 8s budget skips all cooled candidates without probing them.
			advanceFakeClock(30 * time.Second)
			assignCtx2, cancel2 := context.WithTimeout(parent, 8*time.Second)
			defer cancel2()
			var secondProbed []string
			res2 := RunSlowCandidateFallback(parent, assignCtx2, time.Now, time.Now, "todo-2",
				[]string{"host-a", "host-b", "host-c"}, nil, false, basePolicy, &book, nil, nil,
				func(_ context.Context, id string, _ bool) ProbeCandidateResult {
					secondProbed = append(secondProbed, id)
					return NewProbeCandidateResult(true, false, false)
				},
				func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
					return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
				})
			if !res2.AllCoolingDown() || len(secondProbed) != 0 {
				t.Fatalf("second attempt = %+v probed=%v, want allCoolingDown with 0 probes", res2, secondProbed)
			}

			// Third attempt after cooldown expiry with a fresh 8s budget probes and assigns host-a.
			advanceFakeClock(25 * time.Second)
			assignCtx3, cancel3 := context.WithTimeout(parent, 8*time.Second)
			defer cancel3()
			res3 := RunSlowCandidateFallback(parent, assignCtx3, time.Now, time.Now, "todo-2",
				[]string{"host-a", "host-b", "host-c"}, nil, false, basePolicy, &book, nil, nil,
				func(_ context.Context, _ string, _ bool) ProbeCandidateResult {
					return NewProbeCandidateResult(true, false, false)
				},
				func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
					return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
				})
			if !res3.Assigned() || res3.ChosenMachine() != "host-a" || book.Len() != 0 {
				t.Fatalf("third attempt after expiry = %+v cooldowns=%d", res3, book.Len())
			}
		})
	})

	t.Run("overall budget exhaustion never cools trailing healthy candidate", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var book CooldownBook
			parent := context.Background()
			// Overall budget 6s with 2.5s per-candidate probe: slow-1 (2.5s) and slow-2 (2.5s) leave only 1s
			// for healthy-tail (which needs 1.2s). healthy-tail is cut short by overall budget and must NOT cool down.
			assignCtx, cancel := context.WithTimeout(parent, 6*time.Second)
			defer cancel()
			res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-budget",
				[]string{"slow-1", "slow-2", "healthy-tail"}, nil, false, basePolicy, &book, nil, nil,
				func(probeCtx context.Context, id string, _ bool) ProbeCandidateResult {
					if id == "healthy-tail" {
						if waitOrDone(probeCtx, 1200*time.Millisecond) {
							return NewProbeCandidateResult(false, false, true)
						}
						return NewProbeCandidateResult(true, false, false)
					}
					<-probeCtx.Done()
					return NewProbeCandidateResult(false, false, true)
				},
				func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
					return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
				})
			if res.Assigned() || !res.AnyTimedOut() {
				t.Fatalf("first pass result = %+v, want unassigned timeout", res)
			}
			now := time.Now()
			for _, slow := range []string{"slow-1", "slow-2"} {
				if _, hot := book.CoolingDown("todo-budget", slow, now); !hot {
					t.Fatalf("%s must enter cooldown", slow)
				}
			}
			if _, hot := book.CoolingDown("todo-budget", "healthy-tail", now); hot {
				t.Fatal("trailing healthy candidate truncated by overall budget must not enter cooldown")
			}

			// Immediate next attempt with a fresh 6s budget skips slow-1/slow-2 and succeeds on healthy-tail.
			assignCtx2, cancel2 := context.WithTimeout(parent, 6*time.Second)
			defer cancel2()
			var secondProbed []string
			res2 := RunSlowCandidateFallback(parent, assignCtx2, time.Now, time.Now, "todo-budget",
				[]string{"slow-1", "slow-2", "healthy-tail"}, nil, false, basePolicy, &book, nil, nil,
				func(probeCtx context.Context, id string, _ bool) ProbeCandidateResult {
					secondProbed = append(secondProbed, id)
					if waitOrDone(probeCtx, 1200*time.Millisecond) {
						return NewProbeCandidateResult(false, false, true)
					}
					return NewProbeCandidateResult(true, false, false)
				},
				func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
					return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
				})
			if !res2.Assigned() || res2.ChosenMachine() != "healthy-tail" || !slices.Equal(secondProbed, []string{"healthy-tail"}) {
				t.Fatalf("retry result = %+v probed=%v, want healthy-tail only", res2, secondProbed)
			}
		})
	})

	t.Run("max_candidates 1 still allows counted machine into launcher swap pass 2", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			ranked []string
		}{
			{"single candidate", []string{"host-a"}},
			{"multiple candidates cap respected", []string{"host-a", "host-b"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var book CooldownBook
					cap1 := ResolveSlowCandidatePolicy(&assistantwire.SlowCandidateBackoffConfig{
						Enabled: true, ProbeTimeoutMS: 2500, CooldownSeconds: 45, MaxCandidates: 1,
					})
					parent := context.Background()
					assignCtx, cancel := context.WithTimeout(parent, 8*time.Second)
					defer cancel()
					var probed []string
					res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-cap1",
						tc.ranked, nil, true, cap1, &book, nil, nil,
						func(_ context.Context, id string, checkPresence bool) ProbeCandidateResult {
							probed = append(probed, fmt.Sprintf("%s:%v", id, checkPresence))
							if checkPresence {
								return NewProbeCandidateResult(false, true, false)
							}
							return NewProbeCandidateResult(true, false, false)
						},
						func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
							return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
						})
					if !res.Assigned() || res.ChosenMachine() != "host-a" || res.Attempts() != 1 {
						t.Fatalf("cap1 result = %+v, want host-a with attempts=1", res)
					}
					if !slices.Equal(probed, []string{"host-a:true", "host-a:false"}) {
						t.Fatalf("probed = %v, want [host-a:true host-a:false]", probed)
					}
				})
			})
		}
	})

	t.Run("delayed task probe marks cooldown with current injected clock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var book CooldownBook
			shortPolicy := ResolveSlowCandidatePolicy(&assistantwire.SlowCandidateBackoffConfig{
				Enabled: true, ProbeTimeoutMS: 2500, CooldownSeconds: 5, MaxCandidates: 2,
			})
			sweepStart := time.Now()
			// Simulate earlier tasks in the same sweep taking 10s (> 5s cooldown) before this task starts probing.
			advanceFakeClock(10 * time.Second)
			parent := context.Background()
			assignCtx, cancel := context.WithTimeout(parent, 8*time.Second)
			defer cancel()

			res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-late",
				[]string{"host-a"}, nil, false, shortPolicy, &book, nil, nil,
				func(probeCtx context.Context, _ string, _ bool) ProbeCandidateResult {
					<-probeCtx.Done()
					return NewProbeCandidateResult(false, false, true)
				},
				func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
					t.Fatal("assign must not run")
					return AssignCandidateResult{}
				})
			if res.Assigned() || !res.AnyTimedOut() {
				t.Fatalf("result = %+v", res)
			}
			// Timeout occurred at sweepStart+12.5s -> cooldown must hold until sweepStart+17.5s, NOT sweepStart+5s.
			if _, hot := book.CoolingDown("todo-late", "host-a", sweepStart.Add(15*time.Second)); !hot {
				t.Fatal("cooldown marked with stale start clock expired prematurely")
			}
			if _, hot := book.CoolingDown("todo-late", "host-a", sweepStart.Add(17500*time.Millisecond)); hot {
				t.Fatal("cooldown did not expire at markTime+5s")
			}
		})
	})

	t.Run("atomic lastMachine and lastErr clears stale error on newer probe timeout", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var book CooldownBook
			parent := context.Background()
			assignCtx, cancel := context.WithTimeout(parent, 8*time.Second)
			defer cancel()
			errA := errors.New("host-a stage1 timeout")

			res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-atomic",
				[]string{"host-a", "host-b"}, nil, false, basePolicy, &book, nil, nil,
				func(probeCtx context.Context, id string, _ bool) ProbeCandidateResult {
					if id == "host-a" {
						return NewProbeCandidateResult(true, false, false)
					}
					<-probeCtx.Done()
					return NewProbeCandidateResult(false, false, true)
				},
				func(_ context.Context, id string, _ time.Duration) AssignCandidateResult {
					if id != "host-a" {
						t.Fatalf("unexpected assign on %s", id)
					}
					return NewAssignCandidateResult(false, NewAssignFailureOutcome(true, false, false, false, false, false), errA)
				})
			if res.Assigned() || res.LastMachine() != "host-b" || res.LastErr() != nil {
				t.Fatalf("lastMachine=%q lastErr=%v, want host-b and nil", res.LastMachine(), res.LastErr())
			}
		})
	})

	t.Run("parent cancel stops immediately without cooling down", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var book CooldownBook
			parent, cancelParent := context.WithCancel(context.Background())
			assignCtx, cancelAssign := context.WithTimeout(parent, 8*time.Second)
			defer cancelAssign()

			var probed []string
			res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-3",
				[]string{"host-a", "host-b"}, nil, false, basePolicy, &book, nil, nil,
				func(_ context.Context, id string, _ bool) ProbeCandidateResult {
					probed = append(probed, id)
					cancelParent()
					return NewProbeCandidateResult(false, false, true)
				},
				func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
					t.Fatal("assign must not run after parent cancel")
					return AssignCandidateResult{}
				})
			if !res.ParentCanceled() || res.Assigned() || !slices.Equal(probed, []string{"host-a"}) || book.Len() != 0 {
				t.Fatalf("parent cancel result=%+v probed=%v cooldowns=%d", res, probed, book.Len())
			}
		})
	})

	for _, tc := range []struct {
		name    string
		outcome AssignFailureOutcome
		wantVer bool
		wantUns bool
	}{
		{"workspace side effect stops failover", NewAssignFailureOutcome(true, true, false, false, false, false), false, true},
		{"commit result unknown stops failover", NewAssignFailureOutcome(false, true, true, false, false, false), false, true},
		{"queue version conflict stops failover", NewAssignFailureOutcome(false, true, true, true, false, false), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var book CooldownBook
				parent := context.Background()
				assignCtx, cancel := context.WithTimeout(parent, 8*time.Second)
				defer cancel()
				var probed []string
				res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-safe",
					[]string{"host-a", "host-b"}, nil, false, basePolicy, &book, nil, nil,
					func(_ context.Context, id string, _ bool) ProbeCandidateResult {
						probed = append(probed, id)
						return NewProbeCandidateResult(true, false, false)
					},
					func(_ context.Context, _ string, _ time.Duration) AssignCandidateResult {
						return NewAssignCandidateResult(false, tc.outcome, errors.New("stop"))
					})
				if res.Assigned() || !slices.Equal(probed, []string{"host-a"}) || book.Len() != 0 {
					t.Fatalf("result=%+v probed=%v cooldowns=%d", res, probed, book.Len())
				}
				if res.VersionConflict() != tc.wantVer || res.StoppedUnsafe() != tc.wantUns {
					t.Fatalf("flags versionConflict=%v stoppedUnsafe=%v, want %v %v",
						res.VersionConflict(), res.StoppedUnsafe(), tc.wantVer, tc.wantUns)
				}
			})
		})
	}
}

func TestCandidateProbeDeadlineNeverExceedsOverallProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		offsetMS := rapid.IntRange(0, 10000).Draw(rt, "offset_ms")
		overallMS := rapid.IntRange(100, 8000).Draw(rt, "overall_ms")
		perCandMS := rapid.IntRange(-100, 10000).Draw(rt, "per_cand_ms")

		now := base.Add(time.Duration(offsetMS) * time.Millisecond)
		overall := base.Add(time.Duration(overallMS) * time.Millisecond)
		perCand := time.Duration(perCandMS) * time.Millisecond

		dl, ok := CandidateProbeDeadline(now, overall, perCand)
		if perCand <= 0 || !overall.After(now) {
			if ok {
				rt.Fatalf("expected ok=false for now=%v overall=%v perCand=%v, got dl=%v", now, overall, perCand, dl)
			}
			return
		}
		if !ok {
			rt.Fatalf("expected ok=true for now=%v overall=%v perCand=%v", now, overall, perCand)
		}
		if dl.After(overall) {
			rt.Fatalf("candidate deadline %v exceeded overall deadline %v", dl, overall)
		}
		if dl.After(now.Add(perCand)) || !dl.After(now) {
			rt.Fatalf("candidate deadline %v outside (now=%v, now+perCand=%v]", dl, now, now.Add(perCand))
		}
	})
}

func TestSlowCandidateBackoffCoreTableAndProperty(t *testing.T) {
	type candSpec struct {
		id           string
		kind         string
		probeDelayMS int
		preCooled    bool
		cancelParent bool
	}
	type runStats struct {
		attempts            int
		assigned            bool
		slowTimeout         bool
		budgetExhaustedTail bool
		missingLauncherSwap bool
		stage1Timeout       bool
		unsafeStop          bool
		versionConflict     bool
		parentCancel        bool
		allCoolingDown      bool
	}
	runScenario := func(
		overallBudget, probeTimeout time.Duration,
		cooldownSec, maxCandidates int,
		allowSwap bool,
		specs []candSpec,
	) (runStats, string) {
		var st runStats
		var failMsg string
		synctest.Test(t, func(_ *testing.T) {
			start := time.Now()
			overallDeadline := start.Add(overallBudget)
			var book CooldownBook
			ranked := make([]string, len(specs))
			byID := make(map[string]candSpec, len(specs))
			for i, sp := range specs {
				ranked[i] = sp.id
				byID[sp.id] = sp
				if sp.preCooled {
					book.Mark("todo-prop", sp.id, start, time.Duration(cooldownSec)*time.Second)
				}
			}
			policy := ResolveSlowCandidatePolicy(&assistantwire.SlowCandidateBackoffConfig{
				Enabled:         true,
				ProbeTimeoutMS:  int(probeTimeout / time.Millisecond),
				CooldownSeconds: cooldownSec,
				MaxCandidates:   maxCandidates,
			})
			parent, cancelParent := context.WithCancel(context.Background())
			defer cancelParent()
			assignCtx, cancelAssign := context.WithDeadline(parent, overallDeadline)
			defer cancelAssign()

			starts := 0
			stoppedUnsafeOrConflict := false
			canceledHost := ""
			budgetTruncatedHosts := map[string]bool{}
			res := RunSlowCandidateFallback(parent, assignCtx, time.Now, time.Now, "todo-prop",
				ranked, nil, allowSwap, policy, &book, nil, nil,
				func(probeCtx context.Context, id string, checkPresence bool) ProbeCandidateResult {
					if stoppedUnsafeOrConflict {
						failMsg = fmt.Sprintf("probed %s after unsafe/conflict boundary", id)
						return NewProbeCandidateResult(false, false, false)
					}
					if starts > 0 {
						failMsg = fmt.Sprintf("probed %s after task already started", id)
						return NewProbeCandidateResult(false, false, false)
					}
					dl, ok := probeCtx.Deadline()
					if !ok || dl.After(overallDeadline) {
						failMsg = fmt.Sprintf("probe deadline %v exceeded overall deadline %v", dl, overallDeadline)
						return NewProbeCandidateResult(false, false, false)
					}
					b := byID[id]
					if b.cancelParent {
						canceledHost = id
						st.parentCancel = true
						cancelParent()
						return NewProbeCandidateResult(false, false, true)
					}
					switch b.kind {
					case "slow_timeout":
						<-probeCtx.Done()
						if assignCtx.Err() != nil {
							st.budgetExhaustedTail = true
							budgetTruncatedHosts[id] = true
						} else {
							st.slowTimeout = true
						}
						return NewProbeCandidateResult(false, false, true)
					case "unhealthy":
						if waitOrDone(probeCtx, time.Duration(b.probeDelayMS)*time.Millisecond) {
							if assignCtx.Err() != nil {
								st.budgetExhaustedTail = true
								budgetTruncatedHosts[id] = true
							}
							return NewProbeCandidateResult(false, false, true)
						}
						return NewProbeCandidateResult(false, false, false)
					case "missing_launcher":
						if waitOrDone(probeCtx, time.Duration(b.probeDelayMS)*time.Millisecond) {
							if assignCtx.Err() != nil {
								st.budgetExhaustedTail = true
								budgetTruncatedHosts[id] = true
							}
							return NewProbeCandidateResult(false, false, true)
						}
						if checkPresence {
							return NewProbeCandidateResult(false, true, false)
						}
						st.missingLauncherSwap = true
						return NewProbeCandidateResult(true, false, false)
					default:
						if waitOrDone(probeCtx, time.Duration(b.probeDelayMS)*time.Millisecond) {
							if assignCtx.Err() != nil {
								st.budgetExhaustedTail = true
								budgetTruncatedHosts[id] = true
							}
							return NewProbeCandidateResult(false, false, true)
						}
						return NewProbeCandidateResult(true, false, false)
					}
				},
				func(aCtx context.Context, id string, pTimeout time.Duration) AssignCandidateResult {
					if stoppedUnsafeOrConflict || starts > 0 {
						failMsg = fmt.Sprintf("assigned %s after stop or start", id)
						return NewAssignCandidateResult(false, AssignFailureOutcome{}, errors.New("bad"))
					}
					b := byID[id]
					switch b.kind {
					case "stage1_timeout":
						st.stage1Timeout = true
						pCtx, cancelP, ok := CandidateProbeContext(parent, aCtx, time.Now(), pTimeout)
						if !ok {
							st.budgetExhaustedTail = true
							budgetTruncatedHosts[id] = true
							return NewAssignCandidateResult(false, NewAssignFailureOutcome(true, false, false, false, parent.Err() != nil, true), errors.New("budget"))
						}
						<-pCtx.Done()
						cancelP()
						exhausted := aCtx.Err() != nil
						if exhausted {
							st.budgetExhaustedTail = true
							budgetTruncatedHosts[id] = true
						}
						return NewAssignCandidateResult(false, NewAssignFailureOutcome(true, false, false, false, parent.Err() != nil, exhausted), errors.New("timeout"))
					case "workspace_timeout":
						stoppedUnsafeOrConflict = true
						st.unsafeStop = true
						return NewAssignCandidateResult(false, NewAssignFailureOutcome(true, true, false, false, false, false), errors.New("workspace"))
					case "commit_unknown":
						stoppedUnsafeOrConflict = true
						st.unsafeStop = true
						return NewAssignCandidateResult(false, NewAssignFailureOutcome(false, true, true, false, false, false), errors.New("db"))
					case "version_conflict":
						stoppedUnsafeOrConflict = true
						st.versionConflict = true
						return NewAssignCandidateResult(false, NewAssignFailureOutcome(false, true, true, true, false, false), errors.New("conflict"))
					default:
						starts++
						st.assigned = true
						return NewAssignCandidateResult(true, AssignFailureOutcome{}, nil)
					}
				})

			if failMsg != "" {
				return
			}
			end := time.Now()
			st.attempts = res.Attempts()
			st.allCoolingDown = res.AllCoolingDown()
			if end.After(overallDeadline) {
				failMsg = fmt.Sprintf("simulated time %v exceeded overall deadline %v", end, overallDeadline)
				return
			}
			if starts > 1 {
				failMsg = fmt.Sprintf("task started %d times, want at most 1", starts)
				return
			}
			if res.Assigned() != (starts == 1) {
				failMsg = fmt.Sprintf("res.Assigned()=%v but starts=%d", res.Assigned(), starts)
				return
			}
			if maxCandidates > 0 && res.Attempts() > maxCandidates {
				failMsg = fmt.Sprintf("attempts=%d exceeded maxCandidates=%d", res.Attempts(), maxCandidates)
				return
			}
			if canceledHost != "" {
				if !res.ParentCanceled() {
					failMsg = fmt.Sprintf("parent cancellation on %s not reported", canceledHost)
					return
				}
				if !byID[canceledHost].preCooled {
					if _, hot := book.CoolingDown("todo-prop", canceledHost, end); hot {
						failMsg = fmt.Sprintf("canceled host %s must not enter cooldown", canceledHost)
						return
					}
				}
			}
			for id := range budgetTruncatedHosts {
				if !byID[id].preCooled {
					if _, hot := book.CoolingDown("todo-prop", id, end); hot {
						failMsg = fmt.Sprintf("budget-exhausted host %s must not enter cooldown", id)
						return
					}
				}
			}
			for _, id := range ranked {
				if _, hot := book.CoolingDown("todo-other", id, end); hot {
					failMsg = fmt.Sprintf("cooldown leaked to todo-other on %s", id)
					return
				}
				if _, hot := book.CoolingDown("todo-prop", id, end.Add(time.Duration(cooldownSec)*time.Second)); hot {
					failMsg = fmt.Sprintf("cooldown on %s did not expire after %ds", id, cooldownSec)
					return
				}
			}
		})
		return st, failMsg
	}

	// 1. Unconditional core scenario table covering every critical branch deterministically.
	for _, tc := range []struct {
		name      string
		budgetMS  int
		probeMS   int
		maxCand   int
		allowSwap bool
		specs     []candSpec
		check     func(t *testing.T, st runStats)
	}{
		{
			name: "healthy immediate win", budgetMS: 8000, probeMS: 2500, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.assigned || st.attempts != 1 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "slow timeout failover to healthy", budgetMS: 8000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "slow_timeout"}, {id: "h2", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.slowTimeout || !st.assigned || st.attempts != 2 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "budget exhausted tail never cooled", budgetMS: 3000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "slow_timeout"}, {id: "h2", kind: "healthy", probeDelayMS: 1500}},
			check: func(t *testing.T, st runStats) {
				if !st.slowTimeout || !st.budgetExhaustedTail || st.assigned {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "missing launcher pass 2 with cap 1", budgetMS: 8000, probeMS: 2000, maxCand: 1, allowSwap: true,
			specs: []candSpec{{id: "h1", kind: "missing_launcher", probeDelayMS: 10}, {id: "h2", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.missingLauncherSwap || !st.assigned || st.attempts != 1 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "stage1 timeout then healthy", budgetMS: 8000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "stage1_timeout", probeDelayMS: 10}, {id: "h2", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.stage1Timeout || !st.assigned || st.attempts != 2 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "workspace side effect stops unsafe", budgetMS: 8000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "workspace_timeout", probeDelayMS: 10}, {id: "h2", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.unsafeStop || st.assigned || st.attempts != 1 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "commit unknown stops unsafe", budgetMS: 8000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "commit_unknown", probeDelayMS: 10}, {id: "h2", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.unsafeStop || st.assigned || st.attempts != 1 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "version conflict stops", budgetMS: 8000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "version_conflict", probeDelayMS: 10}, {id: "h2", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.versionConflict || st.assigned || st.attempts != 1 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "parent cancel stops immediately", budgetMS: 8000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "slow_timeout", cancelParent: true}, {id: "h2", kind: "healthy", probeDelayMS: 10}},
			check: func(t *testing.T, st runStats) {
				if !st.parentCancel || st.assigned || st.attempts != 1 {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
		{
			name: "all cooling down skips probes", budgetMS: 8000, probeMS: 2000, maxCand: 4,
			specs: []candSpec{{id: "h1", kind: "healthy", preCooled: true}, {id: "h2", kind: "healthy", preCooled: true}},
			check: func(t *testing.T, st runStats) {
				if !st.allCoolingDown || st.attempts != 0 || st.assigned {
					t.Fatalf("unexpected stats: %+v", st)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, failMsg := runScenario(
				time.Duration(tc.budgetMS)*time.Millisecond,
				time.Duration(tc.probeMS)*time.Millisecond,
				45, tc.maxCand, tc.allowSwap, tc.specs,
			)
			if failMsg != "" {
				t.Fatal(failMsg)
			}
			tc.check(t, st)
		})
	}

	// 2. Rapid property perturbation across all regimes, asserting non-zero coverage of every branch.
	var (
		totalAttempts          int
		hitAssigned            int
		hitSlowTimeout         int
		hitBudgetExhaustedTail int
		hitMissingLauncherSwap int
		hitStage1Timeout       int
		hitUnsafeStop          int
		hitVersionConflict     int
		hitParentCancel        int
		hitAllCoolingDown      int
	)
	rapid.Check(t, func(rt *rapid.T) {
		regime := rapid.SampledFrom([]string{
			"mixed", "budget_exhausted", "launcher_swap", "all_cooling",
			"unsafe_boundary", "version_conflict", "parent_cancel", "stage1_timeout",
		}).Draw(rt, "regime")
		overallBudget := time.Duration(rapid.IntRange(500, 8000).Draw(rt, "overall_budget_ms")) * time.Millisecond
		probeTimeout := time.Duration(rapid.IntRange(100, 4000).Draw(rt, "probe_timeout_ms")) * time.Millisecond
		cooldownSec := rapid.IntRange(1, 600).Draw(rt, "cooldown_sec")
		maxCandidates := rapid.IntRange(0, 8).Draw(rt, "max_candidates")
		allowSwap := rapid.Bool().Draw(rt, "allow_swap")
		n := rapid.IntRange(1, 6).Draw(rt, "num_candidates")

		specs := make([]candSpec, n)
		for i := 0; i < n; i++ {
			id := "host-" + string(rune('a'+i))
			kind := rapid.SampledFrom([]string{
				"healthy", "slow_timeout", "unhealthy", "missing_launcher",
				"stage1_timeout", "workspace_timeout", "commit_unknown", "version_conflict",
			}).Draw(rt, "kind_"+id)
			specs[i] = candSpec{
				id:           id,
				kind:         kind,
				probeDelayMS: rapid.IntRange(1, 250).Draw(rt, "delay_"+id),
				preCooled:    rapid.IntRange(0, 3).Draw(rt, "cooled_"+id) == 0,
			}
		}
		switch regime {
		case "budget_exhausted":
			overallBudget = time.Duration(rapid.IntRange(1200, 3000).Draw(rt, "tight_budget_ms")) * time.Millisecond
			probeTimeout = time.Duration(rapid.IntRange(800, 1500).Draw(rt, "tight_probe_ms")) * time.Millisecond
			if n < 2 {
				specs = append(specs, candSpec{id: "host-b", kind: "healthy", probeDelayMS: 200})
			}
			for i := range specs {
				specs[i].preCooled = false
				specs[i].kind = "slow_timeout"
			}
			maxCandidates = len(specs)
		case "launcher_swap":
			allowSwap = true
			specs[0].preCooled = false
			specs[0].kind = "missing_launcher"
			specs[0].probeDelayMS = rapid.IntRange(1, 50).Draw(rt, "swap_delay")
			if maxCandidates == 0 {
				maxCandidates = 1
			}
		case "all_cooling":
			for i := range specs {
				specs[i].preCooled = true
			}
		case "unsafe_boundary":
			specs[0].preCooled = false
			specs[0].kind = rapid.SampledFrom([]string{"workspace_timeout", "commit_unknown"}).Draw(rt, "unsafe_kind")
			specs[0].probeDelayMS = rapid.IntRange(1, 50).Draw(rt, "unsafe_delay")
		case "version_conflict":
			specs[0].preCooled = false
			specs[0].kind = "version_conflict"
			specs[0].probeDelayMS = rapid.IntRange(1, 50).Draw(rt, "ver_delay")
		case "parent_cancel":
			specs[0].preCooled = false
			specs[0].cancelParent = true
		case "stage1_timeout":
			specs[0].preCooled = false
			specs[0].kind = "stage1_timeout"
			specs[0].probeDelayMS = rapid.IntRange(1, 50).Draw(rt, "s1_delay")
			if probeTimeout >= overallBudget {
				probeTimeout = overallBudget / 2
			}
		}

		st, failMsg := runScenario(overallBudget, probeTimeout, cooldownSec, maxCandidates, allowSwap, specs)
		if failMsg != "" {
			rt.Fatal(failMsg)
		}
		totalAttempts += st.attempts
		if st.assigned {
			hitAssigned++
		}
		if st.slowTimeout {
			hitSlowTimeout++
		}
		if st.budgetExhaustedTail {
			hitBudgetExhaustedTail++
		}
		if st.missingLauncherSwap {
			hitMissingLauncherSwap++
		}
		if st.stage1Timeout {
			hitStage1Timeout++
		}
		if st.unsafeStop {
			hitUnsafeStop++
		}
		if st.versionConflict {
			hitVersionConflict++
		}
		if st.parentCancel {
			hitParentCancel++
		}
		if st.allCoolingDown {
			hitAllCoolingDown++
		}
	})

	if totalAttempts == 0 || hitAssigned == 0 || hitSlowTimeout == 0 || hitBudgetExhaustedTail == 0 ||
		hitMissingLauncherSwap == 0 || hitStage1Timeout == 0 || hitUnsafeStop == 0 ||
		hitVersionConflict == 0 || hitParentCancel == 0 || hitAllCoolingDown == 0 {
		t.Fatalf("property run did not cover every branch: attempts=%d assigned=%d slow=%d budget=%d swap=%d stage1=%d unsafe=%d ver=%d cancel=%d allCool=%d",
			totalAttempts, hitAssigned, hitSlowTimeout, hitBudgetExhaustedTail,
			hitMissingLauncherSwap, hitStage1Timeout, hitUnsafeStop,
			hitVersionConflict, hitParentCancel, hitAllCoolingDown)
	}
}
