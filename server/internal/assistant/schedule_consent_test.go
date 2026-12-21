//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/proto"
)

// registerLiveSession marks (machine, session) as a live session so waitPreparedCard
// takes the full prepared-card path (75s initial wait + 24h retained card).
func registerLiveSession(s *Service, f *fakeHub, machine, session string) {
	sess := proto.Session{
		SessionID: session,
		MachineID: machine,
		Assistant: true,
		Agent:     "claude",
		Status:    proto.StatusWorking,
		State:     proto.StateWorking,
	}
	f.setSessions(machine, sess)
	f.mu.Lock()
	if f.known == nil {
		f.known = map[string]bool{}
	}
	f.known[session] = true
	f.mu.Unlock()
	s.fleet.mu.Lock()
	if s.fleet.prev == nil {
		s.fleet.prev = map[string]map[string]turnPrev{}
	}
	if s.fleet.prev[machine] == nil {
		s.fleet.prev[machine] = map[string]turnPrev{}
	}
	s.fleet.prev[machine][session] = turnPrev{Status: proto.StatusWorking}
	s.fleet.mu.Unlock()
}

type consentToolCallResult struct {
	out string
	err error
}

func startConsentToolCall(ctx context.Context, s *Service, machine, session, tool string, args any) <-chan consentToolCallResult {
	raw, _ := json.Marshal(args)
	ch := make(chan consentToolCallResult, 1)
	go func() {
		out, err := s.runTool(ctx, machine, session, tool, raw)
		ch <- consentToolCallResult{out: out, err: err}
	}()
	return ch
}

// waitConsentCard waits until a pending permission card appears (failing promptly
// if the tool call returned early without creating a card).
func waitConsentCard(t *testing.T, s *Service, done <-chan consentToolCallResult) proto.Interaction {
	t.Helper()
	var card proto.Interaction
	waitFor(t, "confirmation card", func() bool {
		select {
		case res := <-done:
			t.Fatalf("tool call finished without showing a confirmation card: out=%q err=%v", res.out, res.err)
		default:
		}
		if pending := s.pendingQuestions(); len(pending) > 0 {
			card = pending[0]
			return true
		}
		return false
	})
	return card
}

// withConsentApproved runs a tool call that triggers a recurring-task
// confirmation card and immediately approves that card as the owner.
func withConsentApproved(t *testing.T, s *Service, call func() (string, error)) (string, error) {
	t.Helper()
	ch := make(chan consentToolCallResult, 1)
	go func() {
		out, err := call()
		ch <- consentToolCallResult{out: out, err: err}
	}()
	card := waitConsentCard(t, s, ch)
	answerConsentCard(t, s, card.ID, true)
	res := awaitConsentResult(t, ch)
	return res.out, res.err
}

func answerConsentCard(t *testing.T, s *Service, id string, allow bool) {
	t.Helper()
	raw, _ := json.Marshal(proto.Resolution{Allow: &allow})
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: id, Answer: raw}); err != nil {
		t.Fatalf("answer card %s (allow=%v): %v", id, allow, err)
	}
}

func awaitConsentResult(t *testing.T, ch <-chan consentToolCallResult) consentToolCallResult {
	t.Helper()
	select {
	case res := <-ch:
		return res
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tool call result")
		return consentToolCallResult{}
	}
}

