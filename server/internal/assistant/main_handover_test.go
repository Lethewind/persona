//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// handoverFixture is a supervised task of the main conversation conv1 waiting for review, a task conv1 handed to the
// leader lead1, a side conversation's task, and a closed task of conv1.
func handoverFixture(t *testing.T) (s *Service, f *fakeHub, todo, led, side, closed Todo) {
	t.Helper()
	s, f, todo = newSupervisedService(t)
	ctx := context.Background()
	f.judge = `{"verdict":"done","reason":"PR 已合并"}`
	agentTurn(s, f, proto.StatusWorking, "", 0)
	agentTurn(s, f, proto.StatusDone, "修好了，提了 PR", 0)
	waitFor(t, "the review state", func() bool { return todoNow(s, todo.ID).Supervision.State == todobook.ReviewPending })
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	mk := func(title, origin, supervisor string) Todo {
		x, err := s.newTodo(ctx, title, "", origin, "", true)
		if err != nil {
			t.Fatal(err)
		}
		if supervisor != "" {
			s.superviseTodo(ctx, x.ID, supervisor, []string{"做完"}, 30)
		}
		return todoNow(s, x.ID)
	}
	led = mk("交给 leader 的", "conv1", "lead1")
	side = mk("旁路对话的", "side1", "side1")
	closed = mk("关掉的", "conv1", "conv1")
	done := true
	if _, err := s.editTodo(ctx, closed.ID, db.TodoEdit{Done: &done}); err != nil {
		t.Fatal(err)
	}
	return s, f, todoNow(s, todo.ID), led, side, todoNow(s, closed.ID)
}

// Putting the main conversation away and starting the next one hands its open tasks over (#4866): the supervisor and
// the origin move together, the ledger is kept, a task waiting for review is told to the new conversation, and its card
// goes there. A leader keeps its task (only where the task's receipts go moves); another conversation's task and a
// closed one stay as they are. The new main conversation is no outsider to the task's agent any more.
func TestNewMainConversationTakesOverOpenTasks(t *testing.T) {
	s, f, todo, led, side, closed := handoverFixture(t)
	ctx := context.Background()
	before := *todo.Supervision
	// The former main can already have been told this very review.
	s.sendDigest(ctx)
	waitFor(t, "the review told to the former main", func() bool { return reviewsTold(f, "conv1", todo.ID) == 1 })
	if old, _, err := s.mainConversation().Renew(ctx, false, "conv1"); err != nil || old != "conv1" {
		t.Fatalf("new main: %q %v", old, err)
	}
	first := time.Now()
	sess, err := s.start(ctx, StartParams{Main: true, Text: "First message"})
	if err != nil || sess.SessionID == "" || s.settings(ctx).Main != sess.SessionID {
		t.Fatalf("started: %+v %v", sess, err)
	}
	next := sess.SessionID
	// The review may go into the relay queue before the node lists the newly started session.
	s.sendDigest(ctx)
	f.mu.Lock()
	f.known[next] = true
	f.mu.Unlock()
	listed := []proto.Session{{SessionID: next, MachineID: "server", Assistant: true, Status: proto.StatusIdle}}
	f.setSessions("server", listed...)
	s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: listed})

	got := todoNow(s, todo.ID)
	if got.Origin != next || got.Supervision == nil || got.Supervision.Supervisor != next {
		t.Fatalf("not handed over: origin %q, supervision %+v", got.Origin, got.Supervision)
	}
	v := got.Supervision
	if v.State != todobook.ReviewPending || v.Round != before.Round || strings.Join(v.DoneWhen, "|") != strings.Join(before.DoneWhen, "|") || got.DoneAt != nil {
		t.Fatalf("the ledger changed: %+v (was %+v)", v, before)
	}
	requireMainHandoverCard(t, s, next, todo.ID, first)
	waitFor(t, "the review told to the new main conversation", func() bool {
		return reviewsTold(f, next, todo.ID) == 1
	})

	if _, valid := s.digestEntry(ctx, superviseSignal{Todo: todo.ID, Kind: supervisequeue.SigReview, Recipient: "conv1"}, s.webBase(ctx)); valid {
		t.Fatal("the former review recipient still admitted a delivery after the handover")
	}

	if l := todoNow(s, led.ID); l.Origin != next || l.Supervision.Supervisor != "lead1" {
		t.Fatalf("the leader's task: origin %q, supervisor %q", l.Origin, l.Supervision.Supervisor)
	}
	if n := strings.Count(feedKinds(s, next), feedTask); n != 1 {
		t.Fatalf("%d cards in the new conversation (only the task it supervises now has one)", n)
	}
	if x := todoNow(s, side.ID); x.Origin != "side1" || x.Supervision.Supervisor != "side1" {
		t.Fatalf("a side conversation's task moved: origin %q, supervisor %q", x.Origin, x.Supervision.Supervisor)
	}
	if c := todoNow(s, closed.ID); c.Origin != "conv1" || c.Supervision.Supervisor != "conv1" {
		t.Fatalf("a closed task moved: origin %q, supervisor %q", c.Origin, c.Supervision.Supervisor)
	}

	// Its agent is the new main conversation's now: a reply goes as the supervisor's, not as a side conversation, and
	// agent_supervise may change its criteria.
	agent := proto.Session{SessionID: "s1", MachineID: "box"}
	if _, elsewhere, err := s.supervisedElsewhere(ctx, next, Device{ID: "box"}, agent); err != nil || elsewhere {
		t.Fatalf("supervised elsewhere: %v %v", elsewhere, err)
	}
	if err := othersTask(agent, got, next); err != nil {
		t.Fatal(err)
	}
	if err := othersTask(agent, got, "conv1"); err == nil {
		t.Fatal("the archived conversation still holds the task")
	}
}

