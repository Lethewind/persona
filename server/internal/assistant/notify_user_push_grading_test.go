//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/pushgrade"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type briefingFirstSendHub struct {
	Hub  Hub
	send func(DeviceCall) (json.RawMessage, error)
}

func (h *briefingFirstSendHub) deviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if call.Method == DeviceAssistantSend {
		return h.send(call)
	}
	return h.Hub.DeviceCall(ctx, call)
}

func TestNotifyUserDuringFirstScheduledBriefingSend(t *testing.T) {
	for _, tc := range []struct {
		name, launcher string
		fail           bool
	}{
		{name: "Claude preassigned session", launcher: "claude"},
		{name: "Claude start RPC failure clears round", launcher: "claude", fail: true},
		{name: "Codex native session", launcher: "codex"},
		{name: "Codex first turn RPC failure clears round", launcher: "codex", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := readyHub()
			fake.notifyResult = NotifyResult{OK: true, GradingBasis: assistantwire.GradingBasisScheduledBriefing}
			hub := &briefingFirstSendHub{Hub: fake}
			s := newTaskExecutionWaitService(t, fake, &hubOver{Hub: fake, deviceCall: hub.deviceCall}, "")
			task := schedule.Task{ID: "rt_first", Title: "First briefing", Prompt: "Summarize the queue",
				Repeat: schedule.RepeatDaily, Enabled: true, EveryRunNotice: true}
			task.NoticeGrant = task.NoticeBasis()
			setTasks(s, task)
			setModel(t, s, "task."+task.ID, ModelBinding{Provider: "launcher." + tc.launcher})

			const nativeSession = "briefing-native-session"
			var firstTurn proto.Item
			var sessionID string
			starts, sends := 0, 0
			fake.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{"items": []proto.Item{firstTurn}}, nil
			})
			hub.send = func(call DeviceCall) (json.RawMessage, error) {
				var params struct {
					SessionID    string               `json:"session_id"`
					NewSessionID string               `json:"new_session_id"`
					Text         string               `json:"text"`
					Source       *proto.MessageSource `json:"message_source"`
				}
				if err := json.Unmarshal(call.Params, &params); err != nil {
					t.Fatal(err)
				}
				if tc.launcher == "codex" && params.SessionID == "" {
					starts++
					if params.Text != "" || params.NewSessionID != "" {
						t.Fatalf("native thread must be created before sending its first prompt: %s", call.Params)
					}
					return json.RawMessage(`{"session_id":"briefing-native-session"}`), nil
				}
				sends++
				sessionID = params.NewSessionID
				if tc.launcher == "codex" {
					sessionID = params.SessionID
					if sessionID != nativeSession {
						t.Fatalf("first prompt went to %q", sessionID)
					}
				}
				if sessionID == "" || params.Text == "" {
					t.Fatalf("missing session id or first prompt: %s", call.Params)
				}
				firstTurn = proto.Item{Role: "user", Kind: proto.KindText,
					Text: prompts.MessageSourceText(params.Text, params.Source), TS: time.Now()}
				out, err := s.runTool(t.Context(), call.Device, sessionID, "notify_user", json.RawMessage(`{"title":"Ready","body":"Report complete","push_level":"P1"}`))
				if err != nil || !strings.Contains(out, "push_grading=scheduled_briefing") {
					t.Fatalf("first turn notify_user: %q (%v)", out, err)
				}
				if tc.fail {
					return nil, errors.New("first send failed")
				}
				return json.Marshal(map[string]string{"session_id": sessionID})
			}
			now := time.Now()
			sess, err := s.schedule().RunTask(task, now, now, true, false)
			if (err != nil) != tc.fail || sends != 1 || (starts == 1) != (tc.launcher == "codex") {
				t.Fatalf("launches %d, sends %d, session %+v, error %v", starts, sends, sess, err)
			}
			if tc.fail {
				if _, roundOK := s.schedule().LiveRound("server", sessionID, time.Now()); roundOK {
					t.Fatal("failed launch retained the scheduled round")
				}
			}
			if pushes := fake.pushed(); len(pushes) == 0 || !pushes[0].ScheduledBriefing {
				t.Fatalf("first turn sent without the exemption: %+v", pushes)
			}
		})
	}
}

