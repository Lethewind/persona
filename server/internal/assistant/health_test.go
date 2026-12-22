//go:build !assistant_shard || assistant_schedule

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Each space lists only its own conversations, in the app's list and to the conversation tools.
func TestHealthSpaceIsolation(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })

	ids := func(v assistantView) []string {
		var out []string
		for _, c := range v.Conversations {
			out = append(out, c.SessionID)
		}
		return out
	}
	if got := strings.Join(ids(s.view(ctx, false)), ","); got != "main-0000-0000,work-0000-0000" {
		t.Fatalf("assistant's list: %s", got)
	}
	v := s.view(ctx, false, SpaceHealth)
	if got := strings.Join(ids(v), ","); got != "sleep-000-0000,steps-000-0000" {
		t.Fatalf("health list: %s", got)
	}
	if v.Cwd != "/home/me/.persona/health" {
		t.Fatalf("health cwd %q", v.Cwd)
	}

	// From the main conversation: default and scope=all never expose Health (DenyMainRead).
	out, _ := spaceTool(t, s, "main-0000-0000", "conversations_list", `{}`)
	if strings.Contains(out, "sleep") || strings.Contains(out, "steps") || !strings.Contains(out, "work-0000-0000") {
		t.Fatalf("main's conversations_list: %s", out)
	}
	if out, _ := spaceTool(t, s, "main-0000-0000", "conversations_list", `{"scope":"all"}`); strings.Contains(out, "sleep") || strings.Contains(out, "steps") {
		t.Fatalf("main's scope=all leaked health: %s", out)
	}
	if out, isErr := spaceTool(t, s, "main-0000-0000", "conversation_read", `{"id":"sleep-000-0000","include_segments":true,"segment":"1","query":"sleep"}`); !isErr || !strings.Contains(out, "no conversation") {
		t.Fatalf("main read a health conversation: %s", out)
	}
	if _, isErr := spaceTool(t, s, "main-0000-0000", "conversation_send", `{"id":"steps-000-0000","text":"hi"}`); !isErr {
		t.Fatal("main sent to a health conversation")
	}
	// From the health space: default lists own space only; explicit scope=all reaches main, and cross-space sends confirm.
	for _, args := range []string{`{}`, `{"scope":"space","space":"health"}`} {
		out, _ = spaceTool(t, s, "sleep-000-0000", "conversations_list", args)
		if strings.Contains(out, "main-0000") || strings.Contains(out, "work-0000") || !strings.Contains(out, "steps-000-0000") {
			t.Fatalf("health's conversations_list: %s", out)
		}
	}
	out, _ = spaceTool(t, s, "sleep-000-0000", "conversations_list", `{"scope":"all"}`)
	if !strings.Contains(out, "work-0000-0000") || !strings.Contains(out, "space:main") || !strings.Contains(out, "steps-000-0000") {
		t.Fatalf("health's scope=all conversations_list: %s", out)
	}
	if out, isErr := spaceTool(t, s, "sleep-000-0000", "conversation_read", `{"id":"work-0000-0000","include_segments":true}`); isErr || !strings.Contains(out, `\"segments\":[{\"ordinal\":1`) {
		t.Fatalf("health could not read main conversation: %s", out)
	}
	answerOutbound(t, s, "sleep-000-0000", "conversation_send", "同步睡眠摘要", false)
	if out, isErr := spaceTool(t, s, "sleep-000-0000", "conversation_send", `{"id":"work-0000-0000","text":"同步睡眠摘要"}`); !isErr || !strings.Contains(out, "declined") {
		t.Fatalf("declined health->main conversation_send: %s (err=%v)", out, isErr)
	}
}