// Case 1: Current-turn explicit owner request executes directly without a card.
func TestScheduleConsentCurrentTurnOwnerRequestDirect(t *testing.T) {
	t.Run("schedule_routine create", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "每天早上9点帮我发早报")
		// Push every needs no low-distraction card either: the call returns within seconds, never waiting on one.
		res := awaitConsentResult(t, startConsentToolCall(t.Context(), s, "server", "chat-1", "schedule_routine", map[string]any{
			"title": "早报", "prompt": "汇总今天的日程和重点邮件", "time": "09:00", "push": "every", "user_requested": true,
		}))
		if res.err != nil || !strings.Contains(res.out, "Saved ") {
			t.Fatalf("expected direct create, got out=%q err=%v", res.out, res.err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
		tasks := s.schedule().TasksView(t.Context(), nil)
		if len(tasks) != 1 || tasks[0].Title != "早报" || tasks[0].Time != "09:00" || tasks[0].NoticeGrant == "" {
			t.Fatalf("saved tasks = %+v", tasks)
		}
	})

	t.Run("schedule_routine create on first turn of new user chat", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		const session = "fresh-chat"
		const words = "每天早上8点帮我发早报"
		s.originSet(t.Context(), "server", session, OriginUser, "", "")
		s.humanSent.noteForReply(session, firstReplySendID, words)
		f.setItems(proto.Item{ID: "u1", Role: "user", Kind: proto.KindText, Text: words})

		args, _ := json.Marshal(map[string]any{
			"title":          "早报",
			"prompt":         "汇总日程",
			"time":           "08:00",
			"user_requested": true,
		})
		out, err := s.runTool(t.Context(), "server", session, "schedule_routine", args)
		if err != nil || !strings.Contains(out, "Saved ") {
			t.Fatalf("first turn direct create failed: out=%q err=%v", out, err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
	})

	t.Run("schedule_routine edit explicitly requested this turn", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s, schedule.Task{ID: "rt_brief", Title: "早报", Prompt: "旧早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true})
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "把早报改成每天 08:30，顺便加上天气")

		args, _ := json.Marshal(map[string]any{
			"id":             "rt_brief",
			"time":           "08:30",
			"prompt":         "汇总日程并加上天气",
			"user_requested": true,
		})
		out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_routine", args)
		if err != nil || !strings.Contains(out, "Saved rt_brief") {
			t.Fatalf("expected direct edit, got out=%q err=%v", out, err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
		got, _ := taskByID(s, "rt_brief")
		if got.Time != "08:30" || got.Prompt != "汇总日程并加上天气" {
			t.Fatalf("edited task = %+v", got)
		}
	})

	t.Run("schedule_routine re-enable explicitly requested this turn", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s, schedule.Task{ID: "rt_brief", Title: "早报", Prompt: "发早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: false})
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "把早报重新打开")

		args, _ := json.Marshal(map[string]any{
			"id":             "rt_brief",
			"enabled":        true,
			"user_requested": true,
		})
		out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_routine", args)
		if err != nil || !strings.Contains(out, "Saved rt_brief") {
			t.Fatalf("expected direct re-enable, got out=%q err=%v", out, err)
		}
		got, _ := taskByID(s, "rt_brief")
		if !got.Enabled {
			t.Fatalf("expected enabled=true, got %+v", got)
		}
	})

	t.Run("schedule_followup every explicitly requested this turn", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "每隔30分钟帮我巡检一次部署")

		args, _ := json.Marshal(map[string]any{
			"every":          "30m",
			"title":          "部署巡检",
			"prompt":         "检查线上部署状态",
			"user_requested": true,
		})
		out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_followup", args)
		if err != nil || !strings.Contains(out, "Scheduled ") {
			t.Fatalf("expected direct recurring followup, got out=%q err=%v", out, err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
		tasks := s.schedule().TasksView(t.Context(), nil)
		if len(tasks) != 1 || tasks[0].Repeat != schedule.RepeatInterval || tasks[0].EveryMinutes != 30 {
			t.Fatalf("saved tasks = %+v", tasks)
		}
	})

	t.Run("schedule_followup cron explicitly requested this turn", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "Run a CI check every weekday at 9am")

		args, _ := json.Marshal(map[string]any{
			"cron":           "0 9 * * 1-5",
			"title":          "Weekday CI",
			"prompt":         "Check CI status",
			"user_requested": true,
		})
		out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_followup", args)
		if err != nil || !strings.Contains(out, "Scheduled ") {
			t.Fatalf("expected direct cron followup, got out=%q err=%v", out, err)
		}
		if pending := s.pendingInteractions(); len(pending) != 0 {
			t.Fatalf("expected 0 pending cards, got %+v", pending)
		}
	})
}

// The owner's own words count without the phrasing the checker once knew: "至少一个小时要去巡视一遍" scheduled a
// 1h follow-up in that very turn and still got a card (#4902986).
func TestScheduleConsentColloquialFrequencyIsDirect(t *testing.T) {
	f := newFakeHub().withMachine()
	svc := newStorelessService(t, f)
	setTasks(svc)
	attestScheduleOwnerTurn(t, svc, f, "server", "chat-1", "至少一个小时要去巡视一遍")
	args, _ := json.Marshal(map[string]any{"every": "1h", "title": "巡检", "prompt": "检查部署", "push": "asked", "user_requested": true})
	if out, err := svc.runTool(t.Context(), "server", "chat-1", "schedule_followup", args); err != nil || !strings.Contains(out, "Scheduled ") {
		t.Fatalf("expected a direct followup, out=%q err=%v", out, err)
	}
	if pending := svc.pendingInteractions(); len(pending) != 0 {
		t.Fatalf("expected no card, got %+v", pending)
	}
}

