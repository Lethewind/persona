package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// scriptedModel answers model.complete with one result or error per call, repeating the last one.
type scriptedModel struct {
	mu     sync.Mutex
	calls  []wire.ModelCompleteParams
	answer string
	err    error
}

func (m *scriptedModel) ModelComplete(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, p)
	if m.err != nil {
		return wire.ModelCompleteResult{}, m.err
	}
	return wire.ModelCompleteResult{Text: m.answer, JSON: json.RawMessage(m.answer), Model: "test-model"}, nil
}

func (m *scriptedModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

// recordingNotifier keeps what it was asked to send and fails with err while it is set.
type recordingNotifier struct {
	mu   sync.Mutex
	sent []CaptureID
	err  error
}

func (n *recordingNotifier) NotifySorted(_ context.Context, capture Capture) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = append(n.sent, capture.ID)
	return n.err
}

func (n *recordingNotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.sent)
}

// newRecordService is a service on the production record adapter over the in-memory protocol hub.
func newRecordService(t *testing.T, hub recordHub, options ...Option) (*Service, *hubRecordStore) {
	t.Helper()
	store, err := newHubRecordStore(hub, testScope)
	if err != nil {
		t.Fatal(err)
	}
	return newTestService(t, store, options...), store
}

func storedCapture(t *testing.T, store *hubRecordStore, operation string) Capture {
	t.Helper()
	capture, found, err := store.GetByOperation(t.Context(), testScope, OperationID(operation))
	if err != nil || !found {
		t.Fatalf("read %s: found=%v err=%v", operation, found, err)
	}
	return capture
}

const plainAnswer = `{"action":"keep","title":"Buy oat milk","deep":false,"categories":[]}`

func TestSortingAsksTheModelWithTheNoteAsData(t *testing.T) {
	model := &scriptedModel{answer: `{"action":"research","title":"  A placeholder\ntitle ","deep":true,"categories":["finance"]}`}
	capture := Capture{Source: SourceWatch, Text: "qa: <a placeholder> & note", URL: "https://example.com/qa"}
	got, err := newModelClassifier(model).Classify(t.Context(), capture)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Tagged || got.Title != "A placeholder title" || got.Action != "research" || !got.Deep ||
		len(got.Categories) != 1 || got.Categories[0].Name != "finance" || got.Track != "" || got.AutoFile != nil {
		t.Fatalf("classification = %+v", got)
	}
	call := model.calls[0]
	if len(call.Messages) != 1 || call.Messages[0].Role != "user" ||
		call.Messages[0].Content != `{"note":"qa: <a placeholder> & note\nhttps://example.com/qa","source":"watch"}` {
		t.Fatalf("messages = %+v", call.Messages)
	}
	if strings.Contains(call.System, "placeholder") || call.System == "" || len(call.JSONSchema) == 0 || call.TimeoutSeconds != 60 {
		t.Fatalf("system, schema or timeout is wrong: %+v", call)
	}

	if _, err := newModelClassifier(model).Classify(t.Context(), Capture{Source: SourceWeb, Text: strings.Repeat("x", 2500)}); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(model.calls[1].Messages[0].Content), &sent); err != nil || len(sent.Note) != 2000 {
		t.Fatalf("note of %d characters, %v; want 2000", len(sent.Note), err)
	}
}

func TestAnUnknownCategoryNeverMakesACaptureNameable(t *testing.T) {
	model := &scriptedModel{answer: `{"action":"keep","title":"Secret title","deep":false,"categories":["medical"]}`}
	if got, err := newModelClassifier(model).Classify(t.Context(), Capture{Text: "note"}); err == nil {
		t.Fatalf("an unknown category was dropped, leaving %+v nameable", got)
	}
}

func TestAFailingModelIsTriedFiveTimesThenLeftToTheOwner(t *testing.T) {
	model := &scriptedModel{err: &ext.Error{Code: wire.ModelErrorCodeModelFailed, Message: "upstream failed"}}
	notifier := &recordingNotifier{}
	hub := newMemoryRecordHub()
	service, store := newRecordService(t, hub, WithClassifier(newModelClassifier(model)), WithNotifier(notifier))
	if _, err := service.Create(t.Context(), validCreate("operation-five-tries", "never sorted")); err != nil {
		t.Fatal(err)
	}
	for range maxSortAttempts + 3 {
		// A restarted process keeps the count: it is in the record.
		service, store = newRecordService(t, hub, WithClassifier(newModelClassifier(model)), WithNotifier(notifier))
		if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
		if _, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
	}
	row := storedCapture(t, store, "operation-five-tries")
	if model.count() != maxSortAttempts || row.Status != StatusFailed || row.Attempts != maxSortAttempts {
		t.Fatalf("model calls=%d row=%+v; want five calls and a failed row", model.count(), row)
	}
	if notifier.count() != 0 {
		t.Fatalf("a capture that was never sorted was sent %d times", notifier.count())
	}
}

