package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// Plans and conversation feed items for tasks dispatched from an assistant conversation (docs/assistant/unified-entry.md).

var ErrTaskPlanNotFound = errors.New("task plan not found")

// TaskPlanRow is a plan the assistant handed the user: Tasks is the JSON list the hub reads (hub.PlanTask).
type TaskPlanRow struct {
	ID           string          `json:"id"`
	Conversation string          `json:"conversation"`
	Tasks        json.RawMessage `json:"tasks"`
	State        string          `json:"state"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

// FeedRow is one item the hub inserted into an assistant conversation.
type FeedRow struct {
	ID           string          `json:"id"`
	Conversation string          `json:"conversation"`
	At           time.Time       `json:"at"`
	Kind         string          `json:"kind"`
	Ref          string          `json:"ref"`
	Body         json.RawMessage `json:"body"`
}

func (d *DB) CreateTaskPlan(ctx context.Context, p TaskPlanRow) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO task_plans (id, conversation, tasks, state, created_at, updated_at, has_queue)
		VALUES ($1, $2, $3, $4, $5, $6, COALESCE(jsonb_path_exists($3::jsonb, '$[*].queue ? (@.type() == "object")'), false))`,
		p.ID, p.Conversation, []byte(p.Tasks), p.State, p.CreatedAt, p.UpdatedAt)
	return err
}

func (d *DB) TaskPlan(ctx context.Context, id string) (*TaskPlanRow, error) {
	var p TaskPlanRow
	var tasks []byte
	err := d.pool.QueryRow(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans WHERE id = $1`, id).
		Scan(&p.ID, &p.Conversation, &tasks, &p.State, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTaskPlanNotFound
	}
	if err != nil {
		return nil, err
	}
	p.Tasks = tasks
	return &p, nil
}

// TaskPlansByID reads the plans with ids in one query (a feed names many), in no particular order: an id with no plan
// is left out, a repeated one read once. No ids: none, without asking.
func (d *DB) TaskPlansByID(ctx context.Context, ids []string) ([]TaskPlanRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlans lists a conversation's plans, oldest first.
func (d *DB) TaskPlans(ctx context.Context, conversation string) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE conversation = $1 ORDER BY created_at`, conversation)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

const recentlyDecidedTaskPlansSQL = `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE conversation = $1 AND state IN ('started', 'dismissed') AND updated_at >= $2 ORDER BY created_at`

// RecentlyDecidedTaskPlans lists a conversation's plans started or dismissed and last changed at since or later, oldest
// first, without fetching the task payloads of its older ones.
func (d *DB) RecentlyDecidedTaskPlans(ctx context.Context, conversation string, since time.Time) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, recentlyDecidedTaskPlansSQL, conversation, since)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

const hasOpenTaskPlanSQL = `SELECT EXISTS(SELECT 1 FROM task_plans WHERE conversation = $1 AND state = 'open')`

// HasOpenTaskPlan checks for a pending decision without fetching any task payloads.
func (d *DB) HasOpenTaskPlan(ctx context.Context, conversation string) (bool, error) {
	var found bool
	err := d.pool.QueryRow(ctx, hasOpenTaskPlanSQL, conversation).Scan(&found)
	return found, err
}

