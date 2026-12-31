package node

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Stop presses Escape only while a turn runs or a dialog waits (#10827). On a Claude Code session whose turn is
// positively over while a background command still runs, no Escape goes into the idle box, and the answer says so
// instead of claiming an interruption (#10828); a turn with no background work left returns settled + not_running.
func TestInterruptWithOnlyBackgroundWorkSaysSo(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339)
	started := []string{
		`{"type":"assistant","uuid":"a2","timestamp":"` + now + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"sleep 600","run_in_background":true}}]}}`,
		`{"type":"user","uuid":"u2","timestamp":"` + now + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"Command running in background with ID: b1. Output is being written to: /tmp/tasks/b1.output"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d2","parentUuid":"u2","durationMs":1000}`,
	}
	// The command's notification woke the session, which answered and ended that turn too: nothing runs any more.
	finished := []string{
		`{"type":"user","uuid":"u3","timestamp":"` + now + `","message":{"role":"user","content":"<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n<summary>Background command \"sleep\" completed (exit code 0)</summary>\n</task-notification>"}}`,
		`{"type":"assistant","uuid":"a3","parentUuid":"u3","timestamp":"` + now + `","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
		`{"type":"system","subtype":"turn_duration","uuid":"d3","parentUuid":"a3","durationMs":1000}`,
	}
	t.Run("session list after a large result and final report", func(t *testing.T) {
		n, f, home := herdrNode(t)
		notice := strings.Replace(finished[0], "</task-notification>", "<result>"+strings.Repeat("x", 600<<10)+"</result></task-notification>", 1)
		rows := append(started, notice,
			`{"type":"assistant","uuid":"r1","parentUuid":"u3","message":{"role":"assistant","content":[{"type":"tool_use","id":"report","name":"Report","input":{}}]}}`,
			`{"type":"user","uuid":"r2","parentUuid":"r1","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"report","content":"Reported"}]}}`,
			strings.Replace(finished[1], "u3", "r2", 1), finished[2])
		writeTranscript(t, home, "/tmp/m", sidA, time.Now(), rows...)
		seedAgents(t, n, f, claudeAgent(sidA, proto.StatusDone, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
		s := sessionRow(t, n, sidA)
		wantIDs(t, "running", s.Background)
		wantIDs(t, "ended", s.BackgroundEnded(), "b1")
		if s.Status != proto.StatusDone || s.BackgroundWaiting {
			t.Fatalf("status %s, waiting %v", s.Status, s.BackgroundWaiting)
		}
	})
	for _, tc := range []struct {
		name    string
		status  string
		lines   []string
		wantEsc bool
		refused bool
	}{
		{"turn over, the command still runs", proto.StatusIdle, started, false, true},
		{"turn over and done, the command still runs", proto.StatusDone, started, false, true},
		{"working, with the command in the background", proto.StatusWorking, started, true, false},
		{"waiting on the user", proto.StatusBlocked, started, true, false},
		{"turn over, nothing in the background", proto.StatusIdle, nil, false, false},
		{"turn over, the command has finished", proto.StatusIdle, append(append([]string{}, started...), finished...), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, f, home := herdrNode(t)
			seedAgents(t, n, f, claudeAgent(sidA, tc.status, "w1:p1", "w1:t1", "w1", "/tmp/m", ""))
			writeTranscript(t, home, "/tmp/m", sidA, time.Now(), append(finishedTurn("/tmp/m"), tc.lines...)...)
			f.reset()
			res, err := request(t, n, "session.interrupt", map[string]any{"session_id": sidA})
			keys := f.trace("pane.send_keys", "pane.send_input")
			if tc.wantEsc {
				if len(keys) != 1 || !strings.Contains(keys[0], "esc") {
					t.Fatalf("keys %q: want Escape", keys)
				}
			} else if len(keys) != 0 {
				t.Fatalf("keys %q: idle/done turn must not receive Escape", keys)
			}
			if !tc.refused {
				if err != nil {
					t.Fatalf("err = %v, want the stop taken", err)
				}
				if !tc.wantEsc && (res["settled"] != true || res["not_running"] != true) {
					t.Fatalf("res = %v, want settled and not_running", res)
				}
				return
			}
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeTurnOverBackground {
				t.Fatalf("err = %v, want %s", err, proto.CodeTurnOverBackground)
			}
		})
	}
}

func backgroundTaskIDs(tasks []proto.BackgroundTask) []proto.BackgroundTaskID {
	var out []proto.BackgroundTaskID
	for _, t := range tasks {
		out = append(out, t.ID)
	}
	return out
}

func wantIDs(t *testing.T, what string, tasks []proto.BackgroundTask, want ...proto.BackgroundTaskID) {
	t.Helper()
	got := backgroundTaskIDs(tasks)
	if len(got) != len(want) {
		t.Fatalf("%s: %v, want %v", what, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s: %v, want %v", what, got, want)
		}
	}
}
