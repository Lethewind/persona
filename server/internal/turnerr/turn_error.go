// Package turnerr classifies a session's turn error: whether it is worth a "Continue", what code names it for a card,
// and whether it is a transient rate limit or a model-service failure. It is stateless and depends only on the
// protocol values and neutral word/classification leaves, so the recording module and the assistant both call it.
//
//persona:layer library
package turnerr

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/safetyrefusal"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
)

// Upstream failure classes surfaced to inbox status and health diagnostics.
const (
	UpstreamNone       = ""
	UpstreamNoAccount  = "no_account"
	UpstreamOverloaded = "overloaded"
	UpstreamRateLimit  = "rate_limit"
)

var upstreamQuotaMarkers = []string{
	"quota_exhausted",
	"insufficient_quota",
	"resource_exhausted",
	"rate_limit_exceeded",
}

func hasUpstreamQuotaMarker(text string) bool {
	low := strings.ToLower(text)
	for _, m := range upstreamQuotaMarkers {
		if strings.Contains(low, m) {
			return true
		}
	}
	return false
}

// ClassifyUpstreamError classifies a model turn or start failure into a specific
// upstream root-cause class ("no_account", "overloaded", or "rate_limit"), or ""
// when the failure is not one of those upstream classes.
//
// Precedence: no_account > overloaded > rate_limit, so responses wrapped with 429
// (such as "Request rejected (429): no eligible upstream account") classify as
// no_account rather than generic rate-limit throttling. Subscription usage-limit
// turns without explicit 429 / rate-limit evidence stay excluded.
func ClassifyUpstreamError(code, kind, text string) string {
	code = strings.TrimSpace(code)
	kind = strings.TrimSpace(kind)
	text = strings.TrimSpace(text)
	if proto.SilentTurnKind(kind) || kind == proto.TurnErrorUser || kind == proto.TurnErrorUnrecoverable {
		return UpstreamNone
	}
	if modelretry.AccountExhausted(text) {
		return UpstreamNoAccount
	}
	if kind == proto.TurnErrorUsageLimit || assistantwire.UsageLimitText(text) {
		return UpstreamNone
	}
	if modelretry.Overloaded(text) {
		return UpstreamOverloaded
	}
	if modelretry.PermanentClientError(text) {
		return UpstreamNone
	}
	if code == proto.TurnErrorRateLimited || modelretry.RateLimited(text) || hasUpstreamQuotaMarker(text) {
		return UpstreamRateLimit
	}
	return UpstreamNone
}

// ClassifySessionUpstreamError classifies sess's latest turn error into an upstream
// root-cause class ("no_account", "overloaded", "rate_limit"), or "".
func ClassifySessionUpstreamError(sess proto.Session) string {
	text, kind := LatestTurnError(sess)
	return ClassifyUpstreamError(sess.TurnErrorCode, kind, text)
}

// GatewayOrUpstreamTurnFailure returns the turn's gateway or upstream error, including an exhausted account pool.
func GatewayOrUpstreamTurnFailure(c proto.Session) (string, bool) {
	if proto.SilentTurnKind(c.TurnErrorKind) || c.TurnErrorKind == proto.TurnErrorUsageLimit ||
		c.TurnErrorKind == proto.TurnErrorUnrecoverable {
		return "", false
	}
	text, _ := LatestTurnError(c)
	if text == "" || proto.UnrecoverableTurnErrorCode(text) != "" {
		return "", false
	}
	switch TurnErrorCode(text) {
	case proto.TurnErrorNotLoggedIn, proto.TurnErrorAuthFailed, proto.TurnErrorRateLimited,
		proto.TurnErrorToolSearchUnsupported, proto.TurnErrorModelFallbackUnavailable, proto.TurnErrorImagesTooLarge,
		proto.TurnErrorMediaBudgetExceeded, proto.TurnErrorContextTooLong:
		return "", false
	}
	if !modelretry.GatewayOrUpstreamFailure(text) {
		return "", false
	}
	return text, true
}

