package models

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The four-dimension execution model (docs/assistant/execution-spec.md): Runtime × Channel × Model × Effort, judged
// against three declarations the hub intersects at the time of asking: what each runtime declares it speaks
// (builtinRuntimeCaps, overridable through assistant.execution), what each channel declares it serves (a managed
// channel's own declaration, a managed launcher's provider, a computer's native sign-in or shell launcher), and what
// each computer is ready for (the launchers the hub last saw there, and the managed channels' device scopes). Nothing
// here names a channel, a gateway or a model: those come from the declarations.
//
// This file is pure: execDecl is built by execDecl (execution_decl.go) and judged here.

// startOnly are the settings a managed launcher gives a runtime only when it starts.
var startOnly = []string{"base_url", "key", "headers", "proxy"}

// BuiltinRuntimeCaps are the built-in adapters' own declarations: the protocols each runtime speaks to a gateway, how
// it takes an effort, the efforts it takes, what a running session switches without a restart, whether a restart on
// another channel resumes the same session and the model families it was made for. The list holds only the managed
// adapters Persona ships (claude, omp, codex, agy). A runtime that is not here — an external runtime such as pi, or a
// plugin's — declares itself in assistant.execution; until it does it runs only on its own sign-in or shell launchers,
// and launcher discovery still reports the runtime name a computer has.
//
// LiveSwitch is what each adapter was measured to do (docs/assistant/execution-spec.md "Runtime declarations"):
// Claude Code's stream-json takes control_request set_model (it probes the new model first and answers
// check_rejected, keeping the old one, when the probe fails) and apply_flag_settings{effortLevel} for the next turn,
// with no set_effort; Codex's app-server takes thread/settings/update{model, effort}; Antigravity's ACP takes
// session/set_model.
func BuiltinRuntimeCaps() []proto.RuntimeCapability {
	return []proto.RuntimeCapability{
		{Runtime: "claude", Protocols: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, EffortVia: proto.EffortCLIFlag,
			Efforts: slices.Clone(proto.EffortLevels), LiveSwitch: []string{"model", "effort"}, ResumeAcrossChannel: true,
			StartOnly: slices.Clone(startOnly), Families: []string{"claude"}, Managed: true},
		{Runtime: "omp", Protocols: []proto.WireProtocol{proto.ProtocolAnthropicMessages}, EffortVia: proto.EffortNone,
			StartOnly: slices.Clone(startOnly), Managed: true},
		{Runtime: "codex", Protocols: []proto.WireProtocol{proto.ProtocolOpenAIResponses}, EffortVia: proto.EffortCLIFlag,
			Efforts: slices.Clone(proto.CodexEffortLevels), LiveSwitch: []string{"model", "effort"}, ResumeAcrossChannel: true,
			StartOnly: slices.Clone(startOnly), Families: []string{"gpt"}, Managed: true},
		{Runtime: "agy", Protocols: []proto.WireProtocol{proto.ProtocolGeminiNative}, EffortVia: proto.EffortACPConfig,
			LiveSwitch: []string{"model"}, ResumeAcrossChannel: true, StartOnly: slices.Clone(startOnly), Families: []string{"gemini"}, Managed: true},
	}
}

// MergeRuntimeCaps is base with each of over replacing the declaration of its runtime (or added), by runtime name.
func MergeRuntimeCaps(base, over []proto.RuntimeCapability) map[string]proto.RuntimeCapability {
	out := map[string]proto.RuntimeCapability{}
	for _, list := range [][]proto.RuntimeCapability{base, over} {
		for _, c := range list {
			if c.Runtime = strings.TrimSpace(c.Runtime); c.Runtime != "" {
				out[c.Runtime] = c
			}
		}
	}
	return out
}

// ExecAlias is a launcher as the alias of one (runtime, channel) pair, with its default model and effort.
type ExecAlias struct {
	Name string              `json:"-"`
	Spec proto.ExecutionSpec `json:"-"`
}

