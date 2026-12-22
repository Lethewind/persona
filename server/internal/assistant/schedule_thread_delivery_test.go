//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScheduleToolsAcceptDeliveryAnchor(t *testing.T) {
	for _, thread := range []assistantwire.FeishuThreadID{"", "omt_ci"} {
		s := newTestService(t, newFakeHub().withMachine())
		setTasks(s)
		setSettings(t, s, func(v *Settings) { v.Main, v.MachineID = "main", "server" })
		dest := schedule.TaskDelivery{Channel: channel.Feishu, ChatID: "oc_ci", ThreadID: thread}
		args, err := json.Marshal(map[string]any{"at": "30m", "title": "Build", "prompt": "Check build", "delivery": dest})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.runTool(schedule.WithSOTAOnce(t.Context()), "server", "main", "schedule_followup", args); err != nil {
			t.Fatal(err)
		}
		attestScheduleOwner(t, s, "server", "main")
		if _, err := runToolOn(s, "server", "main", "schedule_routine", map[string]any{"title": "Report", "prompt": "Write report", "time": "09:00", "user_requested": true, "push": "every", "delivery": dest}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.runTool(t.Context(), "server", "main", "schedule_routine", json.RawMessage(`{"title":"Bad","prompt":"Report","time":"09:00","delivery":{"channel":"unknown","chat_id":"oc_ci"}}`)); err == nil {
			t.Fatal("invalid destination accepted")
		}
		tasks := s.schedule().TasksView(t.Context(), nil)
		if len(tasks) != 2 {
			t.Fatalf("want a follow-up and a routine, got %d tasks", len(tasks))
		}
		for _, task := range tasks {
			if task.Delivery == nil || *task.Delivery != dest || task.SessionID == "main" || task.PushesOnlyAsked() {
				t.Fatalf("%s: delivery = %+v, session = %q, push = %q", task.Title, task.Delivery, task.SessionID, task.Push)
			}
		}
	}
}

func TestScheduledTaskGroupDelivery(t *testing.T) {
	needsLarkLayer(t)
	for _, tc := range []struct {
		name, thread          string
		pushes, denied, quiet bool
	}{
		{name: "private pushes off"},
		{name: "no duplicate digest", pushes: true},
		{name: "existing topic", thread: "om_origin_root"},
		{name: "group not opted in", pushes: true, denied: true},
		{name: "topic not opted in", thread: "om_origin_root", pushes: true, denied: true},
		{name: "quiet receipt", pushes: true, quiet: true},
		{name: "quiet topic", thread: "om_origin_root", pushes: true, quiet: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newThreadEnv(t, nil)
			e.features.Pushes = tc.pushes
			if tc.denied {
				e.chats = []string{"oc_private"}
			}
			x := newQuietFixture(t, e.s, e.f, func(task *schedule.Task) {
				task.Delivery = &schedule.TaskDelivery{Channel: channel.Feishu, ChatID: testChat, ThreadID: assistantwire.FeishuThreadID(tc.thread)}
			})
			if tc.quiet {
				if err := x.callQuiet(t, "All checks passed"); err != nil {
					t.Fatal(err)
				}
				x.end(x.done, quietUse("q1", schedule.ScheduleRunQuietTool), quietResult("q1", false), quietReply("All checks passed"))
				if !x.quiet(x.done) {
					t.Fatal("the completed run did not retain its quiet receipt")
				}
			} else {
				x.end(x.done, quietReply("Build passed"))
			}
			e.s.channelTurnEnded(t.Context(), "server", x.done.SessionID)
			if tc.denied || tc.quiet {
				e.s.feishuMirror(t.Context(), "server", x.done.SessionID)
				if got := e.f.appParams(AppFeishu, FeishuPost); len(got) != 0 {
					t.Fatalf("unexpected group or DM post: %+v", got)
				}
				return
			}
			posts := e.f.appParams(AppFeishu, FeishuPost)
			if len(posts) != 1 {
				t.Fatalf("want exactly one result, got %+v", posts)
			}
			p := posts[0]
			card, _ := p["card"].(string)
			if p["chat_id"] != testChat || p["reply_to"] != tc.thread || (p["in_thread"] == true) != (tc.thread != "") || p["no_detour"] != true || !strings.Contains(card, "Build passed") {
				t.Fatalf("wrong group card: %+v", p)
			}
			reply := topicEvent("om_more", "Which checks ran?")
			if tc.thread != "" {
				reply.Message.ThreadID = tc.thread
			} else {
				// The new topic's ID differs from the root message ID returned by the bot.
				reply.Message.RootID, reply.Message.ParentID = "om_post", "om_post"
			}
			e.deliver(reply)
			if h := onlyHandoff(t, e.f); h.machine != "server" || h.session != x.done.SessionID || !strings.Contains(h.text, "Which checks ran?") {
				t.Fatalf("reply routed to %+v", h)
			}
			if todos := e.list(); len(todos) != 0 {
				t.Fatalf("reply opened a to-do: %+v", todos)
			}
		})
	}
}

