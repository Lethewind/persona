package models

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/devicelist"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsMultiModelQuotaLauncher reports whether launcher serves multiple independent upstream models
// whose per-model quota limits must not wildcard-block sibling models on the same launcher.
// Safe to call without holding c.health.Mu.
func (c *Component) IsMultiModelQuotaLauncher(ctx context.Context, machine, launcher, agent string) bool {
	launcher = strings.TrimSpace(launcher)
	agent = strings.TrimSpace(agent)
	if agent == "agy" || proto.IsAgyAccountLauncher(launcher) {
		return true
	}
	if launcher == "" {
		return false
	}
	if c.isCustomGatewayLauncherCanon(ctx, machine, launcher) {
		return true
	}
	if c.gatewayPoolCanon(ctx, machine, launcher) {
		return true
	}
	if l, ok := c.ManagedNamed(ctx, launcher); ok &&
		(l.Kind == "api" || l.Channel != "" || strings.TrimSpace(l.BaseURL) != "" || len(l.Models) > 1) {
		return true
	}
	return false
}

func (c *Component) isCustomGatewayLauncherCanon(ctx context.Context, machine, launcher string) bool {
	if c.isCustomGatewayLauncher(ctx, machine, launcher) {
		return true
	}
	if canon := c.host.Canonical(machine); canon != "" && canon != machine {
		return c.isCustomGatewayLauncher(ctx, canon, launcher)
	}
	return false
}

func (c *Component) gatewayPoolCanon(ctx context.Context, machine, launcher string) bool {
	if _, pooled := c.GatewayPoolFor(ctx, machine, launcher); pooled {
		return true
	}
	if canon := c.host.Canonical(machine); canon != "" && canon != machine {
		_, pooled := c.GatewayPoolFor(ctx, canon, launcher)
		return pooled
	}
	return false
}

// QuotaLimitSnapshot returns a copy of every launcher health record (expanded into independent
// per-endpoint views when multi-protocol Endpoints are present) and every stored account quota
// limit, including model-scoped limits (unlike LauncherHealthSnapshot, which keeps only shared limits).
func (c *Component) QuotaLimitSnapshot(ctx context.Context) ([]LauncherHealth, []AccountQuotaLimit) {
	b := &c.health
	b.Mu.Lock()
	c.HealthLoadLocked(ctx)
	recs := make([]LauncherHealth, 0, len(b.Recs))
	for _, r := range b.Recs {
		if r == nil {
			continue
		}
		recs = append(recs, expandHealthEndpoints(*r)...)
	}
	limits := make([]AccountQuotaLimit, 0, len(b.QuotaLimits))
	for _, limit := range b.QuotaLimits {
		limits = append(limits, limit)
	}
	b.Mu.Unlock()
	return recs, limits
}

func expandHealthEndpoints(r LauncherHealth) []LauncherHealth {
	if len(r.Endpoints) == 0 {
		return []LauncherHealth{r}
	}
	out := make([]LauncherHealth, 0, len(r.Endpoints))
	for _, ep := range r.Endpoints {
		view := r.withEndpoint(ep, "")
		if len(r.Endpoints) > 1 && r.ChannelKind == proto.ChannelManaged {
			view.QuotaScope = ""
		}
		view.Endpoints = nil
		out = append(out, view)
	}
	return out
}

type quotaRecoveryOpt struct {
	allowEmptyScope bool
	probeAliases    []string
	limitAliases    []string
	channelAliases  map[string]bool
}

func (c *Component) allowsEmptyQuotaScope(ctx context.Context, machine, launcher string, kind proto.ChannelKind) bool {
	return kind == proto.ChannelManaged || c.isCustomGatewayLauncherCanon(ctx, machine, launcher)
}

func (c *Component) managedChannelAliases(ctx context.Context, target healthTarget) map[string]bool {
	if target.channelKind != proto.ChannelManaged || target.channel == "" || target.protocol == "" {
		return nil
	}
	out := map[string]bool{}
	if target.launcher != "" {
		out[target.launcher] = true
	}
	stored := c.StoredLaunchers(ctx)
	caps := c.RuntimeCaps(ctx)
	for _, l := range stored {
		if cmp.Or(l.Channel, l.Name) == target.channel && managedProtocol(l.ManagedLauncher, caps) == target.protocol {
			out[l.Name] = true
		}
	}
	return out
}

