package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func reportReadonlyDone(t *testing.T, s *assistant.Service, database *db.DB, todoID, machine, session string) {
	t.Helper()
	if !pollGuidedUntil(5*time.Second, func() bool {
		agents, err := database.ListAllTodoAgents(t.Context())
		if err != nil {
			return false
		}
		for _, a := range agents {
			if a.TodoID == todoID && a.MachineID == machine && a.SessionID == session {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("timed out waiting for agent %s/%s to link to todo %s", machine, session, todoID)
	}
	raw, err := json.Marshal(map[string]any{
		"session_id": session,
		"name":       "report_to_supervisor",
		"args":       json.RawMessage(`{"kind":"done","text":"Both samples have the same checksum.","findings":[]}`),
		"assistant":  false,
	})
	if err != nil {
		t.Fatal(err)
	}
	out, handled, err := s.NodeRequest(t.Context(), machine, "mcp.call", raw)
	if err != nil || !handled {
		t.Fatalf("NodeRequest mcp.call(report_to_supervisor): handled=%v err=%v", handled, err)
	}
	if res, ok := out.(proto.ToolResult); !ok || res.IsError {
		t.Fatalf("report_to_supervisor failed: %+v", out)
	}
}

func startPlanHTTP(t *testing.T, s *assistant.Service, planID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return w
}

func pollGuidedUntil(timeout time.Duration, cond func() bool) bool {
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		<-tick.C
	}
}

func waitForStart(t *testing.T, hub *guidedPgHub, want int) {
	t.Helper()
	if !pollGuidedUntil(5*time.Second, func() bool { return len(hub.starts()) >= want }) {
		t.Fatalf("timed out waiting for %d start(s), got %d (%+v)", want, len(hub.starts()), hub.starts())
	}
}

// waitForStartedAgentsLinked waits until every launched session recorded on hub has finished linking
// to its to-do in PostgreSQL (and at least want agents are linked), replacing fixed post-start sleeps.
func waitForStartedAgentsLinked(t *testing.T, database *db.DB, hub *guidedPgHub, want int) {
	t.Helper()
	waitForStart(t, hub, want)
	if !pollGuidedUntil(5*time.Second, func() bool {
		starts := hub.starts()
		if len(starts) < want {
			return false
		}
		agents, err := database.ListAllTodoAgents(t.Context())
		if err != nil {
			return false
		}
		linked := make(map[[2]string]bool, len(agents))
		for _, a := range agents {
			linked[[2]string{a.MachineID, a.SessionID}] = true
		}
		for _, st := range starts {
			if !linked[[2]string{st.Machine, st.Session}] {
				return false
			}
		}
		return true
	}) {
		t.Fatalf("timed out waiting for %d started agent(s) to link in Postgres (starts=%+v)", want, hub.starts())
	}
}

// Item A: An inline retry after a definite refusal (e.g. CodeStartGoalUnsupported) is a new launch
// attempt: it must recheck standing revocations, rebuild the prompt from the checked snapshot, and
// hold with a durable owner Start card rather than starting on a just-revoked target with stale grant text.
func TestGuidedInlineRetryRechecksRevocationAndRebuildsPromptPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{
			Version: 1, PathResolved: true, IsRepo: true,
			Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
		}, nil
	}
	gA := assistant.StandingAuthorization{
		ID: "sa_a", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	gB := assistant.StandingAuthorization{
		ID: "sa_b", MachineID: "box", Directory: "/code/other",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge other", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, gA, gB)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, gB.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_b = %d %s", w.Code, w.Body)
	}

	var attempts atomic.Int32
	var deletedOnFirst atomic.Bool
	hub.onSessionStart = func(machine string, params json.RawMessage) (json.RawMessage, error, bool) {
		if attempts.Add(1) == 1 {
			if w := deleteStandingHTTP(t, s, gA.ID); w.Code != http.StatusOK {
				t.Errorf("DELETE sa_a during inline refusal = %d %s", w.Code, w.Body)
			} else {
				deletedOnFirst.Store(true)
			}
			return nil, &rpc.Error{Code: proto.CodeStartGoalUnsupported, Message: "goal unsupported"}, true
		}
		return nil, nil, false
	}

	res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix app with codex", "prompt": "Fix the bug", "machine": "box", "cwd": "/code/app",
		"launcher": "codex", "done_when": []string{"checks pass"},
	})
	if res.IsError {
		t.Fatalf("task_plan error: %s", text)
	}

	var holdPlan *db.TaskPlanRow
	pollGuidedUntil(5*time.Second, func() bool {
		if len(hub.starts()) > 0 {
			return true
		}
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err == nil {
			for i := range plans {
				if plans[i].State == "open" {
					cp := plans[i]
					holdPlan = &cp
					break
				}
			}
		}
		return holdPlan != nil && deletedOnFirst.Load()
	})
	if !deletedOnFirst.Load() {
		t.Fatalf("first start attempt did not run or DELETE sa_a failed (attempts=%d)", attempts.Load())
	}
	if len(hub.starts()) != 0 {
		t.Fatalf("inline retry launched after DELETE sa_a: attempts=%d starts=%+v prompts=%+v", attempts.Load(), hub.starts(), hub.prompts())
	}
	if holdPlan == nil {
		plans, _ := database.TaskPlans(t.Context(), "chat-1")
		t.Fatalf("expected durable open hold plan after inline retry refusal, got plans=%+v", plans)
	}
	// Verify the original started plan slot retired its launch attempt and durably linked holdPlan.ID.
	allPlans, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(allPlans) != 2 {
		t.Fatalf("expected 1 started + 1 open plan, err=%v plans=%+v", err, allPlans)
	}
	for _, pl := range allPlans {
		if pl.State == "started" {
			var origTasks []struct {
				StartOpID          string `json:"start_op_id"`
				LaunchClaimID      string `json:"launch_claim_id"`
				StandingHoldPlanID string `json:"standing_hold_plan_id"`
			}
			if err := json.Unmarshal(pl.Tasks, &origTasks); err != nil || len(origTasks) != 1 ||
				origTasks[0].StartOpID != "" || origTasks[0].LaunchClaimID != "" || origTasks[0].StandingHoldPlanID != holdPlan.ID {
				t.Fatalf("original started slot did not retire attempt and bind hold plan %s: err=%v raw=%s", holdPlan.ID, err, string(pl.Tasks))
			}
		}
	}

	// Owner explicitly tapping Start on the hold card launches cleanly and without stale sa_a in prompt.
	if w := startPlanHTTP(t, s, holdPlan.ID); w.Code != http.StatusOK {
		t.Fatalf("owner Start on hold plan %s failed: %d %s", holdPlan.ID, w.Code, w.Body)
	}
	waitForStart(t, hub, 1)
	if got := hub.prompts(); len(got) != 1 || strings.Contains(got[0], "sa_a") {
		t.Fatalf("owner-started prompt carried stale removed grant sa_a: %+v", got)
	}
}

// Item B1 + C1: Deleting A during the post-workspace identity lookup of engine-returned checkout A
// must prevent session.start via atomic revision-bound launch claim, release unused workspace resources,
// and surface a durable open owner Start plan scoped to that task without reopening started siblings.
func TestGuidedLateLaunchRaceAndDurableHoldCardPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
		return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
	}
	hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}
	var wtCreated atomic.Bool
	var wtRemoved atomic.Bool
	hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
		wtCreated.Store(true)
		return proto.WorktreeCreateResult{Path: "/engine/actual-checkout", Branch: "feat/race"}, nil
	}
	hub.worktreeRemoveFn = func(machine string, params json.RawMessage) error {
		wtRemoved.Store(true)
		return nil
	}
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{
			Version: 1, PathResolved: true, IsRepo: true,
			Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
		}, nil
	}

	gA := assistant.StandingAuthorization{
		ID: "sa_engine_race", MachineID: "box", Directory: "/engine/actual-checkout",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge engine checkout", Source: "Main", Reversible: true,
	}
	gB := assistant.StandingAuthorization{
		ID: "sa_other_race", MachineID: "box", Directory: "/code/other",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge other", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, gA, gB)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, gB.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_other_race = %d %s", w.Code, w.Body)
	}

	var deletedLate atomic.Bool
	var inHook atomic.Bool
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if cwd == "/engine/actual-checkout" && wtCreated.Load() && !deletedLate.Load() && inHook.CompareAndSwap(false, true) {
			defer inHook.Store(false)
			if w := deleteStandingHTTP(t, s, gA.ID); w.Code != http.StatusOK {
				t.Errorf("late DELETE sa_engine_race = %d %s", w.Code, w.Body)
			} else {
				deletedLate.Store(true)
			}
		}
		return proto.RepositoryIdentity{
			Version: 1, PathResolved: true, IsRepo: true,
			Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
		}, nil
	}

	res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Late race worktree", "prompt": "Edit code", "machine": "box", "cwd": "/code/app",
		"workspace": map[string]any{"new": map[string]any{"branch": "feat/race"}},
	})
	if res.IsError {
		t.Fatalf("task_plan error: %s", text)
	}

	var holdPlan *db.TaskPlanRow
	pollGuidedUntil(5*time.Second, func() bool {
		if len(hub.starts()) > 0 {
			return true
		}
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err == nil {
			for i := range plans {
				if plans[i].State == "open" {
					cp := plans[i]
					holdPlan = &cp
					break
				}
			}
		}
		return holdPlan != nil && deletedLate.Load() && wtRemoved.Load()
	})
	if !wtCreated.Load() || !deletedLate.Load() {
		t.Fatalf("hook did not execute as expected: wtCreated=%v deletedLate=%v", wtCreated.Load(), deletedLate.Load())
	}
	if len(hub.starts()) != 0 {
		t.Fatalf("late launch race bypassed revocation and started node: %+v", hub.starts())
	}
	if !wtRemoved.Load() {
		t.Fatalf("unused created worktree was not released on late hold")
	}
	if holdPlan == nil {
		plans, _ := database.TaskPlans(t.Context(), "chat-1")
		t.Fatalf("expected durable open hold plan for late launch hold, got plans=%+v", plans)
	}

	// Tapping Start on the durable hold card launches the task cleanly once.
	if w := startPlanHTTP(t, s, holdPlan.ID); w.Code != http.StatusOK {
		t.Fatalf("owner Start on late hold plan %s failed: %d %s", holdPlan.ID, w.Code, w.Body)
	}
	waitForStart(t, hub, 1)
}

// Item B2: Missing standing_authorizations row (revision 0) must still serialize admission with a
// concurrent initial insert + revocation in PostgreSQL, in both lock orders.
func TestGuidedMissingRegistryRowSerializesWithAdmissionPostgres(t *testing.T) {
	ctx := t.Context()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("requires " + dbtest.Env)
	}
	dsn := pooltest.Migrated(t, db.ManagerSet, true)
	database, _, _ := pooltest.OpenObserved(t, dsn)
	st := &guidedPgStore{Store: repositorystore.New(database)}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	now := time.Now().UTC()
	planID := "plan_missing_row_race"
	if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: planID, Conversation: "chat-1", Tasks: json.RawMessage(`[{"title":"t1"}]`),
		State: "open", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Lock the open task_plans row from a separate connection/transaction.
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var lockedID string
	if err := tx.QueryRow(ctx, `SELECT id FROM task_plans WHERE id = $1 FOR UPDATE`, planID).Scan(&lockedID); err != nil {
		t.Fatal(err)
	}

	type moveRes struct {
		moved bool
		err   error
	}
	moveCh := make(chan moveRes, 1)
	go func() {
		moved, merr := database.UpdateTaskPlanWithSettingRevision(
			ctx, planID, "open", "started", json.RawMessage(`[{"title":"t1"}]`),
			now.Add(time.Second), nil, "assistant.standing_authorizations", 0,
		)
		moveCh <- moveRes{moved: moved, err: merr}
	}()

	// Wait until UpdateTaskPlanWithSettingRevision is actually blocked on the task_plans row lock.
	blocked := pollGuidedUntil(5*time.Second, func() bool {
		var count int
		qerr := pool.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND query LIKE '%UPDATE task_plans%' AND cardinality(pg_blocking_pids(pid)) > 0`,
		).Scan(&count)
		return qerr == nil && count > 0
	})
	if !blocked {
		t.Fatal("UpdateTaskPlanWithSettingRevision never reached the task_plans row lock")
	}

	// Attempt to insert rev 1 via CompareSetting while admission holds the shared key lock.
	writeDone := make(chan error, 1)
	go func() {
		ok, cerr := st.CompareSetting(ctx, "assistant.standing_authorizations", 0, assistant.StandingAuthorizations{
			Revision: 1,
			Authorizations: []assistant.StandingAuthorization{{
				ID: "sa_init", MachineID: "box", Directory: "/code/app",
				Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge", Source: "Main", Reversible: true,
			}},
		})
		if cerr != nil {
			writeDone <- cerr
			return
		}
		if !ok {
			writeDone <- errors.New("CompareSetting(0->1) returned false")
			return
		}
		writeDone <- nil
	}()

	// Confirm CompareSetting is actively blocked on the key advisory lock while admission is in flight.
	advisoryBlocked := pollGuidedUntil(5*time.Second, func() bool {
		var count int
		qerr := pool.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND query LIKE '%pg_advisory_xact_lock%' AND cardinality(pg_blocking_pids(pid)) > 0`,
		).Scan(&count)
		return qerr == nil && count > 0
	})
	if !advisoryBlocked {
		select {
		case werr := <-writeDone:
			t.Fatalf("CompareSetting committed concurrently with in-flight expectedRev=0 admission (missing-row lock gap): err=%v", werr)
		default:
			t.Fatal("CompareSetting never blocked on pg_advisory_xact_lock while admission held the shared key lock")
		}
	}

	// Release the task_plans row lock; admission finishes cleanly, then CompareSetting commits.
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	mr := <-moveCh
	if mr.err != nil || !mr.moved {
		t.Fatalf("expected admission to succeed cleanly before CompareSetting: moved=%v err=%v", mr.moved, mr.err)
	}
	if werr := <-writeDone; werr != nil {
		t.Fatalf("CompareSetting after admission failed: %v", werr)
	}

	// Reverse order: CompareSetting inserts rev 1 first, then admission expecting rev 0 must fail with ErrSettingRevisionConflict.
	planID2 := "plan_missing_row_race_2"
	if err := database.CreateTaskPlan(ctx, db.TaskPlanRow{
		ID: planID2, Conversation: "chat-1", Tasks: json.RawMessage(`[{"title":"t2"}]`),
		State: "open", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	moved2, err2 := database.UpdateTaskPlanWithSettingRevision(
		ctx, planID2, "open", "started", json.RawMessage(`[{"title":"t2"}]`),
		now.Add(2*time.Second), nil, "assistant.standing_authorizations", 0,
	)
	if moved2 || !errors.Is(err2, db.ErrSettingRevisionConflict) {
		t.Fatalf("expected ErrSettingRevisionConflict on stale rev 0, got moved=%v err=%v", moved2, err2)
	}
}

// Item B3: When automatic release reuses an existing pending waiting card (replacement != nil) and hits
// a standing-revocation conflict/hold during admission, the original open Start card must survive
// (not be converted into a failed started plan).
func TestGuidedReusedWaitingCardSurvivesStandingHoldPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{
			Version: 1, PathResolved: true, IsRepo: true,
			Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
		}, nil
	}

	gA := assistant.StandingAuthorization{
		ID: "sa_reuse_a", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	gB := assistant.StandingAuthorization{
		ID: "sa_reuse_b", MachineID: "box", Directory: "/code/other",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge other", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, gA, gB)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, gB.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_reuse_b = %d %s", w.Code, w.Body)
	}

	// First call: create an open waiting card with the same user prompt/brief (held by terminal_authorized, which is stripped).
	hub.itemsFn = func(string, string) ([]proto.Item, error) {
		return []proto.Item{{ID: "msg-reuse-1", Role: "user", Kind: proto.KindText, Text: "Fix the login crash"}}, nil
	}
	firstRes, firstText := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Fix the login crash", "machine": "box", "cwd": "/code/app",
		"done_when": []string{"Regression test passes"}, "terminal_authorized": true,
	})
	if firstRes.IsError || !strings.Contains(firstText, "needs the user's Start") {
		t.Fatalf("expected initial open waiting card, err=%v text=%s", firstRes.IsError, firstText)
	}
	plansBefore, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plansBefore) != 1 || plansBefore[0].State != "open" {
		t.Fatalf("expected 1 open plan before reuse, err=%v plans=%+v", err, plansBefore)
	}
	origPlanID := plansBefore[0].ID

	// Second call: automatic release tries to reuse origPlanID (replacement != nil).
	// On the second identity check of /code/app (inside startPlanWithReleaseOptions), synchronously DELETE sa_reuse_a!
	var appLookups atomic.Int32
	var inHook atomic.Bool
	var deletedOnReuse atomic.Bool
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if cwd == "/code/app" && inHook.CompareAndSwap(false, true) {
			defer inHook.Store(false)
			if appLookups.Add(1) == 2 && !deletedOnReuse.Load() {
				if w := deleteStandingHTTP(t, s, gA.ID); w.Code != http.StatusOK {
					t.Errorf("DELETE sa_reuse_a = %d %s", w.Code, w.Body)
				} else {
					deletedOnReuse.Store(true)
				}
			}
		}
		return proto.RepositoryIdentity{
			Version: 1, PathResolved: true, IsRepo: true,
			Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
		}, nil
	}

	secondRes, secondText := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Reproduce and fix the login crash", "machine": "box", "cwd": "/code/app",
		"done_when": []string{"Regression test passes"},
	})
	if !deletedOnReuse.Load() {
		t.Fatalf("hook did not trigger on second lookup (appLookups=%d)", appLookups.Load())
	}
	if secondRes.IsError || !strings.Contains(secondText, "needs the user's Start") {
		t.Fatalf("reused waiting card did not hold for owner Start: err=%v text=%s", secondRes.IsError, secondText)
	}
	if len(hub.starts()) != 0 {
		t.Fatalf("expected 0 starts on revoked reused plan, got %+v", hub.starts())
	}
	plansAfter, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plansAfter) != 1 || plansAfter[0].ID != origPlanID || plansAfter[0].State != "open" {
		t.Fatalf("original open card was lost or turned into failed started plan: err=%v plans=%+v", err, plansAfter)
	}
}