func TestNotifyUserScheduledBriefingGrading(t *testing.T) {
	for _, tc := range []struct {
		name                                       string
		push                                       string
		every, facts, approved, live, mutate, want bool
	}{
		{name: "ordinary turn", every: true, approved: true},
		{name: "default schedule push", live: true},
		{name: "asked schedule push", push: schedule.PushAsked, live: true},
		{name: "owner-approved every", every: true, approved: true, live: true, want: true},
		{name: "unaudited push marker", every: true, live: true},
		{name: "mid-round edit cannot gain exemption", live: true, mutate: true},
		{name: "mid-round edit cannot rewrite approved snapshot", every: true, approved: true, live: true, mutate: true, want: true},
		{name: "built-in facts briefing", facts: true, live: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newFakeHub().withMachine()
			hub.ownModels = true
			s := newTestService(t, hub)
			task := schedule.Task{ID: "rt_report", Title: "Morning report", Prompt: "Read the queue", Enabled: true,
				Repeat: schedule.RepeatDaily, Push: tc.push, EveryRunNotice: tc.every, Facts: tc.facts}
			if tc.facts {
				task = schedule.TasksFrom(schedule.DefaultRoutines(s.lang(t.Context())), nil)[0]
			}
			if tc.approved {
				task.NoticeGrant = task.NoticeBasis()
			}
			setTasks(s, task)
			now := time.Now()
			if tc.live {
				s.schedule().NoteRound("server", "routine-conv", task.ID, task.GrantBasis(), now, task)
			}
			if tc.mutate {
				edited := task
				edited.EveryRunNotice = !tc.every
				edited.Title = "Changed while running"
				edited.NoticeGrant = edited.NoticeBasis()
				setTasks(s, edited)
			}
			hub.answerNode(DeviceSessionItems, func(string, json.RawMessage) (any, error) {
				return map[string]any{"items": []proto.Item{{Role: "user", Kind: proto.KindText,
					Text: prompts.MessageSourceText(task.Prompt, &proto.MessageSource{Kind: proto.SourcePatrol, Title: task.Title}),
					TS:   now}}}, nil
			})
			hub.notifyResult = NotifyResult{OK: true}
			if tc.want {
				hub.notifyResult.GradingBasis = assistantwire.GradingBasisScheduledBriefing
			}
			out, err := s.runTool(context.Background(), "server", "routine-conv", "notify_user", json.RawMessage(`{"title":"Ready","body":"Report complete","push_level":"P1"}`))
			if err != nil || len(hub.pushes) != 1 || hub.pushes[0].ScheduledBriefing != tc.want ||
				hub.pushes[0].Level != assistantwire.LevelP1 || strings.Contains(out, "push_grading=scheduled_briefing") != tc.want {
				t.Fatalf("answer %q, pushes %+v, error %v", out, hub.pushes, err)
			}
		})
	}
}

// When push grading or an attention mode held a notify_user notice, the tool answer tells the model honestly that the
// user was not alerted and the notice will neither be re-pushed nor automatically added to the briefing.
func TestNotifyUserHeldNoticeTellsModelHonestly(t *testing.T) {
	for _, tc := range []struct {
		locale         string
		mustContain    []string
		mustNotContain []string
	}{
		{
			locale:         "zh-Hans",
			mustContain:    []string{"拦下", "不会补发", "也不会自动进简报"},
			mustNotContain: []string{"已转成简报", "会出现在「等你处理」和简报里"},
		},
		{
			locale:         "en",
			mustContain:    []string{"Held by push grading or attention mode", "not be re-pushed", "not automatically included in the briefing"},
			mustNotContain: []string{"Moved to the briefing", "appears in “Needs you” and the briefing"},
		},
		{
			locale:         "ja",
			mustContain:    []string{"保留されました", "再送信", "ブリーフィングへの自動掲載もされません"},
			mustNotContain: []string{"ブリーフィングに回しました", "ブリーフィングに表示され"},
		},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.ownModels = true
			f.hello.Locale = tc.locale
			f.notifyResult = NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}
			s := newTestService(t, f)

			out, err := runTool(s, "routine-conv", "notify_user", map[string]any{
				"title": "Scheduled run finished", "body": "The nightly report is ready.",
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.mustContain {
				if !strings.Contains(out, want) {
					t.Errorf("locale %s: answer = %q, want substring %q", tc.locale, out, want)
				}
			}
			for _, banned := range tc.mustNotContain {
				if strings.Contains(out, banned) {
					t.Errorf("locale %s: answer = %q still contains misleading copy %q", tc.locale, out, banned)
				}
			}
			// The tool leaves the level empty for the hub; the hub (in real ln mode) levels a non-main conversation's notice
			// P1 and records the intercept that produced this held answer.
			if len(f.pushes) != 1 || f.pushes[0].Level != "" {
				t.Fatalf("pushed = %+v, want the one notify_user push with its level left empty", f.pushes)
			}
		})
	}
}

