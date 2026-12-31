package notifylog

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/managerconf"
)

func outcomeConfig(t *testing.T, raw string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	if err := os.MkdirAll(managerconf.DefaultDir(home), 0o700); err != nil {
		t.Fatal(err)
	}
	file := managerconf.DefaultFile(home)
	if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestDecayExplicitAcknowledgement(t *testing.T) {
	outcomeConfig(t, `{"assistant":{"attention_decay":true}}`)
	l := newTestLog(t)
	l.Record(t.Context(), w.NotificationRecord{ID: "notice", Kind: w.NotificationKindNotifyUser, Title: "sample", Source: "notify_user"}, false)
	ackNotificationForTest(t, l, "notice", "handled")
	l.Unload()
	ackNotificationForTest(t, l, "notice", "handled")
	raw, ok := l.h.MemStore().Raw(attentiondecay.EventsSetting)
	if !ok {
		t.Fatal("committed user acknowledgement produced no outcome")
	}
	var facts []w.AttentionDecayEvent
	if err := json.Unmarshal(raw, &facts); err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0].Outcome != w.AttentionDecayActed || facts[0].SourceKey != w.AttentionDecaySourceAssistant || facts[0].Kind != w.NotificationKindNotifyUser || facts[0].At.IsZero() {
		t.Fatalf("want one explicit action, got %v", facts)
	}
}

func TestDecayOnlyCommittedActions(t *testing.T) {
	file := outcomeConfig(t, `{"assistant":{"attention_decay":true}}`)
	l := newTestLog(t)
	ctx := t.Context()
	store := l.h.MemStore()
	now := time.Now().UTC()
	l.h.sched.Runs = []schedule.ScheduleRun{
		{ID: "failed", At: now, Status: schedule.RunFailed},
		{ID: "ok", At: now, Status: schedule.RunOK, SessionID: "routine"},
	}
	for _, rec := range []w.NotificationRecord{
		{ID: "auto", Kind: w.NotificationKindRoutinePush, Title: "complete"},
		{ID: "reminder", Kind: w.NotificationKindNotifyUser, Source: "notify_scheduled", Title: "sample"},
		{ID: "pending", Kind: w.NotificationKindNotifyUser, Source: "private-source", Title: "private-title", Body: "private-body"},
		{ID: "unknown", Kind: "future", Title: "sample"},
	} {
		l.Record(ctx, rec, false)
	}
	if err := l.SettleOutbox(ctx, []w.OutboxNotificationResult{
		{ID: "pending", Result: w.NotifyResult{OK: true, Queued: true}},
		{ID: "pending", Result: w.NotifyResult{OK: true}},
	}); err != nil {
		t.Fatal(err)
	}
	listNotificationsForTest(t, l)
	for _, id := range []string{"auto", "run:ok", "unknown"} {
		ackNotificationForTest(t, l, id, "handled")
	}
	ackNotificationForTest(t, l, "auto", "unhandled")
	store.FailPuts(errors.New("write failed"))
	resp := l.serve(httptest.NewRequest(http.MethodPost, "/api/v1/assistant/notifications/pending/ack", nil))
	store.FailPuts(nil)
	if resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed acknowledgement status = %d", resp.Code)
	}
	if _, ok := store.Raw(attentiondecay.EventsSetting); ok {
		t.Fatal("recorded without a committed owner action")
	}
	for _, id := range []string{"pending", "reminder", "run:failed", "run:failed"} {
		ackNotificationForTest(t, l, id, "handled")
	}
	recorder, err := attentiondecay.Open(file, attentiondecay.NewSettingsStore(store), nil)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := recorder.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 3 || stats[0].SourceKey != w.AttentionDecaySourceAssistant || stats[0].Kind != w.NotificationKindNotifyUser ||
		stats[1].SourceKey != w.AttentionDecaySourceSchedule || stats[1].Kind != w.NotificationKindNotifyUser ||
		stats[2].SourceKey != w.AttentionDecaySourceSchedule || stats[2].Kind != w.NotificationKindRoutinePush {
		t.Fatalf("unexpected groups: %+v", stats)
	}
	for _, group := range stats {
		if group.Acted != 1 || group.Presented != 0 || group.Dismissed != 0 || group.Timeout != 0 {
			t.Fatalf("unexpected counts: %+v", group)
		}
	}
	raw, _ := store.Raw(attentiondecay.EventsSetting)
	var facts []map[string]any
	if err := json.Unmarshal(raw, &facts); err != nil {
		t.Fatal(err)
	}
	for _, fact := range facts {
		if len(fact) != 4 || fact["at"] == nil || fact["source_key"] == nil || fact["kind"] == nil || fact["outcome"] != "acted" {
			t.Fatal("unexpected outcome fields")
		}
	}
}

func TestDecayOptOutAndStorageFailure(t *testing.T) {
	file := outcomeConfig(t, `{"assistant":{"attention_decay":true}}`)
	l := newTestLog(t)
	store := l.h.MemStore()
	l.Record(t.Context(), w.NotificationRecord{ID: "off", Kind: w.NotificationKindNotifyUser, Title: "sample"}, false)
	if err := os.WriteFile(file, []byte(`{"assistant":{"attention_decay":false}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ackNotificationForTest(t, l, "off", "handled")
	if _, ok := store.Raw(attentiondecay.EventsSetting); ok {
		t.Fatal("recorded after opt-out")
	}
	if err := os.WriteFile(file, []byte(`{"assistant":{"attention_decay":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store.FailKey(attentiondecay.EventsSetting, errors.New("private database detail"))
	l.Record(t.Context(), w.NotificationRecord{ID: "failed", Kind: w.NotificationKindNotifyUser, Title: "sample"}, false)
	ackNotificationForTest(t, l, "failed", "handled")
	l.Unload()
	if !listNotificationsForTest(t, l)["failed"].Ack.Handled() {
		t.Fatal("statistics failure rolled back the acknowledgement")
	}
	if logs := strings.Join(l.h.Logs(), " "); !strings.Contains(logs, "could not record notification outcome") || strings.Contains(logs, "private") {
		t.Fatal("expected a redacted storage failure")
	}
}