// Item C2 + C3:
//   - Legacy node returning IsRepo=false without NonRepoVerified must be treated as unknown (not disjoint)
//     when a repo revocation exists on that machine.
//   - Retaining verified coordinates on active grants preserves physical/repo identity even when the node
//     is offline during DELETE and the alias symlink later moves to another directory.
func TestGuidedLegacyNodeCompatAndAliasIdentityRetentionPostgres(t *testing.T) {
	t.Run("legacy_node_ambiguous_non_repo_waits", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if cwd == "/code/app" {
				return proto.RepositoryIdentity{
					Version: 1, PathResolved: true, IsRepo: true,
					Cwd: "/real/app", Root: "/real/app", CommonDir: "/real/app/.git",
				}, nil
			}
			// Legacy node response for a broken linked worktree: IsRepo=false, NonRepoVerified=false.
			return proto.RepositoryIdentity{
				Version: 1, PathResolved: true, IsRepo: false, Cwd: cwd,
			}, nil
		}
		g := assistant.StandingAuthorization{
			ID: "sa_legacy", MachineID: "box", Directory: "/code/app",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
		}
		seedStandingRow(t, st, 1, g)
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, g.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_legacy = %d %s", w.Code, w.Body)
		}

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Broken worktree on old node", "prompt": "Edit", "machine": "box", "cwd": "/wt/broken",
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("legacy node ambiguous IsRepo=false auto-started instead of waiting: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts, got %+v", hub.starts())
		}
	})

	t.Run("offline_delete_retains_live_grant_identity_when_alias_moves", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var targetMu sync.Mutex
		aliasTarget := "A"
		offline := false
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			targetMu.Lock()
			tCur, isOff := aliasTarget, offline
			targetMu.Unlock()
			if isOff {
				return proto.RepositoryIdentity{}, errors.New("node offline")
			}
			switch cwd {
			case "/code/current":
				if tCur == "A" {
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/A", Root: "/real/A", CommonDir: "/real/A/.git"}, nil
				}
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/B", Root: "/real/B", CommonDir: "/real/B/.git"}, nil
			case "/wt/A":
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/wt/A", Root: "/wt/A", CommonDir: "/real/A/.git"}, nil
			default:
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
			}
		}
		s := newGuidedPgService(t, st, hub)

		// Approve /code/current while it points to A (so active grant retains A's verified identity).
		grantArgs, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": 0,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/current",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Merge current", "source": "Main", "reversible": true,
				}},
			},
		})
		res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: grantArgs,
		})
		if res.IsError || !sawCard {
			t.Fatalf("grant /code/current failed: sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
		}
		var saved assistant.StandingAuthorizations
		if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil || len(saved.Authorizations) != 1 {
			t.Fatalf("read saved grant: err=%v saved=%+v", err, saved)
		}

		// Node goes offline ONLY during DELETE.
		targetMu.Lock()
		offline = true
		targetMu.Unlock()
		if w := deleteStandingHTTP(t, s, saved.Authorizations[0].ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE while offline failed: %d %s", w.Code, w.Body)
		}

		// Node reconnects and /code/current now points to B.
		targetMu.Lock()
		offline = false
		aliasTarget = "B"
		targetMu.Unlock()

		// External worktree of A must STILL wait for Start!
		planRes, planText := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Work on A external worktree", "prompt": "Edit", "machine": "box", "cwd": "/wt/A",
		})
		if planRes.IsError || !strings.Contains(planText, "needs the user's Start") {
			t.Fatalf("external worktree /wt/A bypassed offline revocation after alias moved to B: err=%v text=%s", planRes.IsError, planText)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts on /wt/A, got %+v", hub.starts())
		}
	})
}

// Item D: Never infer an owner turn from a generic SourceConversation relay; clear unverified
// UserRequested on failed verification and require verified evidence at the shortcut while keeping
// audited ordinary release intact.
func TestGuidedConversationRelayAndUnverifiedRequestClosedPostgres(t *testing.T) {
	t.Run("conversation_relay_blocks_writable_and_settings", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.itemsFn = func(string, string) ([]proto.Item, error) {
			return []proto.Item{{
				Role: "user", Kind: proto.KindText, Text: "Please update /code/app",
				Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"},
			}}, nil
		}
		s := newGuidedPgService(t, st, hub)

		// With user_requested: true -> must wait for Start and clear user_requested.
		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Relay with claim", "prompt": "Edit", "machine": "box", "cwd": "/code/app", "user_requested": true,
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("SourceConversation relay with user_requested auto-started: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts, got %+v", hub.starts())
		}
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 1 {
			t.Fatalf("TaskPlans: err=%v plans=%+v", err, plans)
		}
		var tasks []struct {
			UserRequested bool `json:"user_requested"`
		}
		if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil || len(tasks) != 1 || tasks[0].UserRequested {
			t.Fatalf("relay retained user_requested=true: err=%v raw=%s", err, string(plans[0].Tasks))
		}

		// Without user_requested -> must STILL wait (not start via fleet audit).
		res2, text2 := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Relay without claim", "prompt": "Edit", "machine": "box", "cwd": "/code/other",
		})
		if res2.IsError || !strings.Contains(text2, "needs the user's Start") {
			t.Fatalf("SourceConversation relay started via fleet audit: err=%v text=%s", res2.IsError, text2)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts, got %+v", hub.starts())
		}

		// Settings write on a conversation relay must offer an approval card (unattended).
		notesArgs, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.notes", "value": "relay note"})
		setRes, _, sawCard := runToolWithCardDeny(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: notesArgs,
		})
		if !sawCard {
			t.Fatalf("SourceConversation relay saved assistant.notes without owner card: err=%v text=%s", setRes.IsError, toolText(setRes))
		}
	})

	t.Run("ordinary_unvouched_claim_clears_request_and_uses_audited_release", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.itemsFn = func(string, string) ([]proto.Item, error) {
			return []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Fix /code/app"}}, nil
		}
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Unvouched ordinary claim", "prompt": "Edit", "machine": "box", "cwd": "/code/app", "user_requested": true,
		})
		if res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
			t.Fatalf("expected audited ordinary release (not unverified user_requested shortcut): err=%v text=%s", res.IsError, text)
		}
		if strings.Contains(text, "requested by the user this turn") {
			t.Fatalf("unvouched text used unverified user_requested shortcut: %s", text)
		}
		waitForStart(t, hub, 1)
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 1 {
			t.Fatalf("TaskPlans: err=%v plans=%+v", err, plans)
		}
		var tasks []struct {
			UserRequested          bool `json:"user_requested"`
			OwnerRequestedVerified bool `json:"owner_requested_verified"`
		}
		if err := json.Unmarshal(plans[0].Tasks, &tasks); err != nil || len(tasks) != 1 {
			t.Fatalf("unmarshal tasks: err=%v raw=%s", err, string(plans[0].Tasks))
		}
		if tasks[0].UserRequested || tasks[0].OwnerRequestedVerified {
			t.Fatalf("unvouched turn retained user_requested/verified: %+v", tasks[0])
		}
		var rawAudit json.RawMessage
		if ok, err := st.Store.Setting(t.Context(), autonomy.AuditStorageKey, &rawAudit); err != nil || !ok || !strings.Contains(string(rawAudit), plans[0].ID) {
			t.Fatalf("expected persisted audit record naming plan %s, ok=%v err=%v raw=%s", plans[0].ID, ok, err, string(rawAudit))
		}
	})
}

// Item G:
//  1. Reserve BOTH count and encoded bytes (including repo identities) at grant time so DELETE never exceeds 16384B.
//  2. Non-Git parent revocation / regrant never erases a child Git repo's external linked-worktree denial.
//  3. Repointed alias revocation never overwrites the prior physical target's denial.
//  4. At capacity (64 revocations), reapproving an existing revoked dir succeeds via verified net preflight,
//     and selective reconciliation (remove_revoked_scopes) allows adding a new grant via owner card without blanket clear.
func TestGuidedRevocationCapacityLosslessAndRecoveryPostgres(t *testing.T) {
	t.Run("byte_reservation_bounds_24_long_repo_grants", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{
				Version: 1, PathResolved: true, IsRepo: true,
				Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
			}, nil
		}
		s := newGuidedPgService(t, st, hub)

		grants := make([]map[string]any, 0, 24)
		for i := range 24 {
			dir := fmt.Sprintf("/code/%02d-%s", i, strings.Repeat("x", 320))
			grants = append(grants, map[string]any{
				"machine_id": "box", "directory": dir,
				"actions": []string{"merge"}, "conditions": []string{},
				"quote": "Merge", "source": "Main", "reversible": true,
			})
		}
		args, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{"revision": 0, "authorizations": grants},
		})
		res, _, sawCard := runToolWithCardDeny(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args,
		})
		if sawCard || !res.IsError {
			t.Fatalf("24 long repo grants (>16384B projected revocations) should fail byte reservation at grant time: sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
		}
	})

	t.Run("short_alias_to_long_path_stays_within_16kib", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			offline bool
			pad     int
		}{
			{"short_online_then_222_pad", false, 222},
			{"short_offline_then_222_pad", true, 222},
			{"short_online_then_900_pad_overflow", false, 900},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st, _ := openGuidedPgStore(t)
				hub := newGuidedPgHub()
				var moved atomic.Bool
				hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
					if !moved.Load() && tc.offline {
						return proto.RepositoryIdentity{}, errors.New("offline at grant")
					}
					if moved.Load() {
						cwd = "/data/" + strings.Repeat("x", tc.pad) + cwd
					}
					return proto.RepositoryIdentity{
						Version: 1, PathResolved: true, IsRepo: true,
						Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
					}, nil
				}
				s := newGuidedPgService(t, st, hub)

				grants := make([]map[string]any, 0, 24)
				for i := range 24 {
					grants = append(grants, map[string]any{
						"machine_id": "box", "directory": fmt.Sprintf("/code/%02d", i),
						"actions": []string{"merge"}, "conditions": []string{},
						"quote": "Merge", "source": "Main", "reversible": true,
					})
				}
				args, _ := json.Marshal(map[string]any{
					"action": "set", "key": "assistant.standing_authorizations",
					"value": map[string]any{"revision": 0, "authorizations": grants},
				})
				res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
					Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args,
				})
				if res.IsError || !sawCard {
					t.Fatalf("approve 24 short aliases failed: sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
				}
				moved.Store(true)
				var cur assistant.StandingAuthorizations
				if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur); err != nil {
					t.Fatal(err)
				}
				for _, g := range cur.Authorizations {
					if w := deleteStandingHTTP(t, s, g.ID); w.Code != http.StatusOK {
						t.Fatalf("DELETE %s = %d %s", g.ID, w.Code, w.Body)
					}
				}
				var after assistant.StandingAuthorizations
				if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &after); err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(after.RevokedScopes)
				if len(after.Authorizations) != 0 || len(after.RevokedScopes) < 24 || len(raw) > cardpolicy.MaxRevokedScopesBytes {
					t.Fatalf("expanded alias revocations out of bounds: active=%d revoked=%d bytes=%d", len(after.Authorizations), len(after.RevokedScopes), len(raw))
				}
			})
		}
	})

	t.Run("non_git_parent_preserves_child_linked_worktree_denial", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			switch cwd {
			case "/code/projects":
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: "/code/projects"}, nil
			case "/code/projects/app":
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/code/projects/app", Root: "/code/projects/app", CommonDir: "/code/projects/app/.git"}, nil
			case "/wt/app":
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/wt/app", Root: "/wt/app", CommonDir: "/code/projects/app/.git"}, nil
			default:
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
			}
		}
		gParent := assistant.StandingAuthorization{
			ID: "sa_parent", MachineID: "box", Directory: "/code/projects",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "Parent", Source: "Main", Reversible: true,
		}
		gRepo := assistant.StandingAuthorization{
			ID: "sa_repo", MachineID: "box", Directory: "/code/projects/app",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "Repo", Source: "Main", Reversible: true,
		}
		seedStandingRow(t, st, 1, gParent, gRepo)
		s := newGuidedPgService(t, st, hub)

		if w := deleteStandingHTTP(t, s, gRepo.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_repo = %d %s", w.Code, w.Body)
		}
		if w := deleteStandingHTTP(t, s, gParent.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_parent = %d %s", w.Code, w.Body)
		}

		// Linked worktree /wt/app must STILL be blocked after revoking non-Git parent.
		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Linked worktree after parent revoke", "prompt": "Edit", "machine": "box", "cwd": "/wt/app",
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("revoking non-Git parent erased linked-worktree denial for /wt/app: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts on /wt/app, got %+v", hub.starts())
		}

		// Regranting non-Git parent must also NOT clear child Git repo's linked-worktree denial!
		var cur assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur)
		regrantParent, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": cur.Revision,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/projects",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Parent again", "source": "Main", "reversible": true,
				}},
			},
		})
		setRes, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: regrantParent,
		})
		if setRes.IsError || !sawCard {
			t.Fatalf("regrant parent failed: sawCard=%v err=%v text=%s", sawCard, setRes.IsError, toolText(setRes))
		}
		res2, text2 := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Linked worktree after parent regrant", "prompt": "Edit", "machine": "box", "cwd": "/wt/app",
		})
		if res2.IsError || !strings.Contains(text2, "needs the user's Start") {
			t.Fatalf("regranting non-Git parent erased linked-worktree denial for /wt/app: err=%v text=%s", res2.IsError, text2)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts on /wt/app after parent regrant, got %+v", hub.starts())
		}
	})

	t.Run("repointed_alias_second_revocation_preserves_first_identity", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		target := "A"
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			switch cwd {
			case "/code/current":
				if target == "A" {
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/A", Root: "/real/A", CommonDir: "/real/A/.git"}, nil
				}
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/B", Root: "/real/B", CommonDir: "/real/B/.git"}, nil
			case "/wt/A":
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/wt/A", Root: "/wt/A", CommonDir: "/real/A/.git"}, nil
			default:
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
			}
		}
		g1 := assistant.StandingAuthorization{
			ID: "sa_alias_1", MachineID: "box", Directory: "/code/current",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "Current A", Source: "Main", Reversible: true,
		}
		seedStandingRow(t, st, 1, g1)
		s := newGuidedPgService(t, st, hub)

		if w := deleteStandingHTTP(t, s, g1.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_alias_1 = %d %s", w.Code, w.Body)
		}
		target = "B"
		grantB, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": 2,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/current",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Current B", "source": "Main", "reversible": true,
				}},
			},
		})
		res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: grantB,
		})
		if res.IsError || !sawCard {
			t.Fatalf("grant B failed: sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
		}
		var saved assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved)
		if w := deleteStandingHTTP(t, s, saved.Authorizations[0].ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE B = %d %s", w.Code, w.Body)
		}
		saved = assistant.StandingAuthorizations{}
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved)
		if len(saved.RevokedScopes) != 2 {
			t.Fatalf("second revocation of repointed alias overwrote first identity: revoked=%d", len(saved.RevokedScopes))
		}
		planRes, planText := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "A linked worktree after B revoke", "prompt": "Edit", "machine": "box", "cwd": "/wt/A",
		})
		if planRes.IsError || !strings.Contains(planText, "needs the user's Start") {
			t.Fatalf("/wt/A started after B revoked on repointed alias: err=%v text=%s", planRes.IsError, planText)
		}
	})

	t.Run("reapprove_at_capacity_and_selective_reconciliation", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
		}
		revoked := make([]cardpolicy.RevokedScope, 0, cardpolicy.MaxRevokedScopes)
		for i := range cardpolicy.MaxRevokedScopes {
			dir := fmt.Sprintf("/code/d%02d", i)
			id := proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: dir}
			sc, _ := cardpolicy.NewRevokedScope("box", dir, &id)
			revoked = append(revoked, sc)
		}
		if err := st.PutSetting(t.Context(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
			Revision: 10, Authorizations: []assistant.StandingAuthorization{}, RevokedScopes: revoked,
		}); err != nil {
			t.Fatal(err)
		}
		s := newGuidedPgService(t, st, hub)

		// Reapproving exact first directory /code/d00 results in 63 revoked + 1 active = 64 <= 64, so it MUST succeed!
		reapproveArgs, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": 10,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/d00",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Reapprove d00", "source": "Main", "reversible": true,
				}},
			},
		})
		res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: reapproveArgs,
		})
		if res.IsError || !sawCard {
			t.Fatalf("reapproving /code/d00 at 64 revocations failed (expected 63 revoked + 1 active): sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
		}
		var afterReapprove assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &afterReapprove)
		if len(afterReapprove.Authorizations) != 1 || len(afterReapprove.RevokedScopes) != 63 {
			t.Fatalf("expected 1 active + 63 revoked, got active=%d revoked=%d", len(afterReapprove.Authorizations), len(afterReapprove.RevokedScopes))
		}

		// Selective reconciliation: remove only /code/d01 while adding brand-new /code/fresh (keeps 62 other revocations intact).
		selectArgs, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": afterReapprove.Revision,
				"authorizations": []any{
					afterReapprove.Authorizations[0],
					map[string]any{
						"machine_id": "box", "directory": "/code/fresh",
						"actions": []string{"merge"}, "conditions": []string{},
						"quote": "Add fresh", "source": "Main", "reversible": true,
					},
				},
				"remove_revoked_scopes": []map[string]any{
					{"machine_id": "box", "directory": "/code/d01"},
				},
			},
		})
		selRes, _, selCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: selectArgs,
		})
		if selRes.IsError || !selCard {
			t.Fatalf("selective reconciliation failed: sawCard=%v err=%v text=%s", selCard, selRes.IsError, toolText(selRes))
		}
		var afterSel assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &afterSel)
		if len(afterSel.Authorizations) != 2 || len(afterSel.RevokedScopes) != 62 {
			t.Fatalf("expected 2 active + 62 revoked after selective reconciliation, got active=%d revoked=%d", len(afterSel.Authorizations), len(afterSel.RevokedScopes))
		}
	})
	// Regression #2: A read-only task started on an unknown turn (where UserRequested is cleared and
	// audience defaults to autonomous) must still protect explicit live human gates (user_check and
	// needs_user) against a second bare acceptance without an owner answer.
}

