package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func detachRunItems(runID, answer string) []proto.Item {
	return []proto.Item{
		{
			ID:     "u1",
			Role:   "user",
			Kind:   proto.KindText,
			Text:   "Check CI on main",
			Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "CI", Push: PushAsked, ScheduleRunID: runID},
		},
		{
			ID:   "a1",
			Role: "assistant",
			Kind: proto.KindText,
			Text: answer,
		},
	}
}

func conclusionDetachFixture(t *testing.T, relayOn bool, st platform.Store) (*Component, *hubST, Task, ScheduleRun, proto.Session) {
	t.Helper()
	f := readyHubST()
	c := newServiceOnST(t, f, st)
	setSettingsST(c, func(v *settingsST) { v.Main, v.MachineID = "main-1", "server" })
	task := Task{
		ID:           "rt_ci",
		Title:        "CI",
		Prompt:       "Check CI on main",
		Repeat:       RepeatInterval,
		EveryMinutes: 30,
		Enabled:      true,
		Push:         PushAsked,
	}
	run := ScheduleRun{
		ID:        "run_1",
		Kind:      "routine",
		RefID:     task.ID,
		Title:     task.Title,
		Status:    RunOK,
		Phase:     assistantwire.ScheduleSucceeded,
		Push:      PushAsked,
		MachineID: "server",
		SessionID: "own-ci",
	}
	sess := proto.Session{
		MachineID: "server",
		SessionID: run.SessionID,
		Status:    proto.StatusDone,
		State:     proto.StateIdle,
		Rev:       4,
		UpdatedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC),
		LastText:  "Two jobs failed: lint and e2e.",
	}
	f.mu.Lock()
	f.conclusionRelay = relayOn
	f.mainBackgroundToNotifications = true
	f.items = detachRunItems(run.ID, "Two jobs failed: lint and e2e.")
	f.sessions["server"] = []proto.Session{sess}
	f.syncLocked()
	f.mu.Unlock()
	return c, f, task, run, sess
}

func seedRunForDetachTest(t *testing.T, c *Component, run ScheduleRun) {
	t.Helper()
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		t.Fatalf("LockedSchedule: %v", err)
	}
	sc.Runs = append(sc.Runs, run)
	if c.host.Store() != nil {
		if err := c.saveRunsLocked(context.Background(), sc); err != nil {
			sc.Mu.Unlock()
			t.Fatalf("seed saveRunsLocked: %v", err)
		}
	}
	sc.Mu.Unlock()
}

type failPutStore struct {
	platformtest.MemStore
	mu     sync.Mutex
	err    error
	onFail func()
}

func (s *failPutStore) PutSetting(ctx context.Context, key string, val any) error {
	s.mu.Lock()
	err := s.err
	onFail := s.onFail
	s.mu.Unlock()
	if key == RunsKey && err != nil {
		if onFail != nil {
			onFail()
		}
		return err
	}
	return s.MemStore.PutSetting(ctx, key, val)
}

type casMutatingStore struct {
	platformtest.MemStore
	mu           sync.Mutex
	rev          int64
	raw          json.RawMessage
	onFirstWrite func([]ScheduleRun) []ScheduleRun
	triggered    bool
}

func (s *casMutatingStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != RunsKey || len(s.raw) == 0 {
		return false, nil
	}
	return true, json.Unmarshal(s.raw, out)
}

func (s *casMutatingStore) PutSetting(_ context.Context, key string, val any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != RunsKey {
		return nil
	}
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.raw = b
	s.rev++
	return nil
}

func (s *casMutatingStore) SettingWithRevision(_ context.Context, key string, out any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != RunsKey || len(s.raw) == 0 {
		return 0, false, nil
	}
	if err := json.Unmarshal(s.raw, out); err != nil {
		return 0, false, err
	}
	return s.rev, true, nil
}

func (s *casMutatingStore) CompareSettingRevision(_ context.Context, key string, expected int64, val any) (int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != RunsKey {
		return 0, true, nil
	}
	if !s.triggered && s.onFirstWrite != nil && expected > 0 {
		s.triggered = true
		var cur []ScheduleRun
		_ = json.Unmarshal(s.raw, &cur)
		mutated := s.onFirstWrite(cur)
		b, _ := json.Marshal(mutated)
		s.raw = b
		s.rev++
		return s.rev, false, nil
	}
	if expected != s.rev {
		return s.rev, false, nil
	}
	b, err := json.Marshal(val)
	if err != nil {
		return 0, false, err
	}
	s.raw = b
	s.rev++
	return s.rev, true, nil
}

func (s *casMutatingStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	rev, ok, err := s.CompareSettingRevision(ctx, RunsKey, expected[RunsKey], values[RunsKey])
	if err != nil || !ok {
		return map[string]int64{TasksKey: expected[TasksKey], RunsKey: rev}, false, err
	}
	return map[string]int64{TasksKey: expected[TasksKey] + 1, RunsKey: rev}, true, nil
}

func TestConclusionRelayDetachedOmitsAskedRoutineAndPersistsDurablyIdempotently(t *testing.T) {
	store := &platformtest.MemStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, true, store)
	seedRunForDetachTest(t, c, run)

	c.relayConclusion(context.Background(), task, run, "server", sess, "")

	if kept := keptOf(f); len(kept) != 0 {
		t.Fatalf("expected detached routine conclusion to skip main chat relay, got %+v", kept)
	}
	var persisted []ScheduleRun
	found, err := store.Setting(context.Background(), RunsKey, &persisted)
	if err != nil || !found || len(persisted) != 1 {
		t.Fatalf("persisted runs = (%v, %v, len=%d), want 1", found, err, len(persisted))
	}
	if persisted[0].Summary != "Two jobs failed: lint and e2e." {
		t.Fatalf("Summary = %q, want conclusion persisted", persisted[0].Summary)
	}
	firstCompleted := persisted[0].CompletedAt
	if firstCompleted.IsZero() {
		t.Fatal("CompletedAt was not recorded")
	}

	// Duplicate exit with identical summary is idempotent; a different summary must never overwrite or report true.
	c.relayConclusion(context.Background(), task, run, "server", sess, "")
	if kept := keptOf(f); len(kept) != 0 {
		t.Fatalf("duplicate exit relayed unexpectedly: %+v", kept)
	}
	if !c.recordRunConclusionSummary(context.Background(), run, "Two jobs failed: lint and e2e.") {
		t.Fatal("idempotent recordRunConclusionSummary with matching text should report true")
	}
	if c.recordRunConclusionSummary(context.Background(), run, "Different text") {
		t.Fatal("recordRunConclusionSummary with different text must fail closed and report false")
	}
	var persisted2 []ScheduleRun
	_, _ = store.Setting(context.Background(), RunsKey, &persisted2)
	if !persisted2[0].CompletedAt.Equal(firstCompleted) || persisted2[0].Summary != "Two jobs failed: lint and e2e." {
		t.Fatalf("duplicate exit rewrote persisted summary/CompletedAt: %+v, want %v", persisted2[0], firstCompleted)
	}
}

