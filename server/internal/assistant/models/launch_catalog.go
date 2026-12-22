package models

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (d ExecDecl) launchFacts() (launch.LaunchFacts, bool) {
	built, fail := kitoutcome.Unpack(launchadapt.BuildLaunchFacts(d.factsSnapshot("")))
	return built, fail == nil
}

// factsSnapshot is the declarations as the launch resolver takes them. asked is the launcher the start names ("" for
// none, and for a catalog view): on the pair it runs, Claude Code's tier aliases mean what that launcher says.
func (d ExecDecl) factsSnapshot(asked string, allowDefer ...func(string) bool) assistantwire.LaunchFactsSnapshot {
	var deferFn func(string) bool
	if len(allowDefer) > 0 {
		deferFn = allowDefer[0]
	}
	return d.factsSnapshotWithDefer(asked, deferFn)
}

func (d ExecDecl) factsSnapshotWithDefer(asked string, allowDefer func(string) bool) assistantwire.LaunchFactsSnapshot {
	snap := assistantwire.LaunchFactsSnapshot{
		ReadonlyUnsupported: d.readonlyUnsupported,
		ReadonlyEnforced:    d.enforcedReadonlyRuntimes,
	}
	for _, name := range slices.Sorted(maps.Keys(d.Runtimes)) {
		snap.Runtimes = append(snap.Runtimes, d.Runtimes[name])
	}
	for _, name := range slices.Sorted(maps.Keys(d.Channels)) {
		ch := d.Channels[name]
		if base, ok := d.unhydratedChannels[name]; ok {
			ch = base
		}
		snap.Channels = append(snap.Channels, ch)
	}
	for _, a := range d.Aliases {
		snap.Aliases = append(snap.Aliases, proto.LauncherAlias{Launcher: a.Name, Spec: a.Spec})
	}
	pairs := d.pairs()
	for _, id := range slices.Sorted(maps.Keys(d.Machines)) {
		mr := d.Machines[id]
		snap.Machines = append(snap.Machines, mr)
		for chName, notLogged := range d.channelNotLoggedIn[id] {
			if notLogged {
				snap.NotLoggedIn = append(snap.NotLoggedIn, assistantwire.LaunchMachineFlagInput{Machine: id, Channel: chName})
			}
		}
		for i, up := range d.unhealthyPairs[id] {
			kind := ""
			if i < len(d.unhealthyPairKinds[id]) {
				kind = d.unhealthyPairKinds[id][i]
			}
			snap.Unhealthy = append(snap.Unhealthy, assistantwire.LaunchMachineFlagInput{
				Machine: id, Runtime: up[0], Channel: up[1], Deferrable: allowDefer != nil && allowDefer(kind),
			})
		}
		if !mr.Online {
			continue
		}
		for _, p := range pairs {
			if d.Judge(proto.ExecutionSpec{Runtime: p.runtime, Channel: p.channel}, id).Blocked() {
				continue
			}
			ch, rc := d.channelOn(p.channel, id), d.Runtimes[p.runtime]
			sup := proto.ChannelSupply{Name: ch.Name, DisplayName: ch.DisplayName, Kind: ch.Kind, Runtime: ch.Runtime, Endpoints: ch.Endpoints, ModelPolicy: ch.ModelPolicy}
			var rows []proto.AgentModel
			if p.runtime == "agy" {
				launcher := d.launcherFor(p.runtime, p.channel)
				if a, ok := d.Alias(asked); ok && a.Spec.Runtime == p.runtime && a.Spec.Channel == p.channel {
					launcher = asked
				}
				rows = d.agyCatalogs[execModelScope{machine: id, launcher: launcher}]
			}
			groups := proto.CatalogVariantGroups(rows)
			for _, cm := range ch.Models {
				if len(cm.Efforts) == 0 && (cm.EffortWire == nil || cm.EffortWire.Via != proto.EffortNone) {
					cm.Efforts = d.catalogEfforts(p.runtime, cm.Canonical)
				}
				edge := proto.ChannelEdge{Tier: proto.EdgeNative}
				if ch.Kind == proto.ChannelManaged {
					if e, ok := bestEdge(rc, ch, cm); ok {
						if len(cm.Edges) == 0 && len(rc.Families) > 0 && e.Tier.Rank() < proto.EdgeBridgedExperimental.Rank() {
							if fam := proto.ModelFamily(cm, cm.Canonical); fam != "" && !slices.Contains(rc.Families, fam) {
								e.Tier = proto.EdgeBridgedExperimental
							}
						}
						edge = proto.ChannelEdge{Tier: e.Tier, WireModel: e.WireModel, EffortVia: e.EffortVia}
					}
				}
				if len(groups) > 0 {
					id := cmp.Or(edge.WireModel, cm.Canonical)
					match := proto.ResolveCatalogModelEffort(rows, id, "", proto.CatalogResolveOptions{AllowDefaultEffort: true})
					if match.Folded {
						base, _, _ := proto.SplitModelEffortSuffix(proto.TrimModelWindow(match.ConcreteModel))
						cm.EffortWire = &proto.EffortWire{Via: proto.EffortModelSuffix, Map: groups[strings.ToLower(base)]}
						cm.Efforts, cm.DefaultEffort = match.SupportedEfforts, match.EffectiveEffort
					}
				}
				cm.Edges = []proto.ChannelEdge{edge}
				sup.Models = append(sup.Models, cm)
			}
			pinned, own := d.tierAliasesOn(id, p, asked, sup.Models)
			snap.PairCatalogs = append(snap.PairCatalogs, assistantwire.LaunchPairCatalogInput{
				Machine: id, Runtime: p.runtime, Channel: p.channel, Supply: sup,
				Known:        len(sup.Models) > 0 || proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) == proto.ModelPolicyFixed,
				ModelAliases: pinned, RuntimeAliases: own,
			})
		}
	}
	return snap
}

func (d ExecDecl) catalogView(machine string, lang i18n.Lang) []assistantwire.LaunchCatalogMachine {
	facts, ok := d.launchFacts()
	if !ok {
		return []assistantwire.LaunchCatalogMachine{}
	}
	return launchadapt.LocalizeCatalog(launchadapt.WireCatalog(launchadapt.ProjectCatalog(facts, machine)), string(lang))
}

func (d ExecDecl) executionCatalog(machine string, lang i18n.Lang) proto.ExecutionCatalog {
	out := d.catalog(machine)
	// Assistant offers Antigravity through its launcher catalog. A synthetic
	// passthrough provider would expose every gateway recommendation as runnable.
	if d.purpose == "assistant" {
		for i := range out.Channels {
			ch := &out.Channels[i]
			if ch.Kind == proto.ChannelManaged && proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) == proto.ModelPolicyPassthrough && slices.Contains(ch.Runtimes, "agy") {
				ch.Runtimes = slices.DeleteFunc(slices.Clone(ch.Runtimes), func(r string) bool { return r == "agy" })
			}
		}
	}
	if machine != "" {
		out.Verdicts = d.Verdicts(machine, lang)
	}
	_ = d.catalogView(machine, lang)
	return out
}

func (c *Component) LaunchCatalog(ctx context.Context, machine string) []assistantwire.LaunchCatalogMachine {
	return c.ExecDecl(ctx).catalogView(strings.TrimSpace(machine), c.host.Lang(ctx))
}

func FormatLaunchRefusalFromCatalog(catalog []assistantwire.LaunchCatalogMachine, machine, runtime, channel string, lang i18n.Lang) string {
	return launchadapt.FormatRefusalFromCatalog(catalog, machine, runtime, channel, string(lang)).Text
}

func FormatLaunchFailure(f launch.Fail, lang i18n.Lang, reqArgs ...string) error {
	if f == nil {
		return nil
	}
	asked, rawModel := "", ""
	if len(reqArgs) > 0 {
		asked = reqArgs[0]
	}
	if len(reqArgs) > 1 {
		rawModel = reqArgs[1]
	}
	return formatLaunchFailure(f, lang, asked, rawModel, nil, assistantwire.LaunchFailureContext{})
}