// A switch made before tasks moved with the main conversation (or one cut short) is finished by the supervision loop's
// pass: what a former main conversation still holds goes to the main one, once.
func TestFormerMainConversationTasksHandedOverByThePass(t *testing.T) {
	s, f, todo, led, side, _ := handoverFixture(t)
	ctx := context.Background()
	f.known["conv2"] = true
	f.setSessions("server", proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) {
		v.Main = "conv2"
		v.Former = []FormerMain{{MachineID: "server", SessionID: "conv1", Until: time.Now().UTC()}}
	})
	if x := todoNow(s, todo.ID); x.Supervision.Supervisor != "conv1" {
		t.Fatalf("moved before the pass: %q", x.Supervision.Supervisor)
	}
	s.handOverFormerMainTasks(ctx)
	if x := todoNow(s, todo.ID); x.Origin != "conv2" || x.Supervision.Supervisor != "conv2" || x.Supervision.State != todobook.ReviewPending {
		t.Fatalf("after the pass: origin %q, supervision %+v", x.Origin, x.Supervision)
	}
	if l := todoNow(s, led.ID); l.Origin != "conv2" || l.Supervision.Supervisor != "lead1" {
		t.Fatalf("the leader's task: origin %q, supervisor %q", l.Origin, l.Supervision.Supervisor)
	}
	if x := todoNow(s, side.ID); x.Origin != "side1" {
		t.Fatalf("a side conversation's task moved: %q", x.Origin)
	}
	cards := strings.Count(feedKinds(s, "conv2"), feedTask)
	if n := s.handOverMainTasks(ctx, "conv1", "conv2"); n != 0 {
		t.Fatalf("a second pass moved %d", n)
	}
	s.handOverFormerMainTasks(ctx)
	if again := strings.Count(feedKinds(s, "conv2"), feedTask); again != cards {
		t.Fatalf("cards %d → %d on a second pass", cards, again)
	}
	// A task already moved by hand ("Move to…": its supervisor and card are the main conversation's) only has its origin
	// moved: no second card.
	moved, err := s.newTodo(ctx, "已经手动转过的", "", "conv1", "", true)
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, moved.ID, "conv2", []string{"做完"}, 30)
	s.taskCard(ctx, "conv2", moved.ID, wakeActive)
	cards = strings.Count(feedKinds(s, "conv2"), feedTask)
	s.handOverFormerMainTasks(ctx)
	if x := todoNow(s, moved.ID); x.Origin != "conv2" || x.Supervision.Supervisor != "conv2" || strings.Count(feedKinds(s, "conv2"), feedTask) != cards {
		t.Fatalf("a task moved by hand: origin %q, supervisor %q, cards %d → %d", x.Origin, x.Supervision.Supervisor, cards,
			strings.Count(feedKinds(s, "conv2"), feedTask))
	}
	// A former main conversation that is a leader now keeps what it supervises.
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1", "conv0"} })
	kept, err := s.newTodo(ctx, "leader 自己的", "", "conv0", "", true)
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, kept.ID, "conv0", []string{"做完"}, 30)
	if n := s.handOverMainTasks(ctx, "conv0", "conv2"); n != 0 || todoNow(s, kept.ID).Supervision.Supervisor != "conv0" {
		t.Fatalf("a leader's own task moved (%d)", n)
	}
}

