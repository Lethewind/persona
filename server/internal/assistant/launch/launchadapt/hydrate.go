package launchadapt

import (
	"cmp"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
)

// BuildLaunchFacts translates a wire snapshot of hub execution facts into launch.LaunchFacts.
func BuildLaunchFacts(snap assistantwire.LaunchFactsSnapshot) outcome.Of[launch.LaunchFacts, launch.Fail] {
	f := Facts{signedInStandIn: snap.SignedInStandIn, preferHealthy: snap.DeferUnhealthyRefusal}
	for _, rt := range snap.Runtimes {
		f.addRuntimeFor(rt, snap)
	}
	for _, ch := range snap.Channels {
		f.AddChannel(ch)
	}
	for _, a := range snap.Aliases {
		f.AddAlias(a)
	}
	for _, mr := range snap.Machines {
		if mr.Machine == "_" {
			mr.Channels = slices.Clone(mr.Channels)
			for _, ch := range snap.Channels {
				if ch.Kind == proto.ChannelManaged && !slices.Contains(mr.Channels, ch.Name) {
					mr.Channels = append(mr.Channels, ch.Name)
				}
			}
		}
		f.AddMachine(mr)
	}
	for _, nl := range snap.NotLoggedIn {
		f.MarkNotLoggedIn(nl.Machine, nl.Channel)
	}
	for _, up := range snap.Unhealthy {
		if up.Deferrable {
			f.MarkDeferrableUnhealthyPair(up.Machine, up.Runtime, up.Channel)
		} else {
			f.MarkUnhealthyPair(up.Machine, up.Runtime, up.Channel)
		}
	}
	for machine, names := range snap.ReadonlyUnsupported {
		for _, name := range names {
			f.MarkReadonlyUnsupported(machine, name)
		}
	}
	for machine, rts := range snap.ReadonlyEnforced {
		for _, rt := range rts {
			f.MarkReadonlyEnforced(machine, rt)
		}
	}
	for _, pc := range snap.PairCatalogs {
		f.AddPairCatalog(pc)
	}
	if snap.Preset != nil {
		f.AddPreset(*snap.Preset)
	}
	f.SetSpaceDefaults(snap.SpaceDefaults)
	f.SetModelDefaults(snap.ModelDefaults)
	f.SetCaller(snap.Caller)
	return f.Build()
}

// normalizePlanDraft translates the explicit capability=plan request into the canonical workspace level plus the
// initial legacy plan mode. The post-approval node mode is chosen from legal permission modes at start time; the
// capability ladder word "workspace" is not a node mode and must not be placed in PlanThen. Bare
// permission_mode=plan keeps its historical readonly meaning.
func normalizePlanDraft(in *assistantwire.LaunchDraftInput) {
	if !strings.EqualFold(strings.TrimSpace(in.Capability), "plan") {
		return
	}
	in.Capability = "workspace"
	in.LegacyPermissionMode = "plan"
}

// ResolveDraft runs BuildLaunchFacts -> draftFn -> launch.Resolve -> WireResolved,
// preserving fine-grained legacy permissions and swap notices.
func ResolveDraft(
	draftFn func(assistantwire.LaunchDraftInput) outcome.Of[launch.LaunchDraft, launch.Fail],
	in assistantwire.LaunchResolveInput,
) (out outcome.Of[assistantwire.ResolvedLaunchWire, launch.Fail]) {
	normalizePlanDraft(&in.Draft)
	draft, facts, f := draftAndFacts(draftFn, in)
	if f != nil {
		return out.Err(f)
	}
	resolved, rf := outcome.Unpack(launch.Resolve(draft, facts))
	if rf != nil {
		return out.Err(rf)
	}
	wire := WireResolved(resolved)
	wire.PreserveFinePermission(
		in.Draft.ReadonlyWork,
		in.Draft.LegacyPermissionMode,
		in.PresetPerm,
		in.Facts.SpaceDefaults.Capability,
		in.Facts.ModelDefaults.Capability,
	)
	toLauncher := cmp.Or(wire.LegacyLauncher, wire.Runtime)
	for _, sn := range in.SwapNotes {
		if sn.To == "" {
			sn.To = toLauncher
		}
		if sn.Kind == assistantwire.LaunchSwapNoteStandIn {
			if sn.Text != "" {
				wire.Notices = append(wire.Notices, assistantwire.LaunchNoticeWire{
					Kind:        assistantwire.LaunchNoticeLauncherSwapped,
					Original:    sn.From,
					Replacement: sn.To,
					Text:        sn.Text,
				})
			}
			continue
		}
		if note := FormatSwapNote(sn).Text; note != "" {
			wire.Notices = append(wire.Notices, assistantwire.LaunchNoticeWire{Kind: assistantwire.LaunchNoticeNote, Text: note})
		}
	}
	return out.Ok(wire)
}

// MergedModel is the pick ResolveDraft's launch.Resolve merges for in before it looks at any computer
// (launch.MergedModel). Only its Model is set: "" when no layer names one, so the launcher's own default runs. It fails
// as that merge does.
func MergedModel(
	draftFn func(assistantwire.LaunchDraftInput) outcome.Of[launch.LaunchDraft, launch.Fail],
	in assistantwire.LaunchResolveInput,
) (out outcome.Of[proto.ModelPick, launch.Fail]) {
	normalizePlanDraft(&in.Draft)
	draft, facts, f := draftAndFacts(draftFn, in)
	if f != nil {
		return out.Err(f)
	}
	model, mf := outcome.Unpack(launch.MergedModel(draft, facts))
	if mf != nil {
		return out.Err(mf)
	}
	return out.Ok(proto.ModelPick{Model: opt.Fold(model, launch.ModelQuery.Wire, func() string { return "" })})
}