// LauncherTurnFailed identifies a stopped worker whose model request failed.
// Explicit pending interactions still take precedence over an error from the turn.
func LauncherTurnFailed(sess proto.Session) bool {
	if sess.Assistant || sess.PendingInteractions > 0 || sess.Status == proto.StatusWorking || sess.Starting {
		return false
	}
	text, kind := LatestTurnError(sess)
	if proto.SilentTurnKind(kind) {
		return false
	}
	sess.TurnError = text
	switch SessionTurnErrorCode(sess) {
	case proto.TurnErrorNotLoggedIn, proto.TurnErrorAuthFailed, proto.TurnErrorModelRoute,
		proto.TurnErrorModelFallbackUnavailable, proto.TurnErrorUpstreamUnavailable, proto.TurnErrorCapacityUnavailable:
		return true
	case "":
		return text != "" && modelretry.UpstreamServerError(text)
	default:
		return false
	}
}

// LatestTurnError is turnError whatever sess's state now: the node's word (including a structured kind even without
// error prose), else its last words when they are the error.
func LatestTurnError(sess proto.Session) (text, kind string) {
	kind = strings.TrimSpace(sess.TurnErrorKind)
	if text := strings.TrimSpace(sess.TurnError); text != "" {
		return text, kind
	}
	if text := strings.TrimSpace(sess.LastText); assistantwire.CutOff(text) {
		return text, kind
	}
	if kind != "" {
		return "", kind
	}
	return "", ""
}

// TurnErrorCode is what a turn's model API error says is wrong, for a card that says what to fix (Session.TurnErrorCode,
// docs/assistant/onboarding.md 5.2); "" when it does not say.
func TurnErrorCode(text string) string {
	if text == "" {
		return ""
	}
	return turnErrorCodes.of(text, turnErrorCode)
}

func turnErrorCode(text string) string {
	if code := proto.UnrecoverableTurnErrorCode(text); code != "" {
		return code
	}
	t := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(strings.ToLower(t), "not logged in"):
		return proto.TurnErrorNotLoggedIn
	case strings.Contains(t, "There's an issue with the selected model"):
		return proto.TurnErrorModelRoute
	case assistantwire.ToolSearchRefused(t):
		// Before the classes below: a gateway's words for it may say "not supported" next to "model". The node resent
		// the turn once with every tool loaded and starts the conversation that way from now on (#10365).
		return proto.TurnErrorToolSearchUnsupported
	case assistantwire.InlineMediaBudgetErrorText(t):
		// Accumulated mixed media (video/image/audio/PDF) exceeded Antigravity's inline media budget (#32515).
		return proto.TurnErrorMediaBudgetExceeded
	case assistantwire.ImageLimitErrorText(t):
		// Accumulated pictures pushed the request past the model API's size or multi-image limit (#13045).
		return proto.TurnErrorImagesTooLarge
	case assistantwire.ContextTooLongErrorText(t):
		// The conversation's input exceeded the context/gateway length ceiling, including the numeric
		// "prompt length <N> exceeds max length <M>" forms (#24951). After the image class (an image overflow can
		// also phrase a size limit) and before account-exhausted/launcher classes, preserving the shared chain's
		// precedence ToolSearchRefused -> Image -> ContextTooLong -> AccountExhausted -> ClassifyLauncherError.
		return proto.TurnErrorContextTooLong
	case modelretry.AccountExhausted(t):
		// Explicit upstream account-pool exhaustion (#13372): ahead of model_route in case the message also names the model.
		return proto.TurnErrorUpstreamUnavailable
	case modelretry.CapacityUnavailable(t):
		// Transient upstream model-capacity shortage (#26409): ahead of model_route in case the message also names the model.
		return proto.TurnErrorCapacityUnavailable
	}
	switch classifyLauncherError(t) { // the launcher health checks' classes (launcher_health.go)
	case string(assistantwire.LauncherErrorUsageLimit):
		return proto.TurnErrorRateLimited
	case string(assistantwire.LauncherErrorUpstream):
		return proto.TurnErrorUpstreamUnavailable
	case string(assistantwire.LauncherErrorAuth):
		return proto.TurnErrorAuthFailed
	case string(assistantwire.LauncherErrorModelRoute):
		return proto.TurnErrorModelRoute
	}
	if rateLimited.MatchString(t) {
		return proto.TurnErrorRateLimited
	}
	return ""
}