// ExecDecl is the three declarations, and the launcher aliases that project them onto launchers.
type ExecDecl struct {
	Runtimes map[string]proto.RuntimeCapability `json:"-"`
	Channels map[string]proto.ChannelSupply     `json:"-"`
	Machines map[string]proto.MachineReadiness  `json:"-"`
	// Aliases are sorted by name, one per name.
	Aliases []ExecAlias `json:"-"`
	// purpose narrows validation when set (for example "assistant").
	purpose                 string
	storedLaunchers         map[string]bool
	assistantAllowed        map[string]map[string]bool
	assistantRuntimes       map[string]map[string]bool
	assistantGeneralAllowed map[string]bool
	// ClaudeOAuthManaged names managed Claude channels with no stored API key or env credentials (profile-bound OAuth
	// sign-in), which cannot share a private profile directory across channels on resume.
	ClaudeOAuthManaged map[string]bool `json:"-"`
	// channelNotLoggedIn tracks (machine -> native channel -> true) for native channels in the neutral not_logged_in
	// state. Installed runtimes stay in mr.Runtimes so managed channels on the same computer remain 100% allowed.
	channelNotLoggedIn map[string]map[string]bool
	// unhealthyPairs tracks (machine -> [][2]{runtime, channel}) from the same failing health source as machines_list.
	// unhealthyPairKinds stores the corresponding LauncherHealth.Kind for each entry in unhealthyPairs[machine].
	unhealthyPairs           map[string][][2]string
	unhealthyPairKinds       map[string][]string
	readonlyUnsupported      map[string][]string
	enforcedReadonlyRuntimes map[string][]string
	modelAliases             map[execModelScope]execModelAliases
	agyCatalogs              map[execModelScope][]proto.AgentModel
	failedModelProbes        map[execModelScope]bool
	noAliasContextMarker     map[string]bool
	machineChannels          map[string]map[string]proto.ChannelSupply
	unhydratedChannels       map[string]proto.ChannelSupply
	skippedOwnService        map[execModelScope]bool
	// unhealthyPairRoutes holds, for each entry in unhealthyPairs[machine], its record when that fails only on one
	// model (LauncherHealth.RouteModelOnly), else the zero record: a start asking for another model skips it.
	unhealthyPairRoutes map[string][]LauncherHealth
}

func (d ExecDecl) channelOn(channel, machine string) proto.ChannelSupply {
	ch := d.Channels[channel]
	if local, ok := d.machineChannels[machine][channel]; ok {
		ch.Models, ch.ModelPolicy = local.Models, local.ModelPolicy
	} else if base, ok := d.unhydratedChannels[channel]; ok && machine != "" {
		return base
	}
	return ch
}

// Alias is the launcher called name as an alias; false when there is none.
func (d ExecDecl) Alias(name string) (ExecAlias, bool) {
	i := slices.IndexFunc(d.Aliases, func(a ExecAlias) bool { return a.Name == name })
	if i < 0 {
		return ExecAlias{}, false
	}
	return d.Aliases[i], true
}

// launcherFor is the launcher alias that runs runtime on channel, the first by name, for the records and clients
// that still name launchers; "" when none does. With no alias on native:<runtime> it is the computer's own launcher
// named as the runtime, a wrapper on its shell channel (wrapsOwnRuntime). It never decides whether a combination runs.
func (d ExecDecl) launcherFor(runtime, channel string) string {
	for _, a := range d.Aliases {
		if a.Spec.Runtime == runtime && a.Spec.Channel == channel {
			return a.Name
		}
	}
	if runtime != "" && channel == proto.NativeChannel(runtime) {
		if a, ok := d.Alias(runtime); ok && a.Spec.Runtime == runtime && a.Spec.Channel == proto.ShellChannel(runtime) &&
			d.Channels[a.Spec.Channel].Kind == proto.ChannelExternalShell {
			return a.Name
		}
	}
	return ""
}

// specOfLauncher is the four dimensions a launcher stands for, with model and effort as given (empty: the alias's
// defaults are not filled in, so a pick keeps following the launcher's own default); false for an unknown launcher.
func (d ExecDecl) specOfLauncher(launcher, model, effort string) (proto.ExecutionSpec, bool) {
	a, ok := d.Alias(launcher)
	if !ok {
		return proto.ExecutionSpec{}, false
	}
	return proto.ExecutionSpec{Runtime: a.Spec.Runtime, Channel: a.Spec.Channel, Model: model, Effort: effort}, true
}

// ExecReason is one reason of a verdict, worded later in the request's language.
type ExecReason struct {
	Code proto.CombinationReasonCode `json:"-"`
	dim  string
	args i18n.Args
}

