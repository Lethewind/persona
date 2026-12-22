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

// ModelQuotaUnavailableNow is ModelQuotaUnavailable after one single-flight on-demand probe for an active
// Antigravity per-model usage limit whose per-model evidence is at least HealthRecheckThrottle old.
// Estimated resets never clear a limit on their own; only a passing probe for that model clears it.
func (c *Component) ModelQuotaUnavailableNow(ctx context.Context, machine, launcher, model string) (LauncherHealth, bool) {
	h, blocked := c.ModelQuotaUnavailable(ctx, machine, launcher, model)
	if !blocked || !h.AgyQuota() {
		return h, blocked
	}
	matchedKey, probeModel, matched := c.agyModelQuotaMatch(ctx, machine, launcher, model, h, true)
	if !matched {
		return h, true
	}
	if time.Since(h.agyModelCooldown(matchedKey).CheckedAt) < HealthRecheckThrottle {
		return h, true
	}
	c.recheckAgyModelQuotaNow(ctx, machine, launcher, matchedKey, probeModel)
	return c.ModelQuotaUnavailable(ctx, machine, launcher, model)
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
	now := time.Now()
	limitRows := c.liveQuotaLimits(ctx, machine, now)
	sessions, _ := c.host.NodeSessionsWhere(machine, func(sess *proto.Session) bool {
		if sess.Archived || sess.IsDeleted() || sess.Agent == "agy" || proto.IsAgyAccountLauncher(sess.Launcher) {
			return false
		}
		if sess.TurnErrorKind != proto.TurnErrorUsageLimit || sess.TurnErrorResetsAt == nil || !sess.TurnErrorResetsAt.After(now) {
			return false
		}
		return sess.QuotaScope() != "" || sess.Launcher == launcher
	})
	// Explicit starts have no candidate inventory. Resolve the current account (its lookups read the hub's
	// inventory) only when a live limit could apply to the requested model.
	limited := h.Kind == ErrKindUsageLimit && h.QuotaScope == "" && h.Unusable()
	if !limited && len(limitRows) == 0 && len(sessions) == 0 {
		return h, false
	}
	multiModel := c.IsMultiModelQuotaLauncher(ctx, machine, launcher, h.Agent)
	aliases := c.LauncherModelAliases(ctx, machine, launcher, model)
	hOpt := c.recoveryOptForHealth(ctx, h, launcher, model)
	if limited && !multiModelUsageIgnored(multiModel, h, model, aliases) {
		return h, true
	}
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
	_, _, blocked := c.agyModelQuotaMatch(ctx, machine, launcher, model, h, allowFetch)
	return h, blocked
}

func (c *Component) agyModelQuotaMatch(ctx context.Context, machine, launcher, model string, h LauncherHealth, allowFetch bool) (matchedKey, probeModel string, blocked bool) {
	model = strings.TrimSpace(model)
	if !h.AgyQuota() || h.State == HealthOK || model == "" {
		return "", "", false
	}
	if _, ok := h.AgyModelQuota(model); ok {
		return "model:" + strings.ToLower(model), model, true
	}
	if len(h.LimitFamilies()) == 0 {
		return "", "", false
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
			if _, ok := h.AgyModelQuota(id); ok {
				return "model:" + strings.ToLower(id), id, true
			}
		}
	}
	return "", "", false
}

