package models

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
)

const judgePurpose = "inbox.judge"

type judgeKey struct{}

// Judgment follows one synchronous JSON request. Resolve and fallback can make
// several counted calls. Only the outer Chat result tells us whether a subsequent
// error came from decoding the business object. Never keep a reply or an error.
type Judgment struct {
	component              *Component
	sample                 db.JudgeSample
	asked, answered, saved bool
}

func (s *Component) BeginJudge(ctx context.Context, operation, round string) (context.Context, *Judgment) {
	j := &Judgment{component: s, sample: db.JudgeSample{Operation: operation, Round: round, Effort: "unknown", Latency: "unknown"}}
	return j.Context(ctx), j
}

func DoneRound(failures int, recovery bool) string {
	if recovery {
		return "recovery"
	}
	switch failures {
	case 0:
		return "first"
	case 1, 2, 3, 4:
		return []string{"deferred_1", "deferred_2", "deferred_3", "deferred_4"}[failures-1]
	default:
		return "other"
	}
}

func judgment(ctx context.Context) *Judgment {
	j, _ := ctx.Value(judgeKey{}).(*Judgment)
	return j
}

// DoneModel is also used by standalone checks without a turn ledger.
func (s *Component) DoneModel(ctx context.Context) *ai.Client {
	if j := judgment(ctx); j != nil {
		return j.Model()
	}
	return s.PurposeModelFor(judgePurpose, "done_auto")
}

func (j *Judgment) Model() *ai.Client {
	return j.observe(j.component.PurposeModelFor(judgePurpose, j.sample.Operation))
}

func (j *Judgment) observe(client *ai.Client) *ai.Client {
	j.asked = true
	return client.WithResult(func(_ ai.Reply, err error) { j.answered = err == nil })
}

// Finish records a single business result, independent of model_usage.failures.
func (j *Judgment) Finish(err error, state string, evidenceRejected bool) {
	if !j.asked {
		return
	}
	j.asked = false
	row := j.sample
	row.State, row.Stage = state, "decision"
	if err != nil {
		if j.answered {
			row.Stage = "decode"
			row.Result = "ok"
		} else {
			row.Stage = "call"
			if row.Result == "" {
				row.Result = judgeError(err)
			}
		}
	} else if evidenceRejected {
		row.Stage = "evidence"
	}
	if row.Result == "" {
		row.Result = "ok"
	}
	j.component.writeJudge(row)
}

func (j *Judgment) Done(err error, ownerAction, unsure bool) {
	state := "judged"
	if (err != nil && !ownerAction) || unsure {
		state = "unjudged"
	}
	j.Finish(err, state, false)
}

// Only a saved turn can be the final automatic unjudged result. Stale,
// interrupted or uncommitted passes are discarded by the caller's defer.
func MarkJudgeSaved(ctx context.Context) {
	if j := judgment(ctx); j != nil && j.sample.Operation == "done_auto" {
		j.saved = true
	}
}

// CloseAuto runs after the ledger lock is released.
func (j *Judgment) CloseAuto(err error, ownerAction, unsure bool) {
	if j.saved {
		j.Done(err, ownerAction, unsure)
	} else {
		j.Finish(err, "discarded", false)
	}
}

type outcomeStore interface {
	AddJudgeOutcome(context.Context, time.Time, db.JudgeSample) error
}

func (s *Component) writeJudge(sample db.JudgeSample) {
	st, ok := s.host.Store().(outcomeStore)
	if !ok {
		return
	}
	at := time.Now()
	s.host.StartEventWrite(func() {
		ctx, cancel := context.WithTimeout(s.host.RunCtx(), db.BackgroundWriteTimeout)
		defer cancel()
		if st.AddJudgeOutcome(ctx, at, sample) != nil {
			s.host.Logf("inbox judge: could not count outcome")
		}
	})
}

func judgeError(err error) string {
	status := ai.HTTPStatus(err)
	var quota *ModelQuotaError
	var rate *modelRateLimitError
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &quota):
		return "quota"
	case errors.As(err, &rate):
		return "rate_limit"
	case errors.Is(err, ai.ErrRefused):
		return "refused"
	case ai.IsNotConfigured(err):
		return "unconfigured"
	case ai.IsModelUnavailable(err):
		return "unavailable"
	case ai.IsContextTooLong(err):
		return "context_limit"
	case status == 429 || status == 529:
		return "rate_limit"
	case status >= 500 && status < 600:
		return "http_5xx"
	case status >= 400 && status < 500:
		return "http_4xx"
	case ai.IsPaused(err):
		return "paused"
	}
	// Older nodes return the CLI subtype as the entire model.run reason.
	for e := err; e != nil; e = errors.Unwrap(e) {
		msg := e.Error()
		switch {
		case msg == "model.run: error_max_turns" || msg == "error_max_turns":
			return "error_max_turns"
		case msg == "model.run: empty answer":
			return "empty"
		case strings.HasPrefix(msg, "model.run: bad answer:"):
			return "response_decode"
		case strings.HasPrefix(msg, "ai: HTTP 429:"):
			return "rate_limit"
		case strings.HasPrefix(msg, "ai: HTTP 4"):
			return "http_4xx"
		case strings.HasPrefix(msg, "ai: HTTP 5"):
			return "http_5xx"
		}
	}
	return "other"
}

func judgeLatency(d time.Duration) string {
	switch {
	case d < time.Second:
		return "lt_1s"
	case d < 10*time.Second:
		return "lt_10s"
	case d < 30*time.Second:
		return "lt_30s"
	case d < 90*time.Second:
		return "lt_90s"
	default:
		return "ge_90s"
	}
}

type callReport func(ai.Reply, error, bool, db.JudgeSample)

// Observe only the concrete client, below fallback. Each call owns its effort
// callback, including protocol retries which may drop a rejected effort.
func judgeClient(client *ai.Client, operation string, report callReport) *ai.Client {
	return ai.NewDelegate(client.Config(), func(ctx context.Context, r ai.Request) (ai.Reply, error) {
		start := time.Now()
		j := judgment(ctx)
		sample := db.JudgeSample{Operation: operation, Round: "first", Effort: "unknown", Stage: "call", State: "counted"}
		if j != nil {
			sample.Round = j.sample.Round
			// A second outer Chat in JSONRequest means the truncated object is being retried.
			// Fallback targets run before the outer result and do not advance this flag.
			if j.answered {
				prior := j.sample
				prior.Stage, prior.State = "decode", "retrying"
				j.component.writeJudge(prior)
				j.answered = false
				sample.Round = "json_retry"
			}
		}
		previous := r.OnEffort
		r.OnEffort = func(level string) {
			if previous != nil {
				previous(level)
			}
			switch level {
			case "":
				sample.Effort = "default"
			case "none", "off":
				sample.Effort = "off"
			case "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "low_optional":
				sample.Effort = level
			default:
				sample.Effort = "unknown"
			}
		}
		return client.WithCallResult(func(reply ai.Reply, err error, short bool) {
			sample.Latency = judgeLatency(time.Since(start))
			sample.Result = judgeError(err)
			if short && errors.Is(err, context.DeadlineExceeded) {
				sample.Result = "timeout_fallback"
			}
			if j != nil {
				j.sample = sample
			}
			report(reply, err, short, sample)
		}).Chat(ctx, r)
	})
}

func (j *Judgment) Context(ctx context.Context) context.Context {
	return context.WithValue(ctx, judgeKey{}, j)
}