// planCapableLauncherNames lists this computer's Claude Code and Codex launchers in a stable order for the
// plan-unsupported refusal. Desktop/app-only entries are excluded because their plan phase is not controllable here.
func planCapableLauncherNames(list []proto.Launcher) string {
	var names []string
	for _, l := range list {
		agent := cmp.Or(l.Agent, "claude")
		if (agent != "claude" && agent != "codex") || l.Source == "claude_desktop" || l.Source == "codex_app" {
			continue
		}
		names = append(names, l.Name)
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if len(names) > 6 {
		names = names[:6]
	}
	return cmp.Or(strings.Join(names, ", "), "—")
}

func formatLaunchFailure(f launch.Fail, lang i18n.Lang, asked, rawModel string, decl *ExecDecl, ctx assistantwire.LaunchFailureContext) error {
	d := launchadapt.InspectFailure(f)
	if decl != nil {
		ctx.ReadonlyAliasBlocked = slices.Contains(decl.readonlyUnsupported[string(d.Machine)], asked)
	}
	var launchers []string
	if decl != nil && d.BlockReason == "readonly_unsupported" && !ctx.CollaborationRoles && (d.Runtime == "codex" || ctx.ReadonlyAliasBlocked) {
		launchers = []string{}
		blocked := decl.readonlyUnsupported[string(d.Machine)]
		for _, alias := range decl.Aliases {
			if alias.Spec.Runtime == d.Runtime && !slices.Contains(blocked, alias.Name) && slices.ContainsFunc(d.Alternatives, func(a assistantwire.LaunchAlternative) bool {
				return a.Runtime == alias.Spec.Runtime && a.Channel == alias.Spec.Channel
			}) {
				launchers = append(launchers, alias.Name)
			}
		}
	}
	ctx.Lang, ctx.Asked, ctx.RawModel = string(lang), asked, rawModel
	ctx.AgentLabel, ctx.ReadonlyLaunchers = KindName(d.Runtime), launchers
	err := launchadapt.FormatFailureWithContext(f, ctx)
	if d.Code == assistantwire.LaunchFailMachineUnavailable && d.BlockReason == "offline" {
		return fmt.Errorf("%w: %s", apierr.ErrOffline, err.Error())
	}
	return err
}

func FormatLaunchNotices(r assistantwire.ResolvedLaunchWire, lang i18n.Lang) string {
	return launchadapt.FormatNoticesForReceipt(r, string(lang)).Text
}

// PreflightTaskDraft validates the input and checks placement-independent tasks against the available computers.
func (c *Component) PreflightTaskDraft(ctx context.Context, req LaunchResolveReq) error {
	if _, df := kitoutcome.Unpack(launchadapt.DraftFromTaskPlan(req.Draft)); df != nil {
		return FormatLaunchFailure(df, req.Lang)
	}
	if req.Draft.Machine != "" {
		return nil // a fixed task is checked by the caller after resolving its target
	}
	req.DraftFn, req.TaskDispatch = launchadapt.DraftFromTaskPlan, true
	if req.EntryPoint == "" {
		req.EntryPoint = "task_plan"
	}
	wire, _, err := c.resolveLaunchCandidates(ctx, req)
	if err != nil && req.Draft.Preset != "" {
		_, pickErr := c.PickTierCandidate(ctx, req.Draft.Preset, TierFacts{
			Launcher: strings.TrimSpace(req.Draft.Launcher), Model: strings.TrimSpace(req.Draft.Model), TaskDispatch: true,
			runtimeOverride: strings.TrimSpace(req.Draft.Runtime), channelOverride: strings.TrimSpace(req.Draft.Channel),
		})
		if pickErr != nil {
			return pickErr
		}
	}
	var readonly *rpc.Error
	if strings.TrimSpace(req.Draft.Launcher) != "" && errors.As(err, &readonly) && readonly.Code == "readonly_unsupported" {
		return err
	}
	devices := c.host.DeviceList(ctx)
	singleCodex := len(devices) == 1 && req.Draft.Pool == "" && wire.Runtime == "codex" && wire.WireEffort != "" && wire.WireEffort != "auto"
	if !IsEffortRefusal(err) && !singleCodex {
		return nil
	}
	// A preview's computer can refuse an effort that another computer supports. Keep the task eligible
	// for placement unless every candidate independently rules it out.
	for i := range devices {
		req.Draft.Machine, req.Target = devices[i].ID, &devices[i]
		_, _, candidateErr := c.resolveLaunchCandidates(ctx, req)
		if !IsEffortRefusal(candidateErr) {
			return nil
		}
		if err == nil {
			err = candidateErr
		}
	}
	return err
}

// IsEffortRefusal reports that the resolved launch does not support its reasoning level.
func IsEffortRefusal(err error) bool {
	var refusal *assistantwire.LaunchRefusalError
	return errors.As(err, &refusal) && refusal.Code == assistantwire.LaunchFailEffortUnsupported
}

// IsReadonlyRefusal reports that the resolved launch cannot enforce read-only mode.
func IsReadonlyRefusal(err error) bool {
	var refusal *rpc.Error
	return errors.As(err, &refusal) && refusal.Code == "readonly_unsupported"
}

// WithPlacementHealth is for callers that check the selected launcher immediately
// before dispatch and own a specific retry policy. Normal starts stay fail-closed.
func (req LaunchResolveReq) WithPlacementHealth() LaunchResolveReq {
	req.placementHealth = true
	return req
}

type LaunchResolveReq struct {
	placementHealth bool
	// compatibilityCheck limits target-specific health annotation to automatic placement's read-only check.
	compatibilityCheck bool
	Draft              assistantwire.LaunchDraftInput
	DraftFn            func(assistantwire.LaunchDraftInput) kitoutcome.Of[launch.LaunchDraft, launch.Fail]
	Space              string
	DirectionID        string // the direction lead the start is for, whose pin it follows (direction_pins.go)
	SpaceDefaults      *assistantwire.LaunchDefaultsInput
	Caller             assistantwire.LaunchCallerInput
	// EntryPoint names the dispatch tool for entry-specific refusal wording ("a2a_send", "agent_start", "task_plan").
	EntryPoint     string
	Keep           *TierKeep
	TaskDispatch   bool `json:"-"`
	DescribePreset bool
	Lang           i18n.Lang
	Target         *assistantwire.Device
	OutAgent       *StartAgent

	SkipModelDefaults, IgnorePresetPermission, AllowUnlistedMachine, AllowUnlistedExplicitLauncher, AllowManagedAgyReadonly, RequireLauncher, LauncherDefaultEffort, SkipPresenceCheck bool
	DeferUnhealthyKinds                                                                                                                                                                []string
	// KeepLegacyDefaults preserves launch defaults for dedicated review, repair, and recovery starts.
	KeepLegacyDefaults bool
	// RequireCompatibleEffort applies task effort preflight to dispatch entries that don't use tier quota routing.
	RequireCompatibleEffort bool
	// retryDefaultRole keeps the original default role while rechecking the target and its space execution hints.
	retryDefaultRole bool
	// FailClosedReadonly is the unified capability-closure gate for dispatch entries: a readonly intent on a
	// runtime that cannot enforce it strongly (the prompt-only class, e.g. native/managed Antigravity) is refused
	// with readonly_unsupported and the machine's enforceable alternatives, instead of being allowed through the
	// soft prompt-only escape and silently started writable. Strong-enforcing runtimes (Claude plan/sandbox,
	// Codex sandbox) are unaffected.
	FailClosedReadonly bool
	requirePlanPhase   bool // A writable successor must preserve a pending approval.
}

func (c *Component) modelStartDefaults(ctx context.Context, skipModel bool) assistantwire.LaunchDefaultsInput {
	b, err := c.ResolveModel(ctx, "agent.new")
	if err != nil {
		return assistantwire.LaunchDefaultsInput{}
	}
	launcher, _ := strings.CutPrefix(b.Provider, "launcher.")
	out := assistantwire.LaunchDefaultsInput{Launcher: launcher, Effort: b.Effort, Capability: b.PermissionMode}
	if !skipModel && b.Model != "" && proto.ValidModelID(b.Model) {
		out.Model = b.Model
	}
	return out
}

func applyDeclPatch(d *ExecDecl, mr *proto.MachineReadiness, patch assistantwire.UnknownTargetPatch, overwriteNonManaged bool) {
	for _, rt := range patch.Runtimes {
		if _, ok := d.Runtimes[rt.Runtime]; !ok && rt.Runtime != "" {
			d.Runtimes[rt.Runtime] = rt
		}
		if mr != nil {
			mr.Runtimes = execAdd(mr.Runtimes, rt.Runtime)
		}
	}
	for _, ch := range patch.Channels {
		if _, ok := d.Channels[ch.Name]; !ok {
			d.Channels[ch.Name] = ch
		}
		if mr != nil {
			mr.Channels = execAdd(mr.Channels, ch.Name)
		}
	}
	for _, a := range patch.Aliases {
		if idx := slices.IndexFunc(d.Aliases, func(x ExecAlias) bool { return x.Name == a.Launcher }); idx < 0 {
			d.Aliases = append(d.Aliases, ExecAlias{Name: a.Launcher, Spec: a.Spec})
		} else if overwriteNonManaged && d.Channels[d.Aliases[idx].Spec.Channel].Kind != proto.ChannelManaged {
			d.Aliases[idx].Spec = a.Spec
		}
	}
}

func (c *Component) synthesizeUnknown(ctx context.Context, d *ExecDecl, machine string, aliases []string) {
	hints := make([]assistantwire.UnknownAliasHint, 0, len(aliases))
	for _, raw := range aliases {
		if raw = strings.TrimSpace(raw); raw == "" || proto.IsExternalLauncher(raw) {
			continue
		}
		if existing, ok := d.Alias(raw); ok {
			hints = append(hints, assistantwire.UnknownAliasHint{Name: raw, Runtime: existing.Spec.Runtime})
			continue
		}
		rt := ""
		if machine != "" {
			for _, ov := range c.host.Hello(ctx).Models.Launchers[machine] {
				if ov.Name == raw && ov.AgentType != "" && !proto.IsExternalLauncher(ov.Name) {
					rt = ov.AgentType
					break
				}
			}
			rt = cmp.Or(rt, c.LastSeenAgent(ctx, machine, raw).Agent)
		}
		hints = append(hints, assistantwire.UnknownAliasHint{Name: raw, Runtime: rt})
	}
	applyDeclPatch(d, nil, launchadapt.SynthesizeUnknownPatch(hints), false)
}

func (c *Component) hydrateExecDeclTarget(
	ctx context.Context, d *ExecDecl, dev assistantwire.Device, hasDev bool, machine, host, wantModel string,
	wantRO, allowUnlisted, hasPreset bool, aliases []string, explicitLauncher string,
) (list []proto.Launcher, nodeLaunchers []proto.LauncherEnvelope, effHost string, hostRuntime, liveKnown bool) {
	if machine == "" {
		anyUnknown := false
		for id, mr := range d.Machines {
			if mr.Online && mr.Known && len(mr.Runtimes) == 0 {
				mr.Known = false
				d.Machines[id] = mr
			}
			anyUnknown = anyUnknown || (mr.Online && !mr.Known)
		}
		if anyUnknown {
			c.synthesizeUnknown(ctx, d, "", aliases)
		}
		d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
		return nil, nil, "", false, false
	}
	mr, exists := d.Machines[machine]
	if !exists && hasDev {
		mr, machine, exists = proto.MachineReadiness{Machine: dev.ID, Name: dev.Name, Online: dev.Online || dev.Reachable || dev.Kind == "local"}, dev.ID, true
	}
	if !exists && (allowUnlisted || len(d.Machines) == 0) {
		mr, dev, exists = proto.MachineReadiness{Machine: machine, Name: machine, Online: true}, assistantwire.Device{ID: machine, Name: machine, Online: true}, true
	}
	effHost = AgentStartHost(dev, host)
	if exists && mr.Known && len(mr.Runtimes) == 0 && effHost == "" {
		mr.Known = false
	}
	missingAlias := slices.ContainsFunc(aliases, func(a string) bool {
		a = strings.TrimSpace(a)
		al, ok := d.Alias(a)
		return a != "" && a != "claude" && !proto.IsExternalLauncher(a) && (!ok || !slices.Contains(mr.Channels, al.Spec.Channel))
	})
	// A start on the Antigravity companion reads the list for the companion's own launchers (resolveLaunch), a hidden
	// one included, as HasAgyCompanion reads it.
	unhidden := aliases
	if companionHost(host) {
		unhidden = append(slices.Clone(aliases), proto.HostAgy)
	}
	needLive := effHost != "" || companionHost(host) || wantModel != "" || wantRO || hasPreset || len(c.StoredLaunchers(ctx)) > 0 || missingAlias ||
		slices.ContainsFunc(aliases, func(a string) bool { a = strings.TrimSpace(a); return a != "" && a != "claude" })
	if exists && needLive {
		lctx, cancel := context.WithTimeout(WithLauncherStartRead(WithUnhidden(ctx, unhidden...)), c.host.AgentStartListTimeout())
		res, err := c.machineLauncherListing(lctx, machine, effHost)
		if err == nil {
			nodeLaunchers = res.Launchers
			list, hostRuntime = c.MachineLaunchersFrom(lctx, machine, res, true)
		}
		cancel()
		liveKnown = nodeLaunchers != nil && (hostRuntime || slices.ContainsFunc(list, func(l proto.Launcher) bool {
			src := compat.Source(l.Source)
			return src != "persona" && src != "builtin"
		}))
		if err == nil && (len(list) > 0 || liveKnown) {
			list = c.launchersWithinScope(ctx, machine, list)
			for _, ov := range c.host.Hello(ctx).Models.Launchers[machine] {
				if ov.Name != "" && !proto.IsExternalLauncher(ov.Name) && ov.Source != proto.ExternalLauncherSource &&
					!slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == ov.Name }) {
					list = append(list, ov.Launcher)
				}
			}
			if hostRuntime {
				mr.Runtimes, mr.Channels = nil, nil
			}
			mr.Known = liveKnown
			if d.machineChannels[machine] == nil {
				d.machineChannels[machine] = map[string]proto.ChannelSupply{}
			}
			items := make([]assistantwire.LiveLauncherInput, 0, len(list))
			delete(d.readonlyUnsupported, machine)
			delete(d.enforcedReadonlyRuntimes, machine)
			hasEnforcedAgy := !hostRuntime && !proto.IsEngineHost(effHost) && slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Agent == "agy" && l.EnforceReadonly })
			if hasEnforcedAgy {
				d.enforcedReadonlyRuntimes[machine] = execAdd(d.enforcedReadonlyRuntimes[machine], "agy")
			}
			for _, l := range list {
				rt := snapshotRuntime(l)
				if l.ReadonlyUnsupported || (hasEnforcedAgy && l.Agent == "agy" && !l.EnforceReadonly) {
					d.readonlyUnsupported[machine] = execAdd(d.readonlyUnsupported[machine], l.Name)
				}
				ch, kind := snapshotChannel(l, rt)
				if existing, ok := d.Alias(l.Name); l.Source == "persona" && ok {
					ch, kind = existing.Spec.Channel, proto.ChannelManaged
				}
				items = append(items, assistantwire.LiveLauncherInput{Name: l.Name, Runtime: rt, Channel: ch, Kind: kind, Model: l.Model})
			}
			applyDeclPatch(d, &mr, launchadapt.ProjectLivePatch(items), true)
		} else if !liveKnown {
			mr.Known = false
		}
		d.Machines[machine] = mr
	}
	_, bare := bareModelFamily(wantModel)
	wantHydrate := exists && wantModel != "" && (bare || proto.ModelFamily(proto.ChannelModel{}, wantModel) != "" ||
		slices.ContainsFunc(aliases, func(a string) bool {
			al, ok := d.Alias(strings.TrimSpace(a))
			return ok && al.Spec.Runtime == "cursor"
		}) ||
		slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Agent == "cursor" || l.Name == "cursor" }))
	if wantHydrate {
		if d.machineChannels[machine] == nil {
			d.machineChannels[machine] = map[string]proto.ChannelSupply{}
		}
		// A concrete launcher limits model discovery to its runtime. Do not
		// wait for unrelated providers (and their sign-in checks) on this path.
		// Keep the full catalog for implicit routing and missing launchers.
		selected, pinned := d.Alias(strings.TrimSpace(explicitLauncher))
		pinned = pinned && selected.Spec.Runtime != "" && slices.ContainsFunc(list, func(l proto.Launcher) bool {
			return l.Name == selected.Name
		})
		names := slices.Clone(aliases)
		for _, l := range list {
			names = execAdd(names, l.Name)
		}
		for _, name := range names {
			name = strings.TrimSpace(name)
			a, ok := d.Alias(name)
			if name == "" || proto.IsExternalLauncher(name) || !ok || len(d.machineChannels[machine][a.Spec.Channel].Models) > 0 || len(d.Channels[a.Spec.Channel].Models) > 0 {
				continue
			}
			if pinned && a.Spec.Runtime != selected.Spec.Runtime && a.Spec.Channel != selected.Spec.Channel {
				continue
			}
			c.loadChannelModels(ctx, d, machine, name, a.Spec.Channel, effHost)
		}
	}
	if exists && !mr.Known {
		d.Machines[machine] = mr
		c.synthesizeUnknown(ctx, d, machine, aliases)
	}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	return list, nodeLaunchers, effHost, hostRuntime, liveKnown
}