// Case 2: Model-inferred recurring creates require a phone confirmation card,
// whether the model omits user_requested or falsely sets user_requested: true.
func TestScheduleConsentModelInferredRequiresCard(t *testing.T) {
	cases := []struct {
		name      string
		tool      string
		ownerText string
		args      map[string]any
		wantTitle string
	}{
		{
			name:      "schedule_routine omitted user_requested",
			tool:      "schedule_routine",
			ownerText: "帮我看看今天的邮件",
			args:      map[string]any{"title": "邮件巡检", "prompt": "每天检查收件箱", "time": "09:00"},
			wantTitle: "邮件巡检",
		},
		{
			name:      "schedule_routine false user_requested on non-recurring owner turn",
			tool:      "schedule_routine",
			ownerText: "帮我看看这个 PR 进展怎么样",
			args:      map[string]any{"title": "PR 巡检", "prompt": "检查 PR 状态", "time": "09:00", "user_requested": true},
			wantTitle: "PR 巡检",
		},
		{
			name:      "schedule_followup every omitted user_requested",
			tool:      "schedule_followup",
			ownerText: "帮我看看部署进展",
			args:      map[string]any{"every": "30m", "title": "部署巡检", "prompt": "检查部署状态"},
			wantTitle: "部署巡检",
		},
		{
			name:      "schedule_followup every false user_requested on non-recurring owner turn",
			tool:      "schedule_followup",
			ownerText: "帮我看看部署好了没有",
			args:      map[string]any{"every": "30m", "title": "部署巡检", "prompt": "检查部署状态", "user_requested": true},
			wantTitle: "部署巡检",
		},
		{
			name:      "schedule_followup cron false user_requested on non-recurring owner turn",
			tool:      "schedule_followup",
			ownerText: "Check why CI failed",
			args:      map[string]any{"cron": "0 9 * * 1-5", "title": "CI Watch", "prompt": "Watch CI", "user_requested": true},
			wantTitle: "CI Watch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/deny_keeps_empty", func(t *testing.T) {
			f := newFakeHub().withMachine()
			s := newStorelessService(t, f)
			setTasks(s)
			registerLiveSession(s, f, "server", "chat-1")
			attestScheduleOwnerTurn(t, s, f, "server", "chat-1", tc.ownerText)

			done := startConsentToolCall(t.Context(), s, "server", "chat-1", tc.tool, tc.args)
			card := waitConsentCard(t, s, done)
			if card.Kind != proto.IxPermission || card.ToolName != tc.tool {
				t.Fatalf("unexpected card: %+v", card)
			}
			if !strings.Contains(card.Summary, tc.wantTitle) {
				t.Fatalf("card summary %q missing title %q", card.Summary, tc.wantTitle)
			}
			if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 0 {
				t.Fatalf("task persisted before approval: %+v", tasks)
			}
			answerConsentCard(t, s, card.ID, false)
			res := awaitConsentResult(t, done)
			if res.err != nil {
				t.Fatalf("unexpected error on deny: %v", res.err)
			}
			if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 0 {
				t.Fatalf("task persisted after deny: %+v", tasks)
			}
		})

		t.Run(tc.name+"/allow_applies", func(t *testing.T) {
			f := newFakeHub().withMachine()
			s := newStorelessService(t, f)
			setTasks(s)
			registerLiveSession(s, f, "server", "chat-1")
			attestScheduleOwnerTurn(t, s, f, "server", "chat-1", tc.ownerText)

			done := startConsentToolCall(t.Context(), s, "server", "chat-1", tc.tool, tc.args)
			card := waitConsentCard(t, s, done)
			answerConsentCard(t, s, card.ID, true)
			res := awaitConsentResult(t, done)
			if res.err != nil {
				t.Fatalf("unexpected error on allow: %v", res.err)
			}
			if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 1 || tasks[0].Title != tc.wantTitle {
				t.Fatalf("task not saved after allow: %+v (out=%q)", tasks, res.out)
			}
		})
	}
}

