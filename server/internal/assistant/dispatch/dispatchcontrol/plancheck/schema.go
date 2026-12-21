// Package plancheck verifies the dispatch input schema against the real task types.
//
//persona:layer testkit
package plancheck

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/testkit"
)

// TestTaskPlanSchemaStructAndDocParity holds the task_plan schema to this package's types and validators. Its doc
// (task-plan.md) and the enums other packages own are assistantskills' TestTaskPlanSchemaMatchesItsDoc.
func Check(t *testing.T, raw []byte, plan, distinct reflect.Type, machineFixed, machineFlexible, ownerStepMoney, ownerStepOutward, ownerStepIrreversible string, validMachine, validRole, validOwnerStep, validAudience func(string) bool) {
	t.Helper()
	items := testkit.SchemaItems(t, raw, "tasks")
	props := items.Properties
	// Every JSON field of planTaskIn (PlanTask and taskContractInput) is in exactly one bucket: the schema, hub-owned
	// (taskPlanFrom always clears or sets it; supervisor comes from the top-level task_plan.supervisor), or left out of
	// the default schema (blocked_by_pr, changed_files, force_parallel, write_prefixes: behind todos_v2; force_machine,
	// force_reason: the audited blocked-verdict override; unlock_contracts, unlock_stage: saved-plan history;
	// role_pipeline and pool: only with collaboration roles and execution pools, respectively).
	items.CheckFields(t, plan, `attach_from backend_start_digest delegated_read_scopes brief caller_permission close_tab_on_accept
		confirm_outbound covered_by dispatch due_source error error_args error_code estimate_calibration estimate_evidence
		estimate_source execution_decision_id handoff_id handoff_operation_id inbox_candidates inbox_handoff inbox_match inbox_match_text
		inbox_notice inbox_opt_out launch_claim_id launcher_default_model memory_topic mentioned native_permission owner_delivery owner_requested_verified owner_started parent placement
		permission_confirmation permission_deferred permission_source prerequisites queue readonly_scope_change repo request_gate reserved_todo_id resolved retry_from_agent
		retry_from_allow_all retry_with reroute reuse_todo schedule schedule_basis schedule_title skipped standing_confirmed_scopes standing_hold_plan_id start start_op_id
		start_permission supervisor terminal_authorized terminal_cleanup terminal_target todo_write_seq wait_input_id workspace_error
		workspace_inferred workspace_resolved write_scope origin proposal_digest`, "blocked_by_pr changed_files force_machine force_parallel force_reason pool role_pipeline unlock_contracts unlock_stage write_prefixes")
	props["placement_constraints"].CheckFields(t, reflect.TypeFor[assistantwire.PlacementConstraints]())
	props["distinct_from"].ItemSchema(t, "distinct_from").CheckFields(t, distinct)

	props["machine_policy"].CheckEnum(t, "machine_policy", []string{machineFixed, machineFlexible}, validMachine)
	props["role"].CheckEnum(t, "role", []string{"worker", "leader"}, validRole)
	props["owner_step"].CheckEnum(t, "owner_step", []string{ownerStepMoney, ownerStepOutward, ownerStepIrreversible}, validOwnerStep)
	props["audience"].CheckEnum(t, "audience", []string{"human", "autonomous"}, validAudience)

	variants := props["workspace"].Variants(t, "workspace", []string{assistantwire.WorkspaceModeNew, assistantwire.WorkspaceModeNone, assistantwire.WorkspaceModeScratch},
		[]string{assistantwire.WorkspaceModeNone, assistantwire.WorkspaceModeScratch, assistantwire.WorkspaceModeBackend, assistantwire.WorkspaceModeContainer, assistantwire.WorkspaceModeExisting, assistantwire.WorkspaceModeNew})
	for _, key := range []string{assistantwire.WorkspaceModeNone, assistantwire.WorkspaceModeScratch} {
		if variants[key].Const != true {
			t.Errorf("workspace.oneOf %q shorthand must require const:true, got %+v", key, variants[key])
		}
	}
	variants[assistantwire.WorkspaceModeBackend].CheckFields(t, reflect.TypeFor[assistantwire.BackendWorkspaceSelection]())
	variants[assistantwire.WorkspaceModeContainer].CheckFields(t, reflect.TypeFor[assistantwire.ContainerWorkspaceSelection]())
	for raw, wantMode := range map[string]string{`"new"`: assistantwire.WorkspaceModeNew, `"none"`: assistantwire.WorkspaceModeNone, `"scratch"`: assistantwire.WorkspaceModeScratch,
		`{"none": true}`: assistantwire.WorkspaceModeNone, `{"scratch": true}`: assistantwire.WorkspaceModeScratch, `{"new": {"branch": "task/example"}}`: assistantwire.WorkspaceModeNew,
		`{"existing": "/path/to/checkout", "queue": false}`: assistantwire.WorkspaceModeExisting, `{"backend": {"operation_id": "op-example"}}`: assistantwire.WorkspaceModeBackend,
		`{"container": {"selected_repo_ids": ["repo-example"]}}`: assistantwire.WorkspaceModeContainer} {
		var ws assistantwire.TaskWorkspace
		if err := json.Unmarshal([]byte(raw), &ws); err != nil || ws.Mode != wantMode {
			t.Errorf("TaskWorkspace(%s) = mode %q, err %v; want mode %q", raw, ws.Mode, err, wantMode)
		}
	}
}
