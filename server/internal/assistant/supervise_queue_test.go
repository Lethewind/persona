//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestQueuedLeaderDecisionFreshness(t *testing.T) {
	s, f, task := newSupervisedService(t)
	waitsForReview(t, s, f, task.ID, "Choose a rollout")
	reviewTask(t, s, task.ID, rolloutDecision())
	settleService(t, s)
	before := len(f.noticesTo("conv1"))
	decision := superviseSignal{Todo: task.ID, Kind: sigEscalated, To: "conv1", DecisionAskedAt: askOf(s, task.ID).AskedAt}
	stuck := superviseSignal{Todo: task.ID, Kind: sigLeaderStuck, To: "conv1", Key: "stuck"}
	msg := digestRelayMsg([]superviseSignal{decision, stuck}, time.Now())
	failSupervisionIf(t, s.queueRelay("conv1", msg) != 1, "decision did not enter the queue")
	acceptancetest.Edit(s.accept, task.ID, func(a *acceptance.Ask) { a.AcceptedAt = time.Now() })
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, s.queuedFor("conv1") != 0, "completed decision still queued")
	got := f.noticesTo("conv1")[before:]
	failSupervisionIf(t, len(got) != 1 || !strings.Contains(got[0], "signal=leader_stuck") || strings.Contains(got[0], "signal=escalated"), "expected only the stuck leader to wake Main: %q", got)
}

func TestQueuedRoutineSignalsStayQuietWhenTaskWaitsForUser(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Waiting for owner", "Still active")
	if _, _, err := s.updateSupervision(t.Context(), tasks[0].ID, func(v *Supervision) bool {
		v.State = reviewNeedsUser
		return true
	}); err != nil {
		t.Fatal(err)
	}
	drainQueuedDigest(t, s, f)
	got := strings.Join(f.noticesTo("conv1"), "\n")
	failSupervisionIf(t, strings.Contains(got, "Waiting for owner") || !strings.Contains(got, "Still active"), "queued digest did not follow the current task states: %s", got)
}

func TestQueuedDigestDropsAcceptedTasks(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example")
	closeTodo(t, s, tasks[0].ID)
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.queuedFor("conv1") != 0, "obsolete digest sent or retained: sends=%q queue=%d", f.notices(), s.queuedFor("conv1"))
}

func TestReportWakeAfterReview(t *testing.T) {
	for _, tc := range []struct {
		name, verdict, report string
		fresh, mergeLateOld   bool
		wantReport            bool
	}{
		{name: "accepted old report", verdict: reviewAccepted, report: upReportDone},
		{name: "parked old report", verdict: reviewParked, report: upReportDone},
		{name: "parked old blocked status", verdict: reviewParked, report: upReportBlocked},
		{name: "parked blocking question", verdict: reviewParked, report: upReportQuestion, wantReport: true},
		{name: "parked new report", verdict: reviewParked, report: upReportDone, fresh: true, wantReport: true},
		{name: "parked new report followed by an older one", verdict: reviewParked, report: upReportDone, fresh: true, mergeLateOld: true, wantReport: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			s.stopSuperviseTimers()
			setSuperviseTimings(s, superviseTimings{gather: time.Nanosecond, every: time.Nanosecond, urgent: time.Nanosecond})
			ctx := t.Context()
			todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
			requireSupervisionOK(t, err)
			requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "conv1", nil, 0))
			at := time.Now().UTC().Add(-time.Minute)
			s.signal(superviseSignal{Todo: todo.ID, Kind: sigAgentSendReplies, Key: "reply", At: at, To: "conv1", Detail: "The Agent replied"})
			s.sendDigest(ctx)
			notices := f.noticesTo("conv1")
			failSupervisionIf(t, len(notices) != 1 || !strings.Contains(notices[0], "signal="+sigAgentSendReplies), "expected the reply in the first batch: %q", notices)
			review := map[string]any{"todo_id": todo.ID, "verdict": tc.verdict}
			if tc.verdict == reviewParked {
				review = waitingPark()
				review["todo_id"] = todo.ID
			}
			_, err = runJSON(t, s, "conv1", "task_review", review)
			requireSupervisionOK(t, err)
			old := superviseSignal{Todo: todo.ID, Kind: sigReport, Report: tc.report, Key: at.Format(time.RFC3339Nano), At: at, Detail: "Earlier Agent report"}
			wantDetail := old.Detail
			if tc.fresh {
				fresh := old
				fresh.At = time.Now().UTC()
				fresh.Key = fresh.At.Format(time.RFC3339Nano)
				fresh.Detail = "New verification evidence from the Agent"
				s.signal(fresh)
				wantDetail = fresh.Detail
			}
			if !tc.fresh || tc.mergeLateOld {
				s.signal(old)
			}
			s.sendDigest(ctx)
			got := f.noticesTo("conv1")
			if tc.wantReport {
				failSupervisionIf(t, len(got) != 2 || !strings.Contains(got[1], "signal="+sigReport) || !strings.Contains(got[1], wantDetail), "expected a second batch with the actionable report: %q", got)
			} else if len(got) != 1 {
				t.Fatalf("stale report woke the supervisor: %q", got)
			}
		})
	}
}