func TestGuidedOwnerResultExplicitHumanGatesHoldOnUnknownProvenancePostgres(t *testing.T) {
	for _, verdict := range []string{"user_check", "needs_user"} {
		t.Run(verdict, func(t *testing.T) {
			st, database := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			// Unknown provenance at dispatch time -> clears unverified UserRequested and defaults audience to autonomous.
			hub.itemsFn = func(string, string) ([]proto.Item, error) { return nil, errors.New("offline") }
			s := newGuidedPgService(t, st, hub)

			res, text := callTaskPlan(t, s, "chat-1", map[string]any{
				"title": "Compare two samples", "prompt": "Compare checksums", "machine": "box", "cwd": "/code/app",
				"readonly": true, "permission": "plan", "goal": "Compare samples", "user_requested": true,
			})
			if res.IsError {
				t.Fatalf("readonly task_plan failed: %s", text)
			}
			waitForStart(t, hub, 1)
			todos, err := database.ListTodos(t.Context())
			if err != nil || len(todos) != 1 {
				t.Fatalf("ListTodos: err=%v todos=%+v", err, todos)
			}
			todoID := todos[0].ID
			if todos[0].Audience != "" {
				t.Fatalf("owner-facing read-only task downgraded to audience=%q", todos[0].Audience)
			}
			plans, err := database.TaskPlans(t.Context(), "chat-1")
			if err != nil || len(plans) != 1 {
				t.Fatalf("TaskPlans: err=%v plans=%+v", err, plans)
			}
			var savedTasks []struct {
				UserRequested          bool `json:"user_requested"`
				OwnerRequestedVerified bool `json:"owner_requested_verified"`
				OwnerDelivery          bool `json:"owner_delivery"`
			}
			if err := json.Unmarshal(plans[0].Tasks, &savedTasks); err != nil || len(savedTasks) != 1 || savedTasks[0].UserRequested || savedTasks[0].OwnerRequestedVerified || !savedTasks[0].OwnerDelivery {
				t.Fatalf("unexpected dispatch/delivery fields on unknown-turn task: err=%v tasks=%+v", err, savedTasks)
			}

			// Establish explicit human gate (either user_check or needs_user).
			checks := []map[string]any{{"criterion": "checks pass", "met": true, "evidence": "Both checksums match"}}
			var reviewFields map[string]any
			if verdict == "user_check" {
				reportReadonlyDone(t, s, database, todoID, "box", hub.starts()[0].Session)
				reviewFields = map[string]any{
					"todo_id": todoID, "verdict": "accepted", "user_check": true,
					"checks": checks, "note": "Both samples have the same checksum.",
				}
			} else {
				reviewFields = map[string]any{
					"todo_id": todoID, "verdict": "needs_user",
					"prior_decision": "none", "new_context": "new comparison result",
					"why_owner": "priority", "reason": "Keep or compare again?", "recommend": "Keep",
					"options":         []map[string]any{{"label": "Keep", "leads_to": "Finish"}, {"label": "Compare again", "leads_to": "Check next"}},
					"cost_of_waiting": "Stays open.",
				}
			}
			raw1, _ := json.Marshal(reviewFields)
			r1 := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-1", Arguments: raw1})
			if r1.IsError {
				t.Fatalf("first task_review (%s) failed: %s", verdict, toolText(r1))
			}

			// Second bare acceptance without owner answer MUST be refused!
			raw2, _ := json.Marshal(map[string]any{"todo_id": todoID, "verdict": "accepted", "checks": checks})
			r2 := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-1", Arguments: raw2})
			if !r2.IsError || !strings.Contains(toolText(r2), "bare accepted refused") {
				t.Fatalf("second bare acceptance closed explicit %s gate on unknown-turn task: err=%v text=%s", verdict, r2.IsError, toolText(r2))
			}
			row, err := database.GetTodo(t.Context(), todoID)
			if err != nil || row == nil || row.DoneAt != nil {
				t.Fatalf("explicit %s gate was closed: err=%v row=%+v", verdict, err, row)
			}
		})
	}
}

// Item C1 (siblings): In a multi-task plan where task 1 starts cleanly and task 2 hits a late
// standing hold, task 1 is NEVER reopened or repeated; only task 2 gets a durable open Start card.
func TestGuidedLateHoldDoesNotReopenStartedSiblingPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
		return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
	}
	hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}
	hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
		return proto.WorktreeCreateResult{Path: "/engine/revoked-sibling", Branch: "feat/sib"}, nil
	}
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if cwd == "/engine/revoked-sibling" {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
		}
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	gRev := assistant.StandingAuthorization{
		ID: "sa_sib_rev", MachineID: "box", Directory: "/engine/revoked-sibling",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge sib", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, gRev)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, gRev.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_sib_rev = %d %s", w.Code, w.Body)
	}

	raw, _ := json.Marshal(map[string]any{"tasks": []map[string]any{
		{"title": "Clean sibling", "prompt": "Edit clean", "machine": "box", "cwd": "/code/clean", "role": "worker", "done_when": []string{"tests pass"}},
		{"title": "Revoked sibling", "prompt": "Edit revoked", "machine": "box", "cwd": "/code/app", "role": "worker", "workspace": map[string]any{"new": map[string]any{"branch": "feat/sib"}}, "done_when": []string{"tests pass"}},
	}})
	res := s.Tool(t.Context(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "chat-1", Arguments: raw})
	if res.IsError {
		t.Fatalf("multi-task plan failed: %s", toolText(res))
	}
	waitForStart(t, hub, 1)

	var holdPlan *db.TaskPlanRow
	var origPlan *db.TaskPlanRow
	pollGuidedUntil(5*time.Second, func() bool {
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 2 {
			return false
		}
		for i := range plans {
			cp := plans[i]
			if cp.State == "open" {
				holdPlan = &cp
			} else if cp.State == "started" {
				origPlan = &cp
			}
		}
		return holdPlan != nil && origPlan != nil
	})
	if holdPlan == nil || origPlan == nil {
		plans, _ := database.TaskPlans(t.Context(), "chat-1")
		t.Fatalf("expected 1 started original plan + 1 open hold plan for task 2 only, got %+v", plans)
	}
	if got := hub.starts(); len(got) != 1 || got[0].Cwd != "/code/clean" {
		t.Fatalf("expected only clean sibling started once, got %+v", got)
	}

	// Owner taps Start on the hold plan -> ONLY task 2 launches (clean sibling is NEVER repeated).
	if w := startPlanHTTP(t, s, holdPlan.ID); w.Code != http.StatusOK {
		t.Fatalf("owner Start on hold plan %s failed: %d %s", holdPlan.ID, w.Code, w.Body)
	}
	waitForStart(t, hub, 2)
	starts := hub.starts()
	cleanCount := 0
	for _, sc := range starts {
		if sc.Cwd == "/code/clean" {
			cleanCount++
		}
	}
	if len(starts) != 2 || cleanCount != 1 {
		t.Fatalf("started sibling was repeated or task 2 did not launch: starts=%+v", starts)
	}
}

// Separate owner regrant path ("Always" rule suggestion): granting via rule-suggestions/{id}/always
// must run verified regrant reconciliation so the prior revocation for box:/code/app is cleared.
func TestGuidedRuleGrantAlwaysClearsRevocationPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{
			Version: 1, PathResolved: true, IsRepo: true,
			Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git",
		}, nil
	}
	g := assistant.StandingAuthorization{
		ID: "sa_rule_rev", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true,
	}
	seedStandingRow(t, st, 1, g)
	s := newGuidedPgService(t, st, hub)
	if w := deleteStandingHTTP(t, s, g.ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_rule_rev = %d %s", w.Code, w.Body)
	}

	// Seed a to-do with 3 manual merge approvals on box:/code/app so rule suggestions offer Always.
	now := time.Now().UTC()
	if err := database.CreateTodo(t.Context(), db.TodoRow{
		ID: "todo_rule_1", Title: "Ship app", Origin: "chat-1", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.LinkTodoAgent(t.Context(), "todo_rule_1", "box", "agent-1", "Ship app", "/code/app", "claude", "", now); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		at := now.Add(-time.Duration(10-i) * time.Hour)
		decID := fmt.Sprintf("dec_rule_%d", i)
		if _, err := database.InsertTodoDecision(t.Context(), db.TodoDecisionRow{
			ID: decID, TodoID: "todo_rule_1", Question: "The PR is green. What next?",
			Choice: "Merge", Source: db.DecisionManual, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
		if err := database.AddWorkEvent(t.Context(), db.WorkEvent{
			At: at, Kind: "owner_decided",
			Detail: map[string]any{"todo": "todo_rule_1", "decision": decID, "why_owner": "priority"},
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Compute the rule suggestion ID for standing_authorization box:/code/app/merge and invoke Always over HTTP.
	sum := sha256.Sum256([]byte("standing_authorization\x00box\x00/code/app\x00merge"))
	sugID := "rs_" + hex.EncodeToString(sum[:8])
	alwaysReq := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/rule-suggestions/"+sugID+"/always", nil)
	alwaysW := httptest.NewRecorder()
	s.ServeHTTP(alwaysW, alwaysReq)
	if alwaysW.Code != http.StatusOK {
		t.Fatalf("POST rule-suggestions/%s/always = %d %s", sugID, alwaysW.Code, alwaysW.Body)
	}

	var saved assistant.StandingAuthorizations
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Authorizations) != 1 || len(saved.RevokedScopes) != 0 {
		t.Fatalf("Always rule grant left stale revocation: active=%d revoked=%d (%+v)", len(saved.Authorizations), len(saved.RevokedScopes), saved)
	}
	res, text := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Work after Always regrant", "prompt": "Edit", "machine": "box", "cwd": "/code/app",
	})
	if res.IsError || !strings.Contains(text, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("regranted scope via Always still blocked audited auto-start: err=%v text=%s", res.IsError, text)
	}
	waitForStart(t, hub, 1)
	if got := hub.prompts(); len(got) != 1 || !strings.Contains(got[0], saved.Authorizations[0].ID) {
		t.Fatalf("launched prompt omitted Always-regranted standing authorization %s: %+v", saved.Authorizations[0].ID, got)
	}
	plans, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans) != 1 {
		t.Fatalf("TaskPlans after Always regrant: err=%v plans=%+v", err, plans)
	}
	var auditRaw json.RawMessage
	if ok, err := st.Store.Setting(t.Context(), autonomy.AuditStorageKey, &auditRaw); err != nil || !ok || !strings.Contains(string(auditRaw), plans[0].ID) {
		t.Fatalf("expected audit naming plan %s after Always regrant: ok=%v err=%v raw=%s", plans[0].ID, ok, err, string(auditRaw))
	}
}

// Item 2: Explicit human gates (user_check and needs_user) on a read-only task started from a
// conversation relay or followup turn must reject a second bare acceptance without an owner answer.
func TestGuidedOwnerResultExplicitHumanGatesHoldOnRelayAndFollowupPostgres(t *testing.T) {
	sources := []struct {
		name string
		src  *proto.MessageSource
	}{
		{"conversation_relay", &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}},
		{"followup", &proto.MessageSource{Kind: proto.SourceFollowup, Title: "Follow-up"}},
	}
	for _, sc := range sources {
		for _, verdict := range []string{"user_check", "needs_user"} {
			t.Run(sc.name+"/"+verdict, func(t *testing.T) {
				st, database := openGuidedPgStore(t)
				hub := newGuidedPgHub()
				hub.itemsFn = func(string, string) ([]proto.Item, error) {
					return []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Follow up", Source: sc.src}}, nil
				}
				s := newGuidedPgService(t, st, hub)

				res, text := callTaskPlan(t, s, "chat-1", map[string]any{
					"title": "Compare two samples", "prompt": "Compare checksums", "machine": "box", "cwd": "/code/app",
					"readonly": true, "permission": "plan", "goal": "Compare samples", "user_requested": true,
				})
				if res.IsError {
					t.Fatalf("readonly task_plan failed: %s", text)
				}
				waitForStart(t, hub, 1)
				todos, err := database.ListTodos(t.Context())
				if err != nil || len(todos) != 1 || todos[0].Audience != "" {
					t.Fatalf("ListTodos: err=%v todos=%+v", err, todos)
				}
				todoID := todos[0].ID
				checks := []map[string]any{{"criterion": "checks pass", "met": true, "evidence": "Both checksums match"}}
				var reviewFields map[string]any
				if verdict == "user_check" {
					reportReadonlyDone(t, s, database, todoID, "box", hub.starts()[0].Session)
					reviewFields = map[string]any{"todo_id": todoID, "verdict": "accepted", "user_check": true, "checks": checks, "note": "Both checksums match."}
				} else {
					reviewFields = map[string]any{
						"todo_id": todoID, "verdict": "needs_user", "prior_decision": "none", "new_context": "comparison ready",
						"why_owner": "priority", "reason": "Keep or compare again?", "recommend": "Keep",
						"options":         []map[string]any{{"label": "Keep", "leads_to": "Finish"}, {"label": "Compare again", "leads_to": "Check next"}},
						"cost_of_waiting": "Stays open.",
					}
				}
				raw1, _ := json.Marshal(reviewFields)
				if r1 := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-1", Arguments: raw1}); r1.IsError {
					t.Fatalf("first task_review failed: %s", toolText(r1))
				}
				raw2, _ := json.Marshal(map[string]any{"todo_id": todoID, "verdict": "accepted", "checks": checks})
				r2 := s.Tool(t.Context(), assistant.ToolCall{Name: "task_review", MachineID: "server", SessionID: "main-1", Arguments: raw2})
				if !r2.IsError || !strings.Contains(toolText(r2), "bare accepted refused") {
					t.Fatalf("bare accept closed %s on %s: err=%v text=%s", verdict, sc.name, r2.IsError, toolText(r2))
				}
				if row, err := database.GetTodo(t.Context(), todoID); err != nil || row == nil || row.DoneAt != nil {
					t.Fatalf("explicit %s gate closed: err=%v row=%+v", verdict, err, row)
				}
			})
		}
	}
}

