package toolfold

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

type dispatchInput struct {
	Title         string          `json:"title"`
	Prompt        string          `json:"prompt"`
	TodoID        string          `json:"todo_id,omitempty"`
	Machine       string          `json:"machine,omitempty"`
	Cwd           string          `json:"cwd,omitempty"`
	Tier          string          `json:"tier,omitempty"`
	RolePipeline  json.RawMessage `json:"role_pipeline,omitempty"`
	Readonly      *bool           `json:"readonly"`
	Workspace     *string         `json:"workspace,omitempty"`
	DoneWhen      []string        `json:"done_when,omitempty"`
	Goal          string          `json:"goal,omitempty"`
	UserRequested *bool           `json:"user_requested"`
}

var compactFields = map[string][]string{
	DispatchTool:        {"title", "prompt", "todo_id", "machine", "cwd", "tier", "role_pipeline", "readonly", "workspace", "done_when", "goal", "user_requested"},
	"agent_send":        {"machine", "session_id", "text", "effort", "resume", "resume_why", "attachments"},
	"schedule_followup": {"at", "prompt", "title", "wake_on", "push", "delivery", "user_requested"},
}

// ValidateCompactCall rejects parameters offered only through the advanced tool. Servers that advertised the
// legacy schema keep accepting the legacy call shape through the same handler.
func ValidateCompactCall(name string, raw json.RawMessage) error {
	fields, compact := compactFields[name]
	if !compact {
		return nil
	}
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return fmt.Errorf("%s requires an argument object", name)
	}
	advanced := map[string]string{DispatchTool: "task_plan", "agent_send": AdvancedSendTool, "schedule_followup": "schedule_routine"}[name]
	for _, key := range slices.Sorted(maps.Keys(args)) {
		if !slices.Contains(fields, key) {
			return fmt.Errorf("%s does not accept %q. Discover %s for advanced options", name, key, advanced)
		}
	}
	if todoID, present := args["todo_id"]; name == DispatchTool && present {
		var id string
		if json.Unmarshal(todoID, &id) != nil || strings.TrimSpace(id) == "" || strings.ContainsFunc(id, unicode.IsControl) {
			return errors.New("task_dispatch: todo_id must be a nonempty to-do ID")
		}
	}
	if name == "schedule_followup" {
		var at, prompt string
		if json.Unmarshal(args["at"], &at) != nil || json.Unmarshal(args["prompt"], &prompt) != nil ||
			strings.TrimSpace(at) == "" || strings.TrimSpace(prompt) == "" {
			return errors.New("schedule_followup requires at and prompt")
		}
	}
	return nil
}

// DispatchPlan translates a compact request to one worker task and leaves authorization and execution to task_plan.
func DispatchPlan(raw json.RawMessage) (json.RawMessage, error) {
	if err := ValidateCompactCall(DispatchTool, raw); err != nil {
		return nil, err
	}
	var in dispatchInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Prompt) == "" || in.Readonly == nil || in.UserRequested == nil {
		return nil, errors.New("task_dispatch requires title, prompt, readonly and user_requested")
	}
	if len(in.DoneWhen) > 6 {
		return nil, errors.New("task_dispatch accepts at most six done_when criteria")
	}
	if len(strings.TrimSpace(string(in.RolePipeline))) > 0 {
		if err := validateDispatchRolePipeline(in.RolePipeline); err != nil {
			return nil, err
		}
	}
	in.TodoID = strings.TrimSpace(in.TodoID)
	var workspace any
	if in.Workspace != nil {
		switch *in.Workspace {
		case "existing":
			if strings.TrimSpace(in.Cwd) == "" {
				return nil, errors.New(`task_dispatch: workspace "existing" requires cwd`)
			}
			workspace = map[string]string{"existing": in.Cwd}
		case "new":
			if strings.TrimSpace(in.Cwd) == "" {
				return nil, errors.New(`task_dispatch: workspace "new" requires a repository cwd`)
			}
			workspace = *in.Workspace
		case "none":
			workspace = *in.Workspace
		default:
			return nil, errors.New(`task_dispatch: workspace must be "new", "existing", or "none"`)
		}
	}
	if strings.TrimSpace(in.Cwd) == "" {
		// task_plan requires a usable cwd or a managed scratch directory. Without a project path there is no Git
		// checkout to set up, and the worker still needs a directory to start in.
		in.Cwd, workspace = "", "scratch"
	}
	type planTask struct {
		dispatchInput
		Workspace any    `json:"workspace,omitempty"`
		Role      string `json:"role"`
	}
	return json.Marshal(struct {
		Tasks []planTask `json:"tasks"`
	}{Tasks: []planTask{{dispatchInput: in, Workspace: workspace, Role: "worker"}}})
}

