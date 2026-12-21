package models

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (c *Component) AgyProfiles(ctx context.Context, machine string) assistantwire.AgyProfiles {
	if devices := c.host.DeviceLayer(); devices != nil {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if raw, err := devices.CallNode(ctx, machine, assistantwire.AgyProfilesListRPC, nil); err == nil {
			var profiles assistantwire.AgyProfiles
			if json.Unmarshal(raw, &profiles) == nil && (profiles.PoolMode == assistantwire.AgyPoolExplicit || profiles.PoolMode.CrossAccount()) {
				return profiles
			}
		}
	}
	return assistantwire.AgyProfiles{}
}

func (c *Component) LimitFallbackOrder(ctx context.Context, current ConversationExecution, configured []string, isQuota, auto bool, limit int, launchers func(context.Context) ([]proto.Launcher, error)) []string {
	stored := c.StoredLaunchers(ctx)
	managed := managedLaunchersOf(stored)
	configured = fallback.ExpandLimitSuffix(managed, current.Launcher, configured)
	if proto.IsAgyAccountLauncher(current.Launcher) {
		profiles := c.AgyProfiles(ctx, current.Machine)
		if profiles.PoolMode == "" || !auto || current.Launcher != "agy" || slices.ContainsFunc(profiles.Profiles, func(profile assistantwire.AgyProfileView) bool {
			return profile.ID != "" || strings.HasPrefix(profile.Launcher, "agy@")
		}) {
			return c.agyLimitFallbackOrder(ctx, current, profiles, configured, isQuota)
		}
	}
	if !auto {
		return configured
	}
	available, _ := launchers(ctx)
	available = slices.DeleteFunc(slices.Clone(available), func(launcher proto.Launcher) bool {
		return strings.HasPrefix(launcher.Name, "agy@")
	})
	autoOrder := fallback.LimitFallbackOrder(available, current.Launcher, limit)
	chainSuffix, chainEarlier := c.activeFallbackSplit(ctx, stored, managed, current.Launcher)
	if len(chainSuffix) == 0 && len(chainEarlier) == 0 {
		return autoOrder
	}
	var out []string
	for _, ln := range chainSuffix {
		if slices.ContainsFunc(available, func(l proto.Launcher) bool { return l.Name == ln }) && !slices.Contains(out, ln) {
			out = append(out, ln)
		}
	}
	for _, ln := range autoOrder {
		if !slices.Contains(chainEarlier, ln) && !slices.Contains(out, ln) {
			out = append(out, ln)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (c *Component) agyLimitFallbackOrder(ctx context.Context, current ConversationExecution, profiles assistantwire.AgyProfiles, configured []string, isQuota bool) []string {
	var choices, other []string
	for _, name := range configured {
		if !proto.IsAgyAccountLauncher(name) {
			other = append(other, name)
		} else if name != current.Launcher {
			choices = append(choices, name)
		}
	}
	if profiles.PoolMode == "" {
		return other
	}
	automatic := profiles.PoolMode.CrossAccount() && isQuota
	if automatic {
		for _, profile := range profiles.Profiles {
			if profile.Launcher != current.Launcher && !slices.Contains(choices, profile.Launcher) {
				choices = append(choices, profile.Launcher)
			}
		}
	}
	if len(choices) == 0 {
		return other
	}
	for _, profile := range profiles.Profiles {
		if profile.Launcher == current.Launcher && profile.DuplicateOf != "" {
			choices = slices.DeleteFunc(choices, func(name string) bool { return name == profile.DuplicateOf })
			break
		}
	}
	eligible := c.RankAgyAccounts(ctx, current.Machine, current.Model, profiles, choices)
	if !automatic {
		return slices.DeleteFunc(slices.Clone(configured), func(name string) bool {
			return proto.IsAgyAccountLauncher(name) && !slices.Contains(eligible, name)
		})
	}
	return append(eligible, other...)
}

// LimitFallbackStillAllowed rechecks the saved choice without substituting a
// newly eligible account. An unavailable profile list leaves the switch queued.
func (c *Component) LimitFallbackStillAllowed(ctx context.Context, current, target ConversationExecution, row proto.Session) (allowed, known bool) {
	if target.Machine != current.Machine {
		return false, true
	}
	settings := c.host.Settings(ctx)
	rawConfigured := CleanLimitFallbacks(settings.limitFallbacks)
	if !settings.automaticLimitFallbacks && len(rawConfigured) == 0 {
		if !proto.IsAgyAccountLauncher(current.Launcher) || !proto.IsAgyAccountLauncher(target.Launcher) {
			return false, true
		}
	}
	stored := c.StoredLaunchers(ctx)
	managed := managedLaunchersOf(stored)
	configured := fallback.ExpandLimitSuffix(managed, current.Launcher, rawConfigured)
	if !proto.IsAgyAccountLauncher(current.Launcher) || !proto.IsAgyAccountLauncher(target.Launcher) {
		if settings.automaticLimitFallbacks {
			_, earlier := c.activeFallbackSplit(ctx, stored, managed, current.Launcher)
			return !slices.Contains(earlier, target.Launcher), true
		}
		return slices.Contains(configured, target.Launcher), true
	}
	profiles := c.AgyProfiles(ctx, current.Machine)
	if profiles.PoolMode == "" {
		return false, false
	}
	quota := c.host.LimitOfTurn(row).TurnErrorKind == proto.TurnErrorUsageLimit
	return slices.Contains(c.agyLimitFallbackOrder(ctx, current, profiles, configured, quota), target.Launcher), true
}

// FallbackHasLauncher reports whether name is a managed kind: "fallback" provider expanding to at least
// one concrete launcher present in ls.
func (c *Component) FallbackHasLauncher(ctx context.Context, name string, ls []proto.Launcher) bool {
	stored := c.StoredLaunchers(ctx)
	if !slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name && l.Kind == proto.KindFallback }) {
		return false
	}
	for _, ln := range fallback.ExpandLauncherNames(managedLaunchersOf(stored), []string{name}) {
		if slices.ContainsFunc(ls, func(l proto.Launcher) bool { return l.Name == ln }) {
			return true
		}
	}
	return false
}

func (c *Component) activeFallbackSplit(ctx context.Context, stored []StoredLauncher, managed []proto.ManagedLauncher, currentLauncher string) (suffix, earlier []string) {
	for _, pid := range []string{PurposeMain, "assistant"} {
		b, err := c.ResolveModel(ctx, pid)
		if err != nil {
			continue
		}
		name, ok := strings.CutPrefix(b.Provider, "launcher.")
		if !ok || !slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name && l.Kind == proto.KindFallback }) {
			continue
		}
		s, e := fallback.ChainSplit(managed, name, currentLauncher)
		for _, ln := range s {
			if !slices.Contains(suffix, ln) {
				suffix = append(suffix, ln)
			}
		}
		for _, ln := range e {
			if !slices.Contains(earlier, ln) {
				earlier = append(earlier, ln)
			}
		}
	}
	return suffix, earlier
}