// Settings making another conversation the main one hand the open tasks of the one before over too.
func TestSettingsMainSwitchHandsOverTasks(t *testing.T) {
	s, f, todo, _, _, _ := handoverFixture(t)
	f.known["conv2"] = true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	body, _ := json.Marshal(map[string]any{"main": "conv2"})
	w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", string(body))
	if w.Code != 200 || view.Main != "conv2" {
		t.Fatalf("PUT main: %d %s", w.Code, w.Body.String())
	}
	if x := todoNow(s, todo.ID); x.Origin != "conv2" || x.Supervision.Supervisor != "conv2" {
		t.Fatalf("after the switch: origin %q, supervisor %q", x.Origin, x.Supervision.Supervisor)
	}
}

// A main switch moves the task ledger to the new main conversation. New digests go there, while an existing background
// supervisor may still finish work already delegated to it (#5732).
func TestMainTaskHandoverKeepsMainSupervision(t *testing.T) {
	s, f, todo, led, _, _ := handoverFixture(t)
	ctx := context.Background()
	s.noBackground = false
	f.known["conv2"], f.known["bg1"] = true, true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "bg1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	setSettings(t, s, func(v *Settings) {
		v.BackgroundSupervisor = "bg1"
		v.BackgroundSupervisorMachineID = "server"
	})
	w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", `{"main":"conv2"}`)
	if w.Code != 200 || view.Main != "conv2" {
		t.Fatalf("PUT main: %d %s", w.Code, w.Body.String())
	}
	got := todoNow(s, todo.ID)
	if got.Origin != "conv2" || got.Supervision.Supervisor != "conv2" || got.Supervision.State != todobook.ReviewPending {
		t.Fatalf("task after the switch: origin %q, supervision %+v", got.Origin, got.Supervision)
	}
	if wake := taskCardWake(s, "conv2", todo.ID); wake != wakeActive {
		t.Fatalf("the transferred task's card wake = %q", wake)
	}
	if to := s.digestTo(ctx, s.settings(ctx), superviseSignal{Todo: todo.ID, Kind: supervisequeue.SigReview}); to != "conv2" {
		t.Fatalf("review routed to %q", to)
	}
	if to := s.digestTo(ctx, s.settings(ctx), superviseSignal{Todo: led.ID, Kind: supervisequeue.SigReview}); to != "lead1" {
		t.Fatalf("the leader's review routed to %q", to)
	}
	waitFor(t, "the transferred task's review sent to the new main conversation", func() bool {
		return strings.Contains(strings.Join(f.noticesTo("conv2"), "\n"), todo.ID)
	})
	// Closeout is a legacy exception only after an old notice actually reached the background conversation.
	tellLegacyBackground(t, s, f, todo.ID, "bg1")
	agent := proto.Session{SessionID: "s1", MachineID: "box"}
	if _, elsewhere, err := s.supervisedElsewhere(ctx, "bg1", Device{ID: "box"}, agent); err != nil || elsewhere {
		t.Fatalf("the background supervisor lost its agent: elsewhere %v, %v", elsewhere, err)
	}
	if res, err := runJSON(t, s, "bg1", "task_review", map[string]any{
		"todo_id": todo.ID, "verdict": "accepted", "note": "Verified after the main conversation changed",
		"checks": completeReviewChecks(todoNow(s, todo.ID)),
	}); err != nil || !strings.Contains(res, "accepted and closed") {
		t.Fatalf("background acceptance: %s %v", res, err)
	}
	got = todoNow(s, todo.ID)
	if got.DoneAt == nil || got.Supervision.State != todobook.ReviewAccepted || got.Origin != "conv2" || got.Supervision.Supervisor != "conv2" {
		t.Fatalf("accepted task: %+v, supervision %+v", got, got.Supervision)
	}
}

