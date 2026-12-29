//go:build !assistant_shard || assistant_supervise

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSupervisionPRConflictDedupPersistsAcrossHeadsAndRestart(t *testing.T) {
	st := &memStore{}
	ctx := context.Background()
	now := time.Now()
	url := "https://github.com/example/app/pull/12"
	for i, tc := range []struct {
		todo, url, head string
		want            int
	}{
		{"todo_example", url, "head-a", 1},
		{"todo_example", url, "head-a", 0},
		{"todo_example", url, "head-b", 1},
		{"todo_example", url, "head-a", 0},
		{"todo_other", url, "head-a", 1},
		{"todo_example", "https://github.com/example/app/pull/13", "head-a", 1},
	} {
		// Each pass is a manager restart, beyond the ordinary deduplication window.
		s, _ := newQuietServiceOn(t, st)
		e := prompts.SuperviseEntry{ID: tc.todo, Kind: sigPRConflict, AgentID: fmt.Sprintf("agent-%d", i),
			Last: fmt.Sprintf("Unrelated agent update %d.", i), Ask: "A new question."}
		g := superviseSignal{Todo: tc.todo, Kind: sigPRConflict, Key: tc.url + "@" + tc.head,
			Machine: fmt.Sprintf("machine-%d", i), Session: e.AgentID, To: fmt.Sprintf("conversation-%d", i)}
		out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Duration(i)*time.Hour))
		failSupervisionIf(t, err != nil || len(out) != tc.want, "pass %d (%+v): %d entries, %v; want %d", i, tc, len(out), err, tc.want)
	}
	var history map[string]superviseFingerprint
	if ok, err := st.Setting(ctx, superviseDedupKey, &history); err != nil || !ok || len(history) != 4 {
		t.Fatalf("per-head history = %+v, %v, %v", history, ok, err)
	}
	for key, seen := range history {
		failSupervisionIf(t, !seen.Permanent, "conflict fingerprint expires: %s = %+v", key, seen)
	}
}

func TestSupervisionDraftPRDedupRetriesUndeliveredBeforeGoingPermanent(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx, now := context.Background(), time.Now()
	url := "https://github.com/example/app/pull/12"
	e := prompts.SuperviseEntry{ID: "todo_example", Kind: sigDraftPR}
	g := superviseSignal{Todo: e.ID, Kind: sigDraftPR, Key: url + "@head-a", PRURL: url}
	stopSupervisionTimers(s)
	s.signal(g) // durable delivery obligation, still unacknowledged after the reservation below
	out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now)
	failSupervisionIf(t, err != nil || len(out) != 1, "first reservation = %v, %v", out, err)
	if pending := storedSupervisePending(t, s); pending[g.id()].Key != g.Key {
		t.Fatalf("delivery obligation was not retained before restart: %+v", pending)
	}

	// A restart loses rollback but not the dedup reservation or the pending obligation. The permanent head must not
	// suppress this retry: no delivery or queue admission happened between those two durable writes.
	simulateSupervisionRestart(t, s)
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Hour))
	if err != nil || len(out) != 1 {
		t.Fatalf("undelivered permanent draft was suppressed: %d entries, %v; pending=%+v", len(out), err, storedSupervisePending(t, s))
	}
	s.ackSupervisePending([]superviseSignal{g}) // the retry really went out
	s.supervise.dedupMu.Lock()
	s.ackSupervisionDedupLocked(ctx, []superviseSignal{g})
	s.supervise.dedupMu.Unlock()
	simulateSupervisionRestart(t, s)
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(2*time.Hour))
	failSupervisionIf(t, err != nil || len(out) != 0, "an acknowledged draft head repeated permanently: %v, %v", out, err)
}

func TestSupervisionPRConflictDedupKeepsPermanentEntriesDuringOrdinaryExpiry(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx, now := context.Background(), time.Now()
	e := prompts.SuperviseEntry{ID: "todo_example", Last: "No task delivery yet."}
	conflict := superviseSignal{Todo: e.ID, Kind: sigPRConflict, Key: "https://github.com/example/app/pull/12@head-a"}
	idle := superviseSignal{Todo: e.ID, Kind: sigNeedsYou, Key: "turn-a"} // a kind that keeps the short window (keptUntilChange)
	for _, g := range []superviseSignal{conflict, idle} {
		if _, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now); err != nil {
			t.Fatal(err)
		}
	}
	out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{idle}, now.Add(time.Hour))
	failSupervisionIf(t, err != nil || len(out) != 1, "ordinary fingerprint stopped expiring: %v, %v", out, err)
	out, _, _, err = s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{conflict}, now.Add(2*time.Hour))
	failSupervisionIf(t, err != nil || len(out) != 0, "ordinary cleanup expired a permanent conflict: %v, %v", out, err)
}

