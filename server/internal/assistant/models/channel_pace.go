package models

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistant/models/pace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type fleetTurnInventoryKey struct{}

// WithFleetTurnInventory allows a list's turn observations to reuse recent device inventory, even when the
// persisted launcher snapshot has yet to be loaded. The caller supplies a memo scoped to the session list.
func WithFleetTurnInventory(ctx context.Context) context.Context {
	return context.WithValue(devicelist.WithCachedDevices(ctx), fleetTurnInventoryKey{}, true)
}

// SessionTurnOutcome is the part of a fleet row used for capacity cooldowns, shared channel pacing and the
// transition from a working turn to its stopped result. It retains working rows so that a reply which starts
// and finishes during a review block still has a previous observation to compare with.
// The zero value means the row has no turn state to observe.
type SessionTurnOutcome struct {
	status, launcher, model, scope            string
	lastText, errorText, errorKind, errorCode string
	startedAt                                 time.Time
	updatedAt                                 time.Time
	resumes, hasReset                         bool
	reviewClean                               bool
}

// SessionTurnOutcomeOf keeps the raw turn status before fleet bookkeeping can mark a reconnecting row unknown.
func SessionTurnOutcomeOf(sess *proto.Session) SessionTurnOutcome {
	if sess == nil || sess.Launcher == "" ||
		(sess.Status != proto.StatusWorking && sess.Status != proto.StatusDone && sess.Status != proto.StatusIdle) {
		return SessionTurnOutcome{}
	}
	return SessionTurnOutcome{
		status: sess.Status, launcher: sess.Launcher, model: sessionObservedModel(sess), scope: sess.QuotaScope(),
		lastText: sess.LastText, errorText: sess.TurnError, errorKind: sess.TurnErrorKind, errorCode: sess.TurnErrorCode,
		startedAt: sess.StartedAt().UTC(), updatedAt: sess.UpdatedAt.UTC(), resumes: sess.TurnErrorResumes,
		hasReset: sess.TurnErrorResetsAt != nil, reviewClean: reviewSessionStateClean(sess),
	}
}

// ObserveFleetSessionTurn records new outcomes. Replayed polls must not count as separate recovery successes.
func (c *Component) ObserveFleetSessionTurn(ctx context.Context, machine string, sess proto.Session, previous SessionTurnOutcome, cfg assistantwire.TriageConfig, now time.Time) {
	outcome := SessionTurnOutcomeOf(&sess)
	if outcome == (SessionTurnOutcome{}) || sameTurnOutcome(outcome, previous) {
		return
	}
	if outcome.status == proto.StatusWorking {
		if previous.status == proto.StatusDone || previous.status == proto.StatusIdle {
			c.recoverTerminalReviews(ctx, machine, []proto.Session{sess}, map[string]SessionTurnOutcome{sess.SessionID: previous}, false)
		}
		return
	}
	// A newly reported start can reset the review baseline even when the stopped reply is unchanged.
	discoveredStart := previous.startedAt.IsZero() && !outcome.startedAt.IsZero()
	if previous.launcher == sess.Launcher && !previous.updatedAt.IsZero() && sess.UpdatedAt.After(previous.updatedAt) &&
		(previous.status == proto.StatusWorking || previous.lastText != sess.LastText || discoveredStart) {
		c.recoverTerminalReviews(ctx, machine, []proto.Session{sess}, map[string]SessionTurnOutcome{sess.SessionID: previous}, false)
	}
	errText, _ := LatestTurnError(sess)
	c.ObserveSessionTurn(ctx, machine, sess, errText, cfg, now)
}

// sameTurnOutcome ignores evidence used only for terminal-review baselines; it preserves the original
// capacity/pacing rule for whether a turn outcome changed.
func sameTurnOutcome(a, b SessionTurnOutcome) bool {
	a.startedAt, b.startedAt = time.Time{}, time.Time{}
	a.reviewClean, b.reviewClean = false, false
	return a == b
}