// Item 4 (B1 + B2): Stale plan slot todo mismatch must refuse launch, and DELETE during prompt
// grant-matching lookup must be caught before the atomic claim so zero starts carry stale grants.
func TestGuidedStaleClaimAndPromptFreezeBeforeClaimPostgres(t *testing.T) {
	t.Run("stale_slot_todo_mismatch_refused", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		s := newGuidedPgService(t, st, hub)

		var attempts atomic.Int32
		hub.onSessionStart = func(machine string, params json.RawMessage) (json.RawMessage, error, bool) {
			if attempts.Add(1) == 1 {
				plans, err := database.TaskPlans(t.Context(), "chat-1")
				if err == nil && len(plans) == 1 {
					var tasks []map[string]any
					if json.Unmarshal(plans[0].Tasks, &tasks) == nil && len(tasks) == 1 {
						tasks[0]["todo_id"] = "todo_mutated_concurrently"
						delete(tasks[0], "launch_claim_id")
						rawTasks, _ := json.Marshal(tasks)
						_, _ = database.UpdateTaskPlan(t.Context(), plans[0].ID, "started", "started", rawTasks, time.Now().UTC())
					}
				}
				return nil, &rpc.Error{Code: proto.CodeStartGoalUnsupported, Message: "goal unsupported"}, true
			}
			return nil, nil, false
		}
		// The slot now names another to-do, so since #35162 the refused attempt is superseded and settles nothing:
		// its end is the settlement check, the first plan read after the refused claim, not a start error.
		var refused, settled atomic.Bool
		st.mu.Lock()
		st.afterClaim = func(changed bool, err error) {
			if attempts.Load() > 0 && !changed && err != nil {
				refused.Store(true)
			}
		}
		st.onPlanRead = func(string) {
			if refused.Load() {
				settled.Store(true)
			}
		}
		st.mu.Unlock()

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Stale slot test", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
			"launcher": "codex", "done_when": []string{"checks pass"},
		})
		if res.IsError {
			t.Fatalf("task_plan error: %s", text)
		}
		if !pollGuidedUntil(5*time.Second, func() bool {
			todos, err := database.ListTodos(t.Context())
			return err == nil && len(todos) == 1 && (todos[0].StartError != "" || len(hub.starts()) > 0 || settled.Load())
		}) {
			t.Fatal("timed out waiting for stale claim refusal")
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("stale slot claim mismatch still launched node: %+v", hub.starts())
		}
		if !refused.Load() {
			t.Fatal("the stale slot's launch claim was not refused")
		}
	})

	t.Run("delete_during_prompt_grant_lookup_blocks_before_claim", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
			return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
		}
		hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
			return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
		}
		var wtCreated atomic.Bool
		hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
			wtCreated.Store(true)
			return proto.WorktreeCreateResult{Path: "/engine/actual-checkout", Branch: "feat/freeze"}, nil
		}
		gRepo := assistant.StandingAuthorization{
			ID: "sa_engine_freeze", MachineID: "box", Directory: "/engine/repo",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge engine repo", Source: "Main", Reversible: true,
		}
		seedStandingRow(t, st, 1, gRepo)
		s := newGuidedPgService(t, st, hub)

		var inHook atomic.Bool
		var deletedDuringPrompt atomic.Bool
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if cwd == "/engine/actual-checkout" && wtCreated.Load() && !deletedDuringPrompt.Load() && inHook.CompareAndSwap(false, true) {
				defer inHook.Store(false)
				// Trigger DELETE during prompt grant matching (before DB launch claim commits).
				if w := deleteStandingHTTP(t, s, gRepo.ID); w.Code == http.StatusOK {
					deletedDuringPrompt.Store(true)
				}
			}
			if cwd == "/engine/repo" || cwd == "/engine/actual-checkout" {
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: "/engine/repo/.git"}, nil
			}
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Prompt freeze race", "prompt": "Edit", "machine": "box", "cwd": "/code/app",
			"workspace": map[string]any{"new": map[string]any{"branch": "feat/freeze"}},
		})
		if res.IsError {
			t.Fatalf("task_plan error: %s", text)
		}
		var holdPlan *db.TaskPlanRow
		pollGuidedUntil(5*time.Second, func() bool {
			if len(hub.starts()) > 0 {
				return true
			}
			plans, err := database.TaskPlans(t.Context(), "chat-1")
			if err == nil {
				for i := range plans {
					if plans[i].State == "open" {
						cp := plans[i]
						holdPlan = &cp
						return true
					}
				}
			}
			return false
		})
		if !deletedDuringPrompt.Load() {
			t.Fatal("DELETE did not run during prompt grant lookup")
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("launch proceeded with stale grant after DELETE during prompt lookup: %+v", hub.starts())
		}
		if holdPlan == nil {
			t.Fatal("expected durable open hold plan after prompt-lookup DELETE race")
		}
	})
}

// Item 5 (C1 + C2 + C4): Delayed HTTP 429 backoff retry creates a durable hold card without failing
// the todo; approving hold card for A never launches drifted revoked target B; legacy node returning
// unverified IsRepo=false during DELETE preserves the live grant's verified Git repo identity.
func TestGuidedDelayedRetryHoldTargetDriftAndLegacyDeletePostgres(t *testing.T) {
	t.Run("delayed_429_backoff_retry_creates_durable_hold_card", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		gA := assistant.StandingAuthorization{ID: "sa_429_a", MachineID: "box", Directory: "/code/app", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true}
		gB := assistant.StandingAuthorization{ID: "sa_429_b", MachineID: "box", Directory: "/code/other", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge other", Source: "Main", Reversible: true}
		seedStandingRow(t, st, 1, gA, gB)
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, gB.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE gB = %d", w.Code)
		}

		var attempts atomic.Int32
		hub.onSessionStart = func(machine string, params json.RawMessage) (json.RawMessage, error, bool) {
			if attempts.Add(1) == 1 {
				if w := deleteStandingHTTP(t, s, gA.ID); w.Code != http.StatusOK {
					t.Errorf("DELETE gA = %d", w.Code)
				}
				return nil, errors.New("HTTP 429 too many requests"), true
			}
			return nil, nil, false
		}

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Backoff hold test", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
			"launcher": "codex", "done_when": []string{"checks pass"},
		})
		if res.IsError {
			t.Fatalf("task_plan error: %s", text)
		}
		var holdPlan *db.TaskPlanRow
		pollGuidedUntil(45*time.Second, func() bool {
			plans, err := database.TaskPlans(t.Context(), "chat-1")
			if err != nil {
				return false
			}
			for i := range plans {
				if plans[i].State == "open" {
					cp := plans[i]
					holdPlan = &cp
					return true
				}
			}
			return false
		})
		if len(hub.starts()) != 0 {
			t.Fatalf("delayed retry launched revoked target: %+v", hub.starts())
		}
		if holdPlan == nil {
			t.Fatal("expected durable open hold plan after delayed backoff retry hit revocation")
		}
		todos, err := database.ListTodos(t.Context())
		if err != nil || len(todos) != 1 || todos[0].DoneAt != nil || todos[0].StartError != "" {
			t.Fatalf("delayed hold wrongly failed todo: err=%v todos=%+v", err, todos)
		}
	})

	t.Run("owner_start_for_A_does_not_launch_drifted_revoked_B", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
			return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
		}
		hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
			return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
		}
		var wtCount atomic.Int32
		hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
			if wtCount.Add(1) == 1 {
				return proto.WorktreeCreateResult{Path: "/engine/actual-checkout", Branch: "feat/drift"}, nil
			}
			return proto.WorktreeCreateResult{Path: "/engine/other-revoked", Branch: "feat/drift"}, nil
		}
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		gA := assistant.StandingAuthorization{ID: "sa_drift_a", MachineID: "box", Directory: "/engine/actual-checkout", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge A", Source: "Main", Reversible: true}
		gB := assistant.StandingAuthorization{ID: "sa_drift_b", MachineID: "box", Directory: "/engine/other-revoked", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge B", Source: "Main", Reversible: true}
		seedStandingRow(t, st, 1, gA, gB)
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, gA.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE gA = %d", w.Code)
		}
		if w := deleteStandingHTTP(t, s, gB.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE gB = %d", w.Code)
		}

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Drift test", "prompt": "Edit", "machine": "box", "cwd": "/code/app",
			"workspace": map[string]any{"new": map[string]any{"branch": "feat/drift"}},
		})
		if res.IsError {
			t.Fatalf("task_plan error: %s", text)
		}
		var holdA *db.TaskPlanRow
		pollGuidedUntil(5*time.Second, func() bool {
			plans, err := database.TaskPlans(t.Context(), "chat-1")
			if err == nil {
				for i := range plans {
					if plans[i].State == "open" {
						cp := plans[i]
						holdA = &cp
						return true
					}
				}
			}
			return false
		})
		if holdA == nil {
			t.Fatal("missing hold plan for A")
		}

		// Owner taps Start on A's card, but second worktree.create returns revoked B -> must NOT launch B!
		if w := startPlanHTTP(t, s, holdA.ID); w.Code != http.StatusOK {
			t.Fatalf("owner Start on holdA = %d %s", w.Code, w.Body)
		}
		var holdB *db.TaskPlanRow
		pollGuidedUntil(5*time.Second, func() bool {
			if len(hub.starts()) > 0 {
				return true
			}
			plans, err := database.TaskPlans(t.Context(), "chat-1")
			if err == nil {
				for i := range plans {
					if plans[i].State == "open" && plans[i].ID != holdA.ID {
						cp := plans[i]
						holdB = &cp
						return true
					}
				}
			}
			return false
		})
		if len(hub.starts()) != 0 {
			t.Fatalf("owner approval for A launched drifted revoked target B: %+v", hub.starts())
		}
		if holdB == nil {
			t.Fatal("expected new durable open hold card specifically for drifted target B")
		}
	})

	t.Run("legacy_node_non_repo_during_delete_preserves_saved_repo_identity", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var legacyDelete atomic.Bool
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if cwd == "/code/current" {
				if legacyDelete.Load() {
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, Cwd: "/real/A"}, nil
				}
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/A", Root: "/real/A", CommonDir: "/real/A/.git"}, nil
			}
			if cwd == "/wt/A" {
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/wt/A", Root: "/wt/A", CommonDir: "/real/A/.git"}, nil
			}
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
		}
		s := newGuidedPgService(t, st, hub)

		grantArgs, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": 0,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/current",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Merge current", "source": "Main", "reversible": true,
				}},
			},
		})
		res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: grantArgs,
		})
		if res.IsError || !sawCard {
			t.Fatalf("grant failed: sawCard=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
		}
		var saved assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved)

		legacyDelete.Store(true)
		if w := deleteStandingHTTP(t, s, saved.Authorizations[0].ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE = %d %s", w.Code, w.Body)
		}
		legacyDelete.Store(false)

		planRes, planText := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "External worktree after legacy DELETE", "prompt": "Edit", "machine": "box", "cwd": "/wt/A",
		})
		if planRes.IsError || !strings.Contains(planText, "needs the user's Start") || len(hub.starts()) != 0 {
			t.Fatalf("legacy unverified non-repo during DELETE erased repo identity and launched /wt/A: err=%v text=%s starts=%+v", planRes.IsError, planText, hub.starts())
		}
	})
}

// Item 7 (G2 + G3): Online alias repoint before DELETE, same-edit replacement after repointing,
// offline grant+DELETE+repoint+reapprove, and target drift during an open approval card.
func TestGuidedAliasLifecycleAndApprovalDriftPostgres(t *testing.T) {
	t.Run("online_move_before_delete_and_same_edit_repoint_keep_A_blocked", func(t *testing.T) {
		for _, sameEdit := range []bool{false, true} {
			name := "online_delete"
			if sameEdit {
				name = "same_edit_repoint"
			}
			t.Run(name, func(t *testing.T) {
				st, _ := openGuidedPgStore(t)
				hub := newGuidedPgHub()
				var target atomic.Value
				target.Store("A")
				hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
					switch cwd {
					case "/code/current":
						if target.Load().(string) == "A" {
							return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/A", Root: "/real/A", CommonDir: "/real/A/.git"}, nil
						}
						return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/B", Root: "/real/B", CommonDir: "/real/B/.git"}, nil
					case "/wt/A":
						return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/wt/A", Root: "/wt/A", CommonDir: "/real/A/.git"}, nil
					default:
						return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
					}
				}
				s := newGuidedPgService(t, st, hub)

				grantA, _ := json.Marshal(map[string]any{
					"action": "set", "key": "assistant.standing_authorizations",
					"value": map[string]any{
						"revision": 0,
						"authorizations": []map[string]any{{
							"machine_id": "box", "directory": "/code/current",
							"actions": []string{"merge"}, "conditions": []string{},
							"quote": "Merge current", "source": "Main", "reversible": true,
						}},
					},
				})
				res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
					Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: grantA,
				})
				if res.IsError || !sawCard {
					t.Fatalf("grant A failed: %s", toolText(res))
				}
				var saved assistant.StandingAuthorizations
				_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved)

				// Repoint /code/current -> B while online BEFORE removing A.
				target.Store("B")
				if !sameEdit {
					if w := deleteStandingHTTP(t, s, saved.Authorizations[0].ID); w.Code != http.StatusOK {
						t.Fatalf("DELETE = %d %s", w.Code, w.Body)
					}
				} else {
					replaceArgs, _ := json.Marshal(map[string]any{
						"action": "set", "key": "assistant.standing_authorizations",
						"value": map[string]any{
							"revision": saved.Revision,
							"authorizations": []map[string]any{{
								"machine_id": "box", "directory": "/code/current",
								"actions": []string{"merge"}, "conditions": []string{},
								"quote": "Merge current B", "source": "Main", "reversible": true,
							}},
						},
					})
					repRes, _, repCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
						Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: replaceArgs,
					})
					if repRes.IsError || !repCard {
						t.Fatalf("same-edit replace failed: %s", toolText(repRes))
					}
				}

				planRes, planText := callTaskPlan(t, s, "chat-1", map[string]any{
					"title": "External worktree of A", "prompt": "Edit", "machine": "box", "cwd": "/wt/A",
				})
				if planRes.IsError || !strings.Contains(planText, "needs the user's Start") || len(hub.starts()) != 0 {
					t.Fatalf("/wt/A bypassed protection after %s: err=%v text=%s starts=%+v", name, planRes.IsError, planText, hub.starts())
				}
			})
		}
	})

	t.Run("target_drift_during_approval_rejects_stale_and_preserves_B_denial", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var currentTarget atomic.Value
		currentTarget.Store("A")
		var previewCalls atomic.Int32
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			switch cwd {
			case "/real/B":
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/B", Root: "/real/B", CommonDir: "/real/B/.git"}, nil
			case "/code/current":
				if previewCalls.Add(1) >= 2 {
					// After preview finishes, alias drifts from A to revoked B before apply runs!
					currentTarget.Store("B")
				}
				if currentTarget.Load().(string) == "A" {
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/A", Root: "/real/A", CommonDir: "/real/A/.git"}, nil
				}
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/B", Root: "/real/B", CommonDir: "/real/B/.git"}, nil
			default:
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: false, NonRepoVerified: true, Cwd: cwd}, nil
			}
		}
		gB := assistant.StandingAuthorization{ID: "sa_b_drift", MachineID: "box", Directory: "/real/B", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge B", Source: "Main", Reversible: true}
		seedStandingRow(t, st, 1, gB)
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, gB.ID); w.Code != http.StatusOK {
			t.Fatalf("DELETE gB = %d", w.Code)
		}

		// Propose /code/current (preview resolves A; apply resolves B -> must fail stale and preserve /real/B denial!).
		proposeArgs, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": 2,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/current",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Merge current", "source": "Main", "reversible": true,
				}},
			},
		})
		res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: proposeArgs,
		})
		if !sawCard {
			t.Fatalf("expected approval card, got err=%v text=%s", res.IsError, toolText(res))
		}
		var saved assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &saved)
		if saved.Revision != 2 || len(saved.Authorizations) != 0 || len(saved.RevokedScopes) != 1 {
			t.Fatalf("approval drift mutated registry or erased B denial: %+v", saved)
		}
		planRes, planText := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Work on B after drift", "prompt": "Edit", "machine": "box", "cwd": "/real/B",
		})
		if planRes.IsError || !strings.Contains(planText, "needs the user's Start") || len(hub.starts()) != 0 {
			t.Fatalf("/real/B launched after drifted approval: err=%v text=%s starts=%+v", planRes.IsError, planText, hub.starts())
		}
	})
}

