package assistantwire

import "encoding/json"

// NodeReadonlyStop carries a node-generated read-only stop through the worker report outbox.
const NodeReadonlyStop = "agent.readonly_stop"

type ReadonlyStopTool string

const (
	ReadonlyStopToolUnknown       ReadonlyStopTool = "unknown"
	ReadonlyStopToolBash          ReadonlyStopTool = "Bash"
	ReadonlyStopToolPowerShell    ReadonlyStopTool = "PowerShell"
	ReadonlyStopToolWrite         ReadonlyStopTool = "Write"
	ReadonlyStopToolEdit          ReadonlyStopTool = "Edit"
	ReadonlyStopToolMultiEdit     ReadonlyStopTool = "MultiEdit"
	ReadonlyStopToolNotebookEdit  ReadonlyStopTool = "NotebookEdit"
	ReadonlyStopToolEnterPlanMode ReadonlyStopTool = "EnterPlanMode"
	ReadonlyStopToolExitPlanMode  ReadonlyStopTool = "ExitPlanMode"
)

func (t ReadonlyStopTool) Valid() bool {
	switch t {
	case ReadonlyStopToolUnknown, ReadonlyStopToolBash, ReadonlyStopToolPowerShell, ReadonlyStopToolWrite,
		ReadonlyStopToolEdit, ReadonlyStopToolMultiEdit, ReadonlyStopToolNotebookEdit,
		ReadonlyStopToolEnterPlanMode, ReadonlyStopToolExitPlanMode:
		return true
	}
	return false
}

func (t *ReadonlyStopTool) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*t = ReadonlyStopTool(raw).orUnknown()
	return nil
}

func (t ReadonlyStopTool) orUnknown() ReadonlyStopTool {
	if t.Valid() {
		return t
	}
	return ReadonlyStopToolUnknown
}

type ReadonlyStopReason string

const (
	ReadonlyStopReasonUnknown         ReadonlyStopReason = "unknown"
	ReadonlyStopReasonWriteDenied     ReadonlyStopReason = "write_denied"
	ReadonlyStopReasonShellSyntax     ReadonlyStopReason = "deny_shell_syntax"
	ReadonlyStopReasonUnprovenCommand ReadonlyStopReason = "deny_command_unproven"
	ReadonlyStopReasonProtectedPath   ReadonlyStopReason = "deny_protected_path"
	ReadonlyStopReasonRestrictedGate  ReadonlyStopReason = "deny_gate_not_readonly"
	ReadonlyStopReasonCDChain         ReadonlyStopReason = "deny_cd_chain"
	ReadonlyStopReasonToolNotReadonly ReadonlyStopReason = "deny_tool_not_readonly"
	ReadonlyStopReasonPlanMode        ReadonlyStopReason = "deny_plan_mode"
	ReadonlyStopReasonUnavailable     ReadonlyStopReason = "unavailable"
)

func (r ReadonlyStopReason) Valid() bool {
	switch r {
	case ReadonlyStopReasonUnknown, ReadonlyStopReasonWriteDenied, ReadonlyStopReasonShellSyntax,
		ReadonlyStopReasonUnprovenCommand, ReadonlyStopReasonProtectedPath, ReadonlyStopReasonRestrictedGate,
		ReadonlyStopReasonCDChain, ReadonlyStopReasonToolNotReadonly, ReadonlyStopReasonPlanMode,
		ReadonlyStopReasonUnavailable:
		return true
	}
	return false
}

func (r *ReadonlyStopReason) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*r = ReadonlyStopReason(raw).orUnknown()
	return nil
}

func (r ReadonlyStopReason) orUnknown() ReadonlyStopReason {
	if r.Valid() {
		return r
	}
	return ReadonlyStopReasonUnknown
}

// ReadonlyStopDetails carries only controlled tool and reason codes.
type ReadonlyStopDetails struct {
	Tool   ReadonlyStopTool   `json:"readonly_tool,omitempty"`
	Reason ReadonlyStopReason `json:"readonly_reason,omitempty"`
}

func NewReadonlyStopDetails(tool, reason string) ReadonlyStopDetails {
	return ReadonlyStopDetails{Tool: ReadonlyStopTool(tool).orUnknown(), Reason: ReadonlyStopReason(reason).orUnknown()}
}

// WorkerReportBase carries the wire fields common to report_to_supervisor calls.
type WorkerReportBase struct {
	ReadonlyStopDetails
	Kind        string         `json:"kind"`
	Text        string         `json:"text"`
	Evidence    []string       `json:"evidence"`
	Step        int            `json:"step"`
	Steps       int            `json:"steps"`
	Urgent      *bool          `json:"urgent"`
	Phase       *TaskPhase     `json:"phase"`
	Wait        *TaskWaitState `json:"wait_state"`
	PR          string         `json:"delivery_pr"`
	QuietUntil  *string        `json:"quiet_until"`
	Head        string         `json:"head"`
	ArtifactRef string         `json:"artifact_ref"`
	Verdict     string         `json:"verdict"`
}