// agyLowWaterUsed is the used share, in percent, at which an Antigravity account counts as running low: 10% or less
// of a window that applies to the model is left. Pace headroom alone cannot tell such an account from a healthy one
// that is merely ahead of its pace (both have H = 0), so a low account could win on fewer active sessions or a higher
// priority and take a long task it cannot finish.
const agyLowWaterUsed = 90.0

type agyAccountRank struct {
	launcher string
	headroom candidateHeadroom
	// low: the account's reading says it runs low (agyLowWater); used is that reading's most-used window.
	low      bool
	used     float64
	active   int
	priority int
}

// compareAgyAccounts orders the accounts a cross-account pool may pick: accounts that are not running low first
// (known headroom, then unknown), and low accounts last, the one with the most left first. A low account stays
// eligible: when every account runs low the pool still picks the best of them.
func compareAgyAccounts(a, b agyAccountRank) int {
	if a.low != b.low {
		if b.low {
			return -1
		}
		return 1
	}
	if a.low {
		if c := cmp.Compare(a.used, b.used); c != 0 {
			return c
		}
	}
	if a.headroom.Known != b.headroom.Known {
		if a.headroom.Known {
			return -1
		}
		return 1
	}
	return cmp.Or(cmp.Compare(b.headroom.H, a.headroom.H), cmp.Compare(a.active, b.active), cmp.Compare(a.priority, b.priority))
}

// agyLowWater reports whether one launcher's machine-local Antigravity readings run low for model at now, and the
// used percent that says so. For every fresh account it takes the most-used window that applies to model (its model
// group's 5-hour or weekly window) and is still current; the launcher runs low when each such account is at
// agyLowWaterUsed or more. A stale reading, or a window already past its reset, says nothing.
func agyLowWater(accounts []proto.UsageAccount, model string, now time.Time) (used float64, low bool) {
	read := false
	for _, a := range accounts {
		if canonicalHeadroomProvider(a.Provider) != "antigravity" || accountStale(a, now) {
			continue
		}
		most, ok := 0.0, false
		for _, w := range a.Windows {
			if !accountWindowForModel(a, w, model) {
				continue
			}
			if _, _, current := windowHeadroomFor(w, now, CandidatePolicyPace); !current {
				continue
			}
			most, ok = max(most, w.UsedPercent), true
		}
		if !ok {
			continue
		}
		if !read || most < used {
			used = most
		}
		read = true
	}
	return used, read && used >= agyLowWaterUsed
}