func TestSupervisionPRConflictAndAllStoppedDedupHaveIndependentLifetimes(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	task, agents := stoppedFixture(now)
	stopped, ok := allStoppedSignal(task, nil, agents, now)
	failSupervisionIf(t, !ok, "fixture did not produce an all-stopped signal")
	conflict := superviseSignal{Todo: task.ID, Kind: sigPRConflict, Key: "https://github.com/example/app/pull/12@head-a"}
	entries := []prompts.SuperviseEntry{{ID: task.ID, Kind: stopped.Kind}, {ID: task.ID, Kind: conflict.Kind}}
	signals := []superviseSignal{stopped, conflict}
	if out, _, _, err := s.reserveSupervision(ctx, entries, signals, now); err != nil || len(out) != 2 {
		t.Fatalf("initial reservation = %d, %v", len(out), err)
	}
	failSupervisionIf(t, !stopped.immediate() || !conflict.immediate(), "both actionable signals must remain urgent")

	restarted, _ := newQuietServiceOn(t, st)
	if out, _, _, err := restarted.reserveSupervision(ctx, entries, signals, now.Add(time.Hour)); err != nil || len(out) != 0 {
		t.Fatalf("restart or ordinary expiry repeated durable signals: %d, %v", len(out), err)
	}
	requireSupervisionOK(t, restarted.ensureTodosLoaded(ctx))
	task.DoneAt = &now
	restarted.todos.mu.Lock()
	restarted.todos.todos[task.ID] = &task
	restarted.todos.mu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)

	var history map[string]superviseFingerprint
	requireSupervisionOK(t, supervisionEditError(st.Setting(ctx, superviseDedupKey, &history)))
	stoppedKey, _ := digestFingerprint(entries[0], stopped)
	conflictKey, _ := digestFingerprint(entries[1], conflict)
	if _, exists := history[stoppedKey]; exists {
		t.Fatal("closed task retained its all-stopped fingerprint")
	}
	if seen, exists := history[conflictKey]; !exists || !seen.Permanent || seen.Todo != "" {
		t.Fatalf("all-stopped pruning removed or changed conflict history: %+v", history)
	}
}

func TestSupervisionAutomaticSummaryDedupPrunesClosedTasks(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	task, _ := stoppedFixture(now)
	open := task
	open.ID += "_open"
	signals := []superviseSignal{
		{Todo: task.ID, Kind: sigParkedSummary, Key: now.Format(time.DateOnly) + "|dependency", To: "supervisor"},
		{Todo: open.ID, Kind: sigParkedSummary, Key: now.Format(time.DateOnly) + "|dependency", To: "supervisor"},
	}
	entries := []prompts.SuperviseEntry{{ID: task.ID, Kind: sigParkedSummary}, {ID: open.ID, Kind: sigParkedSummary}}
	if out, _, _, err := s.reserveSupervision(ctx, entries, signals, now); err != nil || len(out) != 2 {
		t.Fatalf("initial summary reservation = %d, %v", len(out), err)
	}
	restarted, _ := newQuietServiceOn(t, st)
	if out, _, _, err := restarted.reserveSupervision(ctx, entries, signals, now.Add(time.Hour)); err != nil || len(out) != 0 {
		t.Fatalf("restart or ordinary expiry repeated daily summaries: %d, %v", len(out), err)
	}
	requireSupervisionOK(t, restarted.ensureTodosLoaded(ctx))
	restarted.todos.mu.Lock()
	restarted.todos.todos[task.ID] = &task
	restarted.todos.todos[open.ID] = &open
	restarted.todos.mu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)
	restarted.todos.mu.Lock()
	task.DoneAt = &now
	restarted.todos.mu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)

	var history map[string]superviseFingerprint
	requireSupervisionOK(t, supervisionEditError(st.Setting(ctx, superviseDedupKey, &history)))
	closedKey, _ := digestFingerprint(entries[0], signals[0])
	openKey, _ := digestFingerprint(entries[1], signals[1])
	if _, exists := history[closedKey]; exists {
		t.Fatal("closed task retained its automatic-summary fingerprint")
	}
	if seen, exists := history[openKey]; !exists || !seen.Permanent || seen.Todo != open.ID {
		t.Fatalf("pruning removed or unbound the open task's daily summary: %+v", history)
	}
	// Re-read a legacy receipt that predates task binding; it must not leak forever after closure either.
	history[closedKey] = superviseFingerprint{Hash: now.Format(time.DateOnly), At: now, Permanent: true}
	requireSupervisionOK(t, st.PutSetting(ctx, superviseDedupKey, history))
	restarted.supervise.dedupMu.Lock()
	restarted.supervise.dedup = nil
	restarted.supervise.dedupMu.Unlock()
	restarted.pruneAllStoppedDedup(ctx)
	history = nil
	requireSupervisionOK(t, supervisionEditError(st.Setting(ctx, superviseDedupKey, &history)))
	if _, exists := history[closedKey]; exists {
		t.Fatal("closed task retained its legacy automatic-summary fingerprint")
	}
	if _, exists := history[openKey]; !exists {
		t.Fatal("legacy cleanup removed an open task's summary")
	}
}

