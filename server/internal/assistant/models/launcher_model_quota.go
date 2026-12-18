package models

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// AGY subscriptions have model-specific tiers. A failure is not evidence that every model is exhausted.
func (r LauncherHealth) AgyQuota() bool {
	return r.Kind == ErrKindUsageLimit && (r.Agent == "agy" || proto.IsAgyAccountLauncher(r.Launcher))
}

func sessionLimitModels(sess proto.Session, text string) []string {
	if (sess.Agent == "agy" || proto.IsAgyAccountLauncher(sess.Launcher)) && sess.Model != "" {
		return []string{"model:" + strings.ToLower(sess.Model)}
	}
	return limitFamilies(text)
}

// AgyModelQuota returns only the exact model's live evidence. Unknown models never exclude the whole launcher.
func (r LauncherHealth) AgyModelQuota(model string) (*time.Time, bool) {
	if !r.AgyQuota() || r.State == HealthOK || model == "" {
		return nil, false
	}
	key := "model:" + strings.ToLower(model)
	for _, name := range r.LimitFamilies() {
		if name != key {
			continue
		}
		if reset, ok := r.limitResets()[name]; ok {
			return &reset, true
		}
		return nil, true
	}
	return nil, false
}

func (c *Component) FallbackRestoreBlocked(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	h, found := c.LauncherHealth(ctx, machine, launcher)
	if model != "" && (h.AgyQuota() || !found || !h.Unusable() || (h.Kind == ErrKindUsageLimit && c.IsMultiModelQuotaLauncher(ctx, machine, launcher, h.Agent))) {
		return c.ModelQuotaUnavailable(ctx, machine, launcher, model)
	}
	return h, found && h.Unusable()
}

func (c *Component) ModelQuotaUnavailable(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	return c.modelQuotaUnavailable(ctx, machine, launcher, model, true)
}

func (c *Component) modelQuotaUnavailable(ctx context.Context, machine, launcher, model string, allowFetch bool) (LauncherHealth, bool) {
	h, _ := c.LauncherHealth(ctx, machine, launcher)
	if h.AgyQuota() {
		return c.agyModelQuotaUnavailableWithFetch(ctx, machine, launcher, model, h, allowFetch)
	}
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return h, false
	}
	// Explicit starts have no candidate inventory. Resolve the current account
	// only when a live limit could apply to the requested model.
	multiModel := c.IsMultiModelQuotaLauncher(ctx, machine, launcher, h.Agent)
	aliases := c.LauncherModelAliases(ctx, machine, launcher, model)
	hOpt := c.recoveryOptForHealth(ctx, h, launcher, model)
	now := time.Now()
	if h.Kind == ErrKindUsageLimit && h.QuotaScope == "" && h.Unusable() &&
		!multiModelUsageIgnored(multiModel, h, model, aliases) {
		return h, true
	}
	book := &c.health
	book.Mu.Lock()
	c.HealthLoadLocked(ctx)
	var limitRows []AccountQuotaLimit
	for key, limit := range book.QuotaLimits {
		if key.Machine == machine && limit.Reset.After(now) {
			limitRows = append(limitRows, limit)
		}
	}
	book.Mu.Unlock()
	possible := false
	for _, limit := range limitRows {
		key := limit.AccountQuotaKey
		limLauncher := limit.Launcher
		if limLauncher == "" {
			limLauncher = key.FallbackLauncher
		}
		if key.Scope == "" && key.FallbackLauncher != "" && key.FallbackLauncher != launcher {
			continue
		}
		limMulti := c.IsMultiModelQuotaLauncher(ctx, machine, limLauncher, "")
		if key.Scope != "" && !c.launchersShareScope(ctx, machine, limLauncher, limMulti, launcher, multiModel) {
			continue
		}
		if quotaRecoveredWith(h, key, limLauncher, limit.At, hOpt) {
			continue
		}
		if key.Model == "" {
			if (limMulti || multiModel) && !assistantwire.NativeAccountUsageLimitText(limit.Error) {
				continue
			}
			possible = true
			break
		}
		if matchesModelAliases(key.Model, model, aliases) {
			possible = true
			break
		}
	}
	if !possible {
		sessions, _ := c.host.NodeSessionsWhere(machine, func(sess *proto.Session) bool {
			if sess.Archived || sess.IsDeleted() || sess.Agent == "agy" || proto.IsAgyAccountLauncher(sess.Launcher) {
				return false
			}
			if sess.TurnErrorKind != proto.TurnErrorUsageLimit || sess.TurnErrorResetsAt == nil || !sess.TurnErrorResetsAt.After(now) {
				return false
			}
			return sess.QuotaScope() != "" || sess.Launcher == launcher
		})
		for _, sess := range sessions {
			sm := c.IsMultiModelQuotaLauncher(ctx, machine, sess.Launcher, sess.Agent)
			if sess.QuotaScope() != "" && !c.launchersShareScope(ctx, machine, sess.Launcher, sm, launcher, multiModel) {
				continue
			}
			m := sessionQuotaModel(&sess, sm)
			if m == "" {
				if !sm || assistantwire.NativeAccountUsageLimitText(sess.TurnError) {
					possible = true
					break
				}
				continue
			}
			if matchesModelAliases(m, model, aliases) {
				possible = true
				break
			}
		}
		if !possible {
			return h, false
		}
	}
	list, _ := c.LaunchersHere(ctx, machine)
	var scope string
	for _, l := range list {
		if l.Name == launcher {
			scope = l.QuotaScope
			break
		}
	}
	health, blocked := c.candidateHealth(ctx, machine, launcher, scope, model)
	return health, blocked && health.Kind == ErrKindUsageLimit
}