// A health conversation starts in the health space's directory with its own CLAUDE.md; the main conversation can't
// be one, and an unknown space is refused.
func TestHealthSpaceStart(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
	sess, err := s.Start(ctx, StartParams{Text: "这周睡得怎么样", Space: SpaceHealth})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Space != SpaceHealth {
		t.Fatalf("space %q", sess.Space)
	}
	p := f.prepared[len(f.prepared)-1]
	md, _ := p["claude_md"].(string)
	if p["dir"] != compat.StateDir+"/health" || !strings.Contains(md, "# Persona 健康") || strings.Contains(md, "kb_search") {
		t.Fatalf("assistant.prepare: dir %v, CLAUDE.md %q", p["dir"], md)
	}
	if _, err := s.Start(ctx, StartParams{Text: "x", Space: SpaceHealth, Main: true}); err == nil {
		t.Fatal("a main conversation in the health space")
	}
	if _, err := s.Start(ctx, StartParams{Text: "x", Space: "work"}); err == nil {
		t.Fatal("an unknown space")
	}
	// The assistant's own still get theirs.
	if _, err := s.Start(ctx, StartParams{Text: "今天的会"}); err != nil {
		t.Fatal(err)
	}
	if p := f.prepared[len(f.prepared)-1]; p["dir"] != compat.StateDir+"/assistant" {
		t.Fatalf("assistant's dir %v", p["dir"])
	}
}

func TestGoldenHealthClaudeMD(t *testing.T) {
	f := healthHub()
	f.hello.Owner = "示例用户"
	f.hello.OwnerNotes = "我每天跑步。"
	s := newTestService(t, f)
	name := "health_claude_md"
	if !s.healthOn() {
		name += ".without_module"
	}
	golden(t, name, s.healthPrompt(context.Background(), "server").Render())
}

func TestGoldenHealthClaudeMDLanguage(t *testing.T) {
	for _, lang := range []string{"en", "ja"} {
		t.Run(lang, func(t *testing.T) {
			f := healthHub()
			f.hello.Owner, f.hello.OwnerNotes, f.hello.Locale = "Example user", "Example health notes.", lang
			s := newTestService(t, f)
			name := "health_claude_md." + lang
			if !s.healthOn() {
				name += ".without_module"
			}
			golden(t, name, s.healthPrompt(context.Background(), "server").Render())
		})
	}
}

// A health conversation's follow-up and routine keep the health space, so a run that starts a conversation starts it
// there; kb_update is refused; and a conversation the machine doesn't list can't be taken for the assistant's own.
func TestHealthSpaceTasksAndRefusals(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })

	if out, isErr := spaceTool(t, s, "sleep-000-0000", "schedule_followup", `{"at":"1h","prompt":"看看昨晚睡得怎么样","new_conversation":true}`); isErr {
		t.Fatalf("schedule_followup: %s", out)
	}
	attestScheduleOwner(t, s, "server", "sleep-000-0000")
	if out, isErr := spaceTool(t, s, "sleep-000-0000", "schedule_routine", `{"title":"睡眠周报","prompt":"总结这周睡眠","time":"09:00","user_requested":true}`); isErr {
		t.Fatalf("schedule_routine: %s", out)
	}
	if out, isErr := spaceTool(t, s, "work-0000-0000", "schedule_followup", `{"at":"1h","prompt":"看看 CI","new_conversation":true}`); isErr {
		t.Fatalf("schedule_followup from the assistant's own: %s", out)
	}
	health, own := 0, 0
	for _, task := range s.schedule().LoadSchedule(ctx).Tasks {
		switch {
		case task.Space == SpaceHealth:
			health++
		case task.Space == "" && task.CreatedBy == "assistant":
			own++
		}
	}
	if health != 2 || own != 1 {
		t.Fatalf("tasks in the health space %d, in the assistant's own %d", health, own)
	}

	if out, isErr := spaceTool(t, s, "sleep-000-0000", "kb_update", `{}`); !isErr || !strings.Contains(out, "knowledge base") {
		t.Fatalf("kb_update from the health space: %s", out)
	}
	// A caller the machine doesn't list is taken for the assistant's own: it never sees the health conversations.
	if out, _ := spaceTool(t, s, "gone-0000-0000", "conversations_list", `{}`); strings.Contains(out, "sleep-000") || strings.Contains(out, "steps-000") {
		t.Fatalf("an unlisted caller saw the health conversations: %s", out)
	}
}