// OpenTaskPlansForConversation lists only undecided plans, oldest first.
func (d *DB) OpenTaskPlansForConversation(ctx context.Context, conversation string) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE conversation = $1 AND state = 'open' ORDER BY created_at`, conversation)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

const startedQueuedTaskPlansSQL = `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE conversation = $1 AND state = 'started' AND has_queue IS NOT FALSE
		AND COALESCE(has_queue, jsonb_path_exists(tasks, '$[*].queue ? (@.type() == "object")'))
		ORDER BY created_at`

// StartedQueuedTaskPlans lists started plans that can occupy queue slots. Match the
// partial index and inspect JSON only for older writers that left has_queue NULL.
func (d *DB) StartedQueuedTaskPlans(ctx context.Context, conversation string) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, startedQueuedTaskPlansSQL, conversation)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// OpenTaskPlans reads this manager's plans still waiting for the owner, across conversations.
func (d *DB) OpenTaskPlans(ctx context.Context) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
 WHERE state = 'open' ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// PendingTaskPlans also returns partially admitted batches. They keep the
// started state for existing agents and never enter automatic release again.
func (d *DB) PendingTaskPlans(ctx context.Context) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
 WHERE state = 'open' OR (state = 'started' AND tasks @> '[{"permission_deferred":true}]'::jsonb) ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlansForAutomaticRelease finds the conversation's undecided plans and failures before a to-do was created.
func (d *DB) TaskPlansForAutomaticRelease(ctx context.Context, conversation string) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE conversation = $1 AND (state = 'open' OR (state = 'started' AND tasks @> '[{"automatic_start_failed":true}]'::jsonb))`, conversation)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlansMadeSince lists the plans made at or after since that were started or dismissed, oldest first: what the
// owner did with the plan cards lately, counted when a standing rule is suggested (assistant/rule_suggest.go, #4929).
func (d *DB) TaskPlansMadeSince(ctx context.Context, since time.Time) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE created_at >= $1 AND state IN ('started', 'dismissed') ORDER BY created_at, id`, since)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlansMadeSinceWindow reads the newest limit plans whose creation or update is inside the activity window,
// returned oldest first. The inner query bounds JSON row reads before the assistant decodes its execution history.
func (d *DB) TaskPlansMadeSinceWindow(ctx context.Context, since time.Time, limit int) ([]TaskPlanRow, error) {
	if limit <= 0 {
		return d.TaskPlansMadeSince(ctx, since)
	}
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM (
		SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE state IN ('started', 'dismissed') AND (created_at >= $1 OR updated_at >= $1)
		ORDER BY GREATEST(created_at, updated_at) DESC, id DESC LIMIT $2
	) recent ORDER BY GREATEST(created_at, updated_at), id`, since, limit)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// StartedTaskPlansForTodo reads every started plan with this exact execution binding, including ambiguous matches.
func (d *DB) StartedTaskPlansForTodo(ctx context.Context, todoID string) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE state = 'started' AND tasks @> jsonb_build_array(jsonb_build_object('todo_id', $1::text))`, todoID)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// StartedTaskPlansForTodos reads every started plan with an exact execution binding for any of todoIDs, including
// ambiguous matches. A plan is returned once even when several of its tasks match. No ids: none, without asking.
func (d *DB) StartedTaskPlansForTodos(ctx context.Context, todoIDs []string) ([]TaskPlanRow, error) {
	if len(todoIDs) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans p
		WHERE p.state = 'started' AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(
				CASE WHEN jsonb_typeof(p.tasks) = 'array' THEN p.tasks ELSE '[]'::jsonb END
			) task
			WHERE task->>'todo_id' = ANY($1)
		)`, todoIDs)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlansQueued lists recently updated started or dismissed plans, plus every plan with a serialized queue, oldest
// update first. Queueing or retrying refreshes updated_at, but the durable record must also survive a longer hub outage.
// Rule suggestions keep TaskPlansMadeSince's creation-time semantics instead.
func (d *DB) TaskPlansQueued(ctx context.Context, since time.Time) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE state IN ('started', 'dismissed')
		AND (updated_at >= $1 OR (has_queue IS NOT FALSE AND (has_queue IS TRUE OR jsonb_path_exists(tasks, '$[*].queue ? (@.type() == "object")'))))
		ORDER BY updated_at, id`, since)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlansQueuedForTodo reads the started plans with a queue for this exact execution binding.
func (d *DB) TaskPlansQueuedForTodo(ctx context.Context, todoID string) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans
		WHERE state = 'started' AND has_queue IS NOT FALSE
		AND tasks @> jsonb_build_array(jsonb_build_object('todo_id', $1::text))
		AND jsonb_path_exists(tasks, '$[*] ? (@.todo_id == $id && @.queue.type() == "object")',
			jsonb_build_object('id', $1::text))`, todoID)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlansQueuedForTodos reads the started plans with a serialized queue for any of these exact execution bindings.