func TestConclusionRelayDetachedFailOpenCases(t *testing.T) {
	cases := []struct {
		name     string
		store    func() platform.Store
		mutate   func(task *Task, run *ScheduleRun, sess *proto.Session, f *hubST, failure *string)
		seedRun  bool
		wantKept int
	}{
		{
			name: "failure always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, _ *hubST, failure *string) {
				*failure = "provider timeout"
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "every-run push always relays",
			mutate: func(task *Task, run *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {
				task.Push = ""
				run.Push = ""
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "mid-run edit to asked without dispatch-time push evidence fails open",
			mutate: func(task *Task, run *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {
				task.Push = PushAsked
				run.Push = ""
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "briefing Facts always relays",
			mutate: func(task *Task, _ *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {
				task.Facts = true
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "frozen dispatch-time Briefing always relays even if task edited",
			mutate: func(task *Task, run *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {
				task.Facts = false
				task.Report = false
				run.Briefing = true
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "manual run always relays",
			mutate: func(_ *Task, run *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {
				run.Manual = true
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "original main target in NoticeOrigin always relays even after task.SessionID cleared",
			mutate: func(task *Task, run *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {
				task.SessionID = ""
				run.NoticeOrigin = failureNoticeOrigin{MachineID: "server", SessionID: "main-1"}
				run.NoticeOriginSet = true
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "owner-waiting session always relays",
			mutate: func(_ *Task, _ *ScheduleRun, sess *proto.Session, f *hubST, _ *string) {
				sess.State = proto.StateNeedsYou
				f.sessions["server"] = []proto.Session{*sess}
				f.syncLocked()
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "session revision moved on fails open without stale summary",
			mutate: func(_ *Task, _ *ScheduleRun, sess *proto.Session, f *hubST, _ *string) {
				moved := *sess
				moved.Rev = sess.Rev + 1
				f.sessions["server"] = []proto.Session{moved}
				f.syncLocked()
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "mismatched run prompt fails open",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = detachRunItems("run_other", "Different run answer.")
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "empty verified conclusion text fails open even if sess.LastText exists",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = detachRunItems("run_1", "   ")
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn calling notify_user (including failed tool result) always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items,
					proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "n1", ToolName: "mcp__persona__notify_user"},
					proto.Item{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "n1", Text: "push failed", IsError: true},
				)
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn calling ask_user always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items, proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "a1", ToolName: "mcp__persona__ask_user"})
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn calling urgent_call always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items, proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "u1", ToolName: "mcp__persona__urgent_call"})
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn calling inbox_post always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items, proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "i1", ToolName: "mcp__persona__inbox_post"})
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn with folded owner alert attempt always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items, proto.Item{ID: "fold:1", Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, OwnerAlert: proto.FoldOwnerAlertAttempt}})
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn with user-facing task_review always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items,
					proto.Item{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "r1", ToolName: "mcp__persona__task_review", ToolInput: json.RawMessage(`{"verdict":"needs_user"}`)},
					proto.Item{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "r1", Text: "Decision card sent."},
				)
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn with absorbed owner input always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items, proto.Item{ID: "u2", Role: "user", Kind: proto.KindText, Text: "Wait, also check staging", ClientMsgID: "c-1"})
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name: "turn with foreign wake always relays",
			mutate: func(_ *Task, _ *ScheduleRun, _ *proto.Session, f *hubST, _ *string) {
				f.items = append(f.items, proto.Item{ID: "w1", Role: "user", Kind: proto.KindNotice, Wake: true, Text: "Peer finished"})
			},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name:     "storeless host fails open without durable persistence",
			store:    func() platform.Store { return nil },
			mutate:   func(_ *Task, _ *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {},
			seedRun:  true,
			wantKept: 1,
		},
		{
			name:     "store write error fails open",
			store:    func() platform.Store { return &failPutStore{err: errors.New("db unavailable")} },
			mutate:   func(_ *Task, _ *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {},
			seedRun:  false, // seeded directly into sc.Runs below via special handling
			wantKept: 1,
		},
		{
			name:     "missing run record fails open and relays",
			mutate:   func(_ *Task, _ *ScheduleRun, _ *proto.Session, _ *hubST, _ *string) {},
			seedRun:  false,
			wantKept: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var st platform.Store = &platformtest.MemStore{}
			if tc.store != nil {
				st = tc.store()
			}
			c, f, task, run, sess := conclusionDetachFixture(t, true, st)
			failure := ""
			f.mu.Lock()
			tc.mutate(&task, &run, &sess, f, &failure)
			f.mu.Unlock()
			if tc.seedRun {
				seedRunForDetachTest(t, c, run)
			} else if _, isFailPut := st.(*failPutStore); isFailPut {
				sc, err := c.LockedSchedule(context.Background())
				if err != nil {
					t.Fatalf("LockedSchedule: %v", err)
				}
				sc.Runs = append(sc.Runs, run)
				sc.Mu.Unlock()
			}
			c.relayConclusion(context.Background(), task, run, "server", sess, failure)
			if got := len(keptOf(f)); got != tc.wantKept {
				t.Fatalf("kept count = %d, want %d: %+v", got, tc.wantKept, keptOf(f))
			}
		})
	}
}

func TestConclusionRelayDetachedCASConflictFailsOpen(t *testing.T) {
	t.Run("concurrent quiet run during CAS merge does not authorize omission or overwrite quiet", func(t *testing.T) {
		st := &casMutatingStore{
			onFirstWrite: func(runs []ScheduleRun) []ScheduleRun {
				cp := cloneRuns(runs)
				cp[0].Quiet = true
				return cp
			},
		}
		c, f, task, run, sess := conclusionDetachFixture(t, true, st)
		seedRunForDetachTest(t, c, run)

		c.relayConclusion(context.Background(), task, run, "server", sess, "")
		if got := len(keptOf(f)); got != 1 {
			t.Fatalf("expected CAS conflict into quiet run to fail open, kept=%d", got)
		}
		var stored []ScheduleRun
		_, _ = st.Setting(context.Background(), RunsKey, &stored)
		if len(stored) != 1 || !stored[0].Quiet || stored[0].Summary != "" {
			t.Fatalf("stored run after CAS merge = %+v, want Quiet=true and empty Summary", stored)
		}
	})

	t.Run("concurrent run removal during CAS merge fails open", func(t *testing.T) {
		st := &casMutatingStore{
			onFirstWrite: func(_ []ScheduleRun) []ScheduleRun {
				return nil
			},
		}
		c, f, task, run, sess := conclusionDetachFixture(t, true, st)
		seedRunForDetachTest(t, c, run)

		c.relayConclusion(context.Background(), task, run, "server", sess, "")
		if got := len(keptOf(f)); got != 1 {
			t.Fatalf("expected CAS conflict dropping run to fail open, kept=%d", got)
		}
	})
}

func TestConclusionRelayDetachedUnknownMainDoesNotBurnDedup(t *testing.T) {
	store := &platformtest.MemStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, true, store)
	setSettingsST(c, func(v *settingsST) { v.Main = "" })
	seedRunForDetachTest(t, c, run)

	c.relayConclusion(context.Background(), task, run, "server", sess, "")
	if c.conclusions.Seen(run.ID) {
		t.Fatal("unknown main must not mark run as relayed in dedup book")
	}
	if len(keptOf(f)) != 0 {
		t.Fatalf("unexpected relay with unknown main: %+v", keptOf(f))
	}
}

func TestConclusionSummaryPersistsEvenWhenRelayDisabledAndDetachedOn(t *testing.T) {
	store := &platformtest.MemStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, false, store)
	run.At = time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	seedRunForDetachTest(t, c, run)

	c.relayConclusion(context.Background(), task, run, "server", sess, "")

	if kept := keptOf(f); len(kept) != 0 {
		t.Fatalf("expected no relay when relay switch off, got %+v", kept)
	}
	var persisted []ScheduleRun
	found, err := store.Setting(context.Background(), RunsKey, &persisted)
	if err != nil || !found || len(persisted) != 1 || !strings.Contains(persisted[0].Summary, "Two jobs failed") {
		t.Fatalf("persisted runs = (%v, %v, %+v), want persisted summary", found, err, persisted)
	}
}

func TestScheduledRunDispatchPreservesRoutingEvidence(t *testing.T) {
	task := Task{ID: "rt_1", Repeat: RepeatInterval, Push: PushAsked, Facts: true, MachineID: "box", SessionID: "main-1"}
	w := NewScheduledDispatchWait(task, time.Now(), time.Now(), time.Now())
	if w.Dispatch.Push != PushAsked || !w.Dispatch.Facts || w.Dispatch.SessionID != "main-1" {
		t.Fatalf("dispatch missing frozen evidence: %+v", w.Dispatch)
	}
	run := ScheduleRun{
		ID:              "run_99",
		Push:            PushAsked,
		Briefing:        true,
		Manual:          true,
		NoticeOrigin:    failureNoticeOrigin{MachineID: "box", SessionID: "main-1"},
		NoticeOriginSet: true,
	}
	w2 := NewScheduledDispatchWait(Task{ID: "rt_1", Repeat: RepeatInterval, Push: PushAsked}, time.Now(), time.Now(), time.Now())
	w2.Dispatch.SetWatching(run, "box", "run_99", true, "", 0)
	if w2.Dispatch.Push != PushAsked || w2.Dispatch.DispatchPush != PushAsked || !w2.Dispatch.RunBriefing || !w2.Dispatch.RunManual || w2.Dispatch.SessionID != "main-1" {
		t.Fatalf("SetWatching lost frozen routing evidence: %+v", w2.Dispatch)
	}
	// Changing from asked -> every before actual dispatch must overwrite the stale PushAsked snapshot.
	everyRun := run
	everyRun.Push = DispatchPushEvery
	everyRun.Briefing = false
	w2.Dispatch.SetWatching(everyRun, "box", "run_100", false, "", 0)
	if w2.Dispatch.DispatchPush != DispatchPushEvery || w2.Dispatch.Push != PushEvery || w2.Dispatch.RunBriefing {
		t.Fatalf("SetWatching retained stale PushAsked/RunBriefing: %+v", w2.Dispatch)
	}
}

func TestDetachedConclusionRejectsPreliminaryProseStaleVerifiedItemsAndVetoedPersistence(t *testing.T) {
	// 1. Preliminary prose before a tool-only ending must never be treated as a verified conclusion.
	toolEnded := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "Patrol", Source: &proto.MessageSource{Kind: proto.SourcePatrol, Push: PushAsked, ScheduleRunID: "run_1"}},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "Let me check the logs first."},
		{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "bash"},
		{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
	}
	if got := scheduledrun.VerifiedConclusionText(toolEnded, TurnDurationKind, schedulewatch.IsToolResultMedia); got != "" {
		t.Fatalf("VerifiedConclusionText(tool-only ending) = %q, want empty", got)
	}

	// 2. verifiedItems must still fail freshness if the live session moved to a newer Rev.
	store := &platformtest.MemStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, true, store)
	seedRunForDetachTest(t, c, run)
	staleSess := sess
	staleSess.Rev = 5
	f.mu.Lock()
	moved := sess
	moved.Rev = 6
	f.sessions["server"] = []proto.Session{moved}
	items := f.items
	f.syncLocked()
	f.mu.Unlock()
	c.relayConclusionVerified(context.Background(), task, run, "server", staleSess, "", items, true, false)
	if len(keptOf(f)) != 1 {
		t.Fatalf("stale verifiedItems must fail open to relay, got %+v", keptOf(f))
	}
	var persisted []ScheduleRun
	_, _ = store.Setting(context.Background(), RunsKey, &persisted)
	if len(persisted) == 1 && persisted[0].Summary != "" {
		t.Fatalf("stale verifiedItems must not persist summary, got %q", persisted[0].Summary)
	}

	// 3. A vetoed turn (e.g. coalesced owner text) must NEVER persist Summary even with relay off.
	store2 := &platformtest.MemStore{}
	c2, f2, task2, run2, sess2 := conclusionDetachFixture(t, false, store2)
	seedRunForDetachTest(t, c2, run2)
	f2.mu.Lock()
	f2.items = append(f2.items, proto.Item{ID: "u_owner", Role: "user", Kind: proto.KindText, Text: "Hold on"})
	f2.mu.Unlock()
	c2.relayConclusion(context.Background(), task2, run2, "server", sess2, "")
	var persisted2 []ScheduleRun
	_, _ = store2.Setting(context.Background(), RunsKey, &persisted2)
	if len(persisted2) == 1 && persisted2[0].Summary != "" {
		t.Fatalf("vetoed turn persisted summary unexpectedly: %q", persisted2[0].Summary)
	}
}