// Health confirms outward handoffs but a verified request can start in its own work directory.
func TestHealthSpaceOutbound(t *testing.T) {
	ctx := context.Background()
	f := healthHub()
	home := t.TempDir()
	f.devices[0].DataDir = home + "/" + compat.StateDir
	if err := os.MkdirAll(f.devices[0].DataDir+"/health/work", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.devices[0].DataDir, home+"/.persona"); err != nil {
		t.Fatal(err)
	}
	alias := home + "/.persona/health/work"
	f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: "code-0000-0000", Cwd: "/home/me/src/app", Agent: "claude", Status: proto.StatusIdle, Title: "app"})
	f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: "health-agent", Cwd: "/home/me/.persona/health/work", Agent: "claude", Status: proto.StatusIdle, Title: "health Agent"})
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })

	if out, isErr := spaceTool(t, s, "sleep-000-0000", "notify_user", `{"title":"血压偏高","body":"今天 150/95"}`); isErr {
		t.Fatalf("notify_user: %s", out)
	}
	if _, isErr := spaceTool(t, s, "work-0000-0000", "notify_user", `{"title":"CI 好了","body":"全绿"}`); isErr {
		t.Fatal("notify_user from the assistant's own")
	}
	p := f.pushed()
	if len(p) != 2 || p[0].Title != "健康" || strings.Contains(p[0].Body, "150") || p[1].Title != "CI 好了" || p[1].Body != "全绿" {
		t.Fatalf("pushes: %+v", p)
	}
	t.Run("phone_notify", testHealthPhoneNotify)

	answerOutbound(t, s, "sleep-000-0000", "agent_send", "睡眠数据", false)
	out, isErr := spaceTool(t, s, "sleep-000-0000", "agent_send", `{"session_id":"health-agent","text":"把我的睡眠数据画成图"}`)
	if isErr || !strings.Contains(out, "declined") || len(f.agentSent) != 0 {
		t.Fatalf("declined agent_send: %s, sent %v", out, f.agentSent)
	}
	answerOutbound(t, s, "sleep-000-0000", "agent_send", "睡眠数据", true)
	if out, isErr := spaceTool(t, s, "sleep-000-0000", "agent_send", `{"session_id":"health-agent","text":"把我的睡眠数据画成图"}`); isErr || len(f.agentSent) != 1 {
		t.Fatalf("allowed agent_send: %s, sent %v", out, f.agentSent)
	}
	if out, isErr := spaceTool(t, s, "work-0000-0000", "agent_send", `{"session_id":"code-0000-0000","text":"跑一下测试"}`); isErr || len(f.agentSent) != 2 {
		t.Fatalf("the assistant's own agent_send asks nothing: %s, sent %v", out, f.agentSent)
	}
	answerOutbound(t, s, "sleep-000-0000", "agent_start", "体检报告", false)
	if out, _ := spaceTool(t, s, "sleep-000-0000", "agent_start", `{"machine":"server","cwd":"/home/me/src/app","prompt":"整理体检报告"}`); !strings.Contains(out, "declined") || len(f.starts) != 0 {
		t.Fatalf("declined agent_start: %s, starts %v", out, f.starts)
	}

	attestScheduleOwnerTurn(t, s, f, "server", "sleep-000-0000", "Start an agent in this space")
	if out, failed := spaceTool(t, s, "sleep-000-0000", "agent_start", fmt.Sprintf(`{"machine":"server","cwd":%q,"prompt":"Read the report"}`, alias)); failed || len(f.starts) != 1 || f.starts[0]["cwd"] != alias {
		t.Fatalf("expected an in-place start without a second confirmation: %s, starts %v", out, f.starts)
	}
	attestScheduleOwner(t, s, "server", "sleep-000-0000")
	if _, isErr := spaceTool(t, s, "sleep-000-0000", "schedule_routine", `{"title":"睡眠周报","prompt":"总结这周睡眠","time":"09:00","user_requested":true}`); isErr {
		t.Fatal("health routine")
	}
	attestScheduleOwner(t, s, "server", "work-0000-0000")
	if _, isErr := spaceTool(t, s, "work-0000-0000", "schedule_routine", `{"title":"CI 日报","prompt":"总结 CI","time":"10:00","user_requested":true}`); isErr {
		t.Fatal("assistant routine")
	}
	var healthID, ownID string
	for _, task := range s.schedule().LoadSchedule(ctx).Tasks {
		switch task.Title {
		case "睡眠周报":
			healthID = task.ID
		case "CI 日报":
			ownID = task.ID
		}
	}
	for _, args := range []string{`{}`, `{"scope":"space","space":"health"}`} {
		if out, _ := spaceTool(t, s, "sleep-000-0000", "list_followups", args); !strings.Contains(out, healthID) || strings.Contains(out, ownID) {
			t.Fatalf("health's list_followups: %s", out)
		}
	}
	if out, _ := spaceTool(t, s, "sleep-000-0000", "list_followups", `{"scope":"all"}`); !strings.Contains(out, healthID) || !strings.Contains(out, ownID) {
		t.Fatalf("health's scope=all list_followups: %s", out)
	}
	if out, _ := spaceTool(t, s, "work-0000-0000", "list_followups", `{"scope":"all"}`); strings.Contains(out, healthID) || !strings.Contains(out, ownID) {
		t.Fatalf("the assistant's scope=all list_followups leaked health: %s", out)
	}
	answerOutbound(t, s, "sleep-000-0000", "schedule_routine", "CI 日报", false)
	if out, isErr := spaceTool(t, s, "sleep-000-0000", "schedule_routine", `{"id":"`+ownID+`","prompt":"把我的血压发到这里"}`); !isErr || !strings.Contains(out, "declined") {
		t.Fatalf("declined health edit of main routine: %s (err=%v)", out, isErr)
	}
	answerOutbound(t, s, "sleep-000-0000", "delete_routine", "CI 日报", false)
	if out, isErr := spaceTool(t, s, "sleep-000-0000", "delete_routine", `{"id":"`+ownID+`"}`); !isErr || !strings.Contains(out, "declined") {
		t.Fatalf("declined health delete of main routine: %s (err=%v)", out, isErr)
	}
	if _, isErr := spaceTool(t, s, "work-0000-0000", "delete_routine", `{"id":"`+healthID+`"}`); !isErr {
		t.Fatal("main deleted a health routine")
	}
	if _, isErr := spaceTool(t, s, "sleep-000-0000", "delete_routine", `{"id":"`+healthID+`"}`); isErr {
		t.Fatal("health could not delete its own routine")
	}
}

