package agy_test

// Migrated from server/internal/node/agybackground_test.go (#33387, W10-1c2).
// These are the pure background-task reconciliation rules: the step -> task
// state machine lives in agentexec/agy (Background/BackgroundAt) and the
// JSONL parser in agentexec/agy/transcript. The table inputs and assertions
// are preserved verbatim; only root aliases/qualifiers resolve to the domain
// APIs and the local step builder is re-homed here. Node/runtime/file-assembly
// lifecycle suites stay in the node root package.

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

// bgRulesTestID is the same conversation id the node-root white-box suite used.
const bgRulesTestID = "11111111-2222-4333-8444-555555555555"

// bgRulesStep builds one GENERIC background-task step exactly as the node-root
// fixture did; only the prefix constant resolves to the domain core export.
func bgRulesStep(index int, status, started string, task int, description, logURI string) string {
	content := fmt.Sprintf("Created At: %s\n%s %s/task-%d\nTask Description: %s", started, agy.TaskPrefix, bgRulesTestID, task, description)
	if logURI != "" {
		content += "\nTask logs are available at: " + logURI
	}
	return fmt.Sprintf(`{"step_index":%d,"type":"GENERIC","status":%q,"created_at":%q,"content":%q}`+"\n", index, status, started, content)
}

func TestAgyBackgroundScheduleMessages(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const fired = "2026-06-01T10:01:01Z"
	const id = bgRulesTestID + "/task-1"
	for _, tc := range []struct {
		name, args, description, sender, message string
		completed                                bool
	}{
		{"timer duration", `{"DurationSeconds":60}`, "Check status", id, "Check again", true},
		{"timer description", `{}`, "Timer: 60s", id, "Check again", true},
		{"cron expression", `{"CronExpression":"0 * * * *"}`, "Timer: 60s", id, "Check again", false},
		{"cron description", `{"DurationSeconds":"60"}`, "Cron: 0 * * * *", id, "Check again", false},
		{"cron iteration", `{"DurationSeconds":"60"}`, "Timer: 60s", id, "Check again (iteration 1)", false},
		{"timer prompt containing still running", `{"DurationSeconds":"60"}`, "Timer: 60s", id, "Check build progress if still running", true},
		{"heartbeat", `{"DurationSeconds":"60"}`, "Timer: 60s", id, "Task is still running", false},
		{"heartbeat with notice prefix", `{"DurationSeconds":"60"}`, "Timer: 60s", id, "[Notice] Task is still running", false},
		{"heartbeat with task id", `{"DurationSeconds":"60"}`, "Timer: 60s", id, `Task id "task-3" is still running`, false},
		{"different sender", `{}`, "Timer: 60s", id + "0", "Check again", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"schedule","args":%s}]}`+"\n", tc.args)
			message := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=%s\n</SYSTEM_MESSAGE>", started, tc.sender, tc.message)
			notice := fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", fired, message)
			steps, _ := agytranscript.ParseSteps([]byte(planner+bgRulesStep(1, "RUNNING", started, 1, tc.description, "")+notice), bgRulesTestID)
			tasks := agy.Background(steps, bgRulesTestID, "", nil)
			if tc.completed {
				if len(tasks.Running()) != 0 || len(tasks.Ended()) != 1 {
					t.Fatalf("expected one ended timer: %+v", tasks)
				}
				ended := tasks.Ended()[0]
				if ended.ID != id || ended.Status != proto.BackgroundTaskStatusCompleted || ended.EndedAt.Format(time.RFC3339) != fired {
					t.Fatalf("unexpected timer outcome: %+v", ended)
				}
			} else if len(tasks.Running()) != 1 || tasks.Running()[0].ID != id || len(tasks.Ended()) != 0 {
				t.Fatalf("expected the task to keep running: %+v", tasks)
			}
		})
	}
}

func TestAgyBackgroundServerRestartNotice(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const completed = "2026-06-01T10:01:00Z"
	const restarted = "2026-06-01T10:05:00Z"
	const resumed = "2026-06-01T10:06:00Z"
	const secondRestart = "2026-06-01T10:10:00Z"
	const afterSecond = "2026-06-01T10:11:00Z"

	t.Run("stops prior tasks and preserves already ended and later tasks", func(t *testing.T) {
		plannerBefore := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"npm test"}},{"name":"schedule","args":{"CronExpression":"*/5 * * * *"}},{"name":"run_workflow"}]}`+"\n", started)
		doneStep := strings.TrimSuffix(bgRulesStep(3, "DONE", started, 3, "Already completed", ""), "}\n") + fmt.Sprintf(`,"updated_at":%q}`+"\n", completed)
		noticeContent := fmt.Sprintf("The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", restarted)
		restartStep := fmt.Sprintf(`{"step_index":4,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restarted, noticeContent)
		plannerAfter := fmt.Sprintf(`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"npm run build"}}]}`+"\n", resumed)
		transcript := plannerBefore +
			bgRulesStep(1, "RUNNING", started, 1, "Run tests", "") +
			bgRulesStep(2, "RUNNING", started, 2, "Cron: */5 * * * * Poll", "") +
			doneStep + restartStep + plannerAfter +
			bgRulesStep(6, "RUNNING", resumed, 4, "Build after restart", "")
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 1 || tasks.Running()[0].ID != bgRulesTestID+"/task-4" {
			t.Fatalf("expected only post-restart task running: %+v", tasks.Running())
		}
		if len(tasks.Ended()) != 3 {
			t.Fatalf("expected 3 ended tasks: %+v", tasks.Ended())
		}
		want := []struct {
			id     proto.BackgroundTaskID
			status proto.BackgroundTaskStatus
			at     string
		}{
			{bgRulesTestID + "/task-3", proto.BackgroundTaskStatusCompleted, completed},
			{bgRulesTestID + "/task-1", proto.BackgroundTaskStatusKilled, restarted},
			{bgRulesTestID + "/task-2", proto.BackgroundTaskStatusKilled, restarted},
		}
		for i, w := range want {
			got := tasks.Ended()[i]
			if got.ID != w.id || got.Status != w.status || got.EndedAt.Format(time.RFC3339) != w.at {
				t.Fatalf("ended[%d] = %+v, want %+v", i, got, w)
			}
		}
	})

	t.Run("handles bare notice and message timestamp fallback", func(t *testing.T) {
		bare := "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>"
		steps, _ := agytranscript.ParseSteps([]byte(bgRulesStep(0, "RUNNING", started, 1, "Prior task", "")+
			fmt.Sprintf(`{"step_index":1,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restarted, bare)), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 0 || len(tasks.Ended()) != 1 || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != restarted {
			t.Fatalf("unexpected bare restart outcome: %+v", tasks)
		}

		wrapped := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", restarted)
		steps, _ = agytranscript.ParseSteps([]byte(bgRulesStep(0, "RUNNING", started, 1, "Prior task", "")+
			fmt.Sprintf(`{"step_index":1,"type":"SYSTEM_MESSAGE","content":%q}`+"\n", wrapped)), bgRulesTestID)
		tasks = agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 0 || len(tasks.Ended()) != 1 || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != restarted {
			t.Fatalf("unexpected fallback timestamp outcome: %+v", tasks)
		}
	})

	t.Run("same timestamp order and multiple restarts", func(t *testing.T) {
		msg := func(ts string) string {
			return fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", ts)
		}
		transcript := bgRulesStep(0, "RUNNING", restarted, 1, "Before first restart", "") +
			fmt.Sprintf(`{"step_index":1,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restarted, msg(restarted)) +
			bgRulesStep(2, "RUNNING", restarted, 2, "After first restart", "") +
			fmt.Sprintf(`{"step_index":3,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", secondRestart, msg(secondRestart)) +
			bgRulesStep(4, "RUNNING", afterSecond, 3, "After second restart", "")
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 1 || tasks.Running()[0].ID != bgRulesTestID+"/task-3" {
			t.Fatalf("expected only task-3 running: %+v", tasks.Running())
		}
		if len(tasks.Ended()) != 2 ||
			tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != restarted ||
			tasks.Ended()[1].ID != bgRulesTestID+"/task-2" || tasks.Ended()[1].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[1].EndedAt.Format(time.RFC3339) != secondRestart {
			t.Fatalf("unexpected multi-restart outcomes: %+v", tasks.Ended())
		}
	})

	t.Run("ignores non-system sender and quoted subagent idle report", func(t *testing.T) {
		fromTask := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-1 priority=MESSAGE_PRIORITY_HIGH content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", restarted, bgRulesTestID)
		fromSubagent := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_HIGH content=Subagent 00000000-0000-4000-8000-000000000002 has gone idle. This was the subagent's most recent response: All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", restarted)
		transcript := bgRulesStep(0, "RUNNING", started, 1, "Echo test output", "") +
			bgRulesStep(1, "RUNNING", started, 2, "Still alive", "") +
			fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restarted, fromTask) +
			fmt.Sprintf(`{"step_index":3,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restarted, fromSubagent)
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 2 || len(tasks.Ended()) != 0 {
			t.Fatalf("false-positive restart notice killed running tasks: %+v", tasks)
		}
	})

	t.Run("background-only restart kills shell and timer tasks while preserving auto-resumed subagents", func(t *testing.T) {
		const childID = "00000000-0000-4000-8000-000000000009"
		plannerBefore := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"npm test"}},{"name":"schedule","args":{"CronExpression":"*/5 * * * *"}},{"name":"invoke_subagent"}]}`+"\n", started)
		subagentStart := fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"RUNNING","created_at":%q,"content":%q}`+"\n",
			started, fmt.Sprintf("Tool is running as a background task with task id: %s/task-3\nSubagent conversationId: %s", bgRulesTestID, childID))
		bgOnlyNotice := fmt.Sprintf("The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_NORMAL content=[Notice] All your background tasks have been stopped due to server restart. Interrupted subagents are being resumed automatically and may report back on their own. Please resume your work and restart tasks as needed.\n</SYSTEM_MESSAGE>", restarted)
		restartStep := fmt.Sprintf(`{"step_index":4,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restarted, bgOnlyNotice)
		transcript := plannerBefore +
			bgRulesStep(1, "RUNNING", started, 1, "Run tests", "") +
			bgRulesStep(2, "RUNNING", started, 2, "Cron: */5 * * * * Poll", "") +
			subagentStart + restartStep
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 1 || tasks.Running()[0].ID != bgRulesTestID+"/task-3" || tasks.Running()[0].Kind != proto.BackgroundTaskKindAgent {
			t.Fatalf("expected only auto-resumed subagent task running: %+v", tasks.Running())
		}
		if len(tasks.Ended()) != 2 ||
			tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != restarted ||
			tasks.Ended()[1].ID != bgRulesTestID+"/task-2" || tasks.Ended()[1].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[1].EndedAt.Format(time.RFC3339) != restarted {
			t.Fatalf("expected shell and cron tasks killed at restart: %+v", tasks.Ended())
		}

		// Legacy notice ("subagents and background tasks") still kills both background tasks and subagent tasks.
		legacyNotice := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", restarted)
		legacyRestart := fmt.Sprintf(`{"step_index":4,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restarted, legacyNotice)
		legacySteps, _ := agytranscript.ParseSteps([]byte(plannerBefore+
			bgRulesStep(1, "RUNNING", started, 1, "Run tests", "")+
			bgRulesStep(2, "RUNNING", started, 2, "Cron: */5 * * * * Poll", "")+
			subagentStart+legacyRestart), bgRulesTestID)
		legacyTasks := agy.Background(legacySteps, bgRulesTestID, "", nil)
		if len(legacyTasks.Running()) != 0 || len(legacyTasks.Ended()) != 3 {
			t.Fatalf("legacy restart must kill both background and subagent tasks: running=%+v ended=%+v", legacyTasks.Running(), legacyTasks.Ended())
		}
	})
}

func TestAgyBackgroundTaskListReconciliation(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const listed = "2026-06-01T10:00:02Z"
	const later = "2026-06-01T10:00:03Z"
	const empty = "No background tasks are currently running."
	const partial = "You have 1 background task(s) currently running:\n- Check status (`task-2`)"
	const full = "You have 2 background task(s) currently running:\n- Wait for input (`" + bgRulesTestID + "/task-1`)\n- Check status (`task-2`)"
	for _, tc := range []struct {
		name, action, status, content, errField string
		truncated, plannerTruncated             bool
		wantEnded                               int
	}{
		{"empty inventory with Output header", `"list"`, "DONE", "Created At: " + listed + "\nCompleted At: " + listed + "\nOutput:\n" + empty, "", false, false, 2},
		{"empty inventory without Output header", `"list"`, "DONE", "Created At: " + listed + "\nCompleted At: " + listed + "\n" + empty, "", false, false, 2},
		{"listed task stays running", `"\"list\""`, "DONE", "Created At: " + listed + "\nCompleted At: " + listed + "\nOutput:\n" + partial, "", false, false, 1},
		{"all tasks listed", `"list"`, "DONE", "Created At: " + listed + "\nCompleted At: " + listed + "\nOutput:\n" + full, "", false, false, 0},
		{"status is not a list", `"status"`, "DONE", empty, "", false, false, 0},
		{"failed list status", `"list"`, "ERROR", empty, "", false, false, 0},
		{"failed list error field", `"list"`, "DONE", empty, "tool failed", false, false, 0},
		{"incomplete list content", `"list"`, "DONE", partial, "", true, false, 0},
		{"truncated planner tool_calls", `"list"`, "DONE", empty, "", false, true, 0},
		{"missing row", `"list"`, "DONE", strings.Replace(partial, "have 1", "have 2", 1), "", false, false, 0},
		{"duplicate row", `"list"`, "DONE", partial + "\n- Check status (`task-2`)", "", false, false, 0},
		{"foreign inventory", `"list"`, "DONE", strings.Replace(partial, "task-2", "another-conversation/task-2", 1), "", false, false, 0},
		{"mixed inventory", `"list"`, "DONE", strings.Replace(full, "(`task-2`)", "(`another-conversation/task-2`)", 1), "", false, false, 0},
		{"filtered inventory", `"list","TaskId":"task-2"`, "DONE", partial, "", false, false, 0},
		{"unknown inventory selector", `"list","Scope":"current-turn"`, "DONE", empty, "", false, false, 0},
		{"empty task selector", `"list","TaskId":""`, "DONE", empty, "", false, false, 2},
		{"null task selector", `"list","TaskId":null`, "DONE", empty, "", false, false, 2},
		{"unknown output", `"list"`, "DONE", "Unable to list tasks", "", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var plannerFields string
			if tc.plannerTruncated {
				plannerFields = `,"truncated_fields":["tool_calls"]`
			}
			planner := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command"},{"name":"manage_task","args":{"Action":%s}}]%s}`+"\n", listed, tc.action, plannerFields)
			var fields string
			if tc.truncated {
				fields += `,"truncated_fields":["content"]`
			}
			if tc.errField != "" {
				fields += fmt.Sprintf(`,"error":%q`, tc.errField)
			}
			result := fmt.Sprintf(`{"step_index":4,"type":"GENERIC","status":%q,"created_at":%q,"content":%q%s}`+"\n", tc.status, listed, tc.content, fields)
			steps, _ := agytranscript.ParseSteps([]byte(bgRulesStep(0, "RUNNING", started, 1, "Wait for input", "")+
				bgRulesStep(1, "RUNNING", started, 2, "Check status", "")+planner+result+
				bgRulesStep(3, "RUNNING", later, 3, "Started after list", "")), bgRulesTestID)
			tasks := agy.Background(steps, bgRulesTestID, "", nil)
			if len(tasks.Ended()) != tc.wantEnded || len(tasks.Running()) != 3-tc.wantEnded || tasks.Running()[len(tasks.Running())-1].ID != bgRulesTestID+"/task-3" {
				t.Fatalf("unexpected inventory reconciliation: %+v", tasks)
			}
			for i, ended := range tasks.Ended() {
				if ended.ID != proto.BackgroundTaskID(fmt.Sprintf("%s/task-%d", bgRulesTestID, i+1)) || ended.Status != proto.BackgroundTaskStatusCompleted || ended.EndedAt.Format(time.RFC3339) != listed {
					t.Fatalf("unexpected outcome: %+v", ended)
				}
			}
		})
	}
}