func TestMainStateAcrossRecoveryAndEmptyStart(t *testing.T) {
	ctx, f := t.Context(), newFakeHub().withMachine()
	s := newTestService(t, f)
	now := time.Now().UTC()
	row := idleRotationFixture(t, s, f, now)
	row.Workflows = []proto.Workflow{{RunID: "live", Name: "Analyze samples", Phase: "compare", Running: true, Status: proto.WorkflowRunning, StartedAt: now}}
	f.setSessions("server", row)
	putTodo(s, Todo{ID: "concern", Kind: db.KindConcern, Origin: "conv1", Title: "Is the sample complete?", UpdatedAt: now})
	setTasks(s, schedule.Task{ID: "reminder", Title: "Check the samples", SessionID: "conv1", MachineID: "server", Repeat: schedule.RepeatOnce, Enabled: true, At: now.Add(time.Hour)})
	p := ContextParams{SessionID: "conv1", MachineID: "server", RecoveryID: "checkpoint", RecoveryOnly: true}
	data := s.compactRecoverySource(ctx, p)
	for _, want := range []string{"Check the samples", "[today] compare - Analyze samples", "[open concern] Is the sample complete?"} {
		mainHandoffCheck(t, strings.Contains(data.MainState, want), "missing %q: %q", want, data.MainState)
	}
	reads := make(chan string, 8)
	for range cap(reads) {
		go func() { reads <- (mainChatHost{s}).RollingState(ctx, "server", "conv1") }()
	}
	for range cap(reads) {
		mainHandoffCheck(t, <-reads == data.MainState, "concurrent handoff differed from recovery")
	}
	mustDo(t, s.guestSet(ctx, "server", "conv1", []string{"example"}))
	mainHandoffCheck(t, (mainChatHost{s}).RollingState(ctx, "server", "conv1") == "", "guest received main state")
	mustDo(t, s.guestDrop(ctx, "conv1"))
	prepareRecovery(t, s, "server", "conv1", data)
	recovery := s.compactRecoveryContext(ctx, p).Recovery
	c := s.mainConversation()
	_, _, err := c.Renew(ctx, true, "conv1")
	mustDo(t, err)
	sess, err := c.Start(ctx, StartParams{})
	mustDo(t, err)
	first := c.FirstMessage(ctx, sess.SessionID, "", "Continue")
	for name, got := range map[string]string{"recovery": recovery, "first message": first} {
		mainHandoffCheck(t, strings.Count(got, data.MainState) == 1 && strings.Count(got, "Check the samples") == 1, "%s missing scoped follow-up: %s", name, got)
	}
	mainHandoffCheck(t, c.FirstMessage(ctx, sess.SessionID, "", "Again") == "Again", "replayed handoff")
}

func requireFollowup(t *testing.T, s *Service, id, session, machine string) {
	t.Helper()
	got, ok := taskByID(s, id)
	mainHandoffCheck(t, ok && got.SessionID == session && (machine == "" || got.MachineID == machine), "%s follow-up: got %+v, want session %q, machine %q", id, got, session, machine)
}