// ExecVerdict is a judgement before it is worded.
type ExecVerdict struct {
	Spec       proto.ExecutionSpec `json:"-"`
	Tier       proto.EdgeTier      `json:"-"`
	Protocol   proto.WireProtocol  `json:"-"`
	WireModel  string              `json:"-"`
	WireEffort string              `json:"-"`
	// Folded: the effort is wireModel's suffix, so the runtime gets none of its own.
	Folded       bool                  `json:"-"`
	Launcher     string                `json:"-"`
	Reasons      []ExecReason          `json:"-"`
	Alternatives []proto.ExecutionSpec `json:"-"`
}

func (v *ExecVerdict) add(code proto.CombinationReasonCode, dim string, args i18n.Args) {
	v.Reasons = append(v.Reasons, ExecReason{Code: code, dim: dim, args: args})
}

// Blocked: some reason blocks it.
func (v ExecVerdict) Blocked() bool {
	return slices.ContainsFunc(v.Reasons, func(r ExecReason) bool { return r.Code.Blocks() })
}

// Level is the judgement.
func (v ExecVerdict) Level() proto.CombinationLevel {
	switch {
	case v.Blocked():
		return proto.CombinationBlocked
	case len(v.Reasons) > 0:
		return proto.CombinationNotice
	}
	return proto.CombinationAllowed
}

// Recommended: it belongs in the everyday recommendations (not blocked, not an experimental bridge).
func (v ExecVerdict) Recommended() bool {
	return !v.Blocked() && v.Tier != proto.EdgeBridgedExperimental
}

// Rank orders runnable verdicts, best first: silent before noticed, then by edge tier.
func (v ExecVerdict) Rank() int {
	r := v.Tier.Rank()
	if v.Level() == proto.CombinationNotice {
		r += 10
	}
	return r
}

func (r ExecReason) messageKey() string {
	if r.Code == proto.ReasonNotAssistantCapable && r.args["machine"] == "" {
		return "assistant-execution.reason_not_assistant_capable_general"
	}
	return "assistant-execution.reason_" + string(r.Code)
}

// Err is the first blocking reason as an error worded in the caller's language; nil when it runs.
func (v ExecVerdict) Err() error {
	for _, r := range v.Reasons {
		if r.Code.Blocks() {
			return i18n.Err(r.messageKey(), r.args)
		}
	}
	return nil
}

// ProtoVerdict is the verdict worded in lang, blocking reasons first.
func (v ExecVerdict) ProtoVerdict(lang i18n.Lang) proto.CombinationVerdict {
	out := proto.CombinationVerdict{Spec: v.Spec, Level: v.Level(), Tier: v.Tier, Protocol: v.Protocol, WireModel: v.WireModel,
		WireEffort: v.WireEffort, Recommended: v.Recommended(), Alternatives: v.Alternatives}
	reasons := slices.Clone(v.Reasons)
	slices.SortStableFunc(reasons, func(a, b ExecReason) int {
		return cmp.Compare(blockOrder(a.Code), blockOrder(b.Code))
	})
	for _, r := range reasons {
		out.Reasons = append(out.Reasons, proto.CombinationReason{Code: r.Code, Dimension: r.dim,
			Text: i18n.T(lang, r.messageKey(), r.args)})
	}
	return out
}

func blockOrder(c proto.CombinationReasonCode) int {
	if c.Blocks() {
		return 0
	}
	return 1
}

// SplitEffortSuffix reads id as "<base>-<effort>" when its last part is a thinking level (none aside).
func SplitEffortSuffix(id string) (base, effort string, ok bool) {
	return proto.SplitModelEffortSuffix(id)
}