func (c *Component) loadChannelModels(ctx context.Context, d *ExecDecl, machine, launcher, channel, host string) bool {
	// The initial catalog and the final model/effort check share one
	// declaration. A failed probe must not consume the timeout twice.
	scope := execModelScope{machine: machine, launcher: launcher}
	if d.failedModelProbes[scope] {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if host != "" {
		ctx = context.WithValue(ctx, LauncherModelHostKey{}, host)
	}
	rows, err := c.LauncherModelRows(ctx, machine, launcher, false)
	if err != nil || len(rows.Models) == 0 {
		if d.failedModelProbes == nil {
			d.failedModelProbes = make(map[execModelScope]bool)
		}
		d.failedModelProbes[scope] = true
		return false
	}
	if a, ok := d.Alias(launcher); ok && a.Spec.Runtime == "agy" && rows.Locked == "" {
		if d.agyCatalogs == nil {
			d.agyCatalogs = make(map[execModelScope][]proto.AgentModel)
		}
		d.agyCatalogs[execModelScope{machine: machine, launcher: launcher}] = rows.Models
	}
	supply := hydrateChannelModels(d.Channels[channel], rows.Models)
	if rows.Locked != "" {
		supply.ModelPolicy = &proto.ModelPolicy{Mode: proto.ModelPolicyFixed}
	}
	if d.machineChannels == nil {
		d.machineChannels = make(map[string]map[string]proto.ChannelSupply)
	}
	if d.machineChannels[machine] == nil {
		d.machineChannels[machine] = map[string]proto.ChannelSupply{}
	}
	d.machineChannels[machine][channel] = supply
	return true
}

// companionRuns follows the node's startRuntime ownership. Use the node's own list before Persona-managed entries
// or hub.json overrides are applied, since an explicit shell definition shadows a runtime or a managed launcher.
func companionRuns(list []proto.LauncherEnvelope, name string, managed bool) bool {
	if managed {
		if shellLauncherShadows(list, name) {
			return false
		}
		name = proto.HostAgy // the node runs a managed agy launcher through the companion's base launcher
	}
	return slices.ContainsFunc(list, func(l proto.LauncherEnvelope) bool {
		return l.Name == name && l.Agent == "agy" && compat.Source(l.Source) == proto.HostAgy
	})
}

// runtimeRuns: a runtime on the node owns its agy launcher name (the list names that runtime as the source, as for
// Antigravity ACP; node runtimes_registry.go), so the launcher starts there and not in a pane, and the runtime holds
// plan itself, as it does for a managed launcher. A shell or PATH entry with the same name still shadows it
// (shellLauncherShadows).
func runtimeRuns(list []proto.LauncherEnvelope, name string) bool {
	return slices.ContainsFunc(list, func(l proto.LauncherEnvelope) bool {
		return l.Name == name && l.Agent == "agy" && RuntimeSource(l.Source)
	})
}

func shellLauncherShadows(list []proto.LauncherEnvelope, name string) bool {
	return slices.ContainsFunc(list, func(l proto.LauncherEnvelope) bool {
		return l.Name == name && (IsTerminalLauncherSource(l.Source, l.Agent) || compat.Source(l.Source) == "shell")
	})
}

func (c *Component) managedAgy(ctx context.Context, machine, name string) bool {
	l, ok := c.ManagedNamed(ctx, name)
	return ok && l.Kind != "api" && l.AgentType() == "agy" && c.managedLauncherScopeErr(ctx, machine, l) == nil
}

func hasCompanionInList(list []proto.Launcher) bool {
	return slices.ContainsFunc(list, companionLauncher)
}

// companionLauncher: l is one of the Antigravity companion's own launchers (source agy, agent agy).
func companionLauncher(l proto.Launcher) bool {
	return compat.Source(l.Source) == proto.HostAgy && l.Agent == "agy"
}

// companionHost: a start's host names the Antigravity companion, as launch.ParseHost reads it ("agy" or "companion").
func companionHost(host string) bool {
	host = strings.TrimSpace(host)
	return strings.EqualFold(host, proto.HostAgy) || strings.EqualFold(host, "companion")
}

// companionLauncherIn is the launcher a start that names the Antigravity companion as its host, and no launcher, runs
// on machine (its name for messages): the companion's own one in list. None, or several to choose from, is refused,
// naming them, before anything starts (#30253).
func companionLauncherIn(machine string, list []proto.Launcher) (string, error) {
	var names []string
	for _, l := range list {
		if companionLauncher(l) && !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	switch len(names) {
	case 1:
		return names[0], nil
	case 0:
		return "", i18n.Err("assistant-tasks.launcher_companion_none", i18n.Args{"machine": machine})
	}
	return "", i18n.Err("assistant-tasks.launcher_companion_several", i18n.Args{"machine": machine, "launchers": strings.Join(names, ", ")})
}

// CheckHostLauncher refuses a start that names the companion for a launcher that does not start the Antigravity CLI:
// the companion runs nothing else. An agent the hub could not tell ("") is the node's to judge.
func CheckHostLauncher(params map[string]any, fit StartAgent) error {
	if host, _ := params["host"].(string); host != proto.HostAgy || fit.Agent == "" || fit.Agent == "agy" {
		return nil
	}
	launcher, _ := params["launcher"].(string)
	return fmt.Errorf("host agy (the Antigravity companion) runs only the Antigravity CLI, and launcher %s runs %s: "+
		"leave host out or pick an agy launcher", launcher, KindName(fit.Agent))
}

func (c *Component) HasAgyCompanion(ctx context.Context, machine string) bool {
	if dev, ok := c.host.MachineByName(ctx, machine); ok {
		list, known := c.LaunchersHere(WithUnhidden(ctx, proto.HostAgy), dev.ID)
		return known && hasCompanionInList(list)
	}
	return false
}

func (c *Component) resolvedStartAgent(ctx context.Context, machine string, list []proto.Launcher, liveKnown bool, r assistantwire.ResolvedLaunchWire) StartAgent {
	if r.Runtime == "unknown" {
		return StartAgent{}
	}
	launcher, overrides := cmp.Or(r.LegacyLauncher, r.Runtime), c.host.Hello(ctx).Models.Launchers[machine]
	if liveKnown {
		discovered := make([]assistantwire.ConfiguredLauncher, len(list))
		for i, l := range list {
			discovered[i] = assistantwire.ConfiguredLauncher{Launcher: l}
		}
		if a := ConfiguredStartAgentLookup(discovered, overrides)(launcher); a.Agent != "" && (a.Snapshot != "" || a.Source != "persona") {
			return a
		}
	} // a provider Persona stores names its own kind below, which proves it
	if managed, ok := c.ManagedNamed(ctx, launcher); ok {
		k := managed.AgentType()
		return StartAgent{Agent: k, Snapshot: k, Source: "persona"}
	}
	for _, ov := range overrides {
		if ov.Name == launcher && ov.AgentType != "" && ov.Source != proto.ExternalLauncherSource && !proto.IsExternalLauncher(ov.Name) {
			return StartAgent{Agent: ov.AgentType, Snapshot: ov.AgentType, Source: ov.Source, AutoAccept: ov.AutoAccept, PermissionModes: ov.PermissionModes}
		}
	}
	if last := c.LastSeenAgent(ctx, machine, launcher); last.Agent != "" {
		return last
	}
	snap := ""
	if slices.Contains([]string{"claude", "codex", "traex", "agy"}, launcher) {
		snap = launcher
	}
	return StartAgent{Agent: r.Runtime, Snapshot: snap}
}

type deferUnhealthyKey struct{}

type deferUnhealthySpec struct {
	kinds []string
}

func (s deferUnhealthySpec) active() bool { return len(s.kinds) > 0 }
func (s deferUnhealthySpec) allows(kind string) bool {
	return slices.Contains(s.kinds, kind)
}

// WithDeferUnhealthyWhen enables UnhealthyPolicyPrefer in ResolveLaunch for retry-deferrable kinds
// (timeout and not_in_terminal) while keeping native sign-in, auth, usage-limit, and crash failures fail-closed.
func WithDeferUnhealthyWhen(ctx context.Context, deferCheck bool) context.Context {
	if !deferCheck {
		return ctx
	}
	return WithDeferUnhealthyKinds(ctx, ErrKindTimeout, ErrKindNotInTerminal)
}

// WithRetryDeferUnhealthy enables UnhealthyPolicyPrefer for the exact failure kind(s) a manual or automatic retry
// may re-attempt (not_in_terminal for manual retry, timeout for automatic retry).
func WithRetryDeferUnhealthy(ctx context.Context, retry, autoRetrying bool) context.Context {
	switch {
	case retry && autoRetrying:
		return WithDeferUnhealthyKinds(ctx, ErrKindNotInTerminal, ErrKindTimeout)
	case retry:
		return WithDeferUnhealthyKinds(ctx, ErrKindNotInTerminal)
	case autoRetrying:
		return WithDeferUnhealthyKinds(ctx, ErrKindTimeout)
	default:
		return ctx
	}
}

// WithDeferUnhealthyKinds enables UnhealthyPolicyPrefer for the listed non-login LauncherHealth.Kind values only.
func WithDeferUnhealthyKinds(ctx context.Context, kinds ...string) context.Context {
	if len(kinds) == 0 {
		return ctx
	}
	return context.WithValue(ctx, deferUnhealthyKey{}, deferUnhealthySpec{kinds: slices.Clone(kinds)})
}

func deferUnhealthyPolicy(ctx context.Context) deferUnhealthySpec {
	v, _ := ctx.Value(deferUnhealthyKey{}).(deferUnhealthySpec)
	return v
}

// FixedQuotaRefusal keeps the fixed task diagnostic after a failed health probe.
func (c *Component) FixedQuotaRefusal(ctx context.Context, machine string, fixed bool, err error) error {
	if name := HealthBlockedLauncher(err); fixed && name != "" {
		if r, bad := c.LauncherUnusable(ctx, machine, name); bad {
			return i18n.Err("assistant-tasks.fixed_launcher_unhealthy", i18n.Args{"machine": machine, "launcher": name, "reason": r.Error})
		}
	}
	return err
}

// HealthBlockedLauncher identifies a failed launcher eligible for placement recovery.
// The original refusal remains authoritative until a fresh resolution succeeds.
func HealthBlockedLauncher(err error) string {
	if refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); ok && refusal.Code == assistantwire.LaunchFailChannelUnavailable {
		return refusal.Launcher
	}
	return ""
}

// ResolveLaunch is the single unified server-side pipeline: draftFrom<entry> -> launch.Resolve -> ResolvedLaunchWire.
func (c *Component) ResolveLaunch(ctx context.Context, req LaunchResolveReq) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	ctx = req.launchContext(ctx)
	wire, pick, err := c.resolveLaunchCandidates(ctx, req)
	if err != nil {
		return wire, pick, err
	}
	// Direct starts often discard the pick. Enforce the guardrail on the actual resolved binding here,
	// before any caller can start it or attribute a refusal to launcher health.
	if !pick.GuardrailBlocked() {
		if block := c.ResolvedGuardrailBlock(ctx, wire); block != nil {
			if pick == nil {
				pick = block
			} else {
				pick.absorbGuardrailBlock(block)
			}
		}
	}
	if pick.GuardrailBlocked() {
		return assistantwire.ResolvedLaunchWire{}, pick, errors.New(pick.QuotaNote)
	}
	return wire, pick, nil
}