func TestNewMainConversationHandsOverScheduledFollowups(t *testing.T) {
	f := newFakeHub().withMachine()
	f.setSessions("box")
	f.known["conv1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s := newTestService(t, f)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) {
		v.MachineID, v.Main, v.MainMachineID = "server", "conv1", "server"
		v.Leaders = []string{"lead1"}
	})
	now := time.Now().UTC()
	setTasks(s,
		schedule.Task{ID: "fu_pending", Title: "Check deploy", Prompt: "check", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"},
		schedule.Task{ID: "fu_done", Title: "Old follow-up", Prompt: "old", Repeat: schedule.RepeatOnce, At: now.Add(-time.Hour), Enabled: false, LastRun: now.Add(-time.Minute), MachineID: "server", SessionID: "conv1"},
		schedule.Task{ID: "fu_quiet", Title: "Quiet follow-up", Prompt: "quiet", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, Push: schedule.PushAsked, MachineID: "server", SessionID: "conv1"},
		schedule.Task{ID: "fu_repeat", Title: "Legacy patrol", Prompt: "patrol", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: now.Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"},
		schedule.Task{ID: "fu_side", Title: "Side follow-up", Prompt: "side", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "side1"},
		schedule.Task{ID: "fu_leader", Title: "Leader follow-up", Prompt: "lead", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "lead1"},
	)

	if old, _, err := s.mainConversation().Renew(ctx, false, "conv1"); err != nil || old != "conv1" {
		t.Fatalf("newMain: %q %v", old, err)
	}
	// Simulate migrating the new main conversation to another machine/engine before starting it.
	f.setHello(func(h *Hello) { h.Assistant.MachineID = "box" })
	setSettings(t, s, func(v *Settings) { v.MachineID = "box" })
	sess, err := s.start(ctx, StartParams{Main: true})
	mainHandoffCheck(t, err == nil && sess.SessionID != "" && sess.MachineID == "box", "start new main: %+v %v", sess, err)
	next := sess.SessionID
	f.mu.Lock()
	f.known[next] = true
	f.mu.Unlock()
	f.setSessions("box", proto.Session{SessionID: next, MachineID: "box", Assistant: true, Status: proto.StatusIdle})

	requireFollowup(t, s, "fu_pending", next, "box")
	if ran, err := runNow(t, s, "fu_pending"); err != nil || ran.SessionID != next || ran.MachineID != "box" {
		t.Fatalf("fu_pending ran in (%q, %q) err=%v, want (%q, %q)", ran.MachineID, ran.SessionID, err, "box", next)
	}
	requireFollowup(t, s, "fu_done", "conv1", "server")
	requireFollowup(t, s, "fu_quiet", "", "")
	requireFollowup(t, s, "fu_repeat", "", "")
	requireFollowup(t, s, "fu_side", "side1", "")
	requireFollowup(t, s, "fu_leader", "lead1", "")
}

func TestClearMainHandsOverScheduledFollowupsOnNextStart(t *testing.T) {
	s, _, todo, _, _, _ := handoverFixture(t)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "server" })
	setTasks(s, schedule.Task{ID: "fu_clear", Title: "After clear", Prompt: "check", Repeat: schedule.RepeatOnce, At: time.Now().UTC().Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"})

	old, err := s.mainConversation().Clear(ctx, "conv1")
	mainHandoffCheck(t, err == nil && old == "conv1", "clearMain: %q %v", old, err)
	sess, err := s.start(ctx, StartParams{Main: true})
	mainHandoffCheck(t, err == nil && sess.SessionID != "", "start after clear: %+v %v", sess, err)
	first := time.Now()
	if err := s.call(ctx, sess.MachineID, DeviceAssistantSend, map[string]any{"session_id": sess.SessionID, "text": "First message"}, nil); err != nil {
		t.Fatal(err)
	}
	requireMainHandoverCard(t, s, sess.SessionID, todo.ID, first)
	requireFollowup(t, s, "fu_clear", sess.SessionID, sess.MachineID)
}

func requireMainHandoverCard(t *testing.T, s *Service, conversation, todo string, first time.Time) {
	t.Helper()
	items, err := s.rawFeed(t.Context(), conversation, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Kind == feedTask && item.Ref == todo {
			var body taskCardBody
			if err := json.Unmarshal(item.Body, &body); err != nil || body.Reason != "handover" || body.Wake != wakeActive || item.At.UnixMilli() >= first.UnixMilli() {
				t.Fatalf("handover at %s before %s, body %s, error %v", item.At, first, item.Body, err)
			}
			return
		}
	}
	t.Fatalf("missing handover card for %s in %s: %v", todo, conversation, items)
}

func TestRunTaskDoesNotResurrectArchivedFormerMainBeforeNewMainStarts(t *testing.T) {
	f := newFakeHub().withMachine()
	f.known["conv1"] = true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s := newTestService(t, f)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "server" })
	setTasks(s, schedule.Task{ID: "fu_gap", Title: "Due during gap", Prompt: "check", Repeat: schedule.RepeatOnce, At: time.Now().UTC().Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"})

	if old, _, err := s.mainConversation().Renew(ctx, false, "conv1"); err != nil || old != "conv1" {
		t.Fatalf("newMain: %q %v", old, err)
	}
	ran, err := runNow(t, s, "fu_gap")
	if err != nil {
		t.Fatalf("runNow during gap: %v", err)
	}
	if ran.SessionID == "conv1" {
		t.Fatalf("follow-up resurrected archived former main conversation %q", ran.SessionID)
	}
}

func TestSettingsMainSwitchAndFormerPassHandOverScheduledFollowups(t *testing.T) {
	f := newFakeHub().withMachine()
	f.known["conv1"], f.known["conv2"] = true, true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s := newTestService(t, f)
	ctx := context.Background()
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MainMachineID = "conv1", "server"
		v.Leaders = []string{"conv0"}
	})
	setTasks(s,
		schedule.Task{ID: "fu_put", Title: "Settings switch", Prompt: "check", Repeat: schedule.RepeatOnce, At: time.Now().UTC().Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"},
		schedule.Task{ID: "fu_former", Title: "Former pass", Prompt: "check", Repeat: schedule.RepeatOnce, At: time.Now().UTC().Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv_old"},
		schedule.Task{ID: "fu_leader_former", Title: "Leader former", Prompt: "check", Repeat: schedule.RepeatOnce, At: time.Now().UTC().Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv0"},
	)

	w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", `{"main":"conv2"}`)
	mainHandoffCheck(t, w.Code == 200 && view.Main == "conv2", "PUT main: %d %s", w.Code, w.Body.String())
	requireFollowup(t, s, "fu_put", "conv2", "")

	setSettings(t, s, func(v *Settings) {
		v.Former = []FormerMain{
			{MachineID: "server", SessionID: "conv_old", Until: time.Now().UTC()},
			{MachineID: "server", SessionID: "conv0", Until: time.Now().UTC()},
		}
	})
	s.handOverFormerMainTasks(ctx)
	requireFollowup(t, s, "fu_former", "conv2", "")
	requireFollowup(t, s, "fu_leader_former", "conv0", "")
}

func TestMainHandoverResolvesTargetMachineWhenMainMachineIDUnset(t *testing.T) {
	f := newFakeHub().withMachine()
	f.known["conv1"], f.known["conv2"] = true, true
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	f.setSessions("box", proto.Session{SessionID: "conv2", MachineID: "box", Assistant: true, Status: proto.StatusIdle})
	s := newTestService(t, f)
	ctx := context.Background()
	now := time.Now().UTC()
	setSettings(t, s, func(v *Settings) {
		v.MachineID = "server"
		v.Main = "conv2"
		v.MainMachineID = "" // unset legacy/unconfirmed binding; conv2 actually lives on box
		v.Former = []FormerMain{{MachineID: "server", SessionID: "conv1", Until: now}}
	})
	setTasks(s,
		schedule.Task{ID: "fu_run", Title: "Direct run", Prompt: "check", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"},
		schedule.Task{ID: "fu_pass", Title: "Former pass", Prompt: "check", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"},
	)

	// Before handover runs, runTask must still retarget conv1 -> ("box", "conv2"), not ("server", "conv2").
	ran, err := runNow(t, s, "fu_run")
	if err != nil || ran.MachineID != "box" || ran.SessionID != "conv2" {
		t.Fatalf("fu_run ran in (%q, %q) err=%v, want (box, conv2)", ran.MachineID, ran.SessionID, err)
	}

	s.handOverFormerMainTasks(ctx)
	requireFollowup(t, s, "fu_pass", "conv2", "box")
}

func TestFormerMainGapDoesNotMarkIsolatedTasksSourceUnavailable(t *testing.T) {
	f := newFakeHub().withMachine()
	f.known["conv1"], f.known["own-1"] = true, true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "own-1", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s := newTestService(t, f)
	ctx := context.Background()
	now := time.Now().UTC()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "server" })
	setTasks(s,
		schedule.Task{ID: "patrol_legacy", Title: "Legacy patrol", Prompt: "patrol", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: now.Add(time.Hour), Enabled: true,
			MachineID: "server", SessionID: "conv1", RunMachineID: "server", RunSessionID: "own-1", RunLauncher: "claude"},
		schedule.Task{ID: "fu_quiet_gap", Title: "Quiet follow-up", Prompt: "quiet", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, Push: schedule.PushAsked,
			MachineID: "server", SessionID: "conv1"},
	)

	if old, _, err := s.mainConversation().Renew(ctx, false, "conv1"); err != nil || old != "conv1" {
		t.Fatalf("newMain: %q %v", old, err)
	}
	if ran, err := runNow(t, s, "patrol_legacy"); err != nil || ran.SessionID != "own-1" {
		t.Fatalf("patrol_legacy ran in %q err=%v, want own-1", ran.SessionID, err)
	}
	if ran, err := runNow(t, s, "fu_quiet_gap"); err != nil || ran.SessionID == "conv1" {
		t.Fatalf("fu_quiet_gap ran in %q err=%v, must not resurrect conv1", ran.SessionID, err)
	}
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runs := append([]schedule.ScheduleRun(nil), sc.Runs...)
	sc.Mu.Unlock()
	for _, r := range runs {
		switch r.RefID {
		case "patrol_legacy":
			if r.Conversation != "resumed" || r.ConversationReason != "" {
				t.Fatalf("patrol_legacy run = (%q, %q), want (resumed, \"\")", r.Conversation, r.ConversationReason)
			}
		case "fu_quiet_gap":
			if r.ConversationReason != "" {
				t.Fatalf("fu_quiet_gap ConversationReason = %q, want \"\"", r.ConversationReason)
			}
		}
	}
}

func TestSettingsMainAfterClearAndPendingOneOffRetryHandOver(t *testing.T) {
	f := newFakeHub().withMachine()
	f.known["conv1"], f.known["conv2"] = true, true
	f.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle})
	s := newTestService(t, f)
	ctx := context.Background()
	now := time.Now().UTC()
	setSettings(t, s, func(v *Settings) { v.Main = "conv1"; v.MainMachineID = "server" })
	setTasks(s, schedule.Task{ID: "fu_after_clear", Title: "After clear", Prompt: "check", Repeat: schedule.RepeatOnce, At: now.Add(time.Hour), Enabled: true, MachineID: "server", SessionID: "conv1"})

	old, err := s.mainConversation().Clear(ctx, "conv1")
	mainHandoffCheck(t, err == nil && old == "conv1", "clearMain: %q %v", old, err)
	w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", `{"main":"conv2"}`)
	mainHandoffCheck(t, w.Code == 200 && view.Main == "conv2", "PUT main after clear: %d %s", w.Code, w.Body.String())
	requireFollowup(t, s, "fu_after_clear", "conv2", "")

	// Failed one-off waiting for automatic retry (t.done() == true) must still migrate when PUT switches main.
	sc := setTasks(s, schedule.Task{ID: "fu_retry", Title: "Retry me", Prompt: "check", Repeat: schedule.RepeatOnce, At: now.Add(-time.Minute),
		Enabled: false, LastRun: now.Add(-30 * time.Second), LastStatus: schedule.RunFailed, MachineID: "server", SessionID: "conv2"})
	sc.Mu.Lock()
	sc.Runs = append(sc.Runs, schedule.ScheduleRun{ID: "run_fail", Kind: "followup", RefID: "fu_retry", At: now.Add(-30 * time.Second), Status: schedule.RunFailed, Error: "offline"})
	sc.Mu.Unlock()
	w, view = permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "", "full", `{"main":"conv1"}`)
	mainHandoffCheck(t, w.Code == 200 && view.Main == "conv1", "PUT main back to conv1: %d %s", w.Code, w.Body.String())
	requireFollowup(t, s, "fu_retry", "conv1", "")
	// conv1 is both active cfg.Main and still listed in cfg.Former; running a task bound to it must stay on conv1.
	if ran, err := runNow(t, s, "fu_retry"); err != nil || ran.SessionID != "conv1" {
		t.Fatalf("fu_retry ran in %q err=%v, want active main conv1", ran.SessionID, err)
	}
}