// A plan is returned once even when several of its tasks match; the caller applies the same one-plan ambiguity rule
// as TaskPlansQueuedForTodo. No ids: none, without asking.
func (d *DB) TaskPlansQueuedForTodos(ctx context.Context, todoIDs []string) ([]TaskPlanRow, error) {
	if len(todoIDs) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans p
		WHERE p.state = 'started' AND p.has_queue IS NOT FALSE
		AND p.tasks @> '[{"queue": {}}]'::jsonb AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(
				CASE WHEN jsonb_typeof(p.tasks) = 'array' THEN p.tasks ELSE '[]'::jsonb END
			) task
			WHERE task->>'todo_id' = ANY($1) AND jsonb_typeof(task->'queue') = 'object'
		) ORDER BY p.updated_at, p.id`, todoIDs)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

// TaskPlansWithOpenWriteScopes reads started plans that declare a scope for an open to-do.
func (d *DB) TaskPlansWithOpenWriteScopes(ctx context.Context) ([]TaskPlanRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans p
		WHERE p.state = 'started' AND p.tasks @> '[{"write_scope": {}}]'::jsonb AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(
				CASE WHEN jsonb_typeof(p.tasks) = 'array' THEN p.tasks ELSE '[]'::jsonb END
			) task
			JOIN todos t ON t.id = task->>'todo_id'
			WHERE t.done_at IS NULL AND jsonb_typeof(task->'write_scope') = 'object'
		)`)
	if err != nil {
		return nil, err
	}
	return scanTaskPlans(rows)
}

func scanTaskPlans(rows pgx.Rows) ([]TaskPlanRow, error) {
	defer rows.Close()
	var out []TaskPlanRow
	for rows.Next() {
		var p TaskPlanRow
		var tasks []byte
		if err := rows.Scan(&p.ID, &p.Conversation, &tasks, &p.State, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.Tasks = tasks
		out = append(out, p)
	}
	return out, rows.Err()
}

// UpdateTaskPlan moves a plan from state from to state to with its (edited) tasks; false when it was not in from
// (someone else started or dismissed it first).
func (d *DB) UpdateTaskPlan(ctx context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE task_plans SET state = $3, tasks = $4, updated_at = $5,
		has_queue = COALESCE(jsonb_path_exists($4::jsonb, '$[*].queue ? (@.type() == "object")'), false)
		WHERE id = $1 AND state = $2`,
		id, from, to, []byte(tasks), at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// UpdateTaskPlanIfUnchanged also checks the observed version when an automatic retry replaces a settled failure.
func (d *DB) UpdateTaskPlanIfUnchanged(ctx context.Context, id, from, to string, tasks json.RawMessage, at, previous time.Time) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE task_plans SET state = $3, tasks = $4, updated_at = $5,
		has_queue = COALESCE(jsonb_path_exists($4::jsonb, '$[*].queue ? (@.type() == "object")'), false)
		WHERE id = $1 AND state = $2 AND updated_at = $6`, id, from, to, []byte(tasks), at, previous)
	return tag.RowsAffected() == 1, err
}