// ResolveTaskPlacement returns quota refusals on the pick so task placement can try another computer.
// Keep the draft's workload in scope even when an explicit launcher produced no tier pick.
func (c *Component) ResolveTaskPlacement(ctx context.Context, req LaunchResolveReq) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	ctx = req.launchContext(ctx)
	wire, pick, err := c.resolveLaunchCandidates(ctx, req)
	if err == nil {
		pick = c.CheckResolvedTaskQuota(ctx, wire, pick)
	}
	return wire, pick, err
}

func (req LaunchResolveReq) launchContext(ctx context.Context) context.Context {
	if ep := strings.TrimSpace(req.EntryPoint); ep != "" {
		ctx = withEntryPoint(ctx, ep)
	} else if req.DraftFn != nil {
		if draft, fail := kitoutcome.Unpack(req.DraftFn(req.Draft)); fail == nil {
			ctx = withDraftEntryPoint(ctx, launchadapt.EntryPointOf(draft))
		}
	}
	return ctx
}

// Previews use only candidate resolution. Admission belongs to the eventual start.
func (c *Component) resolveLaunchCandidates(ctx context.Context, req LaunchResolveReq) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	noSelection := !hasLaunchSelection(req.Draft.Launcher, req.Draft.Runtime, req.Draft.Channel)
	allowTierEffortFallback := req.TaskDispatch && noSelection &&
		strings.TrimSpace(req.Draft.Model) == "" && strings.TrimSpace(req.Draft.Effort) == ""
	allowTierReadonlyFallback := noSelection && (req.FailClosedReadonly || req.Draft.ReadonlyWork || req.Draft.Capability == "readonly")
	var rejected map[int]error
	var skippedReadonly []string
	var refusals []error
	var readonlyErr error
	effortRejectedCount := 0
	for {
		wire, pick, err := c.resolveLaunch(ctx, req, allowTierEffortFallback, effortRejectedCount > 0, rejected)
		// Only a confirmed recovery may replace a refusal. Rebuild facts once after the
		// throttled probe so concurrent callers see the same health result.
		if name := HealthBlockedLauncher(err); name != "" {
			machine := req.Draft.Machine
			if req.Target != nil && (machine == "" || strings.EqualFold(machine, req.Target.Name)) {
				machine = req.Target.ID
			}
			if record, bad := c.LauncherUnusableNow(ctx, machine, name); !bad && record.State == HealthOK {
				wire, pick, err = c.resolveLaunch(ctx, req, allowTierEffortFallback, effortRejectedCount > 0, rejected)
			}
		}
		unsupportedPlan := err == nil && req.requirePlanPhase && wire.Capability != "readonly" && !dispatchcap.PlanRuntimeSupported(wire.Runtime)
		if unsupportedPlan {
			err = errors.New("the successor runtime cannot preserve the required plan phase")
		}
		if err == nil && len(skippedReadonly) > 0 {
			wire.Notices = append(wire.Notices, assistantwire.LaunchNoticeWire{
				Kind: assistantwire.LaunchNoticePairSwitchedReadonly, Original: strings.Join(skippedReadonly, ", "),
			})
		}
		if err == nil || (!allowTierEffortFallback && !allowTierReadonlyFallback) {
			return wire, pick, err
		}
		retryEffort := allowTierEffortFallback && IsEffortRefusal(err) && pick != nil && !pick.Bypass
		retryReadonly := allowTierReadonlyFallback && IsReadonlyRefusal(err) && pick != nil && !pick.Bypass && pick.Of > 1
		retryPlan := unsupportedPlan && noSelection && pick != nil && !pick.Bypass && pick.Of > 1
		joinedErr := func() error {
			if effortRejectedCount == 0 && readonlyErr != nil {
				return readonlyErr
			}
			return errors.Join(refusals...)
		}
		if !retryEffort && !retryReadonly && !retryPlan {
			if pick == nil && (len(refusals) > 0 || (effortRejectedCount == 0 && readonlyErr != nil)) {
				return wire, pick, joinedErr()
			}
			if len(refusals) > 0 && pick != nil &&
				pick.Candidate >= 0 && pick.Candidate < len(pick.Checks) && !pick.Checks[pick.Candidate].Available {
				return wire, pick, joinedErr()
			}
			return wire, pick, err
		}
		if rejected == nil {
			rejected = make(map[int]error, pick.Of)
		}
		if _, alreadyRejected := rejected[pick.Candidate]; alreadyRejected {
			return wire, pick, joinedErr()
		}
		if retryEffort {
			effortRejectedCount++
		} else if retryReadonly && readonlyErr == nil {
			readonlyErr = err
		}
		refusals = append(refusals, err)
		rejected[pick.Candidate] = err
		if retryReadonly {
			skippedReadonly = append(skippedReadonly, pick.Tier.Launcher)
			// Even if read-only came from this candidate's defaults, never retry writable.
			req.Draft.ReadonlyWork, req.FailClosedReadonly = true, true
			req.Caller.Ceiling = "readonly"
		}
		if len(rejected) >= pick.Of {
			return wire, pick, joinedErr()
		}
	}
}

