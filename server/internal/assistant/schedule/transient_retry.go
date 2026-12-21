package schedule

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	// DefaultTransientMaxRetries is the conservative default upper bound on automatic exponential-backoff retries
	// for confirmed-unsent pre-delivery transient upstream 401/429/5xx or network jitter errors.
	DefaultTransientMaxRetries = 3
	// MaxTransientMaxRetries caps configured retry counts to prevent retry storms.
	MaxTransientMaxRetries = 5
	// DefaultTransientDispatchBaseDelay is the first pre-delivery retry delay for confirmed-unsent transient errors.
	DefaultTransientDispatchBaseDelay = 5 * time.Second
	// DefaultTransientDispatchMaxDelay caps pre-delivery exponential backoff so a run settles promptly.
	DefaultTransientDispatchMaxDelay = 60 * time.Second
	// DefaultTransientWatchMaxDelay caps watched-turn exponential backoff (base RunRetryDelay -> 3m, 6m, 12m, cap 15m).
	DefaultTransientWatchMaxDelay = 15 * time.Minute
)

// transientRetryConfig holds the bounded exponential-backoff policy for transient scheduled-task failures.
// Kept unexported to keep package schedule's exported-record baseline unchanged.
type transientRetryConfig struct {
	dispatchMaxRetries int
	watchMaxRetries    int
	dispatchBase       time.Duration
	dispatchMax        time.Duration
	watchBase          time.Duration
	watchMax           time.Duration
}

func defaultTransientRetryConfig() transientRetryConfig {
	return transientRetryConfig{
		dispatchMaxRetries: DefaultTransientMaxRetries,
		watchMaxRetries:    0, // 0 preserves the legacy single RunRetryDelay watch fallback (opt-in via SetTransientRetryPolicy)
		dispatchBase:       DefaultTransientDispatchBaseDelay,
		dispatchMax:        DefaultTransientDispatchMaxDelay,
		watchMax:           DefaultTransientWatchMaxDelay,
	}
}

func (p transientRetryConfig) canRetryDispatch(legacyFinalRetry bool, attempt int) bool {
	return !legacyFinalRetry && p.dispatchMaxRetries > 0 && attempt >= 0 && attempt < p.dispatchMaxRetries
}

func (p transientRetryConfig) canRetryWatch(legacyFinalRetry bool, attempt int) bool {
	return !legacyFinalRetry && p.watchMaxRetries > 0 && attempt >= 0 && attempt < p.watchMaxRetries
}

func (p transientRetryConfig) dispatchDelay(retryNumber int, errText string, now time.Time, int64n func(int64) int64) time.Duration {
	return transientBackoffDelayWithHint(p.dispatchBase, p.dispatchMax, retryNumber, transcript.ProviderRetryAfter(errText, now), true, int64n)
}

func (p transientRetryConfig) watchDelay(retryNumber int, fallbackBase time.Duration, errText string, now time.Time, int64n func(int64) int64) time.Duration {
	base := cmp.Or(p.watchBase, fallbackBase, RunRetryDelay)
	maxD := max(cmp.Or(p.watchMax, DefaultTransientWatchMaxDelay), base)
	return transientBackoffDelayWithHint(base, maxD, retryNumber, transcript.ProviderRetryAfter(errText, now), true, int64n)
}

// SetTransientRetryPolicy configures bounded exponential-backoff retry parameters for this scheduler component.
// dispatchMaxRetries and watchMaxRetries are clamped to [0, MaxTransientMaxRetries]. Setting dispatchMaxRetries to 0
// disables pre-delivery transient retries and transient-401 fallback rescue; watchMaxRetries defaults to 0 (preserving
// the legacy single fixed-delay watch fallback) and when > 0 enables quiet multi-attempt exponential backoff on
// watched turns. Non-positive durations keep the conservative built-in defaults (watchBase <= 0 defers to RunRetry /
// RunRetryDelay).
func (c *Component) SetTransientRetryPolicy(dispatchMaxRetries, watchMaxRetries int, dispatchBase, dispatchMax, watchBase, watchMax time.Duration) {
	cfg := defaultTransientRetryConfig()
	cfg.dispatchMaxRetries = min(max(dispatchMaxRetries, 0), MaxTransientMaxRetries)
	cfg.watchMaxRetries = min(max(watchMaxRetries, 0), MaxTransientMaxRetries)
	if dispatchBase > 0 {
		cfg.dispatchBase = dispatchBase
		if cfg.dispatchMax < cfg.dispatchBase {
			cfg.dispatchMax = cfg.dispatchBase
		}
	}
	if dispatchMax > 0 {
		cfg.dispatchMax = max(dispatchMax, cfg.dispatchBase)
	}
	if watchBase > 0 {
		cfg.watchBase = watchBase
	}
	if watchMax > 0 {
		cfg.watchMax = watchMax
	}
	c.sched.Mu.Lock()
	c.transientRetry = &cfg
	c.sched.Mu.Unlock()
}