// UpdateTaskPlanWithSettingRevision moves a plan atomically only while the named JSONB setting's
// revision equals expectedRev (0 matches an absent row or unset revision). Taking the shared
// setting-key advisory lock and FOR SHARE serializes admission with concurrent CompareSetting writers
// even when the setting row does not exist yet; rechecking after the UPDATE also guards against
// uncoordinated inserts while waiting on the task_plans row lock.
func (d *DB) UpdateTaskPlanWithSettingRevision(ctx context.Context, id, from, to string, tasks json.RawMessage, at time.Time, previous *time.Time, settingKey string, expectedRev int64) (bool, error) {
	var moved bool
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := checkSettingRevisionTx(ctx, tx, d.settingsTable(), settingKey, expectedRev); err != nil {
			return err
		}
		var rows int64
		if previous == nil {
			tag, err := tx.Exec(ctx, `UPDATE task_plans SET state = $3, tasks = $4, updated_at = $5,
				has_queue = COALESCE(jsonb_path_exists($4::jsonb, '$[*].queue ? (@.type() == "object")'), false)
				WHERE id = $1 AND state = $2
				AND COALESCE((SELECT (value->>'revision')::bigint FROM `+d.settingsTable()+` WHERE key = $6), 0) = $7`,
				id, from, to, []byte(tasks), at, settingKey, expectedRev)
			if err != nil {
				return err
			}
			rows = tag.RowsAffected()
		} else {
			tag, err := tx.Exec(ctx, `UPDATE task_plans SET state = $3, tasks = $4, updated_at = $5,
				has_queue = COALESCE(jsonb_path_exists($4::jsonb, '$[*].queue ? (@.type() == "object")'), false)
				WHERE id = $1 AND state = $2 AND updated_at = $6
				AND COALESCE((SELECT (value->>'revision')::bigint FROM `+d.settingsTable()+` WHERE key = $7), 0) = $8`,
				id, from, to, []byte(tasks), at, *previous, settingKey, expectedRev)
			if err != nil {
				return err
			}
			rows = tag.RowsAffected()
		}
		if err := checkSettingRevisionTx(ctx, tx, d.settingsTable(), settingKey, expectedRev); err != nil {
			return err
		}
		if rows == 0 {
			return nil
		}
		moved = true
		return nil
	})
	return moved, err
}

func checkSettingRevisionTx(ctx context.Context, tx pgx.Tx, table, key string, expectedRev int64) error {
	if err := lockSettingKeyTx(ctx, tx, key, false); err != nil {
		return err
	}
	var curRev int64
	err := tx.QueryRow(ctx, `SELECT COALESCE((value->>'revision')::bigint, 0) FROM `+table+` WHERE key = $1 FOR SHARE`, key).Scan(&curRev)
	if errors.Is(err, pgx.ErrNoRows) {
		curRev = 0
	} else if err != nil {
		return err
	}
	if curRev != expectedRev {
		return ErrSettingRevisionConflict
	}
	return nil
}