// ChannelPaceKey resolves the shared upstream channel/pool key for a worker session or launch target.
//
// Broadest shared upstream identity wins so concurrent workers across machines or launcher aliases
// share 429 backpressure:
//  1. Gateway quota pool (pool:<source>:<provider>)
//  2. Managed execution channel (channel:<name>)
//  3. Normalized custom gateway endpoint URL (endpoint:<url>)
//  4. Explicit account scope (scope:<scope>)
//  5. Fallback machine/launcher tuple (launcher:<machine>/<launcher>)
func (c *Component) ChannelPaceKey(ctx context.Context, machine, launcher, scope, model string) assistantwire.ChannelPaceKey {
	machine = strings.TrimSpace(machine)
	launcher = strings.TrimSpace(launcher)
	scope = proto.AgyAccountScope(launcher, strings.TrimSpace(scope))
	normModel := strings.ToLower(strings.TrimSpace(model))
	if launcher == "" && scope == "" {
		return assistantwire.ChannelPaceKey{}
	}
	if c.host != nil && launcher != "" {
		pool, ok := c.host.GatewayPool(ctx, launcher)
		var (
			view        managedLaunchersView
			haveView    bool
			zshrc       zshrcLookupCache
			baseURL     string
			endpoint    string
			haveBaseURL bool
		)
		loadView := func() managedLaunchersView {
			if !haveView {
				view, _ = c.managedLaunchersView(ctx)
				haveView = true
			}
			return view
		}
		if !ok {
			v := loadView()
			baseURL, endpoint = c.launcherBaseURLWith(ctx, v, &zshrc, machine, launcher)
			if baseURL != "" && !proto.AnthropicAPI(baseURL) && endpoint == "" {
				endpoint = NormalGatewayEndpoint(baseURL)
			}
			haveBaseURL = true
			pool, ok = c.gatewayPoolForBaseURL(ctx, v, &zshrc, machine, baseURL, endpoint)
		}
		if ok && pool.Valid() {
			provider := strings.ToLower(strings.TrimSpace(pool.Provider))
			if provider == "" || provider == "auto" {
				if r, rok := c.LauncherHealth(ctx, machine, launcher); rok && strings.TrimSpace(r.Agent) != "" {
					provider = strings.ToLower(strings.TrimSpace(r.Agent))
				} else if p := strings.ToLower(strings.TrimSpace(c.launcherProviderWith(ctx, loadView(), &zshrc, machine, launcher))); p != "" {
					provider = p
				} else {
					provider = "auto"
				}
			}
			return assistantwire.ChannelPaceKey{
				Channel: "pool:" + strings.ToLower(strings.TrimSpace(pool.Source)) + ":" + provider,
				Model:   normModel,
			}
		}
		v := loadView()
		if ch := v.findChannel(launcher); ch != "" {
			return assistantwire.ChannelPaceKey{
				Channel: "channel:" + strings.ToLower(ch),
				Model:   normModel,
			}
		}
		if !haveBaseURL {
			baseURL, endpoint = c.launcherBaseURLWith(ctx, v, &zshrc, machine, launcher)
		}
		if baseURL != "" && !proto.AnthropicAPI(baseURL) {
			if endpoint == "" {
				endpoint = NormalGatewayEndpoint(baseURL)
			}
			if endpoint != "" {
				return assistantwire.ChannelPaceKey{
					Channel: "endpoint:" + endpoint,
					Model:   normModel,
				}
			}
		}
	}
	if scope != "" {
		return assistantwire.ChannelPaceKey{
			Channel: "scope:" + strings.ToLower(scope),
			Model:   normModel,
		}
	}
	return assistantwire.ChannelPaceKey{
		Channel: "launcher:" + strings.ToLower(machine) + "/" + strings.ToLower(launcher),
		Model:   normModel,
	}
}