// channelModels is a provider's model list by canonical id: a listed id that is another listed id with a thinking
// level appended ("m-high" beside "m") is that model at that effort, not a model of its own, and the upstream then
// takes the effort as the suffix over protocol (effortVariants). A base only its variants name ("m-low" and "m-high",
// no "m") is listed as the model with its first variant's name and windows.
func channelModels(models []proto.ProviderModel, protocol proto.WireProtocol) []proto.ChannelModel {
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.ID
	}
	variants := effortVariants(ids)
	var out []proto.ChannelModel
	suffixed := map[string][]string{}
	named := map[string]bool{}
	for _, m := range models {
		if v, ok := variants[m.ID]; ok {
			suffixed[v.base] = append(suffixed[v.base], v.effort)
			if !slices.Contains(ids, v.base) && !named[v.base] {
				named[v.base] = true
				out = append(out, proto.ChannelModel{Canonical: v.base, Name: withoutEffortName(m.Name, v.effort),
					ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens})
			}
			continue
		}
		cm := proto.ChannelModel{Canonical: m.ID, Name: m.Name,
			ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens}
		if m.NoEffort {
			cm.EffortWire = &proto.EffortWire{Via: proto.EffortNone}
		} else {
			efforts := m.Efforts
			if len(m.AllEfforts) > 0 {
				efforts = m.AllEfforts
			}
			cm.Efforts = slices.Clone(efforts)
			cm.DefaultEffort = m.DefaultEffort
		}
		out = append(out, cm)
	}
	for i := range out {
		extra, ok := suffixed[out[i].Canonical]
		if !ok {
			continue
		}
		out[i].Efforts = proto.ProjectEfforts(append(out[i].Efforts, extra...), proto.EffortWords)
		if named[out[i].Canonical] && out[i].DefaultEffort == "" {
			// the upstream serves only the suffixed ids: an effort is always sent, the strongest everyday one first
			out[i].DefaultEffort = variantDefaultEffort(out[i].Efforts)
		}
		if protocol != "" {
			if out[i].EffortWire != nil && out[i].EffortWire.Via == proto.EffortNone {
				out[i].EffortWire = nil
			}
			out[i].Edges = []proto.ChannelEdge{{Protocol: protocol, Tier: synthesizedEdgeTier(protocol, out[i]), EffortVia: proto.EffortModelSuffix}}
		} else {
			out[i].EffortWire = &proto.EffortWire{Via: proto.EffortModelSuffix}
		}
	}
	return out
}

// protocolNativeFamily is the model family a wire protocol was designed for, or "" for generic/multi-family protocols.
func protocolNativeFamily(p proto.WireProtocol) string {
	switch p {
	case proto.ProtocolAnthropicMessages:
		return "claude"
	case proto.ProtocolOpenAIResponses:
		return "gpt"
	case proto.ProtocolGeminiNative:
		return "gemini"
	}
	return ""
}

// synthesizedEdgeTier is the tier of an edge synthesized by channelModels for a flat managed launcher's suffixed model:
// native when the model belongs to the protocol's own family (or its family is unknown), and bridged_experimental when
// a model of another family rides over that protocol (for example Gemini over Anthropic Messages).
func synthesizedEdgeTier(p proto.WireProtocol, m proto.ChannelModel) proto.EdgeTier {
	if native := protocolNativeFamily(p); native != "" {
		if fam := proto.ModelFamily(m, m.Canonical); fam != "" && fam != native {
			return proto.EdgeBridgedExperimental
		}
	}
	return proto.EdgeNative
}

// effortVariant is a model id read as another model at a thinking level ("m-high": m at high).
type effortVariant struct{ base, effort string }

// effortVariants are the ids of a list that are another model at a thinking level, by id: "<base>-<level>" where the
// list has base too, or where at least two ids name base at different levels ("m-low", "m-high"). One id alone with a
// level-like ending ("m-high" and nothing else of m) is a model of its own: nothing is guessed from one name.
func effortVariants(ids []string) map[string]effortVariant {
	listed := map[string]bool{}
	for _, id := range ids {
		listed[id] = true
	}
	levels := map[string]map[string]bool{}
	for _, id := range ids {
		if base, effort, ok := SplitEffortSuffix(id); ok {
			if levels[base] == nil {
				levels[base] = map[string]bool{}
			}
			levels[base][effort] = true
		}
	}
	out := map[string]effortVariant{}
	for _, id := range ids {
		if base, effort, ok := SplitEffortSuffix(id); ok && (listed[base] || len(levels[base]) > 1) {
			out[id] = effortVariant{base: base, effort: effort}
		}
	}
	return out
}

// variantDefaultEffort is the effort a model only its suffixed ids serve runs at when none is picked: high when it has
// it, else its strongest.
func variantDefaultEffort(efforts []string) string {
	if slices.Contains(efforts, "high") {
		return "high"
	}
	if len(efforts) == 0 {
		return ""
	}
	return efforts[len(efforts)-1]
}

// withoutEffortName is a variant's display name without its level ("Gemini 4 Neon (xhigh)", "Gemini 4 Neon XHigh" →
// "Gemini 4 Neon"); "" for a name that is its id or does not end in it.
func withoutEffortName(name, effort string) string {
	n := strings.TrimSpace(name)
	lower := strings.ToLower(n)
	for _, tail := range []string{"(" + effort + ")", "[" + effort + "]", effort} {
		if rest, ok := strings.CutSuffix(lower, tail); ok && rest != lower {
			if out := strings.TrimRight(n[:len(rest)], " -_·("); out != "" {
				return out
			}
		}
	}
	return ""
}