// EditStartedPlanTaskWithSettingRevision applies edit under the plan row lock while atomically
// verifying the named JSONB setting's revision still equals expectedRev.
func (d *DB) EditStartedPlanTaskWithSettingRevision(ctx context.Context, id string, index int, settingKey string, expectedRev int64, edit func(json.RawMessage) (json.RawMessage, error)) (*TaskPlanRow, bool, error) {
	var row TaskPlanRow
	var changed bool
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := checkSettingRevisionTx(ctx, tx, d.settingsTable(), settingKey, expectedRev); err != nil {
			return err
		}
		var task json.RawMessage
		err := tx.QueryRow(ctx, `SELECT state, tasks->$2::integer FROM task_plans WHERE id = $1 FOR UPDATE`, id, index).Scan(&row.State, &task)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskPlanNotFound
		}
		if err != nil || row.State != "started" || index < 0 || task == nil {
			return err
		}
		next, err := edit(task)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `UPDATE task_plans SET tasks = jsonb_set(tasks, ARRAY[$2::integer::text], $3::jsonb),
			has_queue = COALESCE(jsonb_path_exists(jsonb_set(tasks, ARRAY[$2::integer::text], $3::jsonb), '$[*].queue ? (@.type() == "object")'), false),
			updated_at = clock_timestamp()
			WHERE id = $1 AND (tasks->$2::integer) IS DISTINCT FROM $3::jsonb
			AND COALESCE((SELECT (value->>'revision')::bigint FROM `+d.settingsTable()+` WHERE key = $4), 0) = $5
			RETURNING id, conversation, tasks, state, created_at, updated_at`, id, index, next, settingKey, expectedRev).
			Scan(&row.ID, &row.Conversation, &row.Tasks, &row.State, &row.CreatedAt, &row.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			if cerr := checkSettingRevisionTx(ctx, tx, d.settingsTable(), settingKey, expectedRev); cerr != nil {
				return cerr
			}
			return tx.QueryRow(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans WHERE id = $1`, id).
				Scan(&row.ID, &row.Conversation, &row.Tasks, &row.State, &row.CreatedAt, &row.UpdatedAt)
		}
		if err != nil {
			return err
		}
		if cerr := checkSettingRevisionTx(ctx, tx, d.settingsTable(), settingKey, expectedRev); cerr != nil {
			return cerr
		}
		changed = true
		return nil
	})
	if err != nil || row.ID == "" {
		return nil, false, err
	}
	return &row, changed, nil
}

// EditStartedPlanTask applies edit under the database row lock, serializing with queue claims.
// It returns the current plan and whether it changed. A non-started plan or missing task returns no row.
func (d *DB) EditStartedPlanTask(ctx context.Context, id string, index int, edit func(json.RawMessage) (json.RawMessage, error)) (*TaskPlanRow, bool, error) {
	var row TaskPlanRow
	var changed bool
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var task json.RawMessage
		err := tx.QueryRow(ctx, `SELECT state, tasks->$2::integer FROM task_plans WHERE id = $1 FOR UPDATE`, id, index).Scan(&row.State, &task)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTaskPlanNotFound
		}
		if err != nil || row.State != "started" || index < 0 || task == nil {
			return err
		}
		next, err := edit(task)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `UPDATE task_plans SET tasks = jsonb_set(tasks, ARRAY[$2::integer::text], $3::jsonb),
			has_queue = COALESCE(jsonb_path_exists(jsonb_set(tasks, ARRAY[$2::integer::text], $3::jsonb), '$[*].queue ? (@.type() == "object")'), false),
			updated_at = clock_timestamp()
			WHERE id = $1 AND (tasks->$2::integer) IS DISTINCT FROM $3::jsonb
			RETURNING id, conversation, tasks, state, created_at, updated_at`, id, index, next).
			Scan(&row.ID, &row.Conversation, &row.Tasks, &row.State, &row.CreatedAt, &row.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return tx.QueryRow(ctx, `SELECT id, conversation, tasks, state, created_at, updated_at FROM task_plans WHERE id = $1`, id).
				Scan(&row.ID, &row.Conversation, &row.Tasks, &row.State, &row.CreatedAt, &row.UpdatedAt)
		}
		changed = err == nil
		return err
	})
	if err != nil || row.ID == "" {
		return nil, false, err
	}
	return &row, changed, nil
}

const compareTaskQueueSQL = `UPDATE task_plans SET tasks = jsonb_set(tasks, ARRAY[$2::integer::text],
	(tasks->$2::integer) || jsonb_build_object('queue', $5::jsonb) ||
	CASE WHEN $7::jsonb IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('placement',$7::jsonb) END),
	has_queue = COALESCE(jsonb_path_exists(jsonb_set(tasks, ARRAY[$2::integer::text],
		(tasks->$2::integer) || jsonb_build_object('queue', $5::jsonb) ||
		CASE WHEN $7::jsonb IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('placement',$7::jsonb) END),
		'$[*].queue ? (@.type() == "object")'), false),
	updated_at = $6
	WHERE id = $1 AND state = 'started' AND tasks->$2::integer->>'todo_id' = $3 AND COALESCE(tasks->$2::integer->'queue', 'null'::jsonb) = $4::jsonb`

// CompareTaskQueue changes a queued start only if both its queue and run still match.
// A dispatch claim checks the current gate under the same transaction as the CAS.
func (d *DB) CompareTaskQueue(ctx context.Context, id string, index int, todoID string, before, after, placement json.RawMessage, run *TodoRun, at time.Time, gate *TodoDispatchGate) (bool, error) {
	return d.compareTaskQueue(ctx, id, index, todoID, before, after, placement, run, "", false, at, gate)
}

// CompareTaskQueueAttempt changes a queued start only if its queue, run, and start_attempt key all still match.
func (d *DB) CompareTaskQueueAttempt(ctx context.Context, id string, index int, todoID string, before, after, placement json.RawMessage, run *TodoRun, attemptKey string, at time.Time, gate *TodoDispatchGate) (bool, error) {
	return d.compareTaskQueue(ctx, id, index, todoID, before, after, placement, run, attemptKey, true, at, gate)
}

func (d *DB) compareTaskQueue(ctx context.Context, id string, index int, todoID string, before, after, placement json.RawMessage, run *TodoRun, attemptKey string, checkAttempt bool, at time.Time, gate *TodoDispatchGate) (bool, error) {
	observed, _ := json.Marshal(run)
	query := compareTaskQueueSQL + ` AND COALESCE(tasks->$2::integer->'todo_run', 'null'::jsonb) = $8::jsonb`
	args := []any{id, index, todoID, []byte(before), []byte(after), at, []byte(placement), observed}
	if checkAttempt {
		query += ` AND COALESCE(tasks->$2::integer->'start_attempt'->>'idempotency_key', '') = $9`
		args = append(args, attemptKey)
	}
	if gate == nil {
		tag, err := d.pool.Exec(ctx, query, args...)
		return tag.RowsAffected() == 1, err
	}
	var claimed bool
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		ready, err := canClaimTodoDispatch(ctx, tx, todoID, *gate)
		if err != nil || !ready {
			return err
		}
		tag, err := tx.Exec(ctx, query, args...)
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}

const unstartedQueueTodo = `SELECT 1 FROM todos WHERE id = $1 AND plan_id = $2 AND origin <> ''
	AND done_at IS NULL AND done_by <> 'cancelled' AND start_error = ''
	AND (someday_until IS NULL OR someday_until <= now())
	AND (reopened_at IS NULL OR reopened_at <= $3)`

// UnstartedQueuedTodo reads durable eligibility immediately before dispatch.
// A manager's already-loaded to-do book cannot attest to another writer's changes.
func (d *DB) UnstartedQueuedTodo(ctx context.Context, todoID, planID string, since time.Time) (bool, error) {
	var eligible bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS (`+unstartedQueueTodo+`)
		AND NOT EXISTS (SELECT 1 FROM todo_agents WHERE todo_id = $1)`, todoID, planID, since).Scan(&eligible)
	return eligible, err
}