func (c *Component) resolveLaunch(ctx context.Context, req LaunchResolveReq, allowTierEffortFallback, hadEffortRejection bool, rejected map[int]error) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	lang, draftIn := cmp.Or(req.Lang, c.RequestCtxLang(ctx)), req.Draft
	targetMachine, targetDev, hasTargetDev := strings.TrimSpace(draftIn.Machine), assistantwire.Device{}, false
	if req.Target != nil && (targetMachine == "" || req.Target.ID == targetMachine || strings.EqualFold(req.Target.Name, targetMachine)) {
		targetDev, hasTargetDev, targetMachine, draftIn.Machine = *req.Target, true, req.Target.ID, req.Target.ID
	} else if dev, ok := c.host.MachineByName(ctx, targetMachine); targetMachine != "" && ok {
		targetDev, hasTargetDev, targetMachine, draftIn.Machine = dev, true, dev.ID, dev.ID
	} else if targetMachine == "" && req.AllowUnlistedMachine {
		targetMachine, draftIn.Machine = "_", "_"
	}
	sel, err := c.selectLaunch(ctx, &req, draftIn, targetMachine, rejected)
	if err != nil {
		return assistantwire.ResolvedLaunchWire{}, nil, err
	}
	draftIn, spaceDefs, modelDefs, rolesEnabled := sel.draft, sel.spaceDefs, sel.modelDefs, sel.rolesEnabled
	pick, presetInput, requestedPreset := sel.pick, sel.presetInput, sel.requestedPreset

	// A read-only collaboration role is a hard constraint, not a preference: it holds even when the caller names
	// another launcher for the role. An explicit write request is refused before anything starts; otherwise the
	// start is locked to the read-only capability instead of trusting a prompt.
	roleReadonly := (req.TaskDispatch || req.DescribePreset) && pick != nil && pick.Name != "" && pick.Tier.Readonly
	if roleReadonly {
		if request := WriteIntent(draftIn.Capability, draftIn.LegacyPermissionMode, draftIn.PlanThen); request != "" {
			return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-model_profiles.err_role_readonly_write", i18n.Args{
				"tier": i18n.Verbatim(pick.Name), "request": i18n.Verbatim(request),
			})
		}
		if !readonlyPermissionMode(pick.Tier.PermissionMode) {
			return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-model_profiles.err_role_readonly_permission", i18n.Args{
				"tier": pick.Name, "mode": pick.Tier.PermissionMode,
			})
		}
		draftIn.ReadonlyWork, draftIn.Capability, draftIn.LegacyPermissionMode, draftIn.PlanThen = true, "readonly", "plan", ""
		if presetInput != nil {
			presetInput.Capability = "readonly"
		}
	}
	selLauncher, selModel, presetLauncher, presetPerm := strings.TrimSpace(draftIn.Launcher), strings.TrimSpace(draftIn.Model), "", ""
	if presetInput != nil {
		presetLauncher, presetPerm = strings.TrimSpace(presetInput.Launcher), presetInput.Capability
		if selLauncher == "" {
			selLauncher, selModel = presetLauncher, cmp.Or(selModel, strings.TrimSpace(presetInput.Model))
		}
	}
	wantRO := draftIn.ReadonlyWork || draftIn.Capability == "readonly" || draftIn.LegacyPermissionMode == "plan" ||
		presetPerm == "plan" || presetPerm == "readonly" || spaceDefs.Capability == "plan" || spaceDefs.Capability == "readonly" ||
		modelDefs.Capability == "plan" || modelDefs.Capability == "readonly" || req.Caller.Ceiling == "readonly"
	fallbackPurpose := "agent.new"
	if wantRO && req.KeepLegacyDefaults {
		fallbackPurpose = PurposeReviewCode
	}
	if selLauncher != "" {
		if resolved, isFB, rerr := c.resolveFallbackLauncherBinding(ctx, fallbackPurpose, targetMachine, assistantwire.ModelBinding{Provider: LauncherProvider(selLauncher), Model: selModel, Effort: draftIn.Effort}); rerr != nil {
			return assistantwire.ResolvedLaunchWire{}, pick, rerr
		} else if isFB {
			selLauncher = strings.TrimPrefix(resolved.Provider, "launcher.")
			selModel = resolved.Model
			if strings.TrimSpace(draftIn.Launcher) != "" {
				draftIn.Launcher, draftIn.Model, draftIn.Effort = selLauncher, resolved.Model, resolved.Effort
			} else if presetInput != nil {
				presetInput.Launcher, presetInput.Model, presetInput.Effort = selLauncher, resolved.Model, resolved.Effort
				presetLauncher = selLauncher
			}
		}
	}
	explicitSel := hasLaunchSelection(selLauncher, strings.TrimSpace(draftIn.Runtime), strings.TrimSpace(draftIn.Channel))
	if spaceDefs.Launcher != "" {
		if resolved, isFB, rerr := c.resolveFallbackLauncherBinding(ctx, fallbackPurpose, targetMachine, assistantwire.ModelBinding{Provider: LauncherProvider(spaceDefs.Launcher), Model: spaceDefs.Model, Effort: spaceDefs.Effort}); rerr != nil {
			if !explicitSel {
				return assistantwire.ResolvedLaunchWire{}, pick, rerr
			}
			spaceDefs.Launcher = ""
		} else if isFB {
			spaceDefs.Launcher = strings.TrimPrefix(resolved.Provider, "launcher.")
			spaceDefs.Model, spaceDefs.Effort = resolved.Model, resolved.Effort
		}
	}
	spaceSel := hasLaunchSelection(spaceDefs.Launcher, strings.TrimSpace(spaceDefs.Runtime), strings.TrimSpace(spaceDefs.Channel))
	if modelDefs.Launcher != "" {
		if resolved, isFB, rerr := c.resolveFallbackLauncherBinding(ctx, fallbackPurpose, targetMachine, assistantwire.ModelBinding{Provider: LauncherProvider(modelDefs.Launcher), Model: modelDefs.Model, Effort: modelDefs.Effort}); rerr != nil {
			if !explicitSel && !spaceSel {
				return assistantwire.ResolvedLaunchWire{}, pick, rerr
			}
			modelDefs.Launcher = ""
		} else if isFB {
			modelDefs.Launcher = strings.TrimPrefix(resolved.Provider, "launcher.")
			modelDefs.Model, modelDefs.Effort = resolved.Model, resolved.Effort
		}
	}
	if effLauncher := cmp.Or(selLauncher, spaceDefs.Launcher, modelDefs.Launcher); proto.IsExternalLauncher(effLauncher) {
		return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("external-adapter.purpose_unsupported")
	} else if slices.ContainsFunc(c.StoredLaunchers(ctx), func(sl StoredLauncher) bool {
		return sl.Name == effLauncher && sl.Kind == "api" && !MessagesAPI(sl.API)
	}) {
		return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-models.err_api_as_launcher")
	}

	var swapNotes []assistantwire.LaunchSwapNoteInput
	if hasTargetDev && presetInput == nil && req.Keep == nil && !req.KeepLegacyDefaults {
		selected := agyAccountFromDraft(draftIn, cmp.Or(selLauncher, spaceDefs.Launcher, modelDefs.Launcher))
		if pooled, model := c.pooledAgyLauncher(ctx, targetMachine, selected, cmp.Or(selModel, spaceDefs.Model, modelDefs.Model)); pooled != "" {
			draftIn.Launcher, draftIn.Model, draftIn.Channel = pooled, model, ""
			selLauncher, selModel = pooled, model
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{
				Kind: assistantwire.LaunchSwapNoteStandIn, From: selected, To: pooled,
				Text: apierr.StartInstead(lang, "", textfmt.FirstNonEmpty(targetDev.Name, targetMachine), &proto.StartInstead{Launcher: selected}, proto.Session{Launcher: pooled, Model: model}),
			})
		}
	}

	var preloaded []assistantwire.Device
	if hasTargetDev {
		preloaded = []assistantwire.Device{targetDev}
	}
	d := c.ExecDeclOf(ctx, true, "", preloaded)
	wantModel := cmp.Or(selModel, spaceDefs.Model, modelDefs.Model)
	aliases := []string{draftIn.Launcher, presetLauncher, spaceDefs.Launcher, modelDefs.Launcher}
	if strings.TrimSpace(draftIn.Runtime) != "" && selLauncher == "" {
		aliases = append(aliases, draftIn.Runtime)
	}
	if selLauncher == "" {
		channels := []string{draftIn.Channel}
		if rolesEnabled {
			aliases = append(aliases, strings.TrimSpace(spaceDefs.Runtime))
			channels = append(channels, spaceDefs.Channel)
		}
		for _, channel := range channels {
			channel = strings.TrimSpace(channel)
			if runtime, ok := proto.NativeChannelRuntime(channel); ok {
				aliases = append(aliases, runtime)
			} else if launcher, ok := proto.ShellChannelLauncher(channel); ok {
				aliases = append(aliases, launcher)
			}
		}
	}
	list, nodeLaunchers, effHost, hostRuntime, liveKnown := c.hydrateExecDeclTarget(
		ctx, &d, targetDev, hasTargetDev, targetMachine, strings.TrimSpace(draftIn.Host), wantModel,
		wantRO, req.AllowUnlistedMachine, presetInput != nil, aliases, draftIn.Launcher,
	)

	targetName := textfmt.FirstNonEmpty(targetDev.Name, targetMachine)
	if defDesktop := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); !personStart(ctx) && selLauncher == "" && draftIn.Runtime == "" && draftIn.Channel == "" &&
		defDesktop != "" && c.desktopAppProvider(ctx, LauncherProvider(defDesktop)) {
		to := LauncherInsteadForFamily(targetDev, list, c.preferredReplacementKind(ctx, targetMachine, defDesktop))
		spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{}, assistantwire.LaunchDefaultsInput{Launcher: to}
		if mr, ok := d.Machines[targetMachine]; ok {
			cd, ca := proto.ShellChannel(ClaudeDesktopLauncher), proto.ShellChannel("codex-app")
			mr.Channels = slices.DeleteFunc(mr.Channels, func(ch string) bool { return ch == cd || ch == ca })
			if !mr.Known {
				c.synthesizeUnknown(ctx, &d, targetMachine, []string{to})
			}
			d.Machines[targetMachine] = mr
		}
		swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteDesktop, Machine: targetName, From: defDesktop, Model: strings.TrimSpace(draftIn.Model), Lang: string(lang)})
	}
	if hostRuntime && liveKnown && strings.TrimSpace(draftIn.Channel) == "" {
		if asked := cmp.Or(selLauncher, spaceDefs.Launcher, modelDefs.Launcher); asked == "" {
			if i := slices.IndexFunc(list, func(l proto.Launcher) bool { return compat.Source(l.Source) == effHost }); i >= 0 {
				modelDefs.Launcher = list[i].Name
			}
		} else if !slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == asked }) {
			if req.RequireLauncher || proto.IsAgyAccountLauncher(asked) || strings.TrimSpace(draftIn.Pool) != "" {
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("apierr-apierr.launcher_missing", i18n.Args{"machine": targetName, "launcher": asked})
			}
			kind := c.launcherKindOn(ctx, targetMachine, asked)
			standIn := sameKindLauncher(list, effHost, kind)
			if standIn == "" {
				var names []string
				for _, l := range list {
					if compat.Source(l.Source) == effHost {
						names = append(names, l.Name)
					}
				}
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-tasks.launcher_kind_missing", i18n.Args{
					"engine": proto.EngineNames[effHost], "machine": targetName, "launcher": asked, "kind": KindName(kind), "launchers": cmp.Or(strings.Join(names, ", "), "—"),
				})
			}
			draftIn.Launcher = standIn
			if presetInput != nil {
				presetInput.Launcher = standIn
			}
			dropped := ""
			if wantModel != "" && strings.TrimSpace(draftIn.Model) == "" && !c.LauncherHasModel(ctx, targetMachine, standIn, wantModel) {
				dropped, modelDefs.Model, spaceDefs.Model = wantModel, "", ""
				if presetInput != nil {
					presetInput.Model = ""
				}
			}
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteStandIn, From: asked, To: standIn, Text: apierr.StartInstead(lang, proto.EngineNames[effHost], targetName, &proto.StartInstead{Launcher: asked, Model: dropped}, proto.Session{Launcher: standIn})})
		}
	}
	if companionHost(draftIn.Host) && targetMachine != "" && selLauncher == "" && strings.TrimSpace(req.Draft.Preset) == "" &&
		!hasLaunchSelection(draftIn.Launcher, draftIn.Runtime, draftIn.Channel) {
		// A start that names the Antigravity companion as its host and no launcher, runtime, channel or preset runs the
		// companion's own launcher: a default of another kind (a Claude Code launcher, say) never runs on the companion,
		// and a planned task with one failed only when it started (#30253). A default that starts agy stays.
		defL, defKind := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher), ""
		if i := slices.IndexFunc(list, func(l proto.Launcher) bool { return l.Name == defL }); i >= 0 {
			defKind = snapshotRuntime(list[i])
		} else if defL != "" {
			defKind = c.launcherKindOn(ctx, targetMachine, defL)
		}
		if defKind != "agy" {
			to, err := companionLauncherIn(targetName, list)
			if err != nil {
				return assistantwire.ResolvedLaunchWire{}, pick, err
			}
			// The default's model and effort are its own kind's; the space's capability still holds.
			spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{Capability: spaceDefs.Capability}, assistantwire.LaunchDefaultsInput{Launcher: to}
			if defL != "" {
				swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteStandIn, From: defL, To: to,
					Text: i18n.T(lang, "assistant-tasks.launcher_companion_default", i18n.Args{"launcher": defL, "machine": targetName, "to": to})})
			}
		}
	}
	strict := cmp.Or(strings.TrimSpace(draftIn.Launcher), presetLauncher)
	if strict == "" && (req.RequireLauncher || proto.IsAgyAccountLauncher(cmp.Or(spaceDefs.Launcher, modelDefs.Launcher))) {
		strict = cmp.Or(spaceDefs.Launcher, modelDefs.Launcher)
	}
	launcherPresent := func(mr proto.MachineReadiness, name string) bool {
		a, ok := d.Alias(name)
		return slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name }) || (ok && slices.Contains(mr.Channels, a.Spec.Channel))
	}
	if strict != "" && targetMachine != "" && !hostRuntime {
		if scopeErr := c.LauncherScopeErr(ctx, targetMachine, strict); scopeErr != nil {
			c.host.PlacementHit(ctx, targetMachine, "launcher_missing", i18n.Args{"launcher": strict})
			return assistantwire.ResolvedLaunchWire{}, pick, scopeErr
		}
		if mr, ok := d.Machines[targetMachine]; ok && mr.Known && !launcherPresent(mr, strict) {
			if req.SkipPresenceCheck || (req.AllowUnlistedExplicitLauncher && strings.TrimSpace(draftIn.Launcher) != "" && (draftIn.Preset == "" || (pick != nil && pick.Bypass))) {
				c.synthesizeUnknown(ctx, &d, targetMachine, []string{strict})
				if a, aok := d.Alias(strict); aok {
					mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, a.Spec.Runtime), execAdd(mr.Channels, a.Spec.Channel)
					d.Machines[targetMachine] = mr
				}
			} else {
				c.host.PlacementHit(ctx, targetMachine, "launcher_missing", i18n.Args{"launcher": strict})
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-tasks.launcher_not_on_machine", i18n.Args{
					"machine": targetName, "launcher": strict, "launchers": strings.Join(LauncherNamesOn(targetDev, list), ", "),
				})
			}
		}
	} else if defL := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); defL != "" && targetMachine != "" && !hostRuntime && len(swapNotes) == 0 {
		if mr, ok := d.Machines[targetMachine]; ok && (mr.Known || c.LauncherScopeErr(ctx, targetMachine, defL) != nil) &&
			(!launcherPresent(mr, defL) || c.LauncherScopeErr(ctx, targetMachine, defL) != nil) {
			c.host.PlacementHit(ctx, targetMachine, "launcher_missing", i18n.Args{"launcher": defL})
			to := LauncherInsteadForFamily(targetDev, list, c.preferredReplacementKind(ctx, targetMachine, defL))
			spaceDefs, modelDefs = assistantwire.LaunchDefaultsInput{}, assistantwire.LaunchDefaultsInput{Launcher: to}
			if targetDev.ClaudeVersion != "" && to == "claude" && !slices.Contains(mr.Channels, proto.NativeChannel("claude")) {
				c.synthesizeUnknown(ctx, &d, targetMachine, []string{"claude"})
				mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, "claude"), execAdd(mr.Channels, proto.NativeChannel("claude"))
				d.Machines[targetMachine] = mr
			}
			swapNotes = append(swapNotes, assistantwire.LaunchSwapNoteInput{Kind: assistantwire.LaunchSwapNoteDefault, Machine: targetName, From: defL, Model: strings.TrimSpace(draftIn.Model), Lang: string(lang)})
		}
	}

	ompNative := false
	if mr, mrok := d.Machines[targetMachine]; mrok && mr.Known {
		if a, ok := d.Alias("omp"); ok && a.Spec.Runtime == "omp" && a.Spec.Channel == proto.NativeChannel("omp") {
			ompNative = true
		}
	}
	defaultHost := proto.EngineHostsOf(targetDev.Engine).Default
	modelDefs = launchadapt.AdjustModelDefaults(assistantwire.LaunchModelDefaultsAdjustInput{
		SelectedLauncher: selLauncher, SelectedModel: selModel, DraftLauncher: draftIn.Launcher, DraftEffort: draftIn.Effort,
		DraftHost: draftIn.Host, DefaultEngineHost: defaultHost,
		OmpIsNative: ompNative, LauncherDefaultEffort: req.LauncherDefaultEffort, ModelDefaults: modelDefs,
	})

	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	caller := req.Caller
	caller.Ceiling = cmp.Or(strings.TrimSpace(caller.Ceiling), "full")
	if roleReadonly {
		caller.Ceiling = "readonly"
	}
	caller.PromptReadonly = caller.PromptReadonly || hostRuntime
	_, shellChannel := proto.ShellChannelLauncher(strings.TrimSpace(draftIn.Channel))
	// FailClosedReadonly (G19) skips the Antigravity companion/managed prompt-only soft grant for the dispatch
	// entries; the resolver then refuses a prompt-only readonly pair with readonly_unsupported and the machine's
	// alternatives. The hostRuntime engine-bridge allowance above is kept because that bridge enforces readonly.
	if !req.FailClosedReadonly && !caller.PromptReadonly && !shellChannel && targetMachine != "" && !proto.IsEngineHost(strings.TrimSpace(draftIn.Host)) {
		exp := cmp.Or(strings.TrimSpace(draftIn.Launcher), presetLauncher, spaceDefs.Launcher, modelDefs.Launcher, strings.TrimSpace(draftIn.Runtime))
		managed := c.managedAgy(ctx, targetMachine, exp)
		caller.PromptReadonly = companionRuns(nodeLaunchers, exp, managed) ||
			(req.AllowManagedAgyReadonly && (managed || runtimeRuns(nodeLaunchers, exp)) && !shellLauncherShadows(nodeLaunchers, exp))
	}

	if pick != nil && pick.Bypass {
		// Keep the role in the resolved launch without contributing defaults from an incompatible candidate.
		presetInput = &assistantwire.LaunchPresetInput{Name: pick.Name, Description: pick.description}
	}
	requireCompatibleEffort := req.TaskDispatch || req.RequireCompatibleEffort
	// Share the picker's ordered native sign-in replacement. The resolver still
	// checks its readiness, capabilities and model before accepting the hint.
	var standIn *assistantwire.LaunchMachineFlagInput
	if def := cmp.Or(spaceDefs.Launcher, modelDefs.Launcher); def != "" && selLauncher == "" && draftIn.Channel == "" && len(d.channelNotLoggedIn[targetMachine]) > 0 {
		here := list
		if here == nil {
			here, _ = c.LaunchersHere(ctx, targetMachine)
		}
		if to := c.SignedInStandIn(ctx, targetMachine, def, here); to != "" {
			if alias, ok := d.Alias(to); ok {
				standIn = &assistantwire.LaunchMachineFlagInput{Machine: targetMachine, Channel: alias.Spec.Channel}
			}
		}
	}
	var deferred proto.ExecutionSpec
	resolve := func() (assistantwire.ResolvedLaunchWire, launch.Fail) {
		deferSpec := deferUnhealthyPolicy(ctx)
		if len(req.DeferUnhealthyKinds) > 0 {
			deferSpec.kinds = append(slices.Clone(deferSpec.kinds), req.DeferUnhealthyKinds...)
		}
		var allowDefer func(string) bool
		if deferSpec.active() {
			allowDefer = deferSpec.allows
		}
		snap := d.factsSnapshot(cmp.Or(strings.TrimSpace(draftIn.Launcher), presetLauncher, spaceDefs.Launcher, modelDefs.Launcher), allowDefer)
		if deferred.Channel != "" {
			snap.Unhealthy = slices.DeleteFunc(snap.Unhealthy, func(f assistantwire.LaunchMachineFlagInput) bool {
				return f.Machine == targetMachine && f.Channel == deferred.Channel && (f.Runtime == "" || f.Runtime == deferred.Runtime)
			})
		}
		snap.Preset, snap.SpaceDefaults, snap.ModelDefaults, snap.Caller = presetInput, spaceDefs, modelDefs, caller
		// spare a model_route failure on another model by the model this merge asks for, every layer included
		snap.Unhealthy = c.dropSparedRouteFlags(ctx, d, snap.Unhealthy, mergedStartModel(req.DraftFn, draftIn, snap))
		snap.SignedInStandIn = standIn
		snap.EffectiveHost, snap.DeferNoModeExplicitEffort = cmp.Or(strings.TrimSpace(draftIn.Host), defaultHost), personStart(ctx)
		snap.RequireCompatibleEffort = requireCompatibleEffort
		snap.DeferUnhealthyRefusal = deferSpec.active()
		return kitoutcome.Unpack(launchadapt.ResolveDraft(req.DraftFn, assistantwire.LaunchResolveInput{
			Draft: draftIn, Facts: snap, SwapNotes: swapNotes, PresetPerm: presetPerm,
		}))
	}
	wire, rf := resolve()
	// Let normal selection prefer a healthy candidate first. Only a fixed placement's
	// own health gate may recheck this blocked pair. Keep sign-in, preset, explicit
	// channel, capability and model constraints in the ordinary resolver.
	if rf != nil && req.placementHealth && hasTargetDev && req.Draft.Runtime == "" && req.Draft.Channel == "" &&
		req.Draft.Preset == "" && presetInput == nil && !req.RequireLauncher {
		detail := launchadapt.InspectFailure(rf)
		// A channel refusal need not name a runtime. Recover it from the exact
		// launcher alias, never from a different pair on the same channel.
		if alias, found := d.Alias(sel.launcher()); found && detail.BlockReason == "unhealthy" &&
			detail.Channel != "" && alias.Spec.Channel == detail.Channel && alias.Spec.Runtime != "" &&
			(detail.Runtime == "" || detail.Runtime == alias.Spec.Runtime) {
			deferred = alias.Spec
			wire, rf = resolve()
		}
	}
	if rf == nil && hasTargetDev && wire.Runtime == "agy" && wire.Model != "" && wire.LegacyLauncher != "" {
		scope := execModelScope{machine: targetMachine, launcher: wire.LegacyLauncher}
		if len(d.agyCatalogs[scope]) == 0 && c.loadChannelModels(ctx, &d, targetMachine, wire.LegacyLauncher, wire.Channel, effHost) {
			wire, rf = resolve()
		}
		if rows := d.agyCatalogs[scope]; rf == nil && len(rows) > 0 && wire.EffectiveModel() != "" {
			model := wire.EffectiveModel()
			if wire.Folded {
				model = wire.WireModel
			}
			match := proto.ResolveCatalogModelEffort(rows, model, wire.Effort, proto.CatalogResolveOptions{AllowDefaultEffort: true})
			if match.EffortUnsupported {
				return assistantwire.ResolvedLaunchWire{}, pick, i18n.Err("assistant-models.err_effort_unsupported")
			}
			if !match.Matched {
				return assistantwire.ResolvedLaunchWire{}, pick, c.modelNotOfferedError(ctx, targetMachine, wire.LegacyLauncher, model, availableAgentModelIDs(rows))
			}
			if match.Folded {
				wire.WireModel, wire.WireEffort, wire.Folded = match.ConcreteModel, "", true
			}
		}
	}
	// Codex's runtime-wide levels can be broader than a model's. If this target hasn't supplied a model list
	// yet, ask its selected launcher before accepting an effort that passed only the runtime-wide check.
	if rf == nil && requireCompatibleEffort && hasTargetDev && wire.Runtime == "codex" && wire.LegacyLauncher != "" &&
		wire.Effort != "" && wire.Effort != "auto" && len(d.channelOn(wire.Channel, targetMachine).Models) == 0 &&
		c.loadChannelModels(ctx, &d, targetMachine, wire.LegacyLauncher, wire.Channel, effHost) {
		wire, rf = resolve()
	}
	var effortAdjusted bool
	if allowTierEffortFallback && pick != nil && !pick.Bypass && presetInput != nil && rf != nil {
		failure := launchadapt.InspectFailure(rf)
		levels := failure.SupportedEfforts
		tierDefault := presetInput.Effort != "" || spaceDefs.Effort == "" && modelDefs.Effort == ""
		if failure.Code == assistantwire.LaunchFailEffortUnsupported && tierDefault &&
			(len(levels) == 0 || slices.Equal(levels, []string{"none"})) {
			presetInput.Effort = "none"
			wire, rf = resolve()
			effortAdjusted = rf == nil
		}
	}
	if rf != nil {
		err := formatLaunchFailure(rf, lang, selLauncher, draftIn.Model, &d, assistantwire.LaunchFailureContext{
			CallerCeilingSource: caller.CeilingSource, EntryPoint: req.EntryPoint, CollaborationRoles: rolesEnabled,
		})
		// A pinned channel or preset never authorizes a different launch. A flexible
		// task may still run the very same named launcher on another computer.
		canProbe := req.EntryPoint == "task_plan" || req.EntryPoint == "agent_start"
		if canProbe && hasTargetDev && req.Draft.Channel == "" && req.Draft.Runtime == "" && req.Draft.Preset == "" && presetInput == nil && !req.RequireLauncher {
			detail := launchadapt.InspectFailure(rf)
			// A named agent start can recheck a failure, but must respect the sign-in check interval.
			allowPlacement := req.EntryPoint == "task_plan" || req.Draft.Launcher == ""
			if refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); ok && detail.Code == assistantwire.LaunchFailChannelUnavailable && (detail.BlockReason == "unhealthy" || allowPlacement && detail.BlockReason == "not_logged_in") {
				name := sel.launcher()
				if name == "" {
					name = d.launcherFor(cmp.Or(spaceDefs.Runtime, modelDefs.Runtime), detail.Channel)
				}
				if alias, found := d.Alias(name); found && alias.Spec.Channel == detail.Channel {
					refusal.Launcher = name
				}
			}
		}
		if req.compatibilityCheck && hasTargetDev {
			detail := launchadapt.InspectFailure(rf)
			if refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err); ok && refusal.Launcher == "" &&
				detail.Code == assistantwire.LaunchFailChannelUnavailable &&
				(detail.BlockReason == "unhealthy" || detail.BlockReason == "not_logged_in") {
				selected := []string{req.Draft.Launcher, sel.launcher()}
				runtimeFirst := []string{req.Draft.Runtime, detail.Runtime}
				runtimeFallback := []string{draftIn.Runtime, spaceDefs.Runtime, modelDefs.Runtime}
				targetLaunchers := list
				if len(targetLaunchers) == 0 {
					if actual, err := c.MachineLaunchers(ctx, targetMachine); err == nil {
						targetLaunchers = actual
					}
				}
				if name := targetCompatibilityLauncher(d, targetLaunchers, detail.Channel, selected, runtimeFirst, runtimeFallback); name != "" {
					refusal.Launcher = name
				}
			}
		}
		return assistantwire.ResolvedLaunchWire{}, pick, err
	}
	if dispatchcap.IsPlanCapability(draftIn.Capability) && !dispatchcap.PlanRuntimeSupported(wire.Runtime) {
		launchers := planCapableLauncherNames(list)
		return assistantwire.ResolvedLaunchWire{}, pick, &assistantwire.LaunchRefusalError{
			Code: assistantwire.LaunchFailRuntimeUnavailable,
			Message: i18n.T(lang, "assistant-tasks.plan_launcher_unsupported", i18n.Args{
				"launcher": cmp.Or(wire.LegacyLauncher, wire.Runtime), "machine": targetName,
				"agent": KindName(wire.Runtime), "launchers": launchers,
			}),
		}
	}
	if pick != nil && (effortAdjusted || hadEffortRejection || allowTierEffortFallback && !pick.Bypass && wire.Effort == "none" && wire.WireEffort == "") {
		pick.Tier.Effort = wire.Effort
		if pick.Args == nil {
			pick.Args = make(map[string]any)
		}
		key := "assistant-execution.tier_effort_fallback"
		if wire.Effort == "none" && wire.WireEffort == "" {
			key = "assistant-execution.tier_effort_none"
		}
		pick.Args["effort_routing_note"] = i18n.T(lang, key, i18n.Args{
			"launcher": i18n.Verbatim(cmp.Or(wire.LegacyLauncher, wire.Runtime)),
			"model":    i18n.Verbatim(cmp.Or(wire.EffectiveModel(), "—")),
			"effort":   i18n.Verbatim(cmp.Or(wire.Effort, "—")),
		})
	}
	if !personStart(ctx) && !shellChannel && wire.Runtime == "agy" && wire.Host == "" {
		name := cmp.Or(wire.LegacyLauncher, wire.Runtime)
		if companionRuns(nodeLaunchers, name, c.managedAgy(ctx, string(wire.Machine), name)) {
			wire.Host = "companion"
		}
	}
	if wire.Runtime == "agy" && wire.Capability == "readonly" && !hostRuntime && !caller.PromptReadonly && wire.Host != "companion" {
		return assistantwire.ResolvedLaunchWire{}, pick, &rpc.Error{
			Code:    "readonly_unsupported",
			Message: i18n.T(lang, "rpc-errors.readonly_unsupported"),
		}
	}
	if req.OutAgent != nil {
		fit := c.resolvedStartAgent(ctx, targetMachine, list, liveKnown, wire)
		*req.OutAgent = fit
		wire.Agent = cmp.Or(fit.Snapshot, fit.Agent)
	}
	if rolesEnabled || req.DescribePreset {
		wire.RequestedPreset = requestedPreset
		if pick != nil {
			wire.PresetDisplayName = pick.Tier.DisplayName
			if pick.Bypass {
				pick.Tier.Launcher = cmp.Or(wire.LegacyLauncher, wire.Runtime)
				pick.Tier.Model, pick.Tier.Effort, pick.Tier.Speed = wire.EffectiveModel(), wire.WireEffort, wire.Speed
			}
		}
	}
	return wire, pick, nil
}

