package models

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// executionSettingsKey is assistant.execution (executionSettings).
const executionSettingsKey = "assistant.execution"

// executionSettings is assistant.execution: runtime declarations that add to or replace the built-in adapters' (a
// runtime plugin's own, or a correction of a built-in one), by runtime name.
type executionSettings struct {
	// Runtimes are the declarations.
	Runtimes []proto.RuntimeCapability `json:"runtimes,omitempty"`
}

func (c *Component) executionSettings(ctx context.Context) executionSettings {
	var v executionSettings
	if st := c.host.Store(); st != nil {
		if _, err := MemoSetting(ctx, st, executionSettingsKey, &v); err != nil {
			c.host.Logf("execution: read %s: %v", executionSettingsKey, err)
		}
	}
	return v
}

// managedProtocol is the protocol a managed launcher's agent, or its direct API, speaks to its Base URL: the API it
// names, else the first its runtime declares.
func managedProtocol(l proto.ManagedLauncher, caps map[string]proto.RuntimeCapability) proto.WireProtocol {
	switch l.API {
	case "responses":
		return proto.ProtocolOpenAIResponses
	case "chat":
		return proto.ProtocolOpenAIChat
	case "messages":
		return proto.ProtocolAnthropicMessages
	}
	if l.Kind == "api" {
		return proto.ProtocolAnthropicMessages
	}
	if c, ok := caps[l.AgentType()]; ok && len(c.Protocols) > 0 {
		return c.Protocols[0]
	}
	return ""
}

// snapshotRuntime is the runtime a launcher a computer listed runs: its agent, Claude Code when it names none.
func snapshotRuntime(l proto.Launcher) string { return cmp.Or(namedAgent(l.Name, l.Agent), "claude") }

// snapshotChannel is the channel a launcher a computer listed stands for: its runtime's own sign-in when it is the
// runtime itself (named as it, no Base URL of its own, or the built-in companion), else a shell launcher of its own.
func snapshotChannel(l proto.Launcher, runtime string) (string, proto.ChannelKind) {
	if l.BuiltinCompanion || l.Name == runtime && l.BaseURL == "" {
		return proto.NativeChannel(runtime), proto.ChannelNative
	}
	return proto.ShellChannel(l.Name), proto.ChannelExternalShell
}

// wrapsOwnRuntime reports whether l, a launcher a computer listed, is the computer's own command for runtime behind a
// wrapper of its own: named as the runtime, with a Base URL the computer's shell or a PATH script sets. snapshotChannel
// keeps it on its shell channel, yet it is still what the computer runs for runtime by default, with no gateway
// Persona injects, so it also serves native:<runtime>.
func wrapsOwnRuntime(l proto.Launcher, runtime string) bool {
	_, kind := snapshotChannel(l, runtime)
	return kind != proto.ChannelNative && l.Name == runtime
}

// execAdd is list with v added at its end unless it is there.
func execAdd(list []string, v string) []string {
	if v == "" || slices.Contains(list, v) {
		return list
	}
	return append(list, v)
}