func (c *Component) agyModelQuotaUnavailable(ctx context.Context, machine, launcher, model string, h LauncherHealth) (LauncherHealth, bool) {
	return c.agyModelQuotaUnavailableWithFetch(ctx, machine, launcher, model, h, true)
}

func (c *Component) agyModelQuotaUnavailableWithFetch(ctx context.Context, machine, launcher, model string, h LauncherHealth, allowFetch bool) (LauncherHealth, bool) {
	if _, blocked := h.AgyModelQuota(model); blocked {
		return h, true
	}
	if !h.AgyQuota() || h.State == HealthOK || model == "" || len(h.LimitFamilies()) == 0 {
		return h, false
	}
	rows := c.cachedLauncherModelRows(ctx, machine, launcher)
	if allowFetch && len(rows) == 0 {
		if res, err := c.AskLauncherModels(ctx, machine, launcher, false); err == nil {
			rows = res.Models
		}
	}
	for _, m := range rows {
		ids := append([]string{m.ID, m.Resolved}, m.Aliases...)
		if !slices.ContainsFunc(ids, func(id string) bool { return id != "" && strings.EqualFold(id, model) }) {
			continue
		}
		for _, id := range ids {
			if _, blocked := h.AgyModelQuota(id); blocked {
				return h, true
			}
		}
	}
	return h, false
}

// AgyDefaultModelExhausted: launcher, an Antigravity launcher on machine, has a live quota record naming the model it
// runs when no model is given, so a start with no model (a retry's launcher-only alternative) would hit that limit
// again. AGY quota is per model and keeps the launcher selectable (#19402); an automatic retry still falls back from an
// exhausted agy to Claude (#18963). The default comes from the cached model list, else the node's when there is such a
// record; an unknown default, or a record naming no model, keeps the launcher.
func (c *Component) AgyDefaultModelExhausted(ctx context.Context, machine, launcher, agent string) bool {
	if !proto.IsAgyAccountLauncher(launcher) && agent != "agy" {
		return false
	}
	h, ok := c.LauncherHealth(ctx, machine, launcher)
	if !ok || !h.AgyQuota() || h.State == HealthOK || len(h.LimitFamilies()) == 0 {
		return false
	}
	rows := c.cachedLauncherModelRows(ctx, machine, launcher)
	if len(rows) == 0 {
		if res, err := c.AskLauncherModels(ctx, machine, launcher, false); err == nil {
			rows = res.Models
		}
	}
	for _, m := range rows {
		if !m.Default {
			continue
		}
		for _, id := range append([]string{m.ID, m.Resolved}, m.Aliases...) {
			if _, blocked := h.AgyModelQuota(id); blocked {
				return true
			}
		}
	}
	return false
}

func (c *Component) LauncherModelQuotaView(ctx context.Context, machine, launcher string, models proto.LauncherModels) (map[string]*time.Time, []string) {
	var h LauncherHealth
	if models.Agent == "agy" || proto.IsAgyAccountLauncher(launcher) {
		h, _ = c.launcherHealthWithSessionLimits(ctx, machine, launcher)
	} else {
		h, _ = c.LauncherHealth(ctx, machine, launcher)
	}
	var limits map[string]*time.Time
	var pending []string
	now := time.Now()
	for _, model := range models.Models {
		ids := append([]string{model.ID, model.Resolved}, model.Aliases...)
		for _, id := range ids {
			if reset, blocked := h.AgyModelQuota(id); blocked {
				if limits == nil {
					limits = map[string]*time.Time{}
				}
				limits[model.ID] = reset
				// Keep admission blocked until a successful call, including on older clients.
				if (reset == nil || !reset.After(now)) && !now.Before(h.agyModelCooldown("model:"+strings.ToLower(id)).retryAt()) {
					pending = append(pending, model.ID)
				}
				break
			}
		}
	}
	return limits, pending
}