// agyModelCatalogAliases returns the cached catalog spellings (ID, Resolved, Aliases) for model on
// (machine, launcher) without performing a node RPC.
func (c *Component) agyModelCatalogAliases(ctx context.Context, machine, launcher, model string) []string {
	model = strings.TrimSpace(model)
	if model == "" || machine == "" || launcher == "" {
		return nil
	}
	rows := c.cachedLauncherModelRows(ctx, machine, launcher)
	if len(rows) == 0 {
		if canon := c.host.Canonical(machine); canon != "" && canon != machine {
			rows = c.cachedLauncherModelRows(ctx, canon, launcher)
		}
	}
	var out []string
	for _, m := range rows {
		ids := append([]string{m.ID, m.Resolved}, m.Aliases...)
		if !slices.ContainsFunc(ids, func(id string) bool { return id != "" && strings.EqualFold(id, model) }) {
			continue
		}
		for _, id := range ids {
			if id != "" && !slices.ContainsFunc(out, func(cur string) bool { return strings.EqualFold(cur, id) }) {
				out = append(out, id)
			}
		}
	}
	return out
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

// forgetPreviousAgyAccountQuota keeps up with the signed-in account of native Antigravity launchers on machine (#36260),
// as a listing asked for at asked names it. The node folds the account into the launcher's QuotaScope
// (node/quota_scope.go), so another OAuth account, or a switch between OAuth and a Gemini API key, changes the scope
// listed launchers carry. A model's quota belongs to the account that used it up. A listing that names the account a
// record knows (agyAccount) only dates it (AccountSeenAt), and one for a record that knows none teaches it. One that
// names another account is a switch, which happened after the last moment the hub knows the previous account was
// signed in and no later than this listing: that moment becomes AccountSince and fences every older turn off as an
// earlier account's, the record takes the new account, and whatever was read from it before is outdated (its rev
// moves, healthy or not, so a check in flight cannot bring the previous account's answer in). A quota failure is
// dropped so the new account starts from a clean slate, unless the new account met it itself: its evidence already
// carries the listed scope and is newer than the fence. With nothing to date the previous account (a record stored
// before AccountSeenAt, or one a check made since the last listing), the fence is this listing, and everything before
// it counts as the previous account's. Success times are kept, and switching back does not bring an earlier account's
// failures back.
func (c *Component) forgetPreviousAgyAccountQuota(ctx context.Context, machine string, listed []proto.LauncherEnvelope, asked time.Time) {
	current := map[string]string{}
	for _, env := range listed {
		if l := proto.Launcher(env); nativeAgyScope(l.Name, l.QuotaScope) {
			current[l.Name] = l.QuotaScope
		}
	}
	if len(current) == 0 {
		return
	}
	canon := c.host.Canonical(machine)
	type change struct {
		out    LauncherHealth
		before string
		models int
	}
	var changes []change
	save := false
	now := time.Now().UTC()
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	for _, rec := range b.Recs {
		scope, listed := current[rec.Launcher]
		if !listed || (rec.Machine != machine && (canon == "" || rec.Machine != canon)) {
			continue
		}
		if known := rec.agyAccount(); known == scope || known == "" {
			if rec.AccountScope != scope {
				rec.AccountScope, save = scope, true
			}
			if asked.After(rec.AccountSeenAt) {
				// In memory at once; stored with the record's next change, or by itself once a minute.
				save = save || asked.Sub(rec.AccountSeenAt) >= agyAccountSeenSaveEvery
				rec.AccountSeenAt = asked
			}
			continue
		}
		since := rec.AccountSeenAt
		if since.IsZero() {
			since = asked
		}
		if since.Before(rec.AccountSince) {
			since = rec.AccountSince
		}
		own := !rec.AccountSeenAt.IsZero() && rec.QuotaScope == scope && rec.CheckedAt.After(since)
		rec.AccountScope, rec.AccountSince, rec.AccountSeenAt, rec.QuotaScope, save = scope, since, asked, scope, true
		b.rev++
		rec.Rev = b.rev
		if own || !rec.AgyQuota() || rec.State == HealthOK {
			continue
		}
		before, models := rec.State, 0
		for _, key := range rec.LimitModels {
			if strings.HasPrefix(key, "model:") {
				models++
			}
		}
		rec.State, rec.Kind, rec.Error, rec.Fails, rec.BlockedReason = HealthOK, "", "", 0, ""
		rec.LimitModels, rec.LimitResets, rec.ResetsAt, rec.ModelCooldowns = nil, nil, nil, nil
		rec.CheckedAt = now
		changes = append(changes, change{out: *rec, before: before, models: models})
	}
	if save {
		c.healthSaveLocked(ctx)
	}
	b.Mu.Unlock()
	for _, ch := range changes {
		c.host.Logf("launcher health: %s on %s: signed-in account changed; dropped %d model quota failures of the previous one", ch.out.Launcher, ch.out.Machine, ch.models)
		c.healthChanged(ctx, ch.out, ch.before)
	}
}

// agyAccountSeenSaveEvery bounds how often a listing that only confirms the account is written to the store.
const agyAccountSeenSaveEvery = time.Minute

// agyAccount is the native Antigravity account r knows: its AccountScope, or for a record stored before it kept one
// the native scope its evidence carried.
func (r LauncherHealth) agyAccount() string {
	if r.AccountScope == "" && nativeAgyScope(r.Launcher, r.QuotaScope) {
		return r.QuotaScope
	}
	return r.AccountScope
}

// earlierAgyAccountTurn: a native Antigravity turn of at that now carries scope did not meet the quota of the account
// signed in now (#36260). It is no newer than the last moment an earlier account is known to have been signed in
// (AccountSince). Or it carries another account's label and is no newer than a moment the account r knows was signed
// in (AccountSeenAt): it ran under that account or one before and was published under another, so whichever of the
// two is signed in now, the turn is not its own.
func (r LauncherHealth) earlierAgyAccountTurn(scope string, at time.Time) bool {
	if !r.AccountSince.IsZero() && !at.After(r.AccountSince) {
		return true
	}
	known := r.agyAccount()
	return known != "" && scope != known && nativeAgyScope(r.Launcher, scope) && !at.After(r.AccountSeenAt)
}

// agyAccountMovedSince: the hub saw r's native Antigravity account change after o was read from the record, so what
// o's reader then asked the computer was answered by an account before the one r knows.
func (r LauncherHealth) agyAccountMovedSince(o LauncherHealth) bool {
	return !r.AccountSince.Equal(o.AccountSince) || o.AccountScope != "" && o.AccountScope != r.AccountScope
}

// agyAccountTurnRead: the hub read a native Antigravity turn of at under the label scope. The node labels a turn with
// the scope in force when it publishes it, no earlier than the turn, so when scope is the account the record knows,
// that account was signed in until then at least (AccountSeenAt). The turn stays an earlier account's when the node
// publishes it again under the next one.
func (c *Component) agyAccountTurnRead(ctx context.Context, machine, launcher, scope string, at time.Time) {
	if at.IsZero() || !nativeAgyScope(launcher, scope) {
		return
	}
	if now := time.Now(); at.After(now) {
		at = now
	}
	at = at.UTC()
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	if rec, _ := b.RecordFor(machine, launcher, target); rec != nil && rec.agyAccount() == scope && at.After(rec.AccountSeenAt) {
		rec.AccountScope, rec.AccountSeenAt = scope, at
		c.healthSaveLocked(ctx)
	}
}

// nativeAgyScope: scope is the bare or account-qualified runtime quota scope of launcher on the agy runtime, the
// node's own Antigravity sign-in (a managed agy@<id> profile has a scope of its own that no sign-in changes).
func nativeAgyScope(launcher, scope string) bool {
	return scope != "" && proto.MatchesRuntimeQuotaScope(scope, "agy", launcher)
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