func TestAgyBackgroundTaskListOwnership(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const first = "2026-06-01T10:00:01Z"
	const second = "2026-06-01T10:00:02Z"
	const written = "2026-06-01T10:00:03Z"
	const empty = "No background tasks are currently running."
	const present = "You have 1 background task(s) currently running:\n- Wait for input (`task-1`)"
	const listCall = `{"name":"manage_task","args":{"Action":"list"}}`
	planner := func(index int, at, calls string) string {
		return fmt.Sprintf(`{"step_index":%d,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[%s]}`+"\n", index, at, calls)
	}
	result := func(index int, at, output string) string {
		return fmt.Sprintf(`{"step_index":%d,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n", index, at, output)
	}
	for _, tc := range []struct {
		name, transcript, endedAt string
	}{
		{"late result keeps its native slot",
			planner(1, first, listCall) + planner(3, second, listCall) + result(2, written, empty), first},
		{"late result after user input",
			planner(1, first, listCall) + `{"step_index":3,"type":"USER_INPUT"}` + "\n" + result(2, written, empty), first},
		{"old result in newer planner slot",
			planner(1, first, listCall) + planner(3, written, listCall) + result(4, second, empty), ""},
		{"old tool timestamp in newer planner slot",
			planner(1, first, listCall) + planner(3, second, listCall) +
				result(4, written, "Created At: "+first+"\nCompleted At: "+written+"\nOutput:\n"+empty), ""},
		{"overlapping planner slots",
			planner(1, first, `{"name":"run_command"},`+listCall) + planner(2, second, listCall) + result(3, written, empty), ""},
		{"newer snapshot wins over later export",
			planner(1, first, listCall) + planner(3, second, listCall) + result(4, second, present) + result(2, written, empty), ""},
		{"repeated omission preserves first completion",
			planner(1, first, listCall) + planner(3, second, listCall) + result(4, second, empty) + result(2, written, empty), first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transcript := bgRulesStep(0, "RUNNING", started, 1, "Wait for input", "") + tc.transcript
			steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
			tasks := agy.Background(steps, bgRulesTestID, "", nil)
			if tc.endedAt == "" {
				if len(tasks.Running()) != 1 || len(tasks.Ended()) != 0 {
					t.Fatalf("expected the task to keep running: %+v", tasks)
				}
			} else if len(tasks.Running()) != 0 || len(tasks.Ended()) != 1 ||
				tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted || tasks.Ended()[0].EndedAt.Format(time.RFC3339Nano) != tc.endedAt {
				t.Fatalf("expected the task to end at its own list call (%s): %+v", tc.endedAt, tasks)
			}
		})
	}
}

func TestAgyBackgroundTaskListUsesCallTimeAndLatestTaskUpdate(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const called = "2026-06-01T10:00:01Z"
	const changed = "2026-06-01T10:00:02Z"
	const written = "2026-06-01T10:00:03Z"
	planner := fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command"},{"name":"manage_task","args":{"Action":"list"}}]}`+"\n", called)
	result := fmt.Sprintf(`{"step_index":5,"type":"GENERIC","status":"DONE","created_at":%q,"content":"No background tasks are currently running."}`+"\n", written)
	older := bgRulesStep(1, "RUNNING", started, 2, "Task with later update", "")
	update := strings.TrimSuffix(older, "}\n") + fmt.Sprintf(`,"updated_at":%q}`+"\n", changed)
	heartbeat := fmt.Sprintf("[Message] timestamp=%s sender=%s/task-3 priority=MESSAGE_PRIORITY_HIGH content=Task is still running", changed, bgRulesTestID)
	message := fmt.Sprintf(`{"step_index":6,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", changed, heartbeat)
	transcript := bgRulesStep(0, "RUNNING", started, 1, "Omitted older task", "") + older +
		bgRulesStep(2, "RUNNING", started, 3, "Task with later heartbeat", "") + planner +
		bgRulesStep(4, "RUNNING", changed, 4, "Started after the list call", "") + result + message + update
	steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
	tasks := agy.Background(steps, bgRulesTestID, "", nil)
	if len(tasks.Ended()) != 1 || tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted ||
		tasks.Ended()[0].EndedAt.Format(time.RFC3339Nano) != called {
		t.Fatalf("expected only the older, unchanged task to end at the list call: %+v", tasks)
	}
	if len(tasks.Running()) != 3 || tasks.Running()[0].ID != bgRulesTestID+"/task-2" ||
		tasks.Running()[1].ID != bgRulesTestID+"/task-3" || tasks.Running()[2].ID != bgRulesTestID+"/task-4" {
		t.Fatalf("expected all tasks seen after the list call to stay running: %+v", tasks.Running())
	}
}

func TestAgyBackgroundRestartAndTaskListOrdering(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const listTime = "2026-06-01T10:02:00Z"
	const afterList = "2026-06-01T10:03:00Z"
	const restartTime = "2026-06-01T10:05:00Z"
	const laterListTime = "2026-06-01T10:06:00Z"
	const listCall = `{"name":"manage_task","args":{"Action":"list"}}`
	restartMsg := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", restartTime)

	t.Run("list omission before restart keeps completed status for earlier task", func(t *testing.T) {
		transcript := bgRulesStep(0, "RUNNING", started, 1, "Gone before list", "") +
			fmt.Sprintf(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[%s]}`+"\n", listTime, listCall) +
			fmt.Sprintf(`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":%q,"content":"No background tasks are currently running."}`+"\n", listTime) +
			bgRulesStep(3, "RUNNING", afterList, 2, "Running at restart", "") +
			fmt.Sprintf(`{"step_index":4,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restartTime, restartMsg)
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 0 || len(tasks.Ended()) != 2 {
			t.Fatalf("unexpected tasks: %+v", tasks)
		}
		if tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != listTime ||
			tasks.Ended()[1].ID != bgRulesTestID+"/task-2" || tasks.Ended()[1].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[1].EndedAt.Format(time.RFC3339) != restartTime {
			t.Fatalf("unexpected outcomes: %+v", tasks.Ended())
		}
	})

	t.Run("restart before empty list preserves killed status at restart time", func(t *testing.T) {
		transcript := bgRulesStep(0, "RUNNING", started, 1, "Killed by restart", "") +
			fmt.Sprintf(`{"step_index":1,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", restartTime, restartMsg) +
			fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[%s]}`+"\n", laterListTime, listCall) +
			fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":"No background tasks are currently running."}`+"\n", laterListTime)
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 0 || len(tasks.Ended()) != 1 {
			t.Fatalf("unexpected tasks: %+v", tasks)
		}
		if tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != restartTime {
			t.Fatalf("unexpected outcome: %+v", tasks.Ended()[0])
		}
	})
}

