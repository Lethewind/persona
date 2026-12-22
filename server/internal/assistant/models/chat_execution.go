package models

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// PickEfforts returns a copy so a chat parser cannot change the pick validator.
func PickEfforts() []string { return slices.Clone(pickEfforts) }

func (c *Component) chatDefault(ctx context.Context, d ExecDecl, machine string, dp *assistantwire.TrackDispatchDefaults) (string, proto.ExecutionSpec) {
	var l string
	var s proto.ExecutionSpec
	if dp != nil {
		l = dp.Launcher
		s = proto.ExecutionSpec{Runtime: dp.Runtime, Channel: dp.Channel, Model: dp.Model, Effort: dp.Effort}
	}
	if l == "" && s.Runtime == "" && s.Channel == "" {
		b, err := c.ResolveModel(ctx, "assistant")
		if err == nil {
			if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
				l = name
			}
			s.Model, s.Effort = cmp.Or(s.Model, b.Model), cmp.Or(s.Effort, b.Effort)
		}
		if l == "" {
			l = c.host.AssistantDefaultLauncher(ctx)
		}
	}
	if a, ok := d.Alias(l); ok {
		s = s.Inherit(a.Spec)
	}
	if l == "" && (s.Runtime != "" || s.Channel != "") {
		v := d.Resolve(s, machine)
		if !v.Blocked() {
			return v.Launcher, v.Spec
		}
	}
	return l, s
}

// SessionExecutionView reads the public row first. The active segment can run on another computer.
func (c *Component) SessionExecutionView(ctx context.Context, q assistantwire.ChatModelQuery, dp *assistantwire.TrackDispatchDefaults, send ChatSendModel) (assistantwire.ChatModelCatalog, error) {
	ctx = WithLauncherPurpose(ctx, "assistant")
	t := q.Target
	listed := q.IncludeListed || q.Candidate != ""
	machine, sid := t.MachineID, t.SessionID
	lang := i18n.Lang(q.Lang)
	out := assistantwire.ChatModelCatalog{Efforts: PickEfforts(), Default: true}
	unavailable := i18n.Err("assistant-feishu_cards.model_unavailable")
	if machine == "" || (t.Kind != assistantwire.ChatMain && t.Kind != assistantwire.ChatPersona) {
		return out, unavailable
	}
	if sid != "" {
		row, ok := c.host.Session(ctx, machine, sid)
		if !ok || !row.Assistant || row.Archived || row.IsDeleted() || row.PaneID != "" {
			return out, unavailable
		}
		out.Running = row.Status == proto.StatusWorking || row.State == proto.StateWorking
		out.Switching = row.PendingSwitchValue() != nil
		p, fixed, err := c.ReadModelPick(ctx, machine, sid)
		if err != nil {
			return out, err
		}
		out.Default = !fixed || c.FollowsDefaults(ctx, machine, sid)
		if !fixed {
			p = ModelPick{}
		}
		if _, index, err := c.host.LogicalIndex(); err == nil {
			if logical := index[[2]string{machine, sid}]; logical != nil {
				if logical.Deleted {
					return out, unavailable
				}
				out.Switching = out.Switching || logical.Switch != nil
			}
		}
		// Send resolution may probe the current connection. For discovery, use the
		// saved selection and last session snapshot even when that connection is down.
		l, m, e := cmp.Or(p.Launcher, row.Launcher), row.Model, row.Effort
		if row.RequestedModel != nil {
			m = *row.RequestedModel
		}
		if listed {
			l, m, e, err = c.BotMainModel(ctx, machine, sid, lang, send)
			if err != nil {
				return out, err
			}
		}
		out.Launcher = l
		out.Current = proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: cmp.Or(p.Model, m), Effort: cmp.Or(p.Effort, e)}
		machine = c.host.LogicalExecutionMachine(ctx, machine, sid)
	}
	var d ExecDecl
	if sid == "" {
		d = c.ExecDeclFor(ctx, "assistant")
		out.Launcher, out.Current = c.chatDefault(ctx, d, machine, dp)
	}
	if listed && out.Launcher != "" {
		listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := c.AskLauncherModels(listCtx, machine, out.Launcher, false)
		if err != nil {
			return out, err
		}
		out.Listed = c.WithCustomModels(ctx, machine, out.Launcher, res)
		out.CandidateListed = q.Candidate != "" && ListsModel(out.Listed, q.Candidate)
	}
	// Read declarations after the launcher list has populated machine-scoped aliases.
	if sid != "" {
		d = c.ExecDeclFor(ctx, "assistant")
	}
	if a, ok := d.Alias(out.Launcher); ok {
		out.Current = out.Current.Inherit(a.Spec)
	}
	out.Choices = d.Verdicts(machine, lang)
	checked := map[[2]string]string{}
	for i := range out.Choices {
		v := &out.Choices[i]
		key := [2]string{d.launcherFor(v.Spec.Runtime, v.Spec.Channel), v.Spec.Model}
		if _, done := checked[key]; !done && v.Level != proto.CombinationBlocked {
			checked[key] = c.chatBlockKey(ctx, machine, key[0], key[1])
		}
		if v.Level != proto.CombinationBlocked && checked[key] != "" {
			v.Recommended = false
			v.Reasons = append([]proto.CombinationReason{{Code: proto.ReasonChannelNotReady, Dimension: "channel", Text: i18n.T(lang, checked[key])}}, v.Reasons...)
			v.Level = proto.CombinationBlocked
			v.Alternatives = d.alternatives(v.Spec, machine)
		}
		if v.Level == proto.CombinationBlocked {
			v.Alternatives = c.chatAlternatives(ctx, d, machine, v.Alternatives)
		}
	}
	out.Aliases = d.chatAliases(machine, out.Choices)
	return out, nil
}