// FindModel is the model of ch that id names, and the effort id carries as a suffix ("" when none); listed is false
// when ch lists no such model (or no models at all).
func FindModel(ch proto.ChannelSupply, id string) (m proto.ChannelModel, suffixEffort string, listed bool) {
	if id == "" {
		return proto.ChannelModel{}, "", false
	}
	if m, ok := ch.Model(id); ok {
		return m, "", true
	}
	if base, effort, ok := SplitEffortSuffix(id); ok {
		if m, ok := ch.Model(base); ok {
			return m, effort, true
		}
	}
	return proto.ChannelModel{}, "", false
}

// edgesOf are the protocols ch serves m over: the model's own declaration, else every endpoint of the channel, as
// its only protocol (native) or one of several (a stable bridge, unless the channel says otherwise per model).
func edgesOf(ch proto.ChannelSupply, m proto.ChannelModel) []proto.ChannelEdge {
	if len(m.Edges) > 0 {
		return m.Edges
	}
	tier := proto.EdgeBridgedStable
	if len(ch.Endpoints) == 1 {
		tier = proto.EdgeNative
	}
	out := make([]proto.ChannelEdge, 0, len(ch.Endpoints))
	for _, p := range ch.Endpoints {
		out = append(out, proto.ChannelEdge{Protocol: p, Tier: tier})
	}
	return out
}

// bestEdge is the best edge of m on ch that rc speaks: the best tier, then the runtime's preferred protocol.
func bestEdge(rc proto.RuntimeCapability, ch proto.ChannelSupply, m proto.ChannelModel) (proto.ChannelEdge, bool) {
	var best proto.ChannelEdge
	found := false
	for _, e := range edgesOf(ch, m) {
		if !rc.Speaks(e.Protocol) {
			continue
		}
		if !found || e.Tier.Rank() < best.Tier.Rank() ||
			e.Tier.Rank() == best.Tier.Rank() && slices.Index(rc.Protocols, e.Protocol) < slices.Index(rc.Protocols, best.Protocol) {
			best, found = e, true
		}
	}
	return best, found
}

// clampEffort is effort as one of supported takes it: itself when listed (or when nothing is listed), else the
// strongest listed level below it, else the weakest listed one.
func clampEffort(effort string, supported []string) string {
	return proto.ClampEffort(effort, supported)
}

func protocolList(ps []proto.WireProtocol) string {
	if len(ps) == 0 {
		return "-"
	}
	words := make([]string, len(ps))
	for i, p := range ps {
		words[i] = string(p)
	}
	return strings.Join(words, ", ")
}

// Judge is the verdict of exactly in (every dimension it names; an empty model is the channel's default, an empty
// effort the model's) on machine ("" judges no readiness). What runs is computed from the declarations alone: the
// runtime's protocols against the channel's, the channel's model policy, the model's family against the runtime's,
// and the computer's readiness.
func (d ExecDecl) Judge(in proto.ExecutionSpec, machine string) ExecVerdict {
	return d.judgeOn(in, machine, "", true)
}