// ObserveSessionTurn updates short-lived per-model capacity/upstream cooldowns and shared
// channel HTTP 429 pacing/cooldown state from stopped session rows, and advances recovery
// after clean completed replies without mutating hard launcher health.
func (c *Component) ObserveSessionTurn(ctx context.Context, machine string, sess proto.Session, errText string, cfg assistantwire.TriageConfig, now time.Time) {
	if sess.Launcher == "" {
		return
	}
	if sess.Status != proto.StatusDone && sess.Status != proto.StatusIdle {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	observedModel := sessionObservedModel(&sess)
	if errText == "" && sess.LastText != "" {
		successAt := sess.UpdatedAt
		if successAt.IsZero() {
			successAt = now
		}
		if observedModel != "" {
			c.ClearModelCapacityCooldown(ctx, machine, sess.Launcher, sess.QuotaScope(), observedModel, successAt)
		}
		if sess.RequestedModel != nil {
			if reqModel := cleanObservedModel(*sess.RequestedModel); reqModel != "" && reqModel != observedModel {
				c.ClearModelCapacityCooldown(ctx, machine, sess.Launcher, sess.QuotaScope(), reqModel, successAt)
			}
		}
		paceModel := cmp.Or(observedModel, sess.Model)
		key := c.ChannelPaceKey(ctx, machine, sess.Launcher, sess.QuotaScope(), paceModel)
		c.ratePace.RecordSuccess(key, sess.UpdatedAt, cfg.Channel429, now)
		c.purposeHealth.RecordObservedProviderSuccess(LauncherProvider(sess.Launcher), paceModel, successAt, c.hostLogf())
		if sess.RequestedModel != nil {
			if reqModel := strings.TrimSpace(*sess.RequestedModel); reqModel != "" && !launcherModelMatches(reqModel, paceModel) {
				c.purposeHealth.RecordObservedProviderSuccess(LauncherProvider(sess.Launcher), reqModel, successAt, c.hostLogf())
			}
		}
		return
	}
	if observedModel != "" {
		if kind, detail, ok := shortCooldownSessionFailure(sess, errText); ok {
			c.recordModelCapacityCooldownAtWithKind(ctx, machine, sess.Launcher, sess.QuotaScope(), observedModel, sess.SessionID, kind, detail, sess.UpdatedAt, now)
			return
		}
	}
	if TransientRateLimited(sess) {
		key := c.ChannelPaceKey(ctx, machine, sess.Launcher, sess.QuotaScope(), cmp.Or(observedModel, sess.Model))
		hint := transcript.ProviderRetryAfter(cmp.Or(errText, sess.TurnError), now)
		c.ratePace.RecordRateLimit(key, sess.SessionID, sess.UpdatedAt, hint, cfg.Channel429, now)
	}
}

// TransientWakeDelay computes the bounded jittered auto-continue delay for a transient
// session failure. For transient HTTP 429s it also records the observation in the shared
// channel coordinator and aligns the delay floor past any active shared cooldown.
func (c *Component) TransientWakeDelay(
	ctx context.Context,
	machine string,
	sess proto.Session,
	retries int,
	cfg assistantwire.TriageConfig,
	capacityQueued bool,
	now time.Time,
) time.Duration {
	defaultBase := 15
	if capacityQueued {
		defaultBase = int(AgyCapacityCooldownInitial / time.Second)
	}
	baseSec := cfg.RetryBaseSeconds
	if baseSec <= 0 {
		baseSec = defaultBase
	}
	rateLimited := modelretry.RateLimited(sess.TurnError) || TransientRateLimited(sess)
	retryAfter := transcript.ProviderRetryAfter(sess.TurnError, now)
	ceiling := modelretry.Ceiling(time.Duration(min(baseSec, 1800))*time.Second, retries, rateLimited)
	after := modelretry.DelayWithHint(ceiling, 0, modelretry.MaxDelay, 0, retryAfter, true)
	if !TransientRateLimited(sess) {
		return after
	}
	key := c.ChannelPaceKey(ctx, machine, sess.Launcher, sess.QuotaScope(), cmp.Or(sessionObservedModel(&sess), sess.Model))
	c.ratePace.RecordRateLimit(key, sess.SessionID, sess.UpdatedAt, retryAfter, cfg.Channel429, now)
	if until, cooling := c.ratePace.CooldownUntil(key, cfg.Channel429, now); cooling {
		if wait := until.Sub(now); wait > after {
			return min(wait, modelretry.MaxDelay)
		}
	}
	return after
}

// AcquireWorkerWake consults the shared channel 429 coordinator before delivering a due
// worker wake. Transient 429 continuations always consult it; other wakes consult it only
// when opt-in DispatchPacing is enabled.
func (c *Component) AcquireWorkerWake(
	ctx context.Context,
	machine string,
	sess proto.Session,
	isTransientRateLimit bool,
	cfg assistantwire.TriageConfig,
	now time.Time,
) assistantwire.ChannelPaceDecision {
	if !isTransientRateLimit && !pace.DispatchPacingEnabled(cfg.Channel429) {
		return assistantwire.ChannelPaceDecision{
			Action: assistantwire.ChannelPaceAdmit,
			State:  assistantwire.ChannelPaceNormal,
			Reason: assistantwire.ChannelPaceReasonOK,
		}
	}
	key := c.ChannelPaceKey(ctx, machine, sess.Launcher, sess.QuotaScope(), cmp.Or(sessionObservedModel(&sess), sess.Model))
	return c.ratePace.Acquire(key, cfg.Channel429, now)
}

// ReleaseChannelProbe frees an in-flight half-open probe whose local wake delivery failed
// before reaching the upstream model service.
func (c *Component) ReleaseChannelProbe(ctx context.Context, machine string, sess proto.Session, token uint64) {
	if token == 0 {
		return
	}
	key := c.ChannelPaceKey(ctx, machine, sess.Launcher, sess.QuotaScope(), cmp.Or(sessionObservedModel(&sess), sess.Model))
	c.ratePace.ReleaseProbe(key, token)
}

// StartRetryWait computes the bounded jittered retry wait for a task start failure,
// recording transient HTTP 429 start errors in the shared channel coordinator and honoring
// active shared cooldowns or opt-in dispatch pacing.
func (c *Component) StartRetryWait(
	ctx context.Context,
	machine, launcher, model, todoID, errText string,
	base, maxDelay time.Duration,
	cfg assistantwire.TriageConfig,
	now time.Time,
) time.Duration {
	if now.IsZero() {
		now = time.Now()
	}
	retryAfter := transcript.ProviderRetryAfter(errText, now)
	delay := modelretry.StartRetryDelay(base, maxDelay, retryAfter)
	if launcher == "" {
		return delay
	}
	key := c.ChannelPaceKey(ctx, machine, launcher, "", model)
	if modelretry.RateLimited(errText) && !modelretry.Permanent(errText) {
		c.ratePace.RecordRateLimit(key, "start:"+strings.TrimSpace(todoID), now, retryAfter, cfg.Channel429, now)
		if until, cooling := c.ratePace.CooldownUntil(key, cfg.Channel429, now); cooling {
			if wait := until.Sub(now); wait > delay {
				return min(wait, modelretry.MaxDelay)
			}
		}
		return delay
	}
	if pace.DispatchPacingEnabled(cfg.Channel429) {
		dec := c.ratePace.Acquire(key, cfg.Channel429, now)
		if dec.Action == assistantwire.ChannelPaceDefer && dec.RetryAt.After(now) {
			if wait := dec.RetryAt.Sub(now); wait > delay {
				return min(wait, modelretry.MaxDelay)
			}
		}
	}
	return delay
}

// AllowChannelFailover reports whether Tier 3 candidate failover may engage for the target
// channel/model, preserving the no-premature-failover invariant on isolated transient 429s.
func (c *Component) AllowChannelFailover(
	ctx context.Context,
	machine, launcher, scope, model string,
	workerRetriesExhausted, hardQuotaExhausted bool,
	cfg assistantwire.TriageConfig,
	now time.Time,
) bool {
	key := c.ChannelPaceKey(ctx, machine, launcher, scope, model)
	return c.ratePace.AllowFailover(key, workerRetriesExhausted, hardQuotaExhausted, cfg.Channel429, now)
}

// ChannelPaceSnapshot returns structured status and metrics for all tracked channels.
func (c *Component) ChannelPaceSnapshot(now time.Time) []assistantwire.ChannelPaceStatus {
	return c.ratePace.Snapshot(now)
}