// chatBlockKey keeps a model-specific cooldown separate from an unusable connection.
func (c *Component) chatBlockKey(ctx context.Context, machine, launcher, model string) string {
	if launcher == "" {
		return "assistant-feishu_cards.model_refused"
	}
	if h, bad := c.LauncherUnusable(ctx, machine, launcher); bad {
		if h.Kind == ErrKindAuth || h.Kind == ErrKindNotLoggedIn {
			return "assistant-feishu_cards.model_signin"
		}
		return "assistant-feishu_cards.model_connection"
	}
	if _, bad := c.modelQuotaUnavailable(ctx, machine, launcher, model, false); bad {
		return "assistant-feishu_cards.model_cooling"
	}
	seen, _ := c.ZshrcLaunchersLastSeen(ctx)
	target, _ := launcherInSnapshot(seen, machine, launcher)
	scope := proto.AgyAccountScope(launcher, target.QuotaScope)
	if _, cooling := c.ModelCapacityCooldown(ctx, machine, launcher, scope, model, time.Now()); cooling {
		return "assistant-feishu_cards.model_cooling"
	}
	return ""
}

func (c *Component) chatAlternatives(ctx context.Context, d ExecDecl, machine string, specs []proto.ExecutionSpec) []proto.ExecutionSpec {
	var out []proto.ExecutionSpec
	for _, s := range specs {
		if v := d.Judge(s, machine); !v.Blocked() && c.chatBlockKey(ctx, machine, v.Launcher, v.Spec.Model) == "" {
			out = append(out, v.Spec)
			if len(out) == maxAlternatives {
				break
			}
		}
	}
	return out
}