func TestNotifyUserAccountsForPush(t *testing.T) {
	for _, failure := range []error{nil, errors.New("push refused")} {
		f := newFakeHub().withMachine()
		f.ownModels, f.refuseNotify = true, failure
		s := newTestService(t, f)
		out, err := runTool(s, "main-conv", "notify_user", map[string]any{"title": "Done", "body": "PR merged", "push_level": "P0"})
		if (err != nil) != (failure != nil) {
			t.Fatalf("answer = %q, err = %v; refusal = %v", out, err, failure)
		}
		if failure == nil && (out != i18n.T(s.lang(t.Context()), "assistant-notify.dispatched_notice") || len(f.pushed()) != 1 || f.pushed()[0].Level != assistantwire.LevelP0) {
			t.Fatalf("urgent push changed: answer = %q, pushes = %+v", out, f.pushed())
		}
		if recs := getTestNotifications(t, s); len(recs) != 1 || recs[0].DeliveryFailed != (failure != nil) {
			t.Fatalf("notification ledger = %+v, refusal = %v", recs, failure)
		}
	}
}

// With no push_level named the tool must pass an empty level, not normalize it to P1: in ln mode the hub then levels
// it by conversation (the main conversation's ordinary notices still interrupt), and with ln mode off the hub derives
// P1 itself. Prefilling P1 here would make the hub's main-conversation rule unreachable (#7732).
func TestNotifyUserKeepsAnEmptyLevelForTheHub(t *testing.T) {
	f := newFakeHub().withMachine()
	f.ownModels = true
	s := newTestService(t, f)

	if _, err := runTool(s, "main-conv", "notify_user", map[string]any{
		"title": "Ready", "body": "The report is ready.",
	}); err != nil {
		t.Fatal(err)
	}
	if len(f.pushes) != 1 || f.pushes[0].Level != "" {
		t.Fatalf("pushed = %+v, want one notification whose level is left empty for the hub", f.pushes)
	}
}

// A notice the hub suppressed never interrupted the owner, so its turn stays background; one that went out promotes.
func TestNotifyUserPromotesOnlyWhenTheNoticeWentOut(t *testing.T) {
	for name, tc := range map[string]struct {
		res  NotifyResult
		want bool
	}{"held": {NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}, false},
		"muted":     {NotifyResult{OK: true, Reason: pushgrade.ReasonMuted}, false},
		"delivered": {NotifyResult{OK: true}, true}} {
		t.Run(name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.ownModels, f.notifyResult = true, tc.res
			s := newTestService(t, f)
			if err := s.holdPushes(t.Context(), "main-conv"); err != nil {
				t.Fatal(err)
			}
			if _, err := runTool(s, "main-conv", "notify_user", map[string]any{"title": "Ready", "body": "Ready."}); err != nil {
				t.Fatal(err)
			}
			s.supervise.mu.Lock()
			defer s.supervise.mu.Unlock()
			if err := s.loadSupervisionHoldsLocked(t.Context()); err != nil || s.supervise.holds["main-conv"].Visible != tc.want {
				t.Fatalf("promoted = %v (err %v), want %v", s.supervise.holds["main-conv"].Visible, err, tc.want)
			}
		})
	}
}