func TestBriefFallbackGroupDeliveryWithoutPrivatePushes(t *testing.T) {
	needsLarkLayer(t)
	needsBriefingModule(t)
	e := newThreadEnv(t, nil)
	task := schedule.Task{ID: "morning", Title: "Morning briefing", Facts: true, RunMachineID: "server", RunSessionID: "s-morning",
		Delivery: &schedule.TaskDelivery{Channel: channel.Feishu, ChatID: testChat}}
	setTasks(e.s, task)
	// A second occurrence failing before startup resolves to main. It cannot use either route.
	for i, sid := range []string{task.RunSessionID, "m1"} {
		e.features.Pushes = sid == "m1"
		run := schedule.ScheduleRun{RefID: task.ID, SessionID: sid, Due: briefFallbackFacts().At.AddDate(0, 0, i)}
		attachBriefFallback(e.s, sid, task.Title, false)
		e.s.briefFallback(t.Context(), run, task, Device{ID: "server", Name: "Server"})
	}
	posts := e.f.appParams(AppFeishu, FeishuPost)
	if len(posts) != 1 || posts[0]["chat_id"] != testChat || posts[0]["reply_to"] != "" {
		t.Fatalf("expected one top-level briefing card: %+v", posts)
	}
}

// A historical main-bound delivery must never redirect Sync or bind its topic to main (#25018).
func TestMainConversationDeliveryAnchorDoesNotHijackMainMirror(t *testing.T) {
	needsLarkLayer(t)
	e := newThreadEnv(t, nil)
	e.features.Sync = true
	e.f.setItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "Weather?"}, quietReply("It is sunny and 22C."))
	setTasks(e.s, schedule.Task{ID: "rt_main_anchor", Title: "Main follow-up", Prompt: "Check later",
		Repeat: schedule.RepeatOnce, Enabled: true, MachineID: "server", SessionID: "m1",
		Delivery: &schedule.TaskDelivery{Channel: channel.Feishu, ChatID: testChat, ThreadID: "om_origin_root"}})
	e.s.feishuMirror(t.Context(), "server", "m1")
	posts := e.f.appParams(AppFeishu, FeishuPost)
	if len(posts) != 1 {
		t.Fatalf("expected exactly one main mirror post, got %+v", posts)
	}
	post := posts[0]
	if _, group := post["chat_id"]; group || post["in_thread"] == true || post["no_detour"] == true || post["reply_to"] != "" {
		t.Fatalf("main conversation redirected to group: %+v", post)
	}
	if card, _ := post["card"].(string); !strings.Contains(card, "It is sunny and 22C.") {
		t.Fatalf("main DM card missing the main turn answer: %s", card)
	}
	reply := topicEvent("om_main_reply_1", "Continue from the main chat")
	reply.Message.ThreadID = "om_origin_root"
	e.deliver(reply)
	for _, h := range handoffs(e.f) {
		if h.session == "m1" && strings.Contains(h.text, "Continue from the main chat") {
			t.Fatalf("topic reply was routed into the main conversation via the hijacked binding: %+v", h)
		}
	}
}