func (c *Component) RankAgyAccounts(ctx context.Context, machine, model string, profiles assistantwire.AgyProfiles, allowed []string) []string {
	devices := c.host.DeviceLayer()
	if devices == nil || len(allowed) == 0 {
		return nil
	}
	active := make(map[string]int)
	sessions, _ := c.host.NodeSessionsWhere(machine, proto.ActiveAgySession)
	for _, session := range sessions {
		active[session.Launcher]++
	}
	accounts := devices.UsageAccounts(ctx)
	now := time.Now()
	var ranked []agyAccountRank
	for _, profile := range profiles.Profiles {
		name := profile.Launcher
		priority := slices.Index(allowed, name)
		if !proto.IsAgyAccountLauncher(name) || priority < 0 ||
			profile.Enabled != proto.BoolTrue || profile.SignedIn != proto.BoolTrue || profile.DuplicateOf != "" {
			continue
		}
		target := proto.Launcher{Name: name, Agent: "agy", QuotaScope: proto.AgyAccountScope(name, "")}
		if _, bad := c.CandidateLauncherHealth(ctx, machine, name, target.QuotaScope); bad {
			continue
		}
		if _, cooling := c.AgyRunCooling(machine, name, model, now); cooling {
			continue
		}
		if model != "" {
			if _, cooling := c.ModelCapacityCooldown(ctx, machine, name, target.QuotaScope, model, now); cooling {
				continue
			}
			if _, limited := c.ModelQuotaUnavailable(ctx, machine, name, model); limited {
				continue
			}
			if !c.LauncherModelSet(ctx, machine, name)[model] {
				if _, offered := c.ResolveLauncherModel(ctx, machine, name, model); !offered {
					continue
				}
			}
		} else if c.AgyDefaultModelExhausted(ctx, machine, name, "agy") {
			continue
		}
		local, _ := c.machineLocalAccounts(ctx, accounts, machine, "antigravity", target)
		headroom := headroomOfFor(local, "antigravity", model, now, CandidatePolicyPace)
		if !headroom.exhaustedUntil.IsZero() {
			continue
		}
		used, low := agyLowWater(local, model, now)
		ranked = append(ranked, agyAccountRank{launcher: name, headroom: headroom, low: low, used: used, active: active[name], priority: priority})
	}
	slices.SortFunc(ranked, compareAgyAccounts)
	out := make([]string, 0, len(ranked))
	for _, candidate := range ranked {
		out = append(out, candidate.launcher)
	}
	return out
}

func agyAccountFromDraft(draft assistantwire.LaunchDraftInput, launcher string) string {
	if draft.Runtime != "" && draft.Runtime != "agy" {
		return ""
	}
	if draft.Channel == "" {
		return launcher
	}
	if draft.Channel == proto.NativeChannel("agy") && (launcher == "" || launcher == "agy") {
		return "agy"
	}
	if name, ok := proto.ShellChannelLauncher(draft.Channel); ok && (launcher == "" || launcher == name) {
		return name
	}
	return ""
}

func (c *Component) pooledAgyLauncher(ctx context.Context, machine, launcher, model string) (string, string) {
	if !proto.IsAgyAccountLauncher(launcher) {
		return "", ""
	}
	profiles := c.AgyProfiles(ctx, machine)
	if profiles.PoolMode != assistantwire.AgyPoolPooled || len(profiles.Profiles) < 2 {
		return "", ""
	}
	if model == "" {
		rows, err := c.LauncherModelRows(ctx, machine, launcher, false)
		if err != nil {
			return "", ""
		}
		for _, row := range rows.Models {
			if row.Default {
				model = row.ID
				break
			}
		}
	}
	if strings.TrimSpace(model) == "" {
		return "", ""
	}
	choices := make([]string, 0, len(profiles.Profiles))
	for _, profile := range profiles.Profiles {
		choices = append(choices, profile.Launcher)
	}
	if ranked := c.RankAgyAccounts(ctx, machine, model, profiles, choices); len(ranked) > 0 && ranked[0] != launcher {
		return ranked[0], model
	}
	return "", ""
}
