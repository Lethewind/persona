package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// PreflightInboxAgent validates a new-Agent Inbox suggestion's tier and, when readonly is requested
// (or the chosen tier/role enforces read-only), verifies read-only launch compatibility on the target
// computer using the same ResolveLaunch pipeline as owner-confirmed agent_start. Unknown/offline
// targets and non-read-only transient failures fail open so suggestions are never falsely blocked
// before confirmation.
func (c *Component) PreflightInboxAgent(ctx context.Context, machine, tier, model string, readonly bool, callerSpace, directionID string) (resolvedTier string, err error) {
	tier = strings.TrimSpace(tier)
	model = strings.TrimSpace(model)
	rolesEnabled := c.collaborationRolesEnabled(ctx)
	var target assistantwire.Device
	var hasTarget bool
	if targetName := cmp.Or(strings.TrimSpace(machine), c.host.Settings(ctx).machineID); targetName != "" {
		target, hasTarget = c.host.MachineByName(ctx, targetName)
	}
	roleReadonly := false
	if tier != "" {
		pick, pickErr := c.PickTierCandidate(ctx, tier, TierFacts{
			Machine: target.ID, Model: model, TaskDispatch: rolesEnabled,
		})
		if pickErr != nil {
			return "", pickErr
		}
		resolvedTier = pick.Name
		roleReadonly = pick.Name != "" && pick.Tier.Readonly
	}
	if !readonly && !roleReadonly {
		return resolvedTier, nil
	}
	if !hasTarget || !(target.Online || target.Reachable || target.Kind == "local") {
		return resolvedTier, nil
	}
	effHost := AgentStartHost(target, "")
	lctx, cancel := context.WithTimeout(WithLauncherStartRead(ctx), c.host.AgentStartListTimeout())
	res, listErr := c.machineLauncherListing(lctx, target.ID, effHost)
	list, hostRuntime := c.MachineLaunchersFrom(lctx, target.ID, res, true)
	cancel()
	if listErr != nil || (effHost != "" && !hostRuntime) {
		return resolvedTier, nil
	}
	liveKnown := res.Launchers != nil && (hostRuntime || slices.ContainsFunc(list, func(l proto.Launcher) bool {
		src := compat.Source(l.Source)
		return src != "persona" && src != "builtin"
	}))
	if !liveKnown {
		return resolvedTier, nil
	}
	list = c.launchersWithinScope(ctx, target.ID, list)
	for _, ov := range c.host.Hello(ctx).Models.Launchers[target.ID] {
		if ov.Name != "" && !proto.IsExternalLauncher(ov.Name) && ov.Source != proto.ExternalLauncherSource &&
			!slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == ov.Name }) {
			list = append(list, ov.Launcher)
		}
	}

	_, pick, resolveErr := c.resolveLaunchCandidates(ctx, LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine:    target.ID,
			Preset:     resolvedTier,
			Model:      model,
			Capability: "readonly",
		},
		DraftFn:            launchadapt.DraftFromAgentStart,
		EntryPoint:         "agent_start",
		DescribePreset:     true,
		TaskDispatch:       rolesEnabled,
		Space:              strings.TrimSpace(callerSpace),
		DirectionID:        strings.TrimSpace(directionID),
		Target:             &target,
		FailClosedReadonly: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if resolveErr == nil {
		return resolvedTier, nil
	}

	excludeTier := resolvedTier
	if excludeTier == "" && pick != nil {
		excludeTier = pick.Name
	}
	machineLabel := textfmt.FirstNonEmpty(target.Name, target.ID)
	var re *rpc.Error
	if IsReadonlyRefusal(resolveErr) && errors.As(resolveErr, &re) {
		var payload struct {
			Launcher  string `json:"launcher"`
			Launchers string `json:"launchers"`
		}
		if len(re.Data) > 0 {
			_ = json.Unmarshal(re.Data, &payload)
		}
		badLauncher := strings.TrimSpace(payload.Launcher)
		altLaunchers := strings.TrimSpace(payload.Launchers)
		if altLaunchers == "—" {
			altLaunchers = ""
		}
		compatTiers := c.compatibleReadonlyTiers(ctx, target, rolesEnabled, excludeTier, list, hostRuntime, liveKnown)
		return "", formatInboxReadonlyRefusal(machineLabel, resolvedTier, model, badLauncher, altLaunchers, readonly, compatTiers)
	}

	var lre *assistantwire.LaunchRefusalError
	if model != "" && errors.As(resolveErr, &lre) &&
		(lre.Code == assistantwire.LaunchFailModelNotFound || lre.Code == assistantwire.LaunchFailModelAmbiguous) {
		compatTiers := c.compatibleReadonlyTiers(ctx, target, rolesEnabled, excludeTier, list, hostRuntime, liveKnown)
		return "", formatInboxReadonlyModelRefusal(machineLabel, resolvedTier, model, lre, readonly, compatTiers)
	}

	return resolvedTier, nil
}

