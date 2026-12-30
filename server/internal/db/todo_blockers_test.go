package db

import (
	"slices"
	"testing"
	"time"
)

func TestTodoDispatchBlockersLockSet(t *testing.T) {
	d, ctx := open(t), t.Context()
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO todos (id, title) SELECT id, id FROM unnest(ARRAY['owner','root','target','legacy','retired']) AS id;
		INSERT INTO todo_blockers (id, todo_id, kind, target_ref, state, legacy_after) VALUES
			('a', 'owner', 'todo_done', 'target', 'active', false),
			('b', 'owner', 'todo_done', 'legacy', 'active', true),
			('c', 'owner', 'todo_done', 'retired', 'cancelled', false)`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		gate TodoDispatchGate
		free []string
	}{
		{TodoDispatchGate{}, []string{"legacy", "retired", "root"}},
		{TodoDispatchGate{EnforceAfter: true, RequestRoot: "root"}, []string{"retired"}},
		{TodoDispatchGate{RequestRoot: "target"}, []string{"legacy", "retired", "root"}},
	} {
		tx, err := d.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lockTodoDispatch(ctx, tx, "owner", tc.gate); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		// A second connection sees precisely the rows outside the lock set.
		var free []string
		err = d.pool.QueryRow(ctx, `SELECT ARRAY(SELECT id FROM todos ORDER BY id FOR UPDATE SKIP LOCKED)`).Scan(&free)
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if err != nil || !slices.Equal(free, tc.free) {
			t.Fatalf("gate %+v: unlocked %v, want %v, err %v", tc.gate, free, tc.free, err)
		}
	}
}

func TestTodoTopologyMigrationImportsLegacyWaits(t *testing.T) {
	ctx := t.Context()
	url := freshDatabase(t)
	d, _ := tracedDB(t, url)
	d.sets = ManagerSet
	old := buildOf(t, func(version int64) bool { return version < 20261130121000 }, nil)
	if err := d.migrateFrom(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO todos (id, title, after_ids)
		VALUES ('upstream', 'Build', '{}'), ('downstream', 'Publish', '{upstream}'),
		    ('after_only', 'Verify', '{upstream}'), ('reopened', 'Reopened build', '{}');
		UPDATE todos SET reopened_at = now() + interval '1 second' WHERE id = 'reopened';
		INSERT INTO todo_blockers (id, todo_id, kind, target_ref, state, resolved_at, wake_pending, condition_json)
		VALUES ('stage', 'downstream', 'todo_stage', 'upstream', 'active', NULL, false, '{"stage":"review"}'),
		    ('merged', 'downstream', 'external_pr', 'https://github.com/example/app/pull/12', 'resolved', now(), true, '{}'),
		    ('retired', 'downstream', 'merge_train', 'https://github.com/example/app/pull/13', 'resolved', now() + interval '1 minute', true, '{}'),
		    ('reopened-edge', 'after_only', 'todo_done', 'reopened', 'resolved', now(), true, '{}');
		INSERT INTO task_plans (id, conversation, state, tasks) VALUES
		('plan', 'main', 'started', '[{"todo_id":"downstream","queue":{},"blocked_by_pr":["https://github.com/example/app/pull/12","https://github.com/example/app/pull/14"]}]')
	`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	active, err := d.ListActiveTodoBlockers(ctx)
	if err != nil || len(active) != 4 {
		t.Fatalf("active waits = %+v, %v", active, err)
	}
	for _, row := range active {
		if row.ID == "reopened-edge" {
			if row.EdgeEpoch != 2 || row.ObservedAt != nil || row.WakePending {
				t.Fatalf("imported a stale settlement for a reopened upstream: %+v", row)
			}
			continue
		}
		if row.Kind == "todo_done" && (!row.LegacyAfter || row.TargetRef != "upstream") {
			t.Fatalf("After edge was not translated: %+v", row)
		}
	}
	rows, err := d.ListTodoBlockersByTodo(ctx, "downstream")
	if err != nil || len(rows) != 4 {
		t.Fatalf("migrated waits = %+v, %v", rows, err)
	}
	for _, row := range rows {
		switch row.ID {
		case "stage":
			if row.Kind != "todo_done" || row.ConditionJSON != `{"stage":"review"}` {
				t.Fatalf("legacy context was lost: %+v", row)
			}
		case "merged":
			if row.Kind != "pr_merged" || row.State != TodoBlockerStateSatisfied || row.ObservedAt == nil || !row.WakePending {
				t.Fatalf("merged fact was not preserved: %+v", row)
			}
		case "retired":
			if row.State != TodoBlockerStateCancelled || row.WakePending {
				t.Fatalf("legacy merge-train receipt can still wake: %+v", row)
			}
		}
	}
	wakes, err := d.PendingTodoBlockerWakes(ctx)
	if err != nil || len(wakes) != 1 || wakes[0].ID != "merged" {
		t.Fatalf("pending wakes = %+v, %v", wakes, err)
	}
	if err := d.DeleteTodo(ctx, "downstream"); err != nil {
		t.Fatal(err)
	}
	if rows, err := d.ListTodoBlockersByTodo(ctx, "downstream"); err != nil || len(rows) != 0 {
		t.Fatalf("deleted owner retained blockers: %+v, %v", rows, err)
	}
}