// judgeOn also projects legacy launcher picks and outgoing turns, where the caller checks readiness separately.
func (d ExecDecl) judgeOn(in proto.ExecutionSpec, machine, launcher string, readiness bool) ExecVerdict {
	s := in.Trimmed()
	v := ExecVerdict{Spec: s}
	rc, ok := d.Runtimes[s.Runtime]
	if !ok {
		v.add(proto.ReasonRuntimeUnknown, "runtime", i18n.Args{"runtime": s.Runtime})
		return v
	}
	declared, ok := d.Channels[s.Channel]
	if !ok {
		v.add(proto.ReasonChannelUnknown, "channel", i18n.Args{"channel": s.Channel})
		return v
	}
	ch := d.channelOn(s.Channel, machine)
	launcher = cmp.Or(launcher, d.launcherFor(s.Runtime, s.Channel))
	label := cmp.Or(ch.DisplayName, ch.Name)
	if readiness && d.skippedOwnService[execModelScope{machine: machine, launcher: launcher}] {
		v.add(proto.ReasonChannelOutOfScope, "channel", i18n.Args{"channel": label, "machine": cmp.Or(d.Machines[machine].Name, machine)})
		return v
	}
	// "default" is a UI placeholder unless this channel explicitly offers that ID.
	if s.Model == "default" {
		if _, _, listed := FindModel(ch, s.Model); !listed {
			s.Model, v.Spec.Model = "", ""
		}
	}
	m, suffixEffort, listed := FindModel(ch, s.Model)
	if base, ok := d.unhydratedChannels[s.Channel]; ok {
		declared = base
	}
	if _, exact := declared.Model(s.Model); s.Runtime == "claude" && !exact && claudePickAlias(s.Model) != "" {
		target, conflict := d.modelAlias(machine, launcher, s.Model)
		if conflict {
			v.add(proto.ReasonModelNotOffered, "model", i18n.Args{"channel": label, "model": s.Model})
			return v
		}
		if target != "" {
			m, suffixEffort, listed = FindModel(ch, target)
			v.Spec.Model = target
		}
	}
	if listed {
		v.Spec.Model = m.Canonical
		if v.Spec.Effort == "" {
			v.Spec.Effort = suffixEffort
		}
	}
	if s.Model != "" && !listed && proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) == proto.ModelPolicyFixed {
		v.Spec.Model = s.Model
		v.add(proto.ReasonModelNotOffered, "model", i18n.Args{"channel": label, "model": s.Model})
		return v
	}
	if ch.Runtime != "" && ch.Runtime != s.Runtime {
		v.add(proto.ReasonNoCommonProtocol, "channel", i18n.Args{"runtime": s.Runtime, "channel": label,
			"needs": protocolList(rc.Protocols), "offers": ch.Runtime})
		return v
	}
	var edge proto.ChannelEdge
	if ch.Kind == proto.ChannelManaged {
		if ch.Runtime == "" && !rc.Managed {
			v.add(proto.ReasonRuntimeUnmanaged, "runtime", i18n.Args{"runtime": s.Runtime, "channel": label})
			return v
		}
		e, ok := bestEdge(rc, ch, m)
		if !ok {
			offers := ch.Endpoints
			if listed && len(m.Edges) > 0 {
				offers = nil
				for _, x := range m.Edges {
					offers = append(offers, x.Protocol)
				}
			}
			v.add(proto.ReasonNoCommonProtocol, "channel", i18n.Args{"runtime": s.Runtime, "channel": label,
				"needs": protocolList(rc.Protocols), "offers": protocolList(offers)})
			return v
		}
		if len(m.Edges) == 0 && len(rc.Families) > 0 && e.Tier.Rank() < proto.EdgeBridgedExperimental.Rank() {
			// a model of another family than the runtime's, over an edge the channel did not declare for it
			if fam := proto.ModelFamily(m, v.Spec.Model); fam != "" && !slices.Contains(rc.Families, fam) {
				e.Tier = proto.EdgeBridgedExperimental
			}
		}
		edge, v.Tier, v.Protocol = e, e.Tier, e.Protocol
		if s.Model != "" && !listed {
			v.add(proto.ReasonModelUnlisted, "model", i18n.Args{"channel": label, "model": s.Model})
		}
	} else {
		v.Tier = proto.EdgeNative
	}
	if v.Tier == proto.EdgeBridgedExperimental {
		v.add(proto.ReasonBridgedExperimental, "channel", i18n.Args{"channel": label})
	}
	for _, w := range edge.Warnings {
		v.add(proto.ReasonBridgeWarning, "channel", i18n.Args{"warning": i18n.Verbatim(w)})
	}
	// A shared channel can take separate effort on one runtime while another
	// offers only concrete variants. Project only this machine's selected launcher.
	var match proto.CatalogModelMatch
	if rows := d.agyCatalogs[execModelScope{machine: machine, launcher: launcher}]; s.Runtime == "agy" && len(rows) > 0 {
		match = proto.ResolveCatalogModelEffort(rows, cmp.Or(edge.WireModel, v.Spec.Model), v.Spec.Effort, proto.CatalogResolveOptions{AllowDefaultEffort: true})
	}
	wire, suffixed := suffixWire(m, edge)
	v.WireModel = cmp.Or(edge.WireModel, v.Spec.Model)
	if match.Matched {
		v.WireModel, v.WireEffort, v.Folded = match.ConcreteModel, match.WireEffort, match.Folded
	} else if match.EffortUnsupported {
		// Preserve the unsupported request for the pick refusal or switch projection.
		v.WireEffort = v.Spec.Effort
	} else if e := v.Spec.Effort; e != "" && e != "auto" {
		supported := rc.Efforts
		if listed && len(m.Efforts) > 0 {
			supported = m.Efforts
		}
		switch {
		case suffixed:
			v.WireEffort = clampEffort(e, supported)
		case rc.EffortVia == proto.EffortNone || listed && m.EffortWire != nil && m.EffortWire.Via == proto.EffortNone:
			v.add(proto.ReasonEffortIgnored, "effort", i18n.Args{"runtime": s.Runtime, "effort": e})
		default:
			v.WireEffort = clampEffort(e, supported)
		}
		if v.WireEffort != "" && v.WireEffort != e {
			v.add(proto.ReasonEffortClamped, "effort", i18n.Args{"model": cmp.Or(v.Spec.Model, label), "effort": e,
				"clamped": v.WireEffort})
		}
	}
	if !match.Matched && !match.EffortUnsupported && suffixed && v.WireEffort != "" && v.Spec.Model != "" {
		// the effort is the model id's suffix: the runtime gets the suffixed id and no effort of its own
		v.WireModel, v.WireEffort, v.Folded = wire.WireModel(v.WireModel, v.WireEffort), "", true
	}
	v.Launcher = launcher
	if readiness && machine != "" {
		d.judgeMachine(&v, ch, label, machine)
	}
	if d.purpose == "assistant" && !v.Blocked() {
		d.judgeAssistant(&v, machine)
	}
	return v
}