func TestSupervisionPRConflictReservationRollbackAndFailure(t *testing.T) {
	st := &memStore{}
	s, _ := newQuietServiceOn(t, st)
	ctx, now := context.Background(), time.Now()
	e := prompts.SuperviseEntry{ID: "todo_example", Kind: sigPRConflict}
	g := superviseSignal{Todo: e.ID, Kind: sigPRConflict, Key: "https://github.com/example/app/pull/12@head-a"}
	out, _, rollback, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now)
	failSupervisionIf(t, err != nil || len(out) != 1, "first reservation = %v, %v", out, err)
	rollback()
	restarted, _ := newQuietServiceOn(t, st)
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(time.Hour))
	failSupervisionIf(t, err != nil || len(out) != 1, "rolled-back conflict was lost after restart: %v, %v", out, err)
	st.FailPuts(errors.New("synthetic dedup write failure"))
	g.Key = "https://github.com/example/app/pull/12@head-b"
	_, kept, _, err := restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(2*time.Hour))
	failSupervisionIf(t, err == nil || len(kept) != 1, "unpersisted reservation was accepted: %v, %v", kept, err)
	st.FailPuts(nil)
	out, _, _, err = restarted.reserveSupervision(ctx, []prompts.SuperviseEntry{e}, []superviseSignal{g}, now.Add(3*time.Hour))
	failSupervisionIf(t, err != nil || len(out) != 1, "failed reservation poisoned the new head: %v, %v", out, err)
}

