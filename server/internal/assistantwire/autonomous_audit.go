package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	RouteRevokeScopedGrant = "DELETE /api/v1/assistant/autonomy/grants/{id}"
	// RouteAutonomousAuditList returns persisted structured audit entries for autonomous cardless actions.
	RouteAutonomousAuditList = "GET /api/v1/assistant/autonomy/audit"
	// RouteAutonomousAuditRollback executes an exact reversible rollback for one autonomous audit entry.
	RouteAutonomousAuditRollback = "POST /api/v1/assistant/autonomy/audit/{id}/rollback"
)

func init() {
	Routes = append(Routes, RouteRevokeScopedGrant,
		RouteAutonomousAuditList,
		RouteAutonomousAuditRollback,
	)
}

// ScopedGrantID identifies one owner-approved scope across its audit entries.
type ScopedGrantID string

// AutonomousAuditID uniquely identifies one persisted autonomous cardless audit entry.
type AutonomousAuditID string

// AutonomousActionKind classifies an action executed without a confirmation card under autonomous mode.
type AutonomousActionKind string

const (
	AutonomousActionTaskPlan             AutonomousActionKind = "task_plan"
	AutonomousActionAgentPermission      AutonomousActionKind = "agent_permission"
	AutonomousActionAgentPlan            AutonomousActionKind = "agent_plan"
	AutonomousActionScheduleFollowup     AutonomousActionKind = "schedule_followup"
	AutonomousActionScheduleRoutine      AutonomousActionKind = "schedule_routine"
	AutonomousActionRoutineCheck         AutonomousActionKind = "schedule_routine_check"
	AutonomousActionWatchSource          AutonomousActionKind = "watch_source"
	AutonomousActionParkWatch            AutonomousActionKind = "park_watch"
	AutonomousActionRepositoryAdd        AutonomousActionKind = "repository_add"
	AutonomousActionExternalSources      AutonomousActionKind = "external_sources_write"
	AutonomousActionSubscriptionSave     AutonomousActionKind = "subscription_save"
	AutonomousActionPersonaSettings      AutonomousActionKind = "persona_settings"
	AutonomousActionPersonaSettingsBatch AutonomousActionKind = "persona_settings_batch"
	AutonomousActionOutboundMessage      AutonomousActionKind = "outbound_message"
	AutonomousActionOutboundMail         AutonomousActionKind = "outbound_mail"
	AutonomousActionExtensionWrite       AutonomousActionKind = "extension_write"
	AutonomousActionDeviceWrite          AutonomousActionKind = "device_write"
	// AutonomousActionTodoManage is a non-sensitive to-do management write (todo_delete, todo_reopen, or a
	// todo_complete with no live Agent or external run) executed without its phone card.
	AutonomousActionTodoManage AutonomousActionKind = "todo_manage"
)

// Valid reports whether k is one of the known AutonomousActionKind values.
func (k AutonomousActionKind) Valid() bool {
	switch k {
	case AutonomousActionTaskPlan,
		AutonomousActionAgentPermission,
		AutonomousActionAgentPlan,
		AutonomousActionScheduleFollowup,
		AutonomousActionScheduleRoutine,
		AutonomousActionRoutineCheck,
		AutonomousActionWatchSource,
		AutonomousActionParkWatch,
		AutonomousActionRepositoryAdd,
		AutonomousActionExternalSources,
		AutonomousActionSubscriptionSave,
		AutonomousActionPersonaSettings,
		AutonomousActionPersonaSettingsBatch,
		AutonomousActionOutboundMessage,
		AutonomousActionOutboundMail,
		AutonomousActionExtensionWrite,
		AutonomousActionDeviceWrite,
		AutonomousActionTodoManage:
		return true
	default:
		return false
	}
}

// AutonomousCallerRole identifies which trusted internal session chain role triggered an autonomous action.
type AutonomousCallerRole string

const (
	AutonomousCallerMain                 AutonomousCallerRole = "main"
	AutonomousCallerDirectionLeader      AutonomousCallerRole = "direction_leader"
	AutonomousCallerBackgroundSupervisor AutonomousCallerRole = "background_supervisor"
	AutonomousCallerSupervisedTask       AutonomousCallerRole = "supervised_task"
	// AutonomousCallerOwnerConversation is an ordinary conversation the owner opened in an app, as the hub noted when
	// it started it (no extension token, no external origin, no privacy-space boundary).
	AutonomousCallerOwnerConversation AutonomousCallerRole = "owner_conversation"
	// AutonomousCallerTrustedSchedule is the dedicated run conversation of a saved owner schedule task (not a page
	// routine, an external watch, a to-do follow-up, or an internal task).
	AutonomousCallerTrustedSchedule AutonomousCallerRole = "trusted_schedule"
)

// Valid reports whether r is one of the known AutonomousCallerRole values.
func (r AutonomousCallerRole) Valid() bool {
	switch r {
	case AutonomousCallerMain,
		AutonomousCallerDirectionLeader,
		AutonomousCallerBackgroundSupervisor,
		AutonomousCallerSupervisedTask,
		AutonomousCallerOwnerConversation,
		AutonomousCallerTrustedSchedule:
		return true
	default:
		return false
	}
}

// AutonomousRollbackState tracks whether an audited autonomous action can be rolled back or was already reverted.
type AutonomousRollbackState string

const (
	AutonomousRollbackUnsupported AutonomousRollbackState = "unsupported"
	AutonomousRollbackAvailable   AutonomousRollbackState = "available"
	AutonomousRollbackRolledBack  AutonomousRollbackState = "rolled_back"
)

// AutonomousAuditEntry is the public structured audit record for one autonomous cardless action.
type AutonomousAuditEntry struct {
	GrantID         ScopedGrantID           `json:"grant_id,omitempty"`
	ID              AutonomousAuditID       `json:"id"`
	RecordedAt      time.Time               `json:"recorded_at"`
	Tier            string                  `json:"tier"`
	CallerRole      AutonomousCallerRole    `json:"caller_role"`
	OriginTaint     string                  `json:"origin_taint,omitempty"`
	CallerMachineID wireids.MachineID       `json:"caller_machine_id"`
	CallerSessionID wireids.SessionID       `json:"caller_session_id"`
	ActionKind      AutonomousActionKind    `json:"action_kind"`
	ToolName        string                  `json:"tool_name"`
	Target          string                  `json:"target"`
	Summary         string                  `json:"summary"`
	BeforeSummary   string                  `json:"before_summary,omitempty"`
	AfterSummary    string                  `json:"after_summary,omitempty"`
	Reversible      bool                    `json:"reversible"`
	RollbackState   AutonomousRollbackState `json:"rollback_state"`
	RolledBackAt    time.Time               `json:"rolled_back_at,omitzero"`
	RollbackNote    string                  `json:"rollback_note,omitempty"`
}

// AutonomousAuditList is the response body of GET /api/v1/assistant/autonomy/audit.
type AutonomousAuditList struct {
	Entries []AutonomousAuditEntry `json:"entries"`
	Total   int                    `json:"total"`
}

// AutonomousRollbackResponse is the response body of POST /api/v1/assistant/autonomy/audit/{id}/rollback.
type AutonomousRollbackResponse struct {
	Entry   AutonomousAuditEntry `json:"entry"`
	Summary string               `json:"summary"`
}

// RiskTier identifies the risk class exchanged by settings, extensions and authorization.
// This is distinct from the orchestration mode recorded in AutonomousAuditEntry.Tier.
type RiskTier uint8

// AuthDisposition names the authorization outcome shared by approval producers and consumers.
// Zero denies execution.
type AuthDisposition uint8
