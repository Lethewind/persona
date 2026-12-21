//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

func outwardBot(t *testing.T, st Store) (*Service, *fakeHub, *channel.Run, *atomic.Int32) {
	t.Helper()
	s, f := newQuietServiceOn(t, st)
	holdDigest(s)
	posts := &atomic.Int32{}
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		posts.Add(1)
		return map[string]any{"message_id": "om_sent"}, nil
	})
	f.answerApp(AppFeishu, FeishuReact, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	return s, f, &channel.Run{ID: "outward-1", Channel: channel.Feishu, ReplyTo: "om_request", MachineID: "server",
		SessionID: "worker-1", Ext: map[string]string{"chat": "oc_example", "thread": "omt_example"}}, posts
}

func sendOutwardBot(t *testing.T, s *Service, r *channel.Run, text string) {
	t.Helper()
	needsLarkLayer(t)
	mustDo(t, (feishuSink{s}).answer(context.Background(), r, text, "", time.Second, true, false, channel.EndDone))
}

func TestOutboundPromiseSendBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		delay      time.Duration
	}{
		{"default", "算完再同步", 24 * time.Hour}, // i18n-ignore: sent-message fixtures
		{"later", "稍后给结果，2小时后。", 2 * time.Hour},
		{"later_update", "稍后同步结果，2小时后。", 2 * time.Hour},
		{"combined", "补完统一同步", 24 * time.Hour},
		{"english", "I'll share the results within 3 hours.", 3 * time.Hour},
		{"minutes", "We will post an update in 45 minutes.", 45 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &memStore{}
			s, _, r, posts := outwardBot(t, st)
			sendOutwardBot(t, s, r, tc.text)
			got := outwardReceipts(t, st)
			if len(got) != 1 || !got[0].Promise || got[0].SentAt.IsZero() || got[0].Reply.Text != tc.text {
				t.Fatalf("successful bot send did not record its exact promise: %+v", got)
			}
			e := got[0]
			if e.DueAt.Sub(e.SentAt) != tc.delay || e.Reply.TodoID == "" ||
				!strings.Contains(e.Reply.URL, "open_thread_id=omt_example") {
				t.Fatalf("deadline/source/task: %+v", e)
			}
			task := todoNow(s, e.Reply.TodoID)
			for _, want := range []string{tc.text, e.Reply.URL, e.DueAt.Format(time.RFC3339)} {
				if !strings.Contains(task.Notes, want) {
					t.Fatalf("task notes omit %q: %s", want, task.Notes)
				}
			}
			if posts.Load() != 1 || task.Supervision == nil {
				t.Fatalf("send/supervision: posts=%d task=%+v", posts.Load(), task)
			}
			// The same delivery cannot fulfill its own promise.
			sendOutwardBot(t, s, r, tc.text)
			got = outwardReceipts(t, st)
			if len(got) != 1 || !got[0].FulfilledAt.IsZero() {
				t.Fatalf("replayed send fulfilled its own promise: %+v", got)
			}
		})
	}
}

func TestOutboundPromiseIgnoresNonPromisesAndPrivateBotChat(t *testing.T) {
	for _, text := range []string{"The results are ready.", "> 算完再同步", "```\n算完再同步\n```", "I will not share results later.", "不会同步", "请稍后同步结果。", "不会稍后同步结果。"} { // i18n-ignore: message fixtures
		st := &memStore{}
		s, _, r, _ := outwardBot(t, st)
		sendOutwardBot(t, s, r, text)
		if got := outwardReceipts(t, st); len(got) != 0 {
			t.Fatalf("not a promise %q: %+v", text, got)
		}
	}
	st := &memStore{}
	s, _, r, _ := outwardBot(t, st)
	r.Ext = map[string]string{}
	sendOutwardBot(t, s, r, "I'll share the results later.")
	if got := outwardReceipts(t, st); len(got) != 0 {
		t.Fatalf("owner-only chat created an outward obligation: %+v", got)
	}
}

func TestOutboundPromiseRequiresConfirmedDelivery(t *testing.T) {
	needsLarkLayer(t)
	st := &memStore{}
	s, f, r, posts := outwardBot(t, st)
	f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
		return nil, errors.New("provider rejected the send")
	})
	_ = (feishuSink{s}).answer(context.Background(), r, "I'll share the results later.", "", time.Second, true, false, channel.EndDone)
	for _, e := range outwardReceipts(t, st) {
		if !e.SentAt.IsZero() {
			t.Fatalf("failed send was counted as delivered: %+v", e)
		}
	}
	st.FailPuts(errors.New("storage unavailable"))
	r.ID = "blocked-intent"
	if err := (feishuSink{s}).answer(context.Background(), r, "I'll share the results later.", "", time.Second, true, false, channel.EndDone); err == nil {
		t.Fatal("a promise was sent without a durable intent")
	}
	if posts.Load() != 0 {
		t.Fatal("a failed intent write still sent the message")
	}
}

