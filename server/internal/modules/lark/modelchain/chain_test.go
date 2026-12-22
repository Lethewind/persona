package modelchain_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modules/lark"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	owner  = "ou_owner"
	chatID = "oc_topic"
	thread = "omt_topic"
)

type note struct {
	to      assistantwire.ChannelTarget
	replyTo string
	text    string
}

type start struct {
	target assistantwire.ChatTarget
	text   string
	spec   *proto.ExecutionSpec
}

type fakeHost struct {
	lark.Host
	t *testing.T

	mu       sync.Mutex
	settings map[string]json.RawMessage
	notes    []note
	starts   []start
	queries  []assistantwire.ChatModelQuery
	switches []assistantwire.ChatModelSwitchReq

	status       assistantwire.FeishuStatus
	catalog      assistantwire.ChatModelCatalog
	catalogErr   error
	switchResult assistantwire.ChatModelSwitchResult
	switchErr    error
	allowedErr   error
}

func newHost(t *testing.T) *fakeHost {
	t.Helper()
	h := &fakeHost{
		t:        t,
		settings: map[string]json.RawMessage{},
		status: assistantwire.FeishuStatus{
			Enabled: true,
			Ready:   true,
			Owner:   owner,
			Features: assistantwire.FeishuFeatures{
				Main:   true,
				Agents: true,
			},
			TopicTodoModes: map[string]assistantwire.TopicTodoMode{chatID: assistantwire.TopicAnswerOnly},
		},
		switchResult: assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatSwitched},
	}
	h.catalog = assistantwire.ChatModelCatalog{
		Current: proto.ExecutionSpec{Runtime: "claude", Channel: "first", Model: "m1", Effort: "high"},
		Efforts: []string{"high"},
		Choices: []proto.CombinationVerdict{{Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "first", Model: "m1"}}},
		Aliases: []assistantwire.ChatModelAlias{{
			Name: "sonnet",
			Spec: proto.ExecutionSpec{Runtime: "claude", Channel: "second", Model: "m2"},
		}},
	}
	return h
}

func (h *fakeHost) Hello(context.Context) assistantwire.Hello {
	return assistantwire.Hello{Locale: "en", Owner: owner, AssistantName: "Persona"}
}
func (h *fakeHost) AnswerLanguage(string) string                                    { return "en" }
func (h *fakeHost) Lang(context.Context) i18n.Lang                                  { return i18n.Lang("en") }
func (h *fakeHost) Logf(format string, args ...any)                                 { h.t.Logf(format, args...) }
func (h *fakeHost) RunCtx() context.Context                                         { return context.Background() }
func (h *fakeHost) Now() time.Time                                                  { return time.Unix(1_800_000_000, 0) }
func (h *fakeHost) ChatNow() time.Time                                              { return h.Now() }
func (h *fakeHost) PostNow() time.Time                                              { return h.Now() }
func (h *fakeHost) Timings() (map[string]time.Duration, map[string][]time.Duration) { return nil, nil }
func (h *fakeHost) NoReplyCommand(string) bool                                      { return false }
func (h *fakeHost) ConclusionQuestion(context.Context, *botcard.MessageEvent, *botcard.Content, assistantwire.FeishuFeatures) bool {
	return false
}
func (h *fakeHost) AcceptReply(context.Context, string, string, bool, string, string) bool {
	return false
}
func (h *fakeHost) ApproveOwnerAction(context.Context, botcard.MessageEvent, string, string) bool {
	return false
}
func (h *fakeHost) EnsureTodosLoaded(context.Context) error { return nil }
func (h *fakeHost) TodoOfThread(string, string) (assistantwire.ChatTodo, bool) {
	return assistantwire.ChatTodo{}, false
}