func TestSupervisionPRConflictFailedDispatchReleasesReservation(t *testing.T) {
	st := &memStore{}
	st.FailKey(relayKey, errors.New("synthetic relay queue read failure"))
	s, f, task := newPRConflictTask(t, st)
	ctx := context.Background()
	if err := s.applyPRStatus(ctx, task, TodoPRStatus{
		URL: task.PRURL, State: "open", HeadOID: "head-a", Conflicts: true, CheckedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	g, ok := pendingPRConflict(s, task.ID)
	failSupervisionIf(t, !ok, "no conflict signal")
	f.mu.Lock()
	f.failAssistant = errors.New("synthetic dispatch failure")
	f.mu.Unlock()
	failSupervisionIf(t, s.deliverDigest(ctx, s.settings(ctx), "conv1", []superviseSignal{g}, "", time.Now(), time.Time{}), "failed dispatch and queue admission were accepted")
	st.FailKey(relayKey, nil)
	f.mu.Lock()
	f.failAssistant = nil
	f.mu.Unlock()
	// Recovery goes through the real digest path: it must persist the restored outbox entry before direct delivery.
	// Calling deliverDigest directly here would bypass the durable prerequisite added with #5732.
	s.superviseTimes = superviseTimings{gather: 1, every: 1, urgent: 1}
	s.sendDigest(ctx)
	waitFor(t, "the recovered conflict after its durable outbox write", func() bool { return len(f.notices()) == 1 })
}

// A park-watch hit opens a new review round even when the worker's answer is the one the supervisor already received:
// the park wake's round Key is part of the fingerprint, so the earlier round's receipt cannot swallow the wake and
// leave the task to the ten-minute cardless fallback (#26188). An ordinary review whose sweep moved its Key stays
// deduplicated (#11614), and so does the park wake's own repeat in the same round.
func TestParkWakeReviewNewRoundBypassesIdenticalAnswerDedup(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	now := time.Now()
	entry := prompts.SuperviseEntry{ID: "todo_watch", Kind: sigReview, AgentID: "worker1", Machine: "box",
		Last: "MR review complete: no blocking findings, ready to approve."}
	g := superviseSignal{Todo: "todo_watch", Kind: sigReview, Machine: "box", Session: "worker1", To: "conv1"}
	for i, tc := range []struct {
		key      string
		parkWake bool
		at       time.Duration
		want     int
	}{
		{"review@2026-12-09T09:35:54Z", false, 0, 1},
		{"review@2026-12-09T09:36:00Z", false, time.Minute, 0},
		{"review@2026-12-09T11:22:28Z", true, 47 * time.Minute, 1},
		{"review@2026-12-09T11:22:28Z", true, 48 * time.Minute, 0},
	} {
		g.Key, g.ParkWake = tc.key, tc.parkWake
		out, kept, _, err := s.reserveSupervision(t.Context(), []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(tc.at))
		failSupervisionIf(t, err != nil || len(out) != tc.want || tc.want == 1 && len(kept) != 1, "pass %d (%+v): out=%d kept=%d err=%v, want %d", i, tc, len(out), len(kept), err, tc.want)
	}
}

type supervisedJobStore struct{ *memStore }

func (*supervisedJobStore) SupervisedJobsWritable(context.Context) error { return nil }
func (*supervisedJobStore) DueSupervisedJobs(context.Context, time.Time, string, string, string) ([]bgjobwire.Job, error) {
	return nil, nil
}
func (*supervisedJobStore) SaveSupervisedJob(context.Context, bgjobwire.Job) error { return nil }
func (*supervisedJobStore) SupervisorJobs(context.Context, bgjobwire.SupervisorID) ([]bgjobwire.Job, error) {
	return nil, nil
}
func (st *supervisedJobStore) SupervisedJob(ctx context.Context, id bgjobwire.JobID) (bgjobwire.Job, error) {
	at := time.Now().Add(-time.Hour)
	j := bgjobwire.Job{ID: id, Title: string(id), SupervisorID: "conv1", Enabled: true, AlertState: "failed", IncidentOpenedAt: &at, IncidentSeq: 1}
	_, err := st.Setting(ctx, string(id), &j)
	return j, err
}

func TestSupervisionJobsWithoutTodo(t *testing.T) {
	t.Setenv("PERSONA_BGJOB_OFF", "")
	s, f := newQuietServiceOn(t, &supervisedJobStore{&memStore{}})
	wake := bgjobwire.Wake{Supervisor: "conv1", AlertState: "failed", IncidentSeq: 1}
	for _, id := range []bgjobwire.JobID{"job_one", "job_two"} {
		wake.JobID = id
		if !s.JobSignal(sigBgJobAlert, "conv1", wake) {
			t.Fatal("not queued", id)
		}
	}
	notices := func() string { return strings.Join(f.notices(), "\n") }
	waitFor(t, "both jobs delivered without a to-do", func() bool {
		return strings.Contains(notices(), "job_one") && strings.Contains(notices(), "job_two")
	})
	settledDigests(t, s)
	g := superviseSignal{Kind: sigBgJobAlert, Key: "bgjob:job_two", To: "conv1", BgJob: &wake}
	e, ok, retry := s.digestEntryForCurrentSignal(t.Context(), g, "")
	if !ok || retry || e.ID != "" || !g.immediate() {
		t.Fatal("missing decision", e)
	}
	if got, _, _, err := s.reserveSupervision(t.Context(), []prompts.SuperviseEntry{e}, []superviseSignal{g}, time.Now().Add(time.Minute)); err != nil || len(got) != 0 {
		t.Fatalf("duplicate delivery: %v %v", got, err)
	}
	wake.Reminder = 2
	failSupervisionIf(t, !s.JobSignal(sigBgJobAlert, "conv1", wake), "reminder blocked")
	waitFor(t, "numbered reminder", func() bool { return strings.Count(notices(), "job_id=job_two") == 2 })
}

func TestSupervisionJobBusyQueueReplacesAndRetries(t *testing.T) {
	t.Setenv("PERSONA_BGJOB_OFF", "")
	st := &supervisedJobStore{&memStore{}}
	s, f := newQuietServiceOn(t, st)
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking})
	wake := bgjobwire.Wake{JobID: "job_busy", Supervisor: "conv1", AlertState: "failed"}
	for _, step := range [][2]int{{1, 0}, {2, 0}, {2, 1}} {
		wake.IncidentSeq, wake.Reminder = step[0], step[1]
		requireSupervisionOK(t, st.PutSetting(t.Context(), string(wake.JobID), map[string]int{"incident_seq": wake.IncidentSeq}))
		failSupervisionIf(t, !s.JobSignal(sigBgJobAlert, "conv1", wake), "outbox rejected %+v", wake)
		settledDigests(t, s)
		q := s.queuedDigestSignals("conv1")
		failSupervisionIf(t, len(q) != 1 || q[0].BgJob == nil || *q[0].BgJob != wake, "queued %+v, want %+v", q, wake)
	}
	st.FailKey(string(wake.JobID), errors.New("transient lookup failure"))
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, s.queuedFor("conv1") != 1 || len(f.notices()) != 0, "lost or sent wake during failed lookup")
	st.FailKey(string(wake.JobID), nil)
	t.Setenv("PERSONA_BGJOB_OFF", "1")
	drainQueuedDigest(t, s, f)
	failSupervisionIf(t, s.queuedFor("conv1") != 1 || len(f.notices()) != 0, "lost or sent muted wake")
	t.Setenv("PERSONA_BGJOB_OFF", "")
	drainQueuedDigest(t, s, f)
	got := f.noticesTo("conv1")
	failSupervisionIf(t, len(got) != 1 || !strings.Contains(got[0], "incident_seq=2") || s.queuedFor("conv1") != 0, "drain: %q", got)
}