// judgeAssistant blocks runtimes/launchers that cannot run Persona assistant chats on machine (or in general).
func (d ExecDecl) judgeAssistant(v *ExecVerdict, machine string) {
	if machine != "" {
		mr, ok := d.Machines[machine]
		if ok && mr.Known {
			allowed := d.assistantAllowed[machine]
			runtimes := d.assistantRuntimes[machine]
			fit := false
			if v.Launcher != "" {
				fit = allowed[v.Launcher]
			} else {
				fit = runtimes[v.Spec.Runtime]
			}
			if !fit {
				v.add(proto.ReasonNotAssistantCapable, "runtime", i18n.Args{
					"runtime": v.Spec.Runtime,
					"machine": cmp.Or(mr.Name, machine),
				})
			}
			return
		}
	}
	if v.Launcher != "" && d.storedLaunchers[v.Launcher] {
		if !d.assistantGeneralAllowed[v.Launcher] {
			v.add(proto.ReasonNotAssistantCapable, "runtime", i18n.Args{"runtime": v.Spec.Runtime, "machine": ""})
		}
		return
	}
	if !slices.Contains([]string{"claude", "codex", "agy"}, v.Spec.Runtime) {
		v.add(proto.ReasonNotAssistantCapable, "runtime", i18n.Args{"runtime": v.Spec.Runtime, "machine": ""})
	}
}

// suffixWire is how a channel takes m's effort when it is a model id suffix: the model's own declaration, else the
// edge's; false when the effort goes in the runtime's own setting.
func suffixWire(m proto.ChannelModel, edge proto.ChannelEdge) (proto.EffortWire, bool) {
	if m.EffortWire != nil {
		return *m.EffortWire, m.EffortWire.Via == proto.EffortModelSuffix
	}
	if edge.EffortVia == proto.EffortModelSuffix || slices.ContainsFunc(m.Edges, func(e proto.ChannelEdge) bool {
		return e.Protocol == edge.Protocol && e.EffortVia == proto.EffortModelSuffix
	}) {
		return proto.EffortWire{Via: proto.EffortModelSuffix}, true
	}
	return proto.EffortWire{}, false
}