func (h *fakeHost) Setting(_ context.Context, key string, out any) (bool, error) {
	h.mu.Lock()
	raw, ok := h.settings[key]
	h.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (h *fakeHost) PutSetting(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.settings[key] = raw
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) Call(ctx context.Context, method string, params, out any) error {
	return h.CallApp(ctx, assistantwire.AppFeishu, method, params, out)
}

func (h *fakeHost) CallApp(_ context.Context, _, method string, _ any, out any) error {
	if method != assistantwire.FeishuStatusGet {
		return nil
	}
	st, ok := out.(*assistantwire.FeishuStatus)
	if !ok {
		return errors.New("status output has the wrong type")
	}
	h.mu.Lock()
	*st = h.status
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) Note(_ context.Context, to assistantwire.ChannelTarget, replyTo, text string) {
	h.mu.Lock()
	h.notes = append(h.notes, note{to: to, replyTo: replyTo, text: text})
	h.mu.Unlock()
}

func (h *fakeHost) Allowed(i18n.Lang, assistantwire.FeishuFeatures, assistantwire.ChatTarget) error {
	return h.allowedErr
}

func (h *fakeHost) ResolveTarget(_ context.Context, target assistantwire.ChatTarget) (assistantwire.ChatResolved, error) {
	resolved := assistantwire.ChatResolved{Machine: "server", Main: target.Kind == assistantwire.ChatMain}
	if target.Space != "" && target.SessionID == "" {
		resolved.IsNew = true
		return resolved, nil
	}
	resolved.Session = proto.Session{SessionID: target.SessionID, Assistant: true, Status: proto.StatusIdle}
	if resolved.Session.SessionID == "" {
		resolved.Session.SessionID = "main"
	}
	return resolved, nil
}

func (h *fakeHost) SessionModelCatalog(_ context.Context, q assistantwire.ChatModelQuery) (assistantwire.ChatModelCatalog, error) {
	h.mu.Lock()
	h.queries = append(h.queries, q)
	h.mu.Unlock()
	return h.catalog, h.catalogErr
}

func (h *fakeHost) SwitchSessionModel(_ context.Context, q assistantwire.ChatModelSwitchReq) (assistantwire.ChatModelSwitchResult, error) {
	h.mu.Lock()
	h.switches = append(h.switches, q)
	h.mu.Unlock()
	return h.switchResult, h.switchErr
}

func (h *fakeHost) StartRun(_ context.Context, _ assistantwire.ChatResolved, target assistantwire.ChatTarget, _ string, text string,
	_ []proto.Image, _, _ string, _ map[string]string, spec *proto.ExecutionSpec) error {
	h.mu.Lock()
	h.starts = append(h.starts, start{target: target, text: text, spec: spec})
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) snapshot() ([]note, []start, []assistantwire.ChatModelSwitchReq) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]note(nil), h.notes...), append([]start(nil), h.starts...), append([]assistantwire.ChatModelSwitchReq(nil), h.switches...)
}

type chain struct {
	h *fakeHost
	l *lark.Layer
}

func newChain(t *testing.T) *chain {
	h := newHost(t)
	return &chain{h: h, l: lark.New(h)}
}

func messageEvent(id, chatType, text string) botcard.MessageEvent {
	var ev botcard.MessageEvent
	ev.Message.MessageID = id
	ev.Message.ChatType = chatType
	ev.Message.ChatID = chatID
	ev.Message.MessageType = "text"
	if chatType != "p2p" {
		ev.Message.ThreadID = thread
		ev.Message.RootID = "om_root"
		ev.Message.ParentID = "om_root"
	}
	raw, _ := json.Marshal(map[string]string{"text": text})
	ev.Message.Content = string(raw)
	ev.Sender.SenderType = "user"
	ev.Sender.SenderID.OpenID = owner
	return ev
}

func (c *chain) deliver(t *testing.T, ev botcard.MessageEvent) {
	t.Helper()
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.l.Message(t.Context(), assistantwire.FeishuMessage{Event: raw}); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := c.l.Wait(ctx); err != nil {
		t.Fatalf("wait: %v", err)
	}
}

func (c *chain) rememberTopic(t *testing.T) {
	t.Helper()
	c.l.RememberTopicSession(t.Context(), chatID, thread, assistantwire.ChatTarget{
		Kind: assistantwire.ChatPersona, MachineID: "server", SessionID: "side",
	}, "")
}

func TestTopicShortcutSwitchesTheBoundConversationAndDeliversTheBody(t *testing.T) {
	c := newChain(t)
	c.rememberTopic(t)
	c.deliver(t, messageEvent("om_shortcut", "group", "/sonnet high -- hello"))

	notes, starts, switches := c.h.snapshot()
	if len(switches) != 1 {
		t.Fatalf("switches=%+v notes=%+v", switches, notes)
	}
	q := switches[0]
	if q.Target.SessionID != "side" || string(q.MessageID) != "om_shortcut" || q.Patch.Runtime != "claude" ||
		q.Patch.Model != "m2" || q.Patch.Effort != "high" || q.Patch.Channel != "" {
		t.Fatalf("switch %+v", q)
	}
	if len(starts) != 1 || starts[0].target.SessionID != "side" || starts[0].spec != nil ||
		!strings.Contains(starts[0].text, "hello") || strings.Contains(starts[0].text, "/sonnet") {
		t.Fatalf("starts=%+v", starts)
	}
	if len(notes) != 1 || notes[0].to.ChatID != chatID || notes[0].replyTo != "om_shortcut" {
		t.Fatalf("notes=%+v", notes)
	}
}

func TestPrivateQueryAndValidationStayInTheChat(t *testing.T) {
	c := newChain(t)
	c.deliver(t, messageEvent("om_rt", "p2p", "/rt"))
	notes, starts, switches := c.h.snapshot()
	if len(notes) != 1 || !strings.Contains(notes[0].text, "Shortcuts: /sonnet") || len(starts) != 0 || len(switches) != 0 {
		t.Fatalf("rt: notes=%+v starts=%d switches=%d", notes, len(starts), len(switches))
	}

	c.deliver(t, messageEvent("om_bad", "p2p", "/model high bogus -- hello"))
	notes, starts, switches = c.h.snapshot()
	if len(notes) != 2 || !strings.Contains(notes[1].text, "Unknown model or option") || len(starts) != 0 || len(switches) != 0 {
		t.Fatalf("invalid: notes=%+v starts=%d switches=%d", notes, len(starts), len(switches))
	}

	c.deliver(t, messageEvent("om_unknown", "p2p", "/other hello"))
	_, starts, switches = c.h.snapshot()
	if len(switches) != 0 || len(starts) != 1 || !strings.Contains(starts[0].text, "/other hello") {
		t.Fatalf("unknown command did not escape: starts=%+v switches=%d", starts, len(switches))
	}
}

