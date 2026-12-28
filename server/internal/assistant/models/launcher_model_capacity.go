package models

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/turnrecovery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/turnerr"
)

const (
	// AgyCapacityCooldownInitial is the first short-lived per-model cooldown applied
	// after an upstream HTTP 503 "No capacity" failure. Unlike ErrKindUsageLimit, it
	// expires automatically without poisoning launcher health or triggering repairs.
	AgyCapacityCooldownInitial = 30 * time.Second
	// AgyCapacityCooldownMax caps consecutive short-lived capacity cooldowns.
	AgyCapacityCooldownMax = 5 * time.Minute
	// agyCapacityStreakWindow bounds how long a previous capacity failure escalates
	// the next cooldown before resetting back to AgyCapacityCooldownInitial.
	agyCapacityStreakWindow = 15 * time.Minute
)

type capacityCooldownKey struct {
	Machine  string
	Launcher string
	Scope    string
	Model    string
}

type modelCapacityCooldown struct {
	Machine    string
	Launcher   string
	Scope      string
	Model      string
	Kind       assistantwire.LauncherErrorKind
	Failures   int
	RecordedAt time.Time
	Until      time.Time
	LastTurnAt time.Time
	ClearedAt  time.Time
	SeenTurns  map[string]time.Time
	Error      string
}

func capacityCooldownDelay(failures int) time.Duration {
	delay := AgyCapacityCooldownInitial
	for n := 1; n < failures && delay < AgyCapacityCooldownMax; n++ {
		delay *= 2
	}
	return min(delay, AgyCapacityCooldownMax)
}

// IsCapacityUnavailableSession reports whether sess ended on a transient upstream
// model-capacity shortage (such as Antigravity HTTP 503 "No capacity available"),
// distinct from hard user/auth errors, permanent failures, and 429 rate or quota limits.
func IsCapacityUnavailableSession(sess proto.Session, errText string) bool {
	if proto.SilentTurnKind(sess.TurnErrorKind) {
		return false
	}
	switch sess.TurnErrorKind {
	case proto.TurnErrorUser, proto.TurnErrorUsageLimit, proto.TurnErrorUnrecoverable:
		return false
	}
	if sess.TurnErrorCode == proto.TurnErrorRateLimited || sess.TurnErrorCode == proto.TurnErrorRuntimeStepDesync {
		return false
	}
	text := strings.TrimSpace(cmp.Or(errText, sess.TurnError))
	if modelretry.Permanent(text) || modelretry.RateLimited(text) {
		return false
	}
	return sess.TurnErrorCode == proto.TurnErrorCapacityUnavailable || modelretry.CapacityUnavailable(text)
}

// shortCooldownSessionFailure classifies stopped-session failures that arm a bounded,
// per-model short cooldown without mutating hard launcher health or altering AGY capacity UI copy.
func shortCooldownSessionFailure(sess proto.Session, errText string) (assistantwire.LauncherErrorKind, string, bool) {
	if IsCapacityUnavailableSession(sess, errText) {
		return "", "503 capacity_unavailable: No capacity available", true
	}
	if proto.SilentTurnKind(sess.TurnErrorKind) ||
		sess.TurnErrorKind == proto.TurnErrorUsageLimit ||
		sess.TurnErrorKind == proto.TurnErrorUser ||
		sess.TurnErrorKind == proto.TurnErrorUnrecoverable ||
		sess.TurnErrorCode == proto.TurnErrorRuntimeStepDesync {
		return "", "", false
	}
	text := strings.TrimSpace(cmp.Or(errText, sess.TurnError))
	if text == "" {
		text, _ = LatestTurnError(sess)
		text = strings.TrimSpace(text)
	}
	if text == "" || modelretry.PermanentClientError(text) {
		return "", "", false
	}
	switch turnerr.ClassifyUpstreamError(sess.TurnErrorCode, sess.TurnErrorKind, text) {
	case turnerr.UpstreamNoAccount:
		return assistantwire.LauncherErrorUpstream, "503 no_account: no eligible upstream account", true
	case turnerr.UpstreamOverloaded:
		return "", "529 overloaded: upstream model service overloaded", true
	default:
		return "", "", false
	}
}