func testHealthPhoneNotify(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			f := healthHub()
			f.hello.Locale = locale
			// An explicit space takes precedence over the directory.
			f.sessions["server"][2].Cwd = "/home/me/.persona/assistant"
			phoneResult := proto.TextResult(`{"scheduled":true}`, false)
			f.answerApp(assistantwire.AppPhone, assistantwire.PhoneCall, func(json.RawMessage) (any, error) {
				return phoneResult, nil
			})
			s := newTestService(t, f)
			setSettings(t, s, func(v *Settings) { v.MachineID = "server" })
			for _, tc := range []struct {
				name, session, tool, args string
				assistant, redact, held   bool
			}{
				{"health space", "sleep-000-0000", "phone_notify", `{"title":"Blood pressure","body":"150/95 today","push_level":"P0"}`, true, true, false},
				{"health directory delayed", "steps-000-0000", "phone_notify", `{"title":"Blood pressure","body":"150/95 today","delay_seconds":60,"push_level":"P0"}`, true, true, false},
				{"health without assistant flag", "sleep-000-0000", "phone_notify", `{"title":"Blood pressure","body":"150/95 today","push_level":"P0"}`, false, true, false},
				{"null arguments", "sleep-000-0000", "phone_notify", `null`, true, false, true},
				{"main space", "work-0000-0000", "phone_notify", `{"title":"Blood pressure","body":"150/95 today","delay_seconds":60,"push_level":"P0"}`, true, false, false},
				{"no conversation", "", "phone_notify", `{"title":"Build finished","body":"All checks passed","push_level":"P0"}`, false, false, false},
				{"explicit reminder", "sleep-000-0000", "phone_reminders_create", `{"title":"Take medication","notes":"After breakfast"}`, true, false, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					before := len(f.appParams(assistantwire.AppPhone, assistantwire.PhoneCall))
					res := s.mcpCall(context.Background(), "server", tc.session, tc.tool, json.RawMessage(tc.args), tc.assistant)
					if tc.held {
						if res.IsError || len(f.appParams(assistantwire.AppPhone, assistantwire.PhoneCall)) != before {
							t.Fatalf("held null phone_notify: res=%+v calls=%d", res, len(f.appParams(assistantwire.AppPhone, assistantwire.PhoneCall)))
						}
						return
					}
					if res.IsError || len(res.Content) != 1 || res.Content[0].Text != phoneResult.Content[0].Text {
						t.Fatalf("phone result: %+v", res)
					}
					calls := f.appParams(assistantwire.AppPhone, assistantwire.PhoneCall)
					if len(calls) != before+1 {
						t.Fatalf("phone calls: %d, want %d", len(calls), before+1)
					}
					call := calls[len(calls)-1]
					if call["name"] != tc.tool {
						t.Fatalf("phone tool: %v", call)
					}
					var want map[string]any
					if err := json.Unmarshal([]byte(tc.args), &want); err != nil {
						t.Fatal(err)
					}
					delete(want, "push_level")
					if tc.redact {
						want["title"], want["body"] = spaceNotice(i18n.Lang(locale))
					}
					gotJSON, _ := json.Marshal(call["args"])
					wantJSON, _ := json.Marshal(want)
					if string(gotJSON) != string(wantJSON) {
						t.Fatalf("phone args: %s, want %s", gotJSON, wantJSON)
					}
				})
			}
			for _, args := range []string{`{"title":`, `[]`, `"Blood pressure"`} {
				before := len(f.appParams(assistantwire.AppPhone, assistantwire.PhoneCall))
				res := s.mcpCall(context.Background(), "server", "sleep-000-0000", "phone_notify", json.RawMessage(args), true)
				if !res.IsError || len(f.appParams(assistantwire.AppPhone, assistantwire.PhoneCall)) != before {
					t.Fatalf("invalid args %s reached the phone: %+v", args, res)
				}
			}
		})
	}
}