// classifyLauncherError retains the launcher-only vocabulary for checks, turns and existing retry callers. Start
// reports carry richer evidence.
func classifyLauncherError(text string) string {
	return startfailure.KindString(startfailure.Classify(startfailure.ObserveLauncher(text)))
}

var fallbackModelMissing = lazyre.New(`(?i)\b404\b|\bmodel_not_found\b`)

// AccountPoolRetryAllowed applies the opt-in account-pool retry budget across all conversations.
func AccountPoolRetryAllowed(c proto.Session, retries, limit int) bool {
	return !modelretry.AccountExhausted(c.TurnError) || retries < max(limit, 0)
}

// SessionTurnErrorCode uses the active refusal fallback only for a model-route failure. A notice in another
// session, or a fallback the runtime has since cleared, cannot change the meaning of an ordinary model error.
func SessionTurnErrorCode(c proto.Session) string {
	if c.TurnError == "" && c.TurnErrorCode != proto.TurnErrorRateLimited {
		return ""
	}
	code := TurnErrorCode(c.TurnError)
	if proto.UnrecoverableTurnErrorCode(c.TurnError) != "" {
		return code
	}
	if c.TurnErrorKind == proto.TurnErrorUsageLimit || code == "" && c.TurnErrorCode == proto.TurnErrorRateLimited {
		return proto.TurnErrorRateLimited
	}
	if f := c.ModelFallback; f != nil && f.Subtype == "model_refusal_fallback" && f.FallbackModel != "" {
		if c.TurnErrorCode == proto.TurnErrorModelFallbackUnavailable ||
			c.TurnErrorKind != proto.TurnErrorTransient && fallbackModelMissing.MatchString(c.TurnError) &&
				(code == proto.TurnErrorModelRoute || strings.Contains(strings.ToLower(c.TurnError), "model_not_found")) {
			return proto.TurnErrorModelFallbackUnavailable
		}
	}
	// Only the runtime can distinguish repeated timeouts from a single slow request.
	if c.TurnErrorCode == proto.TurnErrorContextStalled && c.TurnErrorKind == proto.TurnErrorUser {
		return c.TurnErrorCode
	}
	// Preserve the runtime's own foreground_unconfirmed (#39600): an unknown outcome is not a model failure.
	if c.TurnErrorCode == proto.TurnErrorForegroundUnconfirmed && c.TurnErrorKind == proto.TurnErrorUser {
		return c.TurnErrorCode
	}
	// Preserve the runtime's own runtime_step_desync (#18239): its words match no other code.
	if code == "" && RuntimeStepDesync(c) {
		return proto.TurnErrorRuntimeStepDesync
	}
	// Preserve the runtime's own upstream_invalid_argument over whatever the words of a 400 suggest: the runtime saw
	// no cause in the service's answer (turn_error_desync.go).
	if UpstreamInvalidArgument(c) {
		return proto.TurnErrorUpstreamInvalidArgument
	}
	// Preserve structured capacity_unavailable (#26409), including on a 503 whose words also
	// matched model_route, while keeping auth, sign-in, 429 and tool-search codes ahead of it.
	if c.TurnErrorCode == proto.TurnErrorCapacityUnavailable &&
		(code == "" || code == proto.TurnErrorCapacityUnavailable ||
			(code == proto.TurnErrorModelRoute && modelretry.UpstreamServerError(c.TurnError))) {
		return proto.TurnErrorCapacityUnavailable
	}
	// Preserve a node's transcript-streak upstream_unavailable code (#13372), including on a 503 whose words also
	// matched model_route, while keeping auth, sign-in, 429 and tool-search codes ahead of it.
	if c.TurnErrorCode == proto.TurnErrorUpstreamUnavailable &&
		(code == "" || code == proto.TurnErrorUpstreamUnavailable ||
			(code == proto.TurnErrorModelRoute && modelretry.UpstreamServerError(c.TurnError))) {
		return proto.TurnErrorUpstreamUnavailable
	}
	return code
}

