package modelpool

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidColdRetryStateMachine generates scripted cold-run outcomes and
// proves the retry/backoff loop's call trace matches an independent oracle:
// the optional-effort retry fires at most once per preparation round and only
// under every guard, the folder-flag refusal replays exactly once with
// byFlag=false and one forget, and the loop always terminates. There are no
// timers or sleeps; "backoff" here is the deterministic retry ordering.
func TestRapidColdRetryStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		effortOptional := rapid.Bool().Draw(rt, "effortOptional")
		hasEffort := rapid.Bool().Draw(rt, "hasEffort")
		orchModel := rapid.Bool().Draw(rt, "orchModel")

		type outcome struct {
			unsup   bool
			errKind int // 0 nil, 1 effort-rejected, 2 folder-flag refused, 3 other
		}
		count := rapid.IntRange(1, 8).Draw(rt, "outcomes")
		queue := make([]outcome, count)
		for i := range queue {
			queue[i] = outcome{
				unsup:   rapid.Bool().Draw(rt, "unsup"),
				errKind: rapid.IntRange(0, 3).Draw(rt, "errKind"),
			}
		}

		errEffort := errors.New("effort tier unsupported")
		errRefused := errSentinel("folder flag refused")
		errOther := errors.New("boom")
		errOf := func(o outcome) error {
			switch o.errKind {
			case 1:
				return errEffort
			case 2:
				return errRefused
			case 3:
				return errOther
			default:
				return nil
			}
		}

		model := ""
		if orchModel {
			model = "gemini-orchestrator"
		}
		params := proto.ModelRunParams{Model: model, EffortOptional: effortOptional}
		if hasEffort {
			params.Effort = "high"
		}

		// Production trace.
		var prepared []bool
		var runFlags []bool
		forgets := 0
		qi := 0
		next := func() outcome {
			if qi < len(queue) {
				o := queue[qi]
				qi++
				return o
			}
			return outcome{}
		}
		_, gotErr := RunAgyColdIsolated[int](
			context.Background(), params, true, errRefused,
			func(byFlag bool) (int, error) {
				prepared = append(prepared, byFlag)
				return len(prepared), nil
			},
			func() { forgets++ },
			func(_ int, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
				o := next()
				runFlags = append(runFlags, includeEffort)
				return proto.ModelRunAnswer{}, o.unsup, errOf(o)
			},
		)

		// Independent oracle over a fresh copy of the script.
		q := append([]outcome(nil), queue...)
		oi := 0
		one := func() outcome {
			if oi < len(q) {
				o := q[oi]
				oi++
				return o
			}
			return outcome{}
		}
		wantPrepared := []bool{}
		wantRunFlags := []bool{}
		wantForgets := 0
		var wantErr error
		byFlag := true
		for {
			wantPrepared = append(wantPrepared, byFlag)
			o1 := one()
			wantRunFlags = append(wantRunFlags, true)
			err := errOf(o1)
			if err != nil && o1.unsup && effortOptional && hasEffort && !orchModel {
				o2 := one()
				wantRunFlags = append(wantRunFlags, false)
				err = errOf(o2)
			}
			if byFlag && errors.Is(err, errRefused) {
				wantForgets++
				byFlag = false
				continue
			}
			wantErr = err
			break
		}

		if len(prepared) != len(wantPrepared) {
			rt.Fatalf("prepared=%v want %v", prepared, wantPrepared)
		}
		for i := range wantPrepared {
			if prepared[i] != wantPrepared[i] {
				rt.Fatalf("prepared=%v want %v", prepared, wantPrepared)
			}
		}
		if len(runFlags) != len(wantRunFlags) {
			rt.Fatalf("runFlags=%v want %v (queue=%+v)", runFlags, wantRunFlags, queue)
		}
		for i := range wantRunFlags {
			if runFlags[i] != wantRunFlags[i] {
				rt.Fatalf("runFlags=%v want %v (queue=%+v)", runFlags, wantRunFlags, queue)
			}
		}
		if forgets != wantForgets {
			rt.Fatalf("forgets=%d want %d", forgets, wantForgets)
		}
		if !sameErrKind(gotErr, wantErr, errRefused) {
			rt.Fatalf("final err=%v want %v", gotErr, wantErr)
		}
		// Hard structural bounds: at most two preparation rounds, four runs, one forget.
		if len(prepared) > 2 || len(runFlags) > 4 || forgets > 1 {
			rt.Fatalf("loop bounds exceeded: prepared=%v runs=%v forgets=%d", prepared, runFlags, forgets)
		}
	})
}

func sameErrKind(got, want, refused error) bool {
	switch {
	case got == nil && want == nil:
		return true
	case got == nil || want == nil:
		return false
	case errors.Is(got, refused) && errors.Is(want, refused):
		return true
	case errors.Is(got, refused) != errors.Is(want, refused):
		return false
	default:
		return got.Error() == want.Error()
	}
}