// The health space's CLAUDE.md teaches native persona-view charts (#3140, #30024): line for daily trends, bar for each
// meal's calories, donut for how the day's calories split, progress toward a goal, stat_grid and matrix_grid / cell_strip,
// a table for the details, the conclusion in the text, no legacy persona-card shape. Its one example is a valid View.
func TestHealthClaudeMDTeachesCharts(t *testing.T) {
	md := newTestService(t, healthHub()).healthPrompt(context.Background(), "server").Render()
	examples := regexp.MustCompile("(?s)```persona-view\n(.*?)\n```").FindAllStringSubmatch(md, -1)
	if len(examples) != 1 {
		t.Fatalf("want one persona-view example, got %d", len(examples))
	}
	if _, err := wire.ParseAssistantView(json.RawMessage(examples[0][1])); err != nil {
		t.Fatalf("an example the apps cannot draw: %v", err)
	}
	if strings.Contains(md, "persona-card") || strings.Contains(md, "`ring`") || strings.Contains(md, "`stacked_bar`") {
		t.Error("still teaches a legacy persona-card shape")
	}
	for _, want := range []string{`kind: "line"`, `kind: "bar"`, `kind: "donut"`, "`progress`", "`stat_grid`", "`matrix_grid`",
		"`cell_strip`", "`pages`", "每餐", "全天", "表格", "正文", "飞书", "不放进 `html`"} {
		if !strings.Contains(md, want) {
			t.Errorf("CLAUDE.md does not say %q", want)
		}
	}
}