func TestAgyBackgroundTimerCondition(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const received = "2026-06-01T10:00:02Z"
	const id = bgRulesTestID + "/task-1"
	const sender = bgRulesTestID + "/task-2"
	const subagent = "22222222-3333-4444-8555-666666666666"
	for _, tc := range []struct {
		name, args, description, msgSender, msgBody, at string
		canceled                                        bool
	}{
		{"any sender task finish", `{"DurationSeconds":180,"TimerCondition":"any"}`, "Timer: 3m", sender, fmt.Sprintf(`Task id "%s" finished with result: ok`, sender), received, true},
		{"any sender JSON-encoded args", `{"DurationSeconds":"180","TimerCondition":"\"any\""}`, "Timer: 3m", sender, "Done", received, true},
		{"any sender report", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", "subagent", "Ready", received, true},
		{"any sender subagent", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", subagent, "Ready", received, true},
		{"specific subagent idle system notice", fmt.Sprintf(`{"DurationSeconds":60,"TimerCondition":%q}`, subagent), "Timer: 60s", "system", fmt.Sprintf("Subagent %s has gone idle. This was the subagent's most recent response: Done", subagent), received, true},
		{"specific full sender", fmt.Sprintf(`{"DurationSeconds":60,"TimerCondition":%q}`, sender), "Timer: 60s", sender, "Ready", received, true},
		{"specific short sender", `{"DurationSeconds":60,"TimerCondition":"task-2"}`, "Timer: 60s", sender, "Ready", received, true},
		{"different sender", fmt.Sprintf(`{"DurationSeconds":60,"TimerCondition":%q}`, sender), "Timer: 60s", bgRulesTestID + "/task-3", "Ready", received, false},
		{"never", `{"DurationSeconds":60,"TimerCondition":"never"}`, "Timer: 60s", sender, "Ready", received, false},
		{"omitted", `{"DurationSeconds":60}`, "Timer: 60s", sender, "Ready", received, false},
		{"before start", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", sender, "Ready", "2026-06-01T09:59:59Z", false},
		{"after deadline", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", sender, "Ready", "2026-06-01T10:01:01Z", false},
		{"own heartbeat", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", id, "Task is still running", received, false},
		{"other task heartbeat", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", sender, `[Notice] Task id "task-2" is still running`, received, false},
		{"watched heartbeat", `{"DurationSeconds":60,"TimerCondition":"task-2"}`, "Timer: 60s", sender, "Task is STILL RUNNING", received, false},
		{"empty message", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", sender, "", received, false},
		{"system update", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", "system", "Reminder: Background tasks are still running", received, false},
		{"watched task notice", `{"DurationSeconds":60,"TimerCondition":"task-2"}`, "Timer: 60s", sender, "[Notice] Task started", received, false},
		{"cron iteration", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", sender, "Poll (iteration 1)", received, false},
		{"cron ignores condition", `{"CronExpression":"*/5 * * * *","TimerCondition":"any"}`, "Cron: */5 * * * *", sender, "Ready", received, false},
		{"cron expression takes precedence over duration", `{"CronExpression":"*/5 * * * *","DurationSeconds":60,"TimerCondition":"any"}`, "Timer: 60s", sender, "Ready", received, false},
		{"cron description takes precedence over duration", `{"DurationSeconds":60,"TimerCondition":"any"}`, "Cron: */5 * * * *", sender, "Ready", received, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":%s}]}`+"\n", started, tc.args)
			message := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=%s\n</SYSTEM_MESSAGE>", tc.at, tc.msgSender, tc.msgBody)
			notice := fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", tc.at, message)
			steps, _ := agytranscript.ParseSteps([]byte(planner+bgRulesStep(1, "RUNNING", started, 1, tc.description, "")+notice), bgRulesTestID)
			tasks := agy.Background(steps, bgRulesTestID, "", nil)
			if tc.canceled {
				if len(tasks.Running()) != 0 || len(tasks.Ended()) != 1 || tasks.Ended()[0].ID != id || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != tc.at {
					t.Fatalf("expected canceled timer: %+v", tasks)
				}
			} else if len(tasks.Running()) != 1 || tasks.Running()[0].ID != id || len(tasks.Ended()) != 0 {
				t.Fatalf("expected timer to keep running: %+v", tasks)
			}
		})
	}

	t.Run("later list liveness prevents false condition cancel", func(t *testing.T) {
		const listedAt = "2026-06-01T10:00:05Z"
		planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":60,"TimerCondition":"any"}}]}`+"\n", started)
		msg := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Ready\n</SYSTEM_MESSAGE>", received, sender)
		listOut := fmt.Sprintf("You have 1 background task(s) currently running:\n[{\"taskId\":%q,\"toolName\":\"schedule\"}]", id)
		transcript := planner + bgRulesStep(1, "RUNNING", started, 1, "Timer: 60s", "") +
			fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", received, msg) +
			fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"list"}}]}`+"\n", listedAt) +
			fmt.Sprintf(`{"step_index":4,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n", listedAt, listOut)
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 1 || tasks.Running()[0].ID != id || len(tasks.Ended()) != 0 {
			t.Fatalf("expected later list proof to keep timer running: %+v", tasks)
		}
	})

	t.Run("out-of-order late timer export still reconciles against later condition message", func(t *testing.T) {
		planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"DurationSeconds":60,"TimerCondition":"any"}}]}`+"\n", started)
		msg := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=Ready\n</SYSTEM_MESSAGE>", received, sender)
		transcript := planner +
			fmt.Sprintf(`{"step_index":2,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", received, msg) +
			bgRulesStep(1, "RUNNING", started, 1, "Timer: 60s", "")
		steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 0 || len(tasks.Ended()) != 1 || tasks.Ended()[0].ID != id || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != received {
			t.Fatalf("expected late-exported timer to be canceled: %+v", tasks)
		}
	})
}

func TestAgyBackgroundRestartAndTimerConditionOrdering(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const beforeRestart = "2026-06-01T10:01:00Z"
	const restartTime = "2026-06-01T10:02:00Z"
	const afterRestart = "2026-06-01T10:03:00Z"
	planner := `{"step_index":0,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"schedule","args":{"DurationSeconds":600,"TimerCondition":"early"}},{"name":"schedule","args":{"DurationSeconds":600,"TimerCondition":"late"}}]}` + "\n"
	message := func(index int, at, sender, content string) string {
		body := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s priority=MESSAGE_PRIORITY_HIGH content=%s\n</SYSTEM_MESSAGE>", at, sender, content)
		return fmt.Sprintf(`{"step_index":%d,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", index, at, body)
	}
	transcript := planner + bgRulesStep(1, "RUNNING", started, 1, "Timer: 600s", "") +
		bgRulesStep(2, "RUNNING", started, 2, "Timer: 600s", "") +
		message(3, beforeRestart, "early", "Ready") +
		message(4, restartTime, "system", "[Notice] All your subagents and background tasks have been stopped due to server restart.") +
		message(5, afterRestart, "late", "Ready")
	steps, _ := agytranscript.ParseSteps([]byte(transcript), bgRulesTestID)
	now, _ := time.Parse(time.RFC3339, afterRestart)
	tasks := agy.BackgroundAt(steps, bgRulesTestID, "", nil, now)
	if len(tasks.Running()) != 0 || len(tasks.Ended()) != 2 ||
		tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != beforeRestart ||
		tasks.Ended()[1].ID != bgRulesTestID+"/task-2" || tasks.Ended()[1].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[1].EndedAt.Format(time.RFC3339) != restartTime {
		t.Fatalf("unexpected timer outcomes: %+v", tasks)
	}
}

func TestAgyBackgroundTaskListJSONArray(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const listed = "2026-06-01T10:00:02Z"
	const later = "2026-06-01T10:00:03Z"
	dupHeaders := "Created At: " + listed + "\nCompleted At: " + listed + "\nCreated At: " + listed + "\nCompleted At: " + listed + "\n"
	oneJSON := fmt.Sprintf("You have 1 background task(s) currently running:\n[{\"taskId\":%q,\"toolName\":\"run_command\"}]", bgRulesTestID+"/task-2")
	shortJSON := "You have 1 background task(s) currently running:\n[{\"taskId\":\"task-2\",\"toolName\":\"run_command\"}]"
	twoJSON := fmt.Sprintf("You have 2 background task(s) currently running:\n[{\"taskId\":%q},{\"taskId\":\"task-2\"}]", bgRulesTestID+"/task-1")
	for _, tc := range []struct {
		name, content string
		wantEnded     int
	}{
		{"JSON array with duplicated headers", dupHeaders + oneJSON, 1},
		{"JSON array with short taskId", shortJSON, 1},
		{"JSON array with all tasks listed", dupHeaders + twoJSON, 0},
		{"malformed JSON array", "You have 1 background task(s) currently running:\n[{\"taskId\":", 0},
		{"JSON array count mismatch", strings.Replace(oneJSON, "have 1", "have 2", 1), 0},
		{"JSON array duplicate taskId", fmt.Sprintf("You have 2 background task(s) currently running:\n[{\"taskId\":\"task-2\"},{\"taskId\":%q}]", bgRulesTestID+"/task-2"), 0},
		{"JSON array foreign taskId", "You have 1 background task(s) currently running:\n[{\"taskId\":\"other-conv/task-2\"}]", 0},
		{"JSON array missing taskId", "You have 1 background task(s) currently running:\n[{\"toolName\":\"run_command\"}]", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planner := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"\"list\""}}]}`+"\n", listed)
			result := fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n", listed, tc.content)
			steps, _ := agytranscript.ParseSteps([]byte(bgRulesStep(0, "RUNNING", started, 1, "Ghost timer", "")+
				bgRulesStep(1, "RUNNING", started, 2, "Active command", "")+planner+result+
				bgRulesStep(4, "RUNNING", later, 3, "Started after list", "")), bgRulesTestID)
			tasks := agy.Background(steps, bgRulesTestID, "", nil)
			if len(tasks.Ended()) != tc.wantEnded || len(tasks.Running()) != 3-tc.wantEnded {
				t.Fatalf("unexpected JSON inventory reconciliation: %+v", tasks)
			}
			if tc.wantEnded == 1 && (tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != listed) {
				t.Fatalf("unexpected ended task: %+v", tasks.Ended()[0])
			}
		})
	}
}