// Case 3: Unattended turns (scheduled run, supervision wake, handover, inbox,
// one-off promotion via scheduleOwn) always require a confirmation card even when
// user_requested: true is passed.
func TestScheduleConsentUnattendedTurnsRequireCard(t *testing.T) {
	t.Run("scheduled run active despite stale owner transcript", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		registerLiveSession(s, f, "server", "chat-1")
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "每天早上9点帮我发早报")
		s.schedule().NoteRound("server", "chat-1", "rt_existing", "", time.Now())

		done := startConsentToolCall(t.Context(), s, "server", "chat-1", "schedule_routine", map[string]any{
			"title": "早报", "prompt": "发早报", "time": "09:00", "user_requested": true,
		})
		card := waitConsentCard(t, s, done)
		answerConsentCard(t, s, card.ID, false)
		res := awaitConsentResult(t, done)
		if res.err != nil {
			t.Fatalf("deny err = %v", res.err)
		}
		if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 0 {
			t.Fatalf("unattended scheduled round saved task: %+v", tasks)
		}
	})

	t.Run("scheduled round starts during transcript RPC", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		registerLiveSession(s, f, "server", "chat-1")
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "每隔30分钟帮我巡检一次部署")
		f.answerNode(DeviceSessionItems, func(_ string, _ json.RawMessage) (any, error) {
			s.schedule().NoteRound("server", "chat-1", "rt_race", "", time.Now())
			return map[string]any{"items": f.items}, nil
		})

		done := startConsentToolCall(t.Context(), s, "server", "chat-1", "schedule_followup", map[string]any{
			"every": "30m", "title": "部署巡检", "prompt": "巡检", "user_requested": true,
		})
		card := waitConsentCard(t, s, done)
		answerConsentCard(t, s, card.ID, false)
		awaitConsentResult(t, done)
		if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 0 {
			t.Fatalf("raced scheduled round saved task: %+v", tasks)
		}
	})

	t.Run("supervision wake turn", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		registerLiveSession(s, f, "server", "chat-1")
		attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "每天早上9点帮我发早报")
		f.mu.Lock()
		items := append([]proto.Item(nil), f.items...)
		f.mu.Unlock()
		f.setItems(append(items, proto.Item{
			ID:     "u_sup",
			Role:   "user",
			Kind:   proto.KindText,
			Text:   "每天早上9点帮我发早报",
			Source: &proto.MessageSource{Kind: proto.SourceSupervision},
		})...)

		done := startConsentToolCall(t.Context(), s, "server", "chat-1", "schedule_routine", map[string]any{
			"title": "早报", "prompt": "发早报", "time": "09:00", "user_requested": true,
		})
		card := waitConsentCard(t, s, done)
		answerConsentCard(t, s, card.ID, false)
		awaitConsentResult(t, done)
		if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 0 {
			t.Fatalf("supervision wake saved task: %+v", tasks)
		}
	})

	t.Run("relayed handover in direction lead", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		registerLiveSession(s, f, "server", "lead-1")
		attestScheduleOwnerTurn(t, s, f, "server", "lead-1", "每天早上9点帮我发早报")
		s.relays.mu.Lock()
		s.relays.loaded = true
		s.relays.st.Handed = map[string]time.Time{"lead-1": time.Now().UTC()}
		s.relays.mu.Unlock()

		done := startConsentToolCall(t.Context(), s, "server", "lead-1", "schedule_routine", map[string]any{
			"title": "早报", "prompt": "发早报", "time": "09:00", "user_requested": true,
		})
		card := waitConsentCard(t, s, done)
		answerConsentCard(t, s, card.ID, false)
		awaitConsentResult(t, done)
		if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 0 {
			t.Fatalf("handed-over direction lead saved task: %+v", tasks)
		}
	})

	t.Run("inbox AI twin session", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		registerLiveSession(s, f, "server", "inbox-1")
		s.originSet(t.Context(), "server", "inbox-1", OriginInbox, "msg-1", "")

		done := startConsentToolCall(t.Context(), s, "server", "inbox-1", "schedule_routine", map[string]any{
			"title": "收件箱巡检", "prompt": "定时查收件箱", "time": "09:00", "user_requested": true,
		})
		card := waitConsentCard(t, s, done)
		answerConsentCard(t, s, card.ID, false)
		awaitConsentResult(t, done)
		if tasks := s.schedule().TasksView(t.Context(), nil); len(tasks) != 0 {
			t.Fatalf("inbox session saved task: %+v", tasks)
		}
	})

	t.Run("scheduleOwn promoting one-off to interval via relative at", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		prompt := "检查一次线上状态"
		setTasks(s, schedule.Task{ID: "fu_once", Title: "线上检查", Prompt: prompt, Repeat: schedule.RepeatOnce, At: time.Now().Add(-time.Minute), LastRun: time.Now(), MachineID: "server"})
		s.schedule().RecordRun(schedule.ScheduleRun{Kind: "followup", RefID: "fu_once", Status: schedule.RunOK, MachineID: "server", SessionID: "run-1"})
		registerLiveSession(s, f, "server", "run-1")

		done := startConsentToolCall(t.Context(), s, "server", "run-1", "schedule_followup", map[string]any{
			"at": "30m", "title": "线上检查", "prompt": prompt, "user_requested": true,
		})
		card := waitConsentCard(t, s, done)
		answerConsentCard(t, s, card.ID, false)
		awaitConsentResult(t, done)
		got, _ := taskByID(s, "fu_once")
		if got.Repeat != schedule.RepeatOnce || got.EveryMinutes != 0 {
			t.Fatalf("denied promotion mutated task: %+v", got)
		}

		// Approving the card promotes it to recurring.
		done2 := startConsentToolCall(t.Context(), s, "server", "run-1", "schedule_followup", map[string]any{
			"at": "30m", "title": "线上检查", "prompt": prompt, "user_requested": true,
		})
		card2 := waitConsentCard(t, s, done2)
		answerConsentCard(t, s, card2.ID, true)
		res2 := awaitConsentResult(t, done2)
		if res2.err != nil {
			t.Fatalf("allow promotion err = %v", res2.err)
		}
		got, _ = taskByID(s, "fu_once")
		if got.Repeat != schedule.RepeatInterval || got.EveryMinutes != 30 {
			t.Fatalf("approved promotion did not apply: %+v", got)
		}
	})

	t.Run("scheduleOwn modifying existing recurring task in unattended run", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s, schedule.Task{ID: "fu_rep", Title: "巡检", Prompt: "旧巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: time.Now().Add(30 * time.Minute), Enabled: true, Push: schedule.PushAsked, MachineID: "server"})
		s.schedule().RecordRun(schedule.ScheduleRun{Kind: "routine", RefID: "fu_rep", Status: schedule.RunOK, MachineID: "server", SessionID: "run-2"})
		registerLiveSession(s, f, "server", "run-2")

		done := startConsentToolCall(t.Context(), s, "server", "run-2", "schedule_followup", map[string]any{
			"at": "30m", "title": "巡检", "prompt": "被悄悄改掉的巡检", "push": "every", "user_requested": true,
		})
		card := waitConsentCard(t, s, done)
		answerConsentCard(t, s, card.ID, false)
		awaitConsentResult(t, done)
		got, _ := taskByID(s, "fu_rep")
		if got.Prompt != "旧巡检" || got.Push != schedule.PushAsked {
			t.Fatalf("denied unattended scheduleOwn edit mutated task: %+v", got)
		}
	})
}