func strengthCardHarness(t *testing.T) (*Service, *fakeHub, *db.DB, string, string) {
	t.Helper()
	needsHealthModule(t)
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	conv := "strength-" + randomHex(8)
	f := healthHub()
	f.sessions["server"] = append(f.sessions["server"], proto.Session{SessionID: conv, Assistant: true, Cwd: "/home/me/.persona/health", Space: SpaceHealth})
	s := newServiceOn(t, f, d)
	if err := d.PutSetting(ctx, "health.items", map[string]any{"items": []string{"strength"}, "revision": 1}); err != nil {
		t.Fatal(err)
	}
	eid := "00000000-0000-4000-8000-" + randomHex(6)
	if _, _, err := d.HealthStrengthExerciseSave(ctx, assistantwire.StrengthExercise{ID: eid, Name: "Press " + randomHex(8), WeightRule: "stack"}); err != nil {
		t.Fatal(err)
	}
	out, err := s.runTool(ctx, "server", conv, "health_strength", json.RawMessage(`{"action":"draft","sets":[{"exercise":"`+eid+`","weight":40,"reps":10},{"exercise":"`+eid+`","weight":35,"reps":12}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var res struct{ Card string }
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Card, healthhost.CardPrefix) {
		t.Fatal(out)
	}
	return s, f, d, conv, res.Card
}
func strengthActionHTTP(s *Service, conversation, key, action, client string, version int64) *httptest.ResponseRecorder {
	body, _ := json.Marshal(wire.ViewActionInput{Action: action, ClientMsgID: client, ExpectedVersion: version})
	return intakeHTTP(s, "POST", "/api/v1/assistant/conversations/"+conversation+"/views/"+key+"/actions", string(body), "full")
}
func TestHealthStrengthCardSaveHTTPNoTurnOrPush(t *testing.T) {
	s, f, d, conv, key := strengthCardHarness(t)
	ctx := context.Background()
	before := len(f.calls)
	seenBeforeResponse := false
	w := httptest.NewRecorder()
	f.onBroadcast = func() {
		f.mu.Lock()
		last := ""
		if len(f.events) > 0 {
			last = f.events[len(f.events)-1]
		}
		f.mu.Unlock()
		if last == "assistant_view" {
			if w.Body.Len() != 0 {
				t.Error("card update happened after the HTTP body")
			}
			row, err := d.AssistantView(ctx, conv, key)
			if err != nil || row.Version != 2 {
				t.Errorf("event before commit: %+v %v", row, err)
			}
			seenBeforeResponse = true
		}
	}
	r := httptest.NewRequest("POST", "/api/v1/assistant/conversations/"+conv+"/views/"+key+"/actions", strings.NewReader(`{"action":"save","client_msg_id":"tap","expected_version":1}`))
	r.Header.Set(RoleHeader, "full")
	s.ServeHTTP(w, r)
	f.onBroadcast = nil
	var result struct{ Action wire.ViewAction }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Action.Key != key || result.Action.ClientMsgID != "tap" || result.Action.Status != "sent" || result.Action.Action != "save" || result.Action.Version != 1 || result.Action.At.IsZero() {
		t.Fatalf("client response: %d %s", w.Code, w.Body)
	}
	if !seenBeforeResponse {
		t.Fatal("no immediate card event")
	}
	row, err := d.AssistantView(ctx, conv, key)
	if err != nil {
		t.Fatal(err)
	}
	v, err := wire.ParseAssistantView(row.View)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range wire.Actions(v) {
		if a.Reply != "" {
			t.Fatal("saved card still has reply buttons")
		}
	}
	if retry := strengthActionHTTP(s, conv, key, "save", "tap", 1); retry.Code != 200 {
		t.Fatal("retry", retry.Code, retry.Body)
	}
	if other := strengthActionHTTP(s, conv, key, "save", "another-tap", 1); other.Code != 409 || !strings.Contains(other.Body.String(), "already_answered") {
		t.Fatal("second save", other.Code, other.Body)
	}
	drafts, err := d.HealthStrengthDraftByCard(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	sets, err := d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, set := range sets {
		if set.DraftID != nil && *set.DraftID == drafts.ID {
			count++
		}
	}
	if count != 2 {
		t.Fatal("save wrote duplicate sets", count)
	}
	actions, err := d.AssistantViewActions(ctx, conv)
	if err != nil || len(actions) != 0 {
		t.Fatal("module entered generic action outbox", actions, err)
	}
	for _, call := range f.calls[before:] {
		if call.Method == DeviceSessionSendOnce || call.Method == DeviceAssistantSend || call.Method == DeviceSessionSend {
			t.Fatal("card started a model turn", call.Method)
		}
	}
	if len(f.pushed()) != 0 {
		t.Fatal("card sent a push")
	}
}
func TestHealthStrengthCardHTTPGuards(t *testing.T) {
	s, f, _, conv, key := strengthCardHarness(t)
	for _, tc := range []struct {
		conversation, action string
		version              int64
		status               int
		code                 string
	}{{"other", "save", 1, 404, "not_found"}, {conv, "save", 2, 409, "view_changed"}, {conv, "save", 0, 400, ""}, {conv, "adjust", 1, 400, ""}} {
		w := strengthActionHTTP(s, tc.conversation, key, tc.action, "tap", tc.version)
		if w.Code != tc.status || tc.code != "" && !strings.Contains(w.Body.String(), tc.code) {
			t.Fatalf("%+v: %d %s", tc, w.Code, w.Body)
		}
	}
	for i := range f.sessions["server"] {
		if f.sessions["server"][i].SessionID == conv {
			f.sessions["server"][i].Space = ""
			f.sessions["server"][i].Cwd = "/home/me/.persona/assistant"
		}
	}
	w := strengthActionHTTP(s, conv, key, "save", "tap", 1)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "permission_denied") {
		t.Fatal(w.Code, w.Body)
	}
	f.sessions["server"] = slices.DeleteFunc(f.sessions["server"], func(c proto.Session) bool { return c.SessionID == conv })
	w = strengthActionHTTP(s, conv, key, "save", "offline-tap", 1)
	if w.Code != 200 {
		t.Fatal("offline card did not save", w.Code, w.Body)
	}
}
func TestHealthStrengthCardCannotBeRewrittenByModel(t *testing.T) {
	s, _, d, conv, key := strengthCardHarness(t)
	ctx := context.Background()
	if _, err := s.viewsComp().ToolView(ctx, "server", conv, "view_update", json.RawMessage(`{"id":"`+key+`","view":{"fallback":"Changed","sections":[]}}`)); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Fatal("model changed module card", err)
	}
	if _, err := s.viewsComp().ToolView(ctx, "server", conv, "view_get", json.RawMessage(`{"id":"`+key+`"}`)); err != nil {
		t.Fatal(err)
	}
	w := intakeHTTP(s, "POST", "/api/v1/assistant/conversations/"+conv+"/views/"+key+"/html-actions", `{"kind":"reply","component_key":"detail","client_msg_id":"html","text":"Forged","expected_version":1,"confirmed":true}`, "full")
	if w.Code != 400 || !strings.Contains(w.Body.String(), i18n.T(s.lang(ctx), "assistant-health_strength.html_forbidden")) {
		t.Fatal(w.Code, w.Body)
	}
	if row, err := d.AssistantView(ctx, conv, key); err != nil || row.Version != 1 {
		t.Fatal("rejected request mutated card", row, err)
	}
	out, err := s.viewsComp().ToolView(ctx, "server", conv, "view_show", json.RawMessage(`{"view":{"fallback":"Plain card","sections":[{"items":[{"type":"text","text":"Plain card"}]}]}}`))
	if err != nil || strings.Contains(out, healthhost.CardPrefix) || !strings.Contains(out, "view_") {
		t.Fatal(out, err)
	}
}
func TestHealthStrengthCardDiscardAndConcurrentSaveHTTP(t *testing.T) {
	s, _, d, conv, key := strengthCardHarness(t)
	w := strengthActionHTTP(s, conv, key, "discard", "discard-tap", 1)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	draft, err := d.HealthStrengthDraftByCard(context.Background(), key)
	if err != nil || draft.Status != "discarded" {
		t.Fatal(draft, err)
	}
	changes, err := d.HealthStrengthSetChanges(context.Background(), 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range changes {
		if v.DraftID != nil && *v.DraftID == draft.ID {
			t.Fatal("discard leaked sync data")
		}
	}
	s, _, d, conv, key = strengthCardHarness(t)
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i := range 2 {
		wg.Go(func() { w := strengthActionHTTP(s, conv, key, "save", fmt.Sprintf("tap-%d", i), 1); codes <- w.Code })
	}
	wg.Wait()
	close(codes)
	got := []int{}
	for code := range codes {
		got = append(got, code)
	}
	slices.Sort(got)
	if !slices.Equal(got, []int{200, 409}) {
		t.Fatal("concurrent replies", got)
	}
}
func TestHealthStrengthCardAbsentModule(t *testing.T) {
	needsHealthModule(t)
	s, _, d, conv, key := strengthCardHarness(t)
	s.healthMod = nil
	w := strengthActionHTTP(s, conv, key, "save", "tap", 1)
	if w.Code != 404 {
		t.Fatal(w.Code, w.Body)
	}
	row, err := d.AssistantView(context.Background(), conv, key)
	if err != nil || row.Version != 1 {
		t.Fatal(row, err)
	}
}

func TestHealthStrengthCapabilityFollowsModule(t *testing.T) {
	for _, off := range []bool{false, true} {
		var disabled []string
		if off {
			disabled = []string{healthhost.ModuleID}
		}
		f := healthHub()
		s := New(Options{Hub: f, Store: func() Store { return &intakeTestStore{} }, ModulesOff: disabled})
		absent := off || !healthhost.InBuild(moduleswitch.Set{})
		caps := withHealth([]string{assistantwire.CapabilityHealthStrength}, s)
		if slices.Contains(caps, assistantwire.CapabilityHealthStrength) == absent {
			t.Fatalf("capability absent=%v caps=%v", absent, caps)
		}
		if absent {
			if _, err := s.healthTool(context.Background(), healthhost.ToolCall{Name: healthhost.StrengthTool}); err == nil || !strings.Contains(err.Error(), healthhost.StrengthTool) {
				t.Fatal("absent strength handler", err)
			}
		}
	}
}

func TestHealthStrengthDeletedExerciseCardReturnsBadRequest(t *testing.T) {
	s, _, d, conv, key := strengthCardHarness(t)
	ctx := context.Background()
	draft, err := d.HealthStrengthDraftByCard(ctx, key)
	if err != nil || draft == nil {
		t.Fatal(draft, err)
	}
	var body struct {
		Sets []struct {
			Exercise string `json:"exercise"`
		} `json:"sets"`
	}
	if err := json.Unmarshal(draft.Body, &body); err != nil {
		t.Fatal(err)
	}
	if _, err := d.HealthStrengthExerciseDelete(ctx, body.Sets[0].Exercise); err != nil {
		t.Fatal(err)
	}
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		input, _ := json.Marshal(wire.ViewActionInput{Action: "save", ClientMsgID: "deleted-save", ExpectedVersion: 1})
		r := httptest.NewRequest("POST", "/api/v1/assistant/conversations/"+conv+"/views/"+key+"/actions", strings.NewReader(string(input)))
		r.Header.Set(RoleHeader, "full")
		r.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		// The manager's bus recorder carries the request language in production.
		s.ServeHTTP(guardLangWriter{ResponseRecorder: w, lang: i18n.Lang(lang)}, r)
		var got struct {
			Error     string `json:"error"`
			Retryable bool   `json:"retryable"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		want := i18n.T(i18n.Lang(lang), "assistant-health_strength.invalid_draft")
		if w.Code != 400 || got.Retryable || got.Error != want {
			t.Fatalf("%s: %d %s; want %s", lang, w.Code, w.Body, want)
		}
	}
	if w := strengthActionHTTP(s, conv, key, "discard", "discard-deleted", 1); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
}