// ClaimUnstartedTaskQueue combines to-do eligibility and the exact queue CAS.
// Agent link writers lock the same to-do row. Check membership in a separate
// statement after acquiring it so links committed while the lock was busy are visible.
func (d *DB) ClaimUnstartedTaskQueue(ctx context.Context, planID string, index int, todoID string, since time.Time, before, after, placement json.RawMessage, at time.Time, gate *TodoDispatchGate) (bool, error) {
	var claimed bool
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if gate != nil {
			ready, err := canClaimTodoDispatch(ctx, tx, todoID, *gate)
			if err != nil || !ready {
				return err
			}
		}
		var one int
		err := tx.QueryRow(ctx, unstartedQueueTodo+` FOR UPDATE`, todoID, planID, since).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var linked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todo_agents WHERE todo_id = $1)`, todoID).Scan(&linked); err != nil || linked {
			return err
		}
		tag, err := tx.Exec(ctx, compareTaskQueueSQL, planID, index, todoID, []byte(before), []byte(after), at, []byte(placement))
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}

func (d *DB) AppendFeed(ctx context.Context, f FeedRow) error {
	_, err := d.appendDraftFeed(ctx, f, false)
	return err
}

// AppendDraftFeed suppresses another card for a progress generation the user
// already dismissed. Insertion and the dismissal decision share the ref lock.
func (d *DB) AppendDraftFeed(ctx context.Context, f FeedRow) (bool, error) {
	return d.appendDraftFeed(ctx, f, true)
}

func (d *DB) appendDraftFeed(ctx context.Context, f FeedRow, deduplicate bool) (bool, error) {
	inserted := false
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockFeedRef(ctx, tx, f.Kind, f.Ref); err != nil {
			return err
		}
		if deduplicate {
			var ignored bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM assistant_feed
				WHERE kind = 'message' AND ref = $1 AND body ? 'dismissal_id'
				AND body->>'todo_id' = $2::jsonb->>'todo_id'
				AND COALESCE(body->>'message_version', '') = COALESCE($2::jsonb->>'message_version', '')
				AND (COALESCE($2::jsonb->>'progress_version', '') = ''
					OR body->>'progress_version' = $2::jsonb->>'progress_version'))`, f.Ref, feedBody(f)).Scan(&ignored); err != nil {
				return err
			}
			if ignored {
				return nil
			}
		}
		err := insertFeed(ctx, tx, f)
		inserted = err == nil
		return err
	})
	return inserted && err == nil, err
}