func TestOutboundPromiseEscalationAndExactTopicFulfillment(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, _, r, posts := outwardBot(t, st)
	sendOutwardBot(t, s, r, "I'll share the results later.")
	receipts := outwardReceipts(t, st)
	if len(receipts) != 1 {
		t.Fatalf("missing sent promise: %+v", receipts)
	}
	e := receipts[0]
	s.superviseWatch(ctx, e.DueAt.Add(time.Second))
	s.supervise.mu.Lock()
	signalled := false
	for _, g := range s.supervise.pending {
		signalled = signalled || g.Todo == e.Reply.TodoID && strings.Contains(g.Detail, e.Reply.Text) &&
			strings.Contains(g.Detail, e.Reply.URL)
	}
	s.supervise.mu.Unlock()
	if !signalled {
		t.Fatal("expired promise did not signal its supervisor with the original source and wording")
	}
	if task := todoNow(s, e.Reply.TodoID); task.Supervision.State == reviewNeedsUser {
		t.Fatal("first expiry skipped supervisor handling and asked the owner immediately")
	}
	s.superviseWatch(ctx, e.DueAt.Add(24*time.Hour))
	task := todoNow(s, e.Reply.TodoID)
	if task.Supervision.State != reviewNeedsUser || len(task.Supervision.Reviews) == 0 {
		t.Fatalf("second expiry did not enter Needs you: %+v", task.Supervision)
	}
	review := task.Supervision.Reviews[len(task.Supervision.Reviews)-1]
	if review.Recommend == "" || len(review.Options) != 2 || !strings.Contains(review.Reason, e.Reply.URL) {
		t.Fatalf("owner request is not actionable/source-linked: %+v", review)
	}
	if posts.Load() != 1 {
		t.Fatal("expiry sent an unapproved external reminder")
	}
	if closed, err := s.autoDoneTodo(ctx, task.ID, "Work stopped", time.Time{}); closed || err == nil {
		t.Fatal("automatic completion silently retired an unfulfilled outward promise")
	}
	if closed, err := s.reviewDoneTodo(ctx, task.ID, "Accepted", true); closed || err == nil {
		t.Fatal("supervisor acceptance silently retired an unfulfilled outward promise")
	}
	if ask, ok := s.askCopy(task.ID); !ok || ask.Recommend == "" || len(ask.Options) != 2 {
		t.Fatalf("Needs you has no answerable decision: %+v, exists=%v", ask, ok)
	}
	other := *r
	other.ID = "other-topic"
	other.Ext = map[string]string{"chat": "oc_example", "thread": "omt_other"}
	sendOutwardBot(t, s, &other, "Here are the results.")
	if got := outwardReceipts(t, st)[0]; !got.FulfilledAt.IsZero() {
		t.Fatal("an unrelated topic fulfilled the promise")
	}
	update := *r
	update.ID, update.ReplyTo = "follow-up", "om_new_message_in_same_topic"
	sendOutwardBot(t, s, &update, "Here are the results.")
	if got := outwardReceipts(t, st)[0]; got.FulfilledAt.IsZero() {
		t.Fatal("confirmed update in the same topic did not fulfill the promise")
	}
	s.superviseWatch(ctx, e.DueAt.Add(25*time.Hour))
	if task := todoNow(s, e.Reply.TodoID); task.Supervision.State == reviewNeedsUser {
		t.Fatal("fulfilled promise left its owner request active")
	}
	if task := todoNow(s, e.Reply.TodoID); !strings.Contains(task.Notes, e.FulfilledAt.Format(time.RFC3339)) &&
		!strings.Contains(task.Notes, "outward-fulfilled") {
		t.Fatal("fulfilled promise did not update the readable task record")
	}
	if _, holds := s.digestEntry(ctx, superviseSignal{Todo: e.Reply.TodoID, Kind: sigReport, Report: upReportBlocked,
		Key: "promise:" + e.Reply.ID}, ""); holds {
		t.Fatal("fulfilled promise left an obsolete supervisor signal deliverable")
	}
}

func TestOutboundPromiseSurvivesManagerReconstruction(t *testing.T) {
	ctx := context.Background()
	database := taskRecoveryDatabase(t)
	s, _, r, _ := outwardBot(t, database)
	sendOutwardBot(t, s, r, "I'll share the results later.")
	before := outwardReceipts(t, database)
	if len(before) != 1 || before[0].Reply.TodoID == "" {
		t.Fatalf("no durable promise/task: %+v", before)
	}
	restarted, _, update, _ := outwardBot(t, database)
	mustDo(t, restarted.ensureTodosLoaded(ctx))
	restarted.superviseWatch(ctx, before[0].DueAt.Add(24*time.Hour))
	task := todoNow(restarted, before[0].Reply.TodoID)
	if task.Supervision.State != reviewNeedsUser || !strings.Contains(task.Notes, before[0].Reply.Text) {
		t.Fatalf("restart lost the obligation or its escalation: %+v", task)
	}
	update.ID = "after-reconstruction"
	sendOutwardBot(t, restarted, update, "Here are the results.")
	if got := outwardReceipts(t, database)[0]; got.FulfilledAt.IsZero() {
		t.Fatal("reconstructed manager did not fulfill the stored promise")
	}
}

func TestOutboundPromiseGitHubInboxConfirmation(t *testing.T) {
	for _, mode := range []string{"comment", "confirm", "handoff confirm"} {
		t.Run(mode, func(t *testing.T) { testOutwardInboxSend(t, mode) })
	}
}

func testOutwardInboxSend(t *testing.T, mode string) {
	t.Helper()
	ctx := context.Background()
	h := newInboxHub(t)
	now := time.Now()
	c := &replyRacingConnector{inboxConnector: inboxConnector{things: []connector.InboxThing{thing("a", now.Add(-time.Minute))}}}
	h.addConnector(c, false)
	h.collectInbox(ctx, roundPoll)
	it := openItem(t, h)
	task, err := h.Service.createTodo(ctx, "Example linked task", "", "conv1", "")
	mustDo(t, err)
	h.Service.todos.mu.Lock()
	h.Service.todos.todos[task.ID].Thread = &TodoThread{Channel: channel.Feishu, ChatID: "oc_work", ThreadID: "omt_work"}
	h.Service.todos.mu.Unlock()
	h.Service.inbox.mu.Lock()
	it.Connector.URL = "https://github.com/example/project/issues/17"
	it.Agent = &InboxAgent{TodoID: task.ID}
	h.Service.inbox.mu.Unlock()
	text := "I'll share the results within 2 hours."
	g := &InboxSuggestion{Kind: SuggestReply, Version: 1, Text: text, At: now}
	switch mode {
	case "comment":
		_, err = h.Service.replyInboxAs(ctx, it.ID, text, "")
	case "confirm":
		_, err = h.Service.confirmReply(ctx, it, g, text, false, it.Last, "")
	case "handoff confirm":
		_, err = h.Service.confirmHandedReply(ctx, it, g, text, false, "", SessionRef{SessionID: "conv1"}, "Example thread")
	}
	mustDo(t, err)
	got := outwardReceipts(t, h.Service.store())
	if len(got) != 1 || got[0].Reply.URL != it.Connector.URL || got[0].Reply.Text != text || got[0].Reply.TodoID != task.ID {
		t.Fatalf("successful connector comment omitted its task commitment: %+v", got)
	}
	if len(c.replies) != 1 {
		t.Fatalf("comment was sent %d times", len(c.replies))
	}
}