func TestAnUnavailableModelIsNotATry(t *testing.T) {
	bothPaused := json.RawMessage(`{"attempts":[{"model":"a","code":"model_paused"},{"model":"b","code":"model_unavailable"}]}`)
	onePaused := json.RawMessage(`{"attempts":[{"model":"a","code":"model_paused"},{"model":"b","code":"model_failed"}]}`)
	for _, test := range []struct {
		name  string
		err   error
		tries int
	}{
		{"paused", &ext.Error{Code: wire.ModelErrorCodeModelPaused}, 0},
		{"not configured", &ext.Error{Code: wire.ModelErrorCodeModelUnavailable}, 0},
		{"assistant away", &ext.Error{Code: wire.ModelErrorCodeAssistantOffline}, 0},
		{"consent withdrawn", &ext.Error{Code: wire.ErrorCodePermissionDenied}, 0},
		{"connection closed", ext.ErrClosed, 0},
		{"every candidate unavailable", &ext.Error{Code: wire.ModelErrorCodeModelCandidatesFailed, Data: bothPaused}, 0},
		{"one candidate failed", &ext.Error{Code: wire.ModelErrorCodeModelCandidatesFailed, Data: onePaused}, 1},
		{"refused", &ext.Error{Code: wire.ModelErrorCodeModelRefused}, 1},
		{"timed out", &ext.Error{Code: wire.ModelErrorCodeTimeout}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			model := &scriptedModel{err: test.err}
			service, store := newRecordService(t, newMemoryRecordHub(), WithClassifier(newModelClassifier(model)))
			for _, operation := range []string{"operation-unavailable-1", "operation-unavailable-2"} {
				if _, err := service.Create(t.Context(), validCreate(operation, "waits")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
				t.Fatal(err)
			}
			for _, operation := range []string{"operation-unavailable-1", "operation-unavailable-2"} {
				if row := storedCapture(t, store, operation); row.Status != StatusNew || row.Attempts != test.tries {
					t.Fatalf("row=%+v, want new with %d tries", row, test.tries)
				}
			}
			if test.tries == 0 && model.count() != 1 {
				t.Fatalf("asked an unavailable model %d times in one round", model.count())
			}
		})
	}
}

func TestASortedCaptureIsSortedAndSentOnce(t *testing.T) {
	model := &scriptedModel{answer: plainAnswer}
	notifier := &recordingNotifier{}
	hub := newMemoryRecordHub()
	var store *hubRecordStore
	for range 4 {
		var service *Service
		service, store = newRecordService(t, hub, WithClassifier(newModelClassifier(model)), WithNotifier(notifier))
		if _, err := service.Create(t.Context(), validCreate("operation-only-once", "oat milk")); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
		if _, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
	}
	if model.count() != 1 || notifier.count() != 1 {
		t.Fatalf("model calls=%d notices=%d, want one of each", model.count(), notifier.count())
	}
	if row := storedCapture(t, store, "operation-only-once"); row.Status != StatusSorted || row.Notice != nil {
		t.Fatalf("row=%+v, want sorted with nothing left to send", row)
	}
	if left := len(hub.rows[recordCollectionPending]); left != 0 {
		t.Fatalf("%d rows left in the work index", left)
	}
}

// lostReplyHub commits the batch it is told to and then loses the answer.
type lostReplyHub struct {
	*memoryRecordHub
	loseNext bool
}

func (h *lostReplyHub) RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	result, err := h.memoryRecordHub.RecordsCommit(ctx, batch)
	if err == nil && h.loseNext {
		h.loseNext = false
		return wire.RecordsCommitResult{}, errors.New("reply lost after commit")
	}
	return result, err
}

func TestALostSortReplyIsNotSortedAgainButIsStillSent(t *testing.T) {
	model := &scriptedModel{answer: plainAnswer}
	notifier := &recordingNotifier{}
	hub := &lostReplyHub{memoryRecordHub: newMemoryRecordHub()}
	service, store := newRecordService(t, hub, WithClassifier(newModelClassifier(model)), WithNotifier(notifier))
	if _, err := service.Create(t.Context(), validCreate("operation-lost-sort", "oat milk")); err != nil {
		t.Fatal(err)
	}
	hub.loseNext = true
	if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err == nil {
		t.Fatal("a lost commit reply was reported as success")
	}
	if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
		t.Fatal(err)
	}
	if _, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil {
		t.Fatal(err)
	}
	if model.count() != 1 || notifier.count() != 1 {
		t.Fatalf("model calls=%d notices=%d, want one of each", model.count(), notifier.count())
	}
	if row := storedCapture(t, store, "operation-lost-sort"); row.Status != StatusSorted || row.Notice != nil {
		t.Fatalf("row=%+v", row)
	}
}

func TestAFailingNoticeIsRetriedAtMostFiveTimesWithoutSortingAgain(t *testing.T) {
	model := &scriptedModel{answer: plainAnswer}
	notifier := &recordingNotifier{err: errors.New("hub is away")}
	service, store := newRecordService(t, newMemoryRecordHub(), WithClassifier(newModelClassifier(model)), WithNotifier(notifier))
	if _, err := service.Create(t.Context(), validCreate("operation-notice-retry", "oat milk")); err != nil {
		t.Fatal(err)
	}
	for range maxNoticeAttempts + 3 {
		if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
		if _, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
	}
	if model.count() != 1 || notifier.count() != maxNoticeAttempts {
		t.Fatalf("model calls=%d notice tries=%d", model.count(), notifier.count())
	}
	if row := storedCapture(t, store, "operation-notice-retry"); row.Status != StatusSorted || row.Notice != nil {
		t.Fatalf("row=%+v, want sorted and given up on", row)
	}
}