func TestQueuedReportRecheckedAfterParking(t *testing.T) {
	s, f := newQuietService(t)
	s.stopSuperviseTimers()
	ctx := t.Context()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	todo, err := s.createTodo(ctx, "Check the release", "", "conv1", "")
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, s.superviseTodo(ctx, todo.ID, "conv1", nil, 0))
	at := time.Now().UTC().Add(-time.Minute)
	g := superviseSignal{Todo: todo.ID, Kind: sigReport, Report: upReportDone, Key: at.Format(time.RFC3339Nano), At: at, Detail: "Earlier Agent report"}
	s.signal(g)
	s.sendDigest(ctx)
	failSupervisionIf(t, s.queuedFor("conv1") != 1, "the busy supervisor did not queue the report")
	review := waitingPark()
	review["todo_id"] = todo.ID
	_, err = runJSON(t, s, "conv1", "task_review", review)
	requireSupervisionOK(t, err)
	drainQueuedDigest(t, s, f)
	if got := f.noticesTo("conv1"); len(got) != 0 || s.queuedFor("conv1") != 0 {
		t.Fatalf("old report remained actionable after parking: sends=%q queue=%d", got, s.queuedFor("conv1"))
	}
}

func TestQueuedDigestOnlySendsActionableTasks(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example", "Actionable example")
	closeTodo(t, s, tasks[0].ID)
	drainQueuedDigest(t, s, f)
	notices := f.notices()
	failSupervisionIf(t, len(notices) != 1 || strings.Contains(notices[0], "Accepted example") || !strings.Contains(notices[0], "Actionable example"), "mixed digest: %q", notices)
	failSupervisionIf(t, s.queuedFor("conv1") != 0, "delivered digest remains queued")
}

func TestQueuedDigestRechecksAfterRestart(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example")
	closeTodo(t, s, tasks[0].ID)
	s.relays.mu.Lock()
	raw, err := json.Marshal(s.relays.st)
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, json.Unmarshal(raw, &s.relays.st))
	s.relays.mu.Unlock()
	s.supervise.mu.Lock()
	s.supervise.queued = nil
	s.supervise.mu.Unlock()
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.queuedFor("conv1") != 0, "reloaded obsolete digest: %q", f.notices())
}

func TestQueuedDigestUsesCurrentSupervisor(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Reassigned example")
	s.todos.mu.Lock()
	s.todos.todos[tasks[0].ID].Supervision.Supervisor = "conv2"
	s.todos.mu.Unlock()
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.queuedFor("conv1") != 0 || s.queuedFor("conv2") != 1, "wrong routing: sends=%q old=%d new=%d", f.notices(), s.queuedFor("conv1"), s.queuedFor("conv2"))
	idle := proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle}
	f.setSessions("server", idle)
	s.drainRelays("server", []proto.Session{idle})
	waitFor(t, "new supervisor received digest", func() bool { return s.queuedFor("conv2") == 0 })
	f.mu.Lock()
	defer f.mu.Unlock()
	failSupervisionIf(t, len(f.sends) != 1 || f.sends[0]["session_id"] != "conv2", "send targets: %+v", f.sends)
}

// A failing read is unknown, not evidence that the pending tasks disappeared. Its other store calls go to an in-memory
// Store, never a nil one: the service's background work keeps calling the store it is given.
type unreadableDigestTasks struct {
	Store
	todoStore
}

func (unreadableDigestTasks) ListTodos(context.Context) ([]db.TodoRow, error) {
	return nil, errors.New("synthetic unavailable tasks")
}

// Setting fails too: the settings in effect are the last good ones (settingsLastGood), as with any unreadable store. The
// drain reads them for the switch for automatic supervision messages.
func (unreadableDigestTasks) Setting(context.Context, string, any) (bool, error) {
	return false, errors.New("synthetic unavailable settings")
}

