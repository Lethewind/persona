package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// stateCommitStore records task writes in their persistence order. Embedding the interface keeps this fixture on the
// ordinary PutSetting path rather than MemStore's optional CAS extension.
type stateCommitStore struct {
	platform.Store
	mu        sync.Mutex
	failState bool
	events    []string
	attempts  int
}

func (s *stateCommitStore) PutSetting(ctx context.Context, key string, value any) error {
	if key != TasksKey {
		return s.Store.PutSetting(ctx, key, value)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var tasks []Task
	if err := json.Unmarshal(raw, &tasks); err != nil {
		return err
	}
	hasState := slices.ContainsFunc(tasks, func(task Task) bool {
		return task.StateNote != nil && task.StateNote.Text == "cursor-commit-order"
	})
	s.mu.Lock()
	if hasState {
		s.attempts++
	}
	fail := s.failState && hasState
	s.mu.Unlock()
	if fail {
		return errors.New("injected saved-state write failure")
	}
	if err := s.Store.PutSetting(ctx, key, value); err != nil {
		return err
	}
	event := "tasks"
	if hasState {
		event = "state"
	} else if slices.ContainsFunc(tasks, func(task Task) bool { return task.LastStatus == RunFailed }) {
		event = "failed"
	}
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
	return nil
}

func (s *stateCommitStore) setFailState(fail bool) {
	s.mu.Lock()
	s.failState = fail
	s.events = nil
	s.attempts = 0
	s.mu.Unlock()
}

func (s *stateCommitStore) snapshot() (events []string, attempts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events), s.attempts
}

func TestWatchScheduledRunStateSaveOrdering(t *testing.T) {
	for _, failure := range []bool{false, true} {
		name := "saved state precedes success"
		if failure {
			name = "save failure is unknown without retry"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now().UTC()
			working := proto.Session{MachineID: "mac", SessionID: "chat-state", Assistant: true,
				Status: proto.StatusWorking, State: proto.StateWorking}
			c, host, base := newTransientHarness(t, "patrol", t.Context(), working)
			store := &stateCommitStore{Store: &platformtest.MemStore{}}
			base.SetStore(store)
			c.SetTurnPoll(5 * time.Millisecond)
			c.SetTransientRetryPolicy(1, 1, 5*time.Millisecond, 10*time.Millisecond, 5*time.Millisecond, 10*time.Millisecond)

			task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check status.", Repeat: RepeatInterval, EveryMinutes: 30,
				Enabled: true, MachineID: "mac", SessionID: "chat-state", LastSessionID: "chat-state"}
			key := c.OpenTaskStateDraft()
			task.StateRunKey = key
			c.sched.Tasks = []Task{task}
			prompt := settlementPrompt(task, key, now)
			run := ScheduleRun{ID: "run-state", Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now,
				Status: RunOK, MachineID: "mac", SessionID: "chat-state"}
			c.sched.Runs = []ScheduleRun{run}
			c.NoteRound("mac", "chat-state", task.ID, "", now)

			quietUse := proto.Item{ID: "quiet-use", Role: "assistant", Kind: proto.KindToolUse,
				ToolName: "mcp__persona__" + ScheduleRunQuietTool, ToolUseID: "q1"}
			quietResult := proto.Item{ID: "quiet-result", Role: "user", Kind: proto.KindToolResult, ToolUseID: "q1", Text: `{"quiet":true,"summary":"CI on main passed"}`}
			host.setItems(prompt, quietUse)
			if _, err := c.ToolScheduleRunQuiet(t.Context(), "mac", "chat-state", json.RawMessage(`{"summary":"CI on main passed"}`)); err != nil {
				t.Fatal(err)
			}
			if _, err := c.ToolScheduleStateSet(t.Context(), "mac", "chat-state", json.RawMessage(`{"run_key":"`+key+`","text":"cursor-commit-order"}`)); err != nil {
				t.Fatal(err)
			}
			store.setFailState(failure)

			watched := make(chan struct{})
			go func() {
				defer close(watched)
				c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
			}()
			<-time.After(2 * c.TurnPoll())
			host.setItems(prompt, quietUse, quietResult,
				proto.Item{ID: "reply", Role: "assistant", Kind: proto.KindText, Text: "CI on main passed."}, turnDurationItem())
			base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: "chat-state", Assistant: true,
				Status: proto.StatusDone, State: proto.StateIdle, LastText: "CI on main passed.", Rev: 1, UpdatedAt: now})
			select {
			case <-watched:
			case <-time.After(3 * time.Second):
				t.Fatal("state-bearing watcher did not settle")
			}
			if _, attempts := store.snapshot(); attempts == 0 {
				t.Fatal("watcher never attempted the Saved-state commit")
			}

			c.sched.Mu.Lock()
			note := c.sched.Tasks[0].StateNote
			got := c.sched.Runs[0]
			c.sched.Mu.Unlock()
			if failure {
				if writes, _ := store.snapshot(); slices.Contains(writes, "tasks") {
					t.Fatalf("a failed state commit was followed by success-path writes %v", writes)
				}
				if got.Status != RunFailed || got.Quiet || note != nil {
					t.Fatalf("failed state commit became success: run=%+v state=%+v", got, note)
				}
				store.setFailState(false)
				<-time.After(30 * time.Millisecond)
				if writes, _ := store.snapshot(); len(writes) != 0 {
					t.Fatalf("state store recovery caused an automatic rewrite: %v", writes)
				}
				if sends, _ := host.sendRecords(); len(sends) != 0 {
					t.Fatalf("state store recovery caused %d replacement sends", len(sends))
				}
				return
			}
			if writes, _ := store.snapshot(); len(writes) < 2 || writes[0] != "state" {
				t.Fatalf("success was not written after Saved state: %v", writes)
			}
			if note == nil || note.Text != "cursor-commit-order" || !got.Quiet || got.Status != RunOK {
				t.Fatalf("verified state save did not precede quiet success: run=%+v state=%+v", got, note)
			}
		})
	}
}
