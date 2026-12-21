package schedule

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWatchScheduledRunSlowFirstOutputDoesNotRetryOrCloseState(t *testing.T) {
	for _, tc := range []struct {
		name    string
		history bool
		idle    func(proto.Session) proto.Session
	}{
		{name: "working to idle", idle: func(sess proto.Session) proto.Session { return sess }},
		{name: "needs you", idle: func(sess proto.Session) proto.Session {
			sess.Status, sess.State = proto.StatusBlocked, proto.StateNeedsYou
			return sess
		}},
		{name: "previous run tool results only", history: true, idle: func(sess proto.Session) proto.Session { return sess }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				runCtx, cancel := context.WithCancel(context.Background())
				defer func() { cancel(); synctest.Wait() }()
				now := time.Now().UTC()
				working := proto.Session{MachineID: "mac", SessionID: "chat-slow", Assistant: true,
					Status: proto.StatusWorking, State: proto.StateWorking}
				c, host, base := newTransientHarness(t, "patrol", runCtx, working)
				c.SetTurnPoll(time.Second)
				c.SetTransientRetryPolicy(1, 1, time.Minute, 2*time.Minute, time.Minute, 2*time.Minute)

				task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
					Enabled: true, MachineID: "mac", SessionID: "chat-slow", LastSessionID: "chat-slow"}
				key := c.OpenTaskStateDraft()
				task.StateRunKey = key
				c.sched.Tasks = []Task{task}
				prompt := settlementPrompt(task, key, now)
				var history []proto.Item
				if tc.history {
					history = []proto.Item{
						{ID: "previous-prompt", Role: "user", Kind: proto.KindText, Text: "Previous scheduled run"},
						{ID: "previous-calendar", Role: "assistant", Kind: proto.KindToolUse, ToolName: "calendar_query", ToolUseID: "calendar"},
						{ID: "previous-result", Role: "user", Kind: proto.KindToolResult, ToolUseID: "calendar", Text: "ok"},
						turnDurationItem(),
					}
				}
				items := func(after ...proto.Item) []proto.Item {
					out := append([]proto.Item{}, history...)
					out = append(out, prompt)
					return append(out, after...)
				}
				run := ScheduleRun{ID: "run-slow", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now,
					Status: RunOK, MachineID: "mac", SessionID: "chat-slow"}
				c.sched.Runs = []ScheduleRun{run}
				c.NoteRound("mac", "chat-slow", task.ID, "", now)
				host.setItems(items()...)

				watched := make(chan struct{})
				go func() {
					defer close(watched)
					c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
				}()
				synctest.Wait()
				<-time.After(2 * c.TurnPoll())
				synctest.Wait()

				done := proto.Session{MachineID: "mac", SessionID: "chat-slow", Assistant: true,
					Status: proto.StatusDone, State: proto.StateIdle, LastText: "CI on main passed.", Rev: 1, UpdatedAt: now}
				base.SetSessions("mac", tc.idle(done))
				<-time.After(4*c.TurnPoll() + 2*time.Minute)
				synctest.Wait()
				if sends, _ := host.sendRecords(); len(sends) != 0 {
					t.Fatalf("slow first output caused %d duplicate sends", len(sends))
				}
				c.sched.Mu.Lock()
				got := c.sched.Runs[0]
				currentTask := c.sched.Tasks[0]
				c.sched.Mu.Unlock()
				if got.Status != RunOK || got.Error != "" {
					t.Fatalf("run without terminal evidence settled as %+v", got)
				}
				if got.emptyAnswer || currentTask.EmptyAnswerFails != 0 || !currentTask.EmptyAnswerUntil.IsZero() {
					t.Fatalf("weak evidence counted an empty answer: run=%+v task=%+v", got, currentTask)
				}
				if _, live := c.LiveRound("mac", "chat-slow", time.Now()); !live {
					t.Fatal("the original round was closed before its first output")
				}
				if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-slow", json.RawMessage(`{"run_key":"`+key+`","text":"cursor-current"}`)); err != nil {
					t.Fatalf("the original run lost its state draft: %v", err)
				}
				quietUse := proto.Item{ID: "quiet-use", Role: "assistant", Kind: proto.KindToolUse,
					ToolName: "mcp__persona__" + ScheduleRunQuietTool, ToolUseID: "q1"}
				host.setItems(items(quietUse)...)
				if _, err := c.ToolScheduleRunQuiet(t.Context(), "mac", "chat-slow", json.RawMessage(`{"summary":"CI on main passed"}`)); err != nil {
					t.Fatalf("the original run lost its quiet identity: %v", err)
				}

				quietResult := proto.Item{ID: "quiet-result", Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true,"summary":"CI on main passed"}`}
				host.setItems(items(quietUse, quietResult,
					proto.Item{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: "CI on main passed."}, turnDurationItem())...)
				base.SetSessions("mac", done)
				select {
				case <-watched:
				case <-time.After(10 * c.TurnPoll()):
					t.Fatal("the original run did not settle after its real terminal marker")
				}
				if sends, _ := host.sendRecords(); len(sends) != 0 {
					t.Fatalf("the completed original run was duplicated by %d sends", len(sends))
				}
				c.sched.Mu.Lock()
				note, got := c.sched.Tasks[0].StateNote, c.sched.Runs[0]
				c.sched.Mu.Unlock()
				if note == nil || note.Text != "cursor-current" || note.Revision != 1 {
					t.Fatalf("saved state = %+v, want cursor-current rev 1", note)
				}
				if !got.Quiet || got.Status != RunOK {
					t.Fatalf("the original quiet run was not preserved: %+v", got)
				}
			})
		})
	}
}