func TestQueuedDigestKeepsUnreadableTasks(t *testing.T) {
	s, f, _ := queuedDigestFixture(t, "Recoverable example")
	oldStore := s.storeAccessor()
	mem := &memStore{}
	s.setStore(func() Store { return unreadableDigestTasks{Store: mem} })
	s.todos.mu.Lock()
	s.todos.loaded = false
	s.todos.mu.Unlock()
	// The relay book is already loaded; the task read is the only failed dependency.
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.queuedFor("conv1") != 1, "unknown task state sent or dropped")
	s.setStore(oldStore)
	s.todos.mu.Lock()
	s.todos.loaded = true
	s.todos.mu.Unlock()
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 1 || s.queuedFor("conv1") != 0, "pending work did not recover")
}

func TestQueuedDigestKeepsFailedCheckpoint(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example", "Recoverable example")
	closeTodo(t, s, tasks[0].ID)
	st := &memStore{}
	st.FailPuts(errors.New("synthetic checkpoint failure"))
	oldStore := s.storeAccessor()
	s.setStore(func() Store { return st })
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 0 || s.queuedFor("conv1") != 1, "failed checkpoint sent or lost work")
	s.setStore(oldStore)
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(f.notices()) != 1 || strings.Contains(f.notices()[0], "Accepted example"), "checkpoint recovery failed")
}

func TestQueuedDigestKeepsFollowingOwnerMessage(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example")
	closeTodo(t, s, tasks[0].ID)
	s.queueRelay("conv1", relayMsg{From: "owner", Tool: askAnswerTool, Text: "Keep this answer", At: time.Now(), Owner: true})
	drainQueuedDigest(t, s, f)
	waitFor(t, "following owner message", func() bool { return len(f.notices()) == 1 })
	// The owner answer can rank ahead of the digest; drain its next idle turn too.
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, s.queuedFor("conv1") != 0, "obsolete digest remains after next idle turn")
	failSupervisionIf(t, !strings.Contains(f.notices()[0], "Keep this answer") || strings.Contains(f.notices()[0], "Accepted example"), "following message: %q", f.notices())
}

func TestQueuedDigestPersistsAcrossServiceRestart(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, newMigratedDatabase(t, db.AllSets), db.AllSets)
	requireSupervisionOK(t, err)
	defer database.Close()
	s, f := newQuietServiceOn(t, database)
	s.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	busy := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking}
	f.setSessions("server", busy)
	task, err := s.createTodo(ctx, "Persisted example", "Verify restart", "conv1", "")
	requireSupervisionOK(t, err)
	s.superviseTodo(ctx, task.ID, "conv1", []string{"Verified"}, 0)
	signals := []superviseSignal{{Todo: task.ID, Kind: sigInterrupted, Key: "cut-off", Detail: "Capacity unavailable"}, {Todo: task.ID, Kind: sigUnjudged, Key: "review", Detail: "Needs review"}}
	s.updateSupervisePending(func(pending map[string]superviseSignal) {
		for _, g := range signals {
			pending[g.id()] = g
		}
	})
	failSupervisionIf(t, !s.deliverDigest(ctx, s.settings(ctx), "conv1", signals, "", time.Now(), time.Time{}), "not queued")
	done := true
	_, readErr := database.UpdateTodo(ctx, task.ID, nil, nil, &done, time.Now())
	requireSupervisionOK(t, readErr)
	again, hub := newQuietServiceOn(t, database)
	again.superviseTimes = superviseTimings{gather: time.Hour, every: time.Hour, urgent: time.Hour}
	drainQueuedDigest(t, again, hub)
	failSupervisionIf(t, len(hub.notices()) != 0 || again.queuedFor("conv1") != 0, "persisted accepted task sent or retained")
	var saved relayState
	_, writeErr := database.Setting(ctx, relayKey, &saved)
	requireSupervisionOK(t, writeErr)
	failSupervisionIf(t, len(saved.Queue["conv1"]) != 0, "obsolete queue still on disk")
}

func TestQueuedDigestUncertainDeliveryKeepsIdentity(t *testing.T) {
	for _, landed := range []bool{false, true} {
		t.Run(fmt.Sprint(landed), func(t *testing.T) {
			s, f, tasks := queuedDigestFixture(t, "Accepted example", "Actionable example")
			s.relays.mu.Lock()
			msg := s.relays.st.Queue["conv1"][0]
			msg.TriedAt = time.Now().Add(-time.Second)
			msg.Looks = relayLookLimit - 1
			s.relays.st.Queue["conv1"][0] = msg
			s.relays.mu.Unlock()
			if landed {
				f.setItems(append(f.items, proto.Item{Role: "user", Kind: proto.KindText, Text: msg.Text, TS: time.Now()})...)
			}
			closeTodo(t, s, tasks[0].ID)
			drainQueuedDigest(t, s, f)
			failSupervisionIf(t, len(f.notices()) != 0, "uncertain send repeated under a new identity")
			if landed {
				failSupervisionIf(t, s.queuedFor("conv1") != 0, "confirmed old delivery remains queued")
			} else {
				s.relays.mu.Lock()
				defer s.relays.mu.Unlock()
				q := s.relays.st.Queue["conv1"]
				failSupervisionIf(t, len(q) != 1 || q[0].Looks != relayLookLimit || q[0].LookAfter.IsZero(), "want an uncertain payload after the final check, got %+v", q)
				got := q[0]
				got.Looks, got.LookAfter = msg.Looks, msg.LookAfter
				failSupervisionIf(t, got != msg, "uncertain payload changed")
			}
		})
	}
}

