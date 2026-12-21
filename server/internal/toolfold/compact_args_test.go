package toolfold

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestDispatchPlanTranslatesOneWorker(t *testing.T) {
	for _, tc := range []struct {
		name, extra, workspace, todoID string
	}{
		{"existing", `,"cwd":"/workspace/project","workspace":"existing"`, `{"existing":"/workspace/project"}`, ""},
		{"new", `,"cwd":"/workspace/project","workspace":"new"`, `"new"`, ""},
		{"none", `,"cwd":"/workspace/project","workspace":"none"`, `"none"`, ""},
		{"automatic checkout", `,"cwd":"/workspace/project"`, ``, ""},
		{"managed scratch", ``, `"scratch"`, ""},
		{"none without cwd", `,"workspace":"none"`, `"scratch"`, ""},
		{"existing to-do", `,"todo_id":" todo_example "`, `"scratch"`, `"todo_example"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, raw, err := AdaptSOTACall(DispatchTool, json.RawMessage(`{"title":"Inspect","prompt":"Inspect material","readonly":false,"user_requested":false,"tier":"coding","machine":"local","done_when":["Record results"],"goal":"Explain behavior"`+tc.extra+`}`))
			if err != nil || name != "task_plan" {
				t.Fatalf("dispatch alias: %q, %v", name, err)
			}
			var plan struct{ Tasks []map[string]json.RawMessage }
			if err := json.Unmarshal(raw, &plan); err != nil || len(plan.Tasks) != 1 {
				t.Fatalf("single task: %s, %v", raw, err)
			}
			for field, want := range map[string]string{
				"role": `"worker"`, "readonly": `false`, "user_requested": `false`, "workspace": tc.workspace,
				"tier": `"coding"`, "machine": `"local"`, "done_when": `["Record results"]`, "goal": `"Explain behavior"`, "todo_id": tc.todoID,
			} {
				if got := string(plan.Tasks[0][field]); got != want {
					t.Errorf("%s got %q, want %q", field, got, want)
				}
			}
		})
	}
}

func TestDispatchPlanRejectsInvalidCompactArguments(t *testing.T) {
	const request = `{"title":"A","prompt":"P","readonly":true,"user_requested":true`
	for _, tc := range []struct{ raw, want string }{
		{`null`, "argument object"},
		{`{"title":"A","prompt":"P","readonly":false}`, "user_requested"},
		{request + `,"role":"leader"}`, "task_plan"},
		{request + `,"continues":"todo_example"}`, "task_plan"},
		{request + `,"todo_id":""}`, "todo_id must be"},
		{request + `,"todo_id":"   "}`, "todo_id must be"},
		{request + `,"todo_id":null}`, "todo_id must be"},
		{request + `,"todo_id":42}`, "todo_id must be"},
		{request + `,"todo_id":["todo_example"]}`, "todo_id must be"},
		{request + `,"todo_id":"todo_\u0000"}`, "todo_id must be"},
		{request + `,"workspace":"scratch"}`, "workspace must be"},
		{request + `,"workspace":"existing"}`, "requires cwd"},
		{request + `,"workspace":"new"}`, "requires a repository cwd"},
		{request + `,"done_when":["1","2","3","4","5","6","7"]}`, "six"},
	} {
		if _, err := DispatchPlan(json.RawMessage(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.raw, err, tc.want)
		}
	}
}

func TestCompactScheduleFollowupTags(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		var schema struct{ Properties map[string]json.RawMessage }
		if err := json.Unmarshal(prompts.SOTATool("schedule_followup", lang).InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		if len(schema.Properties) != len(compactFields["schedule_followup"]) {
			t.Fatalf("%s: compact schema and allowlist differ", lang)
		}
		for _, field := range compactFields["schedule_followup"] {
			if _, ok := schema.Properties[field]; !ok {
				t.Fatalf("%s: compact schema is missing %s", lang, field)
			}
		}
	}
	for _, tc := range []struct{ name, raw, want string }{
		{"tags", `{"at":"1h","prompt":"Check status","tags":["work","daily"]}`, `does not accept "tags". Discover schedule_routine`},
		{"empty tags", `{"at":"1h","prompt":"Check status","tags":[]}`, `does not accept "tags". Discover schedule_routine`},
		{"omitted tags", `{"at":"1h","prompt":"Check status"}`, ""},
		{"unknown field", `{"at":"1h","prompt":"Check status","unknown":true}`, `does not accept "unknown"`},
		{"advanced field", `{"at":"1h","prompt":"Check status","every":"1h"}`, `does not accept "every"`},
		{"missing at", `{"prompt":"Check status"}`, "requires at and prompt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateCompactCall("schedule_followup", json.RawMessage(tc.raw))
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCompactCallsAndAdvancedRoutes(t *testing.T) {
	if err := ValidateCompactCall("agent_send", json.RawMessage(`{"machine":"local","session_id":"agent-1","text":"Rebase branch","effort":"low"}`)); err != nil {
		t.Fatalf("compact agent_send with effort rejected: %v", err)
	}
	for _, tc := range []struct{ name, raw, alternate string }{
		{"agent_send", `{"machine":"local","session_id":"agent-1","text":"Check status","wait_seconds":10}`, AdvancedSendTool},
		{"schedule_followup", `{"at":"1h","prompt":"Check status","every":"1h"}`, "schedule_routine"},
		{"schedule_followup", `{"prompt":"Check status"}`, "requires at"},
	} {
		if err := ValidateCompactCall(tc.name, json.RawMessage(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.alternate) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.alternate)
		}
	}
	for _, tc := range []struct {
		raw      string
		followup bool
		invalid  bool
	}{
		{`{"time":"09:00","weekdays":[1,2],"prompt":"Check"}`, false, false},
		{`{"id":"routine","enabled":false}`, false, false},
		{`{"every":"1h","at":"30m","prompt":"Check","until":"1d","todo_id":"test"}`, true, false},
		{`{"cron":"*/5 * * * *","stall_policy":"keep_waiting","new_conversation":true}`, true, false},
		{`{"every":"1h","id":"routine"}`, false, true},
		{`{"at":"1h","run_if":null}`, false, true},
		{`{"at":"1h","ack_alert":"failure:1893556800"}`, false, true},
		{`{"at":"1h","ack_note":"resolved"}`, false, true},
	} {
		followup, err := RoutineUsesFollowup(json.RawMessage(tc.raw))
		if followup != tc.followup || (err != nil) != tc.invalid {
			t.Errorf("%s: follow-up %v, error %v", tc.raw, followup, err)
		}
	}
}

func TestDispatchPlanRolePipeline(t *testing.T) {
	valid := `{"title":"Fix login","prompt":"Fix and review","readonly":false,"user_requested":true,"cwd":"/workspace/app","role_pipeline":{"enabled":true,"stages":[{"role":"@dev","prompt":"Implement fix"},{"role":"@review","kind":"review","prompt":"Review commit","parallel_roles":["@review","@verify"]}]}}`
	name, raw, err := AdaptSOTACallWithRoles(DispatchTool, json.RawMessage(valid), true)
	if err != nil || name != "task_plan" {
		t.Fatalf("roles on: %q, %v", name, err)
	}
	var plan struct {
		Tasks []struct {
			RolePipeline struct {
				Enabled bool `json:"enabled"`
				Stages  []struct {
					Role          string   `json:"role"`
					Kind          string   `json:"kind"`
					Prompt        string   `json:"prompt"`
					ParallelRoles []string `json:"parallel_roles"`
				} `json:"stages"`
			} `json:"role_pipeline"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(raw, &plan); err != nil || len(plan.Tasks) != 1 {
		t.Fatalf("decode translated plan: %s, %v", raw, err)
	}
	rp := plan.Tasks[0].RolePipeline
	if !rp.Enabled || len(rp.Stages) != 2 || rp.Stages[0].Role != "@dev" || rp.Stages[0].Prompt != "Implement fix" || len(rp.Stages[1].ParallelRoles) != 2 {
		t.Fatalf("unexpected role_pipeline: %+v", rp)
	}

	if _, _, err := AdaptSOTACallWithRoles(DispatchTool, json.RawMessage(valid), false); err == nil || !strings.Contains(err.Error(), "collaboration roles are off") {
		t.Fatalf("expected refusal when roles off, got %v", err)
	}

	const base = `{"title":"A","prompt":"P","readonly":false,"user_requested":true,"role_pipeline":`
	for _, tc := range []struct{ raw, want string }{
		{base + `null}`, "must be a JSON object"},
		{base + `[]}`, "must be a JSON object"},
		{base + `{"enabled":true}}`, "requires explicit stages"},
		{base + `{"enabled":true,"stages":[]}}`, "requires explicit stages"},
		{base + `{"enabled":true,"stages":[{"role":"@dev"}]}}`, "non-empty prompt"},
		{base + `{"enabled":true,"stages":[{"prompt":"Do work"}]}}`, "requires a role or parallel_roles"},
	} {
		if _, _, err := AdaptSOTACallWithRoles(DispatchTool, json.RawMessage(tc.raw), true); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.raw, err, tc.want)
		}
	}
}
