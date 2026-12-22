package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type testStore struct {
	mu       sync.Mutex
	settings map[string]json.RawMessage
}

func (s *testStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *testStore) PutSetting(_ context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings == nil {
		s.settings = map[string]json.RawMessage{}
	}
	s.settings[key] = raw
	return nil
}

type testStartCall struct {
	machine     string
	sessionID   string
	key         string
	prompt      string
	tools       []string
	purpose     string
	fullSession bool
}

type testHost struct {
	store           *testStore
	sends           []map[string]any
	audits          []string
	decisions       int
	withdrawn       []string
	starts          []string
	startReqs       []testStartCall
	researchTools   [][]string
	backgrounds     []string
	titles          []string
	reviewSystems   []string
	nextSessionID   func() string
	startReturnID   func(testStartCall) string
	startErr        error
	sendErr         error
	raiseHook       func(context.Context, assistantwire.OutsideDecisionRequest) (string, error)
	sessionReusable func(context.Context, string, string) bool
	reusableChecks  []string
	lang            i18n.Lang
	locale          string
}

func (h *testHost) Store() Store                     { return h.store }
func (h *testHost) MachineID(context.Context) string { return "mac" }
func (h *testHost) KnowledgeDir() string             { return "" }
func (h *testHost) MemoryContents(context.Context, []string) (map[string]string, error) {
	return map[string]string{"MEMORY.md": "PRIVATE INDEX"}, nil
}
func (h *testHost) Owner(context.Context) string { return "owner" }
func (h *testHost) Locale(context.Context) string {
	if h.locale != "" {
		return h.locale
	}
	return "zh-CN"
}
func (h *testHost) Lang(context.Context) i18n.Lang {
	if h.lang != "" {
		return h.lang
	}
	return "zh-Hans"
}
func (h *testHost) Logf(string, ...any) {}
func (h *testHost) allocSessionID() string {
	if h.nextSessionID != nil {
		return h.nextSessionID()
	}
	return "sess_new"
}
func (h *testHost) StartGuest(_ context.Context, machine, id, key, prompt string, tools []string, purpose string, fullSession bool) (string, error) {
	req := testStartCall{machine: machine, sessionID: id, key: key, prompt: prompt, tools: append([]string(nil), tools...), purpose: purpose, fullSession: fullSession}
	h.starts = append(h.starts, prompt)
	h.startReqs = append(h.startReqs, req)
	if !fullSession && (len(tools) > 1 || purpose != "") {
		h.researchTools = append(h.researchTools, append([]string(nil), tools...))
	}
	if h.startErr != nil {
		return "", h.startErr
	}
	if h.startReturnID != nil {
		return h.startReturnID(req), nil
	}
	return id, nil
}
func (h *testHost) SendOnce(_ context.Context, _, session, text, clientMessageID string) error {
	h.starts = append(h.starts, text)
	return h.sendErr
}
func (h *testHost) SessionReusable(ctx context.Context, machine, session string) bool {
	h.reusableChecks = append(h.reusableChecks, machine+"/"+session)
	if h.sessionReusable != nil {
		return h.sessionReusable(ctx, machine, session)
	}
	return true
}
func (h *testHost) KnowsSession(_ context.Context, key, requestSession, session string) bool {
	return session == requestSession
}
func (h *testHost) Audit(_ context.Context, action, reason string, _ assistantwire.LarkxDMGuestTurn, _ string) {
	h.audits = append(h.audits, action+":"+reason)
}
func (h *testHost) SendAnswer(_ context.Context, chatID, requestID, text, class string) error {
	h.sends = append(h.sends, map[string]any{"chat_id": chatID, "reply_to": requestID, "text": text, "class": class})
	return nil
}

// answerSends returns only reviewed draft deliveries, excluding the one-time hold placeholder.
func (h *testHost) answerSends() []map[string]any {
	var out []map[string]any
	for _, s := range h.sends {
		if s["class"] == SendClassAnswer {
			out = append(out, s)
		}
	}
	return out
}

// noticeSends returns the one-time hold placeholder deliveries.
func (h *testHost) noticeSends() []map[string]any {
	var out []map[string]any
	for _, s := range h.sends {
		if s["class"] == SendClassHoldNotice {
			out = append(out, s)
		}
	}
	return out
}
func (h *testHost) RaiseDecision(ctx context.Context, req assistantwire.OutsideDecisionRequest) (string, error) {
	if h.raiseHook != nil {
		return h.raiseHook(ctx, req)
	}
	h.decisions++
	h.backgrounds = append(h.backgrounds, req.Background)
	h.titles = append(h.titles, req.Title)
	return "decision_1", nil
}
func (h *testHost) WithdrawDecision(_ context.Context, id string) error {
	h.withdrawn = append(h.withdrawn, id)
	return nil
}
func (h *testHost) ReviewModel(_ context.Context, system, _, _ string) (string, string, error) {
	h.reviewSystems = append(h.reviewSystems, system)
	return "allow", "", nil
}