func validateDispatchRolePipeline(raw json.RawMessage) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return errors.New("task_dispatch: role_pipeline must be a JSON object")
	}
	var spec struct {
		Enabled bool `json:"enabled"`
		Stages  []struct {
			Role          string   `json:"role"`
			Prompt        string   `json:"prompt"`
			ParallelRoles []string `json:"parallel_roles"`
		} `json:"stages"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		return fmt.Errorf("task_dispatch: invalid role_pipeline: %w", err)
	}
	if !spec.Enabled {
		return nil
	}
	if len(spec.Stages) == 0 {
		return errors.New("task_dispatch: role_pipeline with enabled=true requires explicit stages with each stage's role and prompt")
	}
	for i, st := range spec.Stages {
		if strings.TrimSpace(st.Prompt) == "" {
			return fmt.Errorf("task_dispatch: role_pipeline stage %d requires a non-empty prompt authored for that stage", i+1)
		}
		hasParallel := slices.ContainsFunc(st.ParallelRoles, func(r string) bool { return strings.TrimSpace(r) != "" })
		if strings.TrimSpace(st.Role) == "" && !hasParallel {
			return fmt.Errorf("task_dispatch: role_pipeline stage %d requires a role or parallel_roles", i+1)
		}
	}
	return nil
}

// AdaptSOTACall translates a validated alias to its existing operation. Legacy calls pass through untouched.
func AdaptSOTACall(name string, raw json.RawMessage) (string, json.RawMessage, error) {
	return AdaptSOTACallWithRoles(name, raw, true)
}

// AdaptSOTACallWithRoles translates a validated alias while enforcing whether collaboration roles are enabled.
func AdaptSOTACallWithRoles(name string, raw json.RawMessage, rolesEnabled bool) (string, json.RawMessage, error) {
	if name == DispatchTool {
		if !rolesEnabled && len(raw) > 0 {
			var args map[string]json.RawMessage
			if err := json.Unmarshal(raw, &args); err == nil && args != nil {
				if _, present := args["role_pipeline"]; present {
					return SOTAAuthority(name), nil, errors.New(`task_dispatch does not accept "role_pipeline" when collaboration roles are off`)
				}
			}
		}
		plan, err := DispatchPlan(raw)
		return SOTAAuthority(name), plan, err
	}
	return SOTAAuthority(name), raw, nil
}

// RoutineUsesFollowup selects the advanced follow-up handler for options specific to that existing workflow.
// Mixing the two sets is refused instead of silently dropping one workflow's options.
func RoutineUsesFollowup(raw json.RawMessage) (bool, error) {
	var args map[string]json.RawMessage
	if err := json.Unmarshal(raw, &args); err != nil || args == nil {
		return false, errors.New("schedule_routine requires an argument object")
	}
	followup := []string{"at", "every", "stall_policy", "new_conversation", "wake_on"}
	if !slices.ContainsFunc(followup, func(key string) bool { return args[key] != nil }) {
		return false, nil
	}
	for _, key := range []string{"id", "time", "weekdays", "enabled", "page_id", "report", "run_if", "ack_alert", "ack_note"} {
		if args[key] != nil {
			return false, fmt.Errorf("schedule_routine: %s cannot be combined with advanced follow-up options", key)
		}
	}
	return true, nil
}