func feedBody(f FeedRow) []byte {
	if len(f.Body) == 0 {
		return []byte("{}")
	}
	return f.Body
}

func insertFeed(ctx context.Context, tx pgx.Tx, f FeedRow) error {
	if f.Kind == "report" && f.Ref != "" {
		w, _ := ctx.Value(dispatchWriter{}).(dispatchWriter)
		if err := checkDispatchWriter(ctx, tx, f.Ref, w.machine, w.session); err != nil {
			return err
		}
	}
	// sent_at mirrors body.sent_at (0390) so that Feed finds the sent cards by index.
	_, err := tx.Exec(ctx, `INSERT INTO assistant_feed (id, conversation, at, kind, ref, body, sent_at)
		VALUES ($1, $2, $3, $4, $5, $6, ($6::jsonb->>'sent_at')::timestamptz)`,
		f.ID, f.Conversation, f.At, f.Kind, f.Ref, feedBody(f))
	return err
}

// Feed lists a conversation's items after since (zero: from the start), oldest first, at most limit, and the
// older message, plan, and machine handoff cards that changed after since, at their original positions.
func (d *DB) Feed(ctx context.Context, conversation string, since time.Time, limit int) ([]FeedRow, error) {
	q := `SELECT id, conversation, at, kind, ref, body FROM assistant_feed
		WHERE conversation = $1 AND at > $2 ORDER BY at, id LIMIT $3`
	if !since.IsZero() {
		// From the start there is nothing put in before since; the sent half would read every sent card for none.
		q = `(` + q + `)
		UNION ALL
		(SELECT id, conversation, at, kind, ref, body FROM assistant_feed
			WHERE conversation = $1 AND kind = 'message' AND sent_at > $2 AND at <= $2)
		UNION ALL
		(SELECT id, conversation, at, kind, ref, body FROM assistant_feed
			WHERE conversation = $1 AND kind = 'message' AND updated_at > $2 AND at <= $2
			AND (sent_at IS NULL OR sent_at <= $2))
		UNION ALL
		(SELECT f.id, f.conversation, f.at, f.kind, f.ref, f.body FROM task_plans p
			JOIN assistant_feed f ON f.ref = p.id AND f.conversation = p.conversation
			WHERE p.conversation = $1 AND f.kind = 'plan' AND f.at <= $2 AND p.updated_at > $2)
		UNION ALL
		(SELECT id, conversation, at, kind, ref, body FROM assistant_feed
			WHERE conversation = $1 AND kind = 'machine_handoff' AND updated_at > $2 AND at <= $2)
		ORDER BY at, id LIMIT $3`
	}
	rows, err := d.pool.Query(ctx, q, conversation, since, limit)
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// FeedItem is one item by its id; nil when there is none.
func (d *DB) FeedItem(ctx context.Context, id string) (*FeedRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, at, kind, ref, body FROM assistant_feed WHERE id = $1`, id)
	if err != nil {
		return nil, err
	}
	out, err := scanFeed(rows)
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return &out[0], nil
}

// TodayFeed finds the local date's overview in the first listed conversation that has one.
// The kind and ref use the same index as FeedByRef, independent of feed paging or a time zone change.
func (d *DB) TodayFeed(ctx context.Context, conversations []string, date string) (*FeedRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT id, conversation, at, kind, ref, body FROM assistant_feed f
		WHERE kind = 'today' AND ref = $2 AND conversation = ANY($1) AND NOT body ? 'sent_at'
		AND NOT EXISTS (SELECT 1 FROM settings s CROSS JOIN LATERAL jsonb_each(s.value) entry
			WHERE s.key = $3 AND entry.value->>'session_id' = f.conversation)
		ORDER BY array_position($1, conversation), at, id LIMIT 1`, conversations, date, ConversationDeletionsKey)
	if err != nil {
		return nil, err
	}
	out, err := scanFeed(rows)
	if len(out) == 0 || err != nil {
		return nil, err
	}
	return &out[0], nil
}

