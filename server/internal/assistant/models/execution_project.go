package models

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The execution identity (docs/assistant/execution-spec.md "Execution identity"): a conversation's pick, a tier's
// candidates and a logical segment are the four dimensions, the model canonical. A launcher is only the alias that runs
// a (runtime, channel) pair: a record that names one alone (an older client, `personad launch`) is translated into its
// spec once, where it comes in, and the alias and the upstream's model id are made again where a turn goes out to a
// computer (execTurnOf). A launcher no declaration stands for (a computer's own, an external adapter) is kept as it is.

// ProjectTiers fills, in every tier, each candidate naming a runtime or a channel: its empty dimensions as the hub
// would run them and the alias that runs them. One naming only a launcher is kept as saved (it is read as its alias's
// spec where it runs). A combination that cannot run is refused with why.
func (s *Component) ProjectTiers(ctx context.Context, tiers map[string]ModelTier) error {
	var d *ExecDecl
	for name, t := range tiers {
		list := slices.Clone(t.List())
		changed := false
		for i, c := range list {
			if c.Runtime == "" && c.Channel == "" { // a preset that names only a launcher stays as its owner saved it
				continue
			}
			if d == nil {
				decl := s.ExecDecl(ctx)
				d = &decl
			}
			next, err := d.ProjectSpec(c.Launcher, proto.ExecutionSpec{Runtime: c.Runtime, Channel: c.Channel, Model: c.Model, Effort: c.Effort}, "")
			if err != nil {
				return err
			}
			if next.Launcher == c.Launcher && next.Spec.Runtime == c.Runtime && next.Spec.Channel == c.Channel {
				continue
			}
			list[i].Launcher, list[i].Runtime, list[i].Channel = next.Launcher, next.Spec.Runtime, next.Spec.Channel
			changed = true
		}
		if !changed {
			continue
		}
		if len(t.Candidates) > 0 {
			t.Candidates = list
		}
		t.SetFirst(list[0])
		tiers[name] = t
	}
	return nil
}

// ReprojectCandidates is list with each candidate that keeps a runtime and channel run on the alias that runs them
// now: the spec is what it runs, the launcher it was saved with only a name that may have changed since. Candidates
// without them are left as they are, and nothing is read when none has them.
func (s *Component) ReprojectCandidates(ctx context.Context, list []TierCandidate) []TierCandidate {
	if !slices.ContainsFunc(list, func(c TierCandidate) bool { return c.Runtime != "" && c.Channel != "" }) {
		return list
	}
	d := s.ExecDecl(ctx)
	out := slices.Clone(list)
	for i, c := range out {
		if c.Runtime == "" || c.Channel == "" {
			continue
		}
		if l := d.launcherFor(c.Runtime, c.Channel); l != "" {
			out[i].Launcher = l
		}
	}
	return out
}

// projected is a record's spec and the alias that runs it.
type projected struct {
	Spec     proto.ExecutionSpec `json:"-"`
	Launcher string              `json:"-"`
}

// ProjectSpec is the spec a record runs and its alias: with a runtime or a channel, spec with its empty dimensions
// filled as the hub would run it on machine ("" for none), refused when it cannot run or no alias runs it; with only
// a launcher, the spec that alias stands for (as given, for a launcher none stands for). The model stays as asked,
// made canonical when the channel lists it.
func (d ExecDecl) ProjectSpec(launcher string, spec proto.ExecutionSpec, machine string) (projected, error) {
	spec = spec.Trimmed()
	if spec.Runtime == "" && spec.Channel == "" {
		got, ok := d.specOfLauncher(launcher, spec.Model, spec.Effort)
		if !ok {
			if spec.Model == "default" {
				spec.Model = ""
			} // an unreported launcher has no declaration making this a real ID
			return projected{Spec: spec, Launcher: launcher}, nil
		}
		if got.Model != "" {
			v := d.judgeOn(got, machine, launcher, false)
			if got.Runtime == "claude" && claudePickAlias(got.Model) != "" && len(v.Reasons) != 0 && v.Reasons[0].Code == proto.ReasonModelNotOffered {
				return projected{}, v.Err()
			}
			got.Model = v.Spec.Model
		}
		return projected{Spec: got, Launcher: launcher}, nil
	}
	v := d.Resolve(spec, machine)
	if v.Blocked() {
		return projected{}, v.Err()
	}
	if v.Launcher == "" {
		return projected{}, i18n.Err("assistant-execution.err_no_alias", i18n.Args{"runtime": v.Spec.Runtime, "channel": v.Spec.Channel})
	}
	return projected{Spec: v.Spec, Launcher: v.Launcher}, nil
}