// Prefer an explicit catalog default. Keep tied candidates so a caller can ask instead of guessing.
func (d ExecDecl) chatAliases(machine string, choices []proto.CombinationVerdict) []assistantwire.ChatModelAlias {
	var out []assistantwire.ChatModelAlias
	defaults := map[string]bool{}
	add := func(name string, s proto.ExecutionSpec, preferred bool) {
		if name == "" || defaults[name] && !preferred {
			return
		}
		if preferred && !defaults[name] {
			out = slices.DeleteFunc(out, func(a assistantwire.ChatModelAlias) bool { return a.Name == name })
			defaults[name] = true
		}
		s.Effort = ""
		a := assistantwire.ChatModelAlias{Name: name, Spec: s}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	for _, v := range choices {
		s := v.Spec
		if v.Level == proto.CombinationBlocked || s.Model == "" {
			continue
		}
		l := d.launcherFor(s.Runtime, s.Channel)
		a, _ := d.Alias(l)
		var row proto.ChannelModel
		for _, m := range d.channelOn(s.Channel, machine).Models {
			if m.Canonical == s.Model {
				row = m
				break
			}
		}
		family := proto.ModelFamily(row, s.Model)
		switch family {
		case "gpt", "gemini", "claude":
			add(family, s, a.Spec.Model == s.Model)
		}
		if s.Runtime != "claude" {
			continue
		}
		for _, tier := range claudeTierAliases {
			target, conflict := d.modelAlias(machine, l, tier)
			if conflict {
				continue
			}
			if target == s.Model || target == "" && slices.Contains(strings.FieldsFunc(strings.ToLower(s.Model), func(r rune) bool { return r == '-' || r == '/' || r == '.' }), tier) {
				add(tier, s, target != "" || a.Spec.Model == s.Model)
			}
		}
	}
	return addAgyAliases(out, choices)
}

// addAgyAliases exposes the stable /agy launcher shortcut for Antigravity.
// The model-family alias (/gemini) can point at any Gemini model; /agy must
// resolve to one canonical model so resolveAlias never sees same-name aliases
// with conflicting (runtime, model). The native channel's model is preferred,
// falling back to the first usable choice; every channel serving that same
// model is retained so /agy @<channel> pinning keeps working.
func addAgyAliases(out []assistantwire.ChatModelAlias, choices []proto.CombinationVerdict) []assistantwire.ChatModelAlias {
	var usable []proto.ExecutionSpec
	for _, v := range choices {
		s := v.Spec
		if v.Level == proto.CombinationBlocked || s.Runtime != "agy" || s.Model == "" {
			continue
		}
		usable = append(usable, s)
	}
	if len(usable) == 0 {
		return out
	}
	canonical := ""
	for _, s := range usable {
		if s.Channel == proto.NativeChannel("agy") {
			canonical = s.Model
			break
		}
	}
	if canonical == "" {
		canonical = usable[0].Model
	}
	for _, s := range usable {
		if s.Model != canonical {
			continue
		}
		s.Effort = ""
		a := assistantwire.ChatModelAlias{Name: "agy", Spec: s}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// chatResolve keeps compatible dimensions. A model-only change may use another route
// when the current one cannot offer its family. Explicit channels are never replaced.
func (d ExecDecl) chatResolve(machine string, base, patch proto.ExecutionSpec) ExecVerdict {
	s := patch.Inherit(base)
	switch {
	case patch.Runtime != "" && patch.Runtime != base.Runtime:
		s.Channel, s.Model = patch.Channel, patch.Model
	case patch.Channel != "" && patch.Channel != base.Channel && patch.Runtime == "":
		ch := d.channelOn(patch.Channel, machine)
		runtimes := d.Channels[patch.Channel].Runtimes
		if ch.Runtime != "" && ch.Runtime != base.Runtime || len(runtimes) > 0 && !slices.Contains(runtimes, base.Runtime) {
			s.Runtime, s.Model = ch.Runtime, patch.Model
		} else if patch.Model == "" && proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) == proto.ModelPolicyFixed {
			if _, _, ok := FindModel(ch, base.Model); !ok {
				s.Model = ""
			}
		}
	}
	if s.Runtime == "" && s.Channel != "" && patch.Effort == "" && base.Effort != "" {
		route := s
		route.Effort = ""
		if v := d.Resolve(route, machine); !v.Blocked() {
			s.Runtime = v.Spec.Runtime
		}
	}
	if patch.Effort == "" && s.Runtime != base.Runtime {
		s.Effort = SanitizeSwitchEffort(s.Runtime, s.Effort)
	}
	v := d.Resolve(s, machine)
	// A shortcut names its runtime but leaves the connection open. Let a model offered by another
	// connection of that same runtime use the fallback below instead of staying refused on the current one.
	if patch.Model == "" || patch.Channel != "" || (patch.Runtime != "" && patch.Runtime != base.Runtime) {
		return v
	}
	m, _, listed := FindModel(d.channelOn(base.Channel, machine), patch.Model)
	family := proto.ModelFamily(m, patch.Model)
	families := d.Runtimes[base.Runtime].Families
	incompatible := !listed && family != "" && len(families) > 0 && !slices.Contains(families, family)
	if !incompatible && !slices.ContainsFunc(v.Reasons, func(r ExecReason) bool {
		return r.Code == proto.ReasonModelNotOffered || r.Code == proto.ReasonNoCommonProtocol
	}) {
		return v
	}
	next := d.Resolve(patch, machine)
	if !next.Blocked() && patch.Effort == "" && base.Effort != "" {
		patch.Runtime, patch.Channel = next.Spec.Runtime, next.Spec.Channel
		patch.Effort = SanitizeSwitchEffort(patch.Runtime, base.Effort)
		next = d.Resolve(patch, machine)
	}
	return next
}

func validChatPatch(s proto.ExecutionSpec) bool {
	return !s.IsZero() && (s.Effort == "" || ValidPickEffort(s.Effort)) && CheckModelID(s.Model) == nil
}

// chatPickBlock applies the same live checks to a first turn and a switch.
// Only keys with no machine, connection or model arguments cross the chat boundary.
func (c *Component) chatPickBlock(ctx context.Context, machine, launcher string, s proto.ExecutionSpec) string {
	if key := c.chatBlockKey(ctx, machine, launcher, s.Model); key != "" {
		return key
	}
	if c.ModelPickRefusal(ctx, machine, launcher, c.host.Lang(ctx), false) != nil ||
		c.PickedModelEffortRefusal(ctx, machine, launcher, s.Model, s.Effort) != nil {
		return "assistant-feishu_cards.model_refused"
	}
	return ""
}

// ChatStart fills the route before Start so even an effort-only choice becomes a durable start pick.
func (c *Component) ChatStart(ctx context.Context, machine string, p assistantwire.StartParams, patch proto.ExecutionSpec, dp *assistantwire.TrackDispatchDefaults) (assistantwire.StartParams, error) {
	ctx = WithLauncherPurpose(ctx, "assistant")
	d := c.ExecDeclFor(ctx, "assistant")
	l, base := c.chatDefault(ctx, d, machine, dp)
	patch = patch.Trimmed()
	if !validChatPatch(patch) || machine == "" || (proto.IsExternalLauncher(l) || base.Runtime == "" || base.Channel == "") && patch.Model == "" && patch.Runtime == "" && patch.Channel == "" {
		return p, i18n.Err("assistant-feishu_cards.model_refused")
	}
	v := d.chatResolve(machine, base, patch)
	if v.Blocked() || v.Spec.Runtime == "" || v.Spec.Channel == "" || v.Launcher == "" {
		return p, i18n.Err("assistant-feishu_cards.model_refused")
	}
	if key := c.chatPickBlock(ctx, machine, v.Launcher, v.Spec); key != "" {
		return p, i18n.Err(key)
	}
	p.MachineID, p.Runtime, p.Channel, p.Model, p.Effort, p.RequireLauncher = machine, v.Spec.Runtime, v.Spec.Channel, v.Spec.Model, v.Spec.Effort, true
	return p, nil
}

// ChatTargetExecution completes a partial change against the saved pick or the current segment.
func (c *Component) ChatTargetExecution(ctx context.Context, q assistantwire.ChatModelSwitchReq, before ConversationExecution) (ConversationExecution, []proto.ExecutionSpec, error) {
	ctx = WithLauncherPurpose(ctx, "assistant")
	d := c.ExecDeclFor(ctx, "assistant")
	patch := proto.ExecutionSpec(q.Patch).Trimmed()
	if !validChatPatch(patch) {
		return before, nil, i18n.Err("assistant-feishu_cards.model_refused")
	}
	p, ok, err := c.ReadModelPick(ctx, q.Target.MachineID, q.Target.SessionID)
	if err != nil {
		return before, nil, err
	}
	if ok {
		before.Launcher, before.Runtime, before.Channel, before.Model, before.Effort = p.Launcher, p.Runtime, p.Channel, p.Model, p.Effort
	}
	base := proto.ExecutionSpec{Runtime: before.Runtime, Channel: before.Channel, Model: before.Model, Effort: before.Effort}
	if a, ok := d.Alias(before.Launcher); ok {
		base = base.Inherit(a.Spec)
	}
	if q.ListedLauncher != "" {
		if q.ListedLauncher != before.Launcher || patch.Model == "" || patch.Runtime != "" || patch.Channel != "" || patch.Effort != "" {
			return before, nil, i18n.Err("assistant-feishu_cards.model_refused")
		}
		// The legacy picker accepts remembered IDs on this connection only. A
		// family-like prefix in a custom ID must never select another launcher.
		rows := proto.LauncherModels{Models: c.cachedLauncherModelRows(ctx, before.Machine, before.Launcher)}
		if !ListsModel(rows, patch.Model) && !c.isCustomModel(ctx, before.Machine, before.Launcher, patch.Model) {
			listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			live, err := c.AskLauncherModels(listCtx, before.Machine, before.Launcher, false)
			if err != nil || !ListsModel(c.WithCustomModels(ctx, before.Machine, before.Launcher, live), patch.Model) {
				return before, nil, i18n.Err("assistant-feishu_cards.model_refused")
			}
		}
		base.Model = patch.Model
		if key := c.chatPickBlock(ctx, before.Machine, before.Launcher, base); key != "" {
			return before, c.chatAlternatives(ctx, d, before.Machine, d.alternatives(base, before.Machine)), i18n.Err(key)
		}
		before.Runtime, before.Channel, before.Model, before.Effort = base.Runtime, base.Channel, base.Model, base.Effort
		return before, nil, nil
	}
	v := d.chatResolve(before.Machine, base, patch)
	key := "assistant-feishu_cards.model_refused"
	if !v.Blocked() {
		key = c.chatPickBlock(ctx, before.Machine, v.Launcher, v.Spec)
	}
	if key != "" {
		return before, c.chatAlternatives(ctx, d, before.Machine, d.alternatives(v.Spec, before.Machine)), i18n.Err(key)
	}
	before.Launcher, before.Runtime, before.Channel, before.Model, before.Effort = v.Launcher, v.Spec.Runtime, v.Spec.Channel, v.Spec.Model, v.Spec.Effort
	return before, nil, nil
}