// launchSelection is what a start chose before any computer is looked at: its draft (with the preset it joins), the
// space's or a direction pin's defaults, the agent.new defaults, and the tier pick with its preset input.
type launchSelection struct {
	draft                assistantwire.LaunchDraftInput
	spaceDefs, modelDefs assistantwire.LaunchDefaultsInput
	rolesEnabled         bool
	pick                 *TierPick
	presetInput          *assistantwire.LaunchPresetInput
	requestedPreset      string
}

// launcher is the launcher the selection starts before a computer's stand-ins: the draft's own, else the tier pick's,
// else the space's or the direction pin's, else the agent.new default; "" when none names one.
func (s launchSelection) launcher() string {
	sel := strings.TrimSpace(s.draft.Launcher)
	if sel == "" && s.presetInput != nil {
		sel = strings.TrimSpace(s.presetInput.Launcher)
	}
	return cmp.Or(sel, strings.TrimSpace(s.spaceDefs.Launcher), strings.TrimSpace(s.modelDefs.Launcher))
}

// startModel is the model the start runs launcher() on before a computer's stand-ins: the merge ResolveLaunch's resolver
// makes over the layers resolveLaunch hands it (mergedStartModel), each model layer on its own, so a space's model
// counts without the space's launcher and an empty layer falls through to the next. "" leaves it to the launcher.
func (c *Component) startModel(ctx context.Context, req LaunchResolveReq, s launchSelection) string {
	presetInput, selLauncher, selModel := s.presetInput, strings.TrimSpace(s.draft.Launcher), strings.TrimSpace(s.draft.Model)
	if selLauncher == "" && presetInput != nil {
		selLauncher, selModel = strings.TrimSpace(presetInput.Launcher), cmp.Or(selModel, strings.TrimSpace(presetInput.Model))
	}
	modelDefs := launchadapt.AdjustModelDefaults(assistantwire.LaunchModelDefaultsAdjustInput{
		SelectedLauncher: selLauncher, SelectedModel: selModel, DraftLauncher: s.draft.Launcher, DraftEffort: s.draft.Effort,
		DraftHost: s.draft.Host, LauncherDefaultEffort: req.LauncherDefaultEffort, ModelDefaults: s.modelDefs,
	})
	if s.pick != nil && s.pick.Bypass {
		presetInput = &assistantwire.LaunchPresetInput{Name: s.pick.Name, Description: s.pick.description}
	}
	snap := c.ExecDeclOf(ctx, true, "", nil).factsSnapshot(cmp.Or(selLauncher, s.spaceDefs.Launcher, modelDefs.Launcher))
	snap.Preset, snap.SpaceDefaults, snap.ModelDefaults = presetInput, s.spaceDefs, modelDefs
	return mergedStartModel(req.DraftFn, s.draft, snap)
}