// ProjectPick is in as the spec it runs on the conversation's computer, with the alias that runs it there
// (projectSpec): the model stays canonical, never the upstream's id.
func (c *Component) ProjectPick(ctx context.Context, sid, machine string, in proto.ModelPick) (proto.ModelPick, error) {
	if proto.IsExternalLauncher(in.Launcher) && strings.TrimSpace(in.Runtime) == "" && strings.TrimSpace(in.Channel) == "" {
		return in, nil
	}
	on := c.host.LogicalExecutionMachine(ctx, c.host.ConversationMachine(ctx, sid, machine), sid)
	d := c.ExecDecl(WithLauncherPurpose(ctx, "assistant"))
	var launcher string
	switch {
	case in.Runtime == "" && in.Channel == "":
		launcher = in.Launcher
	case in.Channel != "":
		runtime := cmp.Or(in.Runtime, d.Channels[in.Channel].Runtime)
		launcher = d.launcherFor(runtime, in.Channel)
	}
	if d.skippedOwnService[execModelScope{machine: on, launcher: launcher}] {
		if l, ok := c.ManagedNamed(ctx, launcher); ok {
			return in, c.ownServiceErr(ctx, c.host.Lang(ctx), l, on)
		}
	}
	p, err := d.ProjectSpec(in.Launcher, proto.ExecutionSpec{Runtime: in.Runtime, Channel: in.Channel, Model: in.Model, Effort: in.Effort}, on)
	if err != nil {
		return in, err
	}
	runtime := p.Spec.Runtime
	if runtime == "" && p.Launcher != "" {
		runtime = c.LauncherAgent(WithUnhidden(ctx, p.Launcher), on, p.Launcher)
	}
	p.Spec.Model, p.Spec.Effort = c.normalizeAgyVariantOn(ctx, on, p.Launcher, runtime, p.Spec.Model, p.Spec.Effort, false)
	in.Launcher, in.Runtime, in.Channel, in.Model, in.Effort = p.Launcher, p.Spec.Runtime, p.Spec.Channel, p.Spec.Model, p.Spec.Effort
	return in, nil
}

// ProjectSwitchSpec projects a conversation switch target on machine using assistant-purpose cached rows, resolves
// machine-scoped model aliases for launcher-only switches too, and clamps known cross-engine carryover efforts so
// switching between runtimes (such as Codex minimal/ultra to Claude) is not rejected during preparation.
func (c *Component) ProjectSwitchSpec(ctx context.Context, machine, launcher string, spec proto.ExecutionSpec) (string, proto.ExecutionSpec, error) {
	launcher = strings.TrimSpace(launcher)
	spec = spec.Trimmed()
	if (proto.IsExternalLauncher(launcher) && spec.Runtime == "" && spec.Channel == "") || (launcher == "" && spec.Runtime == "" && spec.Channel == "") {
		return launcher, spec, nil
	}
	got, err := c.ExecDecl(WithLauncherPurpose(ctx, "assistant")).ProjectSpec(launcher, spec, machine)
	if err != nil {
		return launcher, spec, err
	}
	runtime := got.Spec.Runtime
	if runtime == "" && got.Launcher != "" {
		runtime = c.LauncherAgent(WithUnhidden(ctx, got.Launcher), machine, got.Launcher)
	}
	got.Spec.Effort = SanitizeSwitchEffort(runtime, got.Spec.Effort)
	got.Spec.Model, got.Spec.Effort = c.normalizeAgyVariantOn(ctx, machine, got.Launcher, runtime, got.Spec.Model, got.Spec.Effort, true)
	return got.Launcher, got.Spec, nil
}

