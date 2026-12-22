package dispatchcontrol

import (
	"context"
	"time"

	r "github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReworkAcceptedVerdict is the accepted review verdict the quality reader
// reconstructs for reviews that predate the current reopen cycle.
const ReworkAcceptedVerdict = "accepted"

// ReworkReview is the dispatch-relevant projection of one supervision review.
type ReworkReview struct {
	verdict       string
	reworkKind    string
	qualityDefect bool
	round         int
	at            time.Time
	checks        []assistantwire.ReviewCheck
}

// NewReworkReview builds one supervision-review projection from root facts.
func NewReworkReview(verdict, reworkKind string, qualityDefect bool, round int, at time.Time, checks []assistantwire.ReviewCheck) ReworkReview {
	return ReworkReview{verdict: verdict, reworkKind: reworkKind, qualityDefect: qualityDefect, round: round, at: at, checks: checks}
}

// ReworkEscalate runs the original supervisor rework path: the shadow quality
// observation, then the opt-in escalation ladder, labeling the context for
// the ordinary send when the ladder does not handle delivery. It returns the
// ladder action taken (for the receipt note), whether it handled delivery or an
// owner handoff, and the context for a fallback ordinary send. It is the
// component home of the root Service.reworkEscalate orchestration; the host
// supplies the ladder dependencies and the root review projection.
func ReworkEscalate(
	ctx context.Context,
	store any,
	deps r.Deps,
	id, project string,
	reopenedAt *time.Time,
	n int,
	read func(int) ReworkReview,
	kind, text string,
	publishSamples bool,
	logf func(string, ...any),
) (action string, done bool, retryCtx context.Context) {
	var samples any
	if publishSamples {
		samples = store
	}
	ctx, _, observeErr := Quality(ctx, samples, id, project, n, func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		rv := read(i)
		if reopenedAt != nil && rv.at.Before(*reopenedAt) {
			return ReworkAcceptedVerdict, "", 0, *reopenedAt, nil
		}
		return rv.verdict, LadderKind(rv), rv.round, rv.at, rv.checks
	})
	if observeErr != nil {
		logf("dispatch review observation unavailable: %T", observeErr)
	}
	cfg, err := r.Load(ctx, asSettingStore(store))
	if err != nil || !cfg.Enabled() {
		return "", false, ctx
	}
	vs, ks := make([]string, n), make([]string, n)
	for i := 0; i < n; i++ {
		rv := read(i)
		vs[i] = rv.verdict
		ks[i] = LadderKind(rv)
	}
	action, done, err = r.NewBridge(deps).Run(ctx, cfg, id, "", kind, text, vs, ks)
	if err != nil {
		logf("task %s: rework escalation fell back to ordinary send: %v", id, err)
	}
	return action, done, RetryContext(ctx, store, id, action, err)
}

// LadderKind maps a review's rework attribution to the ladder kind vocabulary.
func LadderKind(rv ReworkReview) string {
	return r.LadderKind(rv.reworkKind, rv.qualityDefect)
}

func asSettingStore(store any) r.SettingStore {
	st, _ := store.(r.SettingStore)
	return st
}