// mergedStartModel is the model the resolver merges for draft over snap's layers (launchadapt.MergedModel), the model
// the start asks for before a computer's catalog is matched; "" when no layer names one, or when the merge fails (the
// resolve then fails the same way).
func mergedStartModel(draftFn func(assistantwire.LaunchDraftInput) kitoutcome.Of[launch.LaunchDraft, launch.Fail], draft assistantwire.LaunchDraftInput, snap assistantwire.LaunchFactsSnapshot) string {
	pick, f := kitoutcome.Unpack(launchadapt.MergedModel(draftFn, assistantwire.LaunchResolveInput{Draft: draft, Facts: snap}))
	if f != nil {
		return ""
	}
	return pick.Model
}

// selectLaunch is the first step of resolveLaunch, which TaskStartLauncher shares so the two judge a start the same
// way: own launcher, then the tier pick (the start's own tier, or under collaboration roles the default role), then a
// direction pin or the space's defaults, then the profile's balanced pool, then agent.new. A direction pin sets
// req.KeepLegacyDefaults and req.RequireLauncher for the rest of the resolve.
func (c *Component) selectLaunch(ctx context.Context, req *LaunchResolveReq, draftIn assistantwire.LaunchDraftInput, targetMachine string, rejected map[int]error) (launchSelection, error) {
	var spaceDefs assistantwire.LaunchDefaultsInput
	if req.SpaceDefaults != nil {
		spaceDefs = *req.SpaceDefaults
	} else if req.Space != "" {
		spaceDefs = c.host.SpaceDispatchDefaults(ctx, req.Space)
	}
	// A direction lead's pin goes ahead of the space's and the model defaults for a start that chose no launcher, model,
	// runtime, channel or preset itself (direction_pins.go). Without a pin nothing here changes.
	pinned := false
	if req.DirectionID != "" && !req.SkipModelDefaults {
		chose := slices.ContainsFunc([]string{draftIn.Preset, draftIn.Launcher, draftIn.Model, draftIn.Runtime, draftIn.Channel}, func(v string) bool { return strings.TrimSpace(v) != "" })
		if l, model, effort, ok := c.DirectionPinLauncher(ctx, req.DirectionID); ok && !chose {
			spaceDefs.Launcher, spaceDefs.Model, spaceDefs.Effort, spaceDefs.Speed = l, model, effort, ""
			spaceDefs.Runtime, spaceDefs.Channel = "", ""
			req.KeepLegacyDefaults, req.RequireLauncher, pinned = true, true, true
		}
	}
	rolesEnabled := !personStart(ctx) && !req.KeepLegacyDefaults && c.collaborationRolesEnabled(ctx)
	var modelDefs assistantwire.LaunchDefaultsInput
	if !rolesEnabled {
		modelDefs = c.modelStartDefaults(ctx, req.SkipModelDefaults)
	} else if req.TaskDispatch && req.EntryPoint == "task_plan" && !req.IgnorePresetPermission {
		// A role supplies its own engine and model. With no role or space permission
		// override, use the same coding Agent permission as an unassigned task.
		modelDefs.Capability = c.modelStartDefaults(ctx, true).Capability
	}
	if pinned { // the agent.new default's model and effort are another launcher's
		modelDefs.Model, modelDefs.Effort = "", ""
	}
	if !rolesEnabled && !pinned {
		// A start that chose nothing itself joins the profile's balanced pool, when it has one (balanced_default_tier.go);
		// a direction lead's pin comes first.
		if tier := c.autoBalancedPreset(ctx, *req, draftIn, spaceDefs); tier != "" {
			draftIn.Preset = tier
		}
	}

	var pick *TierPick
	var presetInput *assistantwire.LaunchPresetInput
	requestedPreset := draftIn.Preset
	useDefaultRole := rolesEnabled && strings.TrimSpace(requestedPreset) == ""
	if requestedPreset != "" || useDefaultRole {
		facts := TierFacts{
			Machine: targetMachine, Launcher: strings.TrimSpace(draftIn.Launcher), Model: strings.TrimSpace(draftIn.Model), Keep: req.Keep, TaskDispatch: req.TaskDispatch,
			effectiveDefault: useDefaultRole, legacyLaunch: !rolesEnabled,
			runtimeOverride: strings.TrimSpace(draftIn.Runtime), channelOverride: strings.TrimSpace(draftIn.Channel),
			launchRejected: rejected,
		}
		if rolesEnabled && (useDefaultRole || req.retryDefaultRole) && !hasLaunchSelection(facts.Launcher, facts.runtimeOverride, facts.channelOverride) {
			facts.Launcher = strings.TrimSpace(spaceDefs.Launcher)
			facts.runtimeOverride, facts.channelOverride = strings.TrimSpace(spaceDefs.Runtime), strings.TrimSpace(spaceDefs.Channel)
		}
		picked, err := c.PickTierCandidate(ctx, draftIn.Preset, facts)
		if err != nil {
			return launchSelection{}, err
		}
		if picked.Name == "" || (picked.Bypass && !rolesEnabled) {
			draftIn.Preset = ""
		} else {
			pick, draftIn.Preset = &picked, picked.Name
			if useDefaultRole {
				requestedPreset = picked.Name
			}
			if draftIn.Model != "" && picked.ResolvedModel != "" {
				draftIn.Model = picked.ResolvedModel
			}
			if !picked.Bypass {
				pi := launchadapt.BuildPresetInput(assistantwire.PresetMergeInput{
					Name: picked.Name, Description: picked.description, Launcher: picked.Tier.Launcher, Model: picked.Tier.Model,
					Effort: picked.Tier.Effort, Speed: picked.Tier.Speed, PermissionMode: picked.Tier.PermissionMode,
					Host: picked.Tier.StartHost(), CallerModel: draftIn.Model, IgnorePermission: req.IgnorePresetPermission,
				})
				if rolesEnabled {
					pi.Runtime, pi.Channel = picked.Tier.Runtime, picked.Tier.Channel
				}
				presetInput = &pi
			}
		}
	}
	return launchSelection{draft: draftIn, spaceDefs: spaceDefs, modelDefs: modelDefs, rolesEnabled: rolesEnabled,
		pick: pick, presetInput: presetInput, requestedPreset: requestedPreset}, nil
}

// TaskStartLauncher is the launcher a queued task would start on machine, judged by the same selection ResolveLaunch
// starts it with (selectLaunch), before that computer's stand-ins: placement's fallback must judge this launcher, or a
// task that follows a direction pin, its space's default or the balanced pool gets recommended a computer without it.
// req is the task's dispatch request without a target; a selection that names no launcher is the agent.new default.
func (c *Component) TaskStartLauncher(ctx context.Context, req LaunchResolveReq, machine string) (string, error) {
	launcher, _, err := c.taskStartSelection(ctx, req, machine)
	return launcher, err
}

// taskStartSelection is TaskStartLauncher with the model the selection starts that launcher on (startModel): the
// draft's own, else the merged preset, space or direction pin, and agent.new layers; "" for the launcher's own default.
func (c *Component) taskStartSelection(ctx context.Context, req LaunchResolveReq, machine string) (launcher, model string, err error) {
	own, ownModel := strings.TrimSpace(req.Draft.Launcher), strings.TrimSpace(req.Draft.Model)
	if own != "" && ownModel != "" {
		return own, ownModel, nil // the selection's first step: no layer below outranks either, so no tier pick is rolled
	}
	req.TaskDispatch, req.Target = true, nil
	draft := req.Draft
	draft.Machine = machine
	sel, err := c.selectLaunch(ctx, &req, draft, machine, nil)
	if own != "" {
		if err != nil { // the own launcher stands; only its model is the layers' (the start refuses what fails here)
			return own, "", nil
		}
		return own, c.startModel(ctx, req, sel), nil
	}
	if err != nil {
		return "", "", err
	}
	return c.StartLauncher(ctx, sel.launcher()), c.startModel(ctx, req, sel), nil
}

// targetCompatibilityLauncher finds the failed channel's launcher among the launchers the target computer actually
// reported. Aliases from other machines in the fleet-wide declaration never qualify. An explicitly requested runtime
// wins over a default launcher name that happens to share a multi-runtime channel; a selected preset launcher wins when
// no runtime was named. Only an unambiguous single channel match is used as the final fallback.
func targetCompatibilityLauncher(d ExecDecl, target []proto.Launcher, channel string, selected, runtimeFirst, runtimeFallback []string) string {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		return ""
	}
	type targetAlias struct{ name, runtime string }
	var matches []targetAlias
	for _, l := range target {
		rt := snapshotRuntime(l)
		ch, _ := snapshotChannel(l, rt)
		if l.Source == "persona" {
			if alias, ok := d.Alias(l.Name); ok {
				ch = alias.Spec.Channel
				if alias.Spec.Runtime != "" {
					rt = alias.Spec.Runtime
				}
			}
		}
		if ch == channel {
			matches = append(matches, targetAlias{name: l.Name, runtime: rt})
		}
	}
	byName := func(names []string) string {
		for _, want := range names {
			want = strings.TrimSpace(want)
			if want == "" {
				continue
			}
			for _, m := range matches {
				if m.name == want {
					return m.name
				}
			}
		}
		return ""
	}
	byRuntime := func(runtimes []string) string {
		for _, want := range runtimes {
			want = strings.TrimSpace(want)
			if want == "" {
				continue
			}
			for _, m := range matches {
				if m.runtime == want {
					return m.name
				}
			}
		}
		return ""
	}
	explicitRuntime := false
	for _, runtime := range runtimeFirst {
		if strings.TrimSpace(runtime) != "" {
			explicitRuntime = true
			break
		}
	}
	if explicitRuntime {
		// An explicit runtime that this target's launcher set cannot match must not fall back to another runtime on
		// the same channel; that would certify the wrong launcher's health.
		return byRuntime(runtimeFirst)
	}
	if name := byName(selected); name != "" {
		return name
	}
	fallback := append([]string{}, runtimeFallback...)
	if rt, ok := proto.NativeChannelRuntime(channel); ok {
		fallback = append(fallback, rt)
	}
	if name := byRuntime(fallback); name != "" {
		return name
	}
	if len(matches) == 1 {
		return matches[0].name
	}
	return ""
}

