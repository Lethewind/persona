package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func sampleCatalog() assistantwire.ChatModelCatalog {
	a := proto.ExecutionSpec{Runtime: "claude", Channel: "connection-one", Model: "m1"}
	b := proto.ExecutionSpec{Runtime: "codex", Channel: "connection-two", Model: "m2"}
	cat := assistantwire.ChatModelCatalog{Current: b, Efforts: []string{"ultra", "auto", "high"}, Choices: []proto.CombinationVerdict{
		{Spec: a}, {Spec: b, Level: proto.CombinationBlocked, Alternatives: []proto.ExecutionSpec{a}},
	}}
	for _, name := range []string{"opus", "sonnet", "haiku", "fable", "claude", "agent", "compact", "help"} {
		cat.Aliases = append(cat.Aliases, assistantwire.ChatModelAlias{Name: name, Spec: a})
	}
	return cat
}

func TestModelCommand(t *testing.T) {
	cat := sampleCatalog()
	want := cat.Choices[0].Spec
	want.Effort = "ultra"
	for _, text := range []string{
		"／模型 ULTRA @connection-one m1 Claude -- high  value\nnext", // i18n-ignore: command input
		"/model claude m1 via:connection-one ultra\nhigh  value\nnext",
		"/fable ultra claude " + channelSelector(want.Channel) + " -- high  value\nnext",
		"/model ultra opus channel:" + channelSelector(want.Channel) + " -- high  value\nnext",
	} {
		c, ok := modelCommandFor(text, cat)
		if !ok || c.problem != "" || c.patch != want || c.body != "high  value\nnext" {
			t.Errorf("%q: %+v", text, c)
		}
	}
	for _, name := range []string{"fable", "opus", "sonnet", "haiku", "claude"} {
		c, ok := modelCommandFor("/"+name+" explain this", cat)
		if !ok || c.patch != (proto.ExecutionSpec{Runtime: "claude", Model: "m1"}) || c.body != "explain this" {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/rt", "／model", "/模型"} { // i18n-ignore: command input
		if c, ok := modelCommandFor(text, cat); !ok || !c.query {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/model reset", "/model default", "/模型 重置"} { // i18n-ignore: command input
		if c, ok := modelCommandFor(text, cat); !ok || !c.reset || c.problem != "" {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/agent", "/compact", "/plan", "/help", "/other", "//other", "// TODO", "ordinary"} {
		if _, ok := modelCommandFor(text, cat); ok {
			t.Fatal(text)
		}
	}
	for _, text := range []string{"//rt", "//model high", "//opus  hello"} {
		if c, ok := modelCommandFor(text, cat); !ok || !c.literal || c.body != text[1:] {
			t.Fatal(c)
		}
	}
	for _, text := range []string{"/model low", "/model bogus", "/model high auto", "/model high bogus -- hello", "/model reset m1", "/model @unknown", "/opus m2 -- hello", "/model -- hello", "/rt hello"} {
		if c, ok := modelCommandFor(text, cat); !ok || c.problem == "" {
			t.Fatalf("%q: %+v", text, c)
		}
	}
	cat.Aliases = append(cat.Aliases, assistantwire.ChatModelAlias{Name: "opus", Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "another", Model: "m3"}})
	if c, _ := modelCommandFor("/opus", cat); c.problem != conflictingModel {
		t.Fatal(c)
	}
	if c, _ := modelCommandFor("/opus @connection-one", cat); c.patch.Model != "m1" {
		t.Fatal(c)
	}
}

type modelChat struct {
	mediaErr error
	s        *Service
	ev       botcard.MessageEvent
	st       FeishuStatus
	notes    []string
	queries  []assistantwire.ChatModelQuery
	changes  []assistantwire.ChatModelSwitchReq
	outcome  assistantwire.ChatSwitchOutcome
}

func newModelChat(t *testing.T) *modelChat {
	f := newFakeHub()
	s := newTestService(t, f)
	m := &modelChat{s: s, outcome: assistantwire.ChatSwitched}
	s.lang = "en"
	s.ch().main = "main"
	s.chat().setBotCurrent(botTarget{Kind: targetMain})
	m.ev.Sender.SenderType, m.ev.Sender.SenderID.OpenID = "user", "owner"
	m.ev.Message.ChatType, m.ev.Message.ChatID, m.ev.Message.ThreadID = "group", testChat, testThread
	m.st = FeishuStatus{Owner: "owner", Features: FeishuFeatures{Main: true, Agents: true}, TopicSpaces: map[string]string{testChat: "sample"}}
	s.ch().catalog = func(q assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
		if q.IncludeListed || q.Candidate != "" {
			t.Fatal(q)
		}
		m.queries = append(m.queries, q)
		return sampleCatalog(), nil
	}
	s.ch().switchModel = func(q assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error) {
		if string(q.MessageID) != m.ev.Message.MessageID {
			t.Fatal(q)
		}
		m.changes = append(m.changes, q)
		a := sampleCatalog().Choices[0].Spec
		return assistantwire.ChatModelSwitchResult{Outcome: m.outcome, ReasonKey: "assistant-feishu_cards.model_cooling", Alternatives: []proto.ExecutionSpec{a, a, a, a}}, nil
	}
	f.answerApp(AppFeishu, FeishuText, func(raw json.RawMessage) (any, error) {
		var p struct{ Text string }
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		m.notes = append(m.notes, p.Text)
		return struct{}{}, nil
	})
	f.answerApp(AppFeishu, FeishuSave, func(json.RawMessage) (any, error) { return map[string]any{"path": "sample"}, m.mediaErr })
	f.answerApp(AppFeishu, FeishuResource, func(json.RawMessage) (any, error) {
		return map[string]any{"data": []byte("sample"), "mime": "image/png"}, m.mediaErr
	})
	return m
}

func (m *modelChat) send(text string, image bool) {
	msg := &m.ev.Message
	msg.MessageID += "x"
	if image {
		msg.MessageType = "post"
		msg.Content = fmt.Sprintf(`{"content":[[{"tag":"text","text":%q},{"tag":"img","image_key":"sample"}]]}`, text)
	} else {
		msg.MessageType = "text"
		msg.Content = fmt.Sprintf(`{"text":%q}`, text)
	}
	m.s.chat().feishuMessage(m.ev, m.st, "")
}

func TestModelFirstTopic(t *testing.T) {
	m := newModelChat(t)
	m.send("/rt", false)
	if len(m.notes) != 1 || len(m.queries) != 1 {
		t.Fatal(m.notes, m.queries)
	}
	q := m.queries[0].Target
	if q.Space != "sample" || q.MachineID != "server" || q.SessionID != "" {
		t.Fatal(q)
	}
	for _, part := range []string{"Unavailable", "→ claude", "/fable", "ultra", "m2"} {
		if !strings.Contains(m.notes[0], part) || strings.Contains(m.notes[0], "connection-") {
			t.Fatal(m.notes)
		}
	}
	m.send("/model high", false)
	m.send("/opus", false)
	if len(m.notes) != 3 || len(m.s.ch().started) != 0 || len(m.changes) != 0 {
		t.Fatal(m.notes, m.changes)
	}
	if _, ok := m.s.chat().topicSession(t.Context(), testChat, testThread); ok {
		t.Fatal("empty binding")
	}
	m.send("/model ultra m1 claude @connection-one hello", false)
	m.send("/fable", true)
	runs := m.s.ch().started
	if len(runs) != 2 || runs[0].start == nil || runs[0].start.Effort != "ultra" || stripContext(runs[0].text) != "hello" || runs[0].t.Space != "sample" || runs[1].start == nil || runs[1].start.Model != "m1" || len(runs[1].images) != 1 {
		t.Fatal(runs)
	}
	m.s.ch().startErr = i18n.Err("assistant-feishu_cards.model_signin")
	m.send("/opus hello", false)
	if _, ok := m.s.chat().topicSession(t.Context(), testChat, testThread); ok || !strings.Contains(m.notes[len(m.notes)-1], "Sign in") {
		t.Fatal(m.notes)
	}
}

func TestModelBoundDelivery(t *testing.T) {
	for _, outcome := range []assistantwire.ChatSwitchOutcome{assistantwire.ChatSwitched, assistantwire.ChatSwitching, assistantwire.ChatQueued, assistantwire.ChatRefused, "unknown"} {
		t.Run(string(outcome), func(t *testing.T) {
			m := newModelChat(t)
			m.s.chat().rememberTopicSession(t.Context(), testChat, testThread, botTarget{Kind: targetPersona, MachineID: "server", SessionID: "side"}, "")
			m.outcome = outcome
			m.send("/rt", false)
			m.send("/opus high -- hello", true)
			if len(m.notes) != 2 || len(m.changes) != 1 || m.changes[0].Target.SessionID != "side" || m.changes[0].Patch.Effort != "high" {
				t.Fatal(m.notes, m.changes)
			}
			runs := m.s.ch().started
			if outcome == assistantwire.ChatSwitched || outcome == assistantwire.ChatSwitching {
				if len(runs) != 1 || runs[0].start != nil || runs[0].rt.Session.SessionID != "side" || len(runs[0].images) != 1 || !strings.HasPrefix(stripContext(runs[0].text), "hello") {
					t.Fatal(runs)
				}
			} else if len(runs) != 0 || !strings.Contains(m.notes[1], "not sent") {
				t.Fatal(m.notes, runs)
			}
			if outcome == assistantwire.ChatRefused && (strings.Count(m.notes[1], "→") != 3 || strings.Contains(m.notes[1], "connection-one")) {
				t.Fatal(m.notes)
			}
		})
	}
}

func TestModelPrivateTarget(t *testing.T) {
	m := newModelChat(t)
	m.ev.Message.ChatType = "p2p"
	m.send("/model reset", false)
	m.ev.Message.ParentID = "parent"
	m.s.chat().rememberBotThread("parent", botTarget{Kind: targetPersona, SessionID: "side"}, "")
	m.send("/rt", false)
	m.send("/fable hello", false)
	m.send("//model high", false)
	m.send("/compact", false)
	if len(m.changes) != 2 || !m.changes[0].Reset || m.changes[0].Target.SessionID != "main" || m.changes[1].Target.SessionID != "side" || m.queries[1].Target.SessionID != "side" {
		t.Fatal(m.changes)
	}
	runs := m.s.ch().started
	if len(runs) != 3 || stripContext(runs[0].text) != "hello" || stripContext(runs[1].text) != "/model high" || stripContext(runs[2].text) != "/compact" {
		t.Fatal(runs)
	}
	m.ev.Message.ParentID = ""
	m.s.chat().setBotCurrent(botTarget{Kind: targetAgent, MachineID: "server", SessionID: "agent"})
	m.send("/model high", false)
	if len(m.s.ch().started) != 4 || len(m.changes) != 2 {
		t.Fatal(m.changes)
	}
}

func newModelTodo(t *testing.T) *modelChat {
	m := newModelChat(t)
	d := m.s.ch()
	d.todoOf = func(string, string) (assistantwire.ChatTodo, bool) {
		return assistantwire.ChatTodo{ID: "todo", Title: "Example task"}, true
	}
	d.sessions = map[string][]proto.Session{"server": {{SessionID: "side"}}}
	d.routes = []botTarget{{Kind: targetPersona, SessionID: "side"}}
	d.hello.Locale = "en"
	return m
}

func TestModelTodoDecision(t *testing.T) {
	m := newModelTodo(t)
	d := m.s.ch()
	var decisions, wakes, answers []string
	d.decision = func(_, text, _ string) string {
		decisions = append(decisions, text)
		return assistantwire.DecisionNoted
	}
	d.wakeText = func(text string) { wakes = append(wakes, text) }
	d.askAnswer = func(text string) (string, bool) { answers = append(answers, text); return "", false }
	m.send("/rt", false)
	m.send("/model high", false)
	m.send("/model unknown", false)
	if len(decisions) != 0 || len(d.started) != 0 || len(m.changes) != 1 {
		t.Fatal(decisions, d.started, m.changes)
	}
	m.send("/opus hello", false)
	m.send("//model hello", false)
	m.send("ordinary", false)
	want := []string{"hello", "/model hello", "ordinary"}
	if !slices.Equal(decisions, want) || !slices.Equal(wakes, want) || !slices.Equal(answers, want) || len(m.changes) != 2 || len(d.started) != len(want) {
		t.Fatal(decisions, wakes, answers, m.changes, d.started)
	}
	for i, r := range d.started {
		if r.rt.Session.SessionID != "side" || !strings.Contains(r.text, "Example task") || !strings.Contains(r.text, "recorded") || !strings.HasSuffix(stripContext(r.text), "\n"+want[i]) {
			t.Fatal(r)
		}
	}
	d.routes = append([]botTarget{{Kind: targetAgent, MachineID: "server", SessionID: "agent"}}, d.routes...)
	m.send("/model high", false)
	if len(decisions) != 4 || decisions[3] != "/model high" || len(m.changes) != 2 {
		t.Fatal(decisions, m.changes)
	}
}

func TestModelTodoAnswer(t *testing.T) {
	for _, fail := range []bool{false, true} {
		m := newModelTodo(t)
		d := m.s.ch()
		m.outcome = assistantwire.ChatSwitching
		closed, settled := false, false
		d.askAnswer = func(text string) (string, bool) { return "Answer: " + text, true }
		d.closeAsk = func(context.Context, string) error { closed = true; return nil }
		d.settleAsk = func(_ string, ok bool) {
			settled = true
			if ok == fail {
				t.Fatal(ok)
			}
		}
		if fail {
			d.startErr = errors.New("internal failure")
		}
		m.send("/opus yes", false)
		if !settled || closed == fail || len(d.started) != 1 || d.started[0].rt.Session.SessionID != "side" || stripContext(d.started[0].text) != "Answer: yes" {
			t.Fatal(closed, settled, d.started)
		}
		if strings.Contains(strings.Join(m.notes, " "), "internal failure") {
			t.Fatal(m.notes)
		}
	}
}

func TestModelTodoImage(t *testing.T) {
	m := newModelTodo(t)
	var decision string
	m.s.ch().decision = func(_, text, _ string) string { decision = text; return assistantwire.DecisionNoted }
	m.send("/opus hello", true)
	runs := m.s.ch().started
	if !strings.HasPrefix(decision, "hello") || len(runs) != 1 || len(runs[0].images) != 1 || runs[0].rt.Session.SessionID != "side" || !strings.Contains(runs[0].text, "Example task") {
		t.Fatal(decision, runs)
	}
}

func TestModelTodoWithheld(t *testing.T) {
	m := newModelTodo(t)
	d := m.s.ch()
	d.decision = func(_, text, _ string) string { t.Fatal(text); return "" }
	for _, o := range []assistantwire.ChatSwitchOutcome{assistantwire.ChatQueued, assistantwire.ChatRefused} {
		m.outcome = o
		m.send("/opus hello", true)
	}
	d.decision = func(_, text, _ string) string { return assistantwire.DecisionTodoGone }
	m.outcome = assistantwire.ChatSwitched
	m.send("/opus hello", false)
	if len(d.started) != 0 || len(m.changes) != 3 {
		t.Fatal(d.started, m.changes)
	}
}

func TestModelAliasChannels(t *testing.T) {
	cat := sampleCatalog()
	other := cat.Aliases[0]
	other.Spec.Channel = "another"
	cat.Aliases = append(cat.Aliases, other)
	cat.Choices = append(cat.Choices, proto.CombinationVerdict{Spec: other.Spec})
	for _, text := range []string{"/opus", "/model opus high"} {
		c, ok := modelCommandFor(text, cat)
		if !ok || c.problem != "" || c.patch.Channel != "" || c.patch.Model != "m1" || c.patch.Runtime != "claude" || c.body != "" || strings.HasSuffix(text, "high") != (c.patch.Effort == "high") {
			t.Fatal(c)
		}
	}
	other.Spec.Model = "m3"
	other.Spec.Channel = "third"
	cat.Aliases = append(cat.Aliases, other)
	cat.Choices = append(cat.Choices, proto.CombinationVerdict{Spec: other.Spec})
	if c, _ := modelCommandFor("/opus", cat); c.problem != conflictingModel {
		t.Fatal(c)
	}
	if c, _ := modelCommandFor("/opus @third", cat); c.patch.Channel != "third" || c.patch.Model != "m3" || c.problem != "" {
		t.Fatal(c)
	}
	if c, _ := modelCommandFor("/opus @connection-two", cat); c.problem != conflictingModel {
		t.Fatal(c)
	}
}

func TestModelAgyAlias(t *testing.T) {
	cat := sampleCatalog()
	cat.Aliases = append(cat.Aliases, assistantwire.ChatModelAlias{
		Name: "agy",
		Spec: proto.ExecutionSpec{Runtime: "agy", Channel: proto.NativeChannel("agy"), Model: "gemini-4-neon-high"},
	})
	for _, text := range []string{"/agy do the task", "/AGY do the task"} {
		c, ok := modelCommandFor(text, cat)
		if !ok || c.problem != "" {
			t.Fatalf("%s: ok=%v problem=%q", text, ok, c.problem)
		}
		if c.patch.Runtime != "agy" || c.patch.Model != "gemini-4-neon-high" || c.body != "do the task" {
			t.Fatalf("%s: %+v", text, c)
		}
	}
}

func TestModelBodyBoundary(t *testing.T) {
	cat := sampleCatalog()
	for text, body := range map[string]string{
		"/opus @Alice please check":        "@Alice please check",
		"/model high @dataclass usage":     "@dataclass usage",
		"/opus default config is broken":   "default config is broken",
		"/opus claude code is slow":        "claude code is slow",
		"/opus m2":                         "m2",
		"/opus high @connection-one hello": "hello",
	} {
		if c, ok := modelCommandFor(text, cat); !ok || c.problem != "" || c.body != body {
			t.Fatalf("%s: %+v", text, c)
		}
	}
	for _, text := range []string{"/model @unknown", "/model high @unknown -- hello", "/opus ch:unknown", "/model high via:unknown", "/model high channel:unknown"} {
		if c, _ := modelCommandFor(text, cat); c.problem != invalidModel {
			t.Fatalf("%s: %+v", text, c)
		}
	}
	if c, _ := modelCommandFor("／／model high", cat); !c.literal || c.body != "／model high" {
		t.Fatal(c)
	}
	m := newModelChat(t)
	for _, text := range []string{"/usr/local/bin", "/工作台", "/帮助", "/停止", "/agent"} { // i18n-ignore: command inputs
		m.send(text, false)
	}
	if len(m.queries) != 0 {
		t.Fatal(m.queries)
	}
}

func TestModelCatalogRows(t *testing.T) {
	cat := sampleCatalog()
	cat.Aliases = nil
	cat.Switching = true
	a, b := cat.Choices[0], cat.Choices[1]
	a.Spec.Effort = "low"
	b.Reasons = []proto.CombinationReason{{Text: "Sign in again."}}
	b.Alternatives = []proto.ExecutionSpec{a.Spec, a.Spec}
	cat.Choices = []proto.CombinationVerdict{a, b}
	for _, e := range []string{"medium", "high", "high"} {
		a.Spec.Effort = e
		b.Spec.Effort = e
		b.Alternatives = []proto.ExecutionSpec{a.Spec}
		cat.Choices = append(cat.Choices, a, b)
	}
	got := renderModelCatalog(i18n.Lang("en"), cat)
	for _, part := range []string{"low/medium/high", "Sign in again.", "Shortcuts: –", "Transferring"} {
		if strings.Count(got, part) != 1 {
			t.Fatalf("%s: %s", part, got)
		}
	}
	if strings.Count(got, "• ") != 2 || strings.Count(got, "→ ") != 3 || strings.Contains(got, "connection-") {
		t.Fatal(got)
	}
}

func TestModelSpaceTodoPolicy(t *testing.T) {
	m := newModelChat(t)
	m.st.TopicTodoModes = map[string]assistantwire.TopicTodoMode{testChat: assistantwire.TopicAlwaysTodo}
	m.ev.Message.RootID = "root"
	m.send("/opus hello", false)
	if len(m.queries) != 0 || len(m.s.ch().started) != 0 || len(m.notes) != 1 {
		t.Fatal(m.queries, m.notes)
	}
}

func TestModelMediaFailure(t *testing.T) {
	m := newModelChat(t)
	m.mediaErr = errors.New("private transport detail")
	m.send("/opus", true)
	if len(m.notes) != 1 || !strings.Contains(m.notes[0], "attachments") || strings.Contains(m.notes[0], "private transport detail") || strings.Contains(m.notes[0], "choice is unavailable") || len(m.s.ch().started) != 0 {
		t.Fatal(m.notes)
	}
	m.ev.Message.MessageID = "video"
	m.ev.Message.MessageType = "post"
	m.ev.Message.Content = `{"content":[[{"tag":"text","text":"/opus"},{"tag":"media","file_key":"sample"}]]}`
	m.s.chat().feishuMessage(m.ev, m.st, "")
	if len(m.queries) != 2 || len(m.notes) != 2 || !strings.Contains(m.notes[1], "attachments") || len(m.s.ch().started) != 0 {
		t.Fatal(m.notes, m.queries)
	}
}

func TestSpaceMediaAndModelUseResolvedComputerWithoutPinning(t *testing.T) {
	m := newModelChat(t)
	var order []string
	m.s.ch().resolve = func(target botTarget) (assistantwire.ChatResolved, error) {
		if target.SessionID != "" {
			return assistantwire.ChatResolved{Machine: target.MachineID, Session: proto.Session{SessionID: target.SessionID, MachineID: target.MachineID}}, nil
		}
		order = append(order, "resolve")
		return assistantwire.ChatResolved{Machine: "backup", IsNew: true}, nil
	}
	f := m.s.hub.(*fakeHub)
	capture := func(raw json.RawMessage) {
		var in struct {
			Machine string `json:"machine_id"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		order = append(order, in.Machine)
	}
	f.answerApp(AppFeishu, FeishuResource, func(raw json.RawMessage) (any, error) {
		capture(raw)
		return map[string]any{"data": []byte("sample"), "mime": "image/png"}, nil
	})
	f.answerApp(AppFeishu, FeishuSave, func(raw json.RawMessage) (any, error) {
		capture(raw)
		return map[string]any{"path": "/files/sample.pdf"}, nil
	})
	m.send("/opus", true)
	if !slices.Equal(order, []string{"resolve", "backup"}) || len(m.queries) != 1 || m.queries[0].Target.MachineID != "backup" {
		t.Fatal(order, m.queries)
	}
	m.ev.Message.MessageID = "file"
	m.ev.Message.MessageType = "file"
	m.ev.Message.Content = `{"file_key":"sample","file_name":"sample.pdf"}`
	m.s.chat().feishuMessage(m.ev, m.st, "")
	runs := m.s.ch().started
	if !slices.Equal(order, []string{"resolve", "backup", "resolve", "backup"}) || len(runs) != 2 || len(m.notes) != 0 {
		t.Fatal(order, runs, m.notes)
	}
	for _, run := range runs {
		if run.t.MachineID != "" || run.rt.Machine != "backup" || run.ext["thread"] != testThread {
			t.Fatal(run)
		}
	}
	if runs[0].start == nil || runs[0].start.Model != "m1" || !strings.Contains(runs[1].text, "/files/sample.pdf") {
		t.Fatal(runs)
	}
	m.s.chat().rememberTopicSession(t.Context(), testChat, testThread, botTarget{Kind: targetPersona, MachineID: "backup", SessionID: "bound"}, "")
	m.send("follow up", false)
	runs = m.s.ch().started
	if len(runs) != 3 || runs[2].rt.Machine != "backup" || runs[2].rt.Session.SessionID != "bound" || runs[2].rt.IsNew {
		t.Fatal(runs)
	}
}
