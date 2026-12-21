package schedule

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type stateWatcherHost struct {
	*transientTestHost
	pageMu             sync.Mutex
	customPages        bool
	pageItems          []proto.Item
	injectTurnDuration bool
}

func (h *stateWatcherHost) Call(ctx context.Context, machine, method string, params any, out any) error {
	if method != assistantwire.DeviceSessionItems {
		return h.transientTestHost.Call(ctx, machine, method, params, out)
	}
	h.pageMu.Lock()
	if !h.customPages {
		h.pageMu.Unlock()
		return h.transientTestHost.Call(ctx, machine, method, params, out)
	}
	items := slices.Clone(h.pageItems)
	if p, ok := params.(map[string]any); ok && h.injectTurnDuration {
		if turns, _ := p["turns"].(int); turns == TaskStateTurns {
			h.injectTurnDuration = false
			h.pageItems = append(h.pageItems, proto.Item{ID: "td-1", Role: "system", Kind: TurnDurationKind})
		}
	}
	h.pageMu.Unlock()
	raw, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func (h *stateWatcherHost) setPage(items []proto.Item, armRace bool) {
	h.pageMu.Lock()
	h.customPages = true
	h.pageItems = slices.Clone(items)
	h.injectTurnDuration = armRace
	h.pageMu.Unlock()
	h.setItems(items...)
}

type stateWatcherFixture struct {
	component *Component
	host      *stateWatcherHost
	base      *platformtest.FakeBase
	task      Task
	run       ScheduleRun
	key       string
	sid       string
	prompt    proto.Item
	watched   chan struct{}
}

func newStateWatcherFixture(t *testing.T, runCtx context.Context, task Task) *stateWatcherFixture {
	t.Helper()
	const sid = "chat-background"
	task.MachineID, task.SessionID, task.LastSessionID = "mac", sid, sid
	c, baseHost, base := newTransientHarness(t, task.ID, runCtx)
	host := &stateWatcherHost{transientTestHost: baseHost}
	c.host = host
	c.SetTurnPoll(time.Second)
	c.SetTransientRetryPolicy(1, 1, time.Minute, 2*time.Minute, time.Minute, 2*time.Minute)
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	c.sched.Tasks = []Task{task}
	now := time.Now().UTC()
	run := ScheduleRun{ID: "run-" + task.ID, Kind: "routine", RefID: task.ID, Title: task.Title, Due: now, At: now,
		Status: RunOK, MachineID: "mac", SessionID: sid}
	c.sched.Runs = []ScheduleRun{run}
	c.NoteRound("mac", sid, task.ID, "", now)
	f := &stateWatcherFixture{component: c, host: host, base: base, task: task, run: run, key: key, sid: sid,
		prompt: settlementPrompt(task, key, now), watched: make(chan struct{})}
	go func() {
		defer close(f.watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "mac", Name: "Example computer", Online: true})
	}()
	return f
}

func (f *stateWatcherFixture) stage(ctx context.Context, key, text string) (string, error) {
	return f.component.ToolScheduleStateSet(ctx, "mac", f.sid, stateSetArgs(key, text))
}

func (f *stateWatcherFixture) note() *TaskStateNote {
	f.component.sched.Mu.Lock()
	defer f.component.sched.Mu.Unlock()
	return f.component.sched.Tasks[0].StateNote
}