func TestAgyBackgroundTaskStatusReconciliation(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const checked = "2026-06-01T10:00:05Z"
	const id = bgRulesTestID + "/task-1"
	dupHeaders := "Created At: " + checked + "\nCompleted At: " + checked + "\nCreated At: " + checked + "\nCompleted At: " + checked + "\n"
	for _, tc := range []struct {
		name, reported string
		wantStatus     proto.BackgroundTaskStatus
	}{
		{"DONE", "DONE", proto.BackgroundTaskStatusCompleted},
		{"ERROR", "ERROR", proto.BackgroundTaskStatusFailed},
		{"CANCELED", "CANCELED", proto.BackgroundTaskStatusKilled},
		{"RUNNING", "RUNNING", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planner := fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"\"status\"","TaskId":%q}}]}`+"\n", checked, id)
			content := fmt.Sprintf("%sTask: %s\nStatus: %s\nLog: file:///tmp/task-1.log", dupHeaders, id, tc.reported)
			result := fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":%q}`+"\n", checked, content)
			steps, _ := agytranscript.ParseSteps([]byte(bgRulesStep(0, "RUNNING", started, 1, "Checked task", "")+
				bgRulesStep(1, "RUNNING", started, 2, "Other task", "")+planner+result), bgRulesTestID)
			tasks := agy.Background(steps, bgRulesTestID, "", nil)
			if tc.wantStatus != "" {
				if len(tasks.Running()) != 1 || tasks.Running()[0].ID != bgRulesTestID+"/task-2" || len(tasks.Ended()) != 1 || tasks.Ended()[0].ID != id || tasks.Ended()[0].Status != tc.wantStatus {
					t.Fatalf("unexpected status reconciliation: %+v", tasks)
				}
			} else if len(tasks.Running()) != 2 || len(tasks.Ended()) != 0 {
				t.Fatalf("expected RUNNING status to preserve both tasks: %+v", tasks)
			}
		})
	}
}