// Reused waiting card auditability: when an open waiting card is reused cleanly by audited release,
// the persisted autonomy audit entry must name the actual reused plan ID.
func TestGuidedReusedPlanAuditRecordsActualPlanIDPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.itemsFn = func(string, string) ([]proto.Item, error) {
		return []proto.Item{{ID: "msg-audit-reuse-1", Role: "user", Kind: proto.KindText, Text: "Fix login crash"}}, nil
	}
	s := newGuidedPgService(t, st, hub)

	firstRes, firstText := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Fix the login crash", "machine": "box", "cwd": "/code/app",
		"done_when": []string{"Regression test passes"}, "terminal_authorized": true,
	})
	if firstRes.IsError || !strings.Contains(firstText, "needs the user's Start") {
		t.Fatalf("expected initial open card: err=%v text=%s", firstRes.IsError, firstText)
	}
	plansBefore, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plansBefore) != 1 || plansBefore[0].State != "open" {
		t.Fatalf("plans before reuse: err=%v plans=%+v", err, plansBefore)
	}
	origID := plansBefore[0].ID

	secondRes, secondText := callTaskPlan(t, s, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Reproduce and fix the login crash", "machine": "box", "cwd": "/code/app",
		"done_when": []string{"Regression test passes"},
	})
	if secondRes.IsError || !strings.Contains(secondText, cardpolicy.FleetAutonomyPlanReason) {
		t.Fatalf("clean reuse failed: err=%v text=%s", secondRes.IsError, secondText)
	}
	waitForStart(t, hub, 1)
	var auditRaw json.RawMessage
	if ok, err := st.Store.Setting(t.Context(), autonomy.AuditStorageKey, &auditRaw); err != nil || !ok || !strings.Contains(string(auditRaw), origID) {
		t.Fatalf("reused plan audit did not record actual reused plan ID %s: ok=%v err=%v raw=%s", origID, ok, err, string(auditRaw))
	}
}

// Plan-time Start card confirmation binds the matched revoked scope keys:
//   - If workspace preparation drifts to another revoked target B, owner Start for A must NOT launch B and
//     must create a durable hold card for B (which launches once the owner confirms B too).
//   - If workspace preparation creates a legitimate new worktree of confirmed repo A, owner Start launches
//     directly without requiring a second confirmation card.
func TestGuidedPlanTimeCardEngineDriftAndConfirmedWorktreePostgres(t *testing.T) {
	t.Run("drift_to_revoked_B_holds_and_owner_confirming_B_launches", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
			return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
		}
		hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
			return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
		}
		hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
			return proto.WorktreeCreateResult{Path: "/engine/other-revoked", Branch: "feat/race"}, nil
		}
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		seedStandingRow(t, st, 1,
			assistant.StandingAuthorization{ID: "sa_app", MachineID: "box", Directory: "/code/app", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true},
			assistant.StandingAuthorization{ID: "sa_b", MachineID: "box", Directory: "/engine/other-revoked", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge B", Source: "Main", Reversible: true},
		)
		s := newGuidedPgService(t, st, hub)
		for _, id := range []string{"sa_app", "sa_b"} {
			if w := deleteStandingHTTP(t, s, id); w.Code != http.StatusOK {
				t.Fatalf("DELETE %s = %d %s", id, w.Code, w.Body)
			}
		}
		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Planned on revoked A", "prompt": "Edit code", "machine": "box", "cwd": "/code/app",
			"workspace": map[string]any{"new": map[string]any{"branch": "feat/race"}},
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("expected plan-time card for revoked A: err=%v text=%s", res.IsError, text)
		}
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 1 || plans[0].State != "open" {
			t.Fatalf("plan-time plans = %+v err=%v", plans, err)
		}
		planA := plans[0].ID

		if rec := startPlanHTTP(t, s, planA); rec.Code != http.StatusOK {
			t.Fatalf("owner Start planA = %d %s", rec.Code, rec.Body)
		}
		var holdB *db.TaskPlanRow
		pollGuidedUntil(5*time.Second, func() bool {
			if len(hub.starts()) > 0 {
				return true
			}
			ps, err := database.TaskPlans(t.Context(), "chat-1")
			if err == nil {
				for i := range ps {
					if ps[i].State == "open" && ps[i].ID != planA {
						cp := ps[i]
						holdB = &cp
						return true
					}
				}
			}
			return false
		})
		if len(hub.starts()) != 0 {
			t.Fatalf("plan-time owner Start for A launched drifted revoked B: %+v", hub.starts())
		}
		if holdB == nil {
			t.Fatal("expected durable hold card specifically for drifted revoked B")
		}
		// Owner explicitly tapping Start on B's hold card launches once without looping back into another hold card.
		if rec := startPlanHTTP(t, s, holdB.ID); rec.Code != http.StatusOK {
			t.Fatalf("owner Start holdB = %d %s", rec.Code, rec.Body)
		}
		waitForStart(t, hub, 1)
		if got := hub.starts(); len(got) != 1 || got[0].Cwd != "/engine/other-revoked" {
			t.Fatalf("expected single start after confirming B, got %+v", got)
		}
	})

	t.Run("confirmed_repo_A_new_worktree_launches_without_second_card", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
			return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
		}
		hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
			return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
		}
		hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
			return proto.WorktreeCreateResult{Path: "/worktrees/app-feat", Branch: "feat/a"}, nil
		}
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if cwd == "/worktrees/app-feat" {
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: "/code/app/.git"}, nil
			}
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		seedStandingRow(t, st, 1,
			assistant.StandingAuthorization{ID: "sa_app", MachineID: "box", Directory: "/code/app", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge app", Source: "Main", Reversible: true},
			assistant.StandingAuthorization{ID: "sa_b", MachineID: "box", Directory: "/engine/other-revoked", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Merge B", Source: "Main", Reversible: true},
		)
		s := newGuidedPgService(t, st, hub)
		for _, id := range []string{"sa_app", "sa_b"} {
			if w := deleteStandingHTTP(t, s, id); w.Code != http.StatusOK {
				t.Fatalf("DELETE %s = %d %s", id, w.Code, w.Body)
			}
		}
		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Planned on revoked A worktree", "prompt": "Edit code", "machine": "box", "cwd": "/code/app",
			"workspace": map[string]any{"new": map[string]any{"branch": "feat/a"}},
		})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("expected plan-time card for revoked A: err=%v text=%s", res.IsError, text)
		}
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 1 {
			t.Fatalf("plan-time plans = %+v err=%v", plans, err)
		}
		if rec := startPlanHTTP(t, s, plans[0].ID); rec.Code != http.StatusOK {
			t.Fatalf("owner Start planA = %d %s", rec.Code, rec.Body)
		}
		waitForStart(t, hub, 1)
		if got := hub.starts(); len(got) != 1 || got[0].Cwd != "/worktrees/app-feat" {
			t.Fatalf("confirmed repo A worktree did not launch cleanly: %+v", got)
		}
	})
}

// Same-edit replacement of a directory grant while the node is offline must leave zero false revocations,
// keep ordinary dispatches on both the target and unrelated directories cardless, and carry forward the
// previous grant's saved identity so a subsequent offline deletion still protects external linked worktrees.
func TestGuidedSameEditReplacementOfflinePreservesIdentityPostgres(t *testing.T) {
	for _, mode := range []string{"online_edit", "offline_edit", "offline_grant_and_edit"} {
		t.Run(mode, func(t *testing.T) {
			st, _ := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			var offline atomic.Bool
			var moved atomic.Bool
			hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
				if offline.Load() {
					return proto.RepositoryIdentity{}, errors.New("node offline")
				}
				switch cwd {
				case "/code/app":
					if moved.Load() {
						return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/B", Root: "/real/B", CommonDir: "/real/B/.git"}, nil
					}
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/A", Root: "/real/A", CommonDir: "/real/A/.git"}, nil
				case "/wt/A":
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/wt/A", Root: "/wt/A", CommonDir: "/real/A/.git"}, nil
				default:
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
				}
			}
			s := newGuidedPgService(t, st, hub)
			set := func(rev int64, conds []string) {
				args, _ := json.Marshal(map[string]any{
					"action": "set", "key": "assistant.standing_authorizations",
					"value": map[string]any{
						"revision": rev,
						"authorizations": []map[string]any{{
							"machine_id": "box", "directory": "/code/app",
							"actions": []string{"merge"}, "conditions": conds,
							"quote": "Merge app", "source": "Main", "reversible": true,
						}},
					},
				})
				res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
					Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args,
				})
				if res.IsError || !saw {
					t.Fatalf("set(%v): saw=%v err=%v text=%s", conds, saw, res.IsError, toolText(res))
				}
			}
			if mode == "offline_grant_and_edit" {
				offline.Store(true)
			}
			set(0, []string{})
			var cur assistant.StandingAuthorizations
			if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur); err != nil {
				t.Fatal(err)
			}
			if mode != "online_edit" {
				offline.Store(true)
			}
			set(cur.Revision, []string{"CI green"})
			var after assistant.StandingAuthorizations
			if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &after); err != nil {
				t.Fatal(err)
			}
			if len(after.RevokedScopes) != 0 {
				t.Fatalf("%s left false revocation: %+v", mode, after.RevokedScopes)
			}
			offline.Store(false)
			for _, dir := range []string{"/code/app", "/code/unrelated"} {
				before := len(hub.starts())
				res, text := callTaskPlan(t, s, "chat-1", map[string]any{
					"title": "Work on " + dir, "prompt": "Fix", "machine": "box", "cwd": dir,
				})
				if res.IsError || !strings.Contains(text, "without asking") {
					t.Fatalf("%s dispatch %s held: err=%v text=%s", mode, dir, res.IsError, text)
				}
				waitForStart(t, hub, before+1)
			}
			// Verify offline_edit carried forward the saved identity A onto the replacement grant:
			// a later offline DELETE + alias repoint to B must still block external worktree /wt/A.
			if mode == "offline_edit" {
				if len(after.Authorizations) != 1 || after.Authorizations[0].Identity == nil {
					t.Fatalf("offline_edit dropped saved identity on replacement grant: %+v", after.Authorizations)
				}
				offline.Store(true)
				if w := deleteStandingHTTP(t, s, after.Authorizations[0].ID); w.Code != http.StatusOK {
					t.Fatalf("offline DELETE replacement grant = %d %s", w.Code, w.Body)
				}
				moved.Store(true)
				offline.Store(false)
				before := len(hub.starts())
				res, text := callTaskPlan(t, s, "chat-1", map[string]any{
					"title": "Worktree A after offline edit+delete", "prompt": "Edit", "machine": "box", "cwd": "/wt/A",
				})
				if res.IsError || !strings.Contains(text, "needs the user's Start") || len(hub.starts()) != before {
					t.Fatalf("carried-forward identity A failed to block /wt/A: err=%v text=%s", res.IsError, text)
				}
			}
		})
	}
}

// Legacy node non-repository revocation without a saved verified identity must scope the hold to the revoked
// directory itself (and its physical descendants) without blocking unrelated directories on the same machine.
func TestGuidedLegacyNodeNonRepoRevocationScopedToDirectoryPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if strings.HasPrefix(cwd, "/home/example/notes") {
			// Legacy node: resolved path, IsRepo=false, NonRepoVerified=false.
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, Cwd: cwd}, nil
		}
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	s := newGuidedPgService(t, st, hub)
	args := `{"action":"set","key":"assistant.standing_authorizations","value":{"revision":0,"authorizations":[{"machine_id":"box","directory":"/home/example/notes","actions":["merge"],"conditions":[],"quote":"Edit notes","source":"Main","reversible":true}]}}`
	res, _, sawCard := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
		Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: []byte(args),
	})
	if res.IsError || !sawCard {
		t.Fatalf("grant failed: saw=%v err=%v text=%s", sawCard, res.IsError, toolText(res))
	}
	var cur assistant.StandingAuthorizations
	if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur); err != nil || len(cur.Authorizations) != 1 {
		t.Fatalf("saved grant = %+v err=%v", cur, err)
	}
	if w := deleteStandingHTTP(t, s, cur.Authorizations[0].ID); w.Code != http.StatusOK {
		t.Fatalf("DELETE legacy non-repo grant = %d %s", w.Code, w.Body)
	}
	// Revoked directory and its subdirectory must still require owner Start.
	for _, blockedDir := range []string{"/home/example/notes", "/home/example/notes/sub"} {
		r, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Blocked " + blockedDir, "prompt": "Edit", "machine": "box", "cwd": blockedDir,
		})
		if r.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("legacy non-repo revoked target %s was not held: err=%v text=%s", blockedDir, r.IsError, text)
		}
	}
	// Unrelated directories on the same machine and another machine must still auto-start without asking.
	for _, target := range []struct{ machine, cwd string }{{"box", "/code/unrelated"}, {"box2", "/code/unrelated"}} {
		before := len(hub.starts())
		r, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Unrelated " + target.machine, "prompt": "Fix", "machine": target.machine, "cwd": target.cwd,
		})
		if r.IsError || !strings.Contains(text, "without asking") {
			t.Fatalf("unrelated target %s:%s wrongly held after legacy non-repo revocation: err=%v text=%s", target.machine, target.cwd, r.IsError, text)
		}
		waitForStart(t, hub, before+1)
	}
}

