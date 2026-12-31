package placement

import (
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MachinePolicyFixed keeps a task on its assigned computer.
	MachinePolicyFixed = "fixed"
	// MachinePolicyFlexible allows health or capacity overflow onto another eligible computer.
	MachinePolicyFlexible = "flexible"
	// MachineAuto is the explicit sentinel that requests automatic computer placement.
	MachineAuto = "auto"

	// ErrKeyAutoMachineLocalBound is the i18n key returned when a plan edit attempts
	// to clear a machine-local task back to automatic placement.
	ErrKeyAutoMachineLocalBound = "assistant-tasks.auto_machine_local_bound"
)

// IsAutoMachine reports whether machine is the explicit "auto" placement sentinel.
func IsAutoMachine(machine string) bool {
	return strings.EqualFold(strings.TrimSpace(machine), MachineAuto)
}

// NormalizeAutoMachine trims machine and converts the explicit "auto" sentinel to "".
func NormalizeAutoMachine(machine string) string {
	trimmed := strings.TrimSpace(machine)
	if strings.EqualFold(trimmed, MachineAuto) {
		return ""
	}
	return trimmed
}

// WorkspaceLocality holds the immutable task facts that determine whether a task
// belongs strictly to its current computer.
type WorkspaceLocality struct {
	inPane            bool
	remedyingPane     bool
	prepared          bool
	workspaceMode     string
	workspaceInferred bool
	resolvedOwned     bool
}

// NewWorkspaceLocality constructs a WorkspaceLocality from a task's current binding facts.
func NewWorkspaceLocality(inPane, remedyingPane, prepared bool, workspaceMode string, workspaceInferred, resolvedOwned bool) WorkspaceLocality {
	return WorkspaceLocality{
		inPane:            inPane,
		remedyingPane:     remedyingPane,
		prepared:          prepared,
		workspaceMode:     strings.TrimSpace(workspaceMode),
		workspaceInferred: workspaceInferred,
		resolvedOwned:     resolvedOwned,
	}
}

// MachineLocalWorkspace reports whether a task is strongly bound to its computer
// (in-pane launch, remedying pane, prepared backend/container/node-dispatched workspace,
// Space workspace, explicit workspace.existing, or already created/reused workspace).
// An inferred checkout can still be resolved again on another computer.
func MachineLocalWorkspace(loc WorkspaceLocality) bool {
	if loc.inPane || loc.remedyingPane || loc.prepared || loc.resolvedOwned {
		return true
	}
	switch loc.workspaceMode {
	case assistantwire.WorkspaceModeBackend,
		assistantwire.WorkspaceModeContainer,
		assistantwire.WorkspaceModeSpace:
		return true
	case assistantwire.WorkspaceModeExisting:
		return !loc.workspaceInferred
	default:
		return false
	}
}

// IsFixed reports whether a task stays on its named computer for quota, launcher-health and placement-health
// decisions. The empty persisted policy is the conservative fixed default; only explicit flexible may detour.
func IsFixed(policy string) bool { return strings.TrimSpace(policy) != MachinePolicyFlexible }

// NormalizeMachinePolicy trims and validates policy. A non-local task keeps an empty policy: IsFixed still treats
// it as the conservative fixed default for quota and health checks, while spill movability distinguishes the
// unset value from an explicit "fixed". Local-bound tasks are always pinned to fixed.
func NormalizeMachinePolicy(policy string, localBound bool) (string, error) {
	policy = strings.TrimSpace(policy)
	if policy != "" && policy != MachinePolicyFixed && policy != MachinePolicyFlexible {
		return "", fmt.Errorf("unknown machine_policy %q; use fixed or flexible", policy)
	}
	if localBound {
		return MachinePolicyFixed, nil
	}
	return policy, nil
}

// CanReroute reports whether a task may move to another computer on health or capacity detours.
func CanReroute(policy string, localBound bool) bool {
	return strings.TrimSpace(policy) == MachinePolicyFlexible && !localBound
}

// MachineEditResult describes the normalized machine and policy changes produced
// by ApplyPlanMachineEdit.
type MachineEditResult struct {
	machine                string
	machinePolicy          string
	changed                bool
	clearedToAuto          bool
	clearReroute           bool
	clearWorkspaceResolved bool
	clearInferredWorkspace bool
}

// Machine returns the task's resulting machine value ("" when cleared to automatic placement).
func (r MachineEditResult) Machine() string { return r.machine }

// MachinePolicy returns the task's resulting machine_policy value.
func (r MachineEditResult) MachinePolicy() string { return r.machinePolicy }

// Changed reports whether the target machine changed.
func (r MachineEditResult) Changed() bool { return r.changed }

// ClearedToAuto reports whether the edit explicitly switched the task to automatic placement.
func (r MachineEditResult) ClearedToAuto() bool { return r.clearedToAuto }