func TestCASPreservesFirstCommittedSummaryAndKeepsRunsRevOnFailure(t *testing.T) {
	// 1. Competing writer with different summary must preserve first committed summary & CompletedAt and return false.
	firstCompleted := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	store := &casMutatingStore{
		onFirstWrite: func(cur []ScheduleRun) []ScheduleRun {
			cur[0].Summary = "First writer summary"
			cur[0].CompletedAt = firstCompleted
			return cur
		},
	}
	c, _, _, run, _ := conclusionDetachFixture(t, true, store)
	seedRunForDetachTest(t, c, run)
	if c.recordRunConclusionSummary(context.Background(), run, "Second writer summary") {
		t.Fatal("competing writer must not report true when first writer committed a different summary")
	}
	var committed []ScheduleRun
	_, _ = store.Setting(context.Background(), RunsKey, &committed)
	if committed[0].Summary != "First writer summary" || !committed[0].CompletedAt.Equal(firstCompleted) {
		t.Fatalf("first committed summary/CompletedAt overwritten: %+v", committed[0])
	}

	// 2. Exhausted CAS retries must NOT advance sc.runsRev past sc.persistedRuns.
	conflictStore := &alwaysConflictCASStore{MemStore: &platformtest.MemStore{}}
	c2, _, _, run2, _ := conclusionDetachFixture(t, true, conflictStore)
	seedRunForDetachTest(t, c2, run2)
	conflictStore.conflict = true
	sc, err := c2.LockedSchedule(context.Background())
	if err != nil {
		t.Fatalf("LockedSchedule: %v", err)
	}
	revBefore := sc.runsRev
	sc.Mu.Unlock()
	if c2.recordRunConclusionSummary(context.Background(), run2, "Should fail CAS") {
		t.Fatal("expected CAS conflict failure")
	}
	sc, _ = c2.LockedSchedule(context.Background())
	revAfter := sc.runsRev
	sc.Mu.Unlock()
	if revAfter != revBefore {
		t.Fatalf("failed CAS mutated sc.runsRev from %d to %d", revBefore, revAfter)
	}
}

type alwaysConflictCASStore struct {
	*platformtest.MemStore
	rev      int64
	raw      []byte
	conflict bool
}

func (s *alwaysConflictCASStore) PutSetting(_ context.Context, key string, val any) error {
	if key != RunsKey {
		return nil
	}
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	s.raw = b
	s.rev++
	return nil
}