// An unreadable target directory (e.g. dubious ownership / broken git while the node is online) on a machine
// that has any revoked scope records an exact-path unverified key (ut_...) on the Start card:
//   - The owner's very first Start launches cleanly instead of looping into endless hold cards.
//   - If the target later drifts to a different unreadable path or becomes readable and resolves to a revoked
//     repository, the exemption does NOT apply and a new hold card is created.
func TestGuidedUnreadableTargetOwnerStartLaunchesOnFirstConfirmPostgres(t *testing.T) {
	t.Run("first_owner_start_launches_unreadable_target", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if cwd == "/code/tools" {
				return proto.RepositoryIdentity{}, errors.New("fatal: detected dubious ownership in repository at '/code/tools'")
			}
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		seedStandingRow(t, st, 1,
			assistant.StandingAuthorization{ID: "sa_app", MachineID: "box", Directory: "/code/app", Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true})
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, "sa_app"); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
		}
		res, text := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Tools fix", "prompt": "Fix", "machine": "box", "cwd": "/code/tools"})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("expected plan-time card for unreadable /code/tools: err=%v text=%s", res.IsError, text)
		}
		plans, err := database.TaskPlans(t.Context(), "chat-1")
		if err != nil || len(plans) != 1 || plans[0].State != "open" {
			t.Fatalf("plans = %+v err=%v", plans, err)
		}
		var pts []assistant.PlanTask
		if err := json.Unmarshal(plans[0].Tasks, &pts); err != nil || len(pts) != 1 || len(pts[0].StandingConfirmedScopes) != 1 || !strings.HasPrefix(pts[0].StandingConfirmedScopes[0], "ut_") {
			t.Fatalf("expected ut_ confirmed key on plan-time card, got err=%v tasks=%+v", err, pts)
		}
		if rec := startPlanHTTP(t, s, plans[0].ID); rec.Code != http.StatusOK {
			t.Fatalf("owner Start = %d %s", rec.Code, rec.Body)
		}
		waitForStart(t, hub, 1)
		if got := hub.starts(); len(got) != 1 || got[0].Cwd != "/code/tools" {
			t.Fatalf("first owner Start did not launch /code/tools: %+v", got)
		}
	})

	t.Run("confirmed_unreadable_path_becoming_readable_as_revoked_still_holds", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var readable atomic.Bool
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if cwd == "/code/tools" {
				if !readable.Load() {
					return proto.RepositoryIdentity{}, errors.New("fatal: detected dubious ownership")
				}
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/code/app", Root: "/code/app", CommonDir: "/code/app/.git"}, nil
			}
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		seedStandingRow(t, st, 1,
			assistant.StandingAuthorization{ID: "sa_app", MachineID: "box", Directory: "/code/app", Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true})
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, "sa_app"); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
		}
		res, text := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Tools fix", "prompt": "Fix", "machine": "box", "cwd": "/code/tools"})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("expected plan-time card: err=%v text=%s", res.IsError, text)
		}
		plans, _ := database.TaskPlans(t.Context(), "chat-1")
		origID := plans[0].ID
		// Before owner Start, /code/tools becomes readable and resolves to revoked /code/app -> must hold!
		readable.Store(true)
		if rec := startPlanHTTP(t, s, origID); rec.Code != http.StatusOK {
			t.Fatalf("owner Start = %d %s", rec.Code, rec.Body)
		}
		var holdCard *db.TaskPlanRow
		pollGuidedUntil(5*time.Second, func() bool {
			if len(hub.starts()) > 0 {
				return true
			}
			ps, _ := database.TaskPlans(t.Context(), "chat-1")
			for i := range ps {
				if ps[i].State == "open" && ps[i].ID != origID {
					cp := ps[i]
					holdCard = &cp
					return true
				}
			}
			return false
		})
		if len(hub.starts()) != 0 || holdCard == nil {
			t.Fatalf("unreadable key exempted newly readable revoked repo: starts=%+v holdCard=%v", hub.starts(), holdCard != nil)
		}
	})
}

// Offline same-edit replacement carries forward saved identity A; when the alias later repoints to B:
//   - Online DELETE records both A and B (blocking /wt/A, /wt/B, and /code/app while leaving unrelated clean).
//   - Online same-edit replacement records A as identity-only (blocking /wt/A while letting the newly re-granted
//     /code/app -> B and /wt/B auto-start cleanly without false directory-string holds).
func TestGuidedOfflineReplaceThenOnlineRepointPostgres(t *testing.T) {
	for _, mode := range []string{"online_delete_after_repoint", "online_same_edit_after_repoint", "repoint_before_offline_edit_then_online_delete"} {
		t.Run(mode, func(t *testing.T) {
			st, _ := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			var offline, moved atomic.Bool
			hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
				if offline.Load() {
					return proto.RepositoryIdentity{}, errors.New("node offline")
				}
				repo := func(c, root, common string) (proto.RepositoryIdentity, error) {
					return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: c, Root: root, CommonDir: common}, nil
				}
				switch cwd {
				case "/code/app":
					if moved.Load() {
						return repo("/real/B", "/real/B", "/real/B/.git")
					}
					return repo("/real/A", "/real/A", "/real/A/.git")
				case "/wt/A":
					return repo("/wt/A", "/wt/A", "/real/A/.git")
				case "/wt/B":
					return repo("/wt/B", "/wt/B", "/real/B/.git")
				}
				return repo(cwd, cwd, cwd+"/.git")
			}
			s := newGuidedPgService(t, st, hub)
			set := func(rev int64, conds []string) {
				args, _ := json.Marshal(map[string]any{"action": "set", "key": "assistant.standing_authorizations", "value": map[string]any{
					"revision": rev, "authorizations": []map[string]any{{"machine_id": "box", "directory": "/code/app", "actions": []string{"merge"},
						"conditions": conds, "quote": "Merge", "source": "Main", "reversible": true}}}})
				res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args})
				if res.IsError || !saw {
					t.Fatalf("set %v: saw=%v text=%s", conds, saw, toolText(res))
				}
			}
			readList := func() (cur assistant.StandingAuthorizations) {
				if _, err := st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur); err != nil {
					t.Fatal(err)
				}
				return cur
			}
			set(0, []string{})
			g0 := readList()
			if mode == "repoint_before_offline_edit_then_online_delete" {
				moved.Store(true)
			}
			offline.Store(true)
			set(g0.Revision, []string{"CI green"})
			g1 := readList()
			if len(g1.RevokedScopes) != 0 || len(g1.Authorizations) != 1 || g1.Authorizations[0].Identity == nil || g1.Authorizations[0].Identity.Cwd != "/real/A" {
				t.Fatalf("offline same-edit lost carried identity /real/A or left revocation: %+v", g1)
			}
			offline.Store(false)
			moved.Store(true)
			if mode == "online_same_edit_after_repoint" {
				set(g1.Revision, []string{"CI green", "reviewed"})
			} else if w := deleteStandingHTTP(t, s, g1.Authorizations[0].ID); w.Code != http.StatusOK {
				t.Fatalf("DELETE = %d %s", w.Code, w.Body)
			}
			want := map[string]bool{"/wt/A": false, "/wt/B": true, "/code/app": true, "/code/unrelated": true}
			if mode != "online_same_edit_after_repoint" {
				want["/wt/B"], want["/code/app"] = false, false
			}
			for _, dir := range []string{"/wt/A", "/wt/B", "/code/app", "/code/unrelated"} {
				before := len(hub.starts())
				res, text := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Work " + dir, "prompt": "Fix", "machine": "box", "cwd": dir})
				if res.IsError {
					t.Fatalf("task_plan %s: %s", dir, text)
				}
				if want[dir] {
					if !strings.Contains(text, "without asking") {
						t.Fatalf("%s: box:%s held unexpectedly: %s", mode, dir, text)
					}
					waitForStart(t, hub, before+1)
				} else if !strings.Contains(text, "needs the user's Start") || len(hub.starts()) != before {
					t.Fatalf("%s: box:%s bypassed hold: text=%s starts=%d", mode, dir, text, len(hub.starts())-before)
				}
			}
		})
	}
}

// Item 1: Late revocation caught ONLY during automatic admission (startPlanWithReleaseOptions) after the
// plan stage already read an unrevoked identity must persist StandingConfirmedScopes onto the open card
// (without touching unrelated open cards) so the owner's very first Start (or two concurrent Starts) launches
// once without creating a second card. Fails if the late-admission confirmed-key write-back is removed.
func TestGuidedLateAdmissionRevocationPersistsConfirmedKeysPostgres(t *testing.T) {
	repo := func(cwd, root, common string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}, nil
	}
	openPlans := func(t *testing.T, database *db.DB, conv string) []db.TaskPlanRow {
		t.Helper()
		all, err := database.TaskPlans(t.Context(), conv)
		if err != nil {
			t.Fatal(err)
		}
		var out []db.TaskPlanRow
		for _, p := range all {
			if p.State == "open" {
				out = append(out, p)
			}
		}
		return out
	}

	for _, mode := range []string{"single_task", "two_tasks_one_late", "concurrent_starts"} {
		t.Run(mode, func(t *testing.T) {
			st, database := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			var flipped atomic.Bool
			var preFlipReads atomic.Int32
			hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
				if cwd == "/code/flip" && !flipped.Load() {
					// Flip only once automatic admission (startPlanWithReleaseOptions) reads the target so
					// task_plan's own plan-time check reads an unrevoked identity.
					if strings.Contains(string(debug.Stack()), "startPlanWithReleaseOptions") {
						flipped.Store(true)
					} else {
						preFlipReads.Add(1)
					}
				}
				if cwd == "/code/flip" && flipped.Load() {
					return repo("/code/app", "/code/app", "/code/app/.git")
				}
				return repo(cwd, cwd, cwd+"/.git")
			}
			hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
				return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
			}
			svc := newGuidedPgService(t, st, hub)
			seedStandingRow(t, st, 1, assistant.StandingAuthorization{
				ID: "sa_app", MachineID: "box", Directory: "/code/app",
				Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true,
			})
			if w := deleteStandingHTTP(t, svc, "sa_app"); w.Code != http.StatusOK {
				t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
			}

			// Unrelated open card in the same conversation must remain untouched.
			_, qText := callTaskPlan(t, svc, "chat-1", map[string]any{"title": "Q on revoked", "prompt": "Fix", "machine": "box", "cwd": "/code/app"})
			qOpen := openPlans(t, database, "chat-1")
			if len(qOpen) != 1 {
				t.Fatalf("expected unrelated open card Q: %s", qText)
			}
			q := qOpen[0]

			tasks := []map[string]any{{"title": "Late", "prompt": "Fix", "machine": "box", "cwd": "/code/flip", "role": "worker", "done_when": []string{"ok"}}}
			if mode == "two_tasks_one_late" {
				tasks = append([]map[string]any{{"title": "Fine", "prompt": "Fix", "machine": "box", "cwd": "/code/ok", "role": "worker", "done_when": []string{"ok"}}}, tasks...)
			}
			raw, _ := json.Marshal(map[string]any{"tasks": tasks})
			res := svc.Tool(t.Context(), assistant.ToolCall{Name: "task_plan", MachineID: "server", SessionID: "chat-1", Arguments: raw})
			text := toolText(res)
			if res.IsError || !strings.Contains(text, "needs the user's Start") {
				t.Fatalf("%s: expected open card after late admission hold: err=%v text=%s", mode, res.IsError, text)
			}
			if !flipped.Load() || preFlipReads.Load() == 0 {
				t.Fatalf("%s: expected plan-time unrevoked read before admission flip: preFlipReads=%d flipped=%v", mode, preFlipReads.Load(), flipped.Load())
			}
			if len(hub.starts()) != 0 {
				t.Fatalf("%s: expected 0 starts before owner Start, got %+v", mode, hub.starts())
			}

			var lateCard *db.TaskPlanRow
			for _, o := range openPlans(t, database, "chat-1") {
				if o.ID == q.ID {
					if string(o.Tasks) != string(q.Tasks) {
						t.Fatalf("%s: unrelated open card Q was rewritten: before=%s after=%s", mode, q.Tasks, o.Tasks)
					}
					continue
				}
				cp := o
				lateCard = &cp
			}
			if lateCard == nil {
				t.Fatalf("%s: missing late admission open card", mode)
			}
			var pts []assistant.PlanTask
			if err := json.Unmarshal(lateCard.Tasks, &pts); err != nil || len(pts) != len(tasks) || len(pts[len(pts)-1].StandingConfirmedScopes) == 0 {
				t.Fatalf("%s: late card missing persisted StandingConfirmedScopes: err=%v tasks=%+v", mode, err, pts)
			}

			if mode == "concurrent_starts" {
				var wg sync.WaitGroup
				for range 2 {
					wg.Add(1)
					go func() { defer wg.Done(); _ = startPlanHTTP(t, svc, lateCard.ID) }()
				}
				wg.Wait()
				waitForStartedAgentsLinked(t, database, hub, 1)
				if len(hub.starts()) != 1 {
					t.Fatalf("concurrent Starts launched %d times, want 1", len(hub.starts()))
				}
				for _, o := range openPlans(t, database, "chat-1") {
					if o.ID != q.ID {
						t.Fatalf("concurrent Starts left extra open card %s", o.ID)
					}
				}
				return
			}

			if rec := startPlanHTTP(t, svc, lateCard.ID); rec.Code != http.StatusOK {
				t.Fatalf("%s: owner Start = %d %s", mode, rec.Code, rec.Body)
			}
			waitForStartedAgentsLinked(t, database, hub, len(tasks))
			if len(hub.starts()) != len(tasks) {
				t.Fatalf("%s: expected %d start(s) on first owner Start, got %+v", mode, len(tasks), hub.starts())
			}
			for _, o := range openPlans(t, database, "chat-1") {
				if o.ID != q.ID {
					t.Fatalf("%s: first owner Start left unexpected extra open card %s", mode, o.ID)
				}
			}
		})
	}
}

// Item 2: When a worktree engine mints a fresh checkout path on every start and Git identity cannot be read
// at the fresh checkout, keying engine-created checkouts on (machine, sourceDir, branch) ensures one owner
// Start launches cleanly instead of looping, while still holding if the checkout becomes readable in a revoked repo.
func TestGuidedUnreadableWorktreeUniquePathStartsOncePostgres(t *testing.T) {
	repo := func(cwd, root, common string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}, nil
	}
	openPlans := func(t *testing.T, database *db.DB, conv string) []db.TaskPlanRow {
		t.Helper()
		all, err := database.TaskPlans(t.Context(), conv)
		if err != nil {
			t.Fatal(err)
		}
		var out []db.TaskPlanRow
		for _, p := range all {
			if p.State == "open" {
				out = append(out, p)
			}
		}
		return out
	}

	for _, mode := range []string{"unique_path_each_attempt", "unique_path_auto_branch", "drifted_to_revoked_repo_still_holds"} {
		t.Run(mode, func(t *testing.T) {
			st, database := openGuidedPgStore(t)
			hub := newGuidedPgHub()
			var created atomic.Int32
			hub.worktreeStatusFn = func(machine, cwd string) (proto.WorktreeStatus, error) {
				return proto.WorktreeStatus{Path: cwd, Branch: "main"}, nil
			}
			hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
				return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
			}
			hub.worktreeCreateFn = func(machine string, params json.RawMessage) (proto.WorktreeCreateResult, error) {
				i := created.Add(1)
				var p struct {
					Branch string `json:"branch"`
				}
				_ = json.Unmarshal(params, &p)
				branch := p.Branch
				if branch == "" {
					branch = "feat/x"
				}
				return proto.WorktreeCreateResult{Path: fmt.Sprintf("/worktrees/tools-%d", i), Branch: branch}, nil
			}
			hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
				if strings.HasPrefix(cwd, "/worktrees/") {
					if mode == "drifted_to_revoked_repo_still_holds" && cwd == "/worktrees/tools-2" {
						return repo("/wt/app-2", "/wt/app-2", "/code/app/.git")
					}
					return proto.RepositoryIdentity{}, errors.New("fatal: detected dubious ownership in repository at '" + cwd + "'")
				}
				return repo(cwd, cwd, cwd+"/.git")
			}
			svc := newGuidedPgService(t, st, hub)
			seedStandingRow(t, st, 1, assistant.StandingAuthorization{
				ID: "sa_app", MachineID: "box", Directory: "/code/app",
				Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true,
			})
			if w := deleteStandingHTTP(t, svc, "sa_app"); w.Code != http.StatusOK {
				t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
			}

			ws := map[string]any{"new": map[string]any{"branch": "feat/x"}}
			if mode == "unique_path_auto_branch" {
				ws = map[string]any{"new": map[string]any{}}
			}
			res, text := callTaskPlan(t, svc, "chat-1", map[string]any{
				"title": "Tools worktree", "prompt": "Edit", "machine": "box", "cwd": "/code/tools", "workspace": ws,
			})
			if res.IsError {
				t.Fatalf("%s: task_plan failed: %s", mode, text)
			}
			if !pollGuidedUntil(5*time.Second, func() bool { return len(openPlans(t, database, "chat-1")) == 1 }) {
				t.Fatalf("%s: expected 1 durable hold card after unreadable fresh worktree", mode)
			}
			holdCard := openPlans(t, database, "chat-1")[0]
			if len(hub.starts()) != 0 {
				t.Fatalf("%s: expected 0 starts before owner Start, got %+v", mode, hub.starts())
			}

			if rec := startPlanHTTP(t, svc, holdCard.ID); rec.Code != http.StatusOK {
				t.Fatalf("%s: owner Start = %d %s", mode, rec.Code, rec.Body)
			}
			if mode == "drifted_to_revoked_repo_still_holds" {
				if !pollGuidedUntil(5*time.Second, func() bool {
					return len(openPlans(t, database, "chat-1")) == 1 && openPlans(t, database, "chat-1")[0].ID != holdCard.ID
				}) {
					t.Fatalf("expected second hold card when second checkout resolved into revoked /code/app; starts=%+v", hub.starts())
				}
				if len(hub.starts()) != 0 {
					t.Fatalf("confirmed unreadable worktree key allowed launch into revoked repo: %+v", hub.starts())
				}
				return
			}
			waitForStartedAgentsLinked(t, database, hub, 1)
			if got := hub.starts(); len(got) != 1 || got[0].Cwd != "/worktrees/tools-2" {
				t.Fatalf("%s: expected 1 start on /worktrees/tools-2 after single owner Start, got %+v", mode, got)
			}
			if rem := openPlans(t, database, "chat-1"); len(rem) != 0 {
				t.Fatalf("%s: expected 0 open cards after single owner Start, got %d", mode, len(rem))
			}
		})
	}
}

