package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskBriefRow is a task's brief (#3822): Brief is what was asked when the work was handed out, written once and never
// again; State is what happened to it since (scope changes, the overdue mark, the result), JSON the assistant owns.
type TaskBriefRow struct {
	ID        string
	Brief     json.RawMessage
	State     json.RawMessage
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TaskBriefTodoRow says which brief a to-do works for, and the to-do it continues (with why) when it took over.
type TaskBriefTodoRow struct {
	TodoID    string
	BriefID   string
	Continues string
	Reason    string
	LinkedAt  time.Time
}

// ListTaskBriefs returns every brief and every to-do's link to one (links oldest first).
func (d *DB) ListTaskBriefs(ctx context.Context) ([]TaskBriefRow, []TaskBriefTodoRow, error) {
	briefs, _, links, err := d.TaskBriefWindow(ctx, time.Time{})
	return briefs, links, err
}

// TaskBriefHeader keeps just the inputs to task list projection and conversation
// access checks. These are needed even for closed tasks whose details are cold.
type TaskBriefHeader struct {
	WorkMode, CompletionMode string
	HasCriteria              bool
	Conversations            []string
}

// TaskBriefWindow reads full records only for recent changes and work with at
// least one open or recently closed to-do. A zero cutoff selects every brief.
// Keep the cold projection in sync with contract and briefConversationsOf.
func (d *DB) TaskBriefWindow(ctx context.Context, since time.Time) ([]TaskBriefRow, map[string]TaskBriefHeader, []TaskBriefTodoRow, error) {
	rows, err := d.pool.Query(ctx, `WITH windowed AS (
		SELECT b.*, ($1::timestamptz IS NULL OR b.updated_at >= $1 OR b.id IN (
			SELECT l.brief_id FROM task_brief_todos l JOIN todos t ON t.id = l.todo_id
			WHERE t.done_at IS NULL OR t.done_at >= $1
		)) AS hot FROM task_briefs b
	)
	SELECT id, created_at, updated_at, hot,
		CASE WHEN hot THEN brief END, CASE WHEN hot THEN state END,
		CASE WHEN NOT hot THEN coalesce(
			jsonb_path_query_array(state, '$.log[*] ? (@.kind == "scope").work_mode ? (@ != "")')->>-1,
			brief->>'work_mode', '') ELSE '' END,
		CASE WHEN NOT hot THEN coalesce(
			jsonb_path_query_array(state, '$.log[*] ? (@.kind == "scope").completion_mode ? (@ != "")')->>-1,
			brief->>'completion_mode', '') ELSE '' END,
		CASE WHEN NOT hot THEN jsonb_path_exists(brief, '$.done_when[0] ? (@ != null)') ELSE false END,
		CASE WHEN NOT hot THEN ARRAY(
			SELECT DISTINCT ref FROM (
				SELECT brief->>'conversation' AS ref
				UNION ALL SELECT brief#>>'{request,conversation}'
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(brief, '$.request.via[*]'))
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(state, '$.log[*].by'))
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(state, '$.log[*].approval.conversation'))
				UNION ALL SELECT jsonb_array_elements_text(jsonb_path_query_array(state, '$.log[*].approval.via[*]'))
			) refs WHERE ref <> '' ORDER BY ref
		) END
	FROM windowed`, nullableTime(since))
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	var hot []TaskBriefRow
	cold := map[string]TaskBriefHeader{}
	for rows.Next() {
		var r TaskBriefRow
		var h TaskBriefHeader
		var full bool
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.UpdatedAt, &full, &r.Brief, &r.State, &h.WorkMode, &h.CompletionMode, &h.HasCriteria, &h.Conversations); err != nil {
			return nil, nil, nil, err
		}
		if full {
			hot = append(hot, r)
		} else {
			cold[r.ID] = h
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	links, err := d.taskBriefLinks(ctx)
	return hot, cold, links, err
}

// TaskBriefsByID fetches complete records for a detail or a batch of list rows.
func (d *DB) TaskBriefsByID(ctx context.Context, ids []string) ([]TaskBriefRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT id, brief, state, created_at, updated_at FROM task_briefs WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	var briefs []TaskBriefRow
	for rows.Next() {
		var r TaskBriefRow
		var brief, state []byte
		if err := rows.Scan(&r.ID, &brief, &state, &r.CreatedAt, &r.UpdatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		r.Brief, r.State = brief, state
		briefs = append(briefs, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return briefs, nil
}

func (d *DB) taskBriefLinks(ctx context.Context) ([]TaskBriefTodoRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, brief_id, continues, reason, linked_at FROM task_brief_todos ORDER BY linked_at, todo_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var links []TaskBriefTodoRow
	for rows.Next() {
		var l TaskBriefTodoRow
		if err := rows.Scan(&l.TodoID, &l.BriefID, &l.Continues, &l.Reason, &l.LinkedAt); err != nil {
			return nil, err
		}
		links = append(links, l)
	}
	return links, rows.Err()
}

// CreateTaskBrief writes a brief once: one already there under that id stays as it is (false), since a brief is never
// rewritten.
func (d *DB) CreateTaskBrief(ctx context.Context, r TaskBriefRow) (bool, error) {
	state := r.State
	if len(state) == 0 {
		state = json.RawMessage(`{}`)
	}
	tag, err := d.pool.Exec(ctx, `INSERT INTO task_briefs (id, brief, state, created_at, updated_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (id) DO NOTHING`, r.ID, []byte(r.Brief), []byte(state), r.CreatedAt, r.UpdatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// PutTaskBriefState writes what happened to brief id since it was made (its log, overdue mark and result), never the
// brief itself; false when there is no such brief.
func (d *DB) PutTaskBriefState(ctx context.Context, id string, state json.RawMessage, at time.Time) (bool, error) {
	if w, ok := ctx.Value(dispatchWriter{}).(dispatchWriter); ok {
		var updated bool
		err := d.Transaction(ctx, func(tx pgx.Tx) error {
			if err := checkDispatchWriter(ctx, tx, w.todo, w.machine, w.session); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE task_briefs SET state=$2,updated_at=$3 WHERE id=$1 AND EXISTS (
 SELECT 1 FROM task_brief_todos WHERE todo_id=$4 AND brief_id=$1)`, id, []byte(state), at, w.todo)
			updated = tag.RowsAffected() == 1
			return err
		})
		return updated, err
	}
	tag, err := d.pool.Exec(ctx, `UPDATE task_briefs SET state = $2, updated_at = $3 WHERE id = $1`, id, []byte(state), at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// LinkTaskBriefTodo puts to-do l.TodoID on brief l.BriefID (continuing l.Continues for l.Reason); a to-do already on a
// brief stays on it (false). ErrTodoNotFound when the to-do is gone.
func (d *DB) LinkTaskBriefTodo(ctx context.Context, l TaskBriefTodoRow) (bool, error) {
	tag, err := d.pool.Exec(ctx, `INSERT INTO task_brief_todos (todo_id, brief_id, continues, reason, linked_at)
		SELECT $1, $2, $3, $4, $5 WHERE EXISTS (SELECT 1 FROM todos WHERE id = $1)
		ON CONFLICT (todo_id) DO NOTHING`, l.TodoID, l.BriefID, l.Continues, l.Reason, l.LinkedAt)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		if _, gerr := d.GetTodo(ctx, l.TodoID); gerr != nil {
			return false, gerr
		}
		return false, nil
	}
	return true, nil
}

// UnlinkTaskBriefTodo removes todoID's brief link when a continuation is aborted before its Agent can take over.
func (d *DB) UnlinkTaskBriefTodo(ctx context.Context, todoID string) error {
	_, err := d.pool.Exec(ctx, `DELETE FROM task_brief_todos WHERE todo_id = $1`, todoID)
	return err
}