func (c *Component) transientRetryPolicy() transientRetryConfig {
	c.sched.Mu.Lock()
	cfg := c.transientRetry
	c.sched.Mu.Unlock()
	if cfg == nil {
		return defaultTransientRetryConfig()
	}
	return *cfg
}

func (c *Component) transientJitterRand() func(int64) int64 {
	c.sched.Mu.Lock()
	fn := c.transientRand
	c.sched.Mu.Unlock()
	if fn != nil {
		return fn
	}
	return rand.Int64N
}

func (c *Component) setTransientRandForTest(fn func(int64) int64) {
	c.sched.Mu.Lock()
	c.transientRand = fn
	c.sched.Mu.Unlock()
}

func (c *Component) watchRetryBase() time.Duration {
	if custom := c.host.RunRetry(); custom > 0 {
		return custom
	}
	return RunRetryDelay
}

func TransientBackoffDelay(base, maxDelay time.Duration, retryNumber int) time.Duration {
	return scheduledrun.TransientBackoffDelay(base, maxDelay, retryNumber)
}

func TransientBackoffDelayWithHint(base, maxDelay time.Duration, retryNumber int, retryAfter time.Duration, jitter bool) time.Duration {
	return scheduledrun.TransientBackoffDelayWithHint(base, maxDelay, retryNumber, retryAfter, jitter, rand.Int64N)
}

func transientBackoffDelayWithHint(base, maxDelay time.Duration, retryNumber int, retryAfter time.Duration, jitter bool, int64n func(int64) int64) time.Duration {
	return scheduledrun.TransientBackoffDelayWithHint(base, maxDelay, retryNumber, retryAfter, jitter, int64n)
}

func transientCancelErr(ctx context.Context, fallback error) error {
	if ctx != nil && ctx.Err() != nil {
		return cmp.Or(context.Cause(ctx), ctx.Err())
	}
	return fallback
}

// Outbound/user-visible tools whose invocation in the failed turn makes automatic replay unsafe.
var transientNotifyingTools = []string{
	"notify_user", "ask_user", "inbox_post", "conversation_send", "a2a_send",
	"mail_send", "imessage_send", "lark_send", "send_message",
}

// ClassifyTransientErrorText classifies an error string into a transient retry class ("401", "429", "5xx", "network")
// or "" when the failure is permanent, client-actionable, or unknown.
func ClassifyTransientErrorText(text string) string {
	return scheduledrun.ClassifyTransientErrorText(text)
}

// permanentPreDeliveryRefusal reports whether a confirmed-unsent pre-delivery failure is one the same request cannot
// get past: the model service refused it as it is (a bare 400 / INVALID_ARGUMENT, a context or token overflow, an
// image it cannot take, an authentication or sign-in refusal, a cancel). A one-off follow-up is then not replayed:
// it would send the unchanged request again and be refused again, which is how a high-context scheduled follow-up
// looped on a bare 400 (#32334).
func permanentPreDeliveryRefusal(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return proto.UnrecoverableTurnErrorCode(text) != "" || assistantwire.InlineMediaBudgetErrorText(text) ||
		assistantwire.ContextTooLongErrorText(text) ||
		assistantwire.ImageLimitErrorText(text) || modelretry.Permanent(text) ||
		scheduledrun.ContainsAnyFold(text, []string{"invalid argument", "invalid_argument", "invalid media", "invalid_media"})
}

// isTransientPreDeliveryError reports whether a confirmed-unsent pre-delivery error should be retried with bounded
// exponential backoff. Offline/missing-device, busy-defer, configuration refusals, cancellations, and bare transport
// sentinels already owned by other paths return false.
func isTransientPreDeliveryError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) ||
		errors.Is(err, apierr.ErrOffline) || errors.Is(err, assistantwire.ErrNoDevice) ||
		nodeOutdated(err) || taskConfigurationRefusal(err) || scheduledrun.IsBusyRefusal(err) {
		return false
	}
	if nodePreparationTimeout(err) {
		// Every kind of dispatch: the node refused before it wrote any input, also when it had started a process for the
		// message and stopped it again. Not after a briefing made its native thread, which a retry would make again.
		return !errors.As(err, new(nativeThreadStartedError))
	}
	if errors.Is(err, rpc.ErrClosed) || errors.Is(err, context.DeadlineExceeded) {
		// Bare closed-peer or context-deadline sentinels keep the existing one-off retry boundary unless the error
		// explicitly reports a transient upstream HTTP 401/429/5xx status.
		cls := ClassifyTransientErrorText(err.Error())
		return cls == "401" || cls == "429" || cls == "5xx"
	}
	return ClassifyTransientErrorText(err.Error()) != ""
}

