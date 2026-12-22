package pageroutine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/db"
)

type grantTestPageStore struct {
	platformtest.MemStore
	views.PageStore
	pages  map[string]db.AssistantPageRow
	grants map[string]bool
}

func (s *grantTestPageStore) AssistantPage(_ context.Context, id string) (*db.AssistantPageRow, error) {
	p, ok := s.pages[id]
	if !ok {
		return nil, db.ErrAssistantPageNotFound
	}
	return &p, nil
}

func (s *grantTestPageStore) HasAssistantPageDataGrant(_ context.Context, page, kind, ref string) (bool, error) {
	return s.grants[page+"\x00"+kind+"\x00"+ref], nil
}

type grantTestViewsHost struct {
	views.Host
	store platform.Store
}

func (h grantTestViewsHost) AssistantID() string                    { return "" }
func (h grantTestViewsHost) DashboardsSetting(context.Context) bool { return true }
func (h grantTestViewsHost) Store() platform.Store                  { return h.store }
func (h grantTestViewsHost) Logf(string, ...any)                    {}

type grantTestScheduleHost struct {
	scheduleOn
}

func (grantTestScheduleHost) Logf(string, ...any) {}

type grantTestHost struct {
	*startingHost
	views *views.Component
}

func (h *grantTestHost) Views() *views.Component { return h.views }

func newPendingGrantTestFixture(t *testing.T, routine, pageID string) (*Component, *grantTestHost, *grantTestPageStore) {
	t.Helper()
	st := &grantTestPageStore{
		pages: map[string]db.AssistantPageRow{
			pageID: {
				ID:        pageID,
				OwnerKind: db.AssistantPageOwnerMain,
				RoutineID: routine,
				Status:    db.AssistantPageActive,
				Version:   1,
				Watch:     json.RawMessage(`{"question":"Status","display":"status"}`),
			},
		},
		grants: map[string]bool{
			pageID + "\x00" + db.AssistantPageGrantRoutine + "\x00" + routine: true,
		},
	}
	_, fake := newFake(t)
	sh := &startingHost{
		fakeHost: fake,
		starts:   &sessionauth.PageRoutineStartBook{},
		sched:    schedule.New(grantTestScheduleHost{scheduleOn: scheduleOn{st: st}}),
	}
	h := &grantTestHost{
		startingHost: sh,
		views:        views.New(grantTestViewsHost{store: st}),
	}
	return New(h), h, st
}