// draftAndFacts builds the launch facts and the draft (draftFn, else DraftFromAgentStart) Resolve and MergedModel read.
func draftAndFacts(
	draftFn func(assistantwire.LaunchDraftInput) outcome.Of[launch.LaunchDraft, launch.Fail],
	in assistantwire.LaunchResolveInput,
) (draft launch.LaunchDraft, facts launch.LaunchFacts, f launch.Fail) {
	facts, f = outcome.Unpack(BuildLaunchFacts(in.Facts))
	if f != nil {
		return draft, facts, f
	}
	if draftFn == nil {
		draftFn = DraftFromAgentStart
	}
	draft, f = outcome.Unpack(draftFn(in.Draft))
	return draft, facts, f
}

// SynthesizeUnknownPatch builds fallback runtime, channel, and alias entries for requested aliases on an unreadable machine.
func SynthesizeUnknownPatch(hints []assistantwire.UnknownAliasHint) assistantwire.UnknownTargetPatch {
	var out assistantwire.UnknownTargetPatch
	add := func(name, rt, ch string, kind proto.ChannelKind) {
		out.Runtimes = append(out.Runtimes, proto.RuntimeCapability{Runtime: rt})
		out.Channels = append(out.Channels, proto.ChannelSupply{Name: ch, Kind: kind, Runtime: rt})
		out.Aliases = append(out.Aliases, proto.LauncherAlias{Launcher: name, Spec: proto.ExecutionSpec{Runtime: rt, Channel: ch}})
	}
	anyAlias := false
	for _, h := range hints {
		raw := strings.TrimSpace(h.Name)
		if raw == "" || proto.IsExternalLauncher(raw) {
			continue
		}
		anyAlias = true
		rt := strings.TrimSpace(h.Runtime)
		if rt == "" {
			switch raw {
			case "claude", "codex", "agy", "traex":
				rt = raw
			default:
				rt = "unknown"
			}
		}
		if raw == rt && rt != "unknown" {
			add(raw, rt, proto.NativeChannel(rt), proto.ChannelNative)
		} else {
			add(raw, rt, proto.ShellChannel(raw), proto.ChannelExternalShell)
		}
	}
	if !anyAlias {
		add("claude", "claude", proto.NativeChannel("claude"), proto.ChannelNative)
	}
	return out
}

// BuildPresetInput normalizes a picked tier candidate against caller overrides (dropping effort/speed on a different explicit model).
func BuildPresetInput(in assistantwire.PresetMergeInput) assistantwire.LaunchPresetInput {
	perm, eff, spd := in.PermissionMode, in.Effort, in.Speed
	if in.IgnorePermission {
		perm = ""
	}
	if dm := strings.TrimSpace(in.CallerModel); dm != "" && !proto.SameLauncherModel(dm, in.Model) {
		eff, spd = "", ""
	}
	return assistantwire.LaunchPresetInput{
		Name: in.Name, Description: in.Description, Launcher: in.Launcher,
		Model: in.Model, Effort: eff, Speed: spd, Capability: perm, Host: in.Host,
	}
}

// ProjectLivePatch turns a computer's live launcher entries into runtime, channel, and alias additions.
func ProjectLivePatch(items []assistantwire.LiveLauncherInput) assistantwire.UnknownTargetPatch {
	var out assistantwire.UnknownTargetPatch
	for _, it := range items {
		if proto.IsExternalLauncher(it.Name) || it.Runtime == "" {
			continue
		}
		out.Runtimes = append(out.Runtimes, proto.RuntimeCapability{Runtime: it.Runtime})
		out.Channels = append(out.Channels, proto.ChannelSupply{Name: it.Channel, Kind: it.Kind, Runtime: it.Runtime})
		out.Aliases = append(out.Aliases, proto.LauncherAlias{Launcher: it.Name, Spec: proto.ExecutionSpec{Runtime: it.Runtime, Channel: it.Channel, Model: it.Model}})
	}
	return out
}

// AdjustModelDefaults clears agent.new model/effort defaults that do not belong to the caller's selected launcher.
func AdjustModelDefaults(in assistantwire.LaunchModelDefaultsAdjustInput) assistantwire.LaunchDefaultsInput {
	defs := in.ModelDefaults
	if in.SelectedLauncher != "" && defs.Launcher != "" && in.SelectedLauncher != defs.Launcher {
		defs.Model, defs.Effort = "", ""
	} else if in.LauncherDefaultEffort && strings.TrimSpace(in.DraftLauncher) != "" && strings.TrimSpace(in.DraftEffort) == "" {
		defs.Effort = ""
	} else if in.SelectedLauncher == "omp" && in.SelectedModel == "" && in.OmpIsNative {
		if h := cmp.Or(strings.TrimSpace(in.DraftHost), in.DefaultEngineHost); h == "" || h == proto.EngineHerdr || h == proto.EngineOrca {
			defs.Model, defs.Effort, defs.Capability = "", "", ""
		}
	}
	return defs
}
