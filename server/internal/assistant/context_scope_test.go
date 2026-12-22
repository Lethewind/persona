//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// scopeFixture is a hub whose main conversation is "main", with leader "lead" and background supervisor "bg":
// conversation "other" handed out 14 open tasks (newer than anything else), the user has a personal to-do, and
// conversation "side" handed out one task that ended two hours ago and one still open (the oldest of all), and
// supervises a task "other" handed out. Three tasks wait for the user to verify: one of side's, two of other's.
func scopeFixture(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub()
	f.settings = &Settings{Main: "main", Leaders: []string{"lead"}, BackgroundSupervisor: "bg"}
	s := newStorelessService(t, f)
	now := time.Now()
	ended := now.Add(-2 * time.Hour)
	for i := range 14 {
		at := now.Add(-time.Duration(i) * time.Minute)
		putTodo(s, Todo{ID: fmt.Sprintf("todo_other_%02d", i), Title: fmt.Sprintf("other task %02d", i), Origin: "other",
			CreatedAt: at, UpdatedAt: at, Supervision: &Supervision{Supervisor: "other"}})
	}
	old := now.Add(-48 * time.Hour)
	putTodo(s, Todo{ID: "todo_personal", Title: "personal errand", CreatedAt: old, UpdatedAt: old})
	putTodo(s, Todo{ID: "todo_side_done", Title: "side finished task", Origin: "side", CreatedAt: old, UpdatedAt: ended,
		DoneAt: &ended, DoneBy: db.DoneByAuto, Supervision: &Supervision{Supervisor: "side"}})
	putTodo(s, Todo{ID: "todo_side_open", Title: "side open task", Origin: "side", CreatedAt: old.Add(-time.Hour),
		UpdatedAt: old, Supervision: &Supervision{Supervisor: "side"}})
	putTodo(s, Todo{ID: "todo_side_watch", Title: "side supervises this", Origin: "other", CreatedAt: old, UpdatedAt: old,
		Supervision: &Supervision{Supervisor: "side"}})
	putTodo(s, Todo{ID: "todo_lead_own", Title: "leader hands out", Origin: "lead", CreatedAt: old, UpdatedAt: old,
		Supervision: &Supervision{Supervisor: "lead"}})
	putTodo(s, Todo{ID: "todo_lead_watch", Title: "leader supervises", Origin: "main", CreatedAt: old, UpdatedAt: old,
		Supervision: &Supervision{Supervisor: "lead"}})
	b := &s.accept
	b.mu.Lock()
	if !s.loadAcceptLocked(context.Background()) {
		b.mu.Unlock()
		t.Fatal("acceptance book not loaded")
	}
	for i, id := range []string{"todo_other_00", "todo_side_open", "todo_other_01"} {
		b.asks[id] = &acceptAsk{Changed: "changed " + id, AskedAt: now.Add(time.Duration(i-10) * time.Hour)}
	}
	b.mu.Unlock()
	return s, f
}

func scopedContext(t *testing.T, s *Service, id string) string {
	t.Helper()
	return s.Context(context.Background(), ContextParams{SessionID: id}).Text
}

// A side conversation's snapshot lists only the tasks it handed out or supervises, and what of them waits for the
// user to verify: the user asked it how to verify "this", and the model took one of another conversation's tasks
// from the snapshot for it (#8666).
func TestSnapshotSideConversationSeesOnlyItsOwnTasks(t *testing.T) {
	s, _ := scopeFixture(t)
	got := scopedContext(t, s, "side")
	for _, want := range []string{"- 这个对话派出或督办的任务（", "todo_side_done", "todo_side_open", "todo_side_watch", "task_list",
		"- 这个对话的任务里等用户验收的（", "changed todo_side_open"} {
		if !strings.Contains(got, want) {
			t.Errorf("side conversation's snapshot lacks %q:\n%s", want, got)
		}
	}
	for _, leak := range []string{"todo_other_", "todo_personal", "todo_lead_", "changed todo_other", "优先显示的开放任务详情", "开放待办索引", "- 开放任务：共"} {
		if strings.Contains(got, leak) {
			t.Errorf("side conversation's snapshot shows %q:\n%s", leak, got)
		}
	}
}