func TestPageRoutinePendingStartWithPriorAndSupersedingDurableRuns(t *testing.T) {
	const (
		routine = "rt_daily_dashboard"
		pageID  = "pg_0000000000000042"
	)

	t.Run("recovered_pending_after_prior_durable_run", func(t *testing.T) {
		ctx := context.Background()
		c, h, _ := newPendingGrantTestFixture(t, routine, pageID)
		now := time.Now().UTC()
		priorAt := now.Add(-time.Hour)

		sc, err := h.sched.LockedSchedule(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sc.Tasks = []schedule.Task{{
			ID: routine, Title: "Daily", Prompt: "Refresh.", Repeat: schedule.RepeatDaily,
			Time: "09:00", Enabled: true, PageID: pageID,
			RunMachineID: "server", RunSessionID: "sess-prev", LastSessionID: "sess-prev", LastRun: now,
		}}
		sc.Runs = []schedule.ScheduleRun{{
			ID: "run_prev", Kind: "routine", RefID: routine, At: priorAt,
			Status: schedule.RunOK, MachineID: "server", SessionID: "sess-prev", Conversation: "new",
		}}
		sc.Mu.Unlock()

		if err := h.sched.UpdateDelayedWaits(ctx, func(doc *schedule.DelayedWaitDoc) (bool, error) {
			doc.Waits = []schedule.DelayedWait{{
				ID: "wait_curr", Kind: schedule.DelayedScheduledDispatch, At: now,
				Dispatch: &schedule.ScheduledRunDispatch{
					TaskID: routine, RunID: "run_curr", PromptRunID: "run_curr",
					RunAt: now, StartedAt: now, RunMachineID: "server", RunSessionID: "sess-curr",
				},
			}}
			return true, nil
		}); err != nil {
			t.Fatal(err)
		}

		attested := sessionauth.WithPageRoutineAttestation(ctx, true, routine)
		gotRoutine, gotPage, ok, err := c.Of(attested, "server", "sess-curr")
		if err != nil || !ok || gotRoutine != routine || gotPage != pageID {
			t.Fatalf("Of(sess-curr) = (%q, %q, %v, %v), want (%q, %q, true, nil)", gotRoutine, gotPage, ok, err, routine, pageID)
		}
		_, _, _, writerRunID, err := c.Grant(ctx, "server", "sess-curr", routine, pageID, "patch", pageID, false)
		if err != nil || writerRunID != "run_curr" {
			t.Fatalf("Grant(sess-curr) = (runID=%q, err=%v), want (run_curr, nil)", writerRunID, err)
		}
	})

	t.Run("in_flight_pending_with_sending_flag_and_prior_run", func(t *testing.T) {
		ctx := context.Background()
		c, h, _ := newPendingGrantTestFixture(t, routine, pageID)
		now := time.Now().UTC()
		priorAt := now.Add(-time.Hour)

		sc, err := h.sched.LockedSchedule(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sc.Tasks = []schedule.Task{{
			ID: routine, Title: "Daily", Prompt: "Refresh.", Repeat: schedule.RepeatDaily,
			Time: "09:00", Enabled: true, PageID: pageID,
			RunMachineID: "server", RunSessionID: "sess-prev", LastSessionID: "sess-prev", LastRun: now,
		}}
		sc.Runs = []schedule.ScheduleRun{{
			ID: "run_prev", Kind: "routine", RefID: routine, At: priorAt,
			Status: schedule.RunOK, MachineID: "server", SessionID: "sess-prev", Conversation: "new",
		}}
		if sc.Sending == nil {
			sc.Sending = map[string]bool{}
		}
		sc.Sending[routine] = true
		sc.Mu.Unlock()

		h.starts.Begin("server", routine, pageID, "run_curr", "sess-curr", now, now)
		_, _, _, writerRunID, err := c.Grant(ctx, "server", "sess-curr", routine, pageID, "get", pageID, false)
		if err != nil || writerRunID != "run_curr" {
			t.Fatalf("Grant(sess-curr while sending) = (runID=%q, err=%v), want (run_curr, nil)", writerRunID, err)
		}
	})

	t.Run("stale_pending_superseded_by_newer_durable_run", func(t *testing.T) {
		for _, pendingRunID := range []string{"run_stale", ""} {
			name := "with_run_id"
			if pendingRunID == "" {
				name = "without_run_id"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				c, h, _ := newPendingGrantTestFixture(t, routine, pageID)
				now := time.Now().UTC()
				staleAt := now.Add(-2 * time.Minute)
				newerAt := now.Add(-time.Minute)

				sc, err := h.sched.LockedSchedule(ctx)
				if err != nil {
					t.Fatal(err)
				}
				sc.Tasks = []schedule.Task{{
					ID: routine, Title: "Daily", Prompt: "Refresh.", Repeat: schedule.RepeatDaily,
					Time: "09:00", Enabled: true, PageID: pageID,
					RunMachineID: "server", RunSessionID: "sess-newer", LastSessionID: "sess-newer", LastRun: newerAt,
				}}
				sc.Runs = []schedule.ScheduleRun{{
					ID: "run_newer", Kind: "routine", RefID: routine, At: newerAt,
					Status: schedule.RunOK, MachineID: "server", SessionID: "sess-newer", Conversation: "new",
				}}
				sc.Mu.Unlock()

				h.starts.Begin("server", routine, pageID, pendingRunID, "sess-stale", staleAt, now)
				_, _, _, _, err = c.Grant(ctx, "server", "sess-stale", routine, pageID, "patch", pageID, false)
				if err == nil || !strings.Contains(err.Error(), "not_current_run") {
					t.Fatalf("stale pending start (runID=%q) should fail with not_current_run, got: %v", pendingRunID, err)
				}
			})
		}
	})

	t.Run("fresh_retry_within_15m_not_superseded_by_earlier_failed_attempt", func(t *testing.T) {
		ctx := context.Background()
		c, h, _ := newPendingGrantTestFixture(t, routine, pageID)
		now := time.Now().UTC()
		origAt := now.Add(-5 * time.Minute)
		failedAt := origAt.Add(2 * time.Second)

		sc, err := h.sched.LockedSchedule(ctx)
		if err != nil {
			t.Fatal(err)
		}
		sc.Tasks = []schedule.Task{{
			ID: routine, Title: "Daily", Prompt: "Refresh.", Repeat: schedule.RepeatDaily,
			Time: "09:00", Enabled: true, PageID: pageID, FreshEachRun: true,
			RunMachineID: "server", RunSessionID: "sess-failed", LastSessionID: "sess-failed", LastRun: origAt,
		}}
		sc.Runs = []schedule.ScheduleRun{{
			ID: "run_failed", Kind: "routine", RefID: routine, At: failedAt, Of: origAt,
			Status: schedule.RunFailed, MachineID: "server", SessionID: "sess-failed", Conversation: "new",
		}}
		sc.Mu.Unlock()

		startID := c.Begin(ctx, "server", routine, routine, "")
		if startID == "" {
			t.Fatal("Begin returned empty start id")
		}
		if err := c.Bind(ctx, startID, "server", "sess-retry"); err != nil {
			t.Fatalf("Bind: %v", err)
		}

		// The fresh retry must be authorized despite the earlier failed attempt having At > task.LastRun.
		if _, _, _, _, err := c.Grant(ctx, "server", "sess-retry", routine, pageID, "patch", pageID, false); err != nil {
			t.Fatalf("Grant(sess-retry) = %v, want nil", err)
		}
		// The earlier failed attempt must still be denied while the retry is pending.
		if _, _, _, _, err := c.Grant(ctx, "server", "sess-failed", routine, pageID, "", "", true); err == nil || !strings.Contains(err.Error(), "not_current_run") {
			t.Fatalf("Grant(sess-failed) = %v, want not_current_run", err)
		}
	})
}