// SignedOut: conversation c's last turn ended "Not logged in". The node says so only in the turn's words: TurnError while
// the conversation's process runs, and only its last words (LastText, Claude Code's own reply) once it is listed from
// its transcript with no process, as a task's conversation between runs is (scanOffline). The lists work the error and
// its code out of those (LatestTurnError, SessionTurnErrorCode); session.get answers the node's session as it is.
func SignedOut(c proto.Session) bool {
	text, _ := LatestTurnError(c)
	return c.TurnErrorCode == proto.TurnErrorNotLoggedIn || TurnErrorCode(text) == proto.TurnErrorNotLoggedIn
}

// UserTurnError: a turn error with code is the user's to fix; a rate limit passes (or is the user's when the
// agent's record says so).
func UserTurnError(code string) bool {
	switch code {
	case proto.TurnErrorNotLoggedIn, proto.TurnErrorAuthFailed, proto.TurnErrorModelRoute, proto.TurnErrorModelFallbackUnavailable, proto.TurnErrorImagesTooLarge, proto.TurnErrorMediaBudgetExceeded, proto.TurnErrorContextStalled, proto.TurnErrorContextTooLong:
		return true
	}
	return false
}

// A runtime step desync (proto.TurnErrorRuntimeStepDesync, #18239): the agent runtime cancelled the turn's own queued
// tool steps and then failed on them (agy 1.5.19 when another agy process revives the running conversation). The
// runtime sets the code only when it did not cancel the turn itself and the error follows the turn's last input, so
// the word CANCELED in the text is not a cancel by anyone: the structured code goes ahead of modelretry.Permanent.
// The manager continues it once per input (docs/assistant/agent-work.md "Runtime step desync"). turnrecovery reads
// the words, as it does those of the service's bare 400 (UpstreamInvalidArgument).

// RuntimeStepDesync: c's turn ended in a runtime step desync its runtime vouches for.
func RuntimeStepDesync(c proto.Session) bool {
	return c.TurnErrorCode == proto.TurnErrorRuntimeStepDesync && c.TurnErrorKind == proto.TurnErrorTransient &&
		turnrecovery.DesyncWords(c.TurnError)
}

// UpstreamInvalidArgument: c's turn ended on the model service's bare generic 400 its runtime vouches for (the code,
// kind transient, words that name no cause). Ahead of modelretry.Permanent, as a desync is, but never continued by the
// manager: the turn stops on a card (docs/assistant/agent-work.md "Upstream invalid argument").
func UpstreamInvalidArgument(c proto.Session) bool {
	return c.TurnErrorCode == proto.TurnErrorUpstreamInvalidArgument && c.TurnErrorKind == proto.TurnErrorTransient &&
		turnrecovery.InvalidArgumentWords(c.TurnError)
}