// The first rows are taken after the filter: a side conversation's oldest open task and its task that ended hours ago
// stay in its list however many newer tasks other conversations have (#8666).
func TestSnapshotOwnTaskIsNotCrowdedOutByOtherConversations(t *testing.T) {
	s, _ := scopeFixture(t)
	snap := scopeSnapshot(prompts.Snapshot{Tasks: s.snapshotTasks(context.Background(), "")}, "")
	for _, task := range snap.Tasks {
		if task.ID == "todo_side_watch" {
			t.Fatalf("the fixture does not crowd side's tasks out of the whole list: %s is in it", task.ID)
		}
	}
	scoped := scopeSnapshot(prompts.Snapshot{Tasks: s.snapshotTasks(context.Background(), "")}, "side")
	var ids []string
	for _, task := range scoped.Tasks {
		ids = append(ids, task.ID)
	}
	if len(ids) != 3 || ids[2] != "todo_side_done" || !slices.Contains(ids[:2], "todo_side_open") ||
		!slices.Contains(ids[:2], "todo_side_watch") {
		t.Fatalf("side conversation's tasks = %v, want both open tasks followed by the one that ended", ids)
	}
}

// The main conversation sees a global overview, including when more unstarted work is available on demand.
func TestSnapshotMainConversationKeepsTheGlobalTaskOverview(t *testing.T) {
	s, _ := scopeFixture(t)
	got := scopedContext(t, s, "main")
	for _, want := range []string{"- 开放任务：共 19 件（完整列表用 task_list）", "- 优先显示的开放任务详情（", "todo_other_00", "todo_side_done", "未开始任务，使用 task_list 查看",
		"- 等用户验收的（", "changed todo_other_00", "changed todo_side_open", "changed todo_other_01"} {
		if !strings.Contains(got, want) {
			t.Errorf("main conversation's snapshot lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "这个对话") {
		t.Errorf("main conversation's snapshot got a side conversation's words:\n%s", got)
	}
}

// A leader sees the tasks it handed out and the ones it supervises (the main conversation handed them to it), and
// none of the others.
func TestSnapshotLeaderSeesWhatItHandsOutAndSupervises(t *testing.T) {
	s, _ := scopeFixture(t)
	got := scopedContext(t, s, "lead")
	for _, want := range []string{"todo_lead_own", "todo_lead_watch", "- 这个对话派出或督办的任务（"} {
		if !strings.Contains(got, want) {
			t.Errorf("leader's snapshot lacks %q:\n%s", want, got)
		}
	}
	for _, leak := range []string{"todo_other_", "todo_side_", "todo_personal", "等用户验收的"} {
		if strings.Contains(got, leak) {
			t.Errorf("leader's snapshot shows %q:\n%s", leak, got)
		}
	}
}

// A new conversation that handed out nothing says so in its own task line, instead of carrying the others' tasks.
func TestSnapshotNewConversationHasNoTasks(t *testing.T) {
	s, _ := scopeFixture(t)
	got := scopedContext(t, s, "fresh")
	if !strings.Contains(got, "要它新查、新做或改方向才用 agent_send）：没有\n") {
		t.Errorf("no empty task line for a new conversation:\n%s", got)
	}
	if strings.Contains(got, "todo_other") || strings.Contains(got, "todo_side") || strings.Contains(got, "todo_personal") ||
		strings.Contains(got, "等用户验收的") {
		t.Errorf("a new conversation's snapshot lists tasks:\n%s", got)
	}
}

// The background supervisor follows the main conversation's tasks, and a scheduled task's own conversation may brief
// on all of them: both keep the whole list, as does any conversation while there is no main one.
func TestSnapshotScopeKeepsTheWholeListForTheMainConversationsStandIns(t *testing.T) {
	s, _ := scopeFixture(t)
	ctx := context.Background()
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sc.Tasks = append(sc.Tasks, schedule.Task{ID: "digest", RunSessionID: "routine"})
	sc.Mu.Unlock()
	for id, want := range map[string]string{"main": "", "bg": "", "routine": "", "": "", "side": "side", "lead": "lead"} {
		if got := s.snapshotScope(ctx, "mac", id); got != want {
			t.Errorf("scope of %q = %q, want %q", id, got, want)
		}
	}
	f := newFakeHub()
	f.settings = &Settings{Leaders: []string{"lead"}}
	if got := newStorelessService(t, f).snapshotScope(ctx, "mac", "side"); got != "" {
		t.Errorf("with no main conversation the scope of side is %q, want every task", got)
	}
}

// The side conversation's task lines, pinned: its own heading, the task rows as the main conversation has them, the
// open ones the details do not show, and the verify and approve lines marked as its tasks'; and the empty line.
func TestGoldenSnapshotScoped(t *testing.T) {
	now := time.Date(2026, 11, 16, 0, 52, 0, 0, time.UTC)
	golden(t, "assistant_snapshot.scoped", prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Scoped: true, NoOverview: true, NoPhone: true,
		OpenTodosLoaded: true, OpenTodosTotal: 19,
		Tasks: []prompts.SnapshotTask{{ID: "todo_1", Title: "示例任务", State: "已完成", Health: "已验收", DoneWhen: 3,
			Machine: "mac", Session: "abcd1234", Last: "做完了"}},
		OpenTodos:  []prompts.SnapshotOpenTodo{{ID: "todo_2", Title: "另一件"}},
		Approvals:  []prompts.SnapshotApproval{{ID: "todo_3", Title: "等批准的", Stage: "停在 PR", Gate: "等用户批准合并"}},
		Unaccepted: []prompts.SnapshotAccept{{Title: "示例任务", Verdict: "做完了", Since: now}}, UnacceptedTotal: 1,
	}))
	golden(t, "assistant_snapshot.scoped_none", prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Scoped: true, NoOverview: true, NoPhone: true,
		OpenTodosLoaded: true, OpenTodosTotal: 19}))
}

