//go:build !windows

package agytranscripttest_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

type paneAgyFixture struct {
	t      *testing.T
	agyDir string
	convID string
	rowID  string
	call   func(method string, params, out any) error
}

func newPaneAgyFixture(t *testing.T, convID string) *paneAgyFixture {
	t.Helper()
	home := newAgyFixtureHome(t, "agy")
	dir, agyDir := home.dir, home.agyDir

	sock := filepath.Join(dir, "herdr.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	const paneID = "%agy-bg"
	snapshot := map[string]any{
		"snapshot": map[string]any{
			"workspaces": []any{},
			"tabs":       []any{},
			"panes":      []any{},
			"agents": []any{map[string]any{
				"agent":                   "agy",
				"agent_status":            proto.StatusIdle,
				"pane_id":                 paneID,
				"tab_id":                  "w1:t1",
				"workspace_id":            "w1",
				"cwd":                     dir,
				"terminal_title_stripped": "agy",
				"terminal_title":          "agy",
				"agent_session": map[string]any{
					"kind":   "id",
					"value":  convID,
					"source": "herdr:antigravity_cli",
					"agent":  "agy",
				},
			}},
		},
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				line, err := bufio.NewReader(conn).ReadBytes('\n')
				if err != nil {
					return
				}
				var req struct {
					ID     any    `json:"id"`
					Method string `json:"method"`
				}
				if json.Unmarshal(line, &req) != nil {
					return
				}
				var result any = map[string]any{}
				if req.Method == "session.snapshot" {
					result = snapshot
				}
				b, _ := json.Marshal(map[string]any{"id": req.ID, "result": result})
				_, _ = conn.Write(append(b, '\n'))
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})

	rpc := startNodeRPC(t, nodeRPCOptions{})
	return &paneAgyFixture{t: t, agyDir: agyDir, convID: convID, rowID: "herdr-" + paneID, call: rpc.call}
}