func (s *alwaysConflictCASStore) SettingWithRevision(_ context.Context, key string, dst any) (int64, bool, error) {
	if key != RunsKey || len(s.raw) == 0 {
		return 0, false, nil
	}
	s.rev++
	return s.rev, true, json.Unmarshal(s.raw, dst)
}

func (s *alwaysConflictCASStore) CompareSettingRevision(_ context.Context, key string, _ int64, val any) (int64, bool, error) {
	if key != RunsKey {
		return 0, true, nil
	}
	if s.conflict {
		s.rev++
		return s.rev, false, nil
	}
	b, err := json.Marshal(val)
	if err != nil {
		return 0, false, err
	}
	s.raw = b
	s.rev++
	return s.rev, true, nil
}

func TestUpdateRunCommitsDetachedSummaryAtomicallyWithSettlement(t *testing.T) {
	store := &platformtest.MemStore{}
	c, _, _, run, _ := conclusionDetachFixture(t, true, store)
	run.Phase = assistantwire.ScheduleRunning
	seedRunForDetachTest(t, c, run)

	completedAt := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	run.Summary = "Atomic verified conclusion."
	run.CompletedAt = completedAt
	c.UpdateRun(run, RunOK, "")

	var persisted []ScheduleRun
	found, err := store.Setting(context.Background(), RunsKey, &persisted)
	if err != nil || !found || len(persisted) != 1 {
		t.Fatalf("persisted runs = (%v, %v, len=%d)", found, err, len(persisted))
	}
	if persisted[0].Phase != assistantwire.ScheduleSucceeded || persisted[0].Summary != "Atomic verified conclusion." || !persisted[0].CompletedAt.Equal(completedAt) {
		t.Fatalf("atomic settlement missing phase/summary/CompletedAt: %+v", persisted[0])
	}

	// Non-quiet manual / every-run success without detached summary still persists CompletedAt.
	store2 := &platformtest.MemStore{}
	c2, _, _, run2, _ := conclusionDetachFixture(t, true, store2)
	run2.Phase = assistantwire.ScheduleRunning
	run2.Manual = true
	seedRunForDetachTest(t, c2, run2)
	run2.Summary = ""
	run2.CompletedAt = completedAt
	c2.UpdateRun(run2, RunOK, "")
	var persisted2 []ScheduleRun
	_, _ = store2.Setting(context.Background(), RunsKey, &persisted2)
	if len(persisted2) != 1 || !persisted2[0].CompletedAt.Equal(completedAt) {
		t.Fatalf("manual run did not persist CompletedAt: %+v", persisted2)
	}
}

func TestFailedSettlementWriteNeverAuthorizesConclusionOmission(t *testing.T) {
	store := &failPutStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, true, store)
	run.Phase = assistantwire.ScheduleRunning
	seedRunForDetachTest(t, c, run)

	// Simulate WatchScheduledRun pre-populating Summary+CompletedAt, then UpdateRunResult failing its store write.
	summary, ok := c.prepareDetachedConclusionSummary(context.Background(), task, run, "server", sess, f.items)
	if !ok || summary == "" {
		t.Fatalf("prepareDetachedConclusionSummary = (%q, %v), want eligible", summary, ok)
	}
	run.Summary = summary
	run.CompletedAt = time.Now().UTC()
	store.err = errors.New("db unavailable")
	if _, saveErr := c.UpdateRunResult(run, RunOK, ""); saveErr == nil {
		t.Fatal("expected UpdateRunResult store write failure")
	}

	// Even though in-memory sc.Runs[0] carries the uncommitted summary, recordRunConclusionSummary MUST NOT treat it as durable.
	if c.recordRunConclusionSummary(context.Background(), run, summary) {
		t.Fatal("recordRunConclusionSummary trusted uncommitted in-memory summary after failed UpdateRunResult")
	}
	// relayConclusionVerified with settlementPersisted=false must fail open to Main Chat relay.
	c.relayConclusionVerified(context.Background(), task, run, "server", sess, "", f.items, false, false)
	if len(keptOf(f)) != 1 {
		t.Fatalf("kept notices = %d, want 1 fail-open relay when settlement write failed", len(keptOf(f)))
	}
}

func TestCASReplayPreservesAtomicSuccessOnUnrelatedConflict(t *testing.T) {
	completedAt := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	base := []ScheduleRun{{
		ID: "run-1", RefID: "t1", Status: RunOK, Phase: assistantwire.ScheduleRunning, Push: PushAsked,
	}, {
		ID: "run-other", RefID: "t2", Status: RunOK, Phase: assistantwire.ScheduleRunning,
	}}
	target := cloneRuns(base)
	target[0].Phase = assistantwire.ScheduleSucceeded
	target[0].Summary = "Verified atomic summary"
	target[0].CompletedAt = completedAt

	// Case 1: Unrelated task edit causes batch CAS conflict while fresh runs == base.
	mergedTaskConflict := mergeRunsDelta(base, target, cloneRuns(base), []Task{{ID: "t1"}, {ID: "t2"}})
	if len(mergedTaskConflict) != 2 || mergedTaskConflict[0].Phase != assistantwire.ScheduleSucceeded ||
		mergedTaskConflict[0].Summary != "Verified atomic summary" || !mergedTaskConflict[0].CompletedAt.Equal(completedAt) {
		t.Fatalf("unrelated task CAS conflict dropped atomic settlement: %+v", mergedTaskConflict)
	}

	// Case 2: Unrelated run edit on run-other causes runs CAS conflict while run-1 in fresh == base.
	freshOther := cloneRuns(base)
	freshOther[1].Phase = assistantwire.ScheduleSucceeded
	mergedRunConflict := mergeRunsDelta(base, target, freshOther, []Task{{ID: "t1"}, {ID: "t2"}})
	if len(mergedRunConflict) != 2 || mergedRunConflict[0].Phase != assistantwire.ScheduleSucceeded ||
		mergedRunConflict[0].Summary != "Verified atomic summary" || mergedRunConflict[1].Phase != assistantwire.ScheduleSucceeded {
		t.Fatalf("unrelated run CAS conflict dropped atomic settlement: %+v", mergedRunConflict)
	}
}

func TestRecoveryDoesNotCopyOwnerTurnOrReplayRelayedConclusion(t *testing.T) {
	// 1. After an ordinary owner turn ran in the same session, fallback must NOT copy the owner turn's reply.
	store := &platformtest.MemStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, true, store)
	run.Manual = true
	seedRunForDetachTest(t, c, run)
	f.mu.Lock()
	f.items = []proto.Item{
		{ID: "u-owner", Role: "user", Kind: proto.KindText, Text: "Ordinary owner question", ClientMsgID: "web-1"},
		{ID: "a-owner", Role: "assistant", Kind: proto.KindText, Text: "Private answer to owner"},
	}
	sess.LastText = "Private answer to owner"
	f.sessions["server"] = []proto.Session{sess}
	f.syncLocked()
	f.mu.Unlock()
	c.relayConclusion(context.Background(), task, run, "server", sess, "")
	kept := keptOf(f)
	if len(kept) != 1 {
		t.Fatalf("kept notices = %d, want 1", len(kept))
	}
	if strings.Contains(kept[0].text, "Private answer to owner") {
		t.Fatalf("fallback copied unrelated owner turn prose: %s", kept[0].text)
	}

	// 2. Restart recovery (fresh process ConclusionBook) must NOT replay a conclusion already durably marked relayed.
	c.conclusions = scheduledrun.ConclusionBook{}
	c.relayConclusion(context.Background(), task, run, "server", sess, "")
	if len(keptOf(f)) != 1 {
		t.Fatalf("expected durable ConclusionRelayed to suppress duplicate replay after restart, got %d notices", len(keptOf(f)))
	}
}