func TestOutboundPromiseOriginalSourceIsNotTheWorkTopic(t *testing.T) {
	needsLarkLayer(t)
	ctx := context.Background()
	st := &memStore{}
	s, f, run, _ := outwardBot(t, st)
	task, err := s.createTodo(ctx, "Example linked task", "", "conv1", "")
	mustDo(t, err)
	s.todos.mu.Lock()
	s.todos.todos[task.ID].Thread = &TodoThread{Channel: channel.Feishu, ChatID: "oc_work", ThreadID: "omt_work"}
	s.todos.mu.Unlock()
	var src TodoSource
	if err := json.Unmarshal([]byte(`{"channel":"feishu","chat_id":"oc_original","thread_id":"omt_original","message_id":"om_original","report_text":"I'll share the results later."}`), &src); err != nil {
		t.Fatal(err)
	}
	f.answerApp(AppFeishu, FeishuText, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	mustDo(t, s.sendSourceReport(ctx, src, task.ID))
	got := outwardReceipts(t, st)
	if len(got) != 1 || !strings.Contains(got[0].Reply.URL, "open_thread_id=omt_original") ||
		strings.Contains(got[0].Reply.URL, "omt_work") {
		t.Fatalf("source reply was attributed to the task's separate work topic: %+v", got)
	}
	run.ID, run.Ext = "work-topic-update", map[string]string{"chat": "oc_work", "thread": "omt_work"}
	sendOutwardBot(t, s, run, "Here are the results.")
	if !outwardReceipts(t, st)[0].FulfilledAt.IsZero() {
		t.Fatal("update to the internal work topic fulfilled the outward promise")
	}
	run.ID, run.Ext = "source-topic-update", map[string]string{"chat": "oc_original", "thread": "omt_original"}
	sendOutwardBot(t, s, run, "Here are the results.")
	if outwardReceipts(t, st)[0].FulfilledAt.IsZero() {
		t.Fatal("update to the original source topic did not fulfill the promise")
	}
}

func TestOutboundPromiseStatedAbsoluteDeadline(t *testing.T) {
	st := &memStore{}
	s, _, r, _ := outwardBot(t, st)
	sendOutwardBot(t, s, r, "I'll share the results at 2030-01-02T13:45:00+08:00.")
	got := outwardReceipts(t, st)
	want, _ := time.Parse(time.RFC3339, "2030-01-02T05:45:00Z")
	if len(got) != 1 || !got[0].DueAt.Equal(want) {
		t.Fatalf("message's explicit deadline was not preserved: %+v", got)
	}
}

func TestOutboundPromiseExplicitGitHubReceipt(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, f := newQuietServiceOn(t, st)
	holdDigest(s)
	task, err := s.createTodo(ctx, "Example follow-up", "", "conv1", "")
	mustDo(t, err)
	at := time.Now().UTC()
	due := at.Add(3 * time.Hour)
	topic := "https://github.com/example/project/issues/17"
	receipt := map[string]any{"topic_url": topic, "sent_url": topic + "#issuecomment-101",
		"text": "More details will follow.", "sent_at": at, "due_at": due, "promise": true}
	record := func() error {
		raw, _ := json.Marshal(map[string]any{"id": task.ID, "outward_reply": receipt})
		_, err := s.toolTodoUpdate(ctx, "server", "conv1", raw)
		return err
	}
	mustDo(t, record())
	got := outwardReceipts(t, st)
	if len(got) != 1 || got[0].Reply.TodoID != task.ID || !got[0].DueAt.Equal(due) {
		t.Fatalf("explicit sender receipt did not attach its promise/deadline to the existing task: %+v", got)
	}
	mustDo(t, record())
	if got := outwardReceipts(t, st); len(got) != 1 || !got[0].FulfilledAt.IsZero() {
		t.Fatalf("receipt retry fulfilled or duplicated itself: %+v", got)
	}
	receipt["sent_url"] = "https://github.com/example/project/issues/18#issuecomment-102"
	if err := record(); err == nil {
		t.Fatal("accepted a sent receipt from a different topic")
	}
	receipt["sent_url"], receipt["text"], receipt["sent_at"], receipt["promise"] =
		topic+"#issuecomment-103", "Here are the details.", at.Add(time.Second), false
	mustDo(t, record())
	if got := outwardReceipts(t, st); got[0].FulfilledAt.IsZero() {
		t.Fatal("later sender receipt in the exact GitHub topic did not fulfill the promise")
	}
	if len(f.notices()) != 0 {
		t.Fatal("recording an already-sent receipt sent another outward message")
	}
}

// outwardReceiptFail is a memory store whose second write of the outbound commitments fails.
func outwardReceiptFail() *storeOver {
	base, writes := &memStore{}, 0
	return &storeOver{Store: base, putSetting: func(ctx context.Context, key string, value any) error {
		if key == "assistant.outbound_commitments" {
			writes++
			if writes == 2 {
				return errors.New("receipt write unavailable")
			}
		}
		return base.PutSetting(ctx, key, value)
	}}
}

func TestOutboundPromiseRetriesOnlyBookkeepingAfterSentReceiptFailure(t *testing.T) {
	ctx := context.Background()
	st := outwardReceiptFail()
	s, _, run, posts := outwardBot(t, st)
	sendOutwardBot(t, s, run, "I'll share the results later.")
	initial := outwardReceipts(t, st)
	if len(initial) != 1 || !initial[0].SentAt.IsZero() || posts.Load() != 1 {
		t.Fatalf("fixture did not fail after exactly one real send: %+v, posts=%d", initial, posts.Load())
	}
	s.superviseWatch(ctx, time.Now())
	got := outwardReceipts(t, st)
	if len(got) != 1 || got[0].SentAt.IsZero() || got[0].Reply.TodoID == "" || posts.Load() != 1 {
		t.Fatalf("receipt retry lost the promise or resent the message: %+v, posts=%d", got, posts.Load())
	}
}

func TestOutboundPromiseUncertainReceiptAfterRestartRequiresSourceReadback(t *testing.T) {
	ctx := context.Background()
	st := outwardReceiptFail()
	s, _, run, _ := outwardBot(t, st)
	sendOutwardBot(t, s, run, "I'll share the results later.")
	restarted, _, _, posts := outwardBot(t, st)
	restarted.superviseWatch(ctx, time.Now().Add(25*time.Hour))
	got := outwardReceipts(t, st)
	if len(got) != 1 || !got[0].SentAt.IsZero() || got[0].Reply.TodoID == "" || posts.Load() != 0 {
		t.Fatalf("restart inferred delivery or resent an uncertain message: %+v, posts=%d", got, posts.Load())
	}
	task := todoNow(restarted, got[0].Reply.TodoID)
	if !strings.Contains(task.Notes, got[0].Reply.URL) || !strings.Contains(task.Notes, got[0].Reply.Text) {
		t.Fatal("restart silently lost the original source and attempted wording")
	}
	if closed, err := restarted.autoDoneTodo(ctx, task.ID, "Work stopped", time.Time{}); closed || err == nil {
		t.Fatal("automatic completion closed a task that still needs source readback")
	}
	if closed, err := restarted.reviewDoneTodo(ctx, task.ID, "Accepted", true); closed || err == nil {
		t.Fatal("supervisor acceptance closed a task that still needs source readback")
	}
}

func TestOutboundPromiseOldInboxReceiptCannotFulfillANewerPromise(t *testing.T) {
	ctx := context.Background()
	h := newInboxHub(t)
	now := time.Now()
	c := &replyRacingConnector{inboxConnector: inboxConnector{things: []connector.InboxThing{thing("a", now.Add(-time.Minute))}}}
	h.addConnector(c, false)
	h.collectInbox(ctx, roundPoll)
	it := openItem(t, h)
	first := "I'll share the results later."
	h.in.mu.Lock()
	h.in.inDoubt = true
	h.in.mu.Unlock()
	if _, err := h.Service.replyInboxDo(ctx, it.ID, first, "first-receipt", false, false); err == nil {
		t.Fatal("fixture did not lose the first send's confirmation")
	}
	second := "I'll post an update within 3 hours."
	if _, err := h.Service.replyInboxDo(ctx, it.ID, second, "second-receipt", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Service.replyInboxDo(ctx, it.ID, first, "first-receipt", false, false); err != nil {
		t.Fatal(err)
	}
	got := outwardReceipts(t, h.Service.store())
	found := false
	for _, e := range got {
		if e.Reply.Text == second {
			found = true
			if !e.FulfilledAt.IsZero() {
				t.Fatal("readback of the older send fulfilled the newer promise")
			}
		}
	}
	if !found || len(c.replies) != 2 {
		t.Fatalf("receipt replay lost the newer promise or sent again: %+v, sends=%d", got, len(c.replies))
	}
}

func TestOutboundPromiseBotReplyKeepsPlainTextFallback(t *testing.T) {
	st := &memStore{}
	s, f, r, _ := outwardBot(t, st)
	r.Ext = map[string]string{"chat": "oc_original", "thread": "omt_original"}
	var sends int
	want := "I'll share the results later."
	f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var p struct {
			NoDetour bool   `json:"no_detour"`
			Fallback string `json:"fallback"`
		}
		_ = json.Unmarshal(raw, &p)
		if !p.NoDetour || !strings.Contains(p.Fallback, want) {
			t.Errorf("a tracked reply lost its original topic or plain-text fallback: %+v", p)
		}
		sends++
		return map[string]any{"message_id": "om_plain"}, nil
	})
	sendOutwardBot(t, s, r, want)
	got := outwardReceipts(t, st)
	if len(got) != 1 || got[0].SentAt.IsZero() || got[0].Reply.TodoID == "" {
		t.Fatalf("bot reply with a plain-text fallback omitted its task commitment: %+v", got)
	}
	r.ID, want = "plain-update", "The results are ready."
	sendOutwardBot(t, s, r, want)
	if outwardReceipts(t, st)[0].FulfilledAt.IsZero() || sends != 2 {
		t.Fatal("real bot follow-up did not fulfill its topic's promise exactly once")
	}
}