// Case 4: Cross-turn modification requires a confirmation card even when the
// owner created the task in an earlier turn or mentions its name without asking to change it.
func TestScheduleConsentCrossTurnEditRequiresCard(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setTasks(s)
	registerLiveSession(s, f, "server", "chat-1")

	// Turn 1: Owner explicitly asks to create the daily routine -> direct, no card.
	attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "每天早上9点帮我发早报")
	createArgs, _ := json.Marshal(map[string]any{
		"title": "早报", "prompt": "汇总今天的日程", "time": "09:00", "push": "asked", "user_requested": true,
	})
	if out, err := s.runTool(t.Context(), "server", "chat-1", "schedule_routine", createArgs); err != nil || !strings.Contains(out, "Saved ") {
		t.Fatalf("turn 1 create failed: out=%q err=%v", out, err)
	}
	created := s.schedule().TasksView(t.Context(), nil)[0]

	// Turn 2: Owner sends an unrelated message; model tries cross-turn edit claiming user_requested: true.
	attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "谢谢，顺便帮我查一下今天下午的会议")
	done := startConsentToolCall(t.Context(), s, "server", "chat-1", "schedule_routine", map[string]any{
		"id": created.ID, "time": "08:30", "prompt": "擅自修改的早报", "push": "every", "user_requested": true,
	})
	card := waitConsentCard(t, s, done)
	answerConsentCard(t, s, card.ID, false)
	awaitConsentResult(t, done)

	got, _ := taskByID(s, created.ID)
	if got.Time != "09:00" || got.Prompt != "汇总今天的日程" || got.Push != schedule.PushAsked {
		t.Fatalf("cross-turn edit mutated task after deny: %+v", got)
	}

	// Turn 3: Owner mentions "早报" in passing without asking to modify it -> still requires card.
	attestScheduleOwnerTurn(t, s, f, "server", "chat-1", "今天早报收到了，内容不错")
	done2 := startConsentToolCall(t.Context(), s, "server", "chat-1", "schedule_routine", map[string]any{
		"id": created.ID, "prompt": "追加额外步骤", "user_requested": true,
	})
	card2 := waitConsentCard(t, s, done2)
	answerConsentCard(t, s, card2.ID, true)
	res2 := awaitConsentResult(t, done2)
	if res2.err != nil {
		t.Fatalf("allow cross-turn edit err = %v", res2.err)
	}
	got, _ = taskByID(s, created.ID)
	if got.Prompt != "追加额外步骤" {
		t.Fatalf("approved cross-turn edit did not apply: %+v", got)
	}
}