func TestAgyBackgroundMaxIterations(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const t1 = "2026-06-01T10:05:00Z"
	const t2 = "2026-06-01T10:10:00Z"
	planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":"*/5 * * * *","MaxIterations":2}},{"name":"schedule","args":{"CronExpression":"*/5 * * * *"}},{"name":"schedule","args":{"DurationSeconds":900,"TimerCondition":"task-1"}}]}`+"\n", started)
	iter := func(stepIdx, taskNum int, at string, n int) string {
		msg := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-%d priority=MESSAGE_PRIORITY_HIGH content=Poll (iteration %d)\n</SYSTEM_MESSAGE>", at, bgRulesTestID, taskNum, n)
		return fmt.Sprintf(`{"step_index":%d,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", stepIdx, at, msg)
	}
	base := planner + bgRulesStep(1, "RUNNING", started, 1, "Cron: */5 * * * *", "") +
		bgRulesStep(2, "RUNNING", started, 2, "Cron: */5 * * * *", "") +
		bgRulesStep(3, "RUNNING", started, 3, "Timer: 15m", "") +
		iter(4, 1, t1, 1) + iter(5, 2, t1, 1)
	steps1, _ := agytranscript.ParseSteps([]byte(base), bgRulesTestID)
	if tasks := agy.Background(steps1, bgRulesTestID, "", nil); len(tasks.Running()) != 3 || len(tasks.Ended()) != 0 {
		t.Fatalf("expected both crons and the timer running after iteration 1: %+v", tasks)
	}
	steps2, _ := agytranscript.ParseSteps([]byte(base+iter(6, 1, t2, 2)+iter(7, 2, t2, 2)), bgRulesTestID)
	tasks := agy.Background(steps2, bgRulesTestID, "", nil)
	if len(tasks.Running()) != 1 || tasks.Running()[0].ID != bgRulesTestID+"/task-2" || len(tasks.Ended()) != 2 || tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted {
		t.Fatalf("expected bounded cron to finish on iteration 2: %+v", tasks)
	}
	if timer := tasks.Ended()[1]; timer.ID != bgRulesTestID+"/task-3" || timer.Status != proto.BackgroundTaskStatusKilled || timer.EndedAt.Format(time.RFC3339) != t2 {
		t.Fatalf("expected bounded cron completion to cancel the timer: %+v", timer)
	}
}

func TestAgyBackgroundManageSubagents(t *testing.T) {
	const started = "2026-06-01T10:00:00Z"
	const actAt = "2026-06-01T10:02:00Z"
	const sub1 = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee1"
	const sub2 = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeee2"
	planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"npm test"}},{"name":"schedule","args":{"CronExpression":"*/5 * * * *"}},{"name":"invoke_subagent"},{"name":"invoke_subagent"}]}`+"\n", started)
	base := planner +
		bgRulesStep(1, "RUNNING", started, 1, "Run tests", "") +
		bgRulesStep(2, "RUNNING", started, 2, "Cron: */5 * * * *", "") +
		bgRulesStep(3, "RUNNING", started, 3, "Subagent "+sub1, "") +
		bgRulesStep(4, "RUNNING", started, 4, "Subagent "+sub2, "")

	t.Run("kill_all kills only agent tasks", func(t *testing.T) {
		steps, _ := agytranscript.ParseSteps([]byte(base+
			fmt.Sprintf(`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"\"kill_all\""}}]}`+"\n", actAt)+
			fmt.Sprintf(`{"step_index":6,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Successfully killed 2 subagent(s)."}`+"\n", actAt)), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 2 || len(tasks.Ended()) != 2 || tasks.Ended()[0].ID != bgRulesTestID+"/task-3" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled || tasks.Ended()[1].ID != bgRulesTestID+"/task-4" {
			t.Fatalf("unexpected kill_all outcome: %+v", tasks)
		}
	})

	t.Run("kill by ConversationIds kills only matching agent task", func(t *testing.T) {
		steps, _ := agytranscript.ParseSteps([]byte(base+
			fmt.Sprintf(`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"kill","ConversationIds":[%q]}}]}`+"\n", actAt, sub1)+
			fmt.Sprintf(`{"step_index":6,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Successfully killed 1 subagent(s)."}`+"\n", actAt)), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 3 || len(tasks.Ended()) != 1 || tasks.Ended()[0].ID != bgRulesTestID+"/task-3" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusKilled {
			t.Fatalf("unexpected selective kill outcome: %+v", tasks)
		}
	})

	t.Run("empty subagent list completes only agent tasks", func(t *testing.T) {
		steps, _ := agytranscript.ParseSteps([]byte(base+
			fmt.Sprintf(`{"step_index":5,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"list"}}]}`+"\n", actAt)+
			fmt.Sprintf(`{"step_index":6,"type":"GENERIC","status":"DONE","created_at":%q,"content":"You have 0 active subagent(s):\n[]"}`+"\n", actAt)), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 2 || len(tasks.Ended()) != 2 || tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted {
			t.Fatalf("unexpected empty subagent list outcome: %+v", tasks)
		}
	})

	t.Run("subagent idle system notice completes only matching agent task", func(t *testing.T) {
		idleNotice := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_HIGH content=Subagent %s has gone idle. This was the subagent's most recent response: Done\n</SYSTEM_MESSAGE>", actAt, sub1)
		spoofedNotice := fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-1 priority=MESSAGE_PRIORITY_HIGH content=Subagent %s has gone idle.\n</SYSTEM_MESSAGE>", actAt, bgRulesTestID, sub2)
		steps, _ := agytranscript.ParseSteps([]byte(base+
			fmt.Sprintf(`{"step_index":5,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", actAt, idleNotice)+
			fmt.Sprintf(`{"step_index":6,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", actAt, spoofedNotice)), bgRulesTestID)
		tasks := agy.Background(steps, bgRulesTestID, "", nil)
		if len(tasks.Running()) != 3 || len(tasks.Ended()) != 1 ||
			tasks.Ended()[0].ID != bgRulesTestID+"/task-3" ||
			tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted ||
			tasks.Ended()[0].EndedAt == nil || tasks.Ended()[0].EndedAt.Format(time.RFC3339) != actAt {
			t.Fatalf("unexpected subagent idle outcome: running=%+v ended=%+v", tasks.Running(), tasks.Ended())
		}
	})
}