func TestOutboundPromiseDoesNotCreditAReplyThatWouldDetour(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, f, run, _ := outwardBot(t, st)
	sendOutwardBot(t, s, run, "I'll share the results later.")
	f.answerApp(AppFeishu, FeishuPost, func(raw json.RawMessage) (any, error) {
		var p struct {
			NoDetour bool `json:"no_detour"`
		}
		_ = json.Unmarshal(raw, &p)
		if !p.NoDetour {
			t.Error("tracked update allowed delivery outside its original topic")
			return map[string]any{"message_id": "om_wrong_place"}, nil
		}
		return nil, errors.New("original parent is gone")
	})
	run.ID = "update-with-deleted-parent"
	_ = (feishuSink{s}).answer(ctx, run, "Here are the results.", "", time.Second, true, false, channel.EndDone)
	if !outwardReceipts(t, st)[0].FulfilledAt.IsZero() {
		t.Fatal("an update that could not land in the original topic fulfilled the promise")
	}
}

func TestOutboundPromiseDefiniteRejectionDoesNotRequireReadback(t *testing.T) {
	ctx := context.Background()
	for _, source := range []string{"bot", "inbox"} {
		t.Run(source, func(t *testing.T) {
			st := &memStore{}
			s, f, run, _ := outwardBot(t, st)
			text := "I'll share the results later."
			if source == "bot" {
				f.answerApp(AppFeishu, FeishuPost, func(json.RawMessage) (any, error) {
					return nil, &botcard.APIError{Op: "reply", Code: 230002, Msg: "bot is not in the chat"}
				})
				sendOutwardBot(t, s, run, text)
			} else {
				reply := outboundReply{ID: "rejected-inbox", Topic: "example/topic", URL: "https://example.com/topic", Text: text}
				refused := &rpc.Error{Code: assistantwire.CodeInboxSendDenied}
				if err := s.deliverOutbound(ctx, reply, func() error { return refused }); !errors.Is(err, refused) {
					t.Fatalf("send did not preserve its rejection: %v", err)
				}
			}
			restarted, _, _, _ := outwardBot(t, st)
			restarted.superviseWatch(ctx, time.Now().Add(25*time.Hour))
			if rows := outwardReceipts(t, st); len(rows) != 0 {
				t.Fatalf("refused %s send survived as a readback obligation: %+v", source, rows)
			}
		})
	}
}

func TestOutboundPromiseLaterRefusalKeepsEarlierUncertainSend(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, _, _, _ := outwardBot(t, st)
	r := outboundReply{ID: "same-send", Topic: "example/topic", URL: "https://example.com/topic", Text: "I'll share the results later."}
	doubt := &rpc.Error{Code: assistantwire.CodeAssistantInDoubt}
	refused := &rpc.Error{Code: assistantwire.CodeInboxSendDenied}
	for _, result := range []error{doubt, refused} {
		if err := s.deliverOutbound(ctx, r, func() error { return result }); !errors.Is(err, result) {
			t.Fatalf("send outcome = %v, want %v", err, result)
		}
	}
	s.superviseWatch(ctx, time.Now().Add(25*time.Hour))
	if rows := outwardReceipts(t, st); len(rows) != 1 || rows[0].Reply.TodoID == "" || !rows[0].SentAt.IsZero() {
		t.Fatalf("later refusal resolved an older ambiguous attempt: %+v", rows)
	}
}