type writeBackHookStore struct {
	*guidedPgStore
	mu             sync.Mutex
	unversionedCnt atomic.Int32
	versionedCnt   atomic.Int32
	onVersioned    func(ctx context.Context, id, from, to string, tasks json.RawMessage, at, previous time.Time) (bool, error, bool)
}

func (w *writeBackHookStore) UpdateTaskPlan(ctx context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	if from == "open" && to == "open" {
		w.unversionedCnt.Add(1)
	}
	return w.guidedPgStore.UpdateTaskPlan(ctx, id, from, to, tasks, at)
}

func (w *writeBackHookStore) UpdateTaskPlanIfUnchanged(ctx context.Context, id, from, to string, tasks json.RawMessage, at, previous time.Time) (bool, error) {
	if from == "open" && to == "open" {
		w.versionedCnt.Add(1)
		w.mu.Lock()
		fn := w.onVersioned
		w.mu.Unlock()
		if fn != nil {
			if moved, err, handled := fn(ctx, id, from, to, tasks, at, previous); handled {
				return moved, err
			}
		}
	}
	return w.guidedPgStore.UpdateTaskPlanIfUnchanged(ctx, id, from, to, tasks, at, previous)
}

// Item 3 (a): When automatic release reuses an existing open waiting card (automatic.replacement != nil)
// and hits a late standing-revocation hold during admission, it must persist StandingConfirmedScopes onto
// that open card so the owner's very first Start launches cleanly without a second card.
func TestGuidedReusedWaitingCardLateAdmissionPersistsConfirmedKeysPostgres(t *testing.T) {
	st, database := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	repo := func(cwd, root, common string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}, nil
	}
	var allowAuto, flipped atomic.Bool
	var preFlipReads atomic.Int32
	hub.itemsFn = func(machine, session string) ([]proto.Item, error) {
		return []proto.Item{{ID: "msg-brief-1", Role: "user", Kind: proto.KindText, Text: "Fix the login crash"}}, nil
	}
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if allowAuto.Load() && cwd == "/code/flip" && !flipped.Load() {
			if strings.Contains(string(debug.Stack()), "startPlanWithReleaseOptions") {
				flipped.Store(true)
			} else {
				preFlipReads.Add(1)
			}
		}
		if cwd == "/code/flip" && flipped.Load() {
			return repo("/code/app", "/code/app", "/code/app/.git")
		}
		return repo(cwd, cwd, cwd+"/.git")
	}
	hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}
	svc := newGuidedPgService(t, st, hub)
	seedStandingRow(t, st, 1, assistant.StandingAuthorization{
		ID: "sa_app", MachineID: "box", Directory: "/code/app",
		Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true,
	})
	if w := deleteStandingHTTP(t, svc, "sa_app"); w.Code != http.StatusOK {
		t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
	}

	// Step 1: Create an open waiting brief card in chat-1 (held via terminal_authorized: true so it stays
	// open with a real Brief.Request, eligible for automatic release reuse on the revised call).
	res1, text1 := callTaskPlan(t, svc, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Initial prompt", "machine": "box", "cwd": "/code/flip",
		"role": "worker", "done_when": []string{"tests pass"}, "terminal_authorized": true,
	})
	if res1.IsError || !strings.Contains(text1, "needs the user's Start") {
		t.Fatalf("expected initial waiting card: err=%v text=%s", res1.IsError, text1)
	}
	plans1, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans1) != 1 || plans1[0].State != "open" {
		t.Fatalf("initial plans = %+v err=%v", plans1, err)
	}

	// Step 2: Resubmit the same brief with a revised prompt so automatic release reuses plans1[0]
	// (automatic.replacement != nil), hitting the late revocation ONLY inside startPlanWithReleaseOptions.
	allowAuto.Store(true)
	res2, text2 := callTaskPlan(t, svc, "chat-1", map[string]any{
		"title": "Fix login crash", "prompt": "Revised prompt with root cause", "machine": "box", "cwd": "/code/flip",
		"role": "worker", "done_when": []string{"tests pass"},
	})
	if res2.IsError || !strings.Contains(text2, "needs the user's Start") {
		t.Fatalf("expected reused card to remain open on late admission hold: err=%v text=%s", res2.IsError, text2)
	}
	if !flipped.Load() || preFlipReads.Load() == 0 {
		t.Fatalf("expected unrevoked plan check before admission flip: preFlip=%d flipped=%v", preFlipReads.Load(), flipped.Load())
	}
	if len(hub.starts()) != 0 {
		t.Fatalf("expected 0 starts on late hold, got %+v", hub.starts())
	}
	plans2, err := database.TaskPlans(t.Context(), "chat-1")
	if err != nil || len(plans2) != 1 || plans2[0].ID != plans1[0].ID || plans2[0].State != "open" {
		t.Fatalf("expected single reused open card %s, got %+v err=%v", plans1[0].ID, plans2, err)
	}
	var updatedTasks []assistant.PlanTask
	if err := json.Unmarshal(plans2[0].Tasks, &updatedTasks); err != nil || len(updatedTasks) != 1 || len(updatedTasks[0].StandingConfirmedScopes) == 0 {
		t.Fatalf("reused waiting card missing persisted StandingConfirmedScopes: err=%v tasks=%+v", err, updatedTasks)
	}

	// Step 3: Owner's VERY FIRST Start on the reused card launches cleanly without creating a second card.
	if rec := startPlanHTTP(t, svc, plans2[0].ID); rec.Code != http.StatusOK {
		t.Fatalf("owner Start on reused card = %d %s", rec.Code, rec.Body)
	}
	waitForStartedAgentsLinked(t, database, hub, 1)
	if len(hub.starts()) != 1 {
		t.Fatalf("expected 1 start on first owner Start, got %+v", hub.starts())
	}
	plans3, _ := database.TaskPlans(t.Context(), "chat-1")
	for _, p := range plans3 {
		if p.State == "open" {
			t.Fatalf("first owner Start on reused card created extra open card %s", p.ID)
		}
	}
}

// Item 3 (b): Late-admission confirmed-key write-back must use version-checked UpdateTaskPlanIfUnchanged
// (retrying on conflict) and log failures instead of silently dropping errors or using unversioned UpdateTaskPlan.
func TestGuidedLateAdmissionWriteBackVersionCheckedAndLogsFailurePostgres(t *testing.T) {
	repo := func(cwd, root, common string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}, nil
	}
	for _, mode := range []string{"conflict_retry", "error_logged"} {
		t.Run(mode, func(t *testing.T) {
			st, database := openGuidedPgStore(t)
			hookSt := &writeBackHookStore{guidedPgStore: st}
			hub := newGuidedPgHub()
			var flipped atomic.Bool
			hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
				if cwd == "/code/flip" && !flipped.Load() && strings.Contains(string(debug.Stack()), "startPlanWithReleaseOptions") {
					flipped.Store(true)
				}
				if cwd == "/code/flip" && flipped.Load() {
					return repo("/code/app", "/code/app", "/code/app/.git")
				}
				return repo(cwd, cwd, cwd+"/.git")
			}
			hub.workspaceResFn = func(machine, p string) (proto.Workspace, error) {
				return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
			}
			var logMu sync.Mutex
			var logs []string
			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Store:   func() assistant.Store { return hookSt },
				Devices: &guidedPgDevices{fleetTestDevices: &fleetTestDevices{hub: hub.fleetTestHub}, pgHub: hub},
				Trust:   &fleetTestTrust{},
				Modules: []modapi.Module{},
				Logf: func(format string, args ...any) {
					logMu.Lock()
					logs = append(logs, fmt.Sprintf(format, args...))
					logMu.Unlock()
				},
			})
			seedStandingRow(t, st, 1, assistant.StandingAuthorization{
				ID: "sa_app", MachineID: "box", Directory: "/code/app",
				Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true,
			})
			if w := deleteStandingHTTP(t, svc, "sa_app"); w.Code != http.StatusOK {
				t.Fatalf("DELETE sa_app = %d %s", w.Code, w.Body)
			}

			var simulated atomic.Bool
			hookSt.onVersioned = func(ctx context.Context, id, from, to string, tasks json.RawMessage, at, previous time.Time) (bool, error, bool) {
				if mode == "error_logged" {
					return false, errors.New("simulated write-back db failure"), true
				}
				// Simulate a concurrent version bump on the first write-back attempt so the write-back must reload and retry.
				if simulated.CompareAndSwap(false, true) {
					row, err := database.TaskPlan(ctx, id)
					if err == nil && row != nil {
						_, _ = database.UpdateTaskPlan(ctx, id, "open", "open", row.Tasks, previous.Add(time.Millisecond))
					}
					return false, nil, true
				}
				return false, nil, false
			}

			res, text := callTaskPlan(t, svc, "chat-1", map[string]any{"title": "Versioned write-back", "prompt": "Fix", "machine": "box", "cwd": "/code/flip"})
			if res.IsError || !strings.Contains(text, "needs the user's Start") {
				t.Fatalf("%s: expected open card on late hold: err=%v text=%s", mode, res.IsError, text)
			}
			if hookSt.unversionedCnt.Load() != 0 {
				t.Fatalf("%s: write-back used unversioned UpdateTaskPlan %d time(s)", mode, hookSt.unversionedCnt.Load())
			}
			if mode == "conflict_retry" {
				if hookSt.versionedCnt.Load() < 2 {
					t.Fatalf("expected version-checked retry (>=2 calls), got %d", hookSt.versionedCnt.Load())
				}
				plans, _ := database.TaskPlans(t.Context(), "chat-1")
				var pts []assistant.PlanTask
				if len(plans) != 1 || json.Unmarshal(plans[0].Tasks, &pts) != nil || len(pts[0].StandingConfirmedScopes) == 0 {
					t.Fatalf("conflict retry failed to persist StandingConfirmedScopes: plans=%+v tasks=%+v", plans, pts)
				}
				return
			}
			if hookSt.versionedCnt.Load() == 0 {
				t.Fatal("expected version-checked UpdateTaskPlanIfUnchanged call")
			}
			logMu.Lock()
			joined := strings.Join(logs, "\n")
			logMu.Unlock()
			if !strings.Contains(joined, "persist standing confirmation keys") || !strings.Contains(joined, "simulated write-back db failure") {
				t.Fatalf("write-back error was dropped instead of logged; logs=%q", joined)
			}
			plans, _ := database.TaskPlans(t.Context(), "chat-1")
			if len(plans) != 1 || plans[0].State != "open" || len(hub.starts()) != 0 {
				t.Fatalf("write-back error must keep plan open with 0 starts: plans=%+v starts=%d", plans, len(hub.starts()))
			}
		})
	}
}

// Item 4: Revocation history caps — deep repo_rel compaction keeps bytes <= 16 KiB and unrelated repos
// cardless; retargeted online grants count once each (64 -> 64, not 128); re-approving a compacted repo
// at capacity succeeds; and unshrinkable overflow collapses to a single machine-level fallback marker.
func TestGuidedRevocationHistoryCapsAndOverflowIsolationPostgres(t *testing.T) {
	repo := func(cwd, root, common string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}, nil
	}

	t.Run("deep_repo_rel_overflow_stays_under_cap_and_unrelated_cardless", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var online atomic.Bool
		deepSub := strings.Repeat("a/", 350) + "pkg"
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if !online.Load() {
				return proto.RepositoryIdentity{}, errors.New("offline at grant")
			}
			if strings.HasPrefix(cwd, "/code/") && len(cwd) == len("/code/00") {
				num := strings.TrimPrefix(cwd, "/code/")
				root := "/data/m" + num
				return repo(root+"/"+deepSub, root, root+"/.git")
			}
			return repo(cwd, cwd, cwd+"/.git")
		}
		s := newGuidedPgService(t, st, hub)

		grants := make([]map[string]any, 0, 24)
		for i := range 24 {
			grants = append(grants, map[string]any{
				"machine_id": "box", "directory": fmt.Sprintf("/code/%02d", i),
				"actions": []string{"merge"}, "conditions": []string{},
				"quote": "Merge", "source": "Main", "reversible": true,
			})
		}
		args, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{"revision": 0, "authorizations": grants},
		})
		res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args,
		})
		if res.IsError || !saw {
			t.Fatalf("approve 24 offline grants failed: saw=%v text=%s", saw, toolText(res))
		}
		online.Store(true)
		var cur assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur)
		for _, g := range cur.Authorizations {
			if w := deleteStandingHTTP(t, s, g.ID); w.Code != http.StatusOK {
				t.Fatalf("DELETE %s = %d %s", g.ID, w.Code, w.Body)
			}
		}
		var after assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &after)
		raw, _ := json.Marshal(after.RevokedScopes)
		if len(after.RevokedScopes) != 24 || len(raw) > cardpolicy.MaxRevokedScopesBytes {
			t.Fatalf("deep repo_rel overflow out of bounds: count=%d bytes=%d (max %d)", len(after.RevokedScopes), len(raw), cardpolicy.MaxRevokedScopesBytes)
		}
		// Revoked repo sibling path holds; unrelated repo on the SAME machine stays cardless!
		resHold, textHold := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Revoked repo", "prompt": "Edit", "machine": "box", "cwd": "/data/m00"})
		if resHold.IsError || !strings.Contains(textHold, "needs the user's Start") {
			t.Fatalf("revoked compacted repo should hold: err=%v text=%s", resHold.IsError, textHold)
		}
		resUnrel, textUnrel := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Unrelated repo", "prompt": "Edit", "machine": "box", "cwd": "/code/unrelated"})
		if resUnrel.IsError || !strings.Contains(textUnrel, "without asking") {
			t.Fatalf("unrelated repo on same machine should stay cardless after repo-scoped overflow: err=%v text=%s", resUnrel.IsError, textUnrel)
		}
		waitForStart(t, hub, 1)
	})

	t.Run("retargeted_online_grants_count_once_each", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var moved atomic.Bool
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if strings.HasPrefix(cwd, "/code/") && len(cwd) == len("/code/00") {
				num := strings.TrimPrefix(cwd, "/code/")
				prefix := "/real/a"
				if moved.Load() {
					prefix = "/real/b"
				}
				r := prefix + num
				return repo(r, r, r+"/.git")
			}
			if strings.HasPrefix(cwd, "/wt/") {
				name := strings.TrimPrefix(cwd, "/wt/")
				return repo(cwd, cwd, "/real/"+name+"/.git")
			}
			return repo(cwd, cwd, cwd+"/.git")
		}
		s := newGuidedPgService(t, st, hub)

		grants := make([]map[string]any, 0, cardpolicy.MaxRevokedScopes)
		for i := range cardpolicy.MaxRevokedScopes {
			grants = append(grants, map[string]any{
				"machine_id": "box", "directory": fmt.Sprintf("/code/%02d", i),
				"actions": []string{"merge"}, "conditions": []string{},
				"quote": "Merge", "source": "Main", "reversible": true,
			})
		}
		args, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{"revision": 0, "authorizations": grants},
		})
		res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args,
		})
		if res.IsError || !saw {
			t.Fatalf("approve 64 online grants failed: saw=%v text=%s", saw, toolText(res))
		}
		moved.Store(true)
		var cur assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur)
		for _, g := range cur.Authorizations {
			if w := deleteStandingHTTP(t, s, g.ID); w.Code != http.StatusOK {
				t.Fatalf("DELETE %s = %d %s", g.ID, w.Code, w.Body)
			}
		}
		var after assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &after)
		raw, _ := json.Marshal(after.RevokedScopes)
		if len(after.RevokedScopes) != cardpolicy.MaxRevokedScopes || len(raw) > cardpolicy.MaxRevokedScopesBytes {
			t.Fatalf("64 retargeted grants out of bounds: count=%d (max %d) bytes=%d (max %d)", len(after.RevokedScopes), cardpolicy.MaxRevokedScopes, len(raw), cardpolicy.MaxRevokedScopesBytes)
		}
		for _, blockedDir := range []string{"/wt/a00", "/wt/b63"} {
			r, txt := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Blocked " + blockedDir, "prompt": "Edit", "machine": "box", "cwd": blockedDir})
			if r.IsError || !strings.Contains(txt, "needs the user's Start") {
				t.Fatalf("%s bypassed hold after retargeted revocation: err=%v text=%s", blockedDir, r.IsError, txt)
			}
		}
		rOk, txtOk := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Unrelated", "prompt": "Edit", "machine": "box", "cwd": "/code/unrelated"})
		if rOk.IsError || !strings.Contains(txtOk, "without asking") {
			t.Fatalf("unrelated repo should stay cardless: err=%v text=%s", rOk.IsError, txtOk)
		}
		waitForStart(t, hub, 1)
	})

	t.Run("reapprove_compacted_repo_at_capacity_succeeds", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		pad := strings.Repeat("p", 300)
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			if cwd == "/code/00" {
				r := fmt.Sprintf("/data/%s-00", pad)
				return repo(r, r, r+"/.git")
			}
			return repo(cwd, cwd, cwd+"/.git")
		}
		var compacted []cardpolicy.RevokedScope
		for i := range cardpolicy.MaxRevokedScopes {
			dir := fmt.Sprintf("/code/%02d", i)
			r := fmt.Sprintf("/data/%s-%02d", pad, i)
			id, _ := repo(r+"/sub", r, r+"/.git")
			compacted = cardpolicy.UpdateRevokedScopesWithSnapshots(compacted, []cardpolicy.RevokedScopeInput{cardpolicy.NewRevokedScopeInput("box", dir, nil)}, nil, func(string, string) (proto.RepositoryIdentity, bool) {
				return id, true
			})
		}
		if err := st.PutSetting(t.Context(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
			Revision: 5, Authorizations: []assistant.StandingAuthorization{}, RevokedScopes: compacted,
		}); err != nil {
			t.Fatal(err)
		}
		s := newGuidedPgService(t, st, hub)

		reapproveArgs, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": 5,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/00",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "Reapprove repo 00", "source": "Main", "reversible": true,
				}},
			},
		})
		res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: reapproveArgs,
		})
		if res.IsError || !saw {
			t.Fatalf("re-approving compacted repo 00 at capacity failed: saw=%v text=%s", saw, toolText(res))
		}
		var after assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &after)
		if len(after.Authorizations) != 1 || len(after.RevokedScopes) != cardpolicy.MaxRevokedScopes-1 {
			t.Fatalf("expected 1 active + 63 revoked, got active=%d revoked=%d", len(after.Authorizations), len(after.RevokedScopes))
		}
	})

	t.Run("unshrinkable_overflow_falls_back_to_single_machine_marker", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return repo(cwd, cwd, cwd+"/.git")
		}
		var seeded []cardpolicy.RevokedScope
		for i := range 50 {
			dir := fmt.Sprintf("/code/%02d-%s", i, strings.Repeat("z", 340))
			id, _ := repo(fmt.Sprintf("/r/%02d", i), fmt.Sprintf("/r/%02d", i), fmt.Sprintf("/r/%02d/.git", i))
			sc, _ := cardpolicy.NewRevokedScope("box", dir, &id)
			seeded = append(seeded, sc)
		}
		if err := st.PutSetting(t.Context(), "assistant.standing_authorizations", assistant.StandingAuthorizations{
			Revision: 1,
			Authorizations: []assistant.StandingAuthorization{{
				ID: "sa_trigger", MachineID: "box", Directory: "/code/trigger",
				Actions: []string{"merge"}, Conditions: []string{}, Quote: "q", Source: "Main", Reversible: true,
			}},
			RevokedScopes: seeded,
		}); err != nil {
			t.Fatal(err)
		}
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, "sa_trigger"); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_trigger = %d %s", w.Code, w.Body)
		}
		var after assistant.StandingAuthorizations
		_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &after)
		raw, _ := json.Marshal(after.RevokedScopes)
		if len(after.RevokedScopes) != 1 || len(raw) > cardpolicy.MaxRevokedScopesBytes || !strings.Contains(string(raw), `"machine_fallback":true`) {
			t.Fatalf("expected single machine_fallback marker <= 16 KiB, got count=%d raw=%s", len(after.RevokedScopes), raw)
		}
		rBox, txtBox := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Box unrelated", "prompt": "Edit", "machine": "box", "cwd": "/code/unrelated"})
		if rBox.IsError || !strings.Contains(txtBox, "needs the user's Start") {
			t.Fatalf("machine fallback marker should hold box:/code/unrelated: err=%v text=%s", rBox.IsError, txtBox)
		}
		rBox2, txtBox2 := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Box2 unrelated", "prompt": "Edit", "machine": "box2", "cwd": "/code/unrelated"})
		if rBox2.IsError || !strings.Contains(txtBox2, "without asking") {
			t.Fatalf("machine fallback on box must not affect box2: err=%v text=%s", rBox2.IsError, txtBox2)
		}
		waitForStart(t, hub, 1)
	})
}