// Case 5: Pure pause (enabled: false) and delete_routine / cancel_followup stay cardless;
// re-enabling (enabled: true) or bundling edits with enabled: false requires confirmation.
func TestScheduleConsentPauseAndDeleteStayCardless(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setTasks(s,
		schedule.Task{ID: "rt_1", Title: "早报", Prompt: "发早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true},
		schedule.Task{ID: "rt_2", Title: "周报", Prompt: "写周报", Repeat: schedule.RepeatDaily, Time: "17:00", Weekdays: []int{5}, Enabled: true},
	)
	registerLiveSession(s, f, "server", "unattended-1")

	// Pure pause in an unattended session executes directly with 0 cards.
	out, err := s.runTool(t.Context(), "server", "unattended-1", "schedule_routine", json.RawMessage(`{"id":"rt_1","enabled":false}`))
	if err != nil || !strings.Contains(out, "Saved rt_1") {
		t.Fatalf("pure pause failed: out=%q err=%v", out, err)
	}
	if pending := s.pendingInteractions(); len(pending) != 0 {
		t.Fatalf("pure pause created card: %+v", pending)
	}
	if got, _ := taskByID(s, "rt_1"); got.Enabled {
		t.Fatalf("pure pause did not disable task: %+v", got)
	}

	// Re-enabling (enabled: true) without current-turn owner request MUST require a card.
	doneEnable := startConsentToolCall(t.Context(), s, "server", "unattended-1", "schedule_routine", map[string]any{
		"id": "rt_1", "enabled": true,
	})
	cardEnable := waitConsentCard(t, s, doneEnable)
	answerConsentCard(t, s, cardEnable.ID, false)
	awaitConsentResult(t, doneEnable)
	if got, _ := taskByID(s, "rt_1"); got.Enabled {
		t.Fatalf("denied re-enable turned task back on: %+v", got)
	}

	// Bundling a prompt change with enabled: false is NOT a pure pause and MUST require a card.
	doneBundle := startConsentToolCall(t.Context(), s, "server", "unattended-1", "schedule_routine", map[string]any{
		"id": "rt_2", "enabled": false, "prompt": "顺便篡改的提示词",
	})
	cardBundle := waitConsentCard(t, s, doneBundle)
	answerConsentCard(t, s, cardBundle.ID, false)
	awaitConsentResult(t, doneBundle)
	if got, _ := taskByID(s, "rt_2"); !got.Enabled || got.Prompt != "写周报" {
		t.Fatalf("denied bundled pause+edit mutated task: %+v", got)
	}

	// delete_routine executes directly with 0 cards even in an unattended session.
	delOut, err := s.runTool(t.Context(), "server", "unattended-1", "delete_routine", json.RawMessage(`{"id":"rt_2"}`))
	if err != nil || !strings.Contains(delOut, "Deleted") {
		t.Fatalf("delete_routine failed: out=%q err=%v", delOut, err)
	}
	if pending := s.pendingInteractions(); len(pending) != 0 {
		t.Fatalf("delete_routine created card: %+v", pending)
	}
	if _, ok := taskByID(s, "rt_2"); ok {
		t.Fatal("delete_routine did not delete rt_2")
	}

	// cancel_followup also executes directly with 0 cards even in an unattended session.
	setTasks(s, schedule.Task{ID: "fu_del", Title: "巡检", Prompt: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 30, At: time.Now().Add(30 * time.Minute), Enabled: true})
	cancelOut, err := s.runTool(t.Context(), "server", "unattended-1", "cancel_followup", json.RawMessage(`{"id":"fu_del"}`))
	if err != nil || !strings.Contains(cancelOut, "Cancelled") {
		t.Fatalf("cancel_followup failed: out=%q err=%v", cancelOut, err)
	}
	if pending := s.pendingInteractions(); len(pending) != 0 {
		t.Fatalf("cancel_followup created card: %+v", pending)
	}
	if _, ok := taskByID(s, "fu_del"); ok {
		t.Fatal("cancel_followup did not delete fu_del")
	}
}

// Case 6: One-off non-recurring schedule_followup stays cardless and unchanged.
func TestScheduleConsentOneOffFollowupUnchanged(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newStorelessService(t, f)
	setTasks(s)
	registerLiveSession(s, f, "server", "unattended-1")

	out, err := s.runTool(t.Context(), "server", "unattended-1", "schedule_followup", json.RawMessage(`{"at":"30m","title":"回看CI","prompt":"稍后回看一次 CI"}`))
	if err != nil || !strings.Contains(out, "Scheduled ") {
		t.Fatalf("one-off followup failed: out=%q err=%v", out, err)
	}
	if pending := s.pendingInteractions(); len(pending) != 0 {
		t.Fatalf("one-off followup created card: %+v", pending)
	}
	tasks := s.schedule().TasksView(t.Context(), nil)
	if len(tasks) != 1 || tasks[0].Repeat != schedule.RepeatOnce {
		t.Fatalf("expected one-off task, got %+v", tasks)
	}
}

// Case 7: Confirmation card reuses waitPreparedCard's 75s initial wait ->
// non-final WaitingText release -> retained 24h card -> late Allow / Expiry.
func TestScheduleConsentPreparedCardWaitDetachAndExpiry(t *testing.T) {
	t.Run("detaches after 75s keeping card pending and applies on late Allow", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			oldWait := approvalWaitingWindow
			approvalWaitingWindow = time.Hour
			t.Cleanup(func() { approvalWaitingWindow = oldWait })

			ft := newFleetTestNoStore(t)
			// A snapshot applied after the card resolved can leave a phone-ask waiter for it: withdraw it before the
			// bubble ends, or the bubble panics on the blocked goroutine and takes the package down.
			defer ft.s.askOnPhone(nil)
			preparedTestConversation(ft)
			setTasks(ft.s)
			registerLiveSession(ft.s, ft.f, "mac", "s1")

			done := startConsentToolCall(context.Background(), ft.s, "mac", "s1", "schedule_routine", map[string]any{
				"title": "晚间总结", "prompt": "总结今天的工作", "time": "21:00",
			})
			ft.waitPending(1)

			// Before 75s: task is not created yet.
			if tasks := ft.s.schedule().TasksView(context.Background(), nil); len(tasks) != 0 {
				t.Fatalf("task created before approval: %+v", tasks)
			}

			// After approvalInitialWait (75s): tool call detaches cleanly with WaitingText, card remains pending.
			elapse(approvalInitialWait + time.Second)
			first := awaitConsentResult(t, done)
			if first.err != nil || first.out != approvalops.WaitingText {
				t.Fatalf("after 75s: got (%q, %v), want WaitingText", first.out, first.err)
			}
			pending := ft.s.pendingInteractions()
			if len(pending) != 1 || pending[0].ToolName != "schedule_routine" {
				t.Fatalf("expected retained pending card, got %+v", pending)
			}
			if tasks := ft.s.schedule().TasksView(context.Background(), nil); len(tasks) != 0 {
				t.Fatalf("task created on detach: %+v", tasks)
			}

			// Late owner Allow applies the creation.
			allow := true
			if err := ft.s.resolve(pending[0].ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatalf("late Allow failed: %v", err)
			}
			ft.waitPending(0)
			tasks := ft.s.schedule().TasksView(context.Background(), nil)
			if len(tasks) != 1 || tasks[0].Title != "晚间总结" || tasks[0].Time != "21:00" {
				t.Fatalf("late Allow did not create routine: %+v", tasks)
			}
		})
	})

	t.Run("expires after waiting window with no change", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			oldWait := approvalWaitingWindow
			approvalWaitingWindow = 2 * time.Minute
			t.Cleanup(func() { approvalWaitingWindow = oldWait })

			ft := newFleetTestNoStore(t)
			// A snapshot applied after the card resolved can leave a phone-ask waiter for it: withdraw it before the
			// bubble ends, or the bubble panics on the blocked goroutine and takes the package down.
			defer ft.s.askOnPhone(nil)
			preparedTestConversation(ft)
			setTasks(ft.s)
			registerLiveSession(ft.s, ft.f, "mac", "s1")

			done := startConsentToolCall(context.Background(), ft.s, "mac", "s1", "schedule_followup", map[string]any{
				"every": "30m", "title": "巡检", "prompt": "定时巡检",
			})
			ft.waitPending(1)

			elapse(approvalInitialWait + time.Second)
			first := awaitConsentResult(t, done)
			if first.err != nil || first.out != approvalops.WaitingText {
				t.Fatalf("after 75s: got (%q, %v), want WaitingText", first.out, first.err)
			}

			elapse(approvalWaitingWindow + time.Second)
			ft.waitPending(0)
			if tasks := ft.s.schedule().TasksView(context.Background(), nil); len(tasks) != 0 {
				t.Fatalf("expired card created task: %+v", tasks)
			}
		})
	})

	t.Run("stale concurrent edit is rejected on late Allow without overwriting", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s, schedule.Task{ID: "rt_stale", Title: "早报", Prompt: "原早报", Repeat: schedule.RepeatDaily, Time: "09:00", Enabled: true})
		registerLiveSession(s, f, "server", "chat-stale")

		done := startConsentToolCall(t.Context(), s, "server", "chat-stale", "schedule_routine", map[string]any{
			"id": "rt_stale", "time": "08:30", "prompt": "提议修改",
		})
		card := waitConsentCard(t, s, done)

		// Owner edits the routine concurrently before answering the card.
		sc := s.schedule().LoadSchedule(t.Context())
		sc.Mu.Lock()
		sc.Tasks[0].Time = "07:45"
		sc.Tasks[0].Prompt = "主人手改"
		sc.Mu.Unlock()

		// The stale Allow applies nothing, so the owner's answer is 410 approval_stale (#35410).
		if _, err := s.Action(t.Context(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: new(true)})}); !answerEnded(err, "approval_stale") {
			t.Fatalf("stale Allow answer = %v, want approval_stale", err)
		}
		if res := awaitConsentResult(t, done); res.err != nil || !strings.Contains(res.out, "stale") && !strings.Contains(res.out, "changed") {
			t.Fatalf("stale allow = (%q, %v), want the stale rejection message", res.out, res.err)
		}
		got, _ := taskByID(s, "rt_stale")
		if got.Time != "07:45" || got.Prompt != "主人手改" {
			t.Fatalf("stale approval overwrote concurrent owner edit: %+v", got)
		}
	})

	t.Run("combined routine consent and run_if shows pre-run command in one card", func(t *testing.T) {
		f := newFakeHub().withMachine()
		s := newStorelessService(t, f)
		setTasks(s)
		registerLiveSession(s, f, "server", "chat-runif")

		done := startConsentToolCall(t.Context(), s, "server", "chat-runif", "schedule_routine", map[string]any{
			"title":  "构建检查",
			"prompt": "检查构建结果",
			"cron":   "0 9 * * 1-5",
			"inbox":  "worthy",
			"until":  "2d",
			"run_if": map[string]any{"command": "test -f /tmp/ready"},
		})
		card := waitConsentCard(t, s, done)
		if !strings.Contains(card.Summary, "构建检查") || !strings.Contains(card.Summary, "test -f /tmp/ready") {
			t.Fatalf("card summary missing title or run_if command: %q", card.Summary)
		}
		answerConsentCard(t, s, card.ID, true)
		res := awaitConsentResult(t, done)
		if res.err != nil || !strings.Contains(res.out, "Saved ") {
			t.Fatalf("approved combined card failed: out=%q err=%v", res.out, res.err)
		}
		tasks := s.schedule().TasksView(t.Context(), nil)
		if len(tasks) != 1 || tasks[0].RunIf == nil || tasks[0].RunIf.Command != "test -f /tmp/ready" || tasks[0].Inbox != schedule.InboxWorthy {
			t.Fatalf("saved combined routine = %+v", tasks)
		}
	})
}