// A personal to-do has no origin and no supervisor, so a scoped conversation never matches it: with only personal
// to-dos open, a side conversation's every task list and its compact index are empty, its rendered snapshot says it
// has no tasks and shows neither the personal row nor the index heading, and the main conversation still lists it.
func TestScopeSnapshotLeavesOutPersonalTodos(t *testing.T) {

	f := newFakeHub()
	f.settings = &Settings{Main: "main"}
	s := newStorelessService(t, f)
	old := time.Now().Add(-48 * time.Hour)
	putTodo(s, Todo{ID: "todo_personal", Title: "personal errand", CreatedAt: old, UpdatedAt: old})
	side := scopedContext(t, s, "side")
	if !strings.Contains(side, "要它新查、新做或改方向才用 agent_send）：没有\n") {
		t.Errorf("no empty task line for a side conversation with only a personal to-do open:\n%s", side)
	}
	for _, leak := range []string{"todo_personal", "personal errand", "其他开放任务", "开放待办索引", "- 开放任务：共"} {
		if strings.Contains(side, leak) {
			t.Errorf("side conversation's snapshot shows %q:\n%s", leak, side)
		}
	}
	if main := scopedContext(t, s, "main"); !strings.Contains(main, "todo_personal") {
		t.Errorf("main conversation's snapshot lost the personal to-do:\n%s", main)
	}
}