func TestDetachedToolOnlyFallbackNeverCopiesStaleLastText(t *testing.T) {
	store := &platformtest.MemStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, true, store)
	run.Manual = true
	seedRunForDetachTest(t, c, run)
	f.mu.Lock()
	// Matched run turn ended on a tool call with zero final text, while sess.LastText still holds an earlier turn's text.
	f.items = []proto.Item{
		{
			ID:     "u1",
			Role:   "user",
			Kind:   proto.KindText,
			Text:   "Check CI on main",
			Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "CI", Push: PushAsked, ScheduleRunID: run.ID},
		},
		{ID: "tu1", Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1", ToolName: "bash"},
		{ID: "tr1", Role: "user", Kind: proto.KindToolResult, ToolUseID: "c1", Text: "ok"},
	}
	sess.LastText = "Stale earlier turn prose that must never leak"
	f.sessions["server"] = []proto.Session{sess}
	f.syncLocked()
	f.mu.Unlock()

	if !c.relayConclusion(context.Background(), task, run, "server", sess, "") {
		t.Fatal("expected manual run relay to deliver")
	}
	kept := keptOf(f)
	if len(kept) != 1 {
		t.Fatalf("kept notices = %d, want 1", len(kept))
	}
	if strings.Contains(kept[0].text, "Stale earlier turn prose") {
		t.Fatalf("tool-only turn fallback leaked stale sess.LastText: %s", kept[0].text)
	}
}

func TestFailedUpdateRunBlocksUncommittedRelayMarkerAndRefusedKeepForgetsReservation(t *testing.T) {
	// 1. After a failed UpdateRunResult store write, syncRunConclusionRelayed must NOT flush the uncommitted
	// provisional settlement to the store even once the store becomes writable again.
	store := &failPutStore{}
	c, f, task, run, sess := conclusionDetachFixture(t, true, store)
	run.Phase = assistantwire.ScheduleRunning
	run.Manual = true
	seedRunForDetachTest(t, c, run)

	store.err = errors.New("disk full")
	if _, err := c.UpdateRunResult(run, RunOK, ""); err == nil {
		t.Fatal("expected UpdateRunResult write error")
	}
	// Restore store writability: syncRunConclusionRelayed must refuse to mark an unsettled persisted run as relayed.
	store.err = nil
	if c.syncRunConclusionRelayed(context.Background(), run, true) {
		t.Fatal("syncRunConclusionRelayed must return false for unsettled run")
	}
	var persisted []ScheduleRun
	_, _ = store.Setting(context.Background(), RunsKey, &persisted)
	if len(persisted) != 1 || persisted[0].Phase != assistantwire.ScheduleRunning || persisted[0].ConclusionRelayed {
		t.Fatalf("syncRunConclusionRelayed mutated unsettled run: %+v", persisted)
	}

	// 2. When KeepNoticeLater refuses delivery, relayConclusionVerified calls Forget and reports false so retry can succeed.
	f.mu.Lock()
	f.refuseKeep = true
	f.mu.Unlock()
	if c.relayConclusionVerified(context.Background(), task, run, "server", sess, "", f.items, false, false) {
		t.Fatal("expected relayConclusionVerified to return false when KeepNoticeLater refused")
	}
	if c.conclusions.Seen(run.ID) {
		t.Fatal("refused KeepNoticeLater must release ConclusionBook reservation")
	}
	f.mu.Lock()
	f.refuseKeep = false
	f.mu.Unlock()
	// With settlementPersisted=false and a store, relay queues once yet returns false until ConclusionRelayed persists.
	if c.relayConclusionVerified(context.Background(), task, run, "server", sess, "", f.items, false, false) {
		t.Fatal("expected relayConclusionVerified to stay incomplete while settlementPersisted=false")
	}
	if len(keptOf(f)) != 1 {
		t.Fatalf("kept count = %d, want 1", len(keptOf(f)))
	}
	// Once UpdateRunResult commits, retrying persists ConclusionRelayed without duplicating KeepConclusionLater.
	if _, err := c.UpdateRunResult(run, RunOK, ""); err != nil {
		t.Fatalf("UpdateRunResult after recovery: %v", err)
	}
	if !c.relayConclusionVerified(context.Background(), task, run, "server", sess, "", f.items, true, false) {
		t.Fatal("retry after settlement commits must persist ConclusionRelayed and return true")
	}
	if len(keptOf(f)) != 1 {
		t.Fatalf("retry must not duplicate KeepConclusionLater, got %d", len(keptOf(f)))
	}
	var afterMarker []ScheduleRun
	_, _ = store.Setting(context.Background(), RunsKey, &afterMarker)
	if len(afterMarker) != 1 || !afterMarker[0].ConclusionRelayed {
		t.Fatalf("expected ConclusionRelayed=true after retry, got %+v", afterMarker)
	}

	// 3. Typed onceID on KeepConclusionLater is independent of user-controlled task titles containing "run=".
	task.Title = "Deploy (run=dry)"
	run2 := run
	run2.ID = "run_42"
	f.mu.Lock()
	f.items = detachRunItems(run2.ID, "Deploy succeeded.")
	f.mu.Unlock()
	_ = c.relayConclusionVerified(context.Background(), task, run2, "server", sess, "", f.items, false, false)
	kept := keptOf(f)
	if len(kept) != 2 || kept[1].onceID != "routine_done:conclusion:run_42" {
		t.Fatalf("expected typed onceID routine_done:conclusion:run_42 regardless of title, got %+v", kept)
	}

	// 4. Cross-run isolation (A05): Run A's marker write must NEVER flush Run B's uncommitted provisional settlement.
	storeCross := &failPutStore{}
	cCross, _, _, runA, _ := conclusionDetachFixture(t, true, storeCross)
	runA.ID = "run_A"
	runA.Phase = assistantwire.ScheduleSucceeded
	runB := runA
	runB.ID = "run_B"
	runB.Phase = assistantwire.ScheduleRunning
	seedRunForDetachTest(t, cCross, runA)
	seedRunForDetachTest(t, cCross, runB)
	storeCross.err = errors.New("db hiccup")
	if _, err := cCross.UpdateRunResult(runB, RunOK, ""); err == nil {
		t.Fatal("expected Run B UpdateRunResult to fail")
	}
	storeCross.err = nil
	if !cCross.syncRunConclusionRelayed(context.Background(), runA, true) {
		t.Fatal("expected Run A marker write to succeed")
	}
	var crossPersisted []ScheduleRun
	_, _ = storeCross.Setting(context.Background(), RunsKey, &crossPersisted)
	if len(crossPersisted) != 2 || !crossPersisted[0].ConclusionRelayed || crossPersisted[1].Phase != assistantwire.ScheduleRunning {
		t.Fatalf("A05: Run A marker write flushed Run B provisional settlement: %+v", crossPersisted)
	}

	// 5. Bounded live retry (A06): retryIncompleteWatch completes settlement and conclusion delivery once store recovers.
	storeRetry := &failPutStore{err: errors.New("transient store down")}
	cRetry, fRetry, taskRetry, runRetry, sessRetry := conclusionDetachFixture(t, true, storeRetry)
	cRetry.turnPoll = time.Millisecond
	runRetry.Phase = assistantwire.ScheduleRunning
	runRetry.Manual = true
	storeRetry.err = nil
	seedRunForDetachTest(t, cRetry, runRetry)
	storeRetry.mu.Lock()
	storeRetry.err = errors.New("transient store down")
	storeRetry.onFail = func() {
		// Recover store and KeepConclusionLater deterministically after the first failed retry attempt.
		storeRetry.mu.Lock()
		storeRetry.err = nil
		storeRetry.onFail = nil
		storeRetry.mu.Unlock()
		fRetry.mu.Lock()
		fRetry.refuseKeep = false
		fRetry.mu.Unlock()
	}
	storeRetry.mu.Unlock()
	fRetry.mu.Lock()
	fRetry.refuseKeep = true
	fRetry.mu.Unlock()
	doneWatch := make(chan struct{})
	cRetry.retryIncompleteWatch(context.Background(), taskRetry, runRetry, "server", sessRetry, false, quietRunCall{}, fRetry.items, true, false, func() {
		close(doneWatch)
	})
	select {
	case <-doneWatch:
	default:
		t.Fatal("A06: retryIncompleteWatch did not call finishWatch after transient failure recovered")
	}
	if len(keptOf(fRetry)) != 1 {
		t.Fatalf("A06: expected retried conclusion relay, got %+v", keptOf(fRetry))
	}

	// 6. CAS replay preserves first committed CompletedAt even without Summary (B05).
	t1 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	baseRun := ScheduleRun{ID: "run_b05", RefID: "t1", Status: RunOK, Phase: assistantwire.ScheduleRunning}
	freshRun := baseRun
	freshRun.Phase, freshRun.CompletedAt = assistantwire.ScheduleSucceeded, t1
	targetRun := baseRun
	targetRun.Phase, targetRun.CompletedAt, targetRun.Ended = assistantwire.ScheduleSucceeded, t2, true
	merged := mergeRunsDelta([]ScheduleRun{baseRun}, []ScheduleRun{targetRun}, []ScheduleRun{freshRun}, []Task{{ID: "t1"}})
	if len(merged) != 1 || !merged[0].CompletedAt.Equal(t1) {
		t.Fatalf("B05: CAS replay overwrote first committed CompletedAt %v with %+v", t1, merged)
	}
}