func TestQueuedDigestDoesNotRememberDrainedSignals(t *testing.T) {
	s, f, _ := queuedDigestFixture(t, "Reviewed example")
	s.relays.mu.Lock()
	markSending(&s.relays, "conv1")
	s.relays.mu.Unlock()
	failSupervisionIf(t, len(s.queuedDigestSignals("conv1")) != 0, "signals on their way could go into a later digest too")
	s.relays.mu.Lock()
	s.relays.sending.Release("conv1")
	s.relays.mu.Unlock()
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, len(s.queuedDigestSignals("conv1")) != 0, "already delivered signals could be merged into a later digest")
}

func TestLegacyQueuedDigestDoesNotHoldRelayWhileWaitingForSupervise(t *testing.T) {
	s, _ := newQuietService(t)
	legacy := superviseSignal{Todo: "legacy-todo", Kind: sigIdle, Key: "legacy-idle", Detail: "legacy text"}
	s.supervise.mu.Lock()
	s.supervise.queued = map[string][]superviseSignal{"conv1": {legacy}}
	s.supervise.mu.Unlock()
	s.relays.mu.Lock()
	s.relays.st.Queue = map[string][]relayMsg{"conv1": {{Tool: superviseTool, Text: "legacy digest"}}}
	s.relays.loaded = true
	s.relays.mu.Unlock()

	// The legacy fallback may wait for the supervision book, but it must not hold the relay lock meanwhile: a signal
	// holding that book needs the relay lock for its durable outbox write, so the reverse order deadlocks both paths.
	s.supervise.mu.Lock()
	result := make(chan []superviseSignal, 1)
	go func() { result <- s.queuedDigestSignals("conv1") }()
	waitForSuperviseMutex(t, "queuedDigestSignals", &s.supervise.mu)
	relayAvailable := make(chan struct{})
	go func() {
		s.relays.mu.Lock()
		s.relays.mu.Unlock()
		close(relayAvailable)
	}()
	available := false
	select {
	case <-relayAvailable:
		available = true
	case <-time.After(500 * time.Millisecond):
	}
	s.supervise.mu.Unlock()
	if !available {
		<-relayAvailable // let the deadlocked fixture unwind before failing the test
		<-result
		t.Fatal("legacy queued digest holds relays.mu while waiting for supervise.mu")
	}
	merged := <-result
	failSupervisionIf(t, len(merged) != 1 || merged[0].Key != legacy.Key, "legacy queued signals = %+v, want %q", merged, legacy.Key)
}

func TestQueuedDigestRefreshKeepsPersistedDeliveryID(t *testing.T) {
	s, f, tasks := queuedDigestFixture(t, "Accepted example", "Actionable example")
	s.relays.mu.Lock()
	original := s.relays.st.Queue["conv1"][0]
	s.relays.mu.Unlock()
	closeTodo(t, s, tasks[0].ID)
	tries := relayTries(f, "conv1")
	f.mu.Lock()
	f.failAssistant = errors.New("synthetic definite refusal")
	f.mu.Unlock()
	drainQueuedDigest(t, s, f)
	s.relays.mu.Lock()
	raw, err := json.Marshal(s.relays.st)
	requireSupervisionOK(t, err)
	requireSupervisionOK(t, json.Unmarshal(raw, &s.relays.st))
	refreshed := s.relays.st.Queue["conv1"][0]
	s.relays.mu.Unlock()
	failSupervisionIf(t, refreshed.Text == original.Text || relayMsgID("conv1", refreshed) != relayMsgID("conv1", original), "refresh changed the persisted once-only delivery identity")
	deliveryIDs := triesOf(f, tries)
	failSupervisionIf(t, len(deliveryIDs) != 1 || deliveryIDs[0] != relayMsgID("conv1", original), "delivery ids: %q", deliveryIDs)
}