func runtimeEnforcesReadonly(rt string) bool {
	rt = strings.TrimSpace(rt)
	return rt != "" && rt != "agy" && (rt == "cursor" || (!proto.IsWorkAgentType(rt) && !proto.IsNoModeAgentType(rt)))
}

func (c *Component) compatibleReadonlyTiers(ctx context.Context, target assistantwire.Device, rolesEnabled bool, excludeTier string, liveList []proto.Launcher, hostRuntime, liveKnown bool) []string {
	profile, err := c.ActiveTiers(ctx)
	if err != nil || profile == nil || len(profile.Tiers) == 0 {
		return nil
	}
	decl := c.ExecDeclOf(ctx, true, "", []assistantwire.Device{target})
	liveByName := make(map[string]proto.Launcher, len(liveList))
	for _, l := range liveList {
		liveByName[l.Name] = l
	}
	apiOnly := map[string]bool{}
	for _, sl := range c.StoredLaunchers(ctx) {
		if sl.Kind == "api" && !MessagesAPI(sl.API) {
			apiOnly[sl.Name] = true
		}
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(profile.Tiers)) {
		if name == excludeTier || (rolesEnabled && name == SuperviseRole) {
			continue
		}
		tier := profile.Tiers[name]
		if companionHost(tier.StartHost()) || (tier.Readonly && !readonlyPermissionMode(tier.PermissionMode)) {
			continue
		}
		for _, cand := range c.ReprojectCandidates(ctx, tier.List()) {
			launcher := strings.TrimSpace(cand.Launcher)
			if launcher == "" || proto.IsExternalLauncher(launcher) || apiOnly[launcher] ||
				c.desktopAppProvider(ctx, LauncherProvider(launcher)) || c.LauncherScopeErr(ctx, target.ID, launcher) != nil {
				continue
			}
			l, inLive := liveByName[launcher]
			alias, hasAlias := decl.Alias(launcher)
			var rt, ch string
			if liveKnown {
				if !inLive {
					continue
				}
				rt = snapshotRuntime(l)
				ch, _ = snapshotChannel(l, rt)
				if l.Source == "persona" && hasAlias {
					ch = alias.Spec.Channel
				}
			} else if hasAlias {
				rt, ch = alias.Spec.Runtime, alias.Spec.Channel
			} else {
				rt = c.launcherKindOn(ctx, target.ID, launcher)
			}
			if rt == "codex" && ((inLive && l.ReadonlyUnsupported) || slices.Contains(decl.readonlyUnsupported[target.ID], launcher)) {
				continue
			}
			agyEnforced := rt == "agy" && inLive && l.EnforceReadonly && !proto.IsEngineHost(tier.StartHost()) &&
				!slices.Contains(decl.readonlyUnsupported[target.ID], launcher)
			if !hostRuntime && !runtimeEnforcesReadonly(rt) && !agyEnforced {
				continue
			}
			if hostRuntime && strings.TrimSpace(rt) == "" {
				continue
			}
			if ch != "" {
				if decl.channelNotLoggedIn[target.ID][ch] ||
					slices.Contains(decl.unhealthyPairs[target.ID], [2]string{rt, ch}) {
					continue
				}
			}
			out = append(out, fmt.Sprintf("%s (%s)", name, launcher))
			break
		}
	}
	return out
}