func TestTodoBlockerMigrationReactivatesUnavailablePrerequisites(t *testing.T) {
	ctx := t.Context()
	d, _ := tracedDB(t, freshDatabase(t))
	d.sets = ManagerSet
	old := buildOf(t, func(version int64) bool { return version < 20261201185552 }, nil)
	if err := d.migrateFrom(ctx, old); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO todos (id, title, done_at, done_by, start_error) VALUES
		('downstream', 'Publish', NULL, '', ''),
		('cancelled', 'Cancelled', now(), 'cancelled', ''),
		('legacy-cancelled', 'Old cancellation', now(), 'review', ''),
		('failed', 'Failed', now(), '', 'Launcher failed'),
		('done', 'Done', now(), '', '');
		INSERT INTO todo_supervision (todo_id, supervisor, state) VALUES ('legacy-cancelled', 'main', 'cancelled');
		INSERT INTO todo_blockers (id, todo_id, kind, target_ref, state, observed_at, resolved_at, wake_pending)
		SELECT target, 'downstream', 'todo_done', target, 'satisfied', now(), now(), true
		FROM unnest(ARRAY['deleted', 'cancelled', 'legacy-cancelled', 'failed', 'done']) AS target;
	`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListTodoBlockersByTodo(ctx, "downstream")
	if err != nil || len(rows) != 5 {
		t.Fatalf("migrated edges = %+v, %v", rows, err)
	}
	for _, row := range rows {
		if row.ID == "done" {
			if row.State != TodoBlockerStateSatisfied || row.EdgeEpoch != 1 || !row.WakePending {
				t.Fatalf("migration changed a valid completion: %+v", row)
			}
		} else if row.State != TodoBlockerStateActive || row.EdgeEpoch != 2 || row.WakePending ||
			row.ObservedAt != nil || row.ResolvedAt != nil {
			t.Fatalf("migration kept an invalid settlement: %+v", row)
		}
	}
}

func TestTodoBlockerRollbackWriterCompatibility(t *testing.T) {
	ctx := t.Context()
	d, err := Attach(ctx, freshDatabase(t), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title, done_at, done_by, start_error) VALUES
		('upstream', 'Build', $1, '', ''), ('downstream', 'Publish', NULL, '', '')`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_blockers
		(id, todo_id, kind, target_ref, state, created_at, updated_at)
		VALUES ('legacy-todo', 'downstream', 'todo_done', 'upstream', 'active', $1, $1)`, at); err != nil {
		t.Fatal(err)
	}
	// This is the exact completion statement from pre-topology ResolveTodoBlocker.
	oldResolve := func(id string, resolvedAt time.Time) {
		t.Helper()
		if _, err := d.pool.Exec(ctx, `UPDATE todo_blockers
			SET state = 'resolved', updated_at = $2, resolved_at = COALESCE(resolved_at, $2)
			WHERE id = $1 AND state = 'active'`, id, resolvedAt); err != nil {
			t.Fatalf("pre-topology ResolveTodoBlocker(%s): %v", id, err)
		}
	}
	oldResolve("legacy-todo", at.Add(time.Minute))
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_blockers
		(id, todo_id, kind, target_ref, state, created_at, updated_at) VALUES
		('legacy-resolve', 'downstream', 'external_pr', 'https://github.com/example/app/pull/12', 'active', $1, $1),
		('legacy-wake', 'downstream', 'external_pr', 'https://github.com/example/app/pull/13', 'active', $1, $1)`, at); err != nil {
		t.Fatalf("pre-topology external_pr insert: %v", err)
	}
	oldResolve("legacy-resolve", at.Add(2*time.Minute))
	// This is the exact completion statement from pre-topology FinishTodoBlockerWithWake.
	if _, err := d.pool.Exec(ctx, `UPDATE todo_blockers
		SET state = 'resolved', updated_at = $2, resolved_at = $2, wake_pending = true
		WHERE id = $1 AND state = 'active' AND ($3::timestamptz IS NULL OR updated_at = $3)`,
		"legacy-wake", at.Add(2*time.Minute), nil); err != nil {
		t.Fatalf("pre-topology FinishTodoBlockerWithWake: %v", err)
	}

	rows, err := d.ListTodoBlockersByTodo(ctx, "downstream")
	if err != nil || len(rows) != 3 {
		t.Fatalf("new reader rows = %+v, %v", rows, err)
	}
	for _, row := range rows {
		if row.State != TodoBlockerStateSatisfied || row.ObservedAt == nil {
			t.Errorf("legacy resolution was not canonicalized: %+v", row)
		}
		if row.ID != "legacy-todo" && row.Kind != "pr_merged" {
			t.Errorf("legacy PR kind was not canonicalized: %+v", row)
		}
	}
	wakes, err := d.PendingTodoBlockerWakes(ctx)
	if err != nil || len(wakes) != 1 || wakes[0].ID != "legacy-wake" ||
		wakes[0].Kind != "pr_merged" || wakes[0].State != TodoBlockerStateSatisfied {
		t.Fatalf("legacy wake = %+v, %v", wakes, err)
	}
	if err := d.AckTodoBlockerWake(ctx, wakes[0]); err != nil {
		t.Fatal(err)
	}
	var kind, state string
	var wakePending bool
	if err := d.pool.QueryRow(ctx, `SELECT kind, state, wake_pending FROM todo_blockers WHERE id = 'legacy-wake'`).
		Scan(&kind, &state, &wakePending); err != nil {
		t.Fatal(err)
	}
	if kind != "external_pr" || state != "resolved" || wakePending {
		t.Fatalf("compatibility rewrote the old writer's receipt: kind=%q state=%q wake=%t", kind, state, wakePending)
	}

	if _, err := d.pool.Exec(ctx, `UPDATE todos SET done_at = NULL, reopened_at = $1 WHERE id = 'upstream'`,
		at.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	reopened, err := d.ReopenSatisfiedTodoDoneDependents(ctx, "upstream", []string{"downstream"}, at.Add(3*time.Minute))
	if err != nil || len(reopened) != 1 || reopened[0] != "downstream" {
		t.Fatalf("legacy todo_done resolution did not reopen: %v, %v", reopened, err)
	}
	var edgeEpoch int64
	if err := d.pool.QueryRow(ctx, `SELECT edge_epoch FROM todo_blockers WHERE id = 'legacy-todo'`).
		Scan(&edgeEpoch); err != nil {
		t.Fatal(err)
	}
	if edgeEpoch != 2 {
		t.Fatalf("current reopen edge_epoch = %d, want exactly one increment", edgeEpoch)
	}

	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_blockers
		(id, todo_id, kind, target_ref, state, observed_at, resolved_at, wake_pending, created_at, updated_at)
		VALUES ('legacy-upsert', 'downstream', 'manual_wait', 'owner', 'satisfied', $2, $2, true, $1, $2)`,
		at, at.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// This is pre-topology upsertTodoBlocker's write and ON CONFLICT shape.
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_blockers (
		id, todo_id, kind, target_ref, condition_json, state, attempts, created_at, updated_at, resolved_at
	) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	ON CONFLICT (id) DO UPDATE SET
		todo_id = EXCLUDED.todo_id,
		kind = EXCLUDED.kind,
		target_ref = EXCLUDED.target_ref,
		condition_json = EXCLUDED.condition_json,
		state = EXCLUDED.state,
		attempts = EXCLUDED.attempts,
		updated_at = EXCLUDED.updated_at,
		resolved_at = EXCLUDED.resolved_at,
		wake_pending = false`,
		"legacy-upsert", "downstream", "manual_wait", "owner", "{}", "active", 0, at, at.Add(4*time.Minute), nil); err != nil {
		t.Fatalf("pre-topology upsert reactivation: %v", err)
	}
	var observedAt, resolvedAt *time.Time
	if err := d.pool.QueryRow(ctx, `SELECT state, observed_at, resolved_at, wake_pending, edge_epoch FROM todo_blockers
		WHERE id = 'legacy-upsert'`).Scan(&state, &observedAt, &resolvedAt, &wakePending, &edgeEpoch); err != nil {
		t.Fatal(err)
	}
	if state != TodoBlockerStateActive || observedAt != nil || resolvedAt != nil || wakePending || edgeEpoch != 2 {
		t.Fatalf("legacy reactivation retained completion data: state=%q observed=%v resolved=%v wake=%t epoch=%d",
			state, observedAt, resolvedAt, wakePending, edgeEpoch)
	}

	// A pre-reactivation observation belongs to epoch 1. Match the current finish
	// predicate exactly; it must not settle the newly activated epoch 2 edge.
	stale, err := d.pool.Exec(ctx, `UPDATE todo_blockers
		SET state = 'satisfied', updated_at = $2, resolved_at = $2, observed_at = $3, wake_pending = true
		WHERE id = $1 AND state = 'active' AND edge_epoch = $4
		  AND ($3 >= created_at AND (edge_epoch = 1 OR $3 >= updated_at))`,
		"legacy-upsert", at.Add(5*time.Minute), at.Add(2*time.Minute), 1)
	if err != nil {
		t.Fatal(err)
	}
	if stale.RowsAffected() != 0 {
		t.Fatal("stale pre-reactivation observation satisfied the new edge epoch")
	}
	if err := d.pool.QueryRow(ctx, `SELECT state, edge_epoch FROM todo_blockers WHERE id = 'legacy-upsert'`).
		Scan(&state, &edgeEpoch); err != nil {
		t.Fatal(err)
	}
	if state != TodoBlockerStateActive || edgeEpoch != 2 {
		t.Fatalf("stale observation changed the active edge: state=%q epoch=%d", state, edgeEpoch)
	}

	_, err = d.pool.Exec(ctx, `INSERT INTO todo_blockers (id, todo_id, kind, target_ref, state)
		VALUES ('bad-kind', 'downstream', 'unknown', 'target', 'active')`)
	requireStorageCheckViolation(t, err, "todo_blockers_kind_check")
	_, err = d.pool.Exec(ctx, `INSERT INTO todo_blockers (id, todo_id, kind, target_ref, state)
		VALUES ('bad-state', 'downstream', 'todo_done', 'target', 'done')`)
	requireStorageCheckViolation(t, err, "todo_blockers_state_check")
}