// TaskStartCompatibility is TaskStartLauncher plus target-side validation of explicit runtime,
// channel and speed choices. Automatic placement must not judge only the default launcher and then
// choose a computer where the real start is refused for one of those constraints.
func (c *Component) TaskStartCompatibility(ctx context.Context, req LaunchResolveReq, machine string) (string, error) {
	launcher, _, err := c.TaskStartCompatibilityModel(ctx, req, machine)
	return launcher, err
}

// TaskStartCompatibilityModel is TaskStartCompatibility with the model the start runs on that launcher ("" for the
// launcher's own default): a preset's model when the task names only the preset. The placement health gate judges
// that model (LauncherUnusableNowFor), not the task's possibly empty field, or a model_route failure on another model
// refuses the computer the start would succeed on (#35918 review).
func (c *Component) TaskStartCompatibilityModel(ctx context.Context, req LaunchResolveReq, machine string) (launcher, model string, err error) {
	if strings.TrimSpace(req.Draft.Runtime) == "" && strings.TrimSpace(req.Draft.Channel) == "" &&
		strings.TrimSpace(req.Draft.Speed) == "" && strings.TrimSpace(req.Draft.Preset) == "" {
		return c.taskStartSelection(ctx, req, machine)
	}
	req.TaskDispatch, req.Target = true, nil
	req.Draft.Machine = machine
	req.compatibilityCheck = true
	req.FailClosedReadonly = true
	if req.DraftFn == nil {
		req.DraftFn = launchadapt.DraftFromTaskPlan
	}
	if req.Caller.Ceiling == "" {
		req.Caller.Ceiling, req.Caller.Outbound = "full", "allowed"
	}
	resolved, _, err := c.resolveLaunchCandidates(ctx, req)
	if blocked := HealthBlockedLauncher(err); blocked != "" {
		// the caller's launcher-health path decides whether this is only a transient failure; the resolve judged the
		// draft's model, so the gate judges it too
		return blocked, strings.TrimSpace(req.Draft.Model), nil
	}
	if err != nil {
		return "", "", err
	}
	return c.StartLauncher(ctx, cmp.Or(resolved.LegacyLauncher, resolved.Runtime)), resolved.EffectiveModel(), nil
}

// FitTaskLaunch rechecks launch compatibility on the destination after placement reroutes a task.
func (c *Component) FitTaskLaunch(ctx context.Context, req LaunchResolveReq, priorDefault string, explicitLauncher bool, params map[string]any) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	str := func(k string) string { v, _ := params[k].(string); return strings.TrimSpace(v) }
	req.Draft.Workdir = cmp.Or(req.Draft.Workdir, str("cwd"))
	req.Draft.Host = cmp.Or(req.Draft.Host, str("host"))
	req.DraftFn, req.TaskDispatch, req.FailClosedReadonly = launchadapt.DraftFromTaskPlan, true, true
	req.EntryPoint = cmp.Or(req.EntryPoint, "task_plan")
	req.Caller = assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"}
	req.RequireLauncher = req.Draft.Pool != "" || params["require_launcher"] == true
	repick := priorDefault != "" && c.collaborationRolesEnabled(ctx)
	if repick {
		// Recheck the role on this computer. Its previous candidate was a resolved choice, so it is
		// deliberately absent from the per-space defaults passed into the resolver.
		req.retryDefaultRole = strings.TrimSpace(req.Draft.Preset) == ""
		req.Draft.Preset = priorDefault
	} else {
		req.Space = ""
		if !explicitLauncher && str("launcher") != "" {
			req.SpaceDefaults = &assistantwire.LaunchDefaultsInput{
				Launcher: str("launcher"), Model: str("model"), Effort: str("effort"), Speed: str("speed"), Capability: str("permission_mode"),
			}
			req.SkipModelDefaults = true
		}
	}
	resolved, pick, err := c.ResolveLaunch(ctx, req)
	if !repick {
		pick = nil // existing placement contracts record picks only from the original resolution
	}
	return resolved, pick, err
}

func hasLaunchSelection(launcher, runtime, channel string) bool {
	return strings.TrimSpace(launcher) != "" || strings.TrimSpace(runtime) != "" || strings.TrimSpace(channel) != ""
}

func (c *Component) ApplyResolvedToParams(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any) {
	launcher := r.ApplyToParams(params, PermissionModeSupported(r.Runtime, 0, r.LegacyMode))
	if launcher == "" {
		return
	}
	b := assistantwire.ModelBinding{Provider: LauncherProvider(launcher), Model: r.EffectiveModel()}
	if r.WireEffort != "" && !r.Folded {
		b.Effort = r.WireEffort
	}
	if rawOrch, ok := params["orchestrator"]; ok && rawOrch != nil {
		if orch, err := ParseOrchestratorParam(rawOrch); err == nil && orch != nil {
			b.Orchestrator = orch.Value()
		}
	}
	c.stampBindingFingerprints(ctx, params, b)
}

// IsTerminalLauncherSource reports whether a launcher's provenance represents a terminal pane rather than a runtime
// or desktop app. Empty is a legacy shell launcher (proto.Launcher).
func IsTerminalLauncherSource(source, agent string) bool {
	source = compat.Source(source)
	if source == "persona" && agent == "agy" {
		return false // managed agy starts on its runtime (node/runtimes_start.go), not a pane
	}
	return source == "" || source == "zshrc" || source == "path" || source == "persona" || source == "builtin" && agent == "claude"
}

// ResolveTimeoutContinue checks the retained session even when the current launcher defaults are unavailable.
// A missing default permits a node-side resume. A quota refusal must survive that fallback.
func (c *Component) ResolveTimeoutContinue(ctx context.Context, machine, todo string, last proto.Session, prev *assistantwire.LaunchDefaultsInput) (assistantwire.ResolvedLaunchWire, error) {
	launcher, model := last.Launcher, sessionObservedModel(&last)
	if prev != nil {
		launcher = cmp.Or(launcher, prev.Launcher, prev.Runtime)
		model = cmp.Or(model, prev.Model)
	}
	if launcher != "" {
		if block := c.TaskGuardrailBlock(withEntryPoint(ctx, "timeout_continue"), machine, launcher, model); block != nil {
			return assistantwire.ResolvedLaunchWire{}, errors.New(block.QuotaNote)
		}
	}
	wire, pick, err := c.ResolveLaunch(ctx, LaunchResolveReq{
		Draft:              assistantwire.LaunchDraftInput{Machine: machine, Todo: todo, Launcher: launcher, Model: model},
		DraftFn:            launchadapt.DraftFromTimeoutContinue,
		SpaceDefaults:      prev,
		KeepLegacyDefaults: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	})
	if err != nil && !pick.GuardrailBlocked() {
		return assistantwire.ResolvedLaunchWire{Machine: wireids.MachineID(machine)}, nil
	}
	return wire, err
}

// ResolveTaskSuccessor chooses the next worker on the stopped session's computer.
// A nil pick keeps the original launcher and legacy permission handling.
func (c *Component) ResolveTaskSuccessor(sctx context.Context, m assistantwire.Device, last proto.Session, todoID, runtime string, prev *assistantwire.ResolvedLaunchWire, confirmedMode, planCap string, fit *StartAgent) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	req := LaunchResolveReq{
		Draft: assistantwire.LaunchDraftInput{
			Machine: m.ID, Workdir: last.Cwd, Launcher: last.Launcher,
			LegacyPermissionMode: last.PermissionMode, Todo: todoID,
		},
		DraftFn:            launchadapt.DraftFromTaskSuccessor,
		KeepLegacyDefaults: true,
		Caller:             assistantwire.LaunchCallerInput{Ceiling: "full", Outbound: "allowed"},
	}
	// A role's previous selection must not become a space override. Only
	// inherit a role recorded for this task, never another task's assignment.
	assigned := prev != nil && prev.Preset != "" && prev.Todo == todoID
	roles := c.collaborationRolesEnabled(sctx)
	if runtime != "" && !roles {
		return assistantwire.ResolvedLaunchWire{}, nil, errors.New("collaboration roles were disabled before takeover")
	}
	if roles && (assigned || runtime != "") {
		if prev == nil {
			prev = &assistantwire.ResolvedLaunchWire{}
		}
		req.KeepLegacyDefaults = false
		req.TaskDispatch, req.FailClosedReadonly, req.Target = true, true, &m
		req.Draft.Runtime, req.Draft.Launcher = runtime, ""
		req.requirePlanPhase = last.PermissionMode == "plan"
		req.Caller.Ceiling = cmp.Or(prev.Capability, dispatchcap.ModeRequiredCeiling(last.PermissionMode))
		req.Caller.Outbound = cmp.Or(prev.Outbound, "allowed")
		// The old runtime's mode can be writable even for enforced read-only work.
		// Carry the ceiling separately and let a stricter role lower it.
		req.Draft.LegacyPermissionMode = ""
		if dispatchcap.ReadonlyIntent(false, last.PermissionMode, prev.Capability) {
			req.Draft.Capability, req.Draft.LegacyPermissionMode, req.Draft.ReadonlyWork = "readonly", "plan", true
		}
		if assigned {
			req.Draft.Preset = prev.Preset
		}
	} else if prev != nil {
		d := prev.DefaultsInput()
		req.SpaceDefaults = &d
	}
	// The native mode of an enforced read-only session may itself be writable.
	// Keep the independent restriction even without a collaboration role.
	if prev != nil && prev.Capability == "readonly" {
		req.Draft.Capability, req.Draft.ReadonlyWork, req.FailClosedReadonly = "readonly", true, true
	}
	// A verified task selection takes precedence over a new role default.
	// Keep the previous ceiling and any enforced read-only phase.
	if confirmedMode != "" && !req.Draft.ReadonlyWork {
		req.Draft.LegacyPermissionMode, req.Draft.Capability = confirmedMode, planCap
		req.OutAgent = fit
	}
	resolved, pick, err := c.ResolveLaunch(sctx, req)
	if err != nil {
		return assistantwire.ResolvedLaunchWire{}, nil, err
	}
	if req.Draft.Runtime != "" && resolved.Runtime != req.Draft.Runtime {
		return assistantwire.ResolvedLaunchWire{}, nil, errors.New("the requested successor runtime is unavailable")
	}

	if !req.KeepLegacyDefaults {
		// A named workspace grant with a plan phase is still writable after approval.
		// Passing its mode alone into the draft would instead request read-only work.
		if confirmedMode == "" && resolved.Capability != "readonly" {
			mode := last.PermissionMode
			inherit := mode != "" && resolved.Sources.Capability == "launcher_default" &&
				dispatchcap.Covers(resolved.Capability, dispatchcap.ModeRequiredCeiling(mode)) &&
				PermissionModeSupported(resolved.Runtime, 0, mode)
			if mode == "plan" || inherit {
				resolved.LegacyMode, resolved.Sources.Capability = mode, "explicit"
			}
		}
		if pick == nil {
			return assistantwire.ResolvedLaunchWire{}, nil, errors.New("missing collaboration role")
		}
		pick = c.CheckResolvedTaskQuota(sctx, resolved, pick)
		if pick != nil && pick.QuotaBlocked {
			return assistantwire.ResolvedLaunchWire{}, nil, errors.New(pick.QuotaNote)
		}
	}
	return resolved, pick, nil
}