func (f *paneAgyFixture) writeTranscript(lines ...string) {
	f.t.Helper()
	logsDir := filepath.Join(f.agyDir, "brain", f.convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *paneAgyFixture) sessionRow() proto.Session {
	f.t.Helper()
	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	if err := f.call("sessions.list", struct{}{}, &res); err != nil {
		f.t.Fatalf("sessions.list: %v", err)
	}
	for _, s := range res.Sessions {
		if s.PaneID == "%agy-bg" {
			return s
		}
	}
	f.t.Fatalf("pane %%agy-bg not found in sessions.list: %+v", res.Sessions)
	return proto.Session{}
}

func bgStartLine(stepIdx int, convID, status, started string, task int, desc string) string {
	content := fmt.Sprintf("Created At: %s\nTool is running as a background task with task id: %s/task-%d\nTask Description: %s", started, convID, task, desc)
	return fmt.Sprintf(`{"step_index":%d,"type":"GENERIC","status":%q,"created_at":%q,"content":%q}`, stepIdx, status, started, content)
}

func TestAgyBackgroundReconcilesDefaultAPIAndCortexStatuses(t *testing.T) {
	start := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Second)
	ts := func(d time.Duration) string { return start.Add(d).Format(time.RFC3339) }

	t.Run("default_api prefixed tools classify kinds, commands, and reconcile via CORTEX_STEP_STATUS_DONE", func(t *testing.T) {
		const convID = "55555555-1111-4111-8111-111111111101"
		const sub1 = "aaaaaaaa-1111-4111-8111-111111111101"
		f := newPaneAgyFixture(t, convID)
		f.writeTranscript(
			fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","created_at":%q,"tool_calls":[{"name":"default_api:run_command","args":{"CommandLine":"echo ready"}},{"name":"default_api:schedule","args":{"DurationSeconds":3600,"TimerCondition":"any"}},{"name":"default_api:run_workflow"},{"name":"default_api:invoke_subagent"}]}`, ts(0)),
			bgStartLine(1, convID, "CORTEX_STEP_STATUS_RUNNING", ts(0), 1, "Run cmd"),
			bgStartLine(2, convID, "CORTEX_STEP_STATUS_RUNNING", ts(0), 2, "Timer: 1h"),
			bgStartLine(3, convID, "CORTEX_STEP_STATUS_DONE", ts(0), 3, "Workflow done"),
			bgStartLine(4, convID, "CORTEX_STEP_STATUS_RUNNING", ts(0), 4, "Subagent "+sub1),
			fmt.Sprintf(`{"step_index":5,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_DONE","created_at":%q,"tool_calls":[{"name":"default_api:manage_task","args":{"Action":"status","TaskId":"task-1"}},{"name":"default_api:manage_subagents","args":{"Action":"kill","ConversationIds":[%q]}}]}`, ts(time.Minute), sub1),
			fmt.Sprintf(`{"step_index":6,"type":"GENERIC","status":"CORTEX_STEP_STATUS_DONE","created_at":%q,"content":%q}`, ts(time.Minute), fmt.Sprintf("Task: %s/task-1\nStatus: CORTEX_STEP_STATUS_ERROR\n", convID)),
			fmt.Sprintf(`{"step_index":7,"type":"GENERIC","status":"CORTEX_STEP_STATUS_DONE","created_at":%q,"content":"Successfully killed 1 subagent(s)."}`, ts(time.Minute)),
		)
		row := f.sessionRow()
		if len(row.Background) != 1 || row.Background[0].ID != convID+"/task-2" || row.Background[0].Kind != proto.BackgroundTaskKindMonitor {
			t.Fatalf("running = %+v, want only monitor task-2", row.Background)
		}
		ended := map[proto.BackgroundTaskID]proto.BackgroundTask{}
		for _, task := range row.BackgroundEnded() {
			ended[task.ID] = task
		}
		if len(ended) != 3 {
			t.Fatalf("ended = %+v, want 3 ended tasks (task-1 failed, task-3 completed, task-4 killed)", row.BackgroundEnded())
		}
		if t1 := ended[convID+"/task-1"]; t1.Status != proto.BackgroundTaskStatusFailed || t1.Command != "echo ready" {
			t.Fatalf("task-1 = %+v, want failed with command echo ready", t1)
		}
		if t3 := ended[convID+"/task-3"]; t3.Status != proto.BackgroundTaskStatusCompleted || t3.Kind != proto.BackgroundTaskKindWorkflow {
			t.Fatalf("task-3 = %+v, want completed workflow", t3)
		}
		if t4 := ended[convID+"/task-4"]; t4.Status != proto.BackgroundTaskStatusKilled || t4.Kind != proto.BackgroundTaskKindAgent {
			t.Fatalf("task-4 = %+v, want killed agent", t4)
		}
	})

	t.Run("failed PLANNER_RESPONSE does not kill running background tasks", func(t *testing.T) {
		const convID = "55555555-1111-4111-8111-111111111102"
		f := newPaneAgyFixture(t, convID)
		f.writeTranscript(
			fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 60"}}]}`, ts(0)),
			bgStartLine(1, convID, "RUNNING", ts(0), 1, "Long job"),
			fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","error":"upstream timeout","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"task-1"}}]}`, ts(time.Minute)),
			fmt.Sprintf(`{"step_index":3,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_ERROR","created_at":%q,"tool_calls":[{"name":"default_api:manage_task","args":{"Action":"kill","TaskId":"task-1"}}]}`, ts(2*time.Minute)),
			fmt.Sprintf(`{"step_index":4,"type":"PLANNER_RESPONSE","status":"CORTEX_STEP_STATUS_CANCELLED","created_at":%q,"tool_calls":[{"name":"manage_task","args":{"Action":"kill","TaskId":"task-1"}}]}`, ts(3*time.Minute)),
		)
		row := f.sessionRow()
		if len(row.Background) != 1 || row.Background[0].ID != convID+"/task-1" || len(row.BackgroundEnded()) != 0 {
			t.Fatalf("failed planner killed live task-1: running=%+v ended=%+v", row.Background, row.BackgroundEnded())
		}
	})

	t.Run("CORTEX_STEP_TYPE_SYSTEM_MESSAGE finishes tasks and triggers restart reconciliation", func(t *testing.T) {
		const convID = "55555555-1111-4111-8111-111111111103"
		f := newPaneAgyFixture(t, convID)
		f.writeTranscript(
			bgStartLine(0, convID, "RUNNING", ts(0), 1, "Build"),
			bgStartLine(1, convID, "RUNNING", ts(0), 2, "Watcher"),
			fmt.Sprintf(`{"step_index":2,"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","created_at":%q,"content":%q}`, ts(time.Minute),
				fmt.Sprintf(`<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=%s/task-1 priority=MESSAGE_PRIORITY_HIGH content=Task id "%s/task-1" finished with result: ok\n</SYSTEM_MESSAGE>`, ts(time.Minute), convID, convID)),
			fmt.Sprintf(`{"step_index":3,"type":"CORTEX_STEP_TYPE_SYSTEM_MESSAGE","created_at":%q,"content":%q}`, ts(2*time.Minute),
				fmt.Sprintf("<SYSTEM_MESSAGE>\n[Message] timestamp=%s sender=system priority=MESSAGE_PRIORITY_LOW content=[Notice] All your subagents and background tasks have been stopped due to server restart.\n</SYSTEM_MESSAGE>", ts(2*time.Minute))),
		)
		row := f.sessionRow()
		if len(row.Background) != 0 || len(row.BackgroundEnded()) != 2 {
			t.Fatalf("CORTEX_STEP_TYPE_SYSTEM_MESSAGE missed task finish/restart: running=%+v ended=%+v", row.Background, row.BackgroundEnded())
		}
	})

	t.Run("manage_subagents DONE error output does not kill live agent tasks", func(t *testing.T) {
		const convID = "55555555-1111-4111-8111-111111111104"
		const sub1 = "aaaaaaaa-1111-4111-8111-111111111104"
		f := newPaneAgyFixture(t, convID)
		f.writeTranscript(
			fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"invoke_subagent"}]}`, ts(0)),
			bgStartLine(1, convID, "RUNNING", ts(0), 1, "Subagent "+sub1),
			fmt.Sprintf(`{"step_index":2,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"manage_subagents","args":{"Action":"kill","ConversationIds":[%q]}},{"name":"manage_subagents","args":{"Action":"kill_all"}}]}`, ts(time.Minute), sub1),
			fmt.Sprintf(`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Failed to kill subagent %s"}`, ts(time.Minute), sub1),
			fmt.Sprintf(`{"step_index":4,"type":"GENERIC","status":"DONE","created_at":%q,"content":"Error: permission denied"}`, ts(time.Minute)),
		)
		row := f.sessionRow()
		if len(row.Background) != 1 || row.Background[0].ID != convID+"/task-1" || len(row.BackgroundEnded()) != 0 {
			t.Fatalf("DONE error output killed live agent task: running=%+v ended=%+v", row.Background, row.BackgroundEnded())
		}
	})

	t.Run("DONE background step with non-empty error finishes as failed", func(t *testing.T) {
		const convID = "55555555-1111-4111-8111-111111111105"
		f := newPaneAgyFixture(t, convID)
		f.writeTranscript(
			fmt.Sprintf(`{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"tool_calls":[{"name":"run_command","args":{"CommandLine":"false"}}]}`, ts(0)),
			fmt.Sprintf(`{"step_index":1,"type":"GENERIC","status":"CORTEX_STEP_STATUS_DONE","error":"exit status 1","created_at":%q,"updated_at":%q,"content":"Tool is running as a background task with task id: %s/task-1\nTool summary: Fail fast"}`, ts(0), ts(time.Minute), convID),
		)
		row := f.sessionRow()
		ended := row.BackgroundEnded()
		if len(row.Background) != 0 || len(ended) != 1 || ended[0].ID != convID+"/task-1" || ended[0].Status != proto.BackgroundTaskStatusFailed {
			t.Fatalf("errored DONE background task = running:%+v ended:%+v, want 1 failed task", row.Background, ended)
		}
	})
}