func TestCatalogFailureEscapesOnlyShortcuts(t *testing.T) {
	c := newChain(t)
	c.h.catalogErr = errors.New("catalog unavailable")
	c.deliver(t, messageEvent("om_explicit", "p2p", "/model high"))
	notes, starts, _ := c.h.snapshot()
	if len(notes) != 1 || !strings.Contains(notes[0].text, "This conversation is unavailable") || len(starts) != 0 {
		t.Fatalf("explicit failure: notes=%+v starts=%+v", notes, starts)
	}

	c.deliver(t, messageEvent("om_alias", "p2p", "/sonnet hello"))
	_, starts, _ = c.h.snapshot()
	if len(starts) != 1 || !strings.Contains(starts[0].text, "/sonnet hello") {
		t.Fatalf("shortcut failure did not pass through: %+v", starts)
	}
}

func TestRefusedSwitchWithholdsTheBody(t *testing.T) {
	c := newChain(t)
	c.h.switchResult = assistantwire.ChatModelSwitchResult{
		Outcome:   assistantwire.ChatRefused,
		ReasonKey: "assistant-feishu_cards.model_refused",
	}
	c.deliver(t, messageEvent("om_refused", "group", "/sonnet hello"))

	notes, starts, switches := c.h.snapshot()
	if len(switches) != 1 || len(starts) != 0 || len(notes) != 1 ||
		!strings.Contains(notes[0].text, "not sent") {
		t.Fatalf("notes=%+v starts=%+v switches=%+v", notes, starts, switches)
	}
}

func TestSwitchingDeliversWhileQueuedWithholds(t *testing.T) {
	c := newChain(t)
	c.rememberTopic(t)

	c.h.switchResult = assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatSwitching}
	c.deliver(t, messageEvent("om_switching", "group", "/sonnet hello"))
	notes, starts, switches := c.h.snapshot()
	if len(switches) != 1 || len(starts) != 1 || len(notes) != 1 || !strings.Contains(starts[0].text, "hello") {
		t.Fatalf("switching: notes=%+v starts=%+v switches=%+v", notes, starts, switches)
	}

	c.h.switchResult = assistantwire.ChatModelSwitchResult{Outcome: assistantwire.ChatQueued}
	c.deliver(t, messageEvent("om_queued", "group", "/sonnet wait"))
	notes, starts, switches = c.h.snapshot()
	if len(switches) != 2 || len(starts) != 1 || len(notes) != 2 || !strings.Contains(notes[1].text, "not sent") {
		t.Fatalf("queued: notes=%+v starts=%+v switches=%+v", notes, starts, switches)
	}
}

func TestNewSpaceTopicShortcutStartsIsolatedRunWithoutDisturbingPrivateChat(t *testing.T) {
	c := newChain(t)
	c.h.status.TopicSpaces = map[string]string{chatID: "research"}

	c.deliver(t, messageEvent("om_space_empty", "group", "/sonnet"))
	notes, starts, switches := c.h.snapshot()
	if len(notes) != 1 || len(starts) != 0 || len(switches) != 0 || !strings.Contains(notes[0].text, "first message") {
		t.Fatalf("empty new topic: notes=%+v starts=%+v switches=%+v", notes, starts, switches)
	}

	c.deliver(t, messageEvent("om_space_first", "group", "/sonnet high -- inspect notes"))
	_, starts, switches = c.h.snapshot()
	if len(switches) != 0 || len(starts) != 1 || starts[0].target.Space != "research" ||
		starts[0].spec == nil || starts[0].spec.Runtime != "claude" || starts[0].spec.Model != "m2" ||
		starts[0].spec.Effort != "high" || starts[0].spec.Channel != "" ||
		!strings.Contains(starts[0].text, "inspect notes") {
		t.Fatalf("new space topic start: starts=%+v switches=%+v", starts, switches)
	}

	if route := c.l.Route("", ""); route.Kind != assistantwire.ChatMain {
		t.Fatalf("private chat route mutated: %+v", route)
	}
}

func TestNonOwnerTopicShortcutIsDropped(t *testing.T) {
	c := newChain(t)
	c.rememberTopic(t)
	ev := messageEvent("om_guest", "group", "/sonnet hello")
	ev.Sender.SenderID.OpenID = "ou_other"
	c.deliver(t, ev)

	notes, starts, switches := c.h.snapshot()
	if len(notes) != 0 || len(starts) != 0 || len(switches) != 0 {
		t.Fatalf("non-owner message was not dropped: notes=%+v starts=%+v switches=%+v", notes, starts, switches)
	}
}