func TestOutboundPromiseFulfillmentRestoresPriorSupervisionAfterRestart(t *testing.T) {
	ctx := context.Background()
	for _, previous := range []struct{ name, state string }{
		{"ongoing", ""}, {"pending", reviewPending}, {"parked", reviewParked},
	} {
		t.Run(previous.name, func(t *testing.T) {
			st := taskRecoveryDatabase(t)
			s, _, run, _ := outwardBot(t, st)
			sendOutwardBot(t, s, run, "I'll share the results later.")
			promise := outwardReceipts(t, st)[0]
			id := promise.Reply.TodoID
			if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
				v.State = previous.state
				if v.State == reviewParked {
					v.Reviews = append(v.Reviews, TaskReview{Verdict: reviewParked, At: time.Now(), Note: "Waiting for the source."})
				}
				return true
			}); err != nil {
				t.Fatal(err)
			}
			due := promise.DueAt.Add(24 * time.Hour)
			s.superviseWatch(ctx, due)
			if got := todoNow(s, id).Supervision.State; got != reviewNeedsUser {
				t.Fatalf("escalation state = %q", got)
			}
			restarted, _, next, _ := outwardBot(t, st)
			mustDo(t, restarted.ensureTodosLoaded(ctx))
			next.ID = "fulfillment"
			sendOutwardBot(t, restarted, next, "Here are the results.")
			restarted.superviseWatch(ctx, due.Add(time.Second))
			v := todoNow(restarted, id).Supervision
			if v.State != previous.state {
				t.Fatalf("fulfillment changed %q into %q", previous.state, v.State)
			}
			if previous.state == reviewParked {
				if park := v.parking(); park == nil || !park.ParkEndedAt.IsZero() {
					t.Fatalf("fulfillment lost the open parking record: %+v", v.Reviews)
				}
			}
		})
	}
}

func outwardReviewInbox(t *testing.T) (*inboxHub, *InboxItem, *replyRacingConnector) {
	t.Helper()
	h := newInboxHub(t)
	c := &replyRacingConnector{inboxConnector: inboxConnector{things: []connector.InboxThing{thing("a", time.Now())}}}
	h.addConnector(c, false)
	h.collectInbox(context.Background(), roundPoll)
	it := openItem(t, h)
	h.Service.inbox.mu.Lock()
	it.Connector.URL = "https://github.com/example/project/issues/17"
	h.Service.inbox.mu.Unlock()
	return h, it, c
}

func TestOutboundPromiseInboxLocalRepeatIsNotAnotherDelivery(t *testing.T) {
	for _, source := range []string{"connector", "mail"} {
		t.Run(source, func(t *testing.T) {
			ctx := context.Background()
			h, it, c := outwardReviewInbox(t)
			if source == "mail" {
				h.in.mail = &fakeMail{}
				h.Service.inbox.mu.Lock()
				it.Connector = nil
				it.Mail = &InboxMail{AccountID: "example", Mailbox: "INBOX", UIDs: []uint32{1}}
				h.Service.inbox.mu.Unlock()
			}
			text := "I'll share the results later."
			if _, err := h.Service.replyInboxDo(ctx, it.ID, text, "11111111-1111-4111-8111-111111111111", false, false); err != nil {
				t.Fatal(err)
			}
			original := outwardReceipts(t, h.Service.store())
			if len(original) != 1 || original[0].SentAt.IsZero() {
				t.Fatalf("missing initial delivery: %+v", original)
			}
			// A second client request is a local repeat by text, not a new
			// provider delivery or a readback for that second send ID.
			if _, err := h.Service.replyInboxDo(ctx, it.ID, text, "22222222-2222-4222-8222-222222222222", false, false); err != nil {
				t.Fatal(err)
			}
			got := outwardReceipts(t, h.Service.store())
			if len(got) != 1 || !got[0].SentAt.Equal(original[0].SentAt) || !got[0].FulfilledAt.IsZero() {
				t.Fatalf("local duplicate was recorded as another delivery: %+v", got)
			}
			if source == "connector" && len(c.replies) != 1 || source == "mail" && len(h.in.mail.sent) != 1 {
				t.Fatal("a local duplicate was sent to the provider")
			}
			if _, err := h.Service.replyInboxDo(ctx, it.ID, "Here are the results.", "actual-update", false, false); err != nil {
				t.Fatal(err)
			}
			if got := outwardReceipts(t, h.Service.store()); got[0].FulfilledAt.IsZero() {
				t.Fatal("a genuinely new provider delivery did not fulfill the promise")
			}
		})
	}
}

func TestOutboundPromiseInboxFreshDeliveryUsesActualSendTime(t *testing.T) {
	for _, source := range []string{"connector", "mail"} {
		t.Run(source, func(t *testing.T) {
			ctx := context.Background()
			h, it, _ := outwardReviewInbox(t)
			topic := "github/github.com/example/project#17"
			topicURL := it.Connector.URL
			if source == "mail" {
				h.in.mail = &fakeMail{}
				h.Service.inbox.mu.Lock()
				it.Connector = nil
				it.Mail = &InboxMail{AccountID: "example", Mailbox: "INBOX", UIDs: []uint32{1}}
				h.Service.inbox.mu.Unlock()
				topic = it.Source + "/" + it.Account + "/" + it.ID
				topicURL = "/inbox/" + it.ID
			}
			text := "I'll share the results later."
			const clientID = "44444444-4444-4444-8444-444444444444"
			intent := []map[string]any{{
				"reply":   map[string]any{"id": replySendID(it.ID, text, clientID, nil), "topic": topic, "url": topicURL, "text": text},
				"promise": true, "prepared_at": time.Now().Add(-3 * time.Hour).UTC(),
			}}
			mustDo(t, h.Service.store().PutSetting(ctx, "assistant.outbound_commitments", intent))
			before := time.Now()
			if _, err := h.Service.replyInboxDo(ctx, it.ID, text, clientID, false, false); err != nil {
				t.Fatal(err)
			}
			got := outwardReceipts(t, h.Service.store())
			if len(got) != 1 || got[0].SentAt.Before(before) || got[0].SentAt.After(time.Now()) ||
				!got[0].DueAt.Equal(got[0].SentAt.Add(24*time.Hour)) {
				t.Fatalf("fresh provider delivery was backdated to an older intent: %+v", got)
			}
		})
	}
}