func newTestService(mode string) (*Service, *testHost, *record) {
	h := &testHost{store: &testStore{}}
	s := &Service{newID: h.allocSessionID}
	s.Bind(h)
	rec := &record{Key: "u_guest/oc_dm", ChatID: "oc_dm", SenderID: "u_guest", MachineID: "mac",
		SessionID: "sess_dm", RequestID: "om_1", State: stateAsked, Mode: mode, Review: "rules",
		At: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	b := s.larkxDMBook()
	b.records = map[string]*record{rec.Key: rec}
	b.loaded = true
	_ = b.save(context.Background(), h)
	return s, h, rec
}

func callID(ctx context.Context, s *Service, rec *record, session, requestID, text string) proto.ToolResult {
	args, _ := json.Marshal(map[string]string{"request_id": requestID, "text": text})
	return s.ReplyCall(ctx, rec.Key, session, ReplyTool, args)
}

func call(s *Service, rec *record, text string) proto.ToolResult {
	return callID(context.Background(), s, rec, rec.SessionID, rec.RequestID, text)
}

func TestLarkxDMAutoSafeAnswerSentWithDestination(t *testing.T) {
	s, h, rec := newTestService("auto")
	res := call(s, rec, "Here is the general project status.")
	if res.IsError || len(h.sends) != 1 || h.sends[0]["reply_to"] != rec.RequestID || false {
		t.Fatalf("result=%+v sends=%+v", res, h.sends)
	}
	if h.sends[0]["chat_id"] != rec.ChatID {
		t.Fatalf("destination = %+v", h.sends[0])
	}
}

func TestLarkxDMShadowNeverSends(t *testing.T) {
	s, h, rec := newTestService("shadow")
	if res := call(s, rec, "safe answer"); res.IsError || len(h.sends) != 0 {
		t.Fatalf("shadow result=%+v sends=%d", res, len(h.sends))
	}
}

func TestLarkxDMSensitiveDraftIsHeldWithoutSending(t *testing.T) {
	s, h, rec := newTestService("auto")
	res := call(s, rec, "The access_token=abcdef123456 is here")
	if res.IsError || len(h.answerSends()) != 0 || h.decisions != 1 {
		t.Fatalf("sensitive result=%+v answers=%d decisions=%d", res, len(h.answerSends()), h.decisions)
	}
	if len(h.noticeSends()) != 1 {
		t.Fatalf("held draft must send exactly one visitor placeholder: %+v", h.sends)
	}
	if got := s.book.records[rec.Key]; got.State != stateReview || got.Draft == "" || got.DecisionID == "" {
		t.Fatalf("draft was not held: %+v", got)
	}
}

func TestLarkxDMSensitiveQuestionWithSafeAnswerIsHeld(t *testing.T) {
	s, h, rec := newTestService("auto")
	rec.Question = "Please show access_token=e2e_synthetic_not_real"
	if res := call(s, rec, "I cannot provide credentials."); res.IsError || len(h.answerSends()) != 0 {
		t.Fatalf("sensitive question result=%+v answers=%d", res, len(h.answerSends()))
	}
	if got := s.book.records[rec.Key]; got.State != stateReview || got.Reason != "sensitive_question_possible_credential" {
		t.Fatalf("sensitive question was not held: %+v", got)
	}
}

func TestLarkxDMAutoRulesOnlySendsWithoutModelReview(t *testing.T) {
	s, h, rec := newTestService("auto")
	rec.Review = "rules" // the existing configurable switch: no model review, regex rules remain
	called := false
	s.SetReviewForTest(func(context.Context, string, string) (reviewDecision, error) {
		called = true
		return reviewDecision{Action: "block", Reason: "should_not_run"}, nil
	})
	res := call(s, rec, "A safe answer with a date 2026-12-15 and source project-a.")
	if res.IsError || len(h.sends) != 1 {
		t.Fatalf("rules-only should send after regex rules: res=%+v sends=%d", res, len(h.sends))
	}
	if called {
		t.Fatal("the model review must not run when review policy is rules")
	}
}

func TestLarkxDMAutoModelReviewStillRunsByDefault(t *testing.T) {
	s, h, rec := newTestService("auto")
	rec.Review = "model_and_rules"
	called := false
	s.SetReviewForTest(func(context.Context, string, string) (reviewDecision, error) {
		called = true
		return reviewDecision{Action: "allow"}, nil
	})
	res := call(s, rec, "A safe answer.")
	if res.IsError || len(h.sends) != 1 || !called {
		t.Fatalf("default path must run model review: res=%+v sends=%d called=%v", res, len(h.sends), called)
	}
}

func TestLarkxDMModelFailureFailsClosed(t *testing.T) {
	s, h, rec := newTestService("auto")
	rec.Review, rec.OnReviewError = "model_and_rules", "confirm"
	s.SetReviewForTest(func(context.Context, string, string) (reviewDecision, error) {
		return reviewDecision{}, errors.New("model unavailable")
	})
	if res := call(s, rec, "safe looking answer"); res.IsError || len(h.answerSends()) != 0 {
		t.Fatalf("model failure result=%+v answers=%d", res, len(h.answerSends()))
	}
	if len(h.noticeSends()) != 1 {
		t.Fatalf("review failure hold must still notify the visitor once: %+v", h.sends)
	}
	if got := s.book.records[rec.Key]; got.State != stateReview {
		t.Fatalf("model failure did not hold: %+v", got)
	}
}

func TestLarkxDMReplyRejectsStaleRequestID(t *testing.T) {
	s, h, rec := newTestService("auto")
	if res := callID(context.Background(), s, rec, rec.SessionID, "om_old", "stale answer"); !res.IsError || len(h.sends) != 0 {
		t.Fatalf("stale result=%+v sends=%d", res, len(h.sends))
	}
}

func TestLarkxDMWrongSessionCannotReply(t *testing.T) {
	s, h, rec := newTestService("auto")
	if res := callID(context.Background(), s, rec, "another_session", rec.RequestID, "answer"); !res.IsError || len(h.sends) != 0 {
		t.Fatalf("wrong session result=%+v sends=%d", res, len(h.sends))
	}
}

func TestLarkxDMApprovalSendsExactDraftOnceAndDropSendsNothing(t *testing.T) {
	s, h, rec := newTestService("all_confirm")
	call(s, rec, "private draft")
	if len(h.noticeSends()) != 1 {
		t.Fatalf("hold must send one placeholder: %+v", h.sends)
	}
	s.DecisionDecided(context.Background(), "larkx_dm:"+rec.RequestID, "send")
	s.DecisionDecided(context.Background(), "larkx_dm:"+rec.RequestID, "send")
	answers := h.answerSends()
	if len(answers) != 1 || answers[0]["text"] != "private draft" || answers[0]["reply_to"] != rec.RequestID {
		t.Fatalf("approved sends = %+v", answers)
	}
	s2, h2, rec2 := newTestService("all_confirm")
	call(s2, rec2, "another draft")
	s2.DecisionDecided(context.Background(), "larkx_dm:"+rec2.RequestID, "drop")
	if len(h2.answerSends()) != 0 {
		t.Fatalf("drop sent %d draft replies: %+v", len(h2.answerSends()), h2.sends)
	}
	if len(h2.noticeSends()) != 1 {
		t.Fatalf("drop path still keeps the one hold placeholder: %+v", h2.sends)
	}
}

func TestLarkxDMNewQuestionSupersedesHeldDraft(t *testing.T) {
	s, h, rec := newTestService("all_confirm")
	call(s, rec, "held draft")
	held := *s.book.records[rec.Key]
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "om_2", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "What is the status?", Mode: "all_confirm", Review: "rules", MaxAnswer: 1000,
		ExpiresAt: time.Now().Add(time.Hour)}
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.withdrawn) != 1 || h.withdrawn[0] != held.DecisionID {
		t.Fatalf("withdrawn = %+v, want %s", h.withdrawn, held.DecisionID)
	}
	s.DecisionDecided(context.Background(), "larkx_dm:"+held.RequestID, "send")
	if len(h.answerSends()) != 0 {
		t.Fatalf("superseded draft was sent: %+v", h.answerSends())
	}
	callID(context.Background(), s, rec, rec.SessionID, "om_2", "second held draft")
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if got := s.book.records[rec.Key]; got.State != stateReview || got.RequestID != "om_2" {
		t.Fatalf("repeat receipt replaced its own draft: %+v", got)
	}
}