func TestANoticeWaitsForATransportThatCannotSendTwice(t *testing.T) {
	notifier := &recordingNotifier{err: errNoticeUnavailable}
	service, store := newRecordService(t, newMemoryRecordHub(),
		WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})), WithNotifier(notifier))
	if _, err := service.Create(t.Context(), validCreate("operation-notice-wait", "oat milk")); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
		t.Fatal(err)
	}
	for range maxNoticeAttempts + 3 {
		if _, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil {
			t.Fatal(err)
		}
	}
	if row := storedCapture(t, store, "operation-notice-wait"); row.Notice == nil || row.Notice.Attempts != 0 {
		t.Fatalf("row=%+v, want the notice still waiting", row)
	}
	notifier.err = nil
	if sent, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil || sent != 1 {
		t.Fatalf("sent=%d err=%v once the transport is back", sent, err)
	}
}

func TestSensitiveNoticesAndFactsCarryOnlyACount(t *testing.T) {
	health := taggedClassification("health")
	health.Title = "secret diagnosis"
	for name, capture := range map[string]Capture{
		"categorized": {Text: "secret body", URL: "https://example.com/secret", Classification: health},
		"untagged":    {Text: "secret body", Classification: Classification{Title: "secret title"}},
	} {
		for _, locale := range []string{"en", "zh-Hans", "ja"} {
			title, body := noticeText(capture, locale)
			if title != wordsFor(locale).text("title") || body != wordsFor(locale).count("brief_count", 1) {
				t.Fatalf("%s %s: notice %q / %q", name, locale, title, body)
			}
		}
	}
	plain := taggedClassification()
	plain.Title = "Buy oat milk"
	if _, body := noticeText(Capture{Classification: plain}, "en"); body != "Buy oat milk" {
		t.Fatalf("notice body = %q", body)
	}
	plain.Track = "Home"
	if _, body := noticeText(Capture{Classification: plain}, "en"); !strings.Contains(body, "Buy oat milk") || !strings.Contains(body, "Home") {
		t.Fatalf("notice body with a track = %q", body)
	}
}

func TestRoutineFactsFollowTheBriefingRules(t *testing.T) {
	store := newFixtureStore()
	now := testCurrentTime
	seedRow(store, testScope, 1, StatusNew, "secret-waiting", Classification{}, now)
	private := taggedClassification("finance")
	private.Title = "secret-title"
	seedRow(store, testScope, 2, StatusFiled, "secret-filed", private, now)
	for i := range 7 {
		safe := taggedClassification()
		safe.Title = "Safe \x1b[31m" + strings.Repeat("長", 200)
		safe.Track = strings.Repeat("t", 500)
		seedRow(store, testScope, 10+i, StatusFiled, "body", safe, now.Add(-time.Hour))
	}
	old := taggedClassification()
	old.Title = "outside-the-window"
	seedRow(store, testScope, 30, StatusFiled, "old", old, now.Add(-25*time.Hour))

	service := newTestService(t, store)
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		result, err := service.RoutineFacts(t.Context(), wire.RoutineFactsParams{
			Contribution: routineFactsID, Date: "2026-12-23", Language: language})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.ValidateResult("routine_facts.collect", raw); err != nil {
			t.Fatalf("%s: %v\n%s", language, err, raw)
		}
		words := wordsFor(language)
		if len(result.Facts) != 2 || result.Facts[0] != words.count("brief_waiting", 1) || result.Facts[1] != words.count("brief_count", 1) {
			t.Fatalf("%s: facts = %q", language, result.Facts)
		}
		if len(result.Sections) != 1 || strings.Count(result.Sections[0].Body, "\n") != briefRowsMost+1 ||
			!strings.HasPrefix(result.Sections[0].Body, words.text("brief_window")+"\n") ||
			!strings.Contains(result.Sections[0].Body, words.count("brief_more", 2)) {
			t.Fatalf("%s: sections = %+v", language, result.Sections)
		}
		for _, hidden := range []string{"secret", "finance", "outside-the-window", "\x1b", `\u001b`} {
			if strings.Contains(string(raw), hidden) {
				t.Fatalf("%s: facts contain %q: %s", language, hidden, raw)
			}
		}
	}

	empty, err := newTestService(t, newFixtureStore()).RoutineFacts(t.Context(), wire.RoutineFactsParams{Language: "en"})
	if err != nil || len(empty.Facts) != 0 || len(empty.Sections) != 0 {
		t.Fatalf("an empty inbox contributes %+v, %v", empty, err)
	}
	var missing *Service
	if none, err := missing.RoutineFacts(t.Context(), wire.RoutineFactsParams{Language: "en"}); err != nil || len(none.Facts) != 0 {
		t.Fatalf("without a store: %+v, %v", none, err)
	}
}