func capacityTargetMatches(entryLauncher, entryScope, launcher, scope string) bool {
	if scope != "" && entryScope != "" {
		return entryScope == scope
	}
	return entryLauncher == launcher
}

func (c *Component) capacityModelAliases(ctx context.Context, machine, launcher, model string) []string {
	norm := cleanObservedModel(model)
	if norm == "" {
		return nil
	}
	out := []string{norm}
	for _, m := range c.cachedLauncherModelRows(ctx, machine, launcher) {
		ids := append([]string{m.ID, m.Resolved}, m.Aliases...)
		if !slices.ContainsFunc(ids, func(id string) bool {
			return id != "" && (strings.EqualFold(id, norm) || proto.SameLauncherModel(id, norm))
		}) {
			continue
		}
		for _, id := range ids {
			lower := cleanObservedModel(id)
			if lower != "" && !slices.Contains(out, lower) {
				out = append(out, lower)
			}
		}
	}
	return out
}

// RecordModelCapacityCooldown records a bounded, short-lived per-(machine, launcher/scope, model)
// capacity cooldown. Repeated observations of the same failed turn are deduplicated.
func (c *Component) RecordModelCapacityCooldown(ctx context.Context, machine, launcher, scope, model, sessionID, errText string, turnAt time.Time) (time.Time, bool) {
	return c.RecordModelCapacityCooldownAt(ctx, machine, launcher, scope, model, sessionID, errText, turnAt, time.Now())
}

// RecordModelCapacityCooldownAt is RecordModelCapacityCooldown at an explicit clock reading.
func (c *Component) RecordModelCapacityCooldownAt(ctx context.Context, machine, launcher, scope, model, sessionID, errText string, turnAt, now time.Time) (time.Time, bool) {
	return c.recordModelCapacityCooldownAtWithKind(ctx, machine, launcher, scope, model, sessionID, "", errText, turnAt, now)
}