// prepareQuotaPrune precomputes recovery metadata before RecordHealth acquires c.health.Mu. It is matched only against
// a live limit on machine and reads the hub's inventory, so a passing record with no such limit resolves nothing.
func (c *Component) prepareQuotaPrune(ctx context.Context, machine, launcher, model string, target healthTarget) quotaRecoveryOpt {
	if len(c.liveQuotaLimits(ctx, machine, time.Now())) == 0 {
		return quotaRecoveryOpt{}
	}
	aliases := c.managedChannelAliases(ctx, target)
	return quotaRecoveryOpt{
		allowEmptyScope: c.allowsEmptyQuotaScope(ctx, machine, launcher, target.channelKind),
		probeAliases:    c.channelModelAliases(ctx, machine, launcher, model, aliases),
		channelAliases:  aliases,
	}
}

// channelModelAliases is LauncherModelAliases of model on launcher and on its managed channel aliases, deduplicated.
func (c *Component) channelModelAliases(ctx context.Context, machine, launcher, model string, channel map[string]bool) []string {
	if model == "" {
		return nil
	}
	out := c.LauncherModelAliases(ctx, machine, launcher, model)
	for alias := range channel {
		if alias == launcher {
			continue
		}
		for _, id := range c.LauncherModelAliases(ctx, machine, alias, model) {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out
}

// liveQuotaLimits are the account quota limits on machine still in force at now.
func (c *Component) liveQuotaLimits(ctx context.Context, machine string, now time.Time) []AccountQuotaLimit {
	b := &c.health
	b.Mu.Lock()
	defer b.Mu.Unlock()
	c.HealthLoadLocked(ctx)
	var out []AccountQuotaLimit
	for key, limit := range b.QuotaLimits {
		if key.Machine == machine && limit.Reset.After(now) {
			out = append(out, limit)
		}
	}
	return out
}

func (c *Component) recoveryOptForHealth(ctx context.Context, h LauncherHealth, limitLauncher, limitModel string) quotaRecoveryOpt {
	if h.State != HealthOK {
		return quotaRecoveryOpt{}
	}
	target := c.ResolveHealthTarget(ctx, h.Machine, h.Launcher)
	kind := cmp.Or(h.ChannelKind, target.channelKind)
	if target.channelKind == proto.ChannelManaged {
		kind = proto.ChannelManaged
	}
	channelAliases := c.managedChannelAliases(ctx, target)
	return quotaRecoveryOpt{
		allowEmptyScope: c.allowsEmptyQuotaScope(ctx, h.Machine, h.Launcher, kind),
		probeAliases:    c.channelModelAliases(ctx, h.Machine, h.Launcher, h.Model, channelAliases),
		limitAliases:    c.channelModelAliases(ctx, h.Machine, cmp.Or(limitLauncher, h.Launcher), limitModel, channelAliases),
		channelAliases:  channelAliases,
	}
}

// launchersShareScope reports whether two launchers carrying the same non-empty QuotaScope may
// share quota evidence. Multi-model launchers never cross-pollute native single-account CLIs or
// distinct multi-model launchers/protocols (even when reading the same ~/.claude directory).
func (c *Component) launchersShareScope(ctx context.Context, machine, aLauncher string, aMulti bool, bLauncher string, bMulti bool) bool {
	if aLauncher == bLauncher {
		return true
	}
	if aMulti != bMulti {
		return false
	}
	if !aMulti {
		return true
	}
	if aLauncher == "" || bLauncher == "" {
		return false
	}
	ta := c.ResolveHealthTarget(ctx, machine, aLauncher)
	tb := c.ResolveHealthTarget(ctx, machine, bLauncher)
	return ta.channelKind == proto.ChannelManaged && tb.channelKind == proto.ChannelManaged &&
		ta.channel != "" && ta.channel == tb.channel && ta.protocol != "" && ta.protocol == tb.protocol
}

// QuotaRecoveredFor reports whether expanded health record h supersedes limit.
func (c *Component) QuotaRecoveredFor(ctx context.Context, h LauncherHealth, limit AccountQuotaLimit) bool {
	opt := c.recoveryOptForHealth(ctx, h, cmp.Or(limit.Launcher, limit.FallbackLauncher), limit.Model)
	return quotaRecoveredWith(h, limit.AccountQuotaKey, cmp.Or(limit.Launcher, limit.FallbackLauncher), limit.At, opt)
}

// QuotaRecoveredForSession reports whether an expanded health record h supersedes sess's usage-limit error.
func (c *Component) QuotaRecoveredForSession(ctx context.Context, h LauncherHealth, sess proto.Session, multiModel bool) bool {
	if sess.Archived || sess.IsDeleted() {
		return true
	}
	launcher := strings.TrimSpace(sess.Launcher)
	obsModel := sessionObservedModel(&sess)
	if sess.Agent == "agy" || proto.IsAgyAccountLauncher(launcher) {
		if h.Launcher != launcher {
			return false
		}
		sessScope := proto.AgyAccountScope(launcher, sess.QuotaScope())
		if h.earlierAgyAccountTurn(sessScope, sess.UpdatedAt) {
			return true // an earlier account's turn (#36260), whatever scope it carries now
		}
		if obsModel == "" {
			return false
		}
		if sessScope != "" && h.QuotaScope != "" && h.QuotaScope != sessScope {
			return false
		}
		ids := c.LauncherModelAliases(ctx, h.Machine, launcher, obsModel)
		for _, id := range ids {
			if succ, ok := h.ModelSucceededAt["model:"+strings.ToLower(id)]; ok && !sess.UpdatedAt.After(succ) {
				return true
			}
		}
		if succ, ok := h.ModelSucceededAt["model:"+obsModel]; ok && !sess.UpdatedAt.After(succ) {
			return true
		}
		return h.State == HealthOK && !sess.UpdatedAt.After(h.CheckedAt) && h.Model != "" &&
			modelsMatch(h.Model, obsModel, c.LauncherModelAliases(ctx, h.Machine, launcher, h.Model), ids)
	}
	if h.State != HealthOK {
		return false
	}
	m := sessionQuotaModel(&sess, multiModel)
	if m == "" && !multiModel {
		if match := usageLimitModel.FindStringSubmatch(sess.TurnError); len(match) == 2 {
			m = strings.ToLower(match[1])
		}
	}
	key := quotaKey(h.Machine, sess.QuotaScope(), launcher, m)
	opt := c.recoveryOptForHealth(ctx, h, launcher, m)
	if quotaRecoveredWith(h, key, launcher, sess.UpdatedAt, opt) {
		return true
	}
	if !multiModel && (m == "opus" || m == "sonnet" || m == "haiku") && h.Model != "" && len(limitFamiliesLeft([]string{m}, h.Model)) == 0 {
		key.Model = ""
		return quotaRecoveredWith(h, key, launcher, sess.UpdatedAt, opt)
	}
	return false
}

// LauncherModelAliases returns cached known spellings and tier aliases for model on (machine, launcher).
// It never performs a node RPC.
func (c *Component) LauncherModelAliases(ctx context.Context, machine, launcher, model string) []string {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	var out []string
	add := func(raw string) {
		id := cleanObservedModel(raw)
		if id == "" {
			return
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
		if base := cleanObservedModel(proto.TrimModelWindow(id)); base != "" && !slices.Contains(out, base) {
			out = append(out, base)
		}
	}
	matchesAny := func(id string) bool {
		return slices.ContainsFunc(out, func(cur string) bool { return proto.SameLauncherModel(id, cur) })
	}
	add(model)
	if launcher == "" {
		return out
	}
	if machine != "" {
		rows := c.cachedLauncherModelRows(ctx, machine, launcher)
		if len(rows) == 0 {
			if canon := c.host.Canonical(machine); canon != "" && canon != machine {
				rows = c.cachedLauncherModelRows(ctx, canon, launcher)
			}
		}
		for _, row := range rows {
			ids := make([]string, 0, 2+len(row.Aliases))
			ids = append(ids, row.ID, row.Resolved)
			ids = append(ids, row.Aliases...)
			if slices.ContainsFunc(ids, matchesAny) {
				for _, id := range ids {
					add(id)
				}
			}
		}
	}
	if l, ok := c.ManagedNamed(ctx, launcher); ok {
		for _, pair := range [][2]string{
			{"opus", l.OpusModel},
			{"sonnet", l.SonnetModel},
			{"haiku", l.HaikuModel},
			{"fable", l.FableModel},
		} {
			if pair[1] == "" {
				continue
			}
			if matchesAny(pair[0]) || matchesAny(pair[1]) {
				add(pair[0])
				add(pair[1])
			}
		}
	}
	return out
}

// DefaultLauncherModel returns the cached default model configured for (machine, launcher), or "".
// It never performs a node RPC.
func (c *Component) DefaultLauncherModel(ctx context.Context, machine, launcher string) string {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return ""
	}
	if machine != "" {
		rows := c.cachedLauncherModelRows(ctx, machine, launcher)
		if len(rows) == 0 {
			if canon := c.host.Canonical(machine); canon != "" && canon != machine {
				rows = c.cachedLauncherModelRows(ctx, canon, launcher)
			}
		}
		for _, row := range rows {
			if row.Default {
				if id := cmp.Or(strings.TrimSpace(row.Resolved), strings.TrimSpace(row.ID)); id != "" {
					return id
				}
			}
		}
	}
	if l, ok := c.ManagedNamed(ctx, launcher); ok {
		return strings.TrimSpace(l.Model)
	}
	return ""
}

// LauncherQuotaScope resolves the cached quota scope for (machine, launcher) from AGY profile
// syntax, the in-memory launcher list cache (without fetching), and the persisted rc-file snapshot.
func (c *Component) LauncherQuotaScope(ctx context.Context, machine, launcher string) string {
	launcher = strings.TrimSpace(launcher)
	if launcher == "" {
		return ""
	}
	if scope := proto.AgyAccountScope(launcher, ""); scope != "" {
		return scope
	}
	if machine == "" {
		return ""
	}
	machines := make([]string, 0, 2)
	if canon := c.host.Canonical(machine); canon != "" && canon != machine {
		machines = append(machines, canon)
	}
	machines = append(machines, machine)
	for _, m := range machines {
		var res MachineLauncherListing
		if c.models.LauncherLists.Peek(m, "", c.DeviceConnectedAt(m), &res) {
			for _, env := range res.Launchers {
				if l := proto.Launcher(env); l.Name == launcher && l.QuotaScope != "" {
					return l.QuotaScope
				}
			}
		}
	}
	if seen, _ := c.ZshrcLaunchersLastSeen(ctx); len(seen) > 0 {
		for _, m := range machines {
			if l, ok := launcherInSnapshot(seen, m, launcher); ok && l.QuotaScope != "" {
				return l.QuotaScope
			}
		}
	}
	return ""
}

// probeFallbackQuotaScope fills an empty QuotaScope on a passing ProbeLauncherHealth response.
// observedScope is only reused for managed channels; native and dynamic shell launchers never
// inherit a potentially stale prior account scope.
func (c *Component) probeFallbackQuotaScope(ctx context.Context, machine, launcher, observedScope string) string {
	if scope := proto.AgyAccountScope(strings.TrimSpace(launcher), ""); scope != "" {
		return scope
	}
	ctx = devicelist.WithCachedDevices(ctx) // the check that just passed read the inventory: no second hub round trip
	managed := c.ResolveHealthTarget(ctx, machine, launcher).channelKind == proto.ChannelManaged
	if machine != "" {
		if list, known := c.LaunchersHere(ctx, machine); known {
			if l, ok := launcherNamed(list, launcher); ok {
				if l.QuotaScope != "" {
					return l.QuotaScope
				}
				if managed {
					return observedScope
				}
				return ""
			}
		}
	}
	if scope := c.LauncherQuotaScope(ctx, machine, launcher); scope != "" {
		return scope
	}
	if managed {
		return observedScope
	}
	return ""
}

// ResolveHealthChannel returns an opaque canonical health-channel matching key (scoped by protocol
// for managed channels with a known wire protocol) and its channel kind for (machine, launcher).
func (c *Component) ResolveHealthChannel(ctx context.Context, machine, launcher string) (string, proto.ChannelKind) {
	target := c.ResolveHealthTarget(ctx, machine, launcher)
	ch := cmp.Or(target.channel, strings.TrimSpace(launcher))
	if target.channelKind == proto.ChannelManaged && ch != "" && target.protocol != "" {
		ch += "\x00" + string(target.protocol)
	}
	return ch, target.channelKind
}

// TierCandidatesFor returns the active catalog's reprojected ordered candidates for tier (cache-only).
func (c *Component) TierCandidatesFor(ctx context.Context, tier string) []TierCandidate {
	tier = strings.TrimSpace(tier)
	if tier == "" {
		return nil
	}
	p, _, err := c.executionTierCatalog(ctx)
	if err != nil || p == nil {
		return nil
	}
	own, ok := p.LookupTier(tier)
	if !ok {
		return nil
	}
	return c.ReprojectCandidates(ctx, p.Tiers[own].List())
}

func cleanObservedModel(raw string) string {
	m := strings.ToLower(strings.TrimSpace(raw))
	if m == "" || (strings.HasPrefix(m, "<") && strings.HasSuffix(m, ">")) {
		return ""
	}
	return m
}

func sessionObservedModel(s *proto.Session) string {
	if s == nil {
		return ""
	}
	if m := cleanObservedModel(s.Model); m != "" {
		return m
	}
	if s.RequestedModel != nil {
		return cleanObservedModel(*s.RequestedModel)
	}
	return ""
}

func sessionQuotaModel(s *proto.Session, multiModel bool) string {
	if s == nil {
		return ""
	}
	if assistantwire.GatewayQuotaText(s.TurnError) || (multiModel && !assistantwire.NativeAccountUsageLimitText(s.TurnError)) {
		return sessionObservedModel(s)
	}
	return ""
}

func matchesModelAliases(candidate, model string, aliases []string) bool {
	if proto.SameLauncherModel(candidate, model) {
		return true
	}
	return slices.ContainsFunc(aliases, func(a string) bool { return proto.SameLauncherModel(candidate, a) })
}

func modelsMatch(probeModel, limitModel string, probeAliases, limitAliases []string) bool {
	if proto.SameLauncherModel(probeModel, limitModel) {
		return true
	}
	if slices.ContainsFunc(probeAliases, func(a string) bool { return proto.SameLauncherModel(a, limitModel) }) {
		return true
	}
	if slices.ContainsFunc(limitAliases, func(b string) bool { return proto.SameLauncherModel(probeModel, b) }) {
		return true
	}
	for _, a := range probeAliases {
		for _, b := range limitAliases {
			if proto.SameLauncherModel(a, b) {
				return true
			}
		}
	}
	return false
}

func healthMatchesModel(h LauncherHealth, model string, aliases []string) bool {
	if h.Model != "" && matchesModelAliases(h.Model, model, aliases) {
		return true
	}
	for _, lm := range h.LimitFamilies() {
		if id, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(lm)), "model:"); ok && matchesModelAliases(id, model, aliases) {
			return true
		}
	}
	return false
}

