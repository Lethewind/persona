package launch

import (
	"cmp"
	"slices"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// NoticeKind names a non-blocking resolution notice recorded on ResolvedLaunch.
// The zero NoticeKind is unset.
type NoticeKind struct{ noticeKind uint8 }

// NoticeKindModelUnverified means the target catalog could not be read; the explicit model ID is sent as-is.
func NoticeKindModelUnverified() NoticeKind { return NoticeKind{noticeKind: 1} }

// NoticeKindDefaultModelReplaced means a default/preset model could not run here and was replaced with the pair default.
func NoticeKindDefaultModelReplaced() NoticeKind { return NoticeKind{noticeKind: 2} }

// NoticeKindDefaultEffortDropped means a default/preset effort is unsupported on this runtime/model and was dropped.
func NoticeKindDefaultEffortDropped() NoticeKind { return NoticeKind{noticeKind: 3} }

// NoticeKindDefaultSpeedDowngraded means a default/preset fast speed is unsupported here and was downgraded to standard.
func NoticeKindDefaultSpeedDowngraded() NoticeKind { return NoticeKind{noticeKind: 4} }

// NoticeKindCapabilityClamped means a default/preset capability exceeded the caller's ceiling and was clamped.
func NoticeKindCapabilityClamped() NoticeKind { return NoticeKind{noticeKind: 5} }

// NoticeKindBridgedExperimental means the resolved model runs over an experimental protocol bridge.
func NoticeKindBridgedExperimental() NoticeKind { return NoticeKind{noticeKind: 6} }

// NoticeKindPairSwitchedReadonly means a default/higher-ranked runtime could not enforce read-only and was skipped.
func NoticeKindPairSwitchedReadonly() NoticeKind { return NoticeKind{noticeKind: 7} }

// NoticeKindPairSwitchedUnhealthy means an actively failing default (runtime, channel) pair was skipped.
func NoticeKindPairSwitchedUnhealthy() NoticeKind { return NoticeKind{noticeKind: 8} }

// NoticeKindPairSwitchedSignedOut records a missing native sign-in.
func NoticeKindPairSwitchedSignedOut() NoticeKind { return NoticeKind{noticeKind: 9} }

// NoticeKindPairUsedUnhealthy means resolution proceeded on a deferrable unhealthy pair with no healthy substitute.
func NoticeKindPairUsedUnhealthy() NoticeKind { return NoticeKind{noticeKind: 10} }

func healthSwitchKind(machine MachineFact, channel ChannelName) NoticeKind {
	if machine.isNotLoggedIn(channel) {
		return NoticeKindPairSwitchedSignedOut()
	}
	return NoticeKindPairSwitchedUnhealthy()
}

// NoticeKindVisitor is told which notice kind occurred.
type NoticeKindVisitor interface {
	VisitNoticeModelUnverified()
	VisitNoticeDefaultModelReplaced()
	VisitNoticeDefaultEffortDropped()
	VisitNoticeDefaultSpeedDowngraded()
	VisitNoticeCapabilityClamped()
	VisitNoticeBridgedExperimental()
	VisitNoticePairSwitchedReadonly()
	VisitNoticePairSwitchedUnhealthy()
	VisitNoticePairSwitchedSignedOut()
	VisitNoticePairUsedUnhealthy()
}

// Accept tells v which notice kind k holds; the zero NoticeKind is a defect.
func (k NoticeKind) Accept(v NoticeKindVisitor) {
	switch k.noticeKind {
	case 1:
		v.VisitNoticeModelUnverified()
	case 2:
		v.VisitNoticeDefaultModelReplaced()
	case 3:
		v.VisitNoticeDefaultEffortDropped()
	case 4:
		v.VisitNoticeDefaultSpeedDowngraded()
	case 5:
		v.VisitNoticeCapabilityClamped()
	case 6:
		v.VisitNoticeBridgedExperimental()
	case 7:
		v.VisitNoticePairSwitchedReadonly()
	case 8:
		v.VisitNoticePairSwitchedUnhealthy()
	case 9:
		v.VisitNoticePairSwitchedSignedOut()
	case 10:
		v.VisitNoticePairUsedUnhealthy()
	default:
		defect.Raise("launch.NoticeKind.Accept", "the zero NoticeKind")
	}
}

// ResolutionNotice is one non-blocking notice attached to a ResolvedLaunch.
// The zero ResolutionNotice is unset; only Resolve makes one.
type ResolutionNotice struct {
	kind           NoticeKind
	original       opt.Option[ModelQuery]
	replacement    opt.Option[ModelID]
	droppedEffort  opt.Option[Effort]
	skippedRuntime opt.Option[RuntimeName]
	skippedChannel opt.Option[ChannelName]
}

// ResolutionNoticeVisitor is told the fields of one ResolutionNotice.
type ResolutionNoticeVisitor interface {
	VisitResolutionNotice(
		kind NoticeKind,
		original opt.Option[ModelQuery],
		replacement opt.Option[ModelID],
		droppedEffort opt.Option[Effort],
	)
	VisitResolutionNoticeSwitch(
		skippedRuntime opt.Option[RuntimeName],
		skippedChannel opt.Option[ChannelName],
	)
}

// Accept tells v the notice details; the zero ResolutionNotice is a defect.
func (n ResolutionNotice) Accept(v ResolutionNoticeVisitor) {
	if n.kind == (NoticeKind{}) {
		defect.Raise("launch.ResolutionNotice.Accept", "the zero ResolutionNotice")
	}
	v.VisitResolutionNotice(n.kind, n.original, n.replacement, n.droppedEffort)
	v.VisitResolutionNoticeSwitch(n.skippedRuntime, n.skippedChannel)
}

// DimensionSources records the winning provenance layer for each resolved launch dimension.
// The zero DimensionSources is unset.
type DimensionSources struct {
	runtime    Source
	channel    Source
	model      Source
	effort     Source
	speed      Source
	capability Source
}

// DimensionSourcesVisitor is told the provenance of all six resolved dimensions.
type DimensionSourcesVisitor interface {
	VisitExecutionSources(runtime, channel, model, effort Source)
	VisitControlSources(speed, capability Source)
}

// Accept tells v the provenance of each dimension; an unset DimensionSources is a defect.
func (s DimensionSources) Accept(v DimensionSourcesVisitor) {
	if s.runtime == (Source{}) {
		defect.Raise("launch.DimensionSources.Accept", "the zero DimensionSources")
	}
	v.VisitExecutionSources(s.runtime, s.channel, s.model, s.effort)
	v.VisitControlSources(s.speed, s.capability)
}

// ResolvedLaunch is the single immutable launch result shared by preview cards, persisted records, and node dispatch.
// The zero ResolvedLaunch is unset; only Resolve makes one.
type ResolvedLaunch struct {
	machine        agentref.MachineID
	spec           ExecSpec
	sources        DimensionSources
	wireModel      opt.Option[ModelID]
	wireEffort     opt.Option[Effort]
	folded         Folded
	tier           EdgeTier
	speed          Speed
	host           opt.Option[Host]
	workdir        opt.Option[WorkdirPath]
	branch         opt.Option[BranchName]
	capability     Capability
	outbound       Outbound
	planThen       opt.Option[Capability]
	legacyLauncher opt.Option[LauncherAlias]
	legacyMode     LegacyPermission
	parent         opt.Option[agentref.Ref]
	todo           opt.Option[TodoRef]
	preset         opt.Option[PresetName]
	notices        NoticeList
}

// ResolvedLaunchVisitor is told every resolved dimension, node parameter, custody link, and notice.
type ResolvedLaunchVisitor interface {
	VisitResolvedTarget(machine agentref.MachineID, spec ExecSpec, sources DimensionSources, preset opt.Option[PresetName])
	VisitResolvedWire(wireModel opt.Option[ModelID], wireEffort opt.Option[Effort], folded Folded, tier EdgeTier)
	VisitResolvedNodeOptions(speed Speed, host opt.Option[Host], workdir opt.Option[WorkdirPath], branch opt.Option[BranchName])
	VisitResolvedAuthority(capability Capability, outbound Outbound, planThen opt.Option[Capability], legacyMode LegacyPermission)
	VisitResolvedLinks(legacyLauncher opt.Option[LauncherAlias], parent opt.Option[agentref.Ref], todo opt.Option[TodoRef], notices NoticeList)
}

// Accept tells v the full resolved launch; the zero ResolvedLaunch is a defect.
func (r ResolvedLaunch) Accept(v ResolvedLaunchVisitor) {
	r.known("launch.ResolvedLaunch.Accept")
	v.VisitResolvedTarget(r.machine, r.spec, r.sources, r.preset)
	v.VisitResolvedWire(r.wireModel, r.wireEffort, r.folded, r.tier)
	v.VisitResolvedNodeOptions(r.speed, r.host, r.workdir, r.branch)
	v.VisitResolvedAuthority(r.capability, r.outbound, r.planThen, r.legacyMode)
	v.VisitResolvedLinks(r.legacyLauncher, r.parent, r.todo, r.notices)
}

func isExplicitSource(s Source) bool { return s != (Source{}) && s.IsExplicit() }

func isPinnedSource(s Source) bool { return isExplicitSource(s) || s == SourcePreset() }

// SameExplicitChoices reports whether r and other agree on every dimension that was explicitly chosen by the caller.
// Used when re-resolving a persisted launch after live facts change: an explicit drift must fail rather than silently change.
func (r ResolvedLaunch) SameExplicitChoices(other ResolvedLaunch) bool {
	r.known("launch.ResolvedLaunch.SameExplicitChoices")
	other.known("launch.ResolvedLaunch.SameExplicitChoices")
	if (isExplicitSource(r.sources.runtime) || isExplicitSource(other.sources.runtime)) && r.spec.runtime != other.spec.runtime {
		return false
	}
	if (isExplicitSource(r.sources.channel) || isExplicitSource(other.sources.channel)) && r.spec.channel != other.spec.channel {
		return false
	}
	if (isExplicitSource(r.sources.model) || isExplicitSource(other.sources.model)) && r.spec.model != other.spec.model {
		return false
	}
	if (isExplicitSource(r.sources.effort) || isExplicitSource(other.sources.effort)) && r.spec.effort != other.spec.effort {
		return false
	}
	if (isExplicitSource(r.sources.speed) || isExplicitSource(other.sources.speed)) && r.speed != other.speed {
		return false
	}
	if (isExplicitSource(r.sources.capability) || isExplicitSource(other.sources.capability)) && r.capability != other.capability {
		return false
	}
	return true
}

func (r ResolvedLaunch) known(op string) {
	var noMachine agentref.MachineID
	if r.machine == noMachine {
		defect.Raise(op, "the zero ResolvedLaunch")
	}
}

// --- Internal resolution structs (all fields are domain types; zero primitive fields) ---

type sourcedRuntime struct {
	val opt.Option[RuntimeName]
	src Source
}

type sourcedChannel struct {
	val opt.Option[ChannelName]
	src Source
}

type sourcedModel struct {
	val opt.Option[ModelQuery]
	src Source
}

type sourcedEffort struct {
	val opt.Option[Effort]
	src Source
}

type sourcedSpeed struct {
	val opt.Option[Speed]
	src Source
}

type sourcedCapability struct {
	val opt.Option[Capability]
	src Source
}

type sourcedLauncher struct {
	val opt.Option[LauncherAlias]
	src Source
}

type mergedDraft struct {
	placement  PlacementSpec
	workdir    opt.Option[WorkdirPath]
	branch     opt.Option[BranchName]
	host       opt.Option[Host]
	runtime    sourcedRuntime
	channel    sourcedChannel
	launcher   sourcedLauncher
	model      sourcedModel
	effort     sourcedEffort
	speed      sourcedSpeed
	capability sourcedCapability
	preset     opt.Option[PresetName]
}

type pairCandidate struct {
	runtime RuntimeName
	channel ChannelName
	tier    EdgeTier
	rank    Count
}

type pairRequest struct {
	runtime    opt.Option[RuntimeName]
	channel    opt.Option[ChannelName]
	model      opt.Option[ModelQuery]
	capability Capability
}

type machineCandidate struct {
	machine MachineFact
	rank    Count
}

// Resolve is the single pure, IO-free launch resolver:
//  1. Merges defaults in strict precedence: Explicit > Preset > SpaceDefault > ModelConfig > LauncherDefault.
//  2. Computes required capability level and validates against the caller's ceiling.
//  3. Resolves placement once (explicit machine, pool, or flexible).
//  4. Resolves (runtime, channel) on the selected computer against readiness, capability enforcement, and health.
//  5. Matches the model via MatchModel (explicit models are never silently replaced or degraded).
//  6. Validates thinking effort and folds suffix wire models when required.
//  7. Validates execution speed and finalizes outbound/planThen authority.
//  8. Emits ResolvedLaunch carrying both new-node and legacy-node parameters plus any non-blocking notices.
func Resolve(draft LaunchDraft, facts LaunchFacts) (out outcome.Of[ResolvedLaunch, Fail]) {
	if facts.caller.ceiling == (Capability{}) {
		return out.Err(invalidOne("launch.facts.no_caller", "caller"))
	}

	// Step 1: Merge defaults in strict precedence order.
	merged, mergeFail := mergeLayers(draft, facts)
	if mergeFail != nil {
		return out.Err(mergeFail)
	}

	var notices []ResolutionNotice

	// Step 2: Resolve capability level against caller ceiling before pair selection so
	// selectBestPair can filter default candidates by capability enforcement (e.g. readonly).
	finalCap, capSrc, capClamped, capFail := resolveCapabilityLevel(draft.work.readonly, merged.capability, facts.caller.ceiling)
	if capFail != nil {
		return out.Err(capFail)
	}
	if capClamped {
		notices = append(notices, ResolutionNotice{kind: NoticeKindCapabilityClamped()})
	}

	// Step 3: Resolve placement once.
	machine, placeFail := resolvePlacement(merged, finalCap, facts)
	if placeFail != nil {
		return out.Err(placeFail)
	}

	// Step 4: Resolve (runtime, channel) on machine with capability and health filtering.
	rtDecl, chDecl, rtSrc, chSrc, pairNotice, pairFail := resolveRuntimeChannel(machine, merged, finalCap, facts)
	if pairFail != nil {
		return out.Err(pairFail)
	}
	if !pairNotice.IsNone() {
		notices = append(notices, unwrapNotice(pairNotice))
	}
	legacyLauncher := launcherForPair(machine, rtDecl, chDecl, merged.launcher, finalCap, facts).alias

	// Step 5: Match model via MatchModel.
	// If a non-explicit default pair was swapped to a fallback pair, discard non-explicit model/effort from the old default.
	pairSwapped := rtSrc == SourceLauncherDefault() && chSrc == SourceLauncherDefault() &&
		((!merged.channel.val.IsNone() && unwrapChannelName(merged.channel.val) != chDecl.name) ||
			(!merged.runtime.val.IsNone() && unwrapRuntimeName(merged.runtime.val) != rtDecl.name))
	if finalCap == CapabilityReadonly() && !merged.launcher.val.IsNone() && legacyLauncher != merged.launcher.val &&
		slices.Contains(machine.readonlyUnsupported.launcherAliasList, unwrapLauncherAlias(merged.launcher.val)) {
		pairSwapped = true
	}
	if pairSwapped {
		if !isExplicitSource(merged.model.src) {
			merged.model = sourcedModel{}
		}
		if !isExplicitSource(merged.effort.src) {
			merged.effort = sourcedEffort{}
		}
	}
	candidates := buildPairCandidates(machine, rtDecl, chDecl, merged.model.val, finalCap, facts)
	var finalCanonical opt.Option[ModelID]
	var finalWireModel opt.Option[ModelID]
	finalTier := EdgeTierNative()
	finalEffortWire := rtDecl.effortVia
	var modelEfforts EffortList
	var modelEffortModels EffortModelList
	modelSrc := merged.model.src
	resolvedEffort := merged.effort.val
	effortSrc := merged.effort.src

	if !merged.model.val.IsNone() {
		query := unwrapModelQuery(merged.model.val)
		explicitEff := opt.None[Effort]()
		if !resolvedEffort.IsNone() && isExplicitSource(effortSrc) {
			explicitEff = resolvedEffort
		}
		matched, matchErr := outcome.Unpack(MatchModel(query, explicitEff, candidates))
		if matchErr != nil {
			if isExplicitSource(modelSrc) {
				return out.Err(matchErr)
			}
			// Non-explicit default model cannot run on this machine/pair: replace with pair default and record notice.
			fbModel, fbWire, fbTier, fbEfforts, fbEffWire, fbEffModels, hasFB := fallbackPairModel(candidates, chDecl)
			if hasFB {
				finalCanonical = opt.Some(fbModel)
				finalWireModel = opt.Some(fbWire)
				finalTier = fbTier
				modelEfforts = fbEfforts
				modelEffortModels = fbEffModels
				if fbEffWire != (EffortWire{}) {
					finalEffortWire = fbEffWire
				}
				modelSrc = SourceLauncherDefault()
				notices = append(notices, ResolutionNotice{
					kind:        NoticeKindDefaultModelReplaced(),
					original:    opt.Some(query),
					replacement: opt.Some(fbModel),
				})
			} else {
				modelSrc = SourceLauncherDefault()
				notices = append(notices, ResolutionNotice{
					kind:     NoticeKindDefaultModelReplaced(),
					original: opt.Some(query),
				})
			}
		} else {
			finalCanonical = matched.canonical
			finalWireModel = matched.wireModel
			finalTier = matched.tier
			modelEfforts = matched.efforts
			modelEffortModels = matched.effortModels
			if matched.effortWire != (EffortWire{}) {
				finalEffortWire = matched.effortWire
			}
			if !matched.matchedEffort.IsNone() && resolvedEffort.IsNone() {
				resolvedEffort = matched.matchedEffort
				effortSrc = modelSrc
			}
			if matched.verification == VerificationUnverified() {
				notices = append(notices, ResolutionNotice{
					kind:     NoticeKindModelUnverified(),
					original: opt.Some(query),
				})
			}
		}
	} else {
		// No model specified in draft/preset/defaults: use channel default model if declared.
		fbModel, fbWire, fbTier, fbEfforts, fbEffWire, fbEffModels, hasFB := fallbackPairModel(candidates, chDecl)
		if hasFB {
			finalCanonical = opt.Some(fbModel)
			finalWireModel = opt.Some(fbWire)
			finalTier = fbTier
			modelEfforts = fbEfforts
			modelEffortModels = fbEffModels
			if fbEffWire != (EffortWire{}) {
				finalEffortWire = fbEffWire
			}
		}
		modelSrc = SourceLauncherDefault()
	}

	if finalTier == EdgeTierBridgedExperimental() {
		notices = append(notices, ResolutionNotice{kind: NoticeKindBridgedExperimental()})
	}

	// Step 5: Effort validation and wire folding.
	if resolvedEffort.IsNone() && !chDecl.defaultEffort.IsNone() {
		resolvedEffort = chDecl.defaultEffort
		effortSrc = SourceLauncherDefault()
	}
	if effortSrc == (Source{}) {
		effortSrc = SourceLauncherDefault()
	}
	finalEffort := resolvedEffort
	wireEffort := resolvedEffort
	folded := FoldedNo()

	if !resolvedEffort.IsNone() {
		eff := unwrapEffort(resolvedEffort)
		if eff != EffortAuto() {
			supported := effectiveSupportedEfforts(modelEfforts, rtDecl.efforts)
			requireSupported := rtDecl.effortPolicy == EffortPolicyRequireSupported()
			noEffortSupport := rtDecl.effortVia == EffortWireNone() && finalEffortWire != EffortWireModelSuffix()
			if requireSupported && finalEffortWire == EffortWireNone() {
				noEffortSupport = true
				supported = EffortList{}
			}
			unsupportedLevel := len(supported.effortList) > 0 && !containsEffort(supported.effortList, eff)
			if noEffortSupport && eff == EffortNone() && effortSrc == SourcePreset() {
				// A preset can explicitly select no reasoning on a model with no effort parameter.
				wireEffort = opt.None[Effort]()
			} else if noEffortSupport || unsupportedLevel {
				switch {
				case requireSupported || rtDecl.effortPolicy == EffortPolicyRefuseExplicit() && isExplicitSource(effortSrc):
					return out.Err(effortUnsupportedFailure{
						Refusal:   fail.NewRefusal(fail.NewCode("launch.effort.unsupported")),
						runtime:   rtDecl.name,
						channel:   chDecl.name,
						model:     finalCanonical,
						machine:   machine.id,
						effort:    eff,
						supported: supported,
					})
				case rtDecl.effortPolicy == EffortPolicyPassthroughExplicit() && isExplicitSource(effortSrc):
					// Keep explicit effort verbatim on the wire for downstream node validation.
				default:
					finalEffort = opt.None[Effort]()
					wireEffort = opt.None[Effort]()
					notices = append(notices, ResolutionNotice{
						kind:          NoticeKindDefaultEffortDropped(),
						droppedEffort: opt.Some(eff),
					})
				}
			} else if finalEffortWire == EffortWireModelSuffix() && !finalWireModel.IsNone() && eff != EffortNone() {
				if mapped, ok := modelEffortModels.lookup(eff); ok {
					finalWireModel = opt.Some(mapped)
				} else {
					baseWire := unwrapModelID(finalWireModel)
					finalWireModel = opt.Some(ModelID{modelID: baseWire.modelID + "-" + eff.word()})
				}
				wireEffort = opt.None[Effort]()
				folded = FoldedYes()
			}
		}
	}

	// Step 6: Speed validation.
	finalSpeed := SpeedStandard()
	speedSrc := SourceLauncherDefault()
	if !merged.speed.val.IsNone() {
		reqSpeed := unwrapSpeed(merged.speed.val)
		speedSrc = merged.speed.src
		if !rtDecl.name.isUnknown() && !rtDecl.fastSpeed.supportsSpeed(reqSpeed) {
			if isExplicitSource(speedSrc) || (speedSrc == SourcePreset() && !isExplicitSource(rtSrc)) {
				return out.Err(speedUnsupportedFailure{
					Refusal: fail.NewRefusal(fail.NewCode("launch.speed.unsupported")),
					runtime: rtDecl.name,
					speed:   reqSpeed,
				})
			}
			finalSpeed = SpeedStandard()
			notices = append(notices, ResolutionNotice{kind: NoticeKindDefaultSpeedDowngraded()})
		} else {
			finalSpeed = reqSpeed
		}
	}

	// Step 7: Final readonly enforcement check (for explicit runtimes), outbound inheritance, and planThen clamp.
	if !runtimeSupportsCapability(machine, rtDecl, finalCap, facts.caller.promptReadonly) {
		alts := readonlyAlternatives(machine, rtDecl.name, chDecl.name, merged.model.val, facts)
		return out.Err(runtimeUnavailableFailure{
			Refusal:      fail.NewRefusal(fail.NewCode("launch.runtime.readonly_unsupported")),
			machine:      machine.id,
			runtime:      rtDecl.name,
			reason:       RuntimeBlockReadonlyUnsupported(),
			alternatives: alts,
		})
	}

	finalOutbound := resolveOutbound(finalCap, draft.capability.outbound, facts.caller.outbound)
	finalPlanThen := clampPlanThen(draft.capability.planThen, facts.caller.ceiling)

	// Step 8: Emit ResolvedLaunch.
	spec := ExecSpec{
		runtime: opt.Some(rtDecl.name),
		channel: opt.Some(chDecl.name),
		model:   finalCanonical,
		effort:  finalEffort,
	}
	sources := DimensionSources{
		runtime:    rtSrc,
		channel:    chSrc,
		model:      modelSrc,
		effort:     effortSrc,
		speed:      speedSrc,
		capability: capSrc,
	}
	return out.Ok(ResolvedLaunch{
		machine:        machine.id,
		spec:           spec,
		sources:        sources,
		wireModel:      finalWireModel,
		wireEffort:     wireEffort,
		folded:         folded,
		tier:           finalTier,
		speed:          finalSpeed,
		host:           merged.host,
		workdir:        merged.workdir,
		branch:         merged.branch,
		capability:     finalCap,
		outbound:       finalOutbound,
		planThen:       finalPlanThen,
		legacyLauncher: legacyLauncher,
		legacyMode:     legacyModeOf(finalCap, rtDecl.name, capSrc),
		parent:         facts.caller.parent,
		todo:           draft.work.todo,
		preset:         merged.preset,
		notices:        NoticeList{noticeList: notices},
	})
}

// MergedModel is the model Resolve's first step merges for draft, before it looks at any computer: each model layer on
// its own (Explicit > Preset > SpaceDefault > ModelConfig), then the merged launcher's alias default where that
// launcher's layer outranks the model's. None leaves the choice to the launcher. A placement check that must judge the
// model a start runs reads it here rather than repeating these rules. It fails as Resolve's merge does.
func MergedModel(draft LaunchDraft, facts LaunchFacts) (out outcome.Of[opt.Option[ModelQuery], Fail]) {
	merged, f := mergeLayers(draft, facts)
	if f != nil {
		return out.Err(f)
	}
	return out.Ok(merged.model.val)
}

func mergeLayers(draft LaunchDraft, facts LaunchFacts) (mergedDraft, Fail) {
	var m mergedDraft
	m.preset = draft.preset
	m.branch = draft.workdir.branch

	var preset PresetDecl
	hasPreset := false
	if !draft.preset.IsNone() {
		pName := unwrapPresetName(draft.preset)
		found, ok := facts.findPreset(pName)
		if !ok {
			return mergedDraft{}, presetUnknownFailure{
				Absence: fail.NewAbsence(fail.NewCode("launch.preset.unknown")),
				preset:  pName,
			}
		}
		preset = found
		hasPreset = true
	}

	// Placement precedence: Explicit > SpaceDefault > ModelConfig > Flexible.
	switch {
	case draft.placement.kind != (PlacementKind{}):
		m.placement = draft.placement
	case facts.spaceDefaults.placement.kind != (PlacementKind{}):
		m.placement = facts.spaceDefaults.placement
	case facts.modelDefaults.placement.kind != (PlacementKind{}):
		m.placement = facts.modelDefaults.placement
	default:
		m.placement = NewPlacementFlexible()
	}

	// Workdir precedence: Explicit > SpaceDefault > ModelConfig.
	m.workdir = firstOptWorkdir(draft.workdir.dir, facts.spaceDefaults.workdir, facts.modelDefaults.workdir)

	// Host precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.host = firstOptHost(draft.workdir.host, preset.host, facts.spaceDefaults.host, facts.modelDefaults.host)

	// Runtime precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.runtime = pickRuntime(draft.execution.runtime, presetOptRuntime(hasPreset, preset), facts.spaceDefaults.runtime, facts.modelDefaults.runtime)

	// Channel precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.channel = pickChannel(draft.execution.channel, presetOptChannel(hasPreset, preset), facts.spaceDefaults.channel, facts.modelDefaults.channel)

	// Legacy launcher precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.launcher = pickLauncher(draft.execution.launcher, presetOptLauncher(hasPreset, preset), facts.spaceDefaults.launcher, facts.modelDefaults.launcher)

	// Model precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.model = pickModel(draft.execution.model, presetOptModel(hasPreset, preset), facts.spaceDefaults.model, facts.modelDefaults.model)

	// Effort precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.effort = pickEffort(draft.execution.effort, presetOptEffort(hasPreset, preset), facts.spaceDefaults.effort, facts.modelDefaults.effort)

	// Speed precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.speed = pickSpeed(draft.execution.speed, presetOptSpeed(hasPreset, preset), facts.spaceDefaults.speed, facts.modelDefaults.speed)

	// Capability precedence: Explicit > Preset > SpaceDefault > ModelConfig.
	m.capability = pickCapability(draft.capability.level, presetOptCapability(hasPreset, preset), facts.spaceDefaults.capability, facts.modelDefaults.capability)

	// Legacy launcher alias translation via specOfLauncher: a launcher from a higher-precedence layer
	// outranks lower-precedence runtime/channel/model defaults while never overriding explicit dimensions.
	if !m.launcher.val.IsNone() {
		alias := unwrapLauncherAlias(m.launcher.val)
		binding, ok := facts.findLauncher(alias)
		if !ok {
			if isExplicitSource(m.launcher.src) || m.launcher.src == SourcePreset() {
				return mergedDraft{}, launcherUnknownFailure{
					Absence:  fail.NewAbsence(fail.NewCode("launch.launcher.unknown")),
					launcher: alias,
				}
			}
		} else {
			if m.runtime.val.IsNone() || m.launcher.src.Outranks(m.runtime.src) {
				m.runtime = sourcedRuntime{val: opt.Some(binding.runtime), src: m.launcher.src}
			}
			if m.channel.val.IsNone() || m.launcher.src.Outranks(m.channel.src) {
				m.channel = sourcedChannel{val: opt.Some(binding.channel), src: m.launcher.src}
			}
			if !binding.defaultModel.IsNone() && (m.model.val.IsNone() || m.launcher.src.Outranks(m.model.src)) {
				m.model = sourcedModel{val: binding.defaultModel, src: SourceLauncherDefault()}
			}
			if !binding.defaultEffort.IsNone() && (m.effort.val.IsNone() || m.launcher.src.Outranks(m.effort.src)) {
				m.effort = sourcedEffort{val: binding.defaultEffort, src: SourceLauncherDefault()}
			}
		}
	}

	return m, nil
}

func resolveCapabilityLevel(
	workRO WorkReadonly,
	merged sourcedCapability,
	ceiling Capability,
) (Capability, Source, bool, Fail) {
	finalCap := ceiling
	capSrc := SourceLauncherDefault()
	clamped := false
	if workRO == WorkReadonlyYes() && (merged.val.IsNone() || !isExplicitSource(merged.src)) {
		return CapabilityReadonly(), SourceExplicit(), false, nil
	}
	if !merged.val.IsNone() {
		reqCap := unwrapCapability(merged.val)
		capSrc = merged.src
		if reqCap.Exceeds(ceiling) {
			if isExplicitSource(capSrc) {
				return Capability{}, Source{}, false, capabilityExceededFailure{
					Refusal:   fail.NewRefusal(fail.NewCode("launch.capability.exceeds_ceiling")),
					requested: reqCap,
					ceiling:   ceiling,
				}
			}
			finalCap = ceiling
			clamped = true
		} else {
			finalCap = reqCap
		}
	}
	return finalCap, capSrc, clamped, nil
}

func runtimeSupportsCapability(machine MachineFact, rt RuntimeDecl, cap Capability, promptRO PromptReadonly) bool {
	if cap != CapabilityReadonly() {
		return true
	}
	if rt.enforcesReadonly == ReadonlyUnsupported() {
		return false
	}
	return rt.enforcesReadonly != ReadonlyPromptOnly() || promptRO == PromptReadonlyAllowed() || machine.hasReadonlyEnforced(rt.name)
}

type launcherChoice struct {
	alias    opt.Option[LauncherAlias]
	readonly Readonly
}

func (c launcherChoice) blocksReadonly() bool { return c.readonly == ReadonlyUnsupported() }

// launcherForPair selects the legacy launcher that will actually run and records whether its arguments block read-only.
func launcherForPair(machine MachineFact, rt RuntimeDecl, ch ChannelDecl, asked sourcedLauncher, cap Capability, facts LaunchFacts) launcherChoice {
	readonly := func(alias LauncherAlias) Readonly {
		if cap == CapabilityReadonly() && slices.Contains(machine.readonlyUnsupported.launcherAliasList, alias) {
			return ReadonlyUnsupported()
		}
		return ReadonlyEnforced()
	}
	if !asked.val.IsNone() {
		alias := unwrapLauncherAlias(asked.val)
		if b, ok := facts.findLauncher(alias); ok && b.runtime == rt.name && b.channel == ch.name {
			choice := launcherChoice{alias: asked.val, readonly: readonly(alias)}
			if !choice.blocksReadonly() || isPinnedSource(asked.src) {
				return choice
			}
		}
	}
	var rejected opt.Option[LauncherAlias]
	for _, b := range facts.launchers.launcherBindingList {
		if b.runtime == rt.name && b.channel == ch.name {
			if readonly(b.alias) != ReadonlyUnsupported() {
				return launcherChoice{alias: opt.Some(b.alias), readonly: ReadonlyEnforced()}
			}
			rejected = opt.Some(b.alias)
		}
	}
	if ch.kind == ChannelKindNative() {
		if alias, err := outcome.Unpack(ParseLauncherAlias(rt.name.runtimeName)); err == nil {
			return launcherChoice{alias: opt.Some(alias), readonly: readonly(alias)}
		}
	}
	if !rejected.IsNone() {
		return launcherChoice{alias: rejected, readonly: ReadonlyUnsupported()}
	}
	return launcherChoice{}
}

func readonlyLauncherFailure(machine MachineFact, rt RuntimeDecl, facts LaunchFacts) Fail {
	var alts []ExecAlternative
	for _, ch := range facts.channels.channelDeclList {
		if !machine.hasChannel(ch.name) || !channelReadyOnMachine(machine, ch) || !pairCompatible(rt, ch) || machine.isPairUnhealthy(rt.name, ch.name) {
			continue
		}
		if choice := launcherForPair(machine, rt, ch, sourcedLauncher{}, CapabilityReadonly(), facts); !choice.alias.IsNone() && !choice.blocksReadonly() {
			alts = append(alts, NewExecAlternative(rt.name, ch.name, EdgeTierNative()))
		}
	}
	return runtimeUnavailableFailure{
		Refusal: fail.NewRefusal(fail.NewCode("launch.runtime.readonly_unsupported")), machine: machine.id,
		runtime: rt.name, reason: RuntimeBlockReadonlyUnsupported(), alternatives: NewExecAlternativeList(alts),
	}
}

func resolvePlacement(merged mergedDraft, finalCap Capability, facts LaunchFacts) (MachineFact, Fail) {
	switch merged.placement.kind {
	case PlacementKindMachine():
		targetID := unwrapMachineID(merged.placement.machine)
		m, ok := facts.findMachine(targetID)
		if !ok {
			return MachineFact{}, machineUnavailableFailure{
				Refusal: fail.NewRefusal(fail.NewCode("launch.machine.unknown")),
				machine: opt.Some(targetID),
				reason:  MachineBlockUnknown(),
			}
		}
		if m.online != MachineStatusOnline() {
			return MachineFact{}, machineUnavailableFailure{
				Refusal: fail.NewRefusal(fail.NewCode("launch.machine.offline")),
				machine: opt.Some(targetID),
				reason:  MachineBlockOffline(),
			}
		}
		return m, nil

	case PlacementKindPool():
		pool := unwrapPoolName(merged.placement.pool)
		var poolOnline []MachineFact
		for _, m := range facts.machines.machineFactList {
			if m.online == MachineStatusOnline() && m.inPool(pool) {
				poolOnline = append(poolOnline, m)
			}
		}
		return pickBestMachine(poolOnline, merged, finalCap, facts)

	default:
		var online []MachineFact
		for _, m := range facts.machines.machineFactList {
			if m.online == MachineStatusOnline() {
				online = append(online, m)
			}
		}
		return pickBestMachine(online, merged, finalCap, facts)
	}
}

func pickBestMachine(candidates []MachineFact, merged mergedDraft, finalCap Capability, facts LaunchFacts) (MachineFact, Fail) {
	if len(candidates) == 0 {
		return MachineFact{}, machineUnavailableFailure{
			Refusal: fail.NewRefusal(fail.NewCode("launch.machine.no_candidate")),
			reason:  MachineBlockNoCandidate(),
		}
	}
	sorted := slices.Clone(candidates)
	var scored []machineCandidate
	for _, m := range sorted {
		rtDecl, chDecl, rtSrc, chSrc, pairNotice, pairErr := resolveRuntimeChannel(m, merged, finalCap, facts)
		if pairErr != nil {
			continue
		}
		if !runtimeSupportsCapability(m, rtDecl, finalCap, facts.caller.promptReadonly) {
			continue
		}
		// Prefer machines where the requested model verifies cleanly with lowest edge tier rank.
		score := 10
		if !merged.model.val.IsNone() {
			q := unwrapModelQuery(merged.model.val)
			cands := buildPairCandidates(m, rtDecl, chDecl, merged.model.val, finalCap, facts)
			matched, mErr := outcome.Unpack(MatchModel(q, opt.None[Effort](), cands))
			if mErr == nil {
				score = matched.tier.rank()
				if matched.verification != VerificationVerified() {
					score += 4
				}
			} else if isExplicitSource(merged.model.src) {
				continue
			} else {
				score = 8
			}
		} else {
			score = pairTierRank(m, rtDecl, chDecl)
		}
		if rtSrc == (Source{}) || chSrc == (Source{}) {
			score += 2
		}
		if !pairNotice.IsNone() {
			score += 1
		}
		scored = append(scored, machineCandidate{machine: m, rank: Count{count: score}})
	}
	if len(scored) == 0 {
		// Fall back to first online candidate so downstream steps report the exact runtime/channel/model block.
		return sorted[0], nil
	}
	slices.SortStableFunc(scored, func(a, b machineCandidate) int {
		return cmp.Compare(a.rank.count, b.rank.count)
	})
	return scored[0].machine, nil
}

func resolveRuntimeChannel(
	machine MachineFact,
	merged mergedDraft,
	finalCap Capability,
	facts LaunchFacts,
) (RuntimeDecl, ChannelDecl, Source, Source, opt.Option[ResolutionNotice], Fail) {
	noNotice := opt.None[ResolutionNotice]()
	hasRT := !merged.runtime.val.IsNone()
	hasCH := !merged.channel.val.IsNone()

	// A conflicting default must not decide the diagnosis for a pinned dimension.
	if hasRT && hasCH && isPinnedSource(merged.runtime.src) != isPinnedSource(merged.channel.src) {
		rt, rtOK := facts.findRuntime(unwrapRuntimeName(merged.runtime.val))
		ch, chOK := facts.findChannel(unwrapChannelName(merged.channel.val))
		if !rtOK || !chOK || !pairCompatible(rt, ch) {
			if isPinnedSource(merged.channel.src) {
				merged.runtime = sourcedRuntime{}
				hasRT = false
			} else {
				merged.channel = sourcedChannel{}
				hasCH = false
			}
		}
	}
	// A preset's model belongs to that preset. Suggestions for a replacement
	// channel must preserve only models explicitly requested by the caller.
	requested := merged.model.val
	if !isExplicitSource(merged.model.src) {
		requested = opt.None[ModelQuery]()
	}
	// Both runtime and channel specified.
	if hasRT && hasCH {
		rtName := unwrapRuntimeName(merged.runtime.val)
		chName := unwrapChannelName(merged.channel.val)
		rtDecl, chDecl, blockFail := validatePairOnMachine(machine, rtName, chName, requested, finalCap, facts)
		if blockFail == nil {
			// #24899 launcher-level read-only preflight: a launcher alias the machine marks as unable to enforce
			// read-only blocks the pair. A default-layer choice may reroute to a capable pair with a switch notice;
			// a caller-named launcher/channel or a tier preset is a named selection and fails closed with the
			// structured readonly_unsupported alternatives, never a silent reroute.
			if launcherForPair(machine, rtDecl, chDecl, merged.launcher, finalCap, facts).blocksReadonly() {
				// The reroute below is for an implicit/derived legacy launcher alias. A launcher the caller named
				// directly or via a tier preset (merged.launcher pinned) is the caller's selection and must fail
				// closed; a preset that only pins runtime/channel (e.g. the Codex gw-codex alias conflict in
				// TestResolveReadonlyCodexLauncherConflicts) keeps main's reroute-to-the-runtime behavior.
				if !isPinnedSource(merged.launcher.src) && !isExplicitSource(merged.channel.src) {
					req := pairRequest{runtime: opt.Some(rtName), model: merged.model.val, capability: finalCap}
					if fbRT, fbCH, fbNotice, ok := selectBestPair(machine, req, facts); ok {
						n := ResolutionNotice{kind: NoticeKindPairSwitchedReadonly(), skippedRuntime: opt.Some(rtName), skippedChannel: opt.Some(chName)}
						return fbRT, fbCH, SourceLauncherDefault(), SourceLauncherDefault(), preferSwitchNotice(n, fbNotice), nil
					}
				}
				return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, readonlyLauncherFailure(machine, rtDecl, facts)
			}
			// Skip default runtime that cannot enforce the required capability (e.g. readonly).
			if !runtimeSupportsCapability(machine, rtDecl, finalCap, facts.caller.promptReadonly) && !isPinnedSource(merged.runtime.src) {
				req := pairRequest{model: merged.model.val, capability: finalCap}
				chSrc := SourceLauncherDefault()
				if isPinnedSource(merged.channel.src) {
					req.channel = opt.Some(chName)
					chSrc = merged.channel.src
				}
				fbRT, fbCH, fbNotice, fbOK := selectBestPair(machine, req, facts)
				if fbOK {
					n := ResolutionNotice{
						kind:           NoticeKindPairSwitchedReadonly(),
						skippedRuntime: opt.Some(rtName),
						skippedChannel: opt.Some(chName),
					}
					return fbRT, fbCH, SourceLauncherDefault(), chSrc, preferSwitchNotice(n, fbNotice), nil
				}
			}
			// When both runtime and channel come from space/model defaults (not explicit or preset)
			// and an explicit model does not match the default pair, route to a healthy pair whose catalog lists it.
			// A pair that only passes the ID on (a passthrough channel, a catalog nobody read) is no evidence that it
			// serves the model: the default pair then answers for it, with its own match or refusal (#26169).
			if !merged.model.val.IsNone() && isExplicitSource(merged.model.src) &&
				!isPinnedSource(merged.runtime.src) && !isPinnedSource(merged.channel.src) {
				q := unwrapModelQuery(merged.model.val)
				curCands := buildPairCandidatesNoAlts(machine, rtDecl, chDecl)
				if !modelMatchesCandidates(q, curCands) {
					fbRT, fbCH, fbNotice, fbOK := selectBestPair(machine, pairRequest{
						model:      merged.model.val,
						capability: finalCap,
					}, facts)
					if fbOK {
						fbCands := buildPairCandidatesNoAlts(machine, fbRT, fbCH)
						if modelListedBy(q, fbCands) {
							return fbRT, fbCH, SourceLauncherDefault(), SourceLauncherDefault(), fbNotice, nil
						}
					}
				}
			}
			return rtDecl, chDecl, merged.runtime.src, merged.channel.src, noNotice, nil
		}
		// A configured default can outrank the selected pair even when catalog ranking differs.
		switchNotice := func(other opt.Option[ResolutionNotice]) opt.Option[ResolutionNotice] {
			if machine.isNotLoggedIn(chName) || machine.isPairUnhealthy(rtName, chName) {
				return opt.Some(ResolutionNotice{kind: healthSwitchKind(machine, chName), skippedRuntime: opt.Some(rtName), skippedChannel: opt.Some(chName)})
			}
			return other
		}
		if !isPinnedSource(merged.runtime.src) && !isPinnedSource(merged.channel.src) {
			req := pairRequest{model: merged.model.val, capability: finalCap}
			if machine.isNotLoggedIn(chName) || machine.isPairUnhealthy(rtName, chName) {
				// Try the picker's stand-in, then the original runtime, before switching families.
				req.model = requested
				local := pairRequest{runtime: opt.Some(rtName), model: requested, capability: finalCap}
				if machine.isNotLoggedIn(chName) {
					local.channel = machine.signedInStandIn
				}
				for {
					rt, ch, localNotice, ok := selectBestPair(machine, local, facts)
					if ok && (requested.IsNone() || modelMatchesCandidates(unwrapModelQuery(requested), buildPairCandidatesNoAlts(machine, rt, ch))) {
						return rt, ch, SourceLauncherDefault(), SourceLauncherDefault(), switchNotice(localNotice), nil
					}
					if local.channel.IsNone() {
						break
					}
					local.channel = opt.None[ChannelName]()
				}
			}
			if rt, ch, notice, ok := selectBestPair(machine, req, facts); ok {
				return rt, ch, SourceLauncherDefault(), SourceLauncherDefault(), switchNotice(notice), nil
			}
		}
		// If only runtime is explicit (channel came from default), try another runnable channel for that runtime.
		if isPinnedSource(merged.runtime.src) && !isPinnedSource(merged.channel.src) {
			fbRT, fbCH, fbNotice, fbOK := selectBestPair(machine, pairRequest{
				runtime:    opt.Some(rtName),
				model:      merged.model.val,
				capability: finalCap,
			}, facts)
			if fbOK {
				return fbRT, fbCH, merged.runtime.src, SourceLauncherDefault(), switchNotice(fbNotice), nil
			}
			// If the explicit runtime has a runnable channel on this machine for writable tasks
			// but was filtered out solely because it cannot enforce read-only, report
			// readonly_unsupported instead of the stale default channel's incompatibility error.
			if finalCap == CapabilityReadonly() {
				if foundRT, ok := facts.findRuntime(rtName); ok {
					if runnableWritable := pickBestPair(machine, pairRequest{
						runtime:    opt.Some(rtName),
						model:      merged.model.val,
						capability: CapabilityFull(),
					}, facts); !runnableWritable.IsNone() {
						return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, readonlyLauncherFailure(machine, foundRT, facts)
					}
				}
			}
		}
		// If only channel is explicit (runtime came from default), try another runnable runtime on that channel.
		if !isPinnedSource(merged.runtime.src) && isPinnedSource(merged.channel.src) {
			fbRT, fbCH, fbNotice, fbOK := selectBestPair(machine, pairRequest{
				channel:    opt.Some(chName),
				model:      merged.model.val,
				capability: finalCap,
			}, facts)
			if fbOK {
				return fbRT, fbCH, SourceLauncherDefault(), merged.channel.src, switchNotice(fbNotice), nil
			}
		}
		if facts.unhealthyPolicy == UnhealthyPolicyPrefer() && isNonLoginUnhealthyBlock(blockFail) && machine.isPairDeferrable(rtName, chName) {
			if rtDecl, chDecl, ok := validatePairAllowingUnhealthy(machine, rtName, chName, finalCap, merged.launcher, facts); ok {
				notice := opt.Some(ResolutionNotice{
					kind:           NoticeKindPairUsedUnhealthy(),
					skippedRuntime: opt.Some(rtName),
					skippedChannel: opt.Some(chName),
				})
				return rtDecl, chDecl, merged.runtime.src, merged.channel.src, notice, nil
			}
		}
		return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, blockFail
	}

	// Only one or neither specified: select best runnable pair matching specified dimension(s).
	fbRT, fbCH, fbNotice, found := selectBestPair(machine, pairRequest{
		runtime:    merged.runtime.val,
		channel:    merged.channel.val,
		model:      merged.model.val,
		capability: finalCap,
	}, facts)
	if found {
		rtSrc := merged.runtime.src
		if rtSrc == (Source{}) {
			rtSrc = SourceLauncherDefault()
		}
		chSrc := merged.channel.src
		if chSrc == (Source{}) {
			chSrc = SourceLauncherDefault()
		}
		return fbRT, fbCH, rtSrc, chSrc, fbNotice, nil
	}

	// If a single non-pinned dimension (runtime or channel) had no eligible pair (e.g. readonly or unhealthy),
	// try relaxing that non-pinned dimension before refusing.
	if hasRT && !isPinnedSource(merged.runtime.src) {
		rtName := unwrapRuntimeName(merged.runtime.val)
		altRT, altCH, altNotice, altOK := selectBestPair(machine, pairRequest{
			model:      merged.model.val,
			capability: finalCap,
		}, facts)
		if altOK {
			notice := altNotice
			if rtDecl, known := facts.findRuntime(rtName); known && !runtimeSupportsCapability(machine, rtDecl, finalCap, facts.caller.promptReadonly) {
				notice = opt.Some(ResolutionNotice{
					kind:           NoticeKindPairSwitchedReadonly(),
					skippedRuntime: opt.Some(rtName),
				})
			}
			return altRT, altCH, SourceLauncherDefault(), SourceLauncherDefault(), notice, nil
		}
	}
	if hasCH && !isPinnedSource(merged.channel.src) {
		chName := unwrapChannelName(merged.channel.val)
		altRT, altCH, altNotice, altOK := selectBestPair(machine, pairRequest{
			model:      merged.model.val,
			capability: finalCap,
		}, facts)
		if altOK {
			notice := altNotice
			if machine.isNotLoggedIn(chName) || unhealthyChannel(machine, chName, facts) {
				notice = opt.Some(ResolutionNotice{
					kind:           healthSwitchKind(machine, chName),
					skippedChannel: opt.Some(chName),
				})
			}
			return altRT, altCH, SourceLauncherDefault(), SourceLauncherDefault(), notice, nil
		}
	}
	if facts.unhealthyPolicy == UnhealthyPolicyPrefer() {
		if fbRT, fbCH, ok := selectBestUnhealthyFallbackPair(machine, pairRequest{
			runtime:    merged.runtime.val,
			channel:    merged.channel.val,
			model:      merged.model.val,
			capability: finalCap,
		}, facts); ok {
			rtSrc := merged.runtime.src
			if rtSrc == (Source{}) {
				rtSrc = SourceLauncherDefault()
			}
			chSrc := merged.channel.src
			if chSrc == (Source{}) {
				chSrc = SourceLauncherDefault()
			}
			notice := opt.Some(ResolutionNotice{
				kind:           NoticeKindPairUsedUnhealthy(),
				skippedRuntime: opt.Some(fbRT.name),
				skippedChannel: opt.Some(fbCH.name),
			})
			return fbRT, fbCH, rtSrc, chSrc, notice, nil
		}
	}

	// Nothing runnable matched: emit the exact structured block reason with up to 3 alternatives.
	if hasRT {
		rtName := unwrapRuntimeName(merged.runtime.val)
		rtDecl, knownRT := facts.findRuntime(rtName)
		if !knownRT {
			return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, runtimeUnavailableFailure{
				Refusal:      fail.NewRefusal(fail.NewCode("launch.runtime.unknown")),
				machine:      machine.id,
				runtime:      rtName,
				reason:       RuntimeBlockUnknown(),
				alternatives: runnableAlternatives(machine, rtName, ChannelName{}, merged.model.val, finalCap, facts),
			}
		}
		if machine.readiness == ReadinessKnown() && !machine.hasRuntime(rtDecl.name) {
			return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, runtimeUnavailableFailure{
				Refusal:      fail.NewRefusal(fail.NewCode("launch.runtime.not_installed")),
				machine:      machine.id,
				runtime:      rtDecl.name,
				reason:       RuntimeBlockNotInstalled(),
				alternatives: runnableAlternatives(machine, rtDecl.name, ChannelName{}, merged.model.val, finalCap, facts),
			}
		}
		if !runtimeSupportsCapability(machine, rtDecl, finalCap, facts.caller.promptReadonly) {
			return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, runtimeUnavailableFailure{
				Refusal:      fail.NewRefusal(fail.NewCode("launch.runtime.readonly_unsupported")),
				machine:      machine.id,
				runtime:      rtDecl.name,
				reason:       RuntimeBlockReadonlyUnsupported(),
				alternatives: readonlyAlternatives(machine, rtDecl.name, ChannelName{}, merged.model.val, facts),
			}
		}
		native := ChannelName{channelName: "native:" + rtDecl.name.runtimeName}
		return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, channelFailureOnMachine(machine, rtName, native, requested, finalCap, facts)
	}
	if hasCH {
		return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, channelFailureOnMachine(machine, RuntimeName{}, unwrapChannelName(merged.channel.val), requested, finalCap, facts)
	}
	return RuntimeDecl{}, ChannelDecl{}, Source{}, Source{}, noNotice, machineUnavailableFailure{
		Refusal: fail.NewRefusal(fail.NewCode("launch.machine.no_candidate")),
		machine: opt.Some(machine.id),
		reason:  MachineBlockNoCandidate(),
	}
}

func channelFailureOnMachine(machine MachineFact, rt RuntimeName, name ChannelName, model opt.Option[ModelQuery], cap Capability, facts LaunchFacts) Fail {
	reason, code := ChannelBlockUnknown(), "launch.channel.unknown"
	if ch, ok := facts.findChannel(name); ok {
		reason, code = channelBlockOnMachine(machine, ch, unhealthyChannel(machine, name, facts))
		if rt != (RuntimeName{}) && reason == ChannelBlockIncompatible() {
			reason, code = ChannelBlockNotReady(), "launch.channel.not_ready"
		}
	} else if rt != (RuntimeName{}) {
		reason, code = ChannelBlockNotReady(), "launch.channel.not_ready"
	}
	return channelUnavailableFailure{Refusal: fail.NewRefusal(fail.NewCode(code)), machine: machine.id, channel: name, reason: reason, alternatives: runnableAlternatives(machine, rt, name, model, cap, facts)}
}

func validatePairOnMachine(
	machine MachineFact,
	rtName RuntimeName,
	chName ChannelName,
	modelQuery opt.Option[ModelQuery],
	finalCap Capability,
	facts LaunchFacts,
) (RuntimeDecl, ChannelDecl, Fail) {
	rtDecl, okRT := facts.findRuntime(rtName)
	if !okRT {
		return RuntimeDecl{}, ChannelDecl{}, runtimeUnavailableFailure{
			Refusal:      fail.NewRefusal(fail.NewCode("launch.runtime.unknown")),
			machine:      machine.id,
			runtime:      rtName,
			reason:       RuntimeBlockUnknown(),
			alternatives: runnableAlternatives(machine, rtName, chName, modelQuery, finalCap, facts),
		}
	}
	chDecl, okCH := facts.findChannel(chName)
	if !okCH {
		return RuntimeDecl{}, ChannelDecl{}, channelUnavailableFailure{
			Refusal:      fail.NewRefusal(fail.NewCode("launch.channel.unknown")),
			machine:      machine.id,
			channel:      chName,
			reason:       ChannelBlockUnknown(),
			alternatives: runnableAlternatives(machine, rtName, chName, modelQuery, finalCap, facts),
		}
	}
	if !pairCompatible(rtDecl, chDecl) {
		return RuntimeDecl{}, ChannelDecl{}, channelUnavailableFailure{
			Refusal:      fail.NewRefusal(fail.NewCode("launch.channel.incompatible")),
			machine:      machine.id,
			channel:      chName,
			reason:       ChannelBlockIncompatible(),
			alternatives: runnableAlternatives(machine, rtName, chName, modelQuery, finalCap, facts),
		}
	}
	if machine.readiness == ReadinessKnown() && !machine.hasRuntime(rtName) {
		return RuntimeDecl{}, ChannelDecl{}, runtimeUnavailableFailure{
			Refusal:      fail.NewRefusal(fail.NewCode("launch.runtime.not_installed")),
			machine:      machine.id,
			runtime:      rtName,
			reason:       RuntimeBlockNotInstalled(),
			alternatives: runnableAlternatives(machine, rtName, chName, modelQuery, finalCap, facts),
		}
	}
	if unhealthy := machine.isPairUnhealthy(rtName, chName); unhealthy || !channelReadyOnMachine(machine, chDecl) {
		reason, code := channelBlockOnMachine(machine, chDecl, unhealthy)
		return RuntimeDecl{}, ChannelDecl{}, channelUnavailableFailure{
			Refusal:      fail.NewRefusal(fail.NewCode(code)),
			machine:      machine.id,
			channel:      chName,
			reason:       reason,
			alternatives: runnableAlternatives(machine, rtName, chName, modelQuery, finalCap, facts),
		}
	}
	return rtDecl, chDecl, nil
}

func isNonLoginUnhealthyBlock(f Fail) bool {
	cu, ok := f.(channelUnavailableFailure)
	return ok && cu.reason == ChannelBlockUnhealthy()
}

func validatePairAllowingUnhealthy(
	machine MachineFact,
	rtName RuntimeName,
	chName ChannelName,
	finalCap Capability,
	launcher sourcedLauncher,
	facts LaunchFacts,
) (RuntimeDecl, ChannelDecl, bool) {
	rtDecl, okRT := facts.findRuntime(rtName)
	chDecl, okCH := facts.findChannel(chName)
	if !okRT || !okCH || !pairCompatible(rtDecl, chDecl) {
		return RuntimeDecl{}, ChannelDecl{}, false
	}
	if machine.readiness == ReadinessKnown() && !machine.hasRuntime(rtName) {
		return RuntimeDecl{}, ChannelDecl{}, false
	}
	if !channelReadyOnMachine(machine, chDecl) {
		return RuntimeDecl{}, ChannelDecl{}, false
	}
	if launcherForPair(machine, rtDecl, chDecl, launcher, finalCap, facts).blocksReadonly() {
		return RuntimeDecl{}, ChannelDecl{}, false
	}
	return rtDecl, chDecl, true
}

func selectBestUnhealthyFallbackPair(
	machine MachineFact,
	req pairRequest,
	facts LaunchFacts,
) (RuntimeDecl, ChannelDecl, bool) {
	var candidates []pairCandidate
	for _, ch := range facts.channels.channelDeclList {
		if !req.channel.IsNone() && unwrapChannelName(req.channel) != ch.name {
			continue
		}
		if !channelReadyOnMachine(machine, ch) {
			continue
		}
		for _, rt := range facts.runtimes.runtimeDeclList {
			if !req.runtime.IsNone() && unwrapRuntimeName(req.runtime) != rt.name {
				continue
			}
			if machine.readiness == ReadinessKnown() && !machine.hasRuntime(rt.name) {
				continue
			}
			if !pairCompatible(rt, ch) || !machine.isPairDeferrable(rt.name, ch.name) {
				continue
			}
			if !runtimeSupportsCapability(machine, rt, req.capability, facts.caller.promptReadonly) {
				continue
			}
			if launcherForPair(machine, rt, ch, sourcedLauncher{}, req.capability, facts).blocksReadonly() {
				continue
			}
			score := pairTierRank(machine, rt, ch)
			tier := EdgeTierNative()
			if !req.model.IsNone() {
				q := unwrapModelQuery(req.model)
				mc := buildPairCandidatesNoAlts(machine, rt, ch)
				matched, mErr := outcome.Unpack(MatchModel(q, opt.None[Effort](), mc))
				if mErr == nil {
					tier = matched.tier
					score = matched.tier.rank()
					if matched.verification != VerificationVerified() {
						score += 5
					}
				} else {
					score += 20
				}
			}
			candidates = append(candidates, pairCandidate{runtime: rt.name, channel: ch.name, tier: tier, rank: Count{count: score}})
		}
	}
	if len(candidates) == 0 {
		return RuntimeDecl{}, ChannelDecl{}, false
	}
	slices.SortStableFunc(candidates, comparePairCandidate)
	best := candidates[0]
	rtDecl, okRT := facts.findRuntime(best.runtime)
	chDecl, okCH := facts.findChannel(best.channel)
	return rtDecl, chDecl, okRT && okCH
}

func pairCompatible(rt RuntimeDecl, ch ChannelDecl) bool {
	if !ch.runtime.IsNone() {
		bound := unwrapRuntimeName(ch.runtime)
		if bound != rt.name {
			return false
		}
		return true
	}
	if ch.kind == ChannelKindManaged() {
		return rt.managed == ManagedYes() && rt.speaksAny(ch.endpoints.protocolList)
	}
	return false
}

func channelReadyOnMachine(machine MachineFact, ch ChannelDecl) bool {
	if machine.isNotLoggedIn(ch.name) {
		return false
	}
	if ch.kind == ChannelKindManaged() {
		return machine.hasChannel(ch.name)
	}
	if machine.readiness == ReadinessKnown() {
		return machine.hasChannel(ch.name)
	}
	return true
}

// For a channel-only request, diagnose pair failures only after selection found no runnable pair.
func unhealthyChannel(machine MachineFact, name ChannelName, facts LaunchFacts) bool {
	if machine.isPairUnhealthy(RuntimeName{}, name) {
		return true
	}
	ch, ok := facts.findChannel(name)
	if !ok {
		return false
	}
	for _, rt := range facts.runtimes.runtimeDeclList {
		if pairCompatible(rt, ch) && machine.isPairUnhealthy(rt.name, name) {
			return true
		}
	}
	return false
}

func channelBlockOnMachine(machine MachineFact, ch ChannelDecl, unhealthy bool) (ChannelBlock, string) {
	if machine.isNotLoggedIn(ch.name) {
		return ChannelBlockNotLoggedIn(), "launch.channel.not_logged_in"
	}
	if unhealthy {
		return ChannelBlockUnhealthy(), "launch.channel.unhealthy"
	}
	if ch.kind == ChannelKindManaged() && !machine.hasChannel(ch.name) {
		return ChannelBlockOutOfScope(), "launch.channel.out_of_scope"
	}
	if !machine.hasChannel(ch.name) {
		return ChannelBlockNotReady(), "launch.channel.not_ready"
	}
	return ChannelBlockIncompatible(), "launch.channel.incompatible"
}

func comparePairCandidate(a, b pairCandidate) int {
	return cmp.Or(
		cmp.Compare(a.rank.count, b.rank.count),
		cmp.Compare(a.channel.channelName, b.channel.channelName),
		cmp.Compare(a.runtime.runtimeName, b.runtime.runtimeName),
	)
}

// bestPair is the runtime and channel pickBestPair chose for a request, with the notice that says which better pair it
// passed over (a read-only or an unhealthy one), when it did.
type bestPair struct {
	runtime RuntimeDecl
	channel ChannelDecl
	notice  opt.Option[ResolutionNotice]
}

// selectBestPair is pickBestPair's pair as its parts, and whether there was one (when there was not: zero decls and no
// notice).
func selectBestPair(
	machine MachineFact,
	req pairRequest,
	facts LaunchFacts,
) (RuntimeDecl, ChannelDecl, opt.Option[ResolutionNotice], bool) {
	var best bestPair
	found := false
	pickBestPair(machine, req, facts).Match(func(b bestPair) { best, found = b, true }, func() {})
	return best.runtime, best.channel, best.notice, found
}

// pickBestPair is the best runnable runtime and channel for req on machine, or none when no pair can run.
func pickBestPair(
	machine MachineFact,
	req pairRequest,
	facts LaunchFacts,
) opt.Option[bestPair] {
	var candidates []pairCandidate
	var skippedReadonly []pairCandidate
	var skippedUnhealthy []pairCandidate
	for _, ch := range facts.channels.channelDeclList {
		if !req.channel.IsNone() && unwrapChannelName(req.channel) != ch.name {
			continue
		}
		signedOut := machine.isNotLoggedIn(ch.name)
		if !signedOut && !channelReadyOnMachine(machine, ch) {
			continue
		}
		for _, rt := range facts.runtimes.runtimeDeclList {
			if !req.runtime.IsNone() && unwrapRuntimeName(req.runtime) != rt.name {
				continue
			}
			if machine.readiness == ReadinessKnown() && !machine.hasRuntime(rt.name) {
				continue
			}
			if !pairCompatible(rt, ch) {
				continue
			}
			score := pairTierRank(machine, rt, ch)
			tier := EdgeTierNative()
			if !req.model.IsNone() {
				q := unwrapModelQuery(req.model)
				mc := buildPairCandidatesNoAlts(machine, rt, ch)
				matched, mErr := outcome.Unpack(MatchModel(q, opt.None[Effort](), mc))
				if mErr == nil {
					tier = matched.tier
					score = matched.tier.rank()
					if matched.verification != VerificationVerified() {
						score += 5
					}
				} else {
					score += 20
				}
			}
			cand := pairCandidate{
				runtime: rt.name,
				channel: ch.name,
				tier:    tier,
				rank:    Count{count: score},
			}
			if !runtimeSupportsCapability(machine, rt, req.capability, facts.caller.promptReadonly) {
				skippedReadonly = append(skippedReadonly, cand)
				continue
			}
			if launcherForPair(machine, rt, ch, sourcedLauncher{}, req.capability, facts).blocksReadonly() {
				skippedReadonly = append(skippedReadonly, cand)
				continue
			}
			if signedOut || machine.isPairUnhealthy(rt.name, ch.name) {
				skippedUnhealthy = append(skippedUnhealthy, cand)
				continue
			}
			candidates = append(candidates, cand)
		}
	}
	if len(candidates) == 0 {
		return opt.None[bestPair]()
	}
	slices.SortStableFunc(candidates, comparePairCandidate)
	best := candidates[0]
	rtDecl, okRT := facts.findRuntime(best.runtime)
	chDecl, okCH := facts.findChannel(best.channel)
	if !okRT || !okCH {
		return opt.None[bestPair]()
	}
	var notice opt.Option[ResolutionNotice]
	if len(skippedReadonly) > 0 {
		slices.SortStableFunc(skippedReadonly, comparePairCandidate)
		if comparePairCandidate(skippedReadonly[0], best) < 0 {
			notice = opt.Some(ResolutionNotice{
				kind:           NoticeKindPairSwitchedReadonly(),
				skippedRuntime: opt.Some(skippedReadonly[0].runtime),
				skippedChannel: opt.Some(skippedReadonly[0].channel),
			})
		}
	}
	if notice.IsNone() && len(skippedUnhealthy) > 0 {
		slices.SortStableFunc(skippedUnhealthy, comparePairCandidate)
		if comparePairCandidate(skippedUnhealthy[0], best) < 0 {
			notice = opt.Some(ResolutionNotice{
				kind:           healthSwitchKind(machine, skippedUnhealthy[0].channel),
				skippedRuntime: opt.Some(skippedUnhealthy[0].runtime),
				skippedChannel: opt.Some(skippedUnhealthy[0].channel),
			})
		}
	}
	return opt.Some(bestPair{runtime: rtDecl, channel: chDecl, notice: notice})
}

func runnableAlternatives(
	machine MachineFact,
	avoidRT RuntimeName,
	avoidCH ChannelName,
	wantModel opt.Option[ModelQuery],
	finalCap Capability,
	facts LaunchFacts,
) ExecAlternativeList {
	var list []pairCandidate
	for _, ch := range facts.channels.channelDeclList {
		if !channelReadyOnMachine(machine, ch) {
			continue
		}
		for _, rt := range facts.runtimes.runtimeDeclList {
			if rt.name.isUnknown() || (rt.name == avoidRT && ch.name == avoidCH) {
				continue
			}
			if machine.readiness == ReadinessKnown() && !machine.hasRuntime(rt.name) {
				continue
			}
			if !pairCompatible(rt, ch) {
				continue
			}
			if !runtimeSupportsCapability(machine, rt, finalCap, facts.caller.promptReadonly) {
				continue
			}
			if launcherForPair(machine, rt, ch, sourcedLauncher{}, finalCap, facts).blocksReadonly() {
				continue
			}
			if machine.isPairUnhealthy(rt.name, ch.name) {
				continue
			}
			tier := EdgeTierNative()
			if !wantModel.IsNone() {
				q := unwrapModelQuery(wantModel)
				mc := buildPairCandidatesNoAlts(machine, rt, ch)
				matched, mErr := outcome.Unpack(MatchModel(q, opt.None[Effort](), mc))
				if mErr != nil || matched.verification != VerificationVerified() {
					continue
				}
				tier = matched.tier
			}
			near := 1
			if (avoidRT != (RuntimeName{}) && rt.name == avoidRT) || (avoidCH != (ChannelName{}) && ch.name == avoidCH) {
				near = 0
			}
			score := near*10 + tier.rank()
			list = append(list, pairCandidate{
				runtime: rt.name,
				channel: ch.name,
				tier:    tier,
				rank:    Count{count: score},
			})
		}
	}
	slices.SortStableFunc(list, comparePairCandidate)
	out := make([]ExecAlternative, 0, min(len(list), maxAlternatives))
	for _, c := range list {
		if len(out) == maxAlternatives {
			break
		}
		out = append(out, ExecAlternative{runtime: c.runtime, channel: c.channel, tier: c.tier})
	}
	return ExecAlternativeList{execAlternativeList: out}
}

func readonlyAlternatives(
	machine MachineFact,
	avoidRT RuntimeName,
	avoidCH ChannelName,
	wantModel opt.Option[ModelQuery],
	facts LaunchFacts,
) ExecAlternativeList {
	var list []pairCandidate
	for _, ch := range facts.channels.channelDeclList {
		if !channelReadyOnMachine(machine, ch) {
			continue
		}
		for _, rt := range facts.runtimes.runtimeDeclList {
			if rt.name.isUnknown() || (rt.name == avoidRT && ch.name == avoidCH) {
				continue
			}
			if rt.enforcesReadonly != ReadonlyEnforced() && !(rt.enforcesReadonly == ReadonlyPromptOnly() && machine.hasReadonlyEnforced(rt.name)) {
				continue
			}
			if launcherForPair(machine, rt, ch, sourcedLauncher{}, CapabilityReadonly(), facts).blocksReadonly() {
				continue
			}
			if machine.readiness == ReadinessKnown() && !machine.hasRuntime(rt.name) {
				continue
			}
			if !pairCompatible(rt, ch) {
				continue
			}
			if machine.isPairUnhealthy(rt.name, ch.name) {
				continue
			}
			tier := EdgeTierNative()
			if !wantModel.IsNone() {
				q := unwrapModelQuery(wantModel)
				mc := buildPairCandidatesNoAlts(machine, rt, ch)
				matched, mErr := outcome.Unpack(MatchModel(q, opt.None[Effort](), mc))
				if mErr == nil {
					tier = matched.tier
				}
			}
			list = append(list, pairCandidate{
				runtime: rt.name,
				channel: ch.name,
				tier:    tier,
				rank:    Count{count: tier.rank()},
			})
		}
	}
	slices.SortStableFunc(list, comparePairCandidate)
	out := make([]ExecAlternative, 0, min(len(list), maxAlternatives))
	for _, c := range list {
		if len(out) == maxAlternatives {
			break
		}
		out = append(out, ExecAlternative{runtime: c.runtime, channel: c.channel, tier: c.tier})
	}
	return ExecAlternativeList{execAlternativeList: out}
}

func buildPairCandidates(
	machine MachineFact,
	rt RuntimeDecl,
	ch ChannelDecl,
	wantModel opt.Option[ModelQuery],
	finalCap Capability,
	facts LaunchFacts,
) ModelCandidates {
	base := buildPairCandidatesNoAlts(machine, rt, ch)
	base.alternatives = runnableAlternatives(machine, rt.name, ch.name, wantModel, finalCap, facts)
	return base
}

func buildPairCandidatesNoAlts(machine MachineFact, rt RuntimeDecl, ch ChannelDecl) ModelCandidates {
	pairOffer, hasPair := machine.findPairOffer(rt.name, ch.name)
	if hasPair {
		offers := pairOffer.offers
		if len(offers.modelOfferList) == 0 && len(ch.offers.modelOfferList) > 0 && pairOffer.state == CatalogStateKnown() {
			offers = ch.offers
		}
		return ModelCandidates{
			state:          pairOffer.state,
			policy:         ch.policy,
			offers:         offers,
			nativeFamily:   rt.primaryFamily(),
			runtimeAliases: pairOffer.runtimeAliases,
		}
	}
	state := CatalogStateKnown()
	if len(ch.offers.modelOfferList) == 0 && ch.policy != ModelPolicyFixed() {
		state = CatalogStateUnknown()
	}
	return ModelCandidates{
		state:        state,
		policy:       ch.policy,
		offers:       ch.offers,
		nativeFamily: rt.primaryFamily(),
	}
}

func pairTierRank(machine MachineFact, rt RuntimeDecl, ch ChannelDecl) int {
	mc := buildPairCandidatesNoAlts(machine, rt, ch)
	if len(mc.offers.modelOfferList) == 0 {
		return 1
	}
	best := 3
	for _, o := range mc.offers.modelOfferList {
		if r := o.tier.rank(); r < best {
			best = r
		}
	}
	return best
}

func fallbackPairModel(cands ModelCandidates, ch ChannelDecl) (ModelID, ModelID, EdgeTier, EffortList, EffortWire, EffortModelList, bool) {
	// 1. Explicit default offer in candidate list.
	for _, o := range cands.offers.modelOfferList {
		if o.isDefault == ModelDefaultYes() {
			return o.canonical, o.effectiveWireModel(), o.tier, o.efforts, o.effortWire, o.effortModels, true
		}
	}
	// 2. Channel's declared default model.
	if !ch.defaultModel.IsNone() {
		def := unwrapModelID(ch.defaultModel)
		for _, o := range cands.offers.modelOfferList {
			if o.canonical == def {
				return o.canonical, o.effectiveWireModel(), o.tier, o.efforts, o.effortWire, o.effortModels, true
			}
		}
		return def, def, EdgeTierNative(), EffortList{}, EffortWire{}, EffortModelList{}, true
	}
	// 3. First listed offer in candidate list.
	if len(cands.offers.modelOfferList) > 0 {
		o := cands.offers.modelOfferList[0]
		return o.canonical, o.effectiveWireModel(), o.tier, o.efforts, o.effortWire, o.effortModels, true
	}
	return ModelID{}, ModelID{}, EdgeTier{}, EffortList{}, EffortWire{}, EffortModelList{}, false
}

func effectiveSupportedEfforts(modelEfforts, runtimeEfforts EffortList) EffortList {
	if len(modelEfforts.effortList) > 0 {
		return modelEfforts
	}
	return runtimeEfforts
}

func resolveOutbound(level Capability, requested opt.Option[Outbound], caller Outbound) Outbound {
	if caller == OutboundDenied() {
		return OutboundDenied()
	}
	if !requested.IsNone() {
		return unwrapOutbound(requested)
	}
	if level == CapabilityReadonly() {
		return OutboundDenied()
	}
	return OutboundAllowed()
}

func clampPlanThen(requested opt.Option[Capability], ceiling Capability) opt.Option[Capability] {
	if requested.IsNone() {
		return opt.None[Capability]()
	}
	val := unwrapCapability(requested)
	if val.Exceeds(ceiling) {
		return opt.Some(ceiling)
	}
	return opt.Some(val)
}

// --- Layer pickers ---

func pickRuntime(explicit, preset, space, model opt.Option[RuntimeName]) sourcedRuntime {
	switch {
	case !explicit.IsNone():
		return sourcedRuntime{val: explicit, src: SourceExplicit()}
	case !preset.IsNone():
		return sourcedRuntime{val: preset, src: SourcePreset()}
	case !space.IsNone():
		return sourcedRuntime{val: space, src: SourceSpaceDefault()}
	case !model.IsNone():
		return sourcedRuntime{val: model, src: SourceModelConfig()}
	default:
		return sourcedRuntime{}
	}
}

func pickChannel(explicit, preset, space, model opt.Option[ChannelName]) sourcedChannel {
	switch {
	case !explicit.IsNone():
		return sourcedChannel{val: explicit, src: SourceExplicit()}
	case !preset.IsNone():
		return sourcedChannel{val: preset, src: SourcePreset()}
	case !space.IsNone():
		return sourcedChannel{val: space, src: SourceSpaceDefault()}
	case !model.IsNone():
		return sourcedChannel{val: model, src: SourceModelConfig()}
	default:
		return sourcedChannel{}
	}
}

func pickLauncher(explicit, preset, space, model opt.Option[LauncherAlias]) sourcedLauncher {
	switch {
	case !explicit.IsNone():
		return sourcedLauncher{val: explicit, src: SourceExplicit()}
	case !preset.IsNone():
		return sourcedLauncher{val: preset, src: SourcePreset()}
	case !space.IsNone():
		return sourcedLauncher{val: space, src: SourceSpaceDefault()}
	case !model.IsNone():
		return sourcedLauncher{val: model, src: SourceModelConfig()}
	default:
		return sourcedLauncher{}
	}
}

func pickModel(explicit, preset, space, model opt.Option[ModelQuery]) sourcedModel {
	switch {
	case !explicit.IsNone():
		return sourcedModel{val: explicit, src: SourceExplicit()}
	case !preset.IsNone():
		return sourcedModel{val: preset, src: SourcePreset()}
	case !space.IsNone():
		return sourcedModel{val: space, src: SourceSpaceDefault()}
	case !model.IsNone():
		return sourcedModel{val: model, src: SourceModelConfig()}
	default:
		return sourcedModel{}
	}
}

func pickEffort(explicit, preset, space, model opt.Option[Effort]) sourcedEffort {
	switch {
	case !explicit.IsNone():
		return sourcedEffort{val: explicit, src: SourceExplicit()}
	case !preset.IsNone():
		return sourcedEffort{val: preset, src: SourcePreset()}
	case !space.IsNone():
		return sourcedEffort{val: space, src: SourceSpaceDefault()}
	case !model.IsNone():
		return sourcedEffort{val: model, src: SourceModelConfig()}
	default:
		return sourcedEffort{}
	}
}

func pickSpeed(explicit, preset, space, model opt.Option[Speed]) sourcedSpeed {
	switch {
	case !explicit.IsNone():
		return sourcedSpeed{val: explicit, src: SourceExplicit()}
	case !preset.IsNone():
		return sourcedSpeed{val: preset, src: SourcePreset()}
	case !space.IsNone():
		return sourcedSpeed{val: space, src: SourceSpaceDefault()}
	case !model.IsNone():
		return sourcedSpeed{val: model, src: SourceModelConfig()}
	default:
		return sourcedSpeed{}
	}
}

func pickCapability(explicit, preset, space, model opt.Option[Capability]) sourcedCapability {
	switch {
	case !explicit.IsNone():
		return sourcedCapability{val: explicit, src: SourceExplicit()}
	case !preset.IsNone():
		return sourcedCapability{val: preset, src: SourcePreset()}
	case !space.IsNone():
		return sourcedCapability{val: space, src: SourceSpaceDefault()}
	case !model.IsNone():
		return sourcedCapability{val: model, src: SourceModelConfig()}
	default:
		return sourcedCapability{}
	}
}

func firstOptWorkdir(a, b, c opt.Option[WorkdirPath]) opt.Option[WorkdirPath] {
	if !a.IsNone() {
		return a
	}
	if !b.IsNone() {
		return b
	}
	return c
}

func firstOptHost(a, b, c, d opt.Option[Host]) opt.Option[Host] {
	if !a.IsNone() {
		return a
	}
	if !b.IsNone() {
		return b
	}
	if !c.IsNone() {
		return c
	}
	return d
}

func presetOptRuntime(has bool, p PresetDecl) opt.Option[RuntimeName] {
	if !has {
		return opt.None[RuntimeName]()
	}
	return p.runtime
}

func presetOptChannel(has bool, p PresetDecl) opt.Option[ChannelName] {
	if !has {
		return opt.None[ChannelName]()
	}
	return p.channel
}

func presetOptLauncher(has bool, p PresetDecl) opt.Option[LauncherAlias] {
	if !has {
		return opt.None[LauncherAlias]()
	}
	return p.launcher
}

func presetOptModel(has bool, p PresetDecl) opt.Option[ModelQuery] {
	if !has {
		return opt.None[ModelQuery]()
	}
	return p.model
}

func presetOptEffort(has bool, p PresetDecl) opt.Option[Effort] {
	if !has {
		return opt.None[Effort]()
	}
	return p.effort
}

func presetOptSpeed(has bool, p PresetDecl) opt.Option[Speed] {
	if !has {
		return opt.None[Speed]()
	}
	return p.speed
}

func presetOptCapability(has bool, p PresetDecl) opt.Option[Capability] {
	if !has {
		return opt.None[Capability]()
	}
	return p.capability
}

// --- Safe Option unwrappers (only called after !IsNone()) ---

func modelMatchesCandidates(q ModelQuery, cands ModelCandidates) bool {
	return MatchModel(q, opt.None[Effort](), cands).IsOk()
}

// modelListedBy reports whether cands' catalog lists q, as opposed to passing it on unread.
func modelListedBy(q ModelQuery, cands ModelCandidates) bool {
	matched, miss := outcome.Unpack(MatchModel(q, opt.None[Effort](), cands))
	return miss == nil && matched.verification == VerificationVerified()
}

func preferSwitchNotice(switchNotice ResolutionNotice, fallback opt.Option[ResolutionNotice]) opt.Option[ResolutionNotice] {
	if switchNotice.kind == (NoticeKind{}) {
		return fallback
	}
	return opt.Some(switchNotice)
}

func unwrapMachineID(o opt.Option[agentref.MachineID]) agentref.MachineID {
	var zero agentref.MachineID
	return opt.Fold(o, func(v agentref.MachineID) agentref.MachineID { return v }, func() agentref.MachineID { return zero })
}

func unwrapPoolName(o opt.Option[PoolName]) PoolName {
	return opt.Fold(o, func(v PoolName) PoolName { return v }, func() PoolName { return PoolName{} })
}

func unwrapPresetName(o opt.Option[PresetName]) PresetName {
	return opt.Fold(o, func(v PresetName) PresetName { return v }, func() PresetName { return PresetName{} })
}

func unwrapLauncherAlias(o opt.Option[LauncherAlias]) LauncherAlias {
	return opt.Fold(o, func(v LauncherAlias) LauncherAlias { return v }, func() LauncherAlias { return LauncherAlias{} })
}

func unwrapRuntimeName(o opt.Option[RuntimeName]) RuntimeName {
	return opt.Fold(o, func(v RuntimeName) RuntimeName { return v }, func() RuntimeName { return RuntimeName{} })
}

func unwrapChannelName(o opt.Option[ChannelName]) ChannelName {
	return opt.Fold(o, func(v ChannelName) ChannelName { return v }, func() ChannelName { return ChannelName{} })
}

func unwrapModelQuery(o opt.Option[ModelQuery]) ModelQuery {
	return opt.Fold(o, func(v ModelQuery) ModelQuery { return v }, func() ModelQuery { return ModelQuery{} })
}

func unwrapModelID(o opt.Option[ModelID]) ModelID {
	return opt.Fold(o, func(v ModelID) ModelID { return v }, func() ModelID { return ModelID{} })
}

func unwrapEffort(o opt.Option[Effort]) Effort {
	return opt.Fold(o, func(v Effort) Effort { return v }, func() Effort { return Effort{} })
}

func unwrapSpeed(o opt.Option[Speed]) Speed {
	return opt.Fold(o, func(v Speed) Speed { return v }, func() Speed { return Speed{} })
}

func unwrapCapability(o opt.Option[Capability]) Capability {
	return opt.Fold(o, func(v Capability) Capability { return v }, func() Capability { return Capability{} })
}

func unwrapOutbound(o opt.Option[Outbound]) Outbound {
	return opt.Fold(o, func(v Outbound) Outbound { return v }, func() Outbound { return Outbound{} })
}

func unwrapNotice(o opt.Option[ResolutionNotice]) ResolutionNotice {
	return opt.Fold(o, func(v ResolutionNotice) ResolutionNotice { return v }, func() ResolutionNotice { return ResolutionNotice{} })
}
