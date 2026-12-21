package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// modelUsageDays: Settings › Models shows each purpose's calls of the last 7 UTC days, today's included
// (docs/assistant/model-config.md "Counting").
const modelUsageDays = 7

// modelUsageStore keeps the purposes' model calls added up by day (db.DB); without it they are only logged.
type modelUsageStore interface {
	AddModelCall(ctx context.Context, at time.Time, c db.ModelCall) error
	ModelUsageByPurpose(ctx context.Context, now time.Time, days int) (map[string]db.ModelUsage, error)
}

func (c *Component) ModelUsageStore() modelUsageStore {
	st, _ := c.host.Store().(modelUsageStore)
	return st
}

// CountedClient is c's client, reporting each finished call of purpose on provider: a model_usage log line, and the
// call added to the day's counts. A call that never ran (paused, nothing configured) or was stopped by its caller
// (shutdown, an abandoned request; as kbCountedModel does) is neither.
func (s *Component) CountedClient(purpose, operation, provider string, c ai.Config) *ai.Client {
	return s.countedClientWithHealth(purpose, operation, provider, c,
		PurposeHealthKey{Purpose: purpose, Provider: provider, Model: c.Model}, false, 0, false, false, 0)
}

// countedClientWithHealth is CountedClient on circuit healthKey; shared are circuits the call counts in as well
// (recordShared: Sorting's, for one of its operations), as their probe when it holds it.
func (s *Component) countedClientWithHealth(purpose, operation, provider string, c ai.Config, healthKey PurposeHealthKey, isProbe bool, probeToken uint64, degradedPassthrough bool, terminalProbe bool, terminalToken uint64, shared ...sharedCircuit) *ai.Client {
	route := "api"
	if c.RunLauncher != "" {
		route = "cli"
	} else if c.ViaMachine != "" {
		route = "api_via_node"
	}
	terminalKey := terminalCooldownKey{Provider: healthKey.Provider, Model: healthKey.Model}
	client := s.AiClient(c)
	if purpose != "" {
		client = client.WithSpendSource("purpose:" + purpose)
	}
	if isProbe || terminalProbe || slices.ContainsFunc(shared, func(sh sharedCircuit) bool { return sh.probe }) {
		client = client.WithPanicCleanup(func() {
			if isProbe {
				s.purposeHealth.ReleaseProbe(healthKey, probeToken)
			}
			if terminalProbe {
				s.terminalCooldown.ReleaseProbe(terminalKey, terminalToken)
			}
			s.purposeHealth.releaseShared(shared)
		})
	}
	report := func(reply ai.Reply, err error, shortBudget bool, sample db.JudgeSample) {
		u := reply.Usage
		var cliQuota *ModelQuotaError
		var cliRateLimit *modelRateLimitError
		cliRan := errors.As(err, &cliQuota) || errors.As(err, &cliRateLimit)
		paused, _ := modelPaused(err)
		if u == (ai.Usage{}) && ((paused && !cliRan) || ai.IsNotConfigured(err) || spendcap.IsExceeded(err) || errors.Is(err, context.Canceled)) {
			if isProbe {
				s.purposeHealth.ReleaseProbe(healthKey, probeToken)
			}
			if terminalProbe {
				s.terminalCooldown.ReleaseProbe(terminalKey, terminalToken)
			}
			s.purposeHealth.releaseShared(shared)
			if purpose == judgePurpose {
				sample.State = "excluded"
				s.writeJudge(sample)
			}
			return
		}
		// Best-effort calls with a short timeout budget (< ai.MinNormalTimeoutBudget) have a
		// fallback on deadline expiry: log them distinctly as timeout_fallback without counting
		// toward model_usage.failures or purpose_circuit trips (mirroring ai/limit.go).
		bestEffortTimeout := shortBudget && errors.Is(err, context.DeadlineExceeded)
		if bestEffortTimeout {
			if isProbe {
				s.purposeHealth.ReleaseProbe(healthKey, probeToken)
			}
			if terminalProbe {
				s.terminalCooldown.ReleaseProbe(terminalKey, terminalToken)
			}
			s.purposeHealth.releaseShared(shared)
		} else {
			s.purposeHealth.Record(healthKey, err, isProbe, probeToken, degradedPassthrough, s.host.Logf)
			for _, sh := range shared { // Sorting's window, for one of its operations' calls (triage_circuit.go)
				s.purposeHealth.recordShared(sh, err, s.host.Logf)
			}
			s.recordTerminalOutcome(terminalKey, terminalProbe, terminalToken, err)
		}
		result, level := "ok", "INFO" // the line states its level: an error report takes only ERROR (errreport.lineLevel)
		if bestEffortTimeout {
			result, level = "timeout_fallback", "WARN" // the planned give-up above, not a failure
		} else if err != nil {
			result, level = "error", "ERROR"
		}
		model := cmp.Or(reply.Model, c.Model)
		s.host.Logf("%s model_usage purpose=%s operation=%s route=%s provider=%s model=%s result=%s usage_reported=%t input_tokens=%d output_tokens=%d cache_read_input_tokens=%d cache_creation_input_tokens=%d%s",
			level, textfmt.LogIdent(purpose), textfmt.LogIdent(operation), route, textfmt.LogIdent(provider), textfmt.LogIdent(model), result, u != (ai.Usage{}),
			u.InputTokens, u.OutputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens, modelUsageError(err))
		if bestEffortTimeout && u == (ai.Usage{}) {
			if purpose == judgePurpose {
				sample.State = "excluded"
				s.writeJudge(sample)
			}
			return
		}
		st := s.ModelUsageStore()
		if st == nil {
			return
		}
		at := time.Now()
		call := db.ModelCall{Judge: sample, Purpose: purpose, Route: route, Provider: provider, Model: model,
			Failed: err != nil && !bestEffortTimeout, InputTokens: int64(u.InputTokens), OutputTokens: int64(u.OutputTokens),
			CacheReadInputTokens: int64(u.CacheReadInputTokens), CacheCreationInputTokens: int64(u.CacheCreationInputTokens)}
		s.host.StartEventWrite(func() {
			ctx, cancel := context.WithTimeout(s.host.RunCtx(), db.BackgroundWriteTimeout)
			defer cancel()
			if err := db.AddModelCallBatched(ctx, st, at, call); err != nil {
				s.host.Logf("model_usage: count: %v", err)
			}
		})
	}
	if purpose == judgePurpose {
		return judgeClient(client, operation, report)
	}
	return client.WithCallResult(func(reply ai.Reply, err error, short bool) { report(reply, err, short, db.JudgeSample{}) })
}

