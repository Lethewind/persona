package agy_test

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

func bgTestLogURI(path string) string {
	return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
}

func openTestBrain(t *testing.T, dir, conv string) *os.Root {
	t.Helper()
	brainDir := filepath.Join(dir, "brain", conv)
	if err := os.MkdirAll(brainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(brainDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// Migrated from server/internal/node/agybackground_test.go (TestAgyBackgroundLifecycle).
func TestBackgroundLifecycle(t *testing.T) {
	dir := t.TempDir()
	brain := openTestBrain(t, dir, bgRulesTestID)
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	finish := start.Add(time.Minute)
	started, ended := start.Format(time.RFC3339), finish.Format(time.RFC3339)
	logPath := filepath.Join(dir, "brain", bgRulesTestID, ".system_generated", "tasks", "task-1.log")
	logURI := bgTestLogURI(logPath)
	planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"read_file"},{"name":"run_command","args":{"CommandLine":"\"echo ready\""}},{"name":"schedule"},{"name":"run_workflow"},{"name":"invoke_subagent"}]}`+"\n", started)
	// The command's result arrives after its sibling's result.
	raw := planner +
		bgRulesStep(3, "RUNNING", started, 2, "Cron: */30 * * * * Check status", "") +
		bgRulesStep(2, "RUNNING", started, 1, "Wait for ready", logURI) +
		bgRulesStep(4, "RUNNING", started, 3, "Run checks", "file:///unrelated/task-3.log") +
		bgRulesStep(5, "RUNNING", started, 4, "Review changes", "")
	applyRaw := func(row *proto.Session, content string) {
		t.Helper()
		steps, _ := agytranscript.ParseSteps([]byte(content), bgRulesTestID)
		agy.BackgroundAt(steps, bgRulesTestID, dir, brain, time.Now().UTC()).Apply(row)
	}

	row := proto.Session{Status: proto.StatusIdle}
	applyRaw(&row, raw)
	if len(row.Background) != 4 || len(row.BackgroundEnded()) != 0 || row.Loop != nil {
		t.Fatalf("unexpected background state: %+v / %+v", row.Background, row.BackgroundEnded())
	}
	for i, kind := range []proto.BackgroundTaskKind{proto.BackgroundTaskKindShell, proto.BackgroundTaskKindMonitor, proto.BackgroundTaskKindWorkflow, proto.BackgroundTaskKindAgent} {
		task := row.Background[i]
		if task.ID != proto.BackgroundTaskID(fmt.Sprintf("%s/task-%d", bgRulesTestID, i+1)) || task.Kind != kind || !task.StartedAt.Equal(start) {
			t.Fatalf("task %d: %+v", i, task)
		}
	}
	if row.Background[0].Command != "echo ready" || row.Background[0].OutputFile != logPath || row.Background[1].Description != "Cron: */30 * * * * Check status" || row.Background[2].OutputFile != "" {
		t.Fatalf("lost or misattributed task metadata: %+v", row.Background)
	}

	raw += fmt.Sprintf(`{"step_index":6,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", ended,
		fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] taskId=%[1]s/task-1 message=Task id \"%[1]s/task-1\" finished with result: Ready\n</SYSTEM_MESSAGE>", bgRulesTestID))
	raw += fmt.Sprintf(`{"step_index":7,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"\"kill\"","TaskId":"\"%s/task-2\""}},{"name":"manage_task","args":{"Action":"status","TaskId":"%s/task-4"}}]}`+"\n", ended, bgRulesTestID, bgRulesTestID)
	raw += fmt.Sprintf(`{"step_index":4,"type":"GENERIC","status":"ERROR","created_at":%q,"updated_at":%q,"content":"Workflow failed"}`+"\n", started, ended)
	applyRaw(&row, raw)
	if len(row.Background) != 1 || row.Background[0].Kind != "agent" {
		t.Fatalf("running tasks: %+v", row.Background)
	}
	outcomes := row.BackgroundEnded()
	if len(outcomes) != 3 {
		t.Fatalf("ended tasks: %+v", outcomes)
	}
	for i, status := range []proto.BackgroundTaskStatus{proto.BackgroundTaskStatusCompleted, proto.BackgroundTaskStatusKilled, proto.BackgroundTaskStatusFailed} {
		if outcomes[i].Status != status || !outcomes[i].EndedAt.Equal(finish) {
			t.Fatalf("outcome %d: %+v", i, outcomes[i])
		}
	}
	if outcomes[0].OutputFile != logPath || outcomes[2].Description != "Run checks" {
		t.Fatalf("lost outcome metadata: %+v", outcomes)
	}

	for _, status := range []string{proto.StatusOffline, proto.StatusInterrupted} {
		row.Status = status
		applyRaw(&row, raw)
		if len(row.Background) != 0 || len(row.BackgroundEnded()) != 3 {
			t.Fatalf("stopped row %s: %+v / %+v", status, row.Background, row.BackgroundEnded())
		}
	}
	row.Status = proto.StatusIdle
	raw += fmt.Sprintf(`{"step_index":8,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", ended,
		fmt.Sprintf(`Task id "%s/task-4" was canceled.`, bgRulesTestID))
	applyRaw(&row, raw)
	if outcomes := row.BackgroundEnded(); len(row.Background) != 0 || len(outcomes) != 4 || outcomes[3].Status != "killed" {
		t.Fatalf("canceled subagent: %+v / %+v", row.Background, outcomes)
	}

	old := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339)
	oldRaw := bgRulesStep(0, "RUNNING", old, 1, "Old task", "") +
		fmt.Sprintf(`{"step_index":1,"type":"SYSTEM_MESSAGE","created_at":%q,"content":%q}`+"\n", old,
			fmt.Sprintf(`Task id "%s/task-1" was canceled.`, bgRulesTestID))
	applyRaw(&row, oldRaw)
	if len(row.Background) != 0 || len(row.BackgroundEnded()) != 0 {
		t.Fatalf("old outcome survived: %+v / %+v", row.Background, row.BackgroundEnded())
	}
}

// Migrated from server/internal/node/agybackground_test.go (TestAgyBackgroundTaskLogRejectsEscapingSymlink).
func TestBackgroundTaskLogRejectsEscapingSymlink(t *testing.T) {
	dir := t.TempDir()
	brain := openTestBrain(t, dir, bgRulesTestID)
	logPath := filepath.Join(dir, "brain", bgRulesTestID, ".system_generated", "tasks", "task-1.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.log")
	if err := os.WriteFile(outside, []byte("unrelated file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, logPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	uri := bgTestLogURI(logPath)
	if path := agy.TaskLog(uri, dir, bgRulesTestID, "task-1", brain); path != "" {
		t.Fatalf("accepted a symlink outside the conversation: %s", path)
	}
}

// Migrated pure timer-expiry boundary check from server/internal/node/agybackground_test.go.
func TestBackgroundTimerExpiryWithoutTranscriptUpdate(t *testing.T) {
	start := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	started := start.Format(time.RFC3339)
	deadline := start.Add(time.Minute)
	expiry := deadline.Add(agy.TimerExpiryGrace)
	fallbackDeadline := start.Add(90 * time.Second)
	fallbackExpiry := fallbackDeadline.Add(agy.TimerExpiryGrace)
	planner := `{"step_index":0,"type":"PLANNER_RESPONSE","tool_calls":[{"name":"schedule","args":{"DurationSeconds":60}},{"name":"schedule","args":{"DurationSeconds":60,"CronExpression":"0 * * * *"}}]}` + "\n"
	raw := planner +
		bgRulesStep(1, "RUNNING", started, 1, "Timer: 60s", "") +
		bgRulesStep(2, "RUNNING", started, 2, "Cron: 0 * * * *", "") +
		bgRulesStep(9, "RUNNING", started, 3, "Timer: 1m 30s, Prompt: Fallback", "")
	steps, _ := agytranscript.ParseSteps([]byte(raw), bgRulesTestID)

	tasks := agy.BackgroundAt(steps, bgRulesTestID, "", nil, expiry.Add(-time.Nanosecond))
	if len(tasks.Running()) != 3 || len(tasks.Ended()) != 0 || !tasks.NextExpiry().Equal(expiry) {
		t.Fatalf("unexpected state during grace period: %+v", tasks)
	}
	if exp := tasks.Running()[0].ExpiresAt; exp == nil || !exp.Equal(deadline) {
		t.Fatalf("one-shot timer ExpiresAt = %v, want %v", exp, deadline)
	}
	if exp := tasks.Running()[1].ExpiresAt; exp != nil {
		t.Fatalf("cron task ExpiresAt = %v, want nil", exp)
	}
	if exp := tasks.Running()[2].ExpiresAt; exp == nil || !exp.Equal(fallbackDeadline) {
		t.Fatalf("fallback timer ExpiresAt = %v, want %v", exp, fallbackDeadline)
	}
	tasks = agy.BackgroundAt(steps, bgRulesTestID, "", nil, expiry)
	if len(tasks.Running()) != 2 || len(tasks.Ended()) != 1 || !tasks.NextExpiry().Equal(fallbackExpiry) ||
		tasks.Ended()[0].ID != bgRulesTestID+"/task-1" || tasks.Ended()[0].Status != proto.BackgroundTaskStatusCompleted || !tasks.Ended()[0].EndedAt.Equal(deadline) {
		t.Fatalf("expected first timer expired at grace boundary: %+v", tasks)
	}
	tasks = agy.BackgroundAt(steps, bgRulesTestID, "", nil, fallbackExpiry)
	if len(tasks.Running()) != 1 || tasks.Running()[0].ID != bgRulesTestID+"/task-2" || len(tasks.Ended()) != 2 || !tasks.NextExpiry().IsZero() {
		t.Fatalf("expected only cron to stay running after both timers expire: %+v", tasks)
	}
}

func TestBackgroundCronExpressionPreservedForAllStoppedSupervision(t *testing.T) {
	start := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	started := start.Format(time.RFC3339)
	const quietWindow = 30 * time.Minute

	cases := []struct {
		name         string
		cronArg      string
		rawDesc      string
		wantDesc     string
		beforeNext   time.Time
		expectedTick time.Time
	}{
		{
			name:         "hourly cron overrides misleading timer description",
			cronArg:      "0 * * * *",
			rawDesc:      "Timer: 60s",
			wantDesc:     "Cron: 0 * * * *",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "hourly cron strips timer prefix and keeps prompt",
			cronArg:      "0 * * * *",
			rawDesc:      "Timer: 60s, Prompt: Check status",
			wantDesc:     "Cron: 0 * * * *, Prompt: Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "daily cron prepends normalized expression before plain description",
			cronArg:      "  0   9 * * *  ",
			rawDesc:      "Daily check",
			wantDesc:     "Cron: 0 9 * * *, Prompt: Daily check",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC),
		},
		{
			name:         "existing Cron prefix is not duplicated",
			cronArg:      "0 * * * *",
			rawDesc:      "Cron: 0 * * * * Check status",
			wantDesc:     "Cron: 0 * * * * Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "existing Cron prefix with trailing comma before Prompt parses cleanly",
			cronArg:      "0 * * * *",
			rawDesc:      "Cron: 0 * * * *, Prompt: Check status",
			wantDesc:     "Cron: 0 * * * *, Prompt: Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "invalid Cron description falls back to the tool expression",
			cronArg:      "0 * * * *",
			rawDesc:      "cron: 65 * * * *, Prompt: Check status",
			wantDesc:     "Cron: 0 * * * *, Prompt: Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "invalid cron keeps the unmarked prompt",
			cronArg:      "0 * * * *",
			rawDesc:      "Cron: 65 * * * * Check status",
			wantDesc:     "Cron: 0 * * * *, Prompt: Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "timer keeps the unmarked prompt",
			cronArg:      "0 * * * *",
			rawDesc:      "Timer: 60s Check status",
			wantDesc:     "Cron: 0 * * * *, Prompt: Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "newline prompt survives the transcript read",
			cronArg:      "0 * * * *",
			rawDesc:      "tImEr: 60s\r\n  pRoMpT:\tCheck status",
			wantDesc:     "Cron: 0 * * * *, Prompt: Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: start.Add(time.Hour),
		},
		{
			name:         "existing cron alias preserves the schedule when the tool expression is invalid",
			cronArg:      "invalid",
			rawDesc:      "Cron: @daily, Prompt: Check status",
			wantDesc:     "Cron: @daily, Prompt: Check status",
			beforeNext:   start.Add(40 * time.Minute),
			expectedTick: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":%q}}]}`+"\n", started, tc.cronArg)
			raw := planner + bgRulesStep(1, "RUNNING", started, 1, tc.rawDesc, "")
			steps, _ := agytranscript.ParseSteps([]byte(raw), bgRulesTestID)
			tasks := agy.BackgroundAt(steps, bgRulesTestID, "", nil, tc.beforeNext)
			if len(tasks.Running()) != 1 || len(tasks.Ended()) != 0 {
				t.Fatalf("unexpected background tasks: running=%+v ended=%+v", tasks.Running(), tasks.Ended())
			}
			got := tasks.Running()[0]
			if got.Kind != proto.BackgroundTaskKindMonitor {
				t.Fatalf("Kind = %q, want %q", got.Kind, proto.BackgroundTaskKindMonitor)
			}
			if got.ExpiresAt != nil {
				t.Fatalf("ExpiresAt = %v, want nil for cron task", got.ExpiresAt)
			}
			if got.Description != tc.wantDesc {
				t.Fatalf("Description = %q, want %q", got.Description, tc.wantDesc)
			}

			verifyCronWake := func(t *testing.T, row proto.Session) {
				t.Helper()
				if len(row.Background) != 1 {
					t.Fatalf("expected 1 background row, got %+v", row.Background)
				}
				b := row.Background[0]
				wake, recurring := cronrule.MonitorWake(b.Description, b.StartedAt, b.ExpiresAt, start, tc.beforeNext.Location())
				if !recurring || !wake.Equal(tc.expectedTick) {
					t.Fatalf("MonitorWake(%q) = (%v, %v), want (%v, true)", b.Description, wake, recurring, tc.expectedTick)
				}
				if !wake.After(tc.beforeNext) {
					t.Fatalf("at %v (40m quiet before next tick %v): wake %v not after beforeNext", tc.beforeNext, tc.expectedTick, wake)
				}
				overdueAt := tc.expectedTick.Add(quietWindow)
				if wake.After(overdueAt) || overdueAt.Sub(wake) < quietWindow {
					t.Fatalf("at %v (overdue past missed tick %v): wake %v did not reach quietWindow", overdueAt, tc.expectedTick, wake)
				}
			}

			direct := proto.Session{
				MachineID:         "box",
				SessionID:         "worker",
				Status:            proto.StatusDone,
				State:             proto.StateWorking,
				BackgroundWorking: true,
				UpdatedAt:         start,
				StateSince:        start,
			}
			tasks.Apply(&direct)
			t.Run("direct projection", func(t *testing.T) {
				verifyCronWake(t, direct)
			})

			merged := agy.MergeCronDescription(tc.rawDesc, got.Description)
			if merged != tc.wantDesc {
				t.Fatalf("MergeCronDescription(%q, %q) = %q, want %q", tc.rawDesc, got.Description, merged, tc.wantDesc)
			}
			companion := proto.Session{
				MachineID:         "box",
				SessionID:         "worker",
				Status:            proto.StatusDone,
				State:             proto.StateWorking,
				BackgroundWorking: true,
				UpdatedAt:         start,
				StateSince:        start,
				Background: []proto.BackgroundTask{
					{ID: got.ID, Kind: proto.BackgroundTaskKindMonitor, StartedAt: start, Description: merged},
				},
			}
			t.Run("merged companion description", func(t *testing.T) {
				verifyCronWake(t, companion)
			})
		})
	}
}