func TestOutboundPromiseUnsupportedInboxReplyLeavesNoIntent(t *testing.T) {
	for _, source := range []string{"read-only connector", "connector changes", "mail changes", "empty mail", "migrated changes", "unsupported"} {
		t.Run(source, func(t *testing.T) {
			ctx := context.Background()
			h, it, c := outwardReviewInbox(t)
			var changes []DocChange
			h.Service.inbox.mu.Lock()
			switch source {
			case "read-only connector":
				it.Connector.CanReply = false
			case "connector changes":
				changes = []DocChange{{Ref: "row", Field: "status", Value: "done"}}
			case "mail changes", "empty mail":
				it.Connector = nil
				it.Mail = &InboxMail{AccountID: "example", Mailbox: "INBOX"}
				if source == "mail changes" {
					it.Mail.UIDs = []uint32{1}
					changes = []DocChange{{Ref: "row", Field: "status", Value: "done"}}
				}
			case "migrated changes":
				it.Connector = nil
				it.Lark = &InboxLark{AccountID: 1, FeedID: "10"}
				changes = []DocChange{{Ref: "row", Field: "status", Value: "done"}}
			case "unsupported":
				it.Connector = nil
			}
			h.Service.inbox.mu.Unlock()
			const clientID = "33333333-3333-4333-8333-333333333333"
			if _, err := h.Service.replyInboxDo(ctx, it.ID, "I'll share the results later.", clientID, false, false, changes...); err == nil {
				t.Fatal("fixture unexpectedly supported this reply")
			}
			if got := outwardReceipts(t, h.Service.store()); len(got) != 0 {
				t.Fatalf("reply rejected before a provider attempt left an outward intent: %+v", got)
			}
			if len(c.replies) != 0 {
				t.Fatal("unsupported reply reached the provider")
			}
			if it.Connector != nil {
				h.Service.inbox.mu.Lock()
				it.Connector.CanReply = true
				h.Service.inbox.mu.Unlock()
				// Reusing the request ID after correcting the unsupported
				// action must not confirm the text that was never sent.
				if _, err := h.Service.replyInboxDo(ctx, it.ID, "Here are the results.", clientID, false, false); err != nil {
					t.Fatal(err)
				}
				if got := outwardReceipts(t, h.Service.store()); len(got) != 0 {
					t.Fatalf("a later valid reply confirmed an unsent promise: %+v", got)
				}
			}
		})
	}
}

func outwardReviewRecord(t *testing.T, s *Service, task string, receipt map[string]any) error {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"id": task, "outward_reply": receipt})
	mustDo(t, err)
	_, err = s.toolTodoUpdate(context.Background(), "server", "conv1", raw)
	return err
}

func TestOutboundPromiseExplicitReceiptMustStayInItsTopic(t *testing.T) {
	for _, tc := range []struct {
		name, topic, first, wrong, update string
	}{
		{"feishu",
			"https://applink.feishu.cn/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_example",
			"https://applink.feishu.cn/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_example&message_id=om_first",
			"https://applink.feishu.cn/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_other&message_id=om_other",
			"https://applink.feishu.cn/client/thread/open?message_id=om_update&open_thread_id=omt_example&open_chat_id=oc_example"},
		{"lark",
			"https://applink.larksuite.com/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_example",
			"https://applink.larksuite.com/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_example&message_id=om_first",
			"https://applink.larksuite.com/client/thread/open?open_chat_id=oc_other&open_thread_id=omt_example&message_id=om_other",
			"https://applink.larksuite.com/client/thread/open?open_chat_id=oc_example&open_thread_id=omt_example&message_id=om_update"},
		{"generic path", "https://example.com/topics/17", "https://example.com/topics/17#first",
			"https://example.com/topics/18#other", "https://example.com/topics/17#update"},
		{"generic query", "https://example.com/discuss?topic=17", "https://example.com/discuss?topic=17#first",
			"https://example.com/discuss?topic=18#other", "https://example.com/discuss?topic=17#update"},
		{"different source", "https://example.com/topics/17", "https://example.com/topics/17#first",
			"https://github.com/example/project/issues/17#issuecomment-101", "https://example.com/topics/17#update"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := &memStore{}
			s, _ := newQuietServiceOn(t, st)
			holdDigest(s)
			task, err := s.createTodo(ctx, "Example follow-up", "", "conv1", "")
			mustDo(t, err)
			at := time.Now().Add(-time.Hour).UTC()
			receipt := map[string]any{"topic_url": tc.topic, "sent_url": tc.first,
				"text": "I'll share the results later.", "sent_at": at}
			mustDo(t, outwardReviewRecord(t, s, task.ID, receipt))
			receipt["sent_url"], receipt["text"], receipt["sent_at"] = tc.wrong, "Here are the results.", at.Add(time.Minute)
			if err := outwardReviewRecord(t, s, task.ID, receipt); err == nil {
				t.Fatal("a receipt from another conversation was accepted")
			}
			if got := outwardReceipts(t, st); len(got) != 1 || !got[0].FulfilledAt.IsZero() {
				t.Fatalf("a cross-topic receipt mutated the promise: %+v", got)
			}
			receipt["sent_url"] = tc.update
			mustDo(t, outwardReviewRecord(t, s, task.ID, receipt))
			if got := outwardReceipts(t, st); len(got) != 2 || got[0].FulfilledAt.IsZero() {
				t.Fatalf("valid same-topic update did not fulfill its promise: %+v", got)
			}
		})
	}
}

type outwardAttachmentFailStore struct {
	DB           *db.DB
	failure      atomic.Int32
	ledgerWrites atomic.Int32
}

func (st *outwardAttachmentFailStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, at time.Time) (*db.TodoRow, error) {
	if st.failure.Load() == 1 {
		return nil, errors.New("task notes unavailable")
	}
	return st.DB.EditTodo(ctx, id, e, at)
}

func (st *outwardAttachmentFailStore) PutTodoSupervision(ctx context.Context, r db.TodoSupervisionRow) error {
	if st.failure.Load() == 2 {
		return errors.New("task supervision unavailable")
	}
	return st.DB.PutTodoSupervision(ctx, r)
}

