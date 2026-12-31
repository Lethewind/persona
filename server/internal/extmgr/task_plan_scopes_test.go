package extmgr

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
)

// tasks.plan is a named-only scope: excluded from legacy hub_api / EveryScope, todos.write, agents.control, and
// tasks.schedule, and opens only the two scoped proposal routes without opening direct task-plan start/dismiss/read.
func TestTasksPlanNamedOnlyScopeEnforcement(t *testing.T) {
	proposalRoutes := []struct {
		pattern string
		path    string
	}{
		{assistantwire.RouteTodoTaskPlans, "/api/v1/todos/todo_1/plans"},
		{assistantwire.RouteTodoTaskPlan, "/api/v1/todos/todo_1/plans/plan_1"},
	}
	for _, rt := range proposalRoutes {
		if got := extwire.RouteScopes[rt.pattern]; got != extension.ScopeTasksPlan {
			t.Fatalf("RouteScopes[%q] = %q, want %q", rt.pattern, got, extension.ScopeTasksPlan)
		}
		if !slices.Contains(assistantwire.Routes, rt.pattern) {
			t.Fatalf("assistantwire.Routes missing %q", rt.pattern)
		}
	}

	deniedTokens := map[string]extToken{
		"none":           {extension: "ext-none"},
		"todos":          {extension: "ext-todos", scopes: []string{extension.ScopeTodosRead, extension.ScopeTodosWrite}},
		"agents_control": {extension: "ext-agents", scopes: []string{extension.ScopeAgentsControl}},
		"tasks_schedule": {extension: "ext-sched", scopes: []string{extension.ScopeTasksSchedule}},
		"legacy_hub_api": {extension: "ext-legacy", all: true},
	}
	for name, tok := range deniedTokens {
		for _, rt := range proposalRoutes {
			if ok, scope := tok.opens(rt.pattern, rt.path); ok || scope != extension.ScopeTasksPlan {
				t.Fatalf("%s unexpectedly opened %s: ok=%v scope=%q", name, rt.pattern, ok, scope)
			}
		}
	}

	granted := extToken{extension: "ext-planner", scopes: []string{extension.ScopeTasksPlan}}
	for _, rt := range proposalRoutes {
		if ok, scope := granted.opens(rt.pattern, rt.path); !ok || scope != extension.ScopeTasksPlan {
			t.Fatalf("tasks.plan token denied %s: ok=%v scope=%q", rt.pattern, ok, scope)
		}
	}

	// tasks.plan must never open full-credentials task-plan control routes or direct session starts.
	forbiddenForPlanner := []struct {
		pattern string
		path    string
	}{
		{"GET /api/v1/task-plans", "/api/v1/task-plans"},
		{"GET /api/v1/task-plans/{id}", "/api/v1/task-plans/plan_1"},
		{assistantwire.RoutePlanPermissionPreview, "/api/v1/task-plans/plan_1/permission-preview"},
		{assistantwire.RoutePlanPermissionStart, "/api/v1/task-plans/plan_1/permission-start"},
		{"POST /api/v1/task-plans/{id}/start", "/api/v1/task-plans/plan_1/start"},
		{"POST /api/v1/task-plans/{id}/dismiss", "/api/v1/task-plans/plan_1/dismiss"},
		{"POST /api/v1/task-plans/{id}/workspace-preview", "/api/v1/task-plans/plan_1/workspace-preview"},
		{"POST /api/v1/tasks/{id}/backend-workspace/start", "/api/v1/tasks/todo_1/backend-workspace/start"},
		{"POST /api/v1/sessions", "/api/v1/sessions"},
	}
	for _, rt := range forbiddenForPlanner {
		if ok, _ := granted.opens(rt.pattern, rt.path); ok {
			t.Fatalf("tasks.plan token unexpectedly opened %s", rt.pattern)
		}
	}
}
