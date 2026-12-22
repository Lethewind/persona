package launch

import (
	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// PlacementKind selects how a launch picks a target computer. The zero PlacementKind is unset.
type PlacementKind struct{ placementKind uint8 }

// PlacementKindMachine targets one explicit computer.
func PlacementKindMachine() PlacementKind { return PlacementKind{placementKind: 1} }

// PlacementKindPool targets a named execution pool.
func PlacementKindPool() PlacementKind { return PlacementKind{placementKind: 2} }

// PlacementKindFlexible lets the resolver pick the best online capable computer.
func PlacementKindFlexible() PlacementKind { return PlacementKind{placementKind: 3} }

// PlacementSpec describes where the agent should run. The zero PlacementSpec is unspecified (falls back to defaults or flexible).
type PlacementSpec struct {
	kind    PlacementKind
	machine opt.Option[agentref.MachineID]
	pool    opt.Option[PoolName]
}

// FailInvalidMachine returns a launch.Fail indicating an invalid machine identifier.
func FailInvalidMachine() Fail {
	return invalidOne("launch.machine.invalid", "machine")
}

// NewPlacementMachine targets one explicit computer. A zero machine is a defect.
func NewPlacementMachine(machine agentref.MachineID) PlacementSpec {
	var zero agentref.MachineID
	if machine == zero {
		defect.Raise("launch.NewPlacementMachine", "the zero MachineID")
	}
	return PlacementSpec{kind: PlacementKindMachine(), machine: opt.Some(machine)}
}

// NewPlacementPool targets an execution pool. A zero pool is a defect.
func NewPlacementPool(pool PoolName) PlacementSpec {
	if pool == (PoolName{}) {
		defect.Raise("launch.NewPlacementPool", "the zero PoolName")
	}
	return PlacementSpec{kind: PlacementKindPool(), pool: opt.Some(pool)}
}

// NewPlacementFlexible requests flexible automatic placement across online computers.
func NewPlacementFlexible() PlacementSpec {
	return PlacementSpec{kind: PlacementKindFlexible()}
}

// WorkdirSpec describes the working directory, optional worktree branch, and host runtime.
// The zero WorkdirSpec is an unspecified workdir (all three dimensions empty).
type WorkdirSpec struct {
	dir    opt.Option[WorkdirPath]
	branch opt.Option[BranchName]
	host   opt.Option[Host]
}

// NewWorkdirSpec constructs a WorkdirSpec from optional directory, branch, and host kind.
func NewWorkdirSpec(dir opt.Option[WorkdirPath], branch opt.Option[BranchName], host opt.Option[Host]) WorkdirSpec {
	return WorkdirSpec{dir: dir, branch: branch, host: host}
}

// PayloadSpec describes non-execution launch payload options (prompt, attachments, secret env, ultracode, aliases).
// The zero PayloadSpec is an empty payload.
type PayloadSpec struct {
	prompt       opt.Option[PromptText]
	attachments  Count
	secretEnv    Feature
	ultracode    Feature
	modelAliases Feature
}

// PayloadSpecBuilder constructs a PayloadSpec. The zero PayloadSpecBuilder is an empty payload builder.
type PayloadSpecBuilder struct{ payloadSpecBuilder PayloadSpec }

// NewPayloadSpecBuilder starts a PayloadSpec with all optional flags off.
func NewPayloadSpecBuilder() PayloadSpecBuilder {
	return PayloadSpecBuilder{
		payloadSpecBuilder: PayloadSpec{
			secretEnv:    FeatureOff(),
			ultracode:    FeatureOff(),
			modelAliases: FeatureOff(),
		},
	}
}

// WithPrompt sets the initial prompt text and attachment count.
func (b PayloadSpecBuilder) WithPrompt(prompt PromptText, attachments Count) PayloadSpecBuilder {
	p := b.payloadSpecBuilder
	p.prompt = opt.Some(prompt)
	p.attachments = attachments
	return PayloadSpecBuilder{payloadSpecBuilder: p}
}

// WithFeatures sets the secret_env, ultracode, and model_aliases toggles.
func (b PayloadSpecBuilder) WithFeatures(secretEnv, ultracode, modelAliases Feature) PayloadSpecBuilder {
	p := b.payloadSpecBuilder
	p.secretEnv = secretEnv
	p.ultracode = ultracode
	p.modelAliases = modelAliases
	return PayloadSpecBuilder{payloadSpecBuilder: p}
}

// Build returns the PayloadSpec.
func (b PayloadSpecBuilder) Build() (out outcome.Of[PayloadSpec, Fail]) {
	return out.Ok(b.payloadSpecBuilder)
}

// WorkSpec describes optional work-record (to-do) association; launching without a work record is completely valid.
// The zero WorkSpec is no to-do and non-readonly.
type WorkSpec struct {
	todo     opt.Option[TodoRef]
	readonly WorkReadonly
}

// NewWorkSpec constructs a WorkSpec with an optional to-do reference and readonly work flag.
func NewWorkSpec(todo opt.Option[TodoRef], readonly WorkReadonly) WorkSpec {
	if readonly == (WorkReadonly{}) {
		readonly = WorkReadonlyNo()
	}
	return WorkSpec{todo: todo, readonly: readonly}
}

// ExecutionDraft carries the caller's optional execution preferences before default layering and resolution.
// The zero ExecutionDraft is an empty draft with every dimension open.
type ExecutionDraft struct {
	runtime  opt.Option[RuntimeName]
	channel  opt.Option[ChannelName]
	model    opt.Option[ModelQuery]
	effort   opt.Option[Effort]
	speed    opt.Option[Speed]
	launcher opt.Option[LauncherAlias]
}

// ExecutionDraftBuilder constructs an ExecutionDraft with up to 4 parameters per call.
// The zero ExecutionDraftBuilder is an empty builder with every dimension open.
type ExecutionDraftBuilder struct{ executionDraftBuilder ExecutionDraft }

// NewExecutionDraftBuilder starts an empty ExecutionDraft.
func NewExecutionDraftBuilder() ExecutionDraftBuilder { return ExecutionDraftBuilder{} }

// WithRuntime sets an explicit runtime preference.
func (b ExecutionDraftBuilder) WithRuntime(runtime RuntimeName) ExecutionDraftBuilder {
	e := b.executionDraftBuilder
	e.runtime = opt.Some(runtime)
	return ExecutionDraftBuilder{executionDraftBuilder: e}
}

// WithChannel sets an explicit channel preference.
func (b ExecutionDraftBuilder) WithChannel(channel ChannelName) ExecutionDraftBuilder {
	e := b.executionDraftBuilder
	e.channel = opt.Some(channel)
	return ExecutionDraftBuilder{executionDraftBuilder: e}
}

// WithModel sets an explicit model query (canonical ID, shorthand, alias, or bare family).
func (b ExecutionDraftBuilder) WithModel(model ModelQuery) ExecutionDraftBuilder {
	e := b.executionDraftBuilder
	e.model = opt.Some(model)
	return ExecutionDraftBuilder{executionDraftBuilder: e}
}

// WithEffort sets an explicit thinking effort.
func (b ExecutionDraftBuilder) WithEffort(effort Effort) ExecutionDraftBuilder {
	e := b.executionDraftBuilder
	e.effort = opt.Some(effort)
	return ExecutionDraftBuilder{executionDraftBuilder: e}
}

// WithSpeed sets an explicit execution speed tier.
func (b ExecutionDraftBuilder) WithSpeed(speed Speed) ExecutionDraftBuilder {
	e := b.executionDraftBuilder
	e.speed = opt.Some(speed)
	return ExecutionDraftBuilder{executionDraftBuilder: e}
}

// WithLauncher sets an explicit legacy launcher alias (translated to runtime + channel inside Resolve).
func (b ExecutionDraftBuilder) WithLauncher(launcher LauncherAlias) ExecutionDraftBuilder {
	e := b.executionDraftBuilder
	e.launcher = opt.Some(launcher)
	return ExecutionDraftBuilder{executionDraftBuilder: e}
}

// Build returns the ExecutionDraft.
func (b ExecutionDraftBuilder) Build() (out outcome.Of[ExecutionDraft, Fail]) {
	return out.Ok(b.executionDraftBuilder)
}

// CapabilityDraft carries optional capability overrides requested by the caller.
// The zero CapabilityDraft is an unset override that inherits the caller's proven capability ceiling.
type CapabilityDraft struct {
	level    opt.Option[Capability]
	outbound opt.Option[Outbound]
	planThen opt.Option[Capability]
}

// NewCapabilityDraft constructs a CapabilityDraft from optional level, outbound policy, and post-plan level.
func NewCapabilityDraft(
	level opt.Option[Capability],
	outbound opt.Option[Outbound],
	planThen opt.Option[Capability],
) CapabilityDraft {
	return CapabilityDraft{level: level, outbound: outbound, planThen: planThen}
}

// LaunchDraft is the unified, entry-agnostic launch intent before layering defaults and resolving against facts.
// Every dimension is optional; a preset shortcut (tier) expands defaults without ever overriding explicit fields.
// The zero LaunchDraft is an empty flexible launch with all defaults inherited.
type LaunchDraft struct {
	placement  PlacementSpec
	workdir    WorkdirSpec
	execution  ExecutionDraft
	capability CapabilityDraft
	preset     opt.Option[PresetName]
	payload    PayloadSpec
	work       WorkSpec
	entry      opt.Option[EntryPoint]
}

// LaunchDraftBuilder builds a LaunchDraft cleanly across dimensions.
// The zero LaunchDraftBuilder is an empty flexible draft builder.
type LaunchDraftBuilder struct{ launchDraftBuilder LaunchDraft }

// NewLaunchDraftBuilder starts a LaunchDraft.
func NewLaunchDraftBuilder() LaunchDraftBuilder { return LaunchDraftBuilder{} }

// WithPlacement sets the placement specification (machine, pool, or flexible).
func (b LaunchDraftBuilder) WithPlacement(placement PlacementSpec) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.placement = placement
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// WithWorkdir sets the working directory, branch, and host preference.
func (b LaunchDraftBuilder) WithWorkdir(workdir WorkdirSpec) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.workdir = workdir
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// WithExecution sets explicit execution preferences (runtime, channel, model, effort, speed, legacy launcher).
func (b LaunchDraftBuilder) WithExecution(exec ExecutionDraft) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.execution = exec
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// WithPreset sets a named preset shortcut (tier) that fills unspecified dimensions only.
func (b LaunchDraftBuilder) WithPreset(preset PresetName) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.preset = opt.Some(preset)
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// WithCapability sets optional capability overrides.
func (b LaunchDraftBuilder) WithCapability(cap CapabilityDraft) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.capability = cap
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// WithPayload sets optional prompt/feature payload metadata.
func (b LaunchDraftBuilder) WithPayload(payload PayloadSpec) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.payload = payload
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// WithWork sets optional work-record (to-do) metadata.
func (b LaunchDraftBuilder) WithWork(work WorkSpec) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.work = work
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// WithEntry records which entry point created the draft (for display/audit only; never alters resolution).
func (b LaunchDraftBuilder) WithEntry(entry EntryPoint) LaunchDraftBuilder {
	d := b.launchDraftBuilder
	d.entry = opt.Some(entry)
	return LaunchDraftBuilder{launchDraftBuilder: d}
}

// LaunchDraftVisitor receives the optional entry point recorded on a draft. Entry point names classify the kind of
// work for routing; they do not alter launch resolution.
type LaunchDraftVisitor interface {
	VisitEntryPoint(EntryPoint)
}

// Accept tells v the draft's entry point when one was recorded.
func (d LaunchDraft) Accept(v LaunchDraftVisitor) {
	d.entry.Match(func(e EntryPoint) { v.VisitEntryPoint(e) }, func() {})
}

// Build validates and returns the LaunchDraft.
func (b LaunchDraftBuilder) Build() (out outcome.Of[LaunchDraft, Fail]) {
	return out.Ok(b.launchDraftBuilder)
}