// Item 5: Revoking a parent directory must never remove a child's distinct alias revocation (or a child
// repository's linked-worktree block), and explicitly re-approving a repointed alias must preserve the old
// target as identity_only without falsely blocking the new target or overwriting the old target on revoke.
func TestGuidedParentPreservesChildAliasAndRepointedAliasRegrantPostgres(t *testing.T) {
	repo := func(cwd, root, common string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: root, CommonDir: common}, nil
	}

	t.Run("parent_revoke_preserves_distinct_child_alias", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var movedAlias atomic.Bool
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			switch cwd {
			case "/alias/app-sub":
				if movedAlias.Load() {
					return repo("/real/other", "/real/other", "/real/other/.git")
				}
				return repo("/real/app/sub", "/real/app", "/real/app/.git")
			case "/code/app":
				return repo("/real/app", "/real/app", "/real/app/.git")
			default:
				return repo(cwd, cwd, cwd+"/.git")
			}
		}
		seedStandingRow(t, st, 1,
			assistant.StandingAuthorization{ID: "sa_alias", MachineID: "box", Directory: "/alias/app-sub", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Child alias", Source: "Main", Reversible: true},
			assistant.StandingAuthorization{ID: "sa_parent", MachineID: "box", Directory: "/code/app", Actions: []string{"merge"}, Conditions: []string{}, Quote: "Parent", Source: "Main", Reversible: true},
		)
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, "sa_alias"); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_alias = %d %s", w.Code, w.Body)
		}
		if w := deleteStandingHTTP(t, s, "sa_parent"); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_parent = %d %s", w.Code, w.Body)
		}
		movedAlias.Store(true)
		res, text := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Repointed child alias", "prompt": "Edit", "machine": "box", "cwd": "/alias/app-sub"})
		if res.IsError || !strings.Contains(text, "needs the user's Start") {
			t.Fatalf("revoking parent erased distinct child alias revocation: err=%v text=%s", res.IsError, text)
		}
		if len(hub.starts()) != 0 {
			t.Fatalf("expected 0 starts on /alias/app-sub, got %+v", hub.starts())
		}
	})

	t.Run("repointed_alias_regrant_preserves_old_target_without_blocking_new_target", func(t *testing.T) {
		st, _ := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		var moved atomic.Bool
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			switch cwd {
			case "/code/current":
				if moved.Load() {
					return repo("/real/B", "/real/B", "/real/B/.git")
				}
				return repo("/real/A", "/real/A", "/real/A/.git")
			case "/wt/A":
				return repo("/wt/A", "/wt/A", "/real/A/.git")
			default:
				return repo(cwd, cwd, cwd+"/.git")
			}
		}
		seedStandingRow(t, st, 1, assistant.StandingAuthorization{
			ID: "sa_cur", MachineID: "box", Directory: "/code/current",
			Actions: []string{"merge"}, Conditions: []string{}, Quote: "A", Source: "Main", Reversible: true,
		})
		s := newGuidedPgService(t, st, hub)
		if w := deleteStandingHTTP(t, s, "sa_cur"); w.Code != http.StatusOK {
			t.Fatalf("DELETE sa_cur = %d %s", w.Code, w.Body)
		}
		moved.Store(true)
		grantB, _ := json.Marshal(map[string]any{
			"action": "set", "key": "assistant.standing_authorizations",
			"value": map[string]any{
				"revision": 2,
				"authorizations": []map[string]any{{
					"machine_id": "box", "directory": "/code/current",
					"actions": []string{"merge"}, "conditions": []string{},
					"quote": "B", "source": "Main", "reversible": true,
				}},
			},
		})
		res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{
			Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: grantB,
		})
		if res.IsError || !saw {
			t.Fatalf("grant B failed: saw=%v text=%s", saw, toolText(res))
		}
		// Newly granted /code/current -> B must stay cardless, while old target /wt/A remains blocked.
		resB, textB := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Work on B via alias", "prompt": "Edit", "machine": "box", "cwd": "/code/current"})
		if resB.IsError || !strings.Contains(textB, "without asking") {
			t.Fatalf("re-approved /code/current -> B was falsely blocked by old target A: err=%v text=%s", resB.IsError, textB)
		}
		waitForStart(t, hub, 1)
		resA, textA := callTaskPlan(t, s, "chat-1", map[string]any{"title": "Work on old A", "prompt": "Edit", "machine": "box", "cwd": "/wt/A"})
		if resA.IsError || !strings.Contains(textA, "needs the user's Start") {
			t.Fatalf("old target /wt/A bypassed hold after repointed alias regrant: err=%v text=%s", resA.IsError, textA)
		}
	})
}

// Item 6: Approval cards removing an identity_only revoked scope show the physical target path (box:/real/A)
// rather than "box:/code/app (/real/A)" so the card does not imply the re-granted alias is still blocked.
func TestGuidedIdentityOnlyCardLabelShowsPhysicalPathPostgres(t *testing.T) {
	st, _ := openGuidedPgStore(t)
	hub := newGuidedPgHub()
	var moved atomic.Bool
	hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
		if cwd == "/code/app" {
			if moved.Load() {
				return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/B", Root: "/real/B", CommonDir: "/real/B/.git"}, nil
			}
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: "/real/A", Root: "/real/A", CommonDir: "/real/A/.git"}, nil
		}
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	s := newGuidedPgService(t, st, hub)

	// Step 1: Grant /code/app -> A.
	args1, _ := json.Marshal(map[string]any{
		"action": "set", "key": "assistant.standing_authorizations",
		"value": map[string]any{"revision": 0, "authorizations": []map[string]any{{
			"machine_id": "box", "directory": "/code/app", "actions": []string{"merge"}, "conditions": []string{},
			"quote": "A", "source": "Main", "reversible": true,
		}}},
	})
	if res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args1}); res.IsError || !saw {
		t.Fatalf("grant A failed: saw=%v text=%s", saw, toolText(res))
	}

	// Step 2: Repoint /code/app -> B and replace in one edit -> records A as identity_only.
	moved.Store(true)
	args2, _ := json.Marshal(map[string]any{
		"action": "set", "key": "assistant.standing_authorizations",
		"value": map[string]any{"revision": 1, "authorizations": []map[string]any{{
			"machine_id": "box", "directory": "/code/app", "actions": []string{"merge"}, "conditions": []string{"CI green"},
			"quote": "B", "source": "Main", "reversible": true,
		}}},
	})
	if res, _, saw := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args2}); res.IsError || !saw {
		t.Fatalf("same-edit repoint A->B failed: saw=%v text=%s", saw, toolText(res))
	}

	// Step 3: Selectively remove the identity_only entry and inspect the approval card text.
	var cur assistant.StandingAuthorizations
	_, _ = st.Store.Setting(t.Context(), "assistant.standing_authorizations", &cur)
	args3, _ := json.Marshal(map[string]any{
		"action": "set", "key": "assistant.standing_authorizations",
		"value": map[string]any{
			"revision":              cur.Revision,
			"authorizations":        cur.Authorizations,
			"remove_revoked_scopes": []map[string]any{{"machine_id": "box", "directory": "/code/app", "resolved_cwd": "/real/A"}},
		},
	})
	res3, card, saw3 := runToolWithCardAllow(t, s, hub.fleetTestHub, assistant.ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args3})
	if res3.IsError || !saw3 {
		t.Fatalf("remove identity_only scope failed: saw=%v text=%s", saw3, toolText(res3))
	}
	if !strings.Contains(card.Summary, "box:/real/A") || strings.Contains(card.Summary, "box:/code/app (/real/A)") {
		t.Fatalf("identity_only approval card summary should show box:/real/A without alias: %q", card.Summary)
	}
}

func TestGuidedStaleClaimDoesNotMarkLauncherFailingPostgres(t *testing.T) {
	readHealth := func(t *testing.T, database *db.DB, machine, launcher string) (models.LauncherHealth, bool) {
		t.Helper()
		var hs models.HealthStore
		if _, err := database.Setting(t.Context(), models.LaunchersHealthKey, &hs); err != nil {
			t.Fatal(err)
		}
		for _, r := range hs.Records {
			if r.Machine == machine && r.Launcher == launcher {
				return r, true
			}
		}
		return models.LauncherHealth{}, false
	}

	t.Run("refused_stale_claim_keeps_launcher_healthy", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		s := newGuidedPgService(t, st, hub)

		var attempts atomic.Int32
		hub.onSessionStart = func(machine string, params json.RawMessage) (json.RawMessage, error, bool) {
			if attempts.Add(1) == 1 {
				plans, err := database.TaskPlans(t.Context(), "chat-1")
				if err == nil && len(plans) == 1 {
					var tasks []map[string]any
					if json.Unmarshal(plans[0].Tasks, &tasks) == nil && len(tasks) == 1 {
						tasks[0]["todo_id"] = "todo_mutated_concurrently"
						delete(tasks[0], "launch_claim_id")
						rawTasks, _ := json.Marshal(tasks)
						_, _ = database.UpdateTaskPlan(t.Context(), plans[0].ID, "started", "started", rawTasks, time.Now().UTC())
					}
				}
				return nil, &rpc.Error{Code: proto.CodeStartGoalUnsupported, Message: "goal unsupported"}, true
			}
			return nil, nil, false
		}
		var refused, settled atomic.Bool
		st.mu.Lock()
		st.afterClaim = func(changed bool, err error) {
			if attempts.Load() > 0 && !changed && err != nil {
				refused.Store(true)
			}
		}
		st.onPlanRead = func(string) {
			if refused.Load() {
				settled.Store(true)
			}
		}
		st.mu.Unlock()

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Stale claim health test", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
			"launcher": "codex", "done_when": []string{"checks pass"},
		})
		if res.IsError {
			t.Fatalf("task_plan error: %s", text)
		}
		if !pollGuidedUntil(5*time.Second, func() bool {
			return settled.Load()
		}) {
			t.Fatal("timed out waiting for stale claim settlement")
		}
		s.Close()
		if !refused.Load() {
			t.Fatal("stale claim was not refused")
		}
		if rec, ok := readHealth(t, database, "box", "codex"); ok && rec.State == models.HealthFailing {
			t.Fatalf("refused stale claim marked launcher failing: %+v", rec)
		}
	})

	t.Run("genuine_launcher_failure_marks_launcher_failing", func(t *testing.T) {
		st, database := openGuidedPgStore(t)
		hub := newGuidedPgHub()
		hub.gitStatus = func(machine, cwd string) (proto.RepositoryIdentity, error) {
			return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
		}
		hub.onSessionStart = func(machine string, params json.RawMessage) (json.RawMessage, error, bool) {
			return nil, &rpc.Error{Code: proto.CodeLauncherMissing, Message: "command not found: codex"}, true
		}
		s := newGuidedPgService(t, st, hub)

		res, text := callTaskPlan(t, s, "chat-1", map[string]any{
			"title": "Real launcher failure health test", "prompt": "Fix", "machine": "box", "cwd": "/code/app",
			"launcher": "codex", "done_when": []string{"checks pass"},
		})
		if res.IsError {
			t.Fatalf("task_plan error: %s", text)
		}
		if !pollGuidedUntil(5*time.Second, func() bool {
			rec, ok := readHealth(t, database, "box", "codex")
			return ok && rec.State == models.HealthFailing
		}) {
			rec, ok := readHealth(t, database, "box", "codex")
			t.Fatalf("genuine launcher failure did not mark launcher failing: ok=%v rec=%+v", ok, rec)
		}
	})
}

var _ = prompts.MessageSourceText