// markFeedSentSQL is MarkFeedSent's update. Its WHERE matches the partial index assistant_feed_unsent
// (migrations/0392): keep the two in step, or every reply scans the whole feed again.
const markFeedSentSQL = `UPDATE assistant_feed SET body = body || $4::jsonb,
		sent_at = ((body || $4::jsonb)->>'sent_at')::timestamptz
	WHERE kind = $1 AND ref = $2 AND at <= $3 AND NOT body ? 'sent_at'
	RETURNING id, conversation, at, kind, ref, body`

// MarkFeedSent merges patch into the body of the items of kind about ref put in at or before at that have no
// sent_at yet (the column follows the body), and returns them as they are now.
func (d *DB) MarkFeedSent(ctx context.Context, kind, ref string, at time.Time, patch json.RawMessage) ([]FeedRow, error) {
	rows, err := d.pool.Query(ctx, markFeedSentSQL, kind, ref, at, []byte(patch))
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// feedByRefSQL is FeedByRef's query. Its WHERE matches the partial index assistant_feed_unsent (migrations/0392), as
// markFeedSentSQL's does: only a message card ever gets sent_at, so for every other kind the predicate leaves nothing
// out, and a to-do's history is read off the index instead of the whole feed, which is never pruned.
const feedByRefSQL = `SELECT id, conversation, at, kind, ref, body FROM assistant_feed
	WHERE kind = ANY($1) AND ref = $2 AND NOT body ? 'sent_at'
	ORDER BY at DESC, id DESC LIMIT $3`

// ErrFeedByRefMessage: FeedByRef was asked for message cards, which it cannot read whole (a sent one left its index).
var ErrFeedByRefMessage = errors.New("FeedByRef does not read message cards")

// FeedByRef lists the items of kinds about ref, whatever conversation they are in, newest first, at most limit (#10465:
// a to-do's history). It refuses the message kind (ErrFeedByRefMessage) rather than leave the sent cards out.
func (d *DB) FeedByRef(ctx context.Context, ref string, kinds []string, limit int) ([]FeedRow, error) {
	if slices.Contains(kinds, "message") {
		return nil, ErrFeedByRefMessage
	}
	if len(kinds) == 0 || limit <= 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, feedByRefSQL, kinds, ref, limit)
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// feedConversationsSQL is FeedConversations' query, through assistant_feed_unsent as feedByRefSQL is.
const feedConversationsSQL = `SELECT DISTINCT ref, conversation FROM assistant_feed
	WHERE kind = ANY($1) AND ref = ANY($2) AND NOT body ? 'sent_at'
	ORDER BY ref, conversation`

// FeedConversations are the conversations the items of kinds about each of refs are in, by ref, each once and in
// order; a ref with none is left out (#10941: whose words a to-do's history may hold, every item counted, not only the
// newest FeedByRef reads). It refuses the message kind as FeedByRef does.
func (d *DB) FeedConversations(ctx context.Context, refs, kinds []string) (map[string][]string, error) {
	if slices.Contains(kinds, "message") {
		return nil, ErrFeedByRefMessage
	}
	out := map[string][]string{}
	if len(kinds) == 0 || len(refs) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, feedConversationsSQL, kinds, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref, conversation string
		if err := rows.Scan(&ref, &conversation); err != nil {
			return nil, err
		}
		out[ref] = append(out[ref], conversation)
	}
	return out, rows.Err()
}

func scanFeed(rows pgx.Rows) ([]FeedRow, error) {
	defer rows.Close()
	var out []FeedRow
	for rows.Next() {
		var f FeedRow
		var body []byte
		if err := rows.Scan(&f.ID, &f.Conversation, &f.At, &f.Kind, &f.Ref, &body); err != nil {
			return nil, err
		}
		f.Body = body
		out = append(out, f)
	}
	return out, rows.Err()
}