// ClearReroute reports whether cached launch resolution, reroute, placement, and scheduler state should be cleared.
func (r MachineEditResult) ClearReroute() bool { return r.clearReroute }

// ClearWorkspaceResolved reports whether a precomputed workspace preview should be cleared.
func (r MachineEditResult) ClearWorkspaceResolved() bool { return r.clearWorkspaceResolved }

// ClearInferredWorkspace reports whether an auto-inferred workspace binding from the prior machine should be cleared.
func (r MachineEditResult) ClearInferredWorkspace() bool { return r.clearInferredWorkspace }

// ApplyPlanMachineEdit evaluates a plan card edit's machine and machine_policy fields.
// An omitted editMachine ("") preserves currentMachine for backwards compatibility with older clients.
// An explicit "auto" sentinel clears the machine to "" for automatic placement unless
// MachineLocalWorkspace(loc) is true, in which case it returns an i18n error keyed by
// ErrKeyAutoMachineLocalBound.
func ApplyPlanMachineEdit(currentMachine, currentPolicy, editMachine, editPolicy string, loc WorkspaceLocality) (MachineEditResult, error) {
	res := MachineEditResult{
		machine:       currentMachine,
		machinePolicy: currentPolicy,
	}
	target := strings.TrimSpace(editMachine)
	switch {
	case target == "":
		// Preserve the existing machine when older or partial clients omit machine.
	case IsAutoMachine(target):
		if MachineLocalWorkspace(loc) {
			return MachineEditResult{}, i18n.Err(ErrKeyAutoMachineLocalBound)
		}
		res.machine = ""
		res.changed = currentMachine != ""
		res.clearedToAuto = true
		res.clearReroute = true
		res.clearWorkspaceResolved = true
		res.clearInferredWorkspace = loc.workspaceInferred
	case target != currentMachine:
		res.machine = target
		res.machinePolicy = MachinePolicyFixed
		res.changed = true
		res.clearReroute = true
		if loc.workspaceMode == assistantwire.WorkspaceModeScratch && !loc.resolvedOwned {
			res.clearWorkspaceResolved = true
		}
	default:
		res.machine = target
	}
	if p := strings.TrimSpace(editPolicy); p != "" {
		res.machinePolicy = p
	}
	return res, nil
}

// AppendWhyNote appends note in parentheses to why once, keeping why trimmed.
func AppendWhyNote(why, note string) string {
	if note != "" && !strings.Contains(why, note) {
		return strings.TrimSpace(why + " (" + note + ")")
	}
	return why
}

// CheckAliasAgent verifies that Claude Code model_aliases are only paired with Claude Code launchers.
func CheckAliasAgent(hasAliases bool, agent string) error {
	if hasAliases && agent != "" && agent != "claude" {
		return fmt.Errorf("model_aliases require a Claude Code terminal launcher")
	}
	return nil
}

// ApplyTrimmed assigns strings.TrimSpace(src) to *dst when non-empty and reports whether *dst changed.
func ApplyTrimmed(dst *string, src string) bool {
	s := strings.TrimSpace(src)
	if s == "" || s == *dst {
		return false
	}
	*dst = s
	return true
}

// ApplyLaunchFields updates non-empty trimmed launch fields and reports whether any changed.
func ApplyLaunchFields(launcher, model, tier, effort, speed *string, editLauncher, editModel, editTier, editEffort, editSpeed string) bool {
	changed := ApplyTrimmed(launcher, editLauncher)
	changed = ApplyTrimmed(model, editModel) || changed
	changed = ApplyTrimmed(tier, editTier) || changed
	changed = ApplyTrimmed(effort, editEffort) || changed
	return ApplyTrimmed(speed, editSpeed) || changed
}

// CheckSameOSDeviceReroute enforces same-OS spillover between two fleet devices using the resource layer's OS facts.
func CheckSameOSDeviceReroute(
	devs interface {
		MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool)
	},
	taskMachine string,
	from, alt assistantwire.Device,
	canonical func(string) string,
	c *assistantwire.PlacementConstraints,
) (string, i18n.Args, error) {
	return admissionline.CheckSameOSReroute(
		taskMachine,
		MachineOSFromDevices(devs, from.ID),
		MachineOSFromDevices(devs, alt.ID),
		alt.ID, alt.Name, canonical, c,
	)
}

// RehomeFallback rehomes dir across from and alt when platform rules allow it; otherwise it keeps dir untouched so
// explicit cross-OS absolute paths are not rewritten across home conventions.
func RehomeFallback(
	devs interface {
		MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool)
	},
	dir string,
	from, alt assistantwire.Device,
	rehome func(string, assistantwire.Device, assistantwire.Device) string,
) string {
	if !admissionline.RehomeAllowed(dir, MachineOSFromDevices(devs, from.ID), MachineOSFromDevices(devs, alt.ID)) {
		return dir
	}
	return rehome(dir, from, alt)
}