func (st *outwardAttachmentFailStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == "assistant.outbound_commitments" && st.ledgerWrites.Add(1) >= 3 && st.failure.Load() == 3 {
		return errors.New("final ledger write unavailable")
	}
	return st.DB.PutSetting(ctx, key, value)
}

func TestOutboundPromiseReceiptRetriesIncompleteAttachment(t *testing.T) {
	for i, name := range []string{"notes", "supervision", "final ledger write"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := &outwardAttachmentFailStore{DB: todoTestDB(t)}
			s, f := newQuietServiceOn(t, overrideDB(st.DB, st))
			holdDigest(s)
			task, err := s.createTodo(ctx, "Example follow-up", "", "conv1", "")
			mustDo(t, err)
			at := time.Now().Add(-time.Hour).UTC()
			topic := "https://github.com/example/project/issues/17"
			receipt := map[string]any{"topic_url": topic, "sent_url": topic + "#issuecomment-101",
				"text": "I'll share the results later.", "sent_at": at}
			st.failure.Store(int32(i + 1))
			if err := outwardReviewRecord(t, s, task.ID, receipt); err == nil {
				t.Fatal("fixture did not fail after persisting the sent receipt")
			}
			before := outwardReceipts(t, overrideDB(st.DB, st))
			if len(before) != 1 || !before[0].SentAt.Equal(at) {
				t.Fatalf("failed attachment lost the sent receipt: %+v", before)
			}
			if err := outwardReviewRecord(t, s, task.ID, receipt); err == nil {
				t.Fatal("receipt retry silently succeeded while attachment was still unavailable")
			}
			st.failure.Store(0)
			mustDo(t, outwardReviewRecord(t, s, task.ID, receipt))
			got := outwardReceipts(t, overrideDB(st.DB, st))
			task = todoNow(s, task.ID)
			if len(got) != 1 || !got[0].SentAt.Equal(before[0].SentAt) || !got[0].DueAt.Equal(before[0].DueAt) ||
				strings.Count(task.Notes, "<!-- outward-promise:") != 1 || !strings.Contains(task.Notes, receipt["text"].(string)) ||
				task.Supervision == nil {
				t.Fatalf("retry did not finish the original attachment exactly once: receipts=%+v task=%+v", got, task)
			}
			if len(f.notices()) != 0 {
				t.Fatal("receipt-only recovery sent another outward message")
			}
		})
	}
}

func TestOutboundPromiseReceiptRetryPreservesKnownDeliveryTime(t *testing.T) {
	ctx := context.Background()
	st := outwardReceiptFail()
	s, _ := newQuietServiceOn(t, st)
	holdDigest(s)
	task, err := s.createTodo(ctx, "Example follow-up", "", "conv1", "")
	mustDo(t, err)
	at := time.Now().Add(-time.Hour).UTC()
	topic := "https://github.com/example/project/issues/17"
	receipt := map[string]any{"topic_url": topic, "sent_url": topic + "#issuecomment-101",
		"text": "I'll share the results later.", "sent_at": at}
	if err := outwardReviewRecord(t, s, task.ID, receipt); err == nil {
		t.Fatal("fixture did not lose the initial receipt write")
	}
	// The exact same receipt remains the original delivery, even if its
	// recording is retried later with the caller's current timestamp.
	receipt["sent_at"] = at.Add(30 * time.Minute)
	mustDo(t, outwardReviewRecord(t, s, task.ID, receipt))
	got := outwardReceipts(t, st)
	if len(got) != 1 || !got[0].SentAt.Equal(at) || !got[0].DueAt.Equal(at.Add(24*time.Hour)) {
		t.Fatalf("retry changed the known delivery time or promise deadline: %+v", got)
	}
}

func TestOutboundPromiseReceiptRetryDoesNotReopenCompletedTask(t *testing.T) {
	ctx := context.Background()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	holdDigest(s)
	task, err := s.createTodo(ctx, "Example follow-up", "", "conv1", "")
	mustDo(t, err)
	topic := "https://github.com/example/project/issues/17"
	receipt := map[string]any{"topic_url": topic, "sent_url": topic + "#issuecomment-101",
		"text": "I'll share the results later.", "sent_at": time.Now().Add(-time.Hour).UTC()}
	mustDo(t, outwardReviewRecord(t, s, task.ID, receipt))
	done := true
	if _, err := s.editTodo(ctx, task.ID, db.TodoEdit{Done: &done}); err != nil {
		t.Fatal(err)
	}
	mustDo(t, outwardReviewRecord(t, s, task.ID, receipt))
	got := outwardReceipts(t, st)
	s.todos.mu.RLock()
	tasks := len(s.todos.todos)
	s.todos.mu.RUnlock()
	if len(got) != 1 || got[0].Reply.TodoID != task.ID || tasks != 1 || todoNow(s, task.ID).DoneAt == nil {
		t.Fatalf("receipt retry reopened or replaced the owner's completed task: receipts=%+v tasks=%d", got, tasks)
	}
}

type outwardLostUpdateReceiptStore struct {
	DB          *db.DB
	text        string
	armed       bool
	dropped     int
	deliveredAt time.Time
}

func (st *outwardLostUpdateReceiptStore) PutSetting(ctx context.Context, key string, value any) error {
	if key == "assistant.outbound_commitments" && st.armed {
		raw, _ := json.Marshal(value)
		var entries []outwardReceipt
		_ = json.Unmarshal(raw, &entries)
		for _, e := range entries {
			if e.Reply.Text == st.text && !e.SentAt.IsZero() {
				st.armed = false
				st.dropped++
				st.deliveredAt = e.SentAt
				return errors.New("synthetic update receipt write failure")
			}
		}
	}
	return st.DB.PutSetting(ctx, key, value)
}

func outwardReplayReviewHub(t *testing.T, store Store, in *fakeInbox) *inboxHub {
	t.Helper()
	s, f := newQuietServiceOn(t, store)
	holdDigest(s)
	if in == nil {
		in = newFakeInbox()
	}
	f.inbox, in.svc = in, s
	h := &inboxHub{Service: s, f: f, in: in}
	h.Service.inbox.init()
	return h
}