func TestAtomicQuietPersistenceCompletedAtDefaultAndSupersededCASCheck(t *testing.T) {
	// 1. UpdateRunResult persists Quiet/Summary/QuietRev/QuietAt atomically and sets CompletedAt centrally when zero.
	store := &platformtest.MemStore{}
	c, _, _, run, _ := conclusionDetachFixture(t, true, store)
	run.Phase = assistantwire.ScheduleRunning
	seedRunForDetachTest(t, c, run)

	quietAt := time.Date(2026, 12, 19, 13, 0, 0, 0, time.UTC)
	run.Quiet = true
	run.Summary = "No alerts."
	run.QuietRev = 4
	run.QuietAt = quietAt
	if _, err := c.UpdateRunResult(run, RunOK, ""); err != nil {
		t.Fatalf("UpdateRunResult(quiet): %v", err)
	}
	if c.persistedRunOutcome(context.Background(), run, true) != persistedRunMatch {
		t.Fatal("persistedRunOutcome should report match for persisted quiet success")
	}
	var persisted []ScheduleRun
	_, _ = store.Setting(context.Background(), RunsKey, &persisted)
	if len(persisted) != 1 || !persisted[0].Quiet || persisted[0].Summary != "No alerts." || persisted[0].QuietRev != 4 || !persisted[0].QuietAt.Equal(quietAt) {
		t.Fatalf("atomic quiet settlement lost fields: %+v", persisted)
	}

	// 2. Non-quiet late settlement with zero CompletedAt gets CompletedAt populated centrally.
	store2 := &platformtest.MemStore{}
	c2, _, _, run2, _ := conclusionDetachFixture(t, true, store2)
	run2.Phase = assistantwire.ScheduleRunning
	run2.CompletedAt = time.Time{}
	seedRunForDetachTest(t, c2, run2)
	if _, err := c2.UpdateRunResult(run2, RunOK, ""); err != nil {
		t.Fatalf("UpdateRunResult(non-quiet): %v", err)
	}
	var persisted2 []ScheduleRun
	_, _ = store2.Setting(context.Background(), RunsKey, &persisted2)
	if len(persisted2) != 1 || persisted2[0].CompletedAt.IsZero() {
		t.Fatalf("UpdateRunResult did not populate CompletedAt centrally: %+v", persisted2)
	}

	// 3. Competing CAS failure supersedes success so persistedRunSucceeded returns false.
	st3 := &casMutatingStore{
		onFirstWrite: func(runs []ScheduleRun) []ScheduleRun {
			cp := cloneRuns(runs)
			cp[0].Phase = assistantwire.ScheduleFailed
			cp[0].Status = RunFailed
			cp[0].Error = "timed out"
			return cp
		},
	}
	c3, _, _, run3, _ := conclusionDetachFixture(t, true, st3)
	run3.Phase = assistantwire.ScheduleRunning
	seedRunForDetachTest(t, c3, run3)
	if _, err := c3.UpdateRunResult(run3, RunOK, ""); err != nil {
		t.Fatalf("UpdateRunResult(CAS superseded): %v", err)
	}
	if c3.persistedRunOutcome(context.Background(), run3, false) != persistedRunSuperseded {
		t.Fatal("persistedRunOutcome must report superseded when competing failure won CAS")
	}
}