func (c *Component) recordModelCapacityCooldownAtWithKind(ctx context.Context, machine, launcher, scope, model, sessionID string, kind assistantwire.LauncherErrorKind, errText string, turnAt, now time.Time) (time.Time, bool) {
	machine = strings.TrimSpace(machine)
	launcher = strings.TrimSpace(launcher)
	scope = proto.AgyAccountScope(launcher, strings.TrimSpace(scope))
	normModel := cleanObservedModel(model)
	if machine == "" || launcher == "" || normModel == "" {
		return time.Time{}, false
	}
	if !kind.Valid() {
		kind = ""
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	turnAt = turnAt.UTC()
	aliases := c.capacityModelAliases(ctx, machine, launcher, normModel)
	key := capacityCooldownKey{Machine: machine, Launcher: launcher, Scope: scope, Model: normModel}

	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if b.CapacityCooldowns == nil {
		b.CapacityCooldowns = map[capacityCooldownKey]modelCapacityCooldown{}
	}
	maps.DeleteFunc(b.CapacityCooldowns, func(_ capacityCooldownKey, e modelCapacityCooldown) bool {
		lastActivity := e.RecordedAt
		if e.ClearedAt.After(lastActivity) {
			lastActivity = e.ClearedAt
		}
		return !e.Until.After(now) && now.Sub(lastActivity) > agyCapacityStreakWindow
	})

	var matchedKeys []capacityCooldownKey
	var activeUntil time.Time
	for k, e := range b.CapacityCooldowns {
		if e.Machine != machine || !capacityTargetMatches(e.Launcher, e.Scope, launcher, scope) {
			continue
		}
		if !matchesModelAliases(e.Model, normModel, aliases) {
			continue
		}
		matchedKeys = append(matchedKeys, k)
		if e.Until.After(now) && e.Until.After(activeUntil) {
			activeUntil = e.Until
		}
	}
	slices.SortFunc(matchedKeys, func(a, b capacityCooldownKey) int {
		return cmp.Or(
			cmp.Compare(a.Machine, b.Machine),
			cmp.Compare(a.Launcher, b.Launcher),
			cmp.Compare(a.Scope, b.Scope),
			cmp.Compare(a.Model, b.Model),
		)
	})
	for _, k := range matchedKeys {
		e := b.CapacityCooldowns[k]
		if !e.ClearedAt.IsZero() && !turnAt.IsZero() && !turnAt.After(e.ClearedAt) {
			return activeUntil, activeUntil.After(now)
		}
		if sessionID != "" {
			if seenAt, seen := e.SeenTurns[sessionID]; seen && (turnAt.IsZero() || !turnAt.After(seenAt)) {
				return activeUntil, activeUntil.After(now)
			}
		}
	}

	var (
		canonKey capacityCooldownKey
		existing modelCapacityCooldown
		had      bool
	)
	if len(matchedKeys) > 0 {
		had = true
		canonKey = matchedKeys[0]
		if _, exact := b.CapacityCooldowns[key]; exact {
			canonKey = key
		} else {
			for _, k := range matchedKeys[1:] {
				e, best := b.CapacityCooldowns[k], b.CapacityCooldowns[canonKey]
				if (e.Until.After(now) && !best.Until.After(now)) ||
					(e.Until.After(now) == best.Until.After(now) && (e.Failures > best.Failures || (e.Failures == best.Failures && e.RecordedAt.After(best.RecordedAt)))) {
					canonKey = k
				}
			}
		}
		existing = b.CapacityCooldowns[canonKey]
		mergedSeen := maps.Clone(existing.SeenTurns)
		for _, k := range matchedKeys {
			if k == canonKey {
				continue
			}
			e := b.CapacityCooldowns[k]
			if e.Failures > existing.Failures && now.Sub(e.RecordedAt) <= agyCapacityStreakWindow {
				existing.Failures = e.Failures
				if e.RecordedAt.After(existing.RecordedAt) {
					existing.RecordedAt = e.RecordedAt
				}
			} else if e.RecordedAt.After(existing.RecordedAt) && e.Failures > 0 {
				existing.RecordedAt = e.RecordedAt
			}
			if e.Until.After(existing.Until) {
				existing.Until = e.Until
			}
			if e.LastTurnAt.After(existing.LastTurnAt) {
				existing.LastTurnAt = e.LastTurnAt
			}
			if e.ClearedAt.After(existing.ClearedAt) {
				existing.ClearedAt = e.ClearedAt
			}
			for sid, ts := range e.SeenTurns {
				if mergedSeen == nil {
					mergedSeen = map[string]time.Time{}
				}
				if prev, ok := mergedSeen[sid]; !ok || ts.After(prev) {
					mergedSeen[sid] = ts
				}
			}
		}
		existing.SeenTurns = mergedSeen
	}

	failures := 1
	if had && existing.Failures > 0 && now.Sub(existing.RecordedAt) <= agyCapacityStreakWindow {
		failures = existing.Failures + 1
	}
	base := now
	if !turnAt.IsZero() && turnAt.Before(now) {
		base = turnAt
	}
	rawUntil := base.Add(capacityCooldownDelay(failures)).UTC()
	if !rawUntil.After(now) {
		if had && existing.Until.After(now) {
			return existing.Until, true
		}
		return time.Time{}, false
	}
	until := rawUntil
	if had && existing.Until.After(until) {
		until = existing.Until
	}
	lastTurnAt := turnAt
	if had && existing.LastTurnAt.After(lastTurnAt) {
		lastTurnAt = existing.LastTurnAt
	}
	seenTurns := existing.SeenTurns
	if seenTurns != nil {
		maps.DeleteFunc(seenTurns, func(_ string, ts time.Time) bool {
			return now.Sub(ts) > agyCapacityStreakWindow
		})
	}
	if sessionID != "" {
		if seenTurns == nil {
			seenTurns = map[string]time.Time{}
		}
		seenTS := turnAt
		if seenTS.IsZero() {
			seenTS = now
		}
		seenTurns[sessionID] = seenTS
	}

	targetKey := key
	if had {
		targetKey = canonKey
		if targetKey.Scope == "" && scope != "" {
			targetKey.Scope = scope
		}
	}
	for _, k := range matchedKeys {
		if k != targetKey {
			delete(b.CapacityCooldowns, k)
		}
	}
	b.CapacityCooldowns[targetKey] = modelCapacityCooldown{
		Machine:    targetKey.Machine,
		Launcher:   targetKey.Launcher,
		Scope:      targetKey.Scope,
		Model:      targetKey.Model,
		Kind:       kind,
		Failures:   failures,
		RecordedAt: now,
		Until:      until,
		LastTurnAt: lastTurnAt,
		ClearedAt:  existing.ClearedAt,
		SeenTurns:  seenTurns,
		Error:      textfmt.LauncherErrorSummary(errText, 160),
	}
	return until, true
}

// ClearModelCapacityCooldown clears any active capacity cooldown for (machine, launcher/scope, model)
// after a successful turn on that model without disturbing other models or hard quota records.
func (c *Component) ClearModelCapacityCooldown(ctx context.Context, machine, launcher, scope, model string, at time.Time) {
	machine = strings.TrimSpace(machine)
	launcher = strings.TrimSpace(launcher)
	scope = proto.AgyAccountScope(launcher, strings.TrimSpace(scope))
	aliases := c.capacityModelAliases(ctx, machine, launcher, model)
	if machine == "" || launcher == "" || len(aliases) == 0 {
		return
	}
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if len(b.CapacityCooldowns) == 0 {
		return
	}
	atUTC := at.UTC()
	for k, e := range b.CapacityCooldowns {
		if e.Machine != machine || !capacityTargetMatches(e.Launcher, e.Scope, launcher, scope) {
			continue
		}
		if !matchesModelAliases(e.Model, model, aliases) {
			continue
		}
		if at.IsZero() {
			delete(b.CapacityCooldowns, k)
			continue
		}
		if e.LastTurnAt.After(atUTC) {
			continue
		}
		e.Until = time.Time{}
		e.Failures = 0
		e.LastTurnAt = time.Time{}
		e.Kind = ""
		e.Error = ""
		if atUTC.After(e.ClearedAt) {
			e.ClearedAt = atUTC
		}
		maps.DeleteFunc(e.SeenTurns, func(_ string, ts time.Time) bool {
			return atUTC.Sub(ts) > agyCapacityStreakWindow
		})
		b.CapacityCooldowns[k] = e
	}
}

// ModelCapacityCooldown reports whether (machine, launcher/scope, model) is currently in a
// short-lived capacity cooldown at now, returning the cooldown deadline when active.
func (c *Component) ModelCapacityCooldown(ctx context.Context, machine, launcher, scope, model string, now time.Time) (time.Time, bool) {
	machine = strings.TrimSpace(machine)
	launcher = strings.TrimSpace(launcher)
	scope = proto.AgyAccountScope(launcher, strings.TrimSpace(scope))
	aliases := c.capacityModelAliases(ctx, machine, launcher, model)
	if machine == "" || launcher == "" || len(aliases) == 0 {
		return time.Time{}, false
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	var latest time.Time
	for _, e := range b.CapacityCooldowns {
		if e.Machine != machine || !e.Until.After(now) {
			continue
		}
		if !capacityTargetMatches(e.Launcher, e.Scope, launcher, scope) {
			continue
		}
		if !matchesModelAliases(e.Model, model, aliases) {
			continue
		}
		if latest.IsZero() || e.Until.After(latest) {
			latest = e.Until
		}
	}
	return latest, !latest.IsZero()
}

// ActiveModelCapacityCooldowns returns a deterministic read-only snapshot of active
// short-lived per-model capacity/upstream cooldowns at now, filtered by optional
// machine and channel/launcher. Returns nil when none are active.
func (c *Component) ActiveModelCapacityCooldowns(ctx context.Context, machine, channel string, now time.Time) []assistantwire.ModelCapacityCooldown {
	if c == nil {
		return nil
	}
	machine = strings.TrimSpace(machine)
	channel = strings.TrimSpace(channel)
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()

	b := &c.health
	b.Mu.Lock()
	var active []modelCapacityCooldown
	for _, e := range b.CapacityCooldowns {
		if !e.Until.After(now) {
			continue
		}
		if machine != "" && e.Machine != machine {
			continue
		}
		active = append(active, e)
	}
	b.Mu.Unlock()
	if len(active) == 0 {
		return nil
	}

	nativeRT, isNativeCh := proto.NativeChannelRuntime(channel)
	shellLN, isShellCh := proto.ShellChannelLauncher(channel)
	out := make([]assistantwire.ModelCapacityCooldown, 0, len(active))
	for _, e := range active {
		if channel != "" {
			var matched bool
			if c.host != nil {
				matched = e.Launcher == channel || c.ResolveHealthTarget(ctx, e.Machine, e.Launcher).channel == channel
			} else {
				matched = e.Launcher == channel ||
					(isNativeCh && isNativeRuntimeName(e.Launcher) && e.Launcher == nativeRT) ||
					(isShellCh && !isNativeRuntimeName(e.Launcher) && e.Launcher == shellLN)
			}
			if !matched {
				continue
			}
		}
		out = append(out, assistantwire.ModelCapacityCooldown{
			Machine:    e.Machine,
			Launcher:   e.Launcher,
			Scope:      e.Scope,
			Model:      e.Model,
			Kind:       e.Kind,
			Failures:   e.Failures,
			RecordedAt: e.RecordedAt,
			Until:      e.Until,
			Detail:     assistantwire.LauncherErrorText(e.Error),
		})
	}
	if len(out) == 0 {
		return nil
	}
	slices.SortFunc(out, func(a, b assistantwire.ModelCapacityCooldown) int {
		return cmp.Or(
			cmp.Compare(a.Machine, b.Machine),
			cmp.Compare(a.Launcher, b.Launcher),
			cmp.Compare(a.Scope, b.Scope),
			cmp.Compare(a.Model, b.Model),
		)
	})
	return out
}

// LimitFallbackLauncherHealth checks a backup before a new conversation resolves its model.
// Antigravity quotas apply to individual models and are checked separately.
func (c *Component) LimitFallbackLauncherHealth(ctx context.Context, machine, launcher string) string {
	if h, found := c.LauncherHealth(ctx, machine, launcher); found && h.Unusable() && !h.AgyQuota() {
		return cmp.Or(h.Kind, h.State)
	}
	return ""
}

// CheckLimitFallbackTarget checks the same target at selection and when a queued switch resumes.
// A cached default is evidence for this check only. The saved target still follows the launcher.
func (c *Component) CheckLimitFallbackTarget(ctx context.Context, target ConversationExecution, now time.Time) error {
	if why := c.LimitFallbackLauncherHealth(ctx, target.Machine, target.Launcher); why != "" {
		return errors.New(why)
	}
	model := strings.TrimSpace(target.Model)
	if model == "" {
		model = c.cachedLauncherDefaultModel(ctx, target.Machine, target.Launcher)
	}
	if model == "" {
		return nil
	}
	scope := c.LauncherQuotaScope(ctx, target.Machine, target.Launcher)
	if until, cooling := c.ModelCapacityCooldown(ctx, target.Machine, target.Launcher, scope, model, now); cooling {
		return errors.New("capacity_cooldown until " + until.UTC().Format(time.RFC3339))
	}
	return nil
}

// cachedLauncherDefaultModel returns the cached default model configured for (machine, launcher)
// from model rows, managed launchers, the in-memory launcher list cache, and persisted rc-file
// snapshots without performing any live node RPC.
func (c *Component) cachedLauncherDefaultModel(ctx context.Context, machine, launcher string) string {
	if m := c.DefaultLauncherModel(ctx, machine, launcher); m != "" {
		return m
	}
	launcher = strings.TrimSpace(launcher)
	if launcher == "" || machine == "" {
		return ""
	}
	machines := make([]string, 0, 2)
	if c.host != nil {
		if canon := c.host.Canonical(machine); canon != "" && canon != machine {
			machines = append(machines, canon)
		}
	}
	machines = append(machines, machine)
	if c.host != nil {
		for _, m := range machines {
			var res MachineLauncherListing
			if c.models.LauncherLists.Peek(m, "", c.DeviceConnectedAt(m), &res) {
				for _, env := range res.Launchers {
					if l := proto.Launcher(env); l.Name == launcher && strings.TrimSpace(l.Model) != "" {
						return strings.TrimSpace(l.Model)
					}
				}
			}
		}
		if seen, _ := c.ZshrcLaunchersLastSeen(ctx); len(seen) > 0 {
			for _, m := range machines {
				if l, ok := launcherInSnapshot(seen, m, launcher); ok && strings.TrimSpace(l.Model) != "" {
					return strings.TrimSpace(l.Model)
				}
			}
		}
	}
	return ""
}

func (c *Component) filterCooldownsForPurpose(ctx context.Context, purposeFilter string, cooldowns []assistantwire.ModelCapacityCooldown) []assistantwire.ModelCapacityCooldown {
	if c == nil || c.host == nil {
		return nil
	}
	snapCtx := c.withInheritanceSnapshot(ctx)
	p, err := c.ModelPurposeDef(snapCtx, purposeFilter)
	if err != nil {
		return nil
	}
	primary, evalRecord, err := c.resolveModelRecord(snapCtx, purposeFilter, nil)
	if err != nil {
		return nil
	}
	type purposeTarget struct {
		launcher string
		model    string
	}
	var targets []purposeTarget
	addTarget := func(provider, model string) {
		if ln, isL := strings.CutPrefix(strings.TrimSpace(provider), "launcher."); isL && ln != "" && !proto.IsExternalLauncher(ln) {
			targets = append(targets, purposeTarget{launcher: ln, model: strings.TrimSpace(model)})
		}
	}
	addTarget(primary.Provider, primary.Model)
	if p.Kind == "launcher" {
		for _, fb := range c.launcherFallbackChain(snapCtx, p, evalRecord) {
			addTarget(fb.Provider, fb.Model)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	var out []assistantwire.ModelCapacityCooldown
	for _, cd := range cooldowns {
		if p.MachineID != "" && cd.Machine != p.MachineID && (c.host == nil || !c.host.SameMachine(cd.Machine, p.MachineID)) {
			continue
		}
		for _, t := range targets {
			candScope := c.LauncherQuotaScope(snapCtx, cd.Machine, t.launcher)
			if !capacityTargetMatches(cd.Launcher, cd.Scope, t.launcher, candScope) {
				continue
			}
			model := t.model
			if model == "" {
				model = c.cachedLauncherDefaultModel(snapCtx, cd.Machine, t.launcher)
			}
			if model == "" || matchesModelAliases(cd.Model, model, c.capacityModelAliases(snapCtx, cd.Machine, t.launcher, model)) {
				out = append(out, cd)
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// OtherHealthyModel returns a model of launcher other than current that one turn may run on instead: not cooling down
// after a capacity shortage and not out of quota, in turnrecovery.PickOtherModel's order, or "" when none is available.
func (c *Component) OtherHealthyModel(ctx context.Context, machine, launcher, scope, current string, now time.Time) string {
	rows, err := c.LauncherModelRows(ctx, machine, launcher, false)
	if err != nil {
		return ""
	}
	return turnrecovery.PickOtherModel(current, rows.Models, func(id string) bool {
		_, cooling := c.ModelCapacityCooldown(ctx, machine, launcher, scope, id, now)
		_, out := c.ModelQuotaUnavailable(ctx, machine, launcher, id)
		return cooling || out
	})
}