// #8913: a run's turn ends while a subagent it launched async still runs. Its notice wakes the conversation later;
// the draft stays open until that work has reported back and the conversation is idle again.
func TestTaskStateRunGoesOnAfterItsBackgroundWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: RepeatInterval, EveryMinutes: 120, Enabled: true}
		f := newStateWatcherFixture(t, runCtx, task)
		earlier := Task{ID: "patrol", Repeat: RepeatInterval, StateRunKey: f.component.OpenTaskStateDraft()}
		elsewhere := f.component.OpenTaskStateDraft() // a run in another conversation: its prompt is not here
		idle := proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusDone, State: proto.StateUnread}
		working := proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking}
		items := []proto.Item{
			{ID: "earlier", Role: "user", Kind: proto.KindText, Text: hubRunPrompt(earlier.StateRunKey, "")},
			{ID: "earlier-report", Role: "assistant", Kind: proto.KindText, Text: "New issue #100"},
			f.prompt,
			{ID: "launch", Role: "assistant", Kind: proto.KindToolUse, ToolName: "Agent", ToolUseID: "toolu_a1"},
			{ID: "launched", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_a1",
				Text: "Async agent launched successfully. (This tool result is internal metadata.)\nagentId: a1 (internal ID)"},
		}
		f.host.setItems(items...)
		f.base.SetSessions("mac", working)
		synctest.Wait()
		<-time.After(2 * f.component.TurnPoll())
		synctest.Wait()

		items = append(items, proto.Item{ID: "wait", Role: "assistant", Kind: proto.KindText, Text: "Waiting for the subagent."})
		f.host.setItems(items...)
		f.base.SetSessions("mac", idle)
		<-time.After(20 * f.component.TurnPoll())
		synctest.Wait()
		f.component.sched.Mu.Lock()
		_, open := f.component.sched.StateDrafts[f.key]
		f.component.sched.Mu.Unlock()
		if !open {
			t.Fatal("the run was over while its background work still ran")
		}

		items = append(items,
			proto.Item{ID: "supervision", Role: "user", Kind: proto.KindText, Text: "📋 督办：how far is the patrol?", From: "supervision"}, // i18n-ignore: real supervision fixture
			proto.Item{ID: "answer", Role: "assistant", Kind: proto.KindText, Text: "Still waiting."},
			proto.Item{ID: "peer", Role: "user", Kind: proto.KindText, Text: "the build is green", From: "other"},
			proto.Item{ID: "thanks", Role: "assistant", Kind: proto.KindText, Text: "Noted."},
		)
		f.host.setItems(items...)
		<-time.After(6 * f.component.TurnPoll())
		synctest.Wait()
		items = append(items, proto.Item{ID: "notice", Role: "system", Kind: proto.KindNotice, Wake: true, Text: "subagent finished",
			Task: &proto.TaskNote{Kind: "agent", Status: "completed", TaskID: "a1", ToolUseID: "toolu_a1"}})
		f.host.setItems(items...)
		f.base.SetSessions("mac", working)
		synctest.Wait()

		if _, err := f.stage(t.Context(), earlier.StateRunKey, "stale"); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
			t.Fatalf("an earlier run's key was accepted: %v", err)
		}
		if _, err := f.stage(t.Context(), elsewhere, "elsewhere"); err == nil || !strings.Contains(err.Error(), "current scheduled turn") {
			t.Fatalf("a key from no prompt here was accepted: %v", err)
		}
		if result, err := f.stage(t.Context(), f.key, "last reported #101"); err != nil || !strings.Contains(result, "not yet saved") {
			t.Fatalf("the run's key was refused after its background work woke it: %q, %v", result, err)
		}
		if note := f.note(); note != nil {
			t.Fatal("a run still at work saved its state")
		}

		// The asynchronous subagent notice belongs to this same current run: quiet remains available too, and crossing
		// the retry window must not create a replacement turn before the original process finishes.
		quietUse := proto.Item{ID: "quiet-use", Role: "assistant", Kind: proto.KindToolUse,
			ToolName: "mcp__persona__" + ScheduleRunQuietTool, ToolUseID: "quiet-subagent"}
		f.host.setItems(append(items, quietUse)...)
		if _, err := f.component.ToolScheduleRunQuiet(t.Context(), "mac", f.sid, json.RawMessage(`{"summary":"nothing new"}`)); err != nil {
			t.Fatalf("quiet identity was lost after the subagent notice: %v", err)
		}
		items = append(items, quietUse, proto.Item{ID: "quiet-result", Role: "user", Kind: proto.KindToolResult, ToolUseID: "quiet-subagent", Text: `{"quiet":true,"summary":"nothing new"}`})
		<-time.After(2 * time.Minute)
		synctest.Wait()
		if sends, _ := f.host.sendRecords(); len(sends) != 0 {
			t.Fatalf("subagent continuation caused %d replacement sends", len(sends))
		}

		items = append(items, proto.Item{ID: "report", Role: "assistant", Kind: proto.KindText, Text: "New issue #101"}, turnDurationItem())
		f.host.setItems(items...)
		f.base.SetSessions("mac", idle)
		<-time.After(4 * f.component.TurnPoll())
		synctest.Wait()
		if note := f.note(); note == nil || note.Text != "last reported #101" {
			t.Fatalf("the run's state was not saved: %+v", note)
		}
		f.component.sched.Mu.Lock()
		completed := f.component.sched.Runs[0]
		f.component.sched.Mu.Unlock()
		if !completed.Quiet || completed.Status != RunOK {
			t.Fatalf("the subagent continuation was not recorded as one quiet successful run: %+v", completed)
		}
		if sends, _ := f.host.sendRecords(); len(sends) != 0 {
			t.Fatalf("completed subagent continuation caused %d replacement sends", len(sends))
		}
		if _, err := f.stage(t.Context(), f.key, "late"); err == nil || !strings.Contains(err.Error(), "no longer accepting") {
			t.Fatalf("a run that is over took state: %v", err)
		}
	})
}

// A run that staged its state before its turn ended is saved then, even with background work left running.
func TestTaskStateStagedBeforeTheStopIsSavedAtTheStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		runCtx, cancel := context.WithCancel(context.Background())
		defer func() { cancel(); synctest.Wait() }()
		task := Task{ID: "patrol", Title: "Patrol", Prompt: "Report only new issues", Repeat: RepeatInterval, EveryMinutes: 120, Enabled: true}
		f := newStateWatcherFixture(t, runCtx, task)
		items := []proto.Item{
			f.prompt,
			{ID: "launched", Role: "user", Kind: proto.KindToolResult, ToolUseID: "toolu_b1",
				Text: "Command running in background with ID: b1. Output is being written to: /tmp/b1.output"},
		}
		f.host.setItems(items...)
		f.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusWorking, State: proto.StateWorking})
		synctest.Wait()
		<-time.After(2 * f.component.TurnPoll())
		synctest.Wait()
		if _, err := f.stage(t.Context(), f.key, "cursor 7"); err != nil {
			t.Fatal(err)
		}
		f.host.setItems(append(items, proto.Item{ID: "done", Role: "assistant", Kind: proto.KindText, Text: "Done; the command runs on."}, turnDurationItem())...)
		f.base.SetSessions("mac", proto.Session{MachineID: "mac", SessionID: f.sid, Assistant: true, Status: proto.StatusDone, State: proto.StateUnread})
		<-time.After(4 * f.component.TurnPoll())
		synctest.Wait()
		if note := f.note(); note == nil || note.Text != "cursor 7" {
			t.Fatalf("a run that staged before its stop was not saved at the stop: %+v", note)
		}
	})
}