func multiModelUsageIgnored(multiModel bool, h LauncherHealth, model string, aliases []string) bool {
	if !multiModel || h.Kind != ErrKindUsageLimit || assistantwire.NativeAccountUsageLimitText(h.Error) {
		return false
	}
	if model == "" {
		return true
	}
	return !healthMatchesModel(h, model, aliases)
}

func quotaRecoveredWith(h LauncherHealth, key AccountQuotaKey, launcher string, at time.Time, opt quotaRecoveryOpt) bool {
	if h.State != HealthOK || at.After(h.CheckedAt) {
		return false
	}
	if key.Model != "" && !modelsMatch(h.Model, key.Model, opt.probeAliases, opt.limitAliases) {
		return false
	}
	managed := h.ChannelKind == proto.ChannelManaged || len(opt.channelAliases) > 0
	if h.Launcher != launcher {
		if !(managed && opt.channelAliases[launcher] && (opt.channelAliases[h.Launcher] || h.Launcher == "")) {
			return false
		}
	}
	scope := h.QuotaScope
	if managed && len(h.Endpoints) > 1 {
		scope = ""
	}
	return scope == key.Scope || (opt.allowEmptyScope && (scope == "" || key.Scope == ""))
}

// pruneRecoveredQuotaLimitsLocked drops expired limits and entries for machine superseded by h (b.Mu held).
func pruneRecoveredQuotaLimitsLocked(b *healthBook, h LauncherHealth, machine string, now time.Time, allowShared bool, opt quotaRecoveryOpt) bool {
	if len(b.QuotaLimits) == 0 {
		return false
	}
	before := len(b.QuotaLimits)
	maps.DeleteFunc(b.QuotaLimits, func(key AccountQuotaKey, limit AccountQuotaLimit) bool {
		if !limit.Reset.After(now) {
			return true
		}
		if key.Machine != machine {
			return false
		}
		if key.Model == "" && !allowShared {
			return false
		}
		return quotaRecoveredWith(h, key, cmp.Or(limit.Launcher, limit.FallbackLauncher), limit.At, opt)
	})
	return len(b.QuotaLimits) != before
}