// judgeMachine adds what machine's readiness says of v.
func (d ExecDecl) judgeMachine(v *ExecVerdict, ch proto.ChannelSupply, label, machine string) {
	mr, ok := d.Machines[machine]
	if !ok {
		v.add(proto.ReasonMachineUnknown, "machine", i18n.Args{"machine": machine})
		return
	}
	name := cmp.Or(mr.Name, machine)
	if !mr.Online {
		v.add(proto.ReasonMachineOffline, "machine", i18n.Args{"machine": name})
	}
	if ch.Kind == proto.ChannelManaged && !slices.Contains(mr.Channels, ch.Name) {
		v.add(proto.ReasonChannelOutOfScope, "channel", i18n.Args{"channel": label, "machine": name})
	}
	hasRuntime := slices.Contains(mr.Runtimes, v.Spec.Runtime)
	hasChannel := ch.Kind == proto.ChannelManaged || slices.Contains(mr.Channels, ch.Name)
	if !mr.Known {
		if hasRuntime && hasChannel {
			return
		}
		v.add(proto.ReasonReadinessUnknown, "machine", i18n.Args{"machine": name})
		return
	}
	if !hasRuntime {
		v.add(proto.ReasonRuntimeNotReady, "runtime", i18n.Args{"runtime": v.Spec.Runtime, "machine": name})
		return
	}
	if ch.Kind == proto.ChannelNative && d.channelNotLoggedIn[machine][ch.Name] {
		v.add(proto.ReasonChannelNotLoggedIn, "channel", i18n.Args{"runtime": v.Spec.Runtime, "channel": label, "machine": name})
		return
	}
	if !hasChannel {
		v.add(proto.ReasonChannelNotReady, "channel", i18n.Args{"runtime": v.Spec.Runtime, "machine": name})
	}
}

// execPair is one (runtime, channel) the declarations run.
type execPair struct{ runtime, channel string }

// pairs are every (runtime, channel) the declarations run, by channel then runtime name: each channel with every
// runtime that runs on it (its own, or for a managed channel each managed runtime that speaks one of its protocols).
func (d ExecDecl) pairs() []execPair {
	var out []execPair
	for _, name := range slices.Sorted(maps.Keys(d.Channels)) {
		for _, r := range slices.Sorted(slices.Values(d.Channels[name].Runtimes)) {
			out = append(out, execPair{runtime: r, channel: name})
		}
	}
	return out
}

// Resolve judges in with its empty runtime or channel filled as the hub would run it: of the runtimes × channels
// that agree with what in names, the best one that runs (silent before noticed, the better edge, then by channel and
// runtime name). With every dimension named, or nothing that runs, it is in's own verdict (or the first candidate's),
// with alternatives when blocked.
func (d ExecDecl) Resolve(in proto.ExecutionSpec, machine string) ExecVerdict {
	s := in.Trimmed()
	if s.Runtime == "" || s.Channel == "" {
		var best, first *ExecVerdict
		for _, a := range d.pairs() {
			if s.Runtime != "" && a.runtime != s.Runtime || s.Channel != "" && a.channel != s.Channel {
				continue
			}
			c := s
			c.Runtime, c.Channel = a.runtime, a.channel
			v := d.Judge(c, machine)
			if first == nil {
				first = &v
			}
			if !v.Blocked() && (best == nil || v.Rank() < best.Rank()) {
				best = &v
			}
		}
		if best != nil {
			return *best
		}
		if first != nil {
			s = first.Spec
		}
	}
	v := d.Judge(s, machine)
	if v.Blocked() {
		v.Alternatives = d.alternatives(v.Spec, machine)
	}
	return v
}

// maxAlternatives bounds a blocked verdict's suggestions.
const maxAlternatives = 3

// alternatives are up to maxAlternatives combinations that run the same model and effort instead of s: other
// (runtime, channel) pairs, the ones sharing a dimension with s first, then the better verdict.
func (d ExecDecl) alternatives(s proto.ExecutionSpec, machine string) []proto.ExecutionSpec {
	type alt struct {
		spec proto.ExecutionSpec
		near int
		rank int
	}
	var alts []alt
	for _, a := range d.pairs() {
		if a.runtime == s.Runtime && a.channel == s.Channel {
			continue
		}
		c := s
		c.Runtime, c.Channel = a.runtime, a.channel
		if slices.ContainsFunc(alts, func(x alt) bool { return x.spec.Runtime == c.Runtime && x.spec.Channel == c.Channel }) {
			continue
		}
		v := d.Judge(c, machine)
		if v.Blocked() {
			continue
		}
		near := 1
		if a.runtime == s.Runtime || a.channel == s.Channel {
			near = 0
		}
		alts = append(alts, alt{spec: v.Spec, near: near, rank: v.Rank()})
	}
	slices.SortStableFunc(alts, func(a, b alt) int {
		return cmp.Or(cmp.Compare(a.near, b.near), cmp.Compare(a.rank, b.rank))
	})
	var out []proto.ExecutionSpec
	for _, a := range alts {
		if len(out) == maxAlternatives {
			break
		}
		out = append(out, a.spec)
	}
	return out
}