func TestSupervisionJobReplayAfterDelivery(t *testing.T) {
	t.Setenv("PERSONA_BGJOB_OFF", "")
	for _, kind := range []string{sigBgJobAlert, sigBgJobCompleted} {
		st := &supervisedJobStore{&memStore{}}
		s, f := newQuietServiceOn(t, st)
		wake := bgjobwire.Wake{JobID: "job_replay", Supervisor: "conv1", AlertState: "failed", IncidentSeq: 1}
		if kind == sigBgJobCompleted {
			wake.AlertState = "completed"
			requireSupervisionOK(t, st.PutSetting(t.Context(), string(wake.JobID), map[string]string{"alert_state": "completed", "observed_state": "completed"}))
		}
		for range 2 {
			failSupervisionIf(t, !s.JobSignal(kind, "conv1", wake), "rejected %s", kind)
			settledDigests(t, s)
			failSupervisionIf(t, len(f.notices()) != 1 || len(storedSupervisePending(t, s)) != 0, "replay %s: %q", kind, f.notices())
		}
		if kind == sigBgJobCompleted {
			g := superviseSignal{Kind: kind, Key: "bgjob:job_replay", To: "conv1", BgJob: &wake}
			out, _, _, err := s.reserveSupervision(t.Context(), []prompts.SuperviseEntry{{Kind: kind}}, []superviseSignal{g}, time.Now().Add(time.Hour))
			failSupervisionIf(t, err != nil || len(out) != 0, "expired completion receipt: %v %v", out, err)
		}
	}
}

func TestSupervisionAskRemindKeysAreNotDeduplicatedWithinWindow(t *testing.T) {
	s, _ := newQuietServiceOn(t, &memStore{})
	base, entries := time.Now(), []prompts.SuperviseEntry{{ID: "todo_1", Kind: sigAsk}}
	for i, key := range []string{"ix_1@0", "ix_1@remind", "ix_1@remind2", "ix_1@remind3"} {
		out, kept, _, err := s.reserveSupervision(t.Context(), entries, []superviseSignal{{Todo: "todo_1", Kind: sigAsk, To: "conv1", Machine: "m1", Session: "s1", Key: key}}, base.Add(time.Duration(i)*time.Minute))
		failSupervisionIf(t, err != nil || len(out) != 1 || len(kept) != 1, "step %s: %v", key, err)
	}
	out, kept, _, err := s.reserveSupervision(t.Context(), entries, []superviseSignal{{Todo: "todo_1", Kind: sigAsk, To: "conv1", Machine: "m1", Session: "s1", Key: "ix_1@remind3"}}, base.Add(5*time.Minute))
	failSupervisionIf(t, err != nil || len(out) != 0 || len(kept) != 0, "dup remind3: %v", err)
}