// SanitizeSwitchEffort adapts a known effort level carried over from another runtime into the target engine's accepted
// range. Unknown effort words are left unchanged so invalid inputs still fail validation.
func SanitizeSwitchEffort(runtimeOrEngine, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" || effort == "auto" {
		return effort
	}
	kind := proto.AssistantEngineKind(strings.TrimSpace(runtimeOrEngine))
	if kind == "" {
		kind = AssistantKind(strings.TrimSpace(runtimeOrEngine))
	}
	switch kind {
	case "claude", "agy":
		if slices.Contains(proto.EffortLevels, effort) {
			return effort
		}
		if effort == "none" {
			return ""
		}
		if slices.Contains(proto.EffortWords, effort) {
			return clampEffort(effort, proto.EffortLevels)
		}
	case "codex":
		if slices.Contains(proto.CodexEffortLevels, effort) {
			return effort
		}
		if effort == "none" {
			return ""
		}
		if slices.Contains(proto.EffortWords, effort) {
			return clampEffort(effort, proto.CodexEffortLevels)
		}
	}
	return effort
}

// execOut is a spec as a turn on it goes out to a computer.
type execOut struct {
	Turn     proto.ExecTurn `json:"-"`
	Launcher string         `json:"-"` // the alias that runs it
	Folded   bool           `json:"-"` // the effort is the wire model's suffix: the runtime gets none of its own
}

// ExecTurnOf is what a turn on spec goes out to a computer as: the alias that runs it, and the model id and effort the
// runtime gets, beside the spec itself (proto.ExecTurn). false when spec names no runtime and channel, no alias runs
// it, or it no longer runs (the send's own checks then answer): the record's own launcher, model and effort go out.
func (d ExecDecl) ExecTurnOf(spec proto.ExecutionSpec) (execOut, bool) {
	return d.ExecTurnOn(spec, "")
}

func (d ExecDecl) ExecTurnOn(spec proto.ExecutionSpec, machine string) (execOut, bool) {
	spec = spec.Trimmed()
	if spec.Runtime == "" || spec.Channel == "" {
		return execOut{}, false
	}
	v := d.judgeOn(spec, machine, "", false)
	launcher := d.launcherFor(spec.Runtime, spec.Channel)
	if launcher == "" || v.Blocked() {
		return execOut{}, false
	}
	out := execOut{Turn: proto.ExecTurn{Spec: v.Spec, WireEffort: v.WireEffort}, Launcher: launcher, Folded: v.Folded}
	if spec.Model != "" {
		out.Turn.WireModel = v.WireModel
	} else {
		out.Turn.Spec.Model = "" // the alias's own default model
	}
	return out, true
}

// WithExecTurn puts the turn pick runs into p, a send's or warm's params, when pick is a spec (execTurnOf): "exec",
// and the alias as the launcher with the upstream's model and effort beside it, for a computer that reads only those.
// It is pick as it goes out: its launcher the alias, its model the upstream's id. Any other pick is returned unchanged.
func (c *Component) WithExecTurn(ctx context.Context, p map[string]any, pick ModelPick) ModelPick {
	if pick.Runtime == "" && pick.Channel == "" {
		return pick // not a spec: nothing to project, and no declarations to read
	}
	effort, _ := p["effort"].(string)
	spec := proto.ExecutionSpec{Runtime: pick.Runtime, Channel: pick.Channel, Model: pick.Model, Effort: effort}
	var out execOut
	var ok bool
	if spec.Runtime == "claude" && claudePickAlias(spec.Model) != "" && pick.MachineID != "" {
		out, ok = c.ExecDecl(WithLauncherPurpose(ctx, "assistant")).ExecTurnOn(spec, pick.MachineID)
	} else {
		out, ok = c.execDeclStored(ctx).ExecTurnOf(spec)
		if !ok {
			out, ok = c.ExecDecl(ctx).ExecTurnOn(spec, pick.MachineID) // a computer's own channel: its reported launchers
		}
	}
	if !ok {
		return pick
	}
	p["exec"] = out.Turn
	p["launcher"], pick.Launcher = out.Launcher, out.Launcher
	if spec.Model == "default" && out.Turn.Spec.Model == "" {
		pick.Model = ""
		delete(p, "model") // also clean a placeholder saved before normalization existed
	}
	if out.Turn.WireModel != "" {
		pick.Model = out.Turn.WireModel
	}
	switch {
	case out.Folded:
		delete(p, "effort")
	case out.Turn.WireEffort != "":
		p["effort"] = out.Turn.WireEffort
	}
	return pick
}