func TestLiveSnapshotBacklogScopesKnowledgeAndRoutines(t *testing.T) {
	f := newFakeHub().withMachine()
	f.settings = &Settings{Main: "main", Leaders: []string{"lead"}, BackgroundSupervisor: "bg", Timezone: "UTC"}
	f.answerApp(AppFeishu, FeishuStatusGet, func(json.RawMessage) (any, error) {
		return FeishuStatus{PublicURL: "https://assistant-snapshot-fixtures.example.com"}, nil
	})
	s := newKBService(t, f)
	if _, err := kbEng(t, s).Apply(kb.KindProject, "Reference notes", kb.Update{Summary: "Project reference notes"}); err != nil {
		t.Fatal(err)
	}
	setTasks(s, schedule.Task{ID: "health", Space: "health", Title: "Space-only check", Enabled: true, Repeat: schedule.RepeatDaily, Time: "09:00"},
		schedule.Task{ID: "daily", RunSessionID: "routine", Title: "Daily check", Enabled: true, Repeat: schedule.RepeatDaily, Time: "09:00"})
	check := func(t *testing.T, text string, overview bool) {
		t.Helper()
		for label, visible := range map[string]bool{"Reference notes": overview, "Daily check": overview, "- Agents：": overview,
			"- 开放任务：共": overview, "- iPhone：": overview, "Space-only check": false} {
			if strings.Contains(text, label) != visible {
				t.Errorf("snapshot visibility of %q: want %t (%d characters)", label, visible, runes(text))
			}
		}
	}
	check(t, scopedContext(t, s, "bg"), false)
	check(t, scopedContext(t, s, "routine"), false)
	s.live.phone.Note("server", "lead", time.Now())
	if got := s.Context(t.Context(), ContextParams{MachineID: "server", SessionID: "lead"}).Text; !strings.Contains(got, "- iPhone：") {
		t.Fatalf("recent phone activity lost the device state:\n%s", got)
	}
	now := time.Now()
	due := now.Add(time.Hour)
	overdue := now.Add(-time.Hour)
	for i := range 34 {
		created := fitNow.Add(time.Duration(i) * time.Minute)
		todo := Todo{ID: fmt.Sprintf("todo_backlog_%08d", i), Origin: "side", CreatedAt: created, UpdatedAt: created,
			Title: fmt.Sprintf("Unstarted example %02d with a detailed title about future work", i)}
		if i < 6 {
			todo.Supervision = &Supervision{Supervisor: "lead"}
		}
		switch i {
		case 0:
			todo.DueAt = &overdue
		case 1:
			todo.DueAt = &due
		case 2:
			todo.Priority = db.PriorityHigh
		}
		putTodo(s, todo)
	}
	active := []proto.Session{
		{SessionID: "needs", MachineID: "server", State: proto.StateNeedsYou, UpdatedAt: now},
		{SessionID: "working", MachineID: "server", State: proto.StateWorking, UpdatedAt: now},
		{SessionID: "waiting", MachineID: "server", State: proto.StateWorking, BackgroundWorking: true, UpdatedAt: now},
	}
	f.setSessions("server", append(slices.Clone(active), proto.Session{SessionID: "side", MachineID: "server"})...)
	for _, agent := range active {
		putTodo(s, Todo{ID: "todo_" + agent.SessionID, Title: "Active " + agent.SessionID, CreatedAt: fitNow.Add(-time.Hour),
			UpdatedAt: now, Origin: "side", Supervision: &Supervision{Supervisor: "lead"},
			Agents: []TodoAgent{{MachineID: "server", SessionID: agent.SessionID, LinkedAt: now}}})
	}
	for _, state := range []string{reviewNeedsUser, reviewPending} {
		putTodo(s, Todo{ID: "todo_" + state, Title: "Review example " + state, Origin: "side", CreatedAt: fitNow.Add(-time.Hour),
			UpdatedAt: now, Supervision: &Supervision{Supervisor: "lead", State: state, UpdatedAt: now}})
	}

	s.snapshotStale()
	for _, tc := range []struct {
		id, hint string
	}{
		{"main", "还有 31 件未开始任务，使用 task_list 查看"},
		{"lead", "本对话还有 3 件未开始任务，使用 task_list 查看"},
		{"side", "本对话还有 31 件未开始任务，使用 task_list 查看"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			text := scopedContext(t, s, tc.id)
			check(t, text, tc.id == "main")
			for _, want := range []string{tc.hint, "（todo_needs，", "（todo_working，", "（todo_waiting，",
				"（todo_" + reviewNeedsUser + "，", "（todo_" + reviewPending + "，"} {
				if !strings.Contains(text, want) {
					t.Errorf("snapshot lacks %q:\n%s", want, text)
				}
			}
			for i := range 34 {
				id := fmt.Sprintf("todo_backlog_%08d", i)
				if strings.Contains(text, "（"+id+"，") != (i < 3) || strings.Contains(text, id+"「") {
					t.Errorf("unexpected details or index entry for %s:\n%s", id, text)
				}
			}
			if strings.Count(text, "件未开始任务") != 1 {
				t.Errorf("expected one unstarted count line:\n%s", text)
			}
			t.Logf("%s context: %d characters with the task preview", tc.id, runes(text))
		})
	}
}

func TestGoldenSnapshotBacklogLocale(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			f := newFakeHub()
			f.hello.Locale = locale
			s := newStorelessService(t, f)
			for i := range 4 {
				putTodo(s, Todo{ID: fmt.Sprintf("todo_example_%d", i), Title: "Future work", Origin: "side", CreatedAt: fitNow})
			}
			text := s.contextSnapshot(t.Context(), "side", false, nil)
			_, following, _ := strings.Cut(text, "\n") // the standalone backlog hint follows the time
			line, _, _ := strings.Cut(following, "\n")
			if !strings.HasPrefix(line, "- ") || !strings.Contains(line, "task_list") {
				t.Fatalf("missing unstarted task count:\n%s", text)
			}
			golden(t, "assistant_snapshot.backlog."+locale, line+"\n")
		})
	}
}