func formatInboxReadonlyRefusal(machine, tier, model, badLauncher, altLaunchers string, explicitReadonly bool, compatTiers []string) error {
	var subject string
	switch {
	case tier != "" && badLauncher != "":
		subject = fmt.Sprintf("tier %q resolves to launcher %q, which cannot enforce read-only mode", tier, badLauncher)
	case tier != "":
		subject = fmt.Sprintf("tier %q cannot enforce read-only mode", tier)
	case model != "" && badLauncher != "":
		subject = fmt.Sprintf("the default Agent launcher %q for model %q cannot enforce read-only mode", badLauncher, model)
	case badLauncher != "":
		subject = fmt.Sprintf("the default Agent launcher %q cannot enforce read-only mode", badLauncher)
	default:
		subject = "the default Agent launcher cannot enforce read-only mode"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "cannot start a read-only Agent on %s: %s.", machine, subject)
	if len(compatTiers) > 0 {
		fmt.Fprintf(&b, " Compatible read-only tiers on %s: %s.", machine, strings.Join(compatTiers, ", "))
	}
	if altLaunchers != "" {
		fmt.Fprintf(&b, " Compatible read-only launchers on %s: %s.", machine, altLaunchers)
	}
	switch {
	case !explicitReadonly && len(compatTiers) > 0:
		b.WriteString(` Retry inbox_suggest with a compatible read-only tier or a writable tier, choose another machine, or use kind "handoff".`)
	case !explicitReadonly:
		b.WriteString(` Retry inbox_suggest with a writable tier, omit tier, choose another machine with a read-only launcher, or use kind "handoff".`)
	case len(compatTiers) > 0 && tier != "" && altLaunchers != "":
		b.WriteString(` Retry inbox_suggest with a compatible tier (or omit tier if the default routes to a read-only launcher), omit readonly to start a writable Agent, choose another machine, or use kind "handoff".`)
	case len(compatTiers) > 0:
		b.WriteString(` Retry inbox_suggest with a compatible tier, omit readonly to start a writable Agent, choose another machine, or use kind "handoff".`)
	case tier != "" && altLaunchers != "":
		b.WriteString(` Retry inbox_suggest without tier so the default can route to a read-only launcher, omit readonly to start a writable Agent, choose another machine, or use kind "handoff".`)
	default:
		b.WriteString(` Omit readonly to start a writable Agent, choose another machine with a read-only launcher, or use kind "handoff".`)
	}
	return errors.New(b.String())
}

func formatInboxReadonlyModelRefusal(machine, tier, model string, lre *assistantwire.LaunchRefusalError, explicitReadonly bool, compatTiers []string) error {
	reason := "is not available on the read-only launcher"
	if lre.Code == assistantwire.LaunchFailModelAmbiguous {
		reason = "is ambiguous on the read-only launcher"
	}
	var b strings.Builder
	if tier != "" {
		fmt.Fprintf(&b, "cannot start a read-only Agent on %s with tier %q: model %q %s.", machine, tier, model, reason)
	} else {
		fmt.Fprintf(&b, "cannot start a read-only Agent on %s: model %q %s.", machine, model, reason)
	}
	if len(lre.Available) > 0 {
		shown := lre.Available
		if len(shown) > 6 {
			shown = shown[:6]
		}
		fmt.Fprintf(&b, " Available models: %s.", strings.Join(shown, ", "))
	}
	if len(compatTiers) > 0 {
		fmt.Fprintf(&b, " Compatible read-only tiers on %s: %s.", machine, strings.Join(compatTiers, ", "))
	}
	if explicitReadonly {
		b.WriteString(` Retry inbox_suggest with a supported model or compatible tier, omit model or readonly, choose another machine, or use kind "handoff".`)
	} else {
		b.WriteString(` Retry inbox_suggest with a supported model or another tier, omit model, choose another machine, or use kind "handoff".`)
	}
	return errors.New(b.String())
}