// recordTerminalOutcome feeds a finished call into the cross-purpose (provider, model) terminal cooldown. A
// deterministic model-unavailable answer opens the cooldown immediately; the single half-open probe closes it on
// success or re-opens it on failure. Caller cancellations and expected request outcomes never touch the book.
func (s *Component) recordTerminalOutcome(key terminalCooldownKey, isProbe bool, token uint64, err error) {
	if key.Provider == "" || key.Model == "" {
		return
	}
	if err == nil {
		if isProbe {
			s.terminalCooldown.RecordProbe(key, token, true)
		}
		return
	}
	if errors.Is(err, context.Canceled) || ai.IsNotConfigured(err) || ai.IsImageInputUnsupported(err) {
		if isProbe {
			s.terminalCooldown.ReleaseProbe(key, token)
		}
		return
	}
	if ai.IsModelUnavailable(err) {
		if isProbe {
			s.terminalCooldown.RecordProbe(key, token, false)
			return
		}
		cfg := s.terminalCooldownSnapshot(context.Background())
		if !cfg.Enabled || !terminalCooldownTriggerAllowed(err, cfg.Match) {
			// The switch is off or the wording is below the strict bar: keep the classifier result for every
			// other caller but do not open the model-wide cooldown.
			s.host.Logf("terminal_cooldown skip trigger provider=%q model=%q match=%s enabled=%t reason=%q",
				key.Provider, key.Model, cfg.Match, cfg.Enabled, terminalCooldownReason(err))
			return
		}
		startedPeriod := s.terminalCooldown.Trip(key)
		s.host.Logf("terminal_cooldown trip provider=%q model=%q cooldown=%s match=%s", key.Provider, key.Model, cfg.Duration, cfg.Match)
		if startedPeriod && cfg.Notify {
			// The call-result hook has no request context; notifications are detached best-effort delivery and
			// must not depend on the finished call's lifetime.
			s.notifyTerminalCooldown(context.Background(), key, cfg.Duration, err)
		}
		return
	}
	// A half-open probe that failed for another reason (5xx, transport) cannot stay in flight: mirror the purpose
	// circuit and re-open for another term so callers do not keep landing on a stuck probing state.
	if isProbe {
		s.terminalCooldown.RecordProbe(key, token, false)
	}
}

// modelUsageError is a failed call's reason as the model_usage line ends with it: ` error="…"`, the error's words on
// one line, "" for an answered call. A failed call used to say result=error and nothing else, so a model that declined
// its input read the same as an upstream that was down (#18444). A failed HTTP answer says its status and the
// gateway's error code, never its body (ai.LogReason): the line is shared by every purpose, and a body can echo the
// request, which Agent naming's failure logs promise never to show (#7337, #18514).
func modelUsageError(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf(" error=%q", textfmt.Clip(textfmt.OneLine(ai.LogReason(err)), 300))
}

// addModelUsage gives each listed purpose what its calls of the last modelUsageDays added up to: its own, and those of
// the uses under it that are not listed themselves (Information processing's titles, translation…). A purpose without
// calls gets none.
func (c *Component) addModelUsage(ctx context.Context, purposes []ModelPurpose) {
	st := c.ModelUsageStore()
	if st == nil {
		return
	}
	byPurpose, err := st.ModelUsageByPurpose(ctx, time.Now(), modelUsageDays)
	if err != nil {
		c.host.Logf("model_usage: read: %v", err)
		return
	}
	at := map[string]int{}
	for i, p := range purposes {
		at[p.ID] = i
	}
	for id, u := range byPurpose {
		i, ok := at[id]
		if !ok {
			i, ok = at[ModelCategoryID(id)]
		}
		if !ok || u.Calls == 0 {
			continue
		}
		sum := purposes[i].Usage
		if sum == nil {
			sum = &db.ModelUsage{}
			purposes[i].Usage = sum
		}
		sum.Calls += u.Calls
		sum.Failures += u.Failures
		sum.InputTokens += u.InputTokens
		sum.OutputTokens += u.OutputTokens
		sum.CacheReadInputTokens += u.CacheReadInputTokens
		sum.CacheCreationInputTokens += u.CacheCreationInputTokens
	}
}