// WithBindingTurn does for a start or message that runs on launcher with model and effort (a configured purpose, a
// default, a launcher-only pick: finishModel) what withExecTurn does for a spec pick: "exec", the spec they stand
// for with its model canonical. Only an effort the channel takes as the model id's suffix changes what goes out (the
// suffixed id as the model, no effort of the runtime's own: docs/assistant/execution-spec.md "ValidateCombination"); the
// launcher, model and effort beside it are otherwise left as they are. A launcher no declaration stands for, or a
// combination that no longer runs, is left alone.
func (c *Component) WithBindingTurn(ctx context.Context, p map[string]any, launcher, model, effort string) {
	d := c.execDeclStored(ctx)
	spec, ok := d.specOfLauncher(launcher, model, effort)
	if !ok && c.reportedLauncher(ctx, launcher) {
		d = c.ExecDecl(ctx)
		spec, ok = d.specOfLauncher(launcher, model, effort)
	}
	if !ok {
		return
	}
	out, ok := d.ExecTurnOf(spec)
	if !ok {
		return
	}
	p["exec"] = out.Turn
	if model == "default" && out.Turn.Spec.Model == "" {
		delete(p, "model")
	}
	if out.Folded && out.Turn.WireModel != "" {
		p["model"] = out.Turn.WireModel
		delete(p, "effort")
	}
}

// Verdicts are the catalog's verdicts on machine (proto.ExecutionCatalog.Verdicts): every pair the declarations run,
// once per model its channel lists and level it takes, else with the model and effort of the alias that runs it
// (none: the runtime's own default), worded in lang. A model no one gave levels, listed or the alias's own, takes the
// catalog's (catalogEfforts); one the catalog does not know either is judged once, at its default.
func (d ExecDecl) Verdicts(machine string, lang i18n.Lang) []proto.CombinationVerdict {
	out := []proto.CombinationVerdict{}
	judge := func(spec proto.ExecutionSpec) {
		v := d.Judge(spec, machine)
		if v.Blocked() {
			v.Alternatives = d.alternatives(v.Spec, machine)
		}
		out = append(out, v.ProtoVerdict(lang))
	}
	for _, p := range d.pairs() {
		base := proto.ExecutionSpec{Runtime: p.runtime, Channel: p.channel}
		baseVerdict := d.Judge(base, machine)
		if baseVerdict.Blocked() {
			baseVerdict.Alternatives = d.alternatives(baseVerdict.Spec, machine)
			out = append(out, baseVerdict.ProtoVerdict(lang))
			continue
		}
		models := d.channelOn(p.channel, machine).Models
		if len(models) == 0 {
			spec := base
			if a, ok := d.Alias(d.launcherFor(p.runtime, p.channel)); ok {
				spec.Model, spec.Effort = a.Spec.Model, a.Spec.Effort
			}
			efforts := []string{spec.Effort}
			if spec.Effort == "" {
				if known := d.catalogEfforts(p.runtime, spec.Model); len(known) > 0 {
					efforts = known
				}
			}
			for _, e := range efforts {
				spec.Effort = e
				judge(spec)
			}
			continue
		}
		for _, m := range models {
			if m.EffortWire != nil && m.EffortWire.Via == proto.EffortNone {
				spec := base
				spec.Model = m.Canonical
				judge(spec)
				continue
			}
			efforts := m.Efforts
			if len(efforts) == 0 {
				efforts = d.catalogEfforts(p.runtime, m.Canonical)
			}
			if len(efforts) == 0 {
				efforts = []string{m.DefaultEffort}
			}
			for _, e := range efforts {
				spec := base
				spec.Model, spec.Effort = m.Canonical, e
				judge(spec)
			}
		}
	}
	return out
}

// catalogEfforts are the levels the catalog knows model takes (catalogClaudeEfforts) that runtime takes too; none for a
// runtime that takes no level of its own.
func (d ExecDecl) catalogEfforts(runtime, model string) []string {
	rc := d.Runtimes[runtime]
	if rc.EffortVia == proto.EffortNone || len(rc.Efforts) == 0 {
		return nil
	}
	return proto.ProjectEfforts(catalogClaudeEfforts(model), rc.Efforts)
}

