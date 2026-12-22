package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// tellingStore is a database whose writes of the turn ledger that carry a judgment are refused while it is down. The
// hub, its writes of a judgment refused, reads the ledger back (readBacks: one for each judgment that did not land). It
// heals at the read-back after its write of the turn told unjudged (the last judgment's fallback) was refused: an
// outage that lasts through every judgment of a turn and the telling that follows them, and then ends.
type tellingStore struct {
	*db.DB
	down, unread                atomic.Bool
	refused, telling, readBacks atomic.Int32 // the judgment writes refused, those that told the turn unjudged, read-backs
}

func (w *tellingStore) PutSetting(ctx context.Context, key string, v any) error {
	if err := w.refuse(key, v); err != nil {
		return err
	}
	return w.DB.PutSetting(ctx, key, v)
}

// CompareSettingRevision is how the turn ledger is written: it is refused as PutSetting is.
func (w *tellingStore) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	if err := w.refuse(key, v); err != nil {
		return 0, false, err
	}
	return w.DB.CompareSettingRevision(ctx, key, rev, v)
}

// refuse is the error a write of v under key is refused with, nil when it is stored.
func (w *tellingStore) refuse(key string, v any) error {
	if key == "assistant.task_turns" && w.down.Load() {
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), `"judged":{`) {
			w.refused.Add(1)
			w.unread.Store(true)
			if strings.Contains(string(raw), "the judgment did not land") {
				w.telling.Add(1)
			}
			return errors.New("simulated database outage: the turn ledger was not stored")
		}
	}
	return nil
}

func (w *tellingStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	w.readBack(key)
	return w.DB.Setting(ctx, key, out)
}

// SettingWithRevision is how the turn ledger is read: a read back as Setting is.
func (w *tellingStore) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	w.readBack(key)
	return w.DB.SettingWithRevision(ctx, key, out)
}

// readBack counts a read of key that reads the turn ledger back after a refused write.
func (w *tellingStore) readBack(key string) {
	if key == "assistant.task_turns" && w.unread.CompareAndSwap(true, false) {
		w.readBacks.Add(1)
		if w.telling.Load() > 0 {
			w.down.Store(false) // the hub gave the telling up and reads the ledger back: the outage ends here
		}
	}
}

// toldUnjudged reports whether the turn ledger stores task todoID's turn as told unjudged.
func toldUnjudged(t *testing.T, database *db.DB, todoID string) bool {
	t.Helper()
	var doc struct {
		Turns map[string]struct {
			Judged *struct {
				Err string `json:"err"`
			} `json:"judged"`
		} `json:"turns"`
	}
	if ok, err := database.Setting(t.Context(), "assistant.task_turns", &doc); err != nil || !ok {
		return false
	}
	j := doc.Turns[todoID].Judged
	return j != nil && j.Err == "the judgment did not land"
}

// TestToldUnjudgedOnceTheLedgerHeals: every judgment of a turn, and its telling unjudged after the last of them, meet
// an outage of the turn ledger. The sweep does not take the turn for told: once the store heals it tells it unjudged
// after all, with no change of its row and no restart, and the ledger stores that.
func TestToldUnjudgedOnceTheLedgerHeals(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID := "01a27901-telling-parent"
	var st *tellingStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &tellingStore{DB: d}; return st }, parentID)
	now := time.Now().UTC()
	hub.setConnectedAt("box", now)
	pWork := rr5Codex(parentID, "box", "Codex parent", proto.StatusWorking, proto.StateWorking, now, 11)
	hub.setSessions("box", pWork)
	rr5NodeSessions(s, "box", pWork)
	s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: parentID})

	before := hub.judgeCalls.Load()
	st.down.Store(true)
	t1 := now.Add(time.Second)
	hub.setItems(parentID, closedCodexItems(t1, "telling-p1", "Round 1 completed cleanly.")...)
	parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 21)
	hub.setSessions("box", parent)
	rr5NodeSessions(s, "box", parent)
	if !pollUntil(5*time.Second, func() bool { return st.readBacks.Load() >= 1 }) {
		t.Fatalf("the turn's own judgment did not meet the outage: judged=%d refused=%d", hub.judgeCalls.Load()-before, st.refused.Load())
	}
	// Then the sweep's, one each time the loop starts (turnJudgeTries of them), the last followed by its telling. The row
	// moves before each, with the loop stopped, so that no backoff of a row that stayed as it is comes between them; from
	// the telling on it stays as it is.
	for try := int32(1); try <= 3; try++ {
		parent.Rev++
		hub.setSessions("box", parent)
		ended := func() bool { return st.readBacks.Load() > try }
		if try == 3 {
			ended = func() bool { return st.telling.Load() > 0 && !st.down.Load() }
		}
		if !runLoopFor(t, s, 5*time.Second, ended) {
			t.Fatalf("the sweep's judgment %d did not end in the outage: judged=%d read back=%d telling=%d",
				try, hub.judgeCalls.Load()-before, st.readBacks.Load(), st.telling.Load())
		}
	}
	if !runLoopFor(t, s, 8*time.Second, func() bool { return toldUnjudged(t, database, todoID) }) {
		t.Fatalf("a telling the turn ledger did not store was never tried again: telling refused %d times, store down=%v, judged=%d",
			st.telling.Load(), st.down.Load(), hub.judgeCalls.Load()-before)
	}
}
