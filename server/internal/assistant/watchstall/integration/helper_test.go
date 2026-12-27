package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func seedSettings(t *testing.T, st *stallStore, cfg map[string]any) {
	t.Helper()
	base := map[string]any{"machine_id": "server", "main": "conv1"}
	for k, v := range cfg {
		base[k] = v
	}
	if err := st.PutSetting(context.Background(), "assistant", base); err != nil {
		t.Fatal(err)
	}
}

type parkSpec struct {
	parkAt        time.Time
	until         time.Time
	checkedAt     time.Time
	changeAt      time.Time
	maxWaitS      int
	stallAfterS   int
	hash          string
	summary       string
	noObservation bool
	hit           bool
	stopped       bool
}

func parkReviewRaw(t *testing.T, p parkSpec) json.RawMessage {
	t.Helper()
	if p.summary == "" {
		p.summary = "status: running"
	}
	watch := map[string]any{
		"machine": "box", "command": "ci-job status", "trigger": "changed",
	}
	if p.maxWaitS != 0 {
		watch["max_wait_s"] = p.maxWaitS
	}
	if p.stallAfterS != 0 {
		watch["stall_after_s"] = p.stallAfterS
	}
	review := map[string]any{
		"at": p.parkAt.UTC().Format(time.RFC3339Nano), "verdict": "parked",
		"until": p.until.UTC().Format(time.RFC3339Nano), "waiting_on": "external_event",
		"reason": "Wait for CI replays", "park_count": 1,
		"watch_stopped": p.stopped,
		"evidence": map[string]any{
			"kind": "watch", "target": "ci-replay", "wake": "done", "next_actor": "external",
			"watch": watch,
		},
	}
	if !p.noObservation {
		review["watch_observation"] = map[string]any{
			"hit":            p.hit,
			"checked_at":     p.checkedAt.UTC().Format(time.RFC3339Nano),
			"last_change_at": p.changeAt.UTC().Format(time.RFC3339Nano),
			"result": map[string]any{
				"exit_code": 0, "output_hash": p.hash, "summary": p.summary,
			},
		}
	}
	raw, err := json.Marshal([]any{review})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func seedParkedWatch(t *testing.T, st *stallStore, id string, p parkSpec, supervisor string) {
	t.Helper()
	now := time.Now().UTC()
	st.todos = append(st.todos, db.TodoRow{
		ID: id, Title: "CI replay watch", CreatedAt: p.parkAt, UpdatedAt: now, Origin: "conv1",
	})
	st.supervision = append(st.supervision, db.TodoSupervisionRow{
		TodoID: id, Supervisor: supervisor, State: "parked", UpdatedAt: now,
		Reviews: parkReviewRaw(t, p),
	})
}

// setReviewRaw replaces the durable parked review for the seeded todo (a changed reading).
func setReviewRaw(t *testing.T, st *stallStore, id string, raw json.RawMessage) {
	t.Helper()
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.supervision {
		if st.supervision[i].TodoID == id {
			st.supervision[i].Reviews = raw
			return
		}
	}
	t.Fatalf("supervision row %s not found", id)
}

type ledgerIncident struct {
	Key                  string     `json:"key"`
	Cause                string     `json:"cause"`
	Supervisor           string     `json:"supervisor,omitempty"`
	WokeAt               time.Time  `json:"woke_at"`
	EscalatedAt          *time.Time `json:"escalated_at,omitempty"`
	HandledAt            *time.Time `json:"handled_at,omitempty"`
	EscalateAfterSeconds int        `json:"escalate_after_seconds"`
	Detail               string     `json:"detail,omitempty"`
}

func ledger(t *testing.T, st *stallStore) map[string]ledgerIncident {
	t.Helper()
	var doc struct {
		Incidents map[string]ledgerIncident `json:"incidents"`
	}
	ok, err := st.Setting(context.Background(), "assistant.stuck_watch", &doc)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return map[string]ledgerIncident{}
	}
	return doc.Incidents
}

func setLedger(t *testing.T, st *stallStore, inc map[string]ledgerIncident) {
	t.Helper()
	if err := st.PutSetting(context.Background(), "assistant.stuck_watch", map[string]any{"incidents": inc}); err != nil {
		t.Fatal(err)
	}
}

// sweepOnce builds a fresh Service over the shared Store (a restart/pass) and waits for its
// immediate startup supervision sweep to finish. The startup sweep is synchronous inside Run's
// goroutine; a short bounded run is enough for the single pass.
func sweepOnce(t *testing.T, st *stallStore) {
	t.Helper()
	svc, _ := newStallService(t, st)
	runFor(t, svc, 800*time.Millisecond)
}

// sweepUntil runs fresh passes until the predicate is true or fails. Each pass is a new Service
// over the same durable Store, which is the restart semantics the ladder relies on.
func sweepUntil(t *testing.T, st *stallStore, done func(map[string]ledgerIncident) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		sweepOnce(t, st)
		if done(ledger(t, st)) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("condition not met; ledger=%s", mustJSON(t, ledger(t, st)))
		}
		// Each sweepOnce already runs a full Service startup sweep (a bounded run), so no
		// extra fixed delay is needed between fresh passes.
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func parkedSpec(now time.Time, parkAt, obsAt time.Time, maxWaitS, stallAfterS int, hash string) parkSpec {
	return parkSpec{
		parkAt: parkAt, until: now.Add(12 * time.Hour), checkedAt: obsAt, changeAt: obsAt,
		maxWaitS: maxWaitS, stallAfterS: stallAfterS, hash: hash,
	}
}