// agentModelsToChannelModels converts cached launcher model rows into ChannelModel entries, skipping
// custom user-typed entries and synthetic "default" rows when a concrete model id covers them.
func agentModelsToChannelModels(models []proto.AgentModel) []proto.ChannelModel {
	if len(models) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var concrete []proto.ChannelModel
	var defRow *proto.AgentModel
	defaultIdx := -1
	for i := range models {
		m := models[i]
		if m.Custom || strings.TrimSpace(m.ID) == "" {
			continue
		}
		if strings.EqualFold(m.ID, "default") {
			if defRow == nil {
				cp := m
				defRow = &cp
			}
			continue
		}
		key := strings.ToLower(m.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		if m.Default && defaultIdx < 0 {
			defaultIdx = len(concrete)
		}
		efforts := slices.Clone(m.Efforts)
		var effortMap map[string]string
		for k, v := range m.EffortModels {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if k == "" || v == "" {
				continue
			}
			if effortMap == nil {
				effortMap = map[string]string{}
			}
			effortMap[k] = v
		}
		for _, opt := range m.EffortOptions {
			id := strings.TrimSpace(string(opt.ID))
			if id == "" {
				continue
			}
			if !slices.Contains(efforts, id) {
				efforts = append(efforts, id)
			}
			if mod := strings.TrimSpace(opt.Model); mod != "" {
				if effortMap == nil {
					effortMap = map[string]string{}
				}
				effortMap[id] = mod
			}
		}
		var effortWire *proto.EffortWire
		if len(effortMap) > 0 {
			effortWire = &proto.EffortWire{Via: proto.EffortModelSuffix, Map: effortMap}
		}
		concrete = append(concrete, proto.ChannelModel{
			Canonical:     m.ID,
			Name:          m.Name,
			Efforts:       efforts,
			DefaultEffort: m.DefaultEffort,
			EffortWire:    effortWire,
		})
	}
	if defaultIdx > 0 {
		def := concrete[defaultIdx]
		copy(concrete[1:defaultIdx+1], concrete[:defaultIdx])
		concrete[0] = def
	}
	if defRow != nil && defRow.Resolved != "" && !seen[strings.ToLower(defRow.Resolved)] {
		// Resolved concrete target of "default" when not separately listed; let client format raw ID if Name was generic.
		defCM := proto.ChannelModel{
			Canonical:     defRow.Resolved,
			Efforts:       slices.Clone(defRow.Efforts),
			DefaultEffort: defRow.DefaultEffort,
		}
		return append([]proto.ChannelModel{defCM}, concrete...)
	}
	return concrete
}

// launcherOwnModels is l's model list with the models l names itself and the list leaves out: its default, small,
// subagent and custom models and its tier slots. l runs them (with no model named it starts its default), Settings
// shows its default as checked and the pickers offer every one of them (offeredGatewayModels), so a start that names
// one must not be refused as a model l does not have. A Claude Code alias in a slot ("opus", "default") is no model
// of its own and is left out. A launcher that lists no models stays as it was: its channel lists none, stays
// passthrough and takes the computer's rows.
func launcherOwnModels(l StoredLauncher) []proto.ProviderModel {
	if len(l.Models) == 0 {
		return nil
	}
	listed := make(map[string]bool, len(l.Models))
	for _, m := range l.Models {
		listed[strings.ToLower(proto.TrimModelWindow(m.ID))] = true
	}
	out := l.Models
	for _, id := range []string{l.Model, l.SmallModel, l.SubagentModel, l.CustomModel, l.OpusModel, l.SonnetModel, l.HaikuModel, l.FableModel} {
		id = proto.TrimModelWindow(strings.TrimSpace(id))
		key := strings.ToLower(id)
		if id == "" || listed[key] || claudeCodeAlias(id) || !proto.ValidModelID(id) {
			continue
		}
		listed[key] = true
		out = append(slices.Clip(out), proto.ProviderModel{ID: id})
	}
	return out
}

// claudeCodeAlias reports whether id is one of the names Claude Code resolves itself rather than a model id: a tier
// alias, or one of its own ("default", "best", "opusplan", "inherit"), in any case.
func claudeCodeAlias(id string) bool {
	if claudePickAlias(id) != "" {
		return true
	}
	switch strings.ToLower(id) {
	case "default", "best", "opusplan", "inherit":
		return true
	}
	return false
}

// hydrateChannelModels fills missing Models (keeping passthrough policy) from cached node model rows.
func hydrateChannelModels(ch proto.ChannelSupply, rows []proto.AgentModel) proto.ChannelSupply {
	if len(ch.Models) > 0 {
		return ch
	}
	if ch.ModelPolicy != nil && ch.ModelPolicy.Mode == proto.ModelPolicyFixed {
		return ch
	}
	converted := agentModelsToChannelModels(rows)
	if len(converted) == 0 {
		return ch
	}
	ch.Models = converted
	if ch.ModelPolicy == nil {
		// Native and hydrated shell channels accept any model ID even while recommending cached rows.
		ch.ModelPolicy = &proto.ModelPolicy{Mode: proto.ModelPolicyPassthrough}
	}
	return ch
}

// ExecDecl gathers the three declarations as the hub knows them now. No node is asked: a computer's runtimes and
// sign-ins are the launchers the hub last saw there (as launcherProvider reads them), a managed channel's scope is
// its own. A store that cannot be read gives what could be read.
func (c *Component) ExecDecl(ctx context.Context) ExecDecl {
	return c.ExecDeclOf(ctx, true, "", nil)
}

// execDeclStored is execDecl from the hub's own launchers alone: no computer's readiness and no launcher a computer
// reported, so it lists no devices. A turn on a managed channel needs no more; the turn paths use it first and
// read the whole declarations only for a launcher or channel it does not know (withExecTurn, withBindingTurn).
func (c *Component) execDeclStored(ctx context.Context) ExecDecl {
	return c.ExecDeclOf(ctx, false, "", nil)
}

func (c *Component) ExecDeclFor(ctx context.Context, purpose string) ExecDecl {
	return c.ExecDeclOf(ctx, true, purpose, nil)
}

func (s *Component) ExecDeclOf(ctx context.Context, computers bool, purpose string, preloaded []assistantwire.Device) ExecDecl {
	ctx = WithSettingsMemo(ctx)
	modelCtx := WithLauncherPurpose(ctx, cmp.Or(purpose, launcherPurpose(ctx)))
	d := ExecDecl{
		Runtimes:                 MergeRuntimeCaps(BuiltinRuntimeCaps(), s.executionSettings(ctx).Runtimes),
		Channels:                 map[string]proto.ChannelSupply{},
		Machines:                 map[string]proto.MachineReadiness{},
		purpose:                  purpose,
		modelAliases:             map[execModelScope]execModelAliases{},
		agyCatalogs:              map[execModelScope][]proto.AgentModel{},
		noAliasContextMarker:     map[string]bool{},
		machineChannels:          map[string]map[string]proto.ChannelSupply{},
		readonlyUnsupported:      map[string][]string{},
		enforcedReadonlyRuntimes: map[string][]string{},
		unhydratedChannels:       map[string]proto.ChannelSupply{},
		skippedOwnService:        map[execModelScope]bool{},
	}
	addRuntime := func(r string) {
		if _, ok := d.Runtimes[r]; !ok && r != "" {
			d.Runtimes[r] = proto.RuntimeCapability{Runtime: r}
		}
	}
	aliases := map[string]ExecAlias{}
	catalog, _ := s.channelCatalog(ctx)
	for _, c := range catalog {
		d.Channels[c.Name] = c.supply()
	}
	groups, _ := s.host.AdmissionLauncherGroups(ctx)
	stored := s.StoredLaunchers(ctx)
	var mkeys []MachineKey
	if st := s.host.Store(); st != nil {
		_, _ = MemoSetting(ctx, st, LaunchersMachineKeysKey, &mkeys)
	}
	hasMachineKey := map[string]bool{}
	for _, k := range mkeys {
		if k.KeySealed != "" {
			hasMachineKey[k.Launcher] = true
		}
	}
	storedByName := map[string]StoredLauncher{}
	for _, l := range stored {
		if l.Kind == proto.KindFallback || (l.Kind == "api" && !MessagesAPI(l.API)) {
			continue // virtual fallback providers and non-Messages API connections run no runtime
		}
		storedByName[l.Name] = l
		runtime := l.AgentType()
		addRuntime(runtime)
		channel := cmp.Or(l.Channel, l.Name)
		if runtime == "claude" {
			a := execModelAliases{}
			for _, alias := range claudeTierAliases {
				a.add(alias, apiTierAliases[alias](l))
			}
			d.modelAliases[execModelScope{launcher: l.Name}] = a
			d.noAliasContextMarker[l.Name] = l.DisableOneMillionSuffix
		}
		if runtime == "claude" && l.KeySealed == "" && l.APIKey == "" && l.EnvSealed == "" && l.Env == "" && !hasMachineKey[l.Name] {
			if d.ClaudeOAuthManaged == nil {
				d.ClaudeOAuthManaged = map[string]bool{}
			}
			d.ClaudeOAuthManaged[channel] = true
		}
		if _, ok := d.Channels[channel]; !ok || l.Channel == "" {
			// A Persona-managed launcher of its own (not yet folded into a channel) is a channel of one runtime:
			// nothing else starts on it.
			p := managedProtocol(l.ManagedLauncher, d.Runtimes)
			sup := proto.ChannelSupply{Name: channel, DisplayName: l.DisplayName, Kind: proto.ChannelManaged,
				Runtime: runtime, Models: channelModels(launcherOwnModels(l), p), Rev: l.SavedRev()}
			if p != "" {
				sup.Endpoints = []proto.WireProtocol{p}
			}
			if g, ok := LauncherGroupOf(groups, l.Name); ok && g.QuotaPool != nil && g.QuotaPool.Valid() {
				sup.Quota = &proto.ChannelQuota{Source: g.QuotaPool.Source, Provider: g.QuotaPool.Provider}
			}
			d.Channels[channel] = sup
		}
		aliases[l.Name] = ExecAlias{Name: l.Name, Spec: proto.ExecutionSpec{Runtime: runtime, Channel: channel,
			Model: l.Model, Effort: l.Effort}}
	}
	if purpose == "assistant" {
		d.storedLaunchers = map[string]bool{}
		for name := range storedByName {
			d.storedLaunchers[name] = true
		}
		if allowed, err := s.assistantProviders(ctx, "", nil); err == nil {
			d.assistantGeneralAllowed = allowed
		}
		d.assistantAllowed = map[string]map[string]bool{}
		d.assistantRuntimes = map[string]map[string]bool{}
	}
	var seen []ZshrcLaunchers
	var devs []assistantwire.Device
	if computers {
		seen, _ = s.ZshrcLaunchersLastSeen(ctx, preloaded...)
		if len(preloaded) > 0 {
			devs = preloaded
		} else {
			devs = s.host.DeviceList(ctx)
		}
	}
	_, managedClaude := storedByName["claude"]
	for _, dev := range devs {
		mr := proto.MachineReadiness{Machine: dev.ID, Name: dev.Name, Online: dev.Online || dev.Reachable || dev.Kind == "local"}
		localChannels := map[string]proto.ChannelSupply{}
		d.machineChannels[dev.ID] = localChannels
		learnModels := func(ch proto.ChannelSupply, runtime, launcher string) {
			rows := s.cachedLauncherModelRows(modelCtx, dev.ID, launcher)
			if runtime == "agy" && len(rows) > 0 {
				d.agyCatalogs[execModelScope{machine: dev.ID, launcher: launcher}] = rows
			}
			if runtime == "claude" && len(rows) > 0 {
				a := execModelAliases{}
				a.addRows(rows, d.noAliasContextMarker[launcher])
				d.modelAliases[execModelScope{machine: dev.ID, launcher: launcher}] = a
				for i, row := range rows {
					if target, _ := d.modelAlias(dev.ID, launcher, row.ID); target != "" {
						rows[i].ID = target
					}
				}
			}
			if len(localChannels[ch.Name].Models) == 0 {
				localChannels[ch.Name] = hydrateChannelModels(ch, rows)
			}
		}
		for _, l := range stored {
			if l.Kind == proto.KindFallback || (l.Kind == "api" && !MessagesAPI(l.API)) || s.ScopeReason(l, dev.ID) != "" {
				continue
			}
			if !s.usableOnAsking(ctx, l, dev.ID, false) {
				d.skippedOwnService[execModelScope{machine: dev.ID, launcher: l.Name}] = true
				continue
			}
			channel := cmp.Or(l.Channel, l.Name)
			mr.Channels = execAdd(mr.Channels, channel)
			if ch, ok := d.Channels[channel]; ok {
				learnModels(ch, l.AgentType(), l.Name)
			}
		}
		var devSeen []proto.Launcher
		hasListedClaude := false
		for _, z := range seen {
			if z.MachineID != dev.ID {
				continue
			}
			mr.Known = len(z.Launchers) > 0 || z.Sync.SyncedAt != nil
			devSeen = append(devSeen, z.Launchers...)
			for _, l := range z.Launchers {
				if l.ReadonlyUnsupported {
					d.readonlyUnsupported[dev.ID] = execAdd(d.readonlyUnsupported[dev.ID], l.Name)
				}
				if l.Agent == "agy" && l.EnforceReadonly {
					d.enforcedReadonlyRuntimes[dev.ID] = execAdd(d.enforcedReadonlyRuntimes[dev.ID], "agy")
				}
				if l.Source == "persona" || proto.IsExternalLauncher(l.Name) {
					continue // a managed one is listed above; an external adapter is not a runtime
				}
				if !s.IsDiscoveredAllowed(ctx, dev.ID, l) {
					continue
				}
				if l.Name == "claude" {
					hasListedClaude = true
				}
				runtime := snapshotRuntime(l)
				addRuntime(runtime)
				channel, kind := snapshotChannel(l, runtime)
				mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, runtime), execAdd(mr.Channels, channel)
				ch, ok := d.Channels[channel]
				if !ok {
					ch = proto.ChannelSupply{Name: channel, Kind: kind, Runtime: runtime}
				}
				d.Channels[channel] = ch
				learnModels(ch, runtime, l.Name)
				// A wrapper named as its runtime keeps its shell channel and alias for what already names them, and
				// also serves native:<runtime>, unless a Persona-managed launcher owns the name.
				if _, managed := storedByName[l.Name]; !managed && wrapsOwnRuntime(l, runtime) {
					native := proto.NativeChannel(runtime)
					mr.Channels = execAdd(mr.Channels, native)
					nch, ok := d.Channels[native]
					if !ok {
						nch = proto.ChannelSupply{Name: native, Kind: proto.ChannelNative, Runtime: runtime}
					}
					d.Channels[native] = nch
					learnModels(nch, runtime, l.Name)
				}
				if _, taken := aliases[l.Name]; !taken {
					aliases[l.Name] = ExecAlias{Name: l.Name, Spec: proto.ExecutionSpec{Runtime: runtime, Channel: channel,
						Model: l.Model}}
				}
			}
		}
		// Match #4660 (machineLaunchersFrom / builtinClaude): a node omits plain claude from launchers.list when the
		// shell defines another Claude launcher, while node.info already reports claude_version.
		if !managedClaude && !hasListedClaude && strings.TrimSpace(dev.ClaudeVersion) != "" {
			channel := proto.NativeChannel("claude")
			addRuntime("claude")
			mr.Runtimes, mr.Channels = execAdd(mr.Runtimes, "claude"), execAdd(mr.Channels, channel)
			ch, ok := d.Channels[channel]
			if !ok {
				ch = proto.ChannelSupply{Name: channel, Kind: proto.ChannelNative, Runtime: "claude"}
			}
			d.Channels[channel] = ch
			learnModels(ch, "claude", "claude")
			if _, taken := aliases["claude"]; !taken {
				aliases["claude"] = ExecAlias{Name: "claude", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: channel}}
			}
		}
		d.Machines[dev.ID] = mr
		if purpose == "assistant" && mr.Known {
			picker := s.pickerLaunchersSeen(ctx, dev.ID, devSeen, false)
			if picker == nil {
				picker = []assistantwire.ConfiguredLauncher{}
			}
			if allowed, err := s.assistantProviders(ctx, dev.ID, picker); err == nil {
				d.assistantAllowed[dev.ID] = allowed
				rset := map[string]bool{}
				for _, pl := range picker {
					if allowed[pl.Name] {
						r := cmp.Or(pl.AgentType, pl.Agent)
						if r == "" {
							r = "claude"
						}
						rset[r] = true
					}
				}
				for _, sl := range stored {
					if allowed[sl.Name] {
						rset[sl.AgentType()] = true
					}
				}
				d.assistantRuntimes[dev.ID] = rset
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(aliases)) {
		d.Aliases = append(d.Aliases, aliases[name])
	}
	if computers {
		now := time.Now()
		for _, rec := range s.HealthRecords(ctx, "", "") {
			d.foldDispatchHealth(rec, now)
		}
	}
	d.Channels = RunnableRuntimes(d.Channels, d.Runtimes)
	// Keep the shared catalog hydrated for callers without a target machine. Machine-specific reads use their own rows.
	for _, id := range slices.Sorted(maps.Keys(d.machineChannels)) {
		for name, local := range d.machineChannels[id] {
			ch := d.Channels[name]
			if len(ch.Models) == 0 && len(local.Models) > 0 {
				d.unhydratedChannels[name] = ch
				ch.Models, ch.ModelPolicy = local.Models, local.ModelPolicy
				d.Channels[name] = ch
			}
		}
	}
	return d
}

// RunnableRuntimes is channels with each one's Runtimes computed from the declarations: its own runtime, or, for a
// managed channel of none, every managed runtime that speaks one of its protocols, by name.
func RunnableRuntimes(channels map[string]proto.ChannelSupply, runtimes map[string]proto.RuntimeCapability) map[string]proto.ChannelSupply {
	for name, ch := range channels {
		ch.Runtimes = nil
		switch {
		case ch.Runtime != "":
			ch.Runtimes = []string{ch.Runtime}
		case ch.Kind == proto.ChannelManaged:
			for _, r := range slices.Sorted(maps.Keys(runtimes)) {
				if rc := runtimes[r]; rc.Managed && slices.ContainsFunc(ch.Endpoints, rc.Speaks) {
					ch.Runtimes = append(ch.Runtimes, r)
				}
			}
		}
		channels[name] = ch
	}
	return channels
}

// catalog is the declarations as GET /api/v1/execution/catalog shows them, each list in name order.
func (d ExecDecl) catalog(machine string) proto.ExecutionCatalog {
	out := proto.ExecutionCatalog{Runtimes: []proto.RuntimeCapability{}, Channels: []proto.ChannelSupply{},
		Machines: []proto.MachineReadiness{}, Aliases: []proto.LauncherAlias{}}
	for _, name := range slices.Sorted(maps.Keys(d.Runtimes)) {
		out.Runtimes = append(out.Runtimes, d.Runtimes[name])
	}
	machines := slices.Sorted(maps.Keys(d.Machines))
	for _, name := range slices.Sorted(maps.Keys(d.Channels)) {
		out.Channels = append(out.Channels, d.channelOn(name, machine))
	}
	for _, id := range machines {
		out.Machines = append(out.Machines, d.Machines[id])
	}
	for _, a := range d.Aliases {
		out.Aliases = append(out.Aliases, proto.LauncherAlias{Launcher: a.Name, Spec: a.Spec})
	}
	return out
}

// HealthRecords retains sign-in history for recovery. Only recent evidence
// blocks dispatch, and only a native channel has a local sign-in.
func (d *ExecDecl) foldDispatchHealth(rec LauncherHealth, now time.Time) {
	if rec.Machine == "" {
		return
	}
	rt, channel := d.unhealthyPairOf(rec)
	if channel == "" {
		return
	}
	if rec.State == HealthNotLoggedIn {
		age := now.Sub(rec.CheckedAt)
		if rec.ChannelKind == proto.ChannelNative {
			if !(rec.SignedOut(now) && !rec.SignedOutAt.After(now)) && (rec.CheckedAt.IsZero() || age < 0 || age >= HealthSignedOutTrust) {
				return
			}
			if d.channelNotLoggedIn == nil {
				d.channelNotLoggedIn = map[string]map[string]bool{}
			}
			if d.channelNotLoggedIn[rec.Machine] == nil {
				d.channelNotLoggedIn[rec.Machine] = map[string]bool{}
			}
			d.channelNotLoggedIn[rec.Machine][channel] = true
			return
		}
		if rec.CheckedAt.IsZero() || age < 0 || age >= HealthStale {
			return
		}
	} else if !rec.Failing() || rec.AgyQuota() {
		return
	}
	if d.unhealthyPairs == nil {
		d.unhealthyPairs = map[string][][2]string{}
	}
	if d.unhealthyPairKinds == nil {
		d.unhealthyPairKinds = map[string][]string{}
	}
	kind := rec.Kind
	if rec.State == HealthNotLoggedIn && kind == "" {
		kind = ErrKindAuth
	}
	d.unhealthyPairs[rec.Machine] = append(d.unhealthyPairs[rec.Machine], [2]string{rt, channel})
	d.unhealthyPairKinds[rec.Machine] = append(d.unhealthyPairKinds[rec.Machine], kind)
	if d.unhealthyPairRoutes == nil {
		d.unhealthyPairRoutes = map[string][]LauncherHealth{}
	}
	var route LauncherHealth
	if rec.RouteModelOnly() {
		route = rec
	}
	d.unhealthyPairRoutes[rec.Machine] = append(d.unhealthyPairRoutes[rec.Machine], route)
}

// unhealthyPairOf maps one failing LauncherHealth record to the (runtime, channel) pair it affects,
// keeping the exact same health source as machines_list failing_launchers. Empty runtime marks the whole channel.
func (d ExecDecl) unhealthyPairOf(rec LauncherHealth) (string, string) {
	rt := strings.TrimSpace(rec.Agent)
	ch := strings.TrimSpace(rec.Channel)
	if a, ok := d.Alias(strings.TrimSpace(rec.Launcher)); ok {
		if ch == "" {
			ch = a.Spec.Channel
		}
		if rt == "" && strings.TrimSpace(rec.Launcher) != ch {
			rt = a.Spec.Runtime
		}
	}
	if ch == "" {
		if rt != "" && strings.TrimSpace(rec.Launcher) == rt {
			ch = proto.NativeChannel(rt)
		} else if l := strings.TrimSpace(rec.Launcher); l != "" {
			ch = proto.ShellChannel(l)
		}
	}
	return rt, ch
}
