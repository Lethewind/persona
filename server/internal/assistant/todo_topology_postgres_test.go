//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTodoTopologyPostgresReopenWinsQueuedClaim(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	upstream, downstream := e.create("Prepare delivery"), e.create("Publish delivery")
	mustAddTodoBlocker(t, ctx, e.s, downstream.ID, topology.TodoDone, upstream.ID, "")
	done := true
	if _, err := e.s.editTodo(ctx, upstream.ID, db.TodoEdit{Done: &done}); err != nil {
		t.Fatal(err)
	}
	observed, err := e.s.taskTodoReadiness(ctx, downstream, PlanTask{TodoID: downstream.ID})
	if err != nil || !observed.ready() {
		t.Fatalf("initial dispatch should be ready: %+v, %v", observed, err)
	}
	now := time.Now().UTC()
	const planID = "plan-dispatch"
	raw, err := json.Marshal([]PlanTask{{TodoID: downstream.ID, Queue: &TaskQueue{Key: workspaceQueueKey,
		QueuedAt: now, NextAt: now, Workspace: &taskWorkspaceWait{Path: "/work"}}}})
	mustDo(t, err)
	if err := st.CreateTaskPlan(ctx, db.TaskPlanRow{ID: planID, Conversation: "conv1", Tasks: raw,
		State: planStarted, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	plan, err := e.s.loadPlan(ctx, planID)
	mustDo(t, err)
	task := plan.Tasks[0]
	task.planID, task.planIndex = planID, 0

	// A different manager writes the reopen and its new edge epoch but holds the commit.
	writer, err := db.Open(ctx, os.Getenv(dbtest.Env), db.ManagerSet)
	mustDo(t, err)
	defer writer.Close()
	reopenWritten := make(chan struct{})
	commit := make(chan struct{})
	reopenDone := make(chan struct{})
	reopenResult := make(chan error, 1)
	go func() {
		defer close(reopenDone)
		reopenResult <- topology.Transact(ctx, writer, time.Now(), func(w topology.Write) error {
			open := false
			if _, err := w.EditReopening(ctx, upstream.ID, db.TodoEdit{Done: &open}, nil); err != nil {
				return err
			}
			close(reopenWritten)
			select {
			case <-commit:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	defer func() {
		cancel()
		<-reopenDone
	}()
	select {
	case <-reopenWritten:
	case <-ctx.Done():
		t.Fatal("reopen did not reach the commit boundary")
	}

	claimResult := make(chan bool, 1)
	go func() {
		next := *task.Queue
		next.Claimed = true
		claimResult <- e.s.replaceTaskQueue(ctx, task, &next, queueCAS)
	}()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		err := writer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND cardinality(pg_blocking_pids(pid)) > 0)`).Scan(&waiting)
		mustDo(t, err)
		if waiting {
			break
		}
		select {
		case claimed := <-claimResult:
			t.Fatalf("claim bypassed the reopen transaction: claimed=%v", claimed)
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("claim did not reach the database lock")
		}
	}
	close(commit)
	select {
	case claimed := <-claimResult:
		if claimed {
			t.Fatal("stale readiness claimed the queue after reopen")
		}
	case <-ctx.Done():
		t.Fatal("claim did not finish after reopen committed")
	}
	mustDo(t, <-reopenResult)
	plan, err = e.s.loadPlan(ctx, planID)
	if err != nil || plan.Tasks[0].Queue == nil || plan.Tasks[0].Queue.Claimed {
		t.Fatalf("reopen should leave the same start queued: plan=%+v err=%v", plan, err)
	}
}

func requireTopologyConstraint(t *testing.T, err error, name string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != name {
		t.Fatalf("expected constraint %s to refuse the transaction, got %v", name, err)
	}
}

func TestTodoTopologyPostgresSplitRollbackAndRetry(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	source := e.create("Release preparation")
	const pr = "https://github.com/example/sample/pull/10"
	if _, _, err := st.ImportTodoRepositoryLinks(ctx, source.ID, []string{pr}, "explicit"); err != nil {
		t.Fatal(err)
	}
	blocker := mustAddTodoBlocker(t, ctx, e.s, source.ID, todoBlockerKindPRMerged, pr, "{}")
	in := todoSplitRequest{Children: []todoSplitChildInput{
		{Title: "Prepare changes", CopyRepoLinks: true},
		{Title: "Verify changes", AfterIndices: []int{0}, MoveBlockerIDs: []string{blocker.ID}},
	}}

	// The final blocker cancellation fails after creating the children and writing links and blockers.
	allowWrite := rejectTopologyWrite(t, st, "todo_blockers", "split_test_active", "state <> 'cancelled'")
	_, err := e.s.splitTodo(ctx, source.ID, in)
	requireTopologyConstraint(t, err, "split_test_active")
	if rows, err := st.ListTodos(ctx); err != nil || len(rows) != 1 || rows[0].Notes != source.Notes {
		t.Fatalf("failed split wrote to PostgreSQL: rows=%+v err=%v", rows, err)
	}
	e.s.todos.mu.RLock()
	liveCount := len(e.s.todos.todos)
	e.s.todos.mu.RUnlock()
	if live, ok := e.s.todoNow(source.ID); !ok || liveCount != 1 || live.Notes != source.Notes {
		t.Fatalf("failed split published to memory: count=%d source=%+v", liveCount, live)
	}
	if rows, err := st.ListActiveTodoBlockers(ctx); err != nil || len(rows) != 1 || rows[0].ID != blocker.ID {
		t.Fatalf("failed split changed blockers: rows=%+v err=%v", rows, err)
	}

	allowWrite()
	first, err := e.s.splitTodo(ctx, source.ID, in)
	if err != nil || len(first.Children) != 2 || first.MovedBlockers != 1 {
		t.Fatalf("split retry: %+v, %v", first, err)
	}
	reloaded := newServiceOn(t, e.f, st)
	reloaded.id = e.s.id
	retry, err := reloaded.splitTodo(ctx, source.ID, in)
	if err != nil || !reflect.DeepEqual(first, retry) {
		t.Fatalf("split after restart created a different result: first=%+v retry=%+v err=%v", first, retry, err)
	}
	rows, err := st.ListTodos(ctx)
	if err != nil || len(rows) != 3 {
		t.Fatalf("unexpected child count after retry: rows=%+v err=%v", rows, err)
	}
	parent := mustTodoRow(t, ctx, st.DB, source.ID)
	if parent.Notes != source.Notes {
		t.Fatalf("split changed source notes: parent=%+v", parent)
	}
	for _, child := range first.Children {
		row := mustTodoRow(t, ctx, st.DB, child.ID.String())
		if row.SplitFrom != source.ID || row.PartOf != source.ID {
			t.Fatalf("split child lost its provenance: %+v", row)
		}
	}
	links, err := st.TodoRepositories(ctx, first.Children[0].ID.String())
	if err != nil || len(links.Repositories) != 1 || len(links.Repositories[0].Links) != 1 ||
		links.Repositories[0].Links[0].Role != repository.LinkRoleReference {
		t.Fatalf("split did not copy a reference link: %+v, %v", links, err)
	}
	active, err := st.ListActiveTodoBlockers(ctx)
	if err != nil || len(active) != 2 {
		t.Fatalf("split did not commit both child blockers: %+v, %v", active, err)
	}
}

func TestTodoTopologyPostgresMergeRollbackAndRetry(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	source := e.create("Original plan")
	target := e.create("Revised plan")
	child := e.create("First step")
	e.must("PATCH", "/api/v1/todos/"+child.ID, fmt.Sprintf(`{"part_of":%q}`, source.ID))
	const pr = "https://github.com/example/sample/pull/20"
	if _, _, err := st.ImportTodoRepositoryLinks(ctx, source.ID, []string{pr}, "explicit"); err != nil {
		t.Fatal(err)
	}
	mustAddTodoBlocker(t, ctx, e.s, source.ID, todoBlockerKindPRMerged, pr, "{}")
	if inserted, err := st.InsertTodoDecision(ctx, db.TodoDecisionRow{
		ID: "dec_release", TodoID: source.ID, Question: "When to release?", Choice: "Next week",
		Source: db.DecisionAgent, CreatedAt: time.Now().UTC(),
	}); err != nil || !inserted {
		t.Fatalf("create decision: inserted=%t err=%v", inserted, err)
	}

	check := func(wantParent string, merged bool) {
		t.Helper()
		for _, expected := range []struct {
			todo   Todo
			parent string
		}{{source, ""}, {target, ""}, {child, wantParent}} {
			wantClosed := merged && expected.todo.ID == source.ID
			durable := mustTodoRow(t, ctx, st.DB, expected.todo.ID)
			if (durable.DoneAt != nil) != wantClosed || durable.PartOf != expected.parent {
				t.Fatalf("unexpected stored row: row=%+v", durable)
			}
			live, ok := e.s.todoNow(expected.todo.ID)
			if !ok || (live.DoneAt != nil) != wantClosed || live.PartOf != expected.parent || live.Notes != durable.Notes {
				t.Fatalf("stored and live topology differ for %s: live=%+v durable=%+v", expected.todo.ID, live, durable)
			}
			if durable.Notes != expected.todo.Notes {
				t.Fatalf("merge changed notes: %q", durable.Notes)
			}
			if expected.todo.ID == source.ID && merged {
				state, err := st.ReadTodoState(ctx, source.ID)
				if err != nil || state.State.Lifecycle != "closed" || state.State.CloseReason != "merged_into" ||
					durable.MergedInto != target.ID || live.MergedInto != target.ID || len(state.SupervisionReview) != 0 {
					t.Fatalf("merge did not close with structured provenance: %+v, %+v, %v", durable, state, err)
				}
			}
		}
		wantCopies := 0
		wantOwner := source.ID
		if merged {
			wantCopies, wantOwner = 1, target.ID
		}
		if rows, err := st.ListTodoDecisions(ctx, target.ID, false); err != nil || len(rows) != wantCopies {
			t.Fatalf("unexpected target decisions: %+v, %v", rows, err)
		}
		if links, err := st.TodoRepositories(ctx, target.ID); err != nil || len(links.Repositories) != wantCopies {
			t.Fatalf("unexpected target links: %+v, %v", links, err)
		}
		active, err := st.ListActiveTodoBlockers(ctx)
		if err != nil || len(active) != 1 || active[0].TodoID != wantOwner {
			t.Fatalf("unexpected active blockers: %+v, %v", active, err)
		}
	}

	// A concurrent parent edit invalidates the pre-merge graph before the first write.
	in := todoMergeRequest{SourceID: source.ID}
	if _, err := st.EditTodo(ctx, target.ID, db.TodoEdit{PartOf: &source.ID}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	_, err := e.s.mergeTodos(ctx, target.ID, in)
	var conflict topologyConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("merge used a stale graph, err=%v", err)
	}
	root := ""
	if _, err := st.EditTodo(ctx, target.ID, db.TodoEdit{PartOf: &root}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	check(source.ID, false)

	// Refuse the source close after all target writes. PostgreSQL must roll back the whole graph.
	allowWrite := rejectTopologyWrite(t, st, "todos", "merge_test_open", "done_by <> 'cancelled'")
	_, err = e.s.mergeTodos(ctx, target.ID, in)
	requireTopologyConstraint(t, err, "merge_test_open")
	check(source.ID, false)

	allowWrite()
	first, err := e.s.mergeTodos(ctx, target.ID, in)
	if err != nil || !slices.Equal(first.ReparentedChildren, []assistantwire.TaskID{assistantwire.TaskID(child.ID)}) || first.TransferredLinks != 1 || first.TransferredBlockers != 1 {
		t.Fatalf("merge retry failed: %+v, %v", first, err)
	}
	reloaded := newServiceOn(t, e.f, st)
	reloaded.id = e.s.id
	if _, err := reloaded.mergeTodos(ctx, target.ID, in); err != nil {
		t.Fatalf("merge was not safe to replay after restart: %v", err)
	}
	check(target.ID, true)
}

func TestTodoTopologyPostgresReorganizeRollback(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	const leader = "lead0001"
	setSettings(t, e.s, func(v *Settings) { v.Leaders = []string{leader} })
	e.sessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true},
		proto.Session{SessionID: leader, MachineID: "server", Assistant: true})
	first, err := e.s.createTodo(ctx, "Ready to move", "", "conv1", "")
	mustDo(t, err)
	mustDo(t, e.s.superviseTodo(ctx, first.ID, "conv1", nil, 0))
	second := e.create("Refuse this move")
	parent := e.create("Destination")
	allowWrite := rejectTopologyWrite(t, st, "todos", "reorganize_test_direction", "title <> 'Refuse this move' OR direction_id = ''")
	dir := leader
	in := todoReorganizeRequest{IDs: []string{first.ID, second.ID}, PartOf: &parent.ID, DirectionID: &dir, TransferSupervision: true}
	checkLeader := func(want string) {
		t.Helper()
		rows, err := st.ListTodoSupervision(ctx)
		if err != nil || len(rows) != 1 || rows[0].TodoID != first.ID || rows[0].Supervisor != want {
			t.Fatalf("stored supervision: %+v, %v", rows, err)
		}
		cur, ok := e.s.todoNow(first.ID)
		if !ok || cur.Supervision == nil || cur.Supervision.Supervisor != want {
			t.Fatalf("live supervision: %+v", cur.Supervision)
		}
	}
	_, err = e.s.reorganizeTodos(ctx, in)
	requireTopologyConstraint(t, err, "reorganize_test_direction")
	checkLeader("conv1")
	for _, id := range in.IDs {
		live, ok := e.s.todoNow(id)
		if !ok || live.PartOf != "" || live.DirectionID != "" {
			t.Fatalf("failed reorganize published to memory: %+v", live)
		}
		row := mustTodoRow(t, ctx, st.DB, id)
		if row.PartOf != "" || row.DirectionID != "" {
			t.Fatalf("failed reorganize wrote to Postgres: row=%+v", row)
		}
	}
	allowWrite()
	w := reorganizeRequest(e.s, "full", fmt.Sprintf(`{"ids":[%q,%q],"part_of":%q,"direction_id":%q,"transfer_supervision":true}`, first.ID, second.ID, parent.ID, dir))
	if w.Code != http.StatusOK {
		t.Fatalf("reorganize retry: %d %s", w.Code, w.Body.String())
	}
	for _, id := range in.IDs {
		row := mustTodoRow(t, ctx, st.DB, id)
		if row.PartOf != parent.ID || row.DirectionID != dir {
			t.Fatalf("reorganize did not persist: row=%+v", row)
		}
	}
	checkLeader(leader)
}

func TestTodoTopologyPostgresAfterEditUsesCanonicalEdges(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	goal := e.create("Release")
	build := createRequestAndPiece(t, e.s, "", "Build", "", goal.ID, nil)
	publish := createRequestAndPiece(t, e.s, "", "Publish", "", goal.ID, []string{build.ID})
	rows, err := st.ListTodoBlockersByTodo(ctx, publish.ID)
	if err != nil || len(rows) != 1 || !rows[0].LegacyAfter || rows[0].TargetRef != build.ID {
		t.Fatalf("missing canonical After binding: %+v, %v", rows, err)
	}
	before := rows[0]
	repeated := mustAddTodoBlocker(t, ctx, e.s, publish.ID, todoBlockerKindTodoDone, build.ID, "")
	if repeated.ID != before.ID {
		t.Fatalf("explicit and legacy inputs produced different waits: %+v", repeated)
	}
	e.must(http.MethodPatch, "/api/v1/todos/"+publish.ID, `{"after":[]}`)
	stalePlan := PlanTask{TodoID: publish.ID, After: []string{build.ID}}
	if err := e.s.checkTodoStartReadiness(ctx, stalePlan); err != nil {
		t.Fatalf("a stale plan revived an explicitly removed dependency: %v", err)
	}
	e.must(http.MethodPatch, "/api/v1/todos/"+publish.ID, fmt.Sprintf(`{"after":[%q]}`, build.ID))
	rows, err = st.ListTodoBlockersByTodo(ctx, publish.ID)
	if err != nil || len(rows) != 2 || rows[0].State != db.TodoBlockerStateCancelled || rows[0].ID != before.ID ||
		rows[1].State != db.TodoBlockerStateActive || rows[1].ID == before.ID {
		t.Fatalf("editing After reused an old wait: %+v, %v", rows, err)
	}
	setTodosV2Enabled(t, e.s, false)
	durable := mustTodoRow(t, ctx, st.DB, publish.ID)
	if !slices.Equal(durable.After, []string{build.ID}) || !slices.Equal(e.get(publish.ID).After, durable.After) {
		t.Fatalf("v1 After does not match the canonical binding: %+v", durable)
	}
}

func TestTodoTopologyPostgresDirectionCreationTransferAndReparent(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	const first, second = "lead0001", "lead0002"
	setSettings(t, e.s, func(v *Settings) { v.Leaders = []string{first, second} })
	e.sessions("server", proto.Session{SessionID: "conv1", Assistant: true},
		proto.Session{SessionID: first, Assistant: true}, proto.Session{SessionID: second, Assistant: true})
	task, err := e.s.createTodo(ctx, "Prepare the release", "", first, "")
	mustDo(t, err)
	requireDirection := func(want string) {
		t.Helper()
		row := mustTodoRow(t, ctx, st.DB, task.ID)
		if !row.DirectionStored || row.DirectionID != want {
			t.Fatalf("persisted direction = %+v, want %q", row, want)
		}
	}
	requireDirection(first)
	mustDo(t, e.s.superviseTodo(ctx, task.ID, first, nil, 0))
	e.s.supervise.routingMu.Lock()
	_, blocked, err := e.s.transferTaskLocked(ctx, task, second, first)
	e.s.supervise.routingMu.Unlock()
	if err != nil || blocked != "" {
		t.Fatalf("transfer refused: %q, %v", blocked, err)
	}
	requireDirection(second)
	parent, err := e.s.createTodo(ctx, "Legacy view parent", "", first, "")
	mustDo(t, err)
	if _, err := e.s.reorganizeTodos(ctx, todoReorganizeRequest{IDs: []string{task.ID}, PartOf: &parent.ID}); err != nil {
		t.Fatal(err)
	}
	requireDirection(second)
	setTodosV2Enabled(t, e.s, false)
	requireDirection(second)
	e.must(http.MethodPatch, "/api/v1/todos/"+task.ID, `{"direction_id":""}`)
	requireDirection("")
	restarted := newServiceOn(t, e.f, st)
	row, ok, err := restarted.viewedTodo(ctx, task.ID)
	if err != nil || !ok || row.PartOf != parent.ID || row.EffectiveDirectionID != "" {
		t.Fatalf("reloaded explicit unassigned direction was inferred from hierarchy: %v, %v, %+v", ok, err, row)
	}
}

type blockerTodoSnapshot struct {
	freshness  []db.TodoFreshnessSignal
	deliveries []todoruntime.Envelope
	todo       *db.TodoRow
}

func mustTodoRow(t testing.TB, ctx context.Context, database *db.DB, id string) *db.TodoRow {
	t.Helper()
	row, err := database.GetTodo(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func requireBlockerTodoSnapshot(t *testing.T, database *db.DB, todoID string, wantDeliveries int, wantRefs ...string) blockerTodoSnapshot {
	t.Helper()
	got := blockerTodoSnapshot{todo: mustTodoRow(t, t.Context(), database, todoID)}
	if got.todo.DoneAt != nil || got.todo.DoneBy != "" || got.todo.DoneReason != "" {
		t.Fatalf("blocker resolution closed or changed completion for %s: %+v", todoID, got.todo)
	}
	rows, err := database.ListTodoFreshnessSignals(t.Context(), todoID, 20)
	mustDo(t, err)
	got.freshness = rows
	gotRefs := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.TodoID != todoID || row.SourceKind != db.TodoFreshnessSourceBlockerResolved {
			t.Fatalf("unexpected freshness signal for %s: %+v", todoID, row)
		}
		gotRefs = append(gotRefs, row.SourceRef)
	}
	slices.Sort(gotRefs)
	wantRefs = slices.Clone(wantRefs)
	slices.Sort(wantRefs)
	if !slices.Equal(gotRefs, wantRefs) {
		t.Fatalf("blocker freshness refs for %s = %v, want %v", todoID, gotRefs, wantRefs)
	}
	pending, err := todoruntime.NewOutbox(database).Pending(t.Context())
	mustDo(t, err)
	for _, delivery := range pending {
		if delivery.Key().TodoID() == todoID {
			got.deliveries = append(got.deliveries, delivery)
		}
	}
	if len(got.deliveries) != wantDeliveries {
		t.Fatalf("pending deliveries for %s = %d, want %d", todoID, len(got.deliveries), wantDeliveries)
	}
	return got
}

func requireBlockerSnapshotUnchanged(t *testing.T, database *db.DB, todoID string, want blockerTodoSnapshot, wantDeliveries int, wantRefs ...string) {
	t.Helper()
	if got := requireBlockerTodoSnapshot(t, database, todoID, wantDeliveries, wantRefs...); !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate resolution changed the todo snapshot:\n got %+v\nwant %+v", got, want)
	}
}

func blockerFreshnessSignal(t *testing.T, rows []db.TodoFreshnessSignal, sourceRef string) db.TodoFreshnessSignal {
	t.Helper()
	if i := slices.IndexFunc(rows, func(row db.TodoFreshnessSignal) bool { return row.SourceRef == sourceRef }); i >= 0 {
		return rows[i]
	}
	t.Fatalf("missing blocker freshness signal %s in %+v", sourceRef, rows)
	return db.TodoFreshnessSignal{}
}

func TestTodoTopologyPostgresManualWaitConfirmation(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	task := e.create("Confirm the result")
	add := func(target string) string {
		t.Helper()
		body := e.must(http.MethodPost, "/api/v1/todos/"+task.ID+"/blockers",
			fmt.Sprintf(`{"kind":"manual_wait","target_ref":%q}`, target))
		var result addTodoBlockerResponse
		if err := json.Unmarshal(body.Body.Bytes(), &result); err != nil || result.Blocker.ID == "" {
			t.Fatalf("add manual wait: %+v, %v", result, err)
		}
		return string(result.Blocker.ID)
	}
	first, second := add("First confirmation"), add("Second confirmation")
	path := func(blocker string) string {
		return "/api/v1/todos/" + task.ID + "/blockers/" + blocker + "/satisfy"
	}
	before := requireBlockerTodoSnapshot(t, st.DB, task.ID, 0)
	if w := e.doAs("read", http.MethodPost, path(first), ""); w.Code != http.StatusForbidden {
		t.Fatalf("read-only confirmation = %d, want 403", w.Code)
	}
	requireBlockerSnapshotUnchanged(t, st.DB, task.ID, before, 0)

	e.must(http.MethodPost, path(first), "")
	firstState := requireBlockerTodoSnapshot(t, st.DB, task.ID, 0, first)
	e.must(http.MethodPost, path(first), "")
	requireBlockerSnapshotUnchanged(t, st.DB, task.ID, firstState, 0, first)

	e.must(http.MethodPost, path(second), "")
	settledState := requireBlockerTodoSnapshot(t, st.DB, task.ID, 1, first, second)
	if got, want := blockerFreshnessSignal(t, settledState.freshness, first),
		blockerFreshnessSignal(t, firstState.freshness, first); !reflect.DeepEqual(got, want) {
		t.Fatalf("second manual resolution rewrote the first full freshness signal:\n got %+v\nwant %+v", got, want)
	}
	if !settledState.todo.UpdatedAt.Equal(before.todo.UpdatedAt) {
		t.Fatalf("blocker freshness changed the owner update time: before %+v after %+v", before.todo, settledState.todo)
	}
	e.must(http.MethodPost, path(second), "")
	requireBlockerSnapshotUnchanged(t, st.DB, task.ID, settledState, 1, first, second)

	rows, err := st.ListTodoBlockersByTodo(ctx, task.ID)
	if err != nil || len(rows) != 2 {
		t.Fatalf("manual wait confirmation rows = %+v, %v", rows, err)
	}
	for _, row := range rows {
		if row.State != db.TodoBlockerStateSatisfied || row.ObservedAt == nil || row.ObservedAt.Before(row.CreatedAt) || row.EdgeEpoch != 1 {
			t.Fatalf("manual wait confirmation did not settle once: %+v", row)
		}
	}
}

func TestTodoTopologyPostgresPartialResolutionRefreshesWithoutWake(t *testing.T) {
	e, st := topologyPostgres(t)
	ctx := t.Context()
	first, second := e.create("First prerequisite"), e.create("Second prerequisite")
	partial, ready := e.create("Wait for both prerequisites"), e.create("Wait for the first prerequisite")
	bind := func(todoID, upstreamID string) string {
		t.Helper()
		return mustAddTodoBlocker(t, ctx, e.s, todoID, topology.TodoDone, upstreamID, "").ID
	}
	partialFirst := bind(partial.ID, first.ID)
	partialSecond := bind(partial.ID, second.ID)
	readyFirst := bind(ready.ID, first.ID)

	e.must(http.MethodPatch, "/api/v1/todos/"+first.ID, `{"done":true}`)
	partialState := requireBlockerTodoSnapshot(t, st.DB, partial.ID, 0, partialFirst)
	readyState := requireBlockerTodoSnapshot(t, st.DB, ready.ID, 1, readyFirst)
	summary, err := e.s.ReconcileTodoBlockers(ctx, first.ID)
	if err != nil || len(summary.ResolvedIDs) != 0 || len(summary.resolvedTodoIDs) != 0 || len(summary.UnblockedTodoIDs) != 0 {
		t.Fatalf("duplicate first reconciliation = %+v, %v", summary, err)
	}
	requireBlockerSnapshotUnchanged(t, st.DB, partial.ID, partialState, 0, partialFirst)
	requireBlockerSnapshotUnchanged(t, st.DB, ready.ID, readyState, 1, readyFirst)

	e.must(http.MethodPatch, "/api/v1/todos/"+second.ID, `{"done":true}`)
	finalState := requireBlockerTodoSnapshot(t, st.DB, partial.ID, 1, partialFirst, partialSecond)
	if got, want := blockerFreshnessSignal(t, finalState.freshness, partialFirst),
		blockerFreshnessSignal(t, partialState.freshness, partialFirst); !reflect.DeepEqual(got, want) {
		t.Fatalf("second automatic resolution rewrote the first full freshness signal:\n got %+v\nwant %+v", got, want)
	}
	if !finalState.todo.UpdatedAt.Equal(partialState.todo.UpdatedAt) {
		t.Fatalf("partial resolution changed the owner update time: before %+v after %+v", partialState.todo, finalState.todo)
	}
	requireBlockerSnapshotUnchanged(t, st.DB, ready.ID, readyState, 1, readyFirst)
	summary, err = e.s.ReconcileTodoBlockers(ctx, second.ID)
	if err != nil || len(summary.ResolvedIDs) != 0 || len(summary.resolvedTodoIDs) != 0 || len(summary.UnblockedTodoIDs) != 0 {
		t.Fatalf("duplicate second reconciliation = %+v, %v", summary, err)
	}
	requireBlockerSnapshotUnchanged(t, st.DB, partial.ID, finalState, 1, partialFirst, partialSecond)
}

func TestTodoTopologyPostgresCriticalPathIgnoresHierarchy(t *testing.T) {
	e, _ := topologyPostgres(t)
	ctx := t.Context()
	parent := e.create("Release")
	old := createRequestAndPiece(t, e.s, "conv1", "Older decision", "", "", nil)
	step := createRequestAndPiece(t, e.s, "conv1", "Release step", "", parent.ID, nil)
	now := time.Now().UTC()
	e.s.todos.mu.Lock()
	for i, task := range []Todo{old, step} {
		at := now.Add(time.Duration(i-2) * time.Hour)
		e.s.todos.todos[task.ID].Supervision = &Supervision{Supervisor: "conv1", State: reviewNeedsUser,
			UpdatedAt: at, Reviews: []TaskReview{{At: at, Verdict: reviewNeedsUser, Reason: "Choose a release date"}}}
	}
	e.s.todos.mu.Unlock()

	ranks := func() map[string]int {
		t.Helper()
		var list todosList
		w := e.must(http.MethodGet, "/api/v1/todos", "")
		mustDo(t, json.Unmarshal(w.Body.Bytes(), &list))
		ranks := make(map[string]int)
		for _, item := range list.Todos {
			if item.View != nil && item.View.Section == assistantwire.TodoListSectionNeedsYou {
				ranks[item.ID] = item.View.Rank
			}
		}
		if _, ok := ranks[old.ID]; !ok {
			t.Fatalf("missing first decision in Needs you: %+v", ranks)
		}
		if _, ok := ranks[step.ID]; !ok {
			t.Fatalf("missing release decision in Needs you: %+v", ranks)
		}
		return ranks
	}
	if rank := ranks(); rank[old.ID] >= rank[step.ID] {
		t.Fatalf("hierarchy changed decision order: %+v", rank)
	}
	mustAddTodoBlocker(t, ctx, e.s, parent.ID, todoBlockerKindTodoDone, step.ID, "")
	if rank := ranks(); rank[step.ID] >= rank[old.ID] {
		t.Fatalf("an active execution dependency did not change decision order: %+v", rank)
	}
}

// A merge closes its source as it always has (#17755): done at the merge's own time, DoneAt and UpdatedAt the same
// instant, by cancellation, for "merged into <target>"; the same without the database as in its transaction, and as
// the database keeps it after a restart.
func TestTodoMergeClosesTheSourceAsBefore(t *testing.T) {
	check := func(t *testing.T, s *Service, from, to time.Time, targetID, sourceID string) {
		t.Helper()
		got, ok := s.todoNow(sourceID)
		if !ok || got.DoneAt == nil {
			t.Fatalf("the merged source is not closed: %+v (found %t)", got, ok)
		}
		if got.MergedInto != targetID || todoNow(s, targetID).DoneAt != nil {
			t.Fatal("merge lost its live target")
		}
		if got.DoneBy != db.DoneByCancelled || got.DoneReason != "merged into "+targetID {
			t.Fatalf("source closed by %q for %q, want %q for %q", got.DoneBy, got.DoneReason, db.DoneByCancelled,
				"merged into "+targetID)
		}
		if !got.UpdatedAt.Equal(*got.DoneAt) || got.DoneAt.Before(from) || got.DoneAt.After(to) {
			t.Fatalf("source done at %v, updated at %v: want one instant within the merge [%v, %v]", *got.DoneAt,
				got.UpdatedAt, from, to)
		}
	}
	merge := func(t *testing.T, s *Service, targetID, sourceID string) (time.Time, time.Time) {
		t.Helper()
		from := time.Now().UTC().Truncate(time.Millisecond)
		if _, err := s.mergeTodos(context.Background(), targetID, todoMergeRequest{SourceID: sourceID}); err != nil {
			t.Fatalf("mergeTodos: %v", err)
		}
		return from, time.Now().UTC()
	}

	t.Run("memory", func(t *testing.T) {
		s, _ := newTopologyTestEnv(t, true)
		ctx := context.Background()
		target, err := s.createPlainTodo(ctx, "Primary goal", "", db.TodoEdit{}, nil)
		mustDo(t, err)
		source, err := s.createPlainTodo(ctx, "Duplicate goal", "", db.TodoEdit{}, nil)
		mustDo(t, err)
		from, to := merge(t, s, target.ID, source.ID)
		check(t, s, from, to, target.ID, source.ID)
	})

	t.Run("postgres", func(t *testing.T) {
		e, st := topologyPostgres(t)
		target := e.create("Primary goal")
		source := e.create("Duplicate goal")
		from, to := merge(t, e.s, target.ID, source.ID)
		check(t, e.s, from, to, target.ID, source.ID)
		reloaded := newServiceOn(t, e.f, st)
		mustDo(t, reloaded.ensureTodosLoaded(context.Background()))
		check(t, reloaded, from, to, target.ID, source.ID)
	})
}

func TestMatterWatchPostgres(t *testing.T) {
	e, st := topologyPostgres(t)
	s, ctx, now := e.s, t.Context(), time.Now().UTC()
	setSettings(t, s, func(v *Settings) { v.Main = ""; v.MachineID = "server"; v.AutoSupervisionMode = supervisionModeAll })
	s.supervise.mu.Lock()
	s.supervise.stopped = true // inspect the durable queue before the timer can drain it
	s.supervise.mu.Unlock()
	root := createRequestAndPiece(t, s, "lead", "Work", "", "", nil)
	_, _, err := s.updateSupervision(ctx, root.ID, func(v *Supervision) bool { v.Supervisor = "lead"; return true })
	mustDo(t, err)
	check := func(at time.Time, want string, lists machineSessions) {
		t.Helper()
		putTodo(s, root)
		s.sweepMatters(ctx, at, lists)
		if got, _, err := st.MatterContract(ctx, root.ID); err != nil || got != want {
			t.Fatalf("want %s, got %q %v for %+v", want, got, err, root.Supervision)
		}
	}
	old := now.Add(-time.Hour)
	for _, v := range []*Supervision{
		{State: reviewPending, PendingSince: &now},
		{State: "", AutoReview: &AutoReview{State: autoRunning}},
		{State: reviewRework, UpdatedAt: old, AutoReview: &AutoReview{State: autoRunning}},
		{State: reviewRework, UpdatedAt: now},
		{Waits: &OwnerWait{At: now}},
		{Waits: &OwnerWait{InteractionID: "ask", At: old}},
	} {
		v.Supervisor, root.Supervision = "lead", v
		check(now, "ok", nil)
	}
	root.Supervision = &Supervision{Supervisor: "lead", State: reviewParked, Reviews: []TaskReview{{Verdict: reviewParked, WaitingOn: parkCoveredBy}}}
	cover := Todo{ID: "cover", Agents: []TodoAgent{{MachineID: "server", SessionID: "new"}}}
	root.CoveredBy = cover.ID
	putTodo(s, cover)
	check(now, "ok", nil)
	cover.DoneAt = &now
	putTodo(s, cover)
	failSupervisionIf(t, s.matterReviewActive(root, now), "closed coverage")
	root.Supervision = &Supervision{Supervisor: "lead", State: reviewRework, UpdatedAt: old}
	root.Agents = cover.Agents
	check(now, "ok", machineSessions{"server": {list: []proto.Session{{MachineID: "server", SessionID: "new", Starting: true}}}})
	check(now, "ok", machineSessions{"server": {err: context.DeadlineExceeded}})
	e.f.mu.Lock()
	e.f.sessionsFail["box"] = 100
	e.f.mu.Unlock()
	root.Agents = []TodoAgent{{MachineID: "box", SessionID: "new"}}
	cache := machineSessions{}
	check(now, "ok", cache)
	failSupervisionIf(t, len(cache) != 0, "short read leaked into shared cache")
	root.Agents = nil
	check(now, "violation", nil)
	pending := func(to string) superviseSignal {
		t.Helper()
		for _, g := range storedSupervisePending(t, s) {
			if g.matterWake() && g.To == to {
				return g
			}
		}
		t.Fatalf("no wake for %s", to)
		return superviseSignal{}
	}
	g := pending("lead")
	entry, ok := s.digestEntry(ctx, g, "")
	if !ok || entry.ID != root.ID {
		t.Fatal(entry, g)
	}
	s.supervise.dedupMu.Lock()
	for i, want := range []int{1, 0} {
		out, _, _, err := s.reserveSupervision(ctx, []prompts.SuperviseEntry{entry}, []superviseSignal{g}, now.Add(time.Duration(i)*time.Hour))
		if err != nil || len(out) != want {
			t.Error(out, err)
		}
		s.ackSupervisionDedupLocked(ctx, []superviseSignal{g})
	}
	s.supervise.dedupMu.Unlock()
	setSettings(t, s, func(v *Settings) { v.Main = "main" })
	check(now.Add(29*time.Minute), "violation", nil)
	check(now.Add(30*time.Minute), "escalated", nil)
	main := pending("main")
	if entry, ok := s.digestEntry(ctx, main, ""); !ok || entry.ID != "" || main.Todo != "" || strings.Contains(entry.Title, root.ID) {
		t.Fatal(entry, main)
	}
	if _, ok := s.digestEntry(ctx, g, ""); ok {
		t.Fatal("old incident still deliverable")
	}
	root.Supervision = &Supervision{Supervisor: "lead", State: reviewPending, PendingSince: &old}
	check(now.Add(31*time.Minute), "escalated", nil)
	root.Supervision = &Supervision{Supervisor: "lead", Waits: &OwnerWait{InteractionID: "ask", CardlessToldAt: &now}}
	check(now.Add(32*time.Minute), "escalated", nil)
	root.Supervision = &Supervision{Supervisor: "lead", Waits: &OwnerWait{InteractionID: "ask"}}
	check(now.Add(33*time.Minute), "ok", nil)
	if _, ok := s.digestEntry(ctx, main, ""); ok {
		t.Fatal("recovered escalation still deliverable")
	}
	root.Supervision = &Supervision{Supervisor: "lead", Waits: &OwnerWait{At: old}}
	check(now.Add(34*time.Minute), "violation", nil)
}

func TestMatterAcceptancePostgres(t *testing.T) {
	e, st := topologyPostgres(t)
	s, ctx := e.s, t.Context()
	root := createRequestAndPiece(t, s, "lead", "Work", "", "", nil)
	step := createRequestAndPiece(t, s, "lead", "Step", "", root.ID, nil)
	accept := func() error { return s.acceptMatterStep(ctx, step, acceptanceGapDisposition{}, false, false) }
	if accept() == nil {
		t.Fatal("missing continuation")
	}
	var id string
	mustDo(t, st.QueryRow(ctx, `INSERT INTO supervised_jobs(id,supervisor_id,todo_id,title,probe_kind,probe_target,dedup_key,observed_state)
 VALUES ('job','lead',$1,'Sync','builtin','target','key','running') RETURNING id`, root.ID).Scan(&id))
	mustDo(t, accept())
	if err := st.QueryRow(ctx, "UPDATE supervised_jobs SET shadow=true WHERE id=$1 RETURNING id", id).Scan(&id); err != nil || accept() == nil {
		t.Fatal("shadow job", err)
	}
}

func TestMatterContextPostgres(t *testing.T) {
	e, st := topologyPostgres(t)
	s, ctx := e.s, t.Context()
	setSettings(t, s, func(v *Settings) {
		v.Main = "main"
		v.MachineID = "server"
		v.OrchestrationPolicy, v.PromptDirect = orchestrationAutonomous, ptr(true)
		v.AutoSupervisionMode = supervisionModeAll
	})
	e.f.setSessions("server", proto.Session{SessionID: "main", MachineID: "server", Assistant: true}, proto.Session{SessionID: "lead", MachineID: "server", Assistant: true, Space: "space-alpha"})
	s.originSet(ctx, "server", "lead", OriginUser, "", "")
	mustDo(t, st.InsertTrack(ctx, db.Track{Slug: "space-alpha", Title: "Alpha", Kind: trackKindSpace, Template: trackTemplateSpace}))
	mustDo(t, st.NoteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: "server", SessionID: "lead", Space: "space-alpha"}}))
	mustDo(t, s.supervisors(ctx).SetSpaceSupervisor(ctx, "space-alpha", "lead", nil))
	var id string
	mustDo(t, st.QueryRow(ctx, `INSERT INTO supervised_jobs(id,supervisor_id,title,probe_kind,probe_target,dedup_key,observed_state,alert_state,reason_code)
 VALUES ('job','lead','RestrictedTitle','builtin','target','key','failed','failed','RestrictedReason') RETURNING id`).Scan(&id))
	s.takeSnapshot(make(chan struct{}))
	render := func() string { return s.Context(ctx, ContextParams{MachineID: "server", SessionID: "main"}).Text }
	if text := render(); !strings.Contains(text, "RestrictedTitle") {
		t.Fatal(text)
	}
	mustDo(t, st.QueryRow(ctx, `UPDATE assistant_tracks SET config_override='{"space_privacy":true}' WHERE slug='space-alpha' RETURNING slug`).Scan(&id))
	s.tracksChanged()
	if text := render(); strings.Contains(text, "RestrictedTitle") || strings.Contains(text, "RestrictedReason") || !strings.Contains(text, "alerts=1") {
		t.Fatal(text)
	}
}

func TestTodoTopologyPostgresColdDependencies(t *testing.T) {
	t.Setenv("PERSONA_TEST_DB_MAX_CONNS", "1")
	e, st := topologyPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	source, target := e.create("Group"), e.create("Destination")
	old := time.Now().UTC().Add(-8 * 24 * time.Hour)
	cold := db.TodoRow{
		ID: "todo_history", Title: "Previously finished", Notes: "original body",
		CreatedAt: old, UpdatedAt: old, DoneAt: &old, PartOf: source.ID,
	}
	seedTodos(t, st.DB, cold)
	reloadTodos(t, e.s)
	if header := todoNow(e.s, cold.ID); header.Notes != "" || header.DoneAt == nil {
		t.Fatal("expected a cold dependency")
	}
	now := time.Now().UTC()
	_, err := e.s.insertTaskTodo(ctx, db.TodoRow{
		ID: "todo_next", Title: "Next step", CreatedAt: now, UpdatedAt: now,
		After: []string{cold.ID}, PartOf: source.ID,
	}, nil, nil)
	mustDo(t, err)
	_, err = e.s.splitTodo(ctx, source.ID, todoSplitRequest{Children: []todoSplitChildInput{
		{Title: "Verify", After: []string{cold.ID}}, {Title: "Publish"},
	}})
	mustDo(t, err)
	_, err = e.s.mergeTodos(ctx, target.ID, todoMergeRequest{SourceID: source.ID})
	mustDo(t, err)
	if got := mustTodoRow(t, ctx, st.DB, cold.ID); got.PartOf != target.ID || got.Notes != cold.Notes {
		t.Fatalf("merged child = %+v", got)
	}
	reloadTodos(t, e.s)
	_, err = e.s.reorganizeTodos(ctx, todoReorganizeRequest{IDs: []string{cold.ID}, PartOf: new(string)})
	mustDo(t, err)
	if got := mustTodoRow(t, ctx, st.DB, cold.ID); got.PartOf != "" || got.Notes != cold.Notes {
		t.Fatalf("detached child = %+v", got)
	}
}
