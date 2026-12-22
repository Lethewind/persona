package schedule_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
)

type memReceiptStore struct {
	platform.Store
	mu   sync.Mutex
	vals map[string]json.RawMessage
}

func (m *memReceiptStore) Setting(_ context.Context, key string, out any) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, ok := m.vals[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *memReceiptStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.mu.Lock()
	if m.vals == nil {
		m.vals = map[string]json.RawMessage{}
	}
	m.vals[key] = raw
	m.mu.Unlock()
	return nil
}

type receiptGateHost struct {
	schedule.Host
	st platform.Store
}

func (h receiptGateHost) Store() platform.Store { return h.st }
func (h receiptGateHost) Logf(string, ...any)   {}

// TestReceiptGateRefusesAllFiveWritesOnceStopped verifies that GatedReceipts routes Persist, Claim, Reschedule,
// Release, and Complete through Judging.Write and leaves the store unchanged once Stop is called.
func TestReceiptGateRefusesAllFiveWritesOnceStopped(t *testing.T) {
	st := &memReceiptStore{}
	var j roundbind.Judging
	gate := schedule.New(receiptGateHost{st: st}).GatedReceipts(j.Write)

	now := time.Now().UTC()
	rec := schedule.ReceiptRecheckFor("box", "sess-rcpt-1")
	rec.TodoID = "todo_rcpt_1"
	w := schedule.DelayedWait{
		ID:      "rcpt-gate-1",
		Kind:    schedule.DelayedReceiptRecheck,
		At:      now.Add(-time.Second),
		Receipt: rec,
	}
	if _, arm, err := gate.Persist(t.Context(), w); err != nil || !arm {
		t.Fatalf("Persist before stop: arm=%v err=%v", arm, err)
	}
	j.Stop()

	w2 := w
	w2.ID = "rcpt-gate-2"
	w2.Receipt = schedule.ReceiptRecheckFor("box", "sess-rcpt-2")
	w2.Receipt.TodoID = "todo_rcpt_2"
	if _, _, err := gate.Persist(context.Background(), w2); !errors.Is(err, roundbind.ErrStopped) {
		t.Fatalf("Persist after stop: err=%v, want ErrStopped", err)
	}
	if _, _, err := gate.Claim(context.Background(), w.ID, "tok-1", now); !errors.Is(err, roundbind.ErrStopped) {
		t.Fatalf("Claim after stop: err=%v, want ErrStopped", err)
	}
	if _, err := gate.Reschedule(context.Background(), w, now.Add(time.Minute), false); !errors.Is(err, roundbind.ErrStopped) {
		t.Fatalf("Reschedule after stop: err=%v, want ErrStopped", err)
	}
	if _, err := gate.Release(context.Background(), w, "tok-1", now.Add(time.Minute)); !errors.Is(err, roundbind.ErrStopped) {
		t.Fatalf("Release after stop: err=%v, want ErrStopped", err)
	}
	if err := gate.Complete(context.Background(), w.ID, "tok-1"); !errors.Is(err, roundbind.ErrStopped) {
		t.Fatalf("Complete after stop: err=%v, want ErrStopped", err)
	}
	var doc schedule.DelayedWaitDoc
	if ok, err := st.Setting(t.Context(), schedule.DelayedWaitsKey, &doc); err != nil || !ok {
		t.Fatalf("read delayed_waits: ok=%v err=%v", ok, err)
	}
	if len(doc.Waits) != 1 || doc.Waits[0].ID != w.ID || doc.Waits[0].Claim != "" || !doc.Waits[0].At.Equal(w.At) {
		t.Fatalf("delayed_waits mutated after stop: %+v", doc.Waits)
	}
}