func TestRound6CASRebaseTodoIsolationAndDefaultOffRecoveryProvenance(t *testing.T) {
	// R08: marker-only CAS conflict rebases sc.Runs onto the committed snapshot so a subsequent
	// ordinary save never discards another writer's concurrently committed run.
	stRebase := &casMutatingStore{
		onFirstWrite: func(runs []ScheduleRun) []ScheduleRun {
			cp := cloneRuns(runs)
			cp = append(cp, ScheduleRun{
				ID: "run_writer_B", RefID: "t2", Title: "Peer run", Status: RunOK, Phase: assistantwire.ScheduleSucceeded,
			})
			return cp
		},
	}
	cRebase, _, _, runA, _ := conclusionDetachFixture(t, true, stRebase)
	runA.ID = "run_writer_A"
	runA.Phase = assistantwire.ScheduleSucceeded
	seedRunForDetachTest(t, cRebase, runA)
	if !cRebase.syncRunConclusionRelayed(context.Background(), runA, true) {
		t.Fatal("R08: syncRunConclusionRelayed failed on CAS conflict")
	}
	// Now perform an ordinary saveRunsLocked; Writer B's run must survive in DB!
	sc, err := cRebase.LockedSchedule(context.Background())
	if err != nil {
		t.Fatalf("LockedSchedule: %v", err)
	}
	err = cRebase.saveRunsLocked(context.Background(), sc)
	sc.Mu.Unlock()
	if err != nil {
		t.Fatalf("R08: subsequent saveRunsLocked: %v", err)
	}
	var afterRebase []ScheduleRun
	_, _ = stRebase.Setting(context.Background(), RunsKey, &afterRebase)
	if !slices.ContainsFunc(afterRebase, func(r ScheduleRun) bool { return r.ID == "run_writer_B" && r.Phase == assistantwire.ScheduleSucceeded }) {
		t.Fatalf("R08: subsequent saveRunsLocked erased concurrent writer B's run: %+v", afterRebase)
	}

	// R09: scheduledTodoSaveFailed for Run A after Run B's UpdateRunResult failed must NOT flush Run B's provisional settlement.
	stTodo := &failPutStore{}
	cTodo, _, taskTodo, runTodoA, _ := conclusionDetachFixture(t, true, stTodo)
	runTodoA.ID = "run_todo_A"
	runTodoA.Phase = assistantwire.ScheduleRunning
	runTodoB := runTodoA
	runTodoB.ID = "run_todo_B"
	seedRunForDetachTest(t, cTodo, runTodoA)
	sc2, _ := cTodo.LockedSchedule(context.Background())
	sc2.Runs = append(sc2.Runs, runTodoB)
	_ = cTodo.saveRunsLocked(context.Background(), sc2)
	sc2.Mu.Unlock()

	stTodo.err = errors.New("transient db down")
	runTodoB.Summary = "Uncommitted provisional summary"
	runTodoB.CompletedAt = time.Now().UTC()
	if _, err := cTodo.UpdateRunResult(runTodoB, RunOK, ""); err == nil {
		t.Fatal("expected UpdateRunResult error for runTodoB")
	}
	stTodo.err = nil
	cTodo.scheduledTodoSaveFailed(context.Background(), taskTodo, runTodoA, errors.New("todo save failed"), nil)
	var persistedTodo []ScheduleRun
	_, _ = stTodo.Setting(context.Background(), RunsKey, &persistedTodo)
	idxB := slices.IndexFunc(persistedTodo, func(r ScheduleRun) bool { return r.ID == "run_todo_B" })
	if idxB < 0 || persistedTodo[idxB].Phase != assistantwire.ScheduleRunning || persistedTodo[idxB].Summary != "" {
		t.Fatalf("R09: scheduledTodoSaveFailed flushed runTodoB's provisional settlement: %+v", persistedTodo)
	}

	// R10: default-off restart recovery requires matching run provenance; unrelated owner reply in the same
	// conversation must NOT be copied into Main Chat (falls back to link-only notice).
	stRec := &platformtest.MemStore{}
	cRec, fRec, taskRec, runRec, sessRec := conclusionDetachFixture(t, true, stRec)
	runRec.Phase = assistantwire.ScheduleSucceeded
	seedRunForDetachTest(t, cRec, runRec)
	fRec.mu.Lock()
	fRec.mainBackgroundToNotifications = false
	fRec.items = []proto.Item{
		{ID: "u-owner", Seq: 10, Role: "user", Kind: proto.KindText, Text: "Owner follow-up about private budget", ClientMsgID: "owner-1"},
		{ID: "a-owner", Seq: 11, Role: "assistant", Kind: proto.KindText, Text: "Confidential owner reply that must never leak."},
	}
	sessRec.LastText = "Confidential owner reply that must never leak."
	fRec.sessions["server"] = []proto.Session{sessRec}
	fRec.syncLocked()
	fRec.mu.Unlock()
	if !cRec.relayConclusionVerified(context.Background(), taskRec, runRec, "server", sessRec, "", nil, true, true) {
		t.Fatal("R10: expected default-off recovery to emit safe link-only fallback")
	}
	kept := keptOf(fRec)
	if len(kept) != 1 || strings.Contains(kept[0].text, "Confidential owner reply") {
		t.Fatalf("R10: default-off recovery leaked unrelated owner conversation content: %+v", kept)
	}

	// P1-01: older-node patrol (state key K without ScheduleRunID) followed by queued owner question + private answer
	// must NOT copy the private answer in default-off recovery, detached FallbackConclusionBody, OR verifiedItems retry.
	key := "state_key_legacy_1"
	mixedLegacyItems := []proto.Item{
		{ID: "u-patrol", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Patrol" + TaskStatePrompt(Task{Repeat: RepeatInterval, StateRunKey: key}),
			Source: &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Nightly check"}},
		{ID: "u-owner-q", Seq: 2, Role: "user", Kind: proto.KindText, Text: "What is my secret PIN?", Queued: true, ClientMsgID: "own-q-1"},
		{ID: "a-owner-priv", Seq: 3, Role: "assistant", Kind: proto.KindText, Text: "Your secret PIN is 987654."},
	}
	for _, tc := range []struct {
		name     string
		detached bool
		verified []proto.Item
		reqProv  bool
	}{
		{name: "default-off recovery", detached: false, verified: nil, reqProv: true},
		{name: "detached recovery FallbackBody", detached: true, verified: nil, reqProv: true},
		{name: "default-off verifiedItems merged turn", detached: false, verified: mixedLegacyItems, reqProv: false},
	} {
		stMix := &platformtest.MemStore{}
		cMix, fMix, tMix, rMix, sMix := conclusionDetachFixture(t, true, stMix)
		tMix.StateRunKey = key
		rMix.Phase = assistantwire.ScheduleSucceeded
		seedRunForDetachTest(t, cMix, rMix)
		fMix.mu.Lock()
		fMix.mainBackgroundToNotifications = tc.detached
		fMix.items = mixedLegacyItems
		sMix.LastText = "Your secret PIN is 987654."
		fMix.sessions["server"] = []proto.Session{sMix}
		fMix.syncLocked()
		fMix.mu.Unlock()
		if !cMix.relayConclusionVerified(context.Background(), tMix, rMix, "server", sMix, "", tc.verified, true, tc.reqProv) {
			t.Fatalf("P1-01 (%s): expected safe link-only fallback", tc.name)
		}
		gotKept := keptOf(fMix)
		if len(gotKept) != 1 || strings.Contains(gotKept[0].text, "987654") {
			t.Fatalf("P1-01 (%s): leaked private owner answer: %+v", tc.name, gotKept)
		}
	}

	// P2-02: empty loaded persistedRuns must NOT fall back to provisional sc.Runs, and missing target returns error.
	stEmpty := &platformtest.MemStore{}
	cEmpty, _, _, _, _ := conclusionDetachFixture(t, true, stEmpty)
	scE, err := cEmpty.LockedSchedule(context.Background())
	if err != nil {
		t.Fatalf("P2-02: LockedSchedule: %v", err)
	}
	scE.Runs = []ScheduleRun{{ID: "run-provisional", RefID: "t1", Status: RunOK, Phase: assistantwire.ScheduleSucceeded, Summary: "provisional"}}
	patchErr := cEmpty.saveSingleRunPatchLocked(context.Background(), scE, func(r ScheduleRun) bool { return r.ID == "run-provisional" }, func(r *ScheduleRun) { r.ConclusionRelayed = true })
	scE.Mu.Unlock()
	if patchErr == nil {
		t.Fatal("P2-02: saveSingleRunPatchLocked succeeded against unloaded/empty persistedRuns")
	}
	var afterEmpty []ScheduleRun
	_, _ = stEmpty.Setting(context.Background(), RunsKey, &afterEmpty)
	if len(afterEmpty) != 0 {
		t.Fatalf("P2-02: saveSingleRunPatchLocked flushed provisional run into empty store: %+v", afterEmpty)
	}

	// P2-03: evicted durable watcher row reconstructed locally settles RunOK with allowMissing=true.
	stEvict := &platformtest.MemStore{}
	cEvict, _, _, rEvict, _ := conclusionDetachFixture(t, true, stEvict)
	rEvict.ID = "run-evicted-watch"
	rEvict.Phase = assistantwire.ScheduleAccepted
	if _, err := cEvict.UpdateRunResultMissing(rEvict, RunOK, "", true); err != nil {
		t.Fatalf("P2-03: UpdateRunResultMissing(allowMissing=true) failed: %v", err)
	}
	if cEvict.persistedRunOutcome(context.Background(), rEvict, false) != persistedRunMatch {
		t.Fatal("P2-03: evicted reconstructed run did not persist as ScheduleSucceeded")
	}

	// B09: CAS eviction of the target run during saveSingleRunPatchLocked returns errRunNotPersisted instead of
	// silently succeeding without persisting the marker.
	evictPatchStore := &casMutatingStore{
		onFirstWrite: func(_ []ScheduleRun) []ScheduleRun {
			return []ScheduleRun{{ID: "newer-run", RefID: "t1", Status: RunOK, Phase: assistantwire.ScheduleSucceeded}}
		},
	}
	cEvictPatch, _, _, rEvictPatch, _ := conclusionDetachFixture(t, true, evictPatchStore)
	seedRunForDetachTest(t, cEvictPatch, rEvictPatch)
	if cEvictPatch.MarkConclusionRelayed(context.Background(), rEvictPatch.ID) {
		t.Fatal("B09: MarkConclusionRelayed reported true after target was evicted during CAS replay")
	}
	if got := cEvictPatch.persistedRunOutcome(context.Background(), rEvictPatch, false); got != persistedRunMissing {
		t.Fatalf("B09: expected persistedRunMissing for evicted run, got %v", got)
	}

	// R9-08: ambiguous initial commit ack loss (!hadBase, fresh holds unresolved ScheduleAccepted) must merge
	// local terminal settlement rather than discarding it, and persistedRunOutcome must treat unresolved rows as missing.
	runAmbig := ScheduleRun{ID: "run-ambig-1", RefID: "t1", Status: RunOK, Phase: assistantwire.ScheduleAccepted}
	targetAmbig := ScheduleRun{ID: "run-ambig-1", RefID: "t1", Status: RunOK, Phase: assistantwire.ScheduleSucceeded, Summary: "Verified output", CompletedAt: time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC)}
	mergedAmbig := mergeRunsDelta(nil, []ScheduleRun{targetAmbig}, []ScheduleRun{runAmbig}, nil)
	if len(mergedAmbig) != 1 || mergedAmbig[0].Phase != assistantwire.ScheduleSucceeded || mergedAmbig[0].Summary != "Verified output" {
		t.Fatalf("R9-08: mergeRunsDelta discarded settlement over unresolved fresh row: %+v", mergedAmbig)
	}
	stUnres := &platformtest.MemStore{}
	cUnres, _, _, _, _ := conclusionDetachFixture(t, true, stUnres)
	seedRunForDetachTest(t, cUnres, runAmbig)
	if got := cUnres.persistedRunOutcome(context.Background(), runAmbig, false); got != persistedRunMissing {
		t.Fatalf("R9-08: unresolved persisted run must return persistedRunMissing, got %v", got)
	}

	// R9-09: late first-summary publication after a bare ScheduleSucceeded commit advances CompletedAt monotonically.
	stLate := &platformtest.MemStore{}
	cLate, _, _, rLate, _ := conclusionDetachFixture(t, true, stLate)
	bareAt := time.Now().UTC().Add(time.Hour)
	rLate.Phase = assistantwire.ScheduleSucceeded
	rLate.Status = RunOK
	rLate.Summary = ""
	rLate.CompletedAt = bareAt
	seedRunForDetachTest(t, cLate, rLate)
	if !cLate.recordRunConclusionSummary(context.Background(), rLate, "Late verified summary") {
		t.Fatal("R9-09: recordRunConclusionSummary failed for late summary")
	}
	var lateRuns []ScheduleRun
	_, _ = stLate.Setting(context.Background(), RunsKey, &lateRuns)
	if len(lateRuns) != 1 || lateRuns[0].Summary != "Late verified summary" || !lateRuns[0].CompletedAt.After(bareAt) {
		t.Fatalf("R9-09: expected late summary to advance CompletedAt past %v, got %+v", bareAt, lateRuns)
	}

	// R9-11: blocked conclusion relay during startup watch recovery launches async retry and returns true
	// so delayedRestoredDone is never stalled for unrelated due schedules.
	stRec9 := &platformtest.MemStore{}
	cRec9, fRec9, tRec9, rRec9, _ := conclusionDetachFixture(t, true, stRec9)
	cRec9.turnPoll = time.Millisecond
	rRec9.Status = RunFailed
	rRec9.Phase = assistantwire.ScheduleFailed
	rRec9.Error = "upstream 503"
	rRec9.ConclusionRelayed = false
	seedRunForDetachTest(t, cRec9, rRec9)
	fRec9.mu.Lock()
	fRec9.refuseKeep = true
	fRec9.mu.Unlock()
	wRec9 := DelayedWait{
		ID:    "wait-rec-1",
		Claim: "claim-rec-1",
		Dispatch: &ScheduledRunDispatch{
			TaskID:    tRec9.ID,
			RunID:     rRec9.ID,
			Title:     tRec9.Title,
			Repeat:    RepeatOnce,
			MachineID: "server",
			SessionID: "main-1",
		},
	}
	if !cRec9.recoverScheduledDispatchWatch(context.Background(), wRec9) {
		t.Fatal("R9-11: recoverScheduledDispatchWatch must return true and retry async when conclusion delivery is blocked")
	}
	// Release async retry goroutine and verify it completes delivery cleanly.
	fRec9.mu.Lock()
	fRec9.refuseKeep = false
	fRec9.mu.Unlock()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tk := time.NewTicker(2 * time.Millisecond)
	defer tk.Stop()
	for len(keptOf(fRec9)) == 0 {
		select {
		case <-deadline.C:
			t.Fatalf("R9-11: expected async retry to deliver recovered failed conclusion, got %d", len(keptOf(fRec9)))
		case <-tk.C:
		}
	}

	// R9-15: failed one-off/manual run with refusal delivers via KeepConclusionLater when failureCovered=false
	// (never blindly skipped just because ScheduleFailureTarget == main).
	stFail := &platformtest.MemStore{}
	cFail, fFail, tFail, rFail, sFail := conclusionDetachFixture(t, true, stFail)
	tFail.Repeat = RepeatOnce
	rFail.Status = RunFailed
	rFail.Phase = assistantwire.ScheduleFailed
	rFail.Error = "upstream 503"
	seedRunForDetachTest(t, cFail, rFail)
	fFail.mu.Lock()
	fFail.refuseKeep = true
	fFail.mu.Unlock()
	if cFail.relayConclusionVerified(context.Background(), tFail, rFail, "server", sFail, "upstream 503", nil, true, false, false) {
		t.Fatal("R9-15: expected false when failed-run KeepConclusionLater refused and failureCovered=false")
	}
	fFail.mu.Lock()
	fFail.refuseKeep = false
	fFail.mu.Unlock()
	if !cFail.relayConclusionVerified(context.Background(), tFail, rFail, "server", sFail, "upstream 503", nil, true, false, false) {
		t.Fatal("R9-15: expected true once failed-run KeepConclusionLater succeeded")
	}
	if len(keptOf(fFail)) != 1 {
		t.Fatalf("R9-15: expected 1 failed conclusion kept, got %d", len(keptOf(fFail)))
	}
}
