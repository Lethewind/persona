package modelswitch

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec"
	"github.com/nwverse/persona/server/internal/agentexec/builtin"
	"github.com/nwverse/persona/server/internal/agentexec/codex"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// EffortAuto is the launcher-default effort vocabulary token.
const EffortAuto = "auto"

// PermissionModes is the closed permission-mode vocabulary.
var PermissionModes = proto.PermissionModes

// EffortLevels is auto plus the protocol effort levels.
var EffortLevels = append([]string{EffortAuto}, proto.EffortLevels...)

// Check refuses a model that is not a model id and validates orchestrator/effort.
func (m Execution) Check(launcher string) error {
	if err := m.CheckModel(); err != nil {
		return err
	}
	if err := m.Orchestrator.Validate(); err != nil {
		return err
	}
	if !m.Orchestrator.Empty() {
		if launcher != "agy" {
			return errors.New("orchestrator settings require an Antigravity launcher")
		}
		if m.Model != "" && !proto.IsOrchestratorModelID(m.Model) {
			return errors.New("orchestrator settings require an Orchestrator model")
		}
	}
	return ValidModesFor(launcher, "", m.Effort)
}

// CheckModel validates just the model id.
func (m Execution) CheckModel() error {
	if m.Model != "" && !proto.ValidModelID(m.Model) {
		return errors.New("invalid model")
	}
	return nil
}

// ValidModes validates a generic permission mode and effort vocabulary.
func ValidModes(mode, effort string) error {
	if mode != "" && !slices.Contains(PermissionModes, mode) {
		return Refusal("bad_request", fmt.Sprintf("unknown permission mode %q", mode))
	}
	if effort != "" && !slices.Contains(EffortLevels, effort) {
		return Refusal("bad_request", fmt.Sprintf("unknown effort level %q", effort))
	}
	return nil
}

// ValidModesFor validates mode/effort against the launcher's agent family.
func ValidModesFor(launcher, mode, effort string) error {
	if mode != "" && !slices.Contains(PermissionModes, mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if !builtin.EffortSupported(string(agentexec.FamilyForName(launcher)), effort) {
		return fmt.Errorf("unknown effort level %q", effort)
	}
	return nil
}

// ValidEngineEffort refuses an effort the engine cannot take.
func ValidEngineEffort(to, effort string) error {
	switch to {
	case "codex":
		if effort != "" && effort != EffortAuto && !slices.Contains(CodexEffortLevels, effort) {
			return fmt.Errorf("unknown effort level %q", effort)
		}
		return nil
	case "agy":
		if effort != "" && effort != EffortAuto && !slices.Contains(proto.EffortLevels, effort) {
			return fmt.Errorf("unknown effort level %q", effort)
		}
		return nil
	default:
		return ValidModes("", effort)
	}
}

// CodexEffortLevels is the Codex effort vocabulary.
var CodexEffortLevels = codex.EffortLevels

// FingerprintFields applies the effective source and origin policy and clears
// turn-only fields for a process-key fingerprint.
func FingerprintFields(m Execution, turn bool) Execution {
	if m.Source.Role != "" {
		m.Source = m.Source.Safe()
	} else {
		m.Source = AssistantModelSource(m.IsMain, m.Strict, m.Origin)
	}
	m.Source.Session = ""
	m.Origin = AssistantOriginToolPolicy(m.Origin)
	if !turn {
		m.Model, m.Effort, m.UseEffort = "", "", false
		m.Fingerprint = cmp.Or(m.ProcFingerprint, m.Fingerprint)
	}
	return m
}

// ExecutionOption returns the first option or the zero value.
func ExecutionOption(options []Execution) Execution {
	if len(options) > 0 {
		return options[0]
	}
	return Execution{}
}

// WithExec applies the turn exec's wire model, carrying the spec along.
func (m Execution) WithExec(exec *proto.ExecTurn) Execution {
	if exec == nil {
		return m
	}
	e := *exec
	m.Exec = &e
	if e.WireModel != "" {
		m.Model = e.WireModel
	}
	return m
}

// WithSupervision sets the supervision policy when non-nil.
func (m Execution) WithSupervision(policy *string) Execution {
	if policy != nil {
		m.SupervisionInstructions, m.SupervisionResolved = *policy, true
	}
	return m
}

// WithStyle applies the manager style card.
func (m Execution) WithStyle(style *string) Execution {
	if style != nil {
		m.StyleInstructions, m.StyleResolved = *style, true
	}
	return m
}

// SystemLayer is the joined supervision policy and style card.
func (m Execution) SystemLayer() string {
	return JoinInstructionRemainderAndPolicy(m.SupervisionInstructions, m.StyleInstructions)
}

// WithSupervisionRole applies a valid supervision role.
func (m Execution) WithSupervisionRole(role *assistantwire.SupervisionRole) Execution {
	if role != nil && role.Valid() {
		m.SupervisionRole = *role
		m.SupervisionRoleResolved = true
	}
	return m
}

// WithDirectLeader sets the direct-leader flag.
func (m Execution) WithDirectLeader(on bool) Execution {
	m.DirectLeader = on
	return m
}

// StrictProtectedExecution identifies owner-facing conversations.
func StrictProtectedExecution(m Execution) bool {
	return m.IsMain || m.FollowsSetting
}