// TurnErrorTransient: c's turn error is worth a "Continue". The agent's record says so when it gives a kind (Codex's error
// kinds, #2185); otherwise the text does. A usage limit never is: a "Continue" before its reset is refused at once.
func TurnErrorTransient(c proto.Session) bool {
	if proto.UnrecoverableTurnErrorCode(c.TurnError) != "" || c.TurnErrorKind == proto.TurnErrorUnrecoverable {
		return false
	}
	if code := SessionTurnErrorCode(c); safetyrefusal.BlocksAutoRetry(c, code) || code == proto.TurnErrorImagesTooLarge ||
		code == proto.TurnErrorMediaBudgetExceeded || code == proto.TurnErrorContextTooLong ||
		code == proto.TurnErrorModelRoute && !modelretry.GatewayOrUpstreamFailure(c.TurnError) {
		return false
	}
	if RuntimeStepDesync(c) {
		return true // the runtime says it cancelled its own steps: CANCELED in the text is no one's cancel (#18239)
	} else if UpstreamInvalidArgument(c) {
		return false // transient to its runtime; only autonomous recovers it within bounds (turn_error_desync.go)
	}
	switch c.TurnErrorKind {
	case proto.TurnErrorTransient:
		// Structured classification cannot override explicit permanent evidence.
		return !modelretry.Permanent(c.TurnError)
	case proto.TurnErrorUser, proto.TurnErrorUsageLimit, proto.TurnErrorNoOutput, proto.TurnErrorStopped:
		return false
	}
	return TransientRateLimited(c) || TransientError(c.TurnError)
}

// TransientError: a model API error worth a "Continue" (the service failed for a moment), not one the user must fix
// (sign-in, key, the model picked, a request the service refuses as it is, a context too long, an interrupt). What the
// user must fix wins when the text says both.
func TransientError(text string) bool {
	if text == "" { // no error to read: nearly every session of a list round, which asks this of each
		return false
	}
	if proto.UnrecoverableTurnErrorCode(text) != "" {
		return false
	}
	return !PermanentUserError(text) && modelretry.Temporary(text)
}

// TransientRateLimited is a request throttle eligible for backoff, outside the
// subscription reset and account pool recovery policies.
func TransientRateLimited(c proto.Session) bool {
	switch c.TurnErrorKind {
	case proto.TurnErrorUser, proto.TurnErrorUsageLimit, proto.TurnErrorNoOutput, proto.TurnErrorStopped, proto.TurnErrorUnrecoverable:
		return false
	}
	if c.TurnError == "" && c.TurnErrorCode != proto.TurnErrorRateLimited {
		return false // neither the code nor any text says it: the same answer without reading an empty text
	}
	if c.TurnErrorResetsAt != nil || c.TurnErrorResumes || modelretry.AccountExhausted(c.TurnError) ||
		modelretry.Permanent(c.TurnError) || RuntimeStepDesync(c) {
		return false
	}
	return c.TurnErrorCode == proto.TurnErrorRateLimited || modelretry.RateLimited(c.TurnError)
}

var (
	// userErrorStatus: HTTP statuses a "Continue" cannot fix: a bad request (400), sign-in or permission (401, 403),
	// a request too large (413).
	userErrorStatus = lazyre.New(`\b(400|401|403|413)\b`)
	// userErrorWords: the auth and image-limit words shared with the node's failed-turn check
	// (assistantwire.AuthErrorWords, #4669; assistantwire.ImageLimitErrorWords, #13045), then a request the service
	// refuses as it is, a context too long, an interrupt.
	userErrorWords = append(append(slices.Clone(assistantwire.AuthErrorWords), assistantwire.ImageLimitErrorWords...),
		"invalid_request_error", "invalid request", "prompt is too long", "context length", "context window", "context_length_exceeded",
		"maximum context", "too many tokens",
		"interrupted by user", "request was aborted", "aborted by user", "user aborted")
	// rateLimited recognizes a runtime's rate-limit error (the models package keeps the same pattern for its other
	// pace checks).
	rateLimited = lazyre.New(`(?i)\b429\b|rate[ _-]?limit|too many requests|usage limit`)
)

// PermanentUserError reports whether retrying the same input cannot fix the error.
func PermanentUserError(text string) bool {
	if assistantwire.InlineMediaBudgetErrorText(text) {
		return true
	}
	text = strings.ToLower(text)
	return userErrorStatus.MatchString(text) || slices.ContainsFunc(userErrorWords, func(word string) bool {
		return strings.Contains(text, word)
	})
}

// RateLimitTurnText recognizes a runtime's rate-limit error.
func RateLimitTurnText(text string) bool { return rateLimited.MatchString(text) }