// nodePreparationTimeout: the node ran out of time preparing the message (a start's profile or launcher checks, or its
// own deadline before the input was written, a process it had started for it stopped again) and said so: a coded
// deadline with delivered:"none" and retryable. No input reached the agent, and a slow login shell on a busy computer is
// over in seconds, so the same request may go again. A bare deadline proves nothing about delivery and is not this.
func nodePreparationTimeout(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != devicewire.CodeDeadline || len(re.Data) == 0 {
		return false
	}
	var data struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.Delivered == "none" && data.Retryable
}

func isPermanentTurnCode(code string) bool {
	switch code {
	case proto.TurnErrorNotLoggedIn,
		proto.TurnErrorModelRoute,
		proto.TurnErrorModelFallbackUnavailable,
		proto.TurnErrorImagesTooLarge,
		proto.TurnErrorMediaBudgetExceeded,
		proto.TurnErrorContextTooLong,
		proto.TurnErrorToolSearchUnsupported:
		return true
	}
	return false
}

// isTransientTurnFailure reports whether a watched scheduled turn failure is eligible for bounded exponential-backoff
// retry. Permanent auth/sign-in/model/content errors, usage limits, stopped/unrecoverable turns, and unknown errors
// return false.
func isTransientTurnFailure(sess proto.Session, sessionCode, textCode, text string) bool {
	switch sess.TurnErrorKind {
	case proto.TurnErrorUnrecoverable, proto.TurnErrorStopped, proto.TurnErrorNoOutput, proto.TurnErrorUsageLimit:
		return false
	}
	code := cmp.Or(sessionCode, textCode)
	if isPermanentTurnCode(code) {
		return false
	}
	if cls := ClassifyTransientErrorText(text); cls != "" {
		if sess.TurnErrorKind == proto.TurnErrorUser {
			// Runtimes commonly tag HTTP 401 under TurnErrorUser; allow transient 401 (already filtered for
			// permanent credential markers above) while rejecting other user-kind errors that happen to quote a 5xx.
			return cls == "401"
		}
		return true
	}
	if sess.TurnErrorKind == proto.TurnErrorUser {
		return false
	}
	switch code {
	case proto.TurnErrorRateLimited, proto.TurnErrorUpstreamUnavailable, proto.TurnErrorCapacityUnavailable:
		return !scheduledrun.HasPermanentTransientMarker(text)
	}
	return false
}

// isNonRetryableTurnFailure identifies definite client/configuration/content/abort failures that must never be
// blindly retried on non-briefing scheduled runs.
func isNonRetryableTurnFailure(sess proto.Session, sessionCode, textCode, text string) bool {
	switch sess.TurnErrorKind {
	case proto.TurnErrorUnrecoverable, proto.TurnErrorStopped, proto.TurnErrorUser:
		return true
	}
	code := cmp.Or(sessionCode, textCode)
	if isPermanentTurnCode(code) || code == proto.TurnErrorAuthFailed {
		return true
	}
	return proto.UnrecoverableTurnErrorCode(text) != "" ||
		assistantwire.InlineMediaBudgetErrorText(text) ||
		assistantwire.ImageLimitErrorText(text) ||
		assistantwire.ContextTooLongErrorText(text) ||
		assistantwire.ToolSearchRefused(text) ||
		scheduledrun.HasPermanentTransientMarker(text)
}

// turnAlreadyNotified reports whether the failed turn already emitted a user notification or performed user-visible
// work before failing, making an automatic replay unsafe for idempotency.
func (c *Component) turnAlreadyNotified(ctx context.Context, machine, sid string, sess proto.Session) bool {
	if sess.TurnErrorAfterWork {
		return true
	}
	if machine == "" || sid == "" {
		return false
	}
	items, ok := c.host.LastTurnItems(ctx, machine, sid)
	if !ok || len(items) == 0 {
		return false
	}
	_, turn := splitLastTurn(items)
	return turnItemsHaveNotification(turn)
}

func turnItemsHaveNotification(turn []proto.Item) bool {
	for _, it := range turn {
		if it.Kind != proto.KindToolUse {
			continue
		}
		name := personaTool(it)
		if name == "" {
			name = strings.ToLower(strings.TrimSpace(it.ToolName))
		}
		if slices.Contains(transientNotifyingTools, name) {
			return true
		}
	}
	return false
}