func TestOutboundPromiseReceiptWriteFailureCannotFulfillNewerPromise(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "retained manager"
		if restart {
			name = "reconstructed manager"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := &outwardLostUpdateReceiptStore{DB: taskRecoveryDatabase(t), text: "The earlier results are available."}
			h := outwardReplayReviewHub(t, overrideDB(st.DB, st), nil)
			c := &replyRacingConnector{inboxConnector: inboxConnector{things: []connector.InboxThing{thing("a", time.Now())}}}
			h.addConnector(c, false)
			h.collectInbox(ctx, roundPoll)
			it := openItem(t, h)
			send := func(text, id string) {
				t.Helper()
				if _, err := h.Service.replyInboxDo(ctx, it.ID, text, id, false, false); err != nil {
					t.Fatal(err)
				}
			}
			send("I'll share the results later.", "original-promise")
			st.armed = true
			send(st.text, "old-update")
			if st.dropped != 1 {
				t.Fatal("fixture did not lose exactly the old update's receipt")
			}
			entries := outwardReceipts(t, overrideDB(st.DB, st))
			if len(entries) != 2 || !entries[1].SentAt.IsZero() || entries[1].Promise {
				t.Fatalf("failed receipt did not leave a persisted non-promise intent: %+v", entries)
			}
			const newer = "I'll post an update within 3 hours."
			send(newer, "newer-promise")
			before := outwardReceipts(t, overrideDB(st.DB, st))
			if len(before) != 3 || !before[2].FulfilledAt.IsZero() || !st.deliveredAt.Before(before[2].SentAt) {
				t.Fatalf("fixture did not establish old delivery before the newer promise: %+v", before)
			}
			if restart {
				h = outwardReplayReviewHub(t, overrideDB(st.DB, st), h.in)
				mustDo(t, h.Service.inboxReady(ctx))
			}
			// The newer reply replaced the last-text local duplicate guard, so
			// retrying the old ID reaches the provider's Already readback.
			send(st.text, "old-update")
			got := outwardReceipts(t, overrideDB(st.DB, st))
			if len(c.replies) != 3 || len(got) != 3 || got[1].SentAt.IsZero() || !got[2].FulfilledAt.IsZero() {
				t.Fatalf("old provider readback fulfilled a newer promise or resent: sends=%d entries=%+v", len(c.replies), got)
			}
			if !restart && !got[1].SentAt.Equal(st.deliveredAt) {
				t.Fatal("known successful delivery was redated during bookkeeping retry")
			}
			send("Here are the current results.", "fresh-update")
			got = outwardReceipts(t, overrideDB(st.DB, st))
			if len(c.replies) != 4 || got[2].FulfilledAt.IsZero() {
				t.Fatal("a genuinely new provider send did not fulfill the newer promise")
			}
		})
	}
}

func TestOutboundPromiseUntrackedOldProviderReplayCannotFulfillNewerPromise(t *testing.T) {
	ctx := context.Background()
	h := outwardReplayReviewHub(t, newInboxMemStore(), nil)
	c := &replyRacingConnector{inboxConnector: inboxConnector{things: []connector.InboxThing{thing("a", time.Now())}}}
	h.addConnector(c, false)
	h.collectInbox(ctx, roundPoll)
	it := openItem(t, h)
	const oldText = "The earlier results are available."
	// The provider remembers a successful update from before tracking started.
	// Its first Persona intent is created only when it is retried later.
	sendID := replySendID(it.ID, oldText, "old-untracked-update", nil)
	if _, err := h.in.sendOnce(sendID, func() error {
		return c.Reply(ctx, connector.InboxReply{Thread: it.Connector.Thread, Text: oldText})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Service.replyInboxDo(ctx, it.ID, "I'll share the results later.", "new-promise", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Service.replyInboxDo(ctx, it.ID, oldText, "old-untracked-update", false, false); err != nil {
		t.Fatal(err)
	}
	got := outwardReceipts(t, h.Service.store())
	if len(c.replies) != 2 || len(got) != 2 || !got[0].FulfilledAt.IsZero() || got[1].SentAt.IsZero() {
		t.Fatalf("old provider readback with a later intent fulfilled the new promise: sends=%d entries=%+v", len(c.replies), got)
	}
}

func TestOutboundPromiseColdReceipt(t *testing.T) {
	st := taskRecoveryDatabase(t)
	ctx := t.Context()
	old := time.Now().UTC().Add(-8 * 24 * time.Hour)
	reply := outboundReply{ID: "receipt", Topic: "topic", Origin: "conv1", Text: "Send an update"}
	id := "todo_" + outboundvoice.OutboundID(reply.Topic, reply.ID)
	const original = "  Original notes\n<!-- outward-attempt:receipt -->\n"
	seedTodos(t, st, db.TodoRow{
		ID: id, Title: "Update", Notes: original, Origin: reply.Origin,
		CreatedAt: old, UpdatedAt: old, DoneAt: &old,
	})
	entry := outboundCommitment{Reply: reply, Promise: true, PreparedAt: old}
	mustDo(t, st.PutSetting(ctx, outboundCommitmentsKey, []outboundCommitment{entry}))
	restart := func() *Service {
		s, _ := newQuietServiceOn(t, st)
		mustDo(t, s.ensureTodosLoaded(ctx))
		if header := todoNow(s, id); header.Notes != "" || header.DoneAt == nil {
			t.Fatal("expected a cold receipt")
		}
		return s
	}
	s := restart()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.attachOutboundTodo(cancelled, &entry); !errors.Is(err, context.Canceled) {
		t.Fatalf("fallback read error = %v", err)
	}
	if err := s.outboundCompletionError(ctx, id); err == nil || !strings.Contains(err.Error(), "verify") {
		t.Fatalf("unconfirmed delivery was not held: %v", err)
	}
	entry.SentAt = old
	mustDo(t, s.attachOutboundTodo(ctx, &entry))
	mustDo(t, restart().attachOutboundTodo(ctx, &entry))
	entry.FulfilledAt = time.Now().UTC()
	mustDo(t, restart().clearOutboundDecision(ctx, entry))
	mustDo(t, restart().clearOutboundDecision(ctx, entry))
	row, err := st.GetTodo(ctx, id)
	mustDo(t, err)
	if entry.Reply.TodoID != id || row.DoneAt == nil || !strings.HasPrefix(row.Notes, original) ||
		strings.Count(row.Notes, "outward-promise:receipt") != 1 || strings.Count(row.Notes, "outward-fulfilled:receipt") != 1 {
		t.Fatalf("receipt changed original notes or duplicated a marker: %q", row.Notes)
	}
}
