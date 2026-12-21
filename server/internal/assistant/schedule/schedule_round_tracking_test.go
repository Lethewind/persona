package schedule

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type roundTrackingTestHost struct {
	Host

	mu      sync.Mutex
	runCtx  context.Context
	session proto.Session
	items   []proto.Item
}

func (h *roundTrackingTestHost) RunCtx() context.Context { return h.runCtx }
func (h *roundTrackingTestHost) Store() platform.Store   { return nil }
func (h *roundTrackingTestHost) Logf(string, ...any)     {}
func (h *roundTrackingTestHost) KnownMain(context.Context) (string, bool) {
	return "main-chat", true
}
func (h *roundTrackingTestHost) Device(_ context.Context, id string) (assistantwire.Device, bool) {
	return assistantwire.Device{ID: id, Name: id, Online: true}, true
}
func (h *roundTrackingTestHost) Session(_ context.Context, _, _ string) (proto.Session, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.session, true
}
func (h *roundTrackingTestHost) Call(_ context.Context, _, method string, _ any, out any) error {
	if method != assistantwire.DeviceSessionItems {
		return nil
	}
	h.mu.Lock()
	items := append([]proto.Item(nil), h.items...)
	h.mu.Unlock()
	raw, err := json.Marshal(struct {
		Items []proto.Item `json:"items"`
	}{Items: items})
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}
func (h *roundTrackingTestHost) LastTurnItems(ctx context.Context, machine, sid string) ([]proto.Item, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]proto.Item(nil), h.items...), true
}
func (h *roundTrackingTestHost) WorkEntry([2]string) (db.SessionWork, bool) {
	return db.SessionWork{}, false
}
func (h *roundTrackingTestHost) TransientTriageOn(context.Context) bool { return false }
func (h *roundTrackingTestHost) Broadcast(string, any)                  {}
func (h *roundTrackingTestHost) Event(context.Context, map[string]any)  {}
func (h *roundTrackingTestHost) Publish(context.Context)                {}
func (h *roundTrackingTestHost) PublishSessions(string)                 {}
func (h *roundTrackingTestHost) SnapshotOld()                           {}
func (h *roundTrackingTestHost) DecoratedSession(string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (h *roundTrackingTestHost) QuietRow(proto.Session) func(proto.Session) bool {
	return func(proto.Session) bool { return true }
}

func TestRecoverScheduledDispatchWatchRestoresLiveRoundWithoutGrantBasis(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	task := Task{
		ID:            "fu_restart",
		Title:         "Patrol",
		Prompt:        "Check status.",
		Repeat:        RepeatInterval,
		EveryMinutes:  60,
		Enabled:       true,
		MachineID:     "server",
		SessionID:     "chat-1",
		LastSessionID: "chat-1",
		RunSessionID:  "",
	}
	key := "runkey-after-restart"
	promptText := prompts.MessageSourceText(
		TaskPrompt(Task{ID: task.ID, Title: task.Title, Prompt: task.Prompt, Repeat: RepeatInterval, EveryMinutes: 60, StateRunKey: key},
			now, now, time.UTC, false, false, true),
		TaskMessageSource(task),
	)
	host := &roundTrackingTestHost{
		runCtx: runCtx,
		session: proto.Session{
			MachineID: "server", SessionID: "chat-1", Assistant: true,
			Status: proto.StatusWorking, State: proto.StateWorking,
		},
		items: []proto.Item{
			{ID: "u-1", Seq: 1, TS: now.Add(time.Second), Role: "user", Kind: proto.KindText, Text: promptText},
			{ID: "tu-1", Seq: 2, TS: now.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "c1"},
		},
	}

	c := New(host)
	c.SetTurnPoll(10 * time.Millisecond)
	c.sched.now = func() time.Time { return now.Add(time.Minute) }
	c.sched.Loaded = true
	c.sched.Tasks = []Task{task}
	c.sched.Runs = []ScheduleRun{{
		ID: "run_1", Kind: "followup", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Status: RunOK, MachineID: "server", SessionID: "chat-1",
	}}

	w := DelayedWait{
		ID:    "wait_1",
		Kind:  DelayedScheduledDispatch,
		Claim: "claim_1",
		Dispatch: &ScheduledRunDispatch{
			TaskID:       task.ID,
			Kind:         "followup",
			Title:        task.Title,
			Repeat:       task.Repeat,
			MachineID:    "server",
			SessionID:    "chat-1",
			Due:          now,
			StartedAt:    now,
			RunID:        "run_1",
			RunAt:        now,
			RunMachineID: "server",
			RunSessionID: "chat-1",
			QuietOK:      true,
			StateRunKey:  key,
		},
	}
	if ok := c.recoverScheduledDispatchWatch(t.Context(), w); !ok {
		t.Fatal("recoverScheduledDispatchWatch returned false")
	}

	// Both LiveRound (with empty grant basis) and StateDraft must be restored immediately after restart.
	round, ok := c.LiveRound("server", "chat-1", now.Add(time.Minute))
	if !ok {
		t.Fatal("expected LiveRound to be restored by recoverScheduledDispatchWatch")
	}
	if round.Task != task.ID {
		t.Fatalf("restored round.Task = %q, want %q", round.Task, task.ID)
	}
	if round.basis != "" {
		t.Fatalf("restored round.basis = %q, want empty so task_plan still asks after restart", round.basis)
	}

	// schedule_run_quiet must succeed during the recovered turn.
	if _, err := c.ToolScheduleRunQuiet(t.Context(), "server", "chat-1", json.RawMessage(`{"summary":"all clear"}`)); err != nil {
		t.Fatalf("schedule_run_quiet failed after restart recovery: %v", err)
	}
	// schedule_state_set must succeed during the recovered turn.
	if _, err := c.ToolScheduleStateSet(t.Context(), "server", "chat-1", json.RawMessage(`{"run_key":"`+key+`","text":"cursor-2"}`)); err != nil {
		t.Fatalf("schedule_state_set failed after restart recovery: %v", err)
	}

	// Finish the turn cleanly and confirm the rebuilt watcher clears the restored round.
	host.mu.Lock()
	host.items = append(host.items,
		proto.Item{ID: "tr-1", Seq: 3, TS: now.Add(3 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
		proto.Item{ID: "a-1", Seq: 4, TS: now.Add(4 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "All clear."},
		proto.Item{ID: "end-1", Seq: 5, TS: now.Add(5 * time.Second), Role: "system", Kind: TurnDurationKind, TurnDuration: &proto.TurnDuration{DurationMS: 100}},
	)
	host.session.Status = proto.StatusDone
	host.session.State = proto.StateIdle
	host.mu.Unlock()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, live := c.LiveRound("server", "chat-1", now.Add(2*time.Minute)); !live {
			return
		}
		<-time.After(10 * time.Millisecond)
	}
	t.Fatal("rebuilt watcher did not clear restored LiveRound after turn completion")
}

func TestQuietRoundAndGrantAcceptToolResultMediaAndRejectUserImage(t *testing.T) {
	now := time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC)
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check.", Repeat: RepeatInterval, EveryMinutes: 30}
	promptText := prompts.MessageSourceText(TaskPrompt(task, now, now, time.UTC, false, false, true), TaskMessageSource(task))
	prompt := proto.Item{ID: "u1", Seq: 1, TS: now, Role: "user", Kind: proto.KindText, Text: promptText}
	toolUse := proto.Item{ID: "tu1", Seq: 2, TS: now.Add(time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "c1"}
	toolRes := proto.Item{ID: "tr1", Seq: 3, TS: now.Add(2 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"}
	userToolImg := proto.Item{ID: "ti1", Seq: 3, TS: now.Add(2 * time.Second), Role: "user", Kind: proto.KindImage, ToolUseID: "c1"}
	asstToolImg := proto.Item{ID: "ti2", Seq: 3, TS: now.Add(2 * time.Second), Role: "assistant", Kind: proto.KindImage, ToolUseID: "c1"}
	humanImg := proto.Item{ID: "hi1", Seq: 4, TS: now.Add(3 * time.Second), Role: "user", Kind: proto.KindImage}

	withToolMedia := []proto.Item{prompt, toolUse, toolRes, userToolImg, asstToolImg}
	if _, _, ok := quietRoundSlice(withToolMedia, now, task.Label()); !ok {
		t.Fatal("quietRoundSlice rejected tool-result media")
	}
	if !RoundTurn(withToolMedia, now, task.Label()) {
		t.Fatal("RoundTurn rejected tool-result media")
	}

	withHumanImage := []proto.Item{prompt, toolUse, toolRes, humanImg}
	if _, _, ok := quietRoundSlice(withHumanImage, now, task.Label()); ok {
		t.Fatal("quietRoundSlice accepted a human-uploaded image")
	}
	if RoundTurn(withHumanImage, now, task.Label()) {
		t.Fatal("RoundTurn accepted a human-uploaded image")
	}
}

func TestQuietRunItemsRecognizesWrappedCalls(t *testing.T) {
	now := time.Date(2026, 12, 6, 4, 30, 0, 0, time.UTC)
	task := Task{ID: "patrol", Title: "Patrol", Prompt: "Check.", Repeat: RepeatInterval, EveryMinutes: 30}
	prompt := prompts.MessageSourceText(TaskPrompt(task, now, now, time.UTC, false, false, true), TaskMessageSource(task))
	call := quietRunCall{round: now, label: task.Label()}
	items := []proto.Item{
		{Role: "user", Kind: proto.KindText, TS: now, Text: prompt},
		{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "quiet", ToolName: "mcp__persona__persona_call",
			ToolInput: []byte(`{"name":"schedule_run_quiet","arguments":{"summary":"All clear."}}`)},
		{Role: "user", Kind: proto.KindToolResult, ToolUseID: "quiet", Text: `{"quiet":true,"summary":"All clear."}`},
	}
	if !quietRunItems(items, call) {
		t.Error("a wrapped quiet receipt should keep this run quiet")
	}
	items[1].ToolName, items[1].ToolInput = ScheduleRunQuietTool, nil
	items = append(items,
		proto.Item{Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "notify", ToolName: "persona_tool_call",
			ToolInput: []byte(`{"name":"notify_user","arguments":{}}`)},
		proto.Item{Role: "user", Kind: proto.KindToolResult, ToolUseID: "notify", Text: "sent"},
	)
	if quietRunItems(items, call) {
		t.Error("a wrapped notification should keep the run visible")
	}
}

func TestWatchScheduledRunSurvivesTransientNeedsYouAndToolMedia(t *testing.T) {
	now := time.Now().UTC().Add(-30 * time.Second)
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	task := Task{
		ID:            "fu_blip",
		Title:         "Patrol",
		Prompt:        "Check status.",
		Repeat:        RepeatInterval,
		EveryMinutes:  60,
		Enabled:       true,
		MachineID:     "server",
		SessionID:     "chat-blip",
		LastSessionID: "chat-blip",
	}
	host := &roundTrackingTestHost{
		runCtx: runCtx,
		session: proto.Session{
			MachineID: "server", SessionID: "chat-blip", Assistant: true,
			Status: proto.StatusWorking, State: proto.StateWorking,
		},
	}

	c := New(host)
	c.SetTurnPoll(15 * time.Millisecond)
	c.sched.Loaded = true
	c.sched.Tasks = []Task{task}
	key := c.OpenTaskStateDraft()
	task.StateRunKey = key
	promptText := prompts.MessageSourceText(
		TaskPrompt(task, now, now, time.UTC, false, false, true),
		TaskMessageSource(task),
	)
	run := ScheduleRun{
		ID: "run_blip", Kind: "followup", RefID: task.ID, Title: task.Title,
		Due: now, At: now, Status: RunOK, MachineID: "server", SessionID: "chat-blip",
	}
	c.sched.Runs = []ScheduleRun{run}
	c.NoteRound("server", "chat-blip", task.ID, "", now)

	host.mu.Lock()
	host.items = []proto.Item{
		{ID: "u-1", Seq: 1, TS: now.Add(time.Second), Role: "user", Kind: proto.KindText, Text: promptText},
		{ID: "tu-1", Seq: 2, TS: now.Add(2 * time.Second), Role: "assistant", Kind: proto.KindToolUse, ToolName: "Read", ToolUseID: "c1"},
		{ID: "tr-1", Seq: 3, TS: now.Add(3 * time.Second), Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
		{ID: "ti-1", Seq: 3, TS: now.Add(3 * time.Second), Role: "assistant", Kind: proto.KindImage, ToolUseID: "c1"},
	}
	host.mu.Unlock()

	watched := make(chan struct{})
	go func() {
		defer close(watched)
		c.WatchScheduledRun(run, task, assistantwire.Device{ID: "server", Name: "server", Online: true})
	}()

	// Trigger a brief StatusBlocked/StateNeedsYou blip followed by a StatusDone dip while trailing tool media is newest.
	<-time.After(35 * time.Millisecond)
	host.mu.Lock()
	host.session.Status = proto.StatusBlocked
	host.session.State = proto.StateNeedsYou
	host.mu.Unlock()

	<-time.After(12 * time.Millisecond)
	host.mu.Lock()
	host.session.Status = proto.StatusDone
	host.session.State = proto.StateIdle
	host.mu.Unlock()

	<-time.After(60 * time.Millisecond)
	select {
	case <-watched:
		t.Fatal("WatchScheduledRun exited early during transient StateNeedsYou blip and trailing tool-result image")
	default:
	}

	// Both LiveRound and StateDraft must still be open for schedule_state_set and schedule_run_quiet.
	if _, live := c.LiveRound("server", "chat-blip", time.Now()); !live {
		t.Fatal("LiveRound was cleared during mid-turn blip")
	}
	if _, err := c.ToolScheduleStateSet(t.Context(), "server", "chat-blip", json.RawMessage(`{"run_key":"`+key+`","text":"cursor-saved"}`)); err != nil {
		t.Fatalf("schedule_state_set failed mid-turn: %v", err)
	}

	// Emit the final assistant reply and confirm the watcher commits state and clears the round.
	host.mu.Lock()
	host.items = append(host.items,
		proto.Item{ID: "a-1", Seq: 4, TS: now.Add(10 * time.Second), Role: "assistant", Kind: proto.KindText, Text: "Summary done."},
		proto.Item{ID: "end-1", Seq: 5, TS: now.Add(11 * time.Second), Role: "system", Kind: TurnDurationKind, TurnDuration: &proto.TurnDuration{DurationMS: 100}},
	)
	host.mu.Unlock()

	select {
	case <-watched:
	case <-time.After(3 * time.Second):
		t.Fatal("WatchScheduledRun did not finish after final assistant reply")
	}
	c.sched.Mu.Lock()
	saved := c.sched.Tasks[0].StateNote
	c.sched.Mu.Unlock()
	if saved == nil || saved.Text != "cursor-saved" || saved.Revision != 1 {
		t.Fatalf("StateNote = %+v, want cursor-saved rev 1", saved)
	}
	if _, live := c.LiveRound("server", "chat-blip", time.Now()); live {
		t.Fatal("LiveRound was not cleared after turn completion")
	}
}