func TestBackgroundCronDescriptionProperties(t *testing.T) {
	// Keep this pattern in sync with the Web's workflow-reads.ts.
	webPrompt := regexp.MustCompile(`(?:,|\n)\s*Prompt:[ \t]*([^\r\n]*)`)
	start := time.Date(2026, 12, 30, 10, 9, 0, 0, time.UTC)
	started := start.Format(time.RFC3339)
	fiveFields := rapid.Custom(func(t *rapid.T) string {
		minute := rapid.IntRange(0, 59).Draw(t, "minute")
		hour := rapid.SampledFrom([]string{"*", "0-12/2", "9,18", "23"}).Draw(t, "hour")
		day := rapid.SampledFrom([]string{"*", "1", "*/5", "28"}).Draw(t, "day")
		month := rapid.SampledFrom([]string{"*", "jAn,jUl", "3-6", "12"}).Draw(t, "month")
		weekday := rapid.SampledFrom([]string{"*", "MoN-fRi", "7", "2,4"}).Draw(t, "weekday")
		return fmt.Sprintf("%d %s %s %s %s", minute, hour, day, month, weekday)
	})
	alias := rapid.SampledFrom([]string{"@hourly", "@Daily", "@weekly", "@mOnThLy"})

	rapid.Check(t, func(t *rapid.T) {
		expr := rapid.OneOf(fiveFields, alias).Draw(t, "cron expression")
		rule, err := cronrule.Parse(expr, 1)
		if err != nil {
			t.Fatalf("parse generated rule %q: %v", expr, err)
		}
		tick := rule.Next(start, time.UTC)
		if tick.IsZero() {
			t.Fatalf("generated rule %q has no next tick", expr)
		}

		prompt := rapid.SampledFrom([]string{"", "Check status", "Check 2 reports", "Review  daily results"}).Draw(t, "prompt")
		separator := rapid.SampledFrom([]string{" ", ", ", ", Prompt:\t", "\nPrompt: ", "\r\n  pRoMpT:\t"}).Draw(t, "separator")
		timer := rapid.SampledFrom([]string{"60s", "1m30s", "1m 30.5S"}).Draw(t, "duration")
		cronArg := "  " + strings.ReplaceAll(expr, " ", "\t  ") + "  "
		planner := fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","created_at":%q,"tool_calls":[{"name":"schedule","args":{"CronExpression":%q}}]}`+"\n", started, cronArg)
		project := func(description string) proto.BackgroundTask {
			raw := planner + bgRulesStep(1, "RUNNING", started, 1, description, "")
			steps, _ := agytranscript.ParseSteps([]byte(raw), bgRulesTestID)
			tasks := agy.BackgroundAt(steps, bgRulesTestID, "", nil, start)
			if len(tasks.Running()) != 1 || len(tasks.Ended()) != 0 {
				t.Fatalf("project background %q: running=%+v ended=%+v", description, tasks.Running(), tasks.Ended())
			}
			return tasks.Running()[0]
		}

		for _, description := range []string{
			prompt,
			"cRoN: 65 * * JaN MoN" + separator + prompt,
			"CRON: 65 *" + separator + prompt,
			"Cron: @unknown" + separator + prompt,
			"tImEr: " + timer + separator + prompt,
			"Timer: unknown, pRoMpT: " + prompt,
		} {
			task := project(description)
			got := task.Description
			if !agy.HasValidCronDescription(got) || !strings.HasPrefix(got, "Cron: ") {
				t.Fatalf("rewrite %q with %q returned invalid cron description %q", description, expr, got)
			}
			label := webPrompt.FindStringSubmatch(got)
			if prompt == "" && label != nil || prompt != "" && (label == nil || label[1] != prompt) {
				t.Fatalf("Web match %q from %q (input %q), want prompt %q", label, got, description, prompt)
			}
			wake, recurring := cronrule.MonitorWake(task.Description, task.StartedAt, task.ExpiresAt, start, time.UTC)
			if !recurring || !wake.Equal(tick) {
				t.Fatalf("MonitorWake(%q) = (%v, %v), want (%v, true)", got, wake, recurring, tick)
			}
			if second := project(got).Description; second != got {
				t.Fatalf("rewrite of %q changed %q to %q on the second pass", description, got, second)
			}
		}
	})
}