const AgyQuotaCooldownInitial = 5 * time.Minute
const agyQuotaCooldownMax = 30 * time.Minute

type modelQuotaCooldown struct {
	Failures  int       `json:"failures"`
	CheckedAt time.Time `json:"checked_at"`
}

func (c modelQuotaCooldown) Delay() time.Duration {
	delay := AgyQuotaCooldownInitial
	for n := 1; n < c.Failures && delay < agyQuotaCooldownMax; n++ {
		delay *= 2
	}
	return min(delay, agyQuotaCooldownMax)
}

func (c modelQuotaCooldown) retryAt() time.Time {
	return c.CheckedAt.Add(c.Delay())
}

func (r LauncherHealth) agyModelCooldown(key string) modelQuotaCooldown {
	if cooldown, ok := r.ModelCooldowns[key]; ok {
		return cooldown
	}
	return modelQuotaCooldown{Failures: 1, CheckedAt: r.CheckedAt}
}

// A reset is only an estimate. Only a real successful call clears a model's quota failure.
func (r LauncherHealth) AgyQuotaProbe(now time.Time) (model string, due bool) {
	var earliest time.Time
	for _, key := range r.LimitFamilies() {
		if !strings.HasPrefix(key, "model:") {
			continue
		}
		cooldown := r.agyModelCooldown(key)
		next := cooldown.retryAt()
		if model == "" || next.Before(earliest) {
			model = strings.TrimPrefix(key, "model:")
			earliest = next
		}
	}
	if model == "" {
		earliest = r.CheckedAt.Add((modelQuotaCooldown{Failures: r.Fails}).Delay())
	}
	return model, !now.Before(earliest)
}

func (r *LauncherHealth) recordModelSuccess(key string, at time.Time) bool {
	key = stripNUL(key)
	if !at.After(r.ModelSucceededAt[key]) {
		return false
	}
	r.ModelSucceededAt = maps.Clone(r.ModelSucceededAt)
	if r.ModelSucceededAt == nil {
		r.ModelSucceededAt = make(map[string]time.Time)
	}
	r.ModelSucceededAt[key] = at
	return true
}

func (r *LauncherHealth) recordModelCooldown(result HealthResult, at time.Time) {
	if !r.AgyQuota() || r.State == HealthOK {
		r.ModelCooldowns = nil
		return
	}
	r.ModelCooldowns = maps.Clone(r.ModelCooldowns)
	if r.ModelCooldowns == nil {
		r.ModelCooldowns = map[string]modelQuotaCooldown{}
	}
	key := "model:" + strings.ToLower(result.Model)
	if result.Ok {
		delete(r.ModelCooldowns, key)
	} else if result.Model != "" {
		cooldown := r.ModelCooldowns[key]
		if result.manual {
			cooldown.Failures = 0
		}
		cooldown.Failures++
		cooldown.CheckedAt = at
		r.ModelCooldowns[key] = cooldown
	}
	maps.DeleteFunc(r.ModelCooldowns, func(key string, _ modelQuotaCooldown) bool { return !slices.Contains(r.LimitModels, key) })
	if len(r.ModelCooldowns) == 0 {
		r.ModelCooldowns = nil
	}
}

// Wake at an upcoming recovery boundary instead of waiting for the next general tick. Overdue work is left to
// regular rounds so an unreachable or busy computer cannot cause a tight loop.
func (s *Component) HealthRoundDelay(now time.Time, interval time.Duration) time.Duration {
	delay := HealthTick
	book := &s.health
	book.Mu.Lock()
	defer book.Mu.Unlock()
	if len(book.reconnectPending) > 0 {
		return 0
	}
	consider := func(at time.Time) {
		if wait := at.Sub(now); wait > 0 {
			delay = min(delay, max(time.Second, wait))
		}
	}
	for _, h := range book.Recs {
		for probe := range h.probeRecords {
			consider(probe.quotaResetRetryAt())
			consider(probe.TransientRetryAt(now, interval))
		}
		if !h.AgyQuota() || h.State == HealthOK {
			continue
		}
		hasModel := false
		for _, key := range h.LimitFamilies() {
			if !strings.HasPrefix(key, "model:") {
				continue
			}
			hasModel = true
			cooldown := h.agyModelCooldown(key)
			consider(cooldown.retryAt())
		}
		if !hasModel {
			consider(h.CheckedAt.Add((modelQuotaCooldown{Failures: h.Fails}).Delay()))
		}
	}
	return delay
}
