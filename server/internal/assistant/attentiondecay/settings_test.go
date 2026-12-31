package attentiondecay_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

func TestSettingsAppendPrunesExpiredFacts(t *testing.T) {
	ctx := t.Context()
	db := &platformtest.MemStore{}
	store := attentiondecay.NewSettingsStore(db)
	now := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	cutoff := now.Add(-attentiondecay.Retention)
	recorder, err := attentiondecay.Open(configFile(t, []byte(`{"assistant":{"attention_decay":true}}`)), store, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	event := w.AttentionDecayEvent{SourceKey: w.AttentionDecaySourceAssistant, Kind: w.NotificationKindNotifyUser, Outcome: w.AttentionDecayPresented}
	for _, at := range []time.Time{cutoff.Add(-time.Second), cutoff} {
		event.At = at
		if err := store.Append(ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	if err := recorder.Record(ctx, event.SourceKey, event.Kind, w.AttentionDecayActed); err != nil {
		t.Fatal(err)
	}
	var got []w.AttentionDecayEvent
	if _, err := db.Setting(ctx, attentiondecay.EventsSetting, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != event || got[1].At != now || got[1].Outcome != w.AttentionDecayActed {
		t.Fatalf("stored facts = %+v", got)
	}
}