// reportedLauncher says whether a computer's last reported launchers (the hub's copy, launchersZshrcKey) name one
// called name. Plain "claude" may be omitted from launchers.zshrc when another Claude shell launcher exists while a
// computer still reports claude_version (#4660), so "claude" falls through once any launcher snapshot exists. For other
// unknown names it lists no devices, so the node calls a start makes stay as they were.
func (c *Component) reportedLauncher(ctx context.Context, name string) bool {
	st := &c.models
	st.ZshrcMu.Lock()
	seen := st.Zshrc
	st.ZshrcMu.Unlock()
	if seen == nil {
		if store := c.host.Store(); store != nil {
			_, _ = MemoSetting(ctx, store, LaunchersZshrcKey, &seen)
		}
	}
	for _, list := range seen {
		if slices.ContainsFunc(list, func(l proto.Launcher) bool { return l.Name == name }) {
			return true
		}
	}
	return name == "claude" && len(seen) > 0
}

// ProjectStartSpec translates a new client's explicit dimensions at the start boundary. Clients need no alias
// catalog. finishModel carries the resulting identity in exec and drops the old runtime hint for legacy nodes.
func (c *Component) ProjectStartSpec(ctx context.Context, machine string, params map[string]any) error {
	runtime, _ := params["runtime"].(string)
	channel, _ := params["channel"].(string)
	runtime, channel = strings.TrimSpace(runtime), strings.TrimSpace(channel)
	if strings.TrimSpace(runtime) == "" && strings.TrimSpace(channel) == "" {
		return nil
	}
	d := c.ExecDecl(ctx)
	if channel == "" && (runtime == "agentsdk" || runtime == "cli") {
		return nil
	} // an older client's SDK/CLI runtime hint
	launcher, _ := params["launcher"].(string)
	model, _ := params["model"].(string)
	effort, _ := params["effort"].(string)
	pick, err := d.ProjectSpec(launcher, proto.ExecutionSpec{Runtime: runtime, Channel: channel, Model: model, Effort: effort}, machine)
	if err != nil {
		return err
	}
	pick.Spec.Model, pick.Spec.Effort = c.normalizeAgyVariantOn(ctx, machine, pick.Launcher, pick.Spec.Runtime, pick.Spec.Model, pick.Spec.Effort, false)
	if reqLauncher, _ := params["require_launcher"].(bool); reqLauncher && launcher != "" {
		if a, ok := d.Alias(launcher); ok && a.Spec.Runtime == pick.Spec.Runtime && a.Spec.Channel == pick.Spec.Channel {
			pick.Launcher = launcher
		}
	}
	params["launcher"], params["runtime"], params["channel"] = pick.Launcher, pick.Spec.Runtime, pick.Spec.Channel
	params["agent_type"] = pick.Spec.Runtime // a stale client launcher hint cannot select a different engine
	if pick.Spec.Model != "" {
		params["model"] = pick.Spec.Model
	} else {
		delete(params, "model")
	}
	if pick.Spec.Effort != "" {
		params["effort"] = pick.Spec.Effort
	} else {
		delete(params, "effort")
	}
	return nil
}

// ProjectConversationStart resolves an explicit conversation route before launch defaults or recovery can replace it.
func (c *Component) ProjectConversationStart(ctx context.Context, machine string, p assistantwire.StartParams) (assistantwire.StartParams, error) {
	p.Runtime, p.Channel = strings.TrimSpace(p.Runtime), strings.TrimSpace(p.Channel)
	if p.Runtime == "" && p.Channel == "" {
		return p, nil
	}
	pick, err := c.ExecDecl(ctx).ProjectSpec(p.Launcher, proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort}, machine)
	if err != nil {
		return p, err
	}
	pick.Spec.Model, pick.Spec.Effort = c.normalizeAgyVariantOn(ctx, machine, pick.Launcher, pick.Spec.Runtime, pick.Spec.Model, pick.Spec.Effort, false)
	p.Launcher, p.Runtime, p.Channel = pick.Launcher, pick.Spec.Runtime, pick.Spec.Channel
	p.Model, p.Effort = pick.Spec.Model, pick.Spec.Effort
	p.RequireLauncher = true
	return p, nil
}