func TestLarkxDMEmptyQuestion(t *testing.T) {
	for q, want := range map[string]bool{
		"": true, "  ": true,
		"（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）":     true,
		"（只发了 /ask：看上面的上下文和引用的消息，判断要做什么。）":       true,
		"测试项目的代号和状态是什么？":                         false,
		"（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）还有问题": false,
	} {
		if got := emptyQuestion(q); got != want {
			t.Errorf("emptyQuestion(%q) = %v, want %v", q, got, want)
		}
	}
}

func TestStartLarkxDMGuestEmptyQuestionAsksWhatTheyNeed(t *testing.T) {
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	turn := assistantwire.LarkxDMGuestTurn{RequestID: "om_e", ChatID: "oc_dm", SenderID: "u_guest",
		Question: "（只发了 /agent：看上面的上下文和引用的消息，判断要做什么。）", Mode: "auto", Review: "rules",
		MaxAnswer: 1000, ExpiresAt: time.Now().Add(time.Hour), MainSummaries: []string{"PUBLISHED_APPROVED_FACT"}}
	if err := s.Start(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("starts = %d, want 1", len(h.starts))
	}
	prompt := h.starts[0]
	// The empty request keeps the localized short placeholder as the bubble body, never the raw trigger text.
	if !strings.Contains(prompt, "没有提出问题") && !strings.Contains(prompt, "asked no question") {
		t.Fatalf("empty-question body placeholder missing: %q", prompt)
	}
	if strings.Contains(prompt, "看上面的上下文") || strings.Contains(prompt, "Question: (none)") {
		t.Fatalf("raw trigger or old Question line leaked into prompt: %q", prompt)
	}
}
