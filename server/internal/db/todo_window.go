package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// A brief is a graph vertex, so a shared brief needs two edges per member
// instead of one edge per pair. UNION terminates even for legacy cycles.
const todoEdges = `WITH RECURSIVE links(a,b) AS (
 SELECT id, unnest(after_ids || ARRAY[part_of,covered_by]) FROM ` + todosTable + `
 UNION ALL SELECT todo_id, 'brief:' || brief_id FROM task_brief_todos
 UNION ALL SELECT todo_id, jsonb_array_elements_text(jsonb_path_query_array(investigation_findings,
 '$.items[*].disposition.follow_up_todo_ids[*]')) FROM todo_supervision WHERE investigation_findings IS NOT NULL
 UNION ALL SELECT todo_id, jsonb_array_elements_text(jsonb_path_query_array(investigation_findings,
 '$.items[*].disposition.follow_up_todo_id')) FROM todo_supervision WHERE investigation_findings IS NOT NULL
), edges(a,b) AS MATERIALIZED (
 SELECT a,b FROM links WHERE b <> '' UNION ALL SELECT b,a FROM links WHERE b <> ''
), reachable(id) AS (`

const todoReach = ` UNION SELECT e.b FROM reachable r JOIN edges e ON e.a=r.id
) `

// Only positive evidence of a terminal state allows an old row to leave.
// The leader rule is narrower than ordinary cold storage. It never changes
// the persisted lifecycle, visibility, or the owner's right to reopen.
var todoWindow = todoEdges + `
 SELECT t.id FROM ` + todosTable + ` t LEFT JOIN todo_supervision s ON s.todo_id=t.id
 WHERE t.done_at IS NULL OR t.done_at >= $1 OR t.reopened_at >= t.done_at
 OR coalesce(t.lifecycle,'') NOT IN ('','closed','cancelled')
 OR (t.lifecycle='closed' AND (t.done_by='cancelled' OR s.state='cancelled'))
 OR coalesce(t.execution_state,'') NOT IN ('','idle')
 OR (t.lifecycle='cancelled' AND t.done_by <> 'cancelled' AND coalesce(s.state,'') <> 'cancelled')
 OR (t.start_error <> '' AND t.done_by <> 'cancelled' AND NOT (t.done_by='review' AND coalesce(s.state,'')='cancelled'))
 OR coalesce(s.state,'') NOT IN ('','accepted','cancelled')
 OR (s.state='accepted' AND (t.done_by <> 'review' OR s.reviews->-1->>'cannot'='true'))
 OR (s.state='cancelled' AND t.done_by NOT IN ('review','cancelled'))
 OR s.reviews->-1->>'user_check'='true'
 OR t.id IN (
 SELECT card.key FROM (SELECT ` + settingmap.Value("settings", "assistant.acceptance") + ` AS asks FROM settings WHERE key='assistant.acceptance') a
 CROSS JOIN LATERAL jsonb_each(NULLIF(a.asks,'null'::jsonb)) card
 WHERE coalesce(card.value->>'accepted_at','') IN ('','0001-01-01T00:00:00Z')
 AND coalesce(card.value->>'withdrawn_at','') IN ('','0001-01-01T00:00:00Z'))
 OR (s.waits IS NOT NULL AND s.waits <> 'null'::jsonb)
 OR jsonb_path_exists(s.reviews,'$[*].handoff ? (!exists(@.result) || @.result == "")')
 OR (s.auto_review->>'id' <> '' AND s.auto_review->>'ended_at' IS NULL)
 OR s.reviews->-1->'delivery_recheck' IS NOT NULL AND s.reviews->-1->'delivery_recheck'->>'queued_at' IS NULL
 OR (t.source IS NOT NULL AND coalesce(t.source->>'reported_at','')='' AND coalesce(t.source->>'no_report','') <> 'true')
 OR t.id IN (SELECT todo_id FROM todo_context_handoffs WHERE delivery_status IN ('pending','unknown'))
 OR t.id IN (SELECT todo_id FROM todo_blockers WHERE state='active' OR wake_pending)
 OR t.id IN (SELECT target_ref FROM todo_blockers WHERE kind='todo_done' AND (state='active' OR wake_pending))
 OR t.id IN (SELECT todo_id FROM todo_spaces)
 OR t.id IN (SELECT todo_id FROM todo_agents WHERE released_at IS NULL AND dismissed_at IS NULL)
 OR (t.origin='' AND t.id IN (SELECT todo_id FROM todo_agents))
 OR t.id IN (SELECT todo_id FROM task_brief_todos l JOIN task_briefs b ON b.id=l.brief_id WHERE b.updated_at >= $1)
` + todoReach

func (d *DB) todoIDs(ctx context.Context, sql string, args ...any) ([]string, error) {
	return d.queryTodoIDs(ctx, false, sql, args...)
}

// PostgreSQL overestimates recursive fan-out (161M estimated vs 2391
// returned on one inventory). Compiling that plan can cost more than the
// traversal. Limit the setting to the graph read's own transaction.
func (d *DB) queryTodoIDs(ctx context.Context, graph bool, sql string, args ...any) ([]string, error) {
	ids := []string{}
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if graph {
			if _, err := tx.Exec(ctx, "SET LOCAL jit = off"); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	return ids, err
}

func (d *DB) ResidentTodoIDs(ctx context.Context, cutoff time.Time) ([]string, error) {
	return d.queryTodoIDs(ctx, true, todoWindow+`SELECT t.id FROM `+todosTable+` t JOIN reachable r ON t.id=r.id`, cutoff)
}

func (d *DB) TodoGroup(ctx context.Context, id string) ([]string, error) {
	return d.queryTodoIDs(ctx, true, todoEdges+`SELECT id FROM `+todosTable+` WHERE id=$1`+todoReach+`SELECT t.id FROM `+todosTable+` t JOIN reachable r ON t.id=r.id`, id)
}

// History pages exclude the resident snapshot, including any promoted rows.
// Unnest lets PostgreSQL hash the exclusion set even in a generic prepared
// plan. An array comparison there scans every resident ID for each cold row.
func (d *DB) TodoHistoryPage(ctx context.Context, after string, resident []string, limit int) ([]string, error) {
	return d.todoIDs(ctx, `SELECT id FROM `+todosTable+` WHERE id>$1 AND done_at IS NOT NULL AND id NOT IN (SELECT unnest($2::text[])) ORDER BY id LIMIT $3`, after, resident, limit)
}

func (d *DB) ColdTodoCount(ctx context.Context, resident []string) (int, error) {
	var n int
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM `+todosTable+` WHERE done_at IS NOT NULL AND id NOT IN (SELECT unnest($1::text[]))`, resident).Scan(&n)
	})
	return n, err
}

// ColdHeaderVersion returns a compact MVCC fingerprint of the cold closed-todo header projection
// (rows excluded from resident) across todos, supervision, briefs, agents, spaces, images, stages,
// and criterion observations. A write to an open/resident todo leaves this fingerprint unchanged so
// callers can reuse cached cold headers, while any cross-connection write to a cold-header input
// (including tables/settings outside todo_list_seq triggers) changes the fingerprint immediately.
func (d *DB) ColdHeaderVersion(ctx context.Context, resident []string) (string, error) {
	var ver string
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `WITH cold AS MATERIALIZED (
	SELECT id, xmin::text AS x FROM `+todosTable+`
	WHERE done_at IS NOT NULL AND id NOT IN (SELECT unnest($1::text[]))
)
SELECT concat_ws('|',
	(SELECT count(*)::text || ':' || COALESCE(bit_xor(hashtextextended(id || ':' || x, 0)), 0)::text FROM cold),
	(SELECT count(*)::text || ':' || COALESCE(bit_xor(hashtextextended(s.todo_id || ':' || s.xmin::text, 0)), 0)::text
	 FROM todo_supervision s JOIN cold c ON c.id = s.todo_id),
	(SELECT count(*)::text || ':' || COALESCE(bit_xor(hashtextextended(l.todo_id || ':' || l.brief_id || ':' || l.xmin::text || ':' || COALESCE(b.xmin::text, ''), 0)), 0)::text
	 FROM task_brief_todos l JOIN cold c ON c.id = l.todo_id LEFT JOIN task_briefs b ON b.id = l.brief_id),
	(SELECT count(*)::text || ':' || COALESCE(bit_xor(hashtextextended(a.todo_id || ':' || a.machine_id || ':' || a.session_id || ':' || a.xmin::text, 0)), 0)::text
	 FROM todo_agents a JOIN cold c ON c.id = a.todo_id),
	(SELECT count(*)::text || ':' || COALESCE(bit_xor(hashtextextended(sp.todo_id || ':' || sp.machine_id || ':' || sp.space || ':' || sp.xmin::text, 0)), 0)::text
	 FROM todo_spaces sp JOIN cold c ON c.id = sp.todo_id),
	(SELECT count(*)::text || ':' || COALESCE(bit_xor(hashtextextended(im.todo_id || ':' || im.id || ':' || im.xmin::text, 0)), 0)::text
	 FROM todo_images im JOIN cold c ON c.id = im.todo_id),
	COALESCE((SELECT CASE WHEN st.value = '"setting_map_entries"'::jsonb THEN
		'split:' || (SELECT count(*)::text || ':' || COALESCE(bit_xor(hashtextextended(e.member || ':' || e.xmin::text, 0)), 0)::text
		             FROM setting_map_entries e JOIN cold c ON c.id = e.member WHERE e.setting_key = $2)
	 ELSE 'inline:' || st.revision::text || ':' || st.xmin::text END
	 FROM settings st WHERE st.key = $2), 'none'),
	COALESCE((SELECT st.revision::text || ':' || st.xmin::text FROM settings st WHERE st.key = 'assistant.criterion_observations'), 'none')
)`, resident, TodoStagesKey).Scan(&ver)
	})
	return ver, err
}

// LatestClosedTodo keeps released session provenance available without
// retaining every past agent binding in the live index.
func (d *DB) LatestClosedTodo(ctx context.Context, machine, session string) (string, error) {
	ids, err := d.todoIDs(ctx, `SELECT t.id FROM todo_agents a JOIN `+todosTable+` t ON t.id=a.todo_id
 WHERE a.machine_id=$1 AND a.session_id=$2 AND t.done_at IS NOT NULL AND t.origin<>''
 ORDER BY t.done_at DESC,t.updated_at DESC,t.id LIMIT 1`, machine, session)
	if err != nil || len(ids) == 0 {
		return "", err
	}
	return ids[0], nil
}

// TodoSessionHolders includes dismissed and released bindings. An old
// association still contributes to the extension access decision.
func (d *DB) TodoSessionHolders(ctx context.Context, machine, session string) ([]string, error) {
	return d.todoIDs(ctx, `SELECT todo_id FROM todo_agents WHERE machine_id=$1 AND session_id=$2 ORDER BY todo_id`, machine, session)
}

// ColdTodoRowsTx reads the versions of the to-dos among ids that the window at cutoff leaves out: id, state revision,
// both update times, whether the leader rule holds, whether reviews are archived, the brief and whether its log is.
func ColdTodoRowsTx(ctx context.Context, tx pgx.Tx, cutoff time.Time, ids []string) (pgx.Rows, error) {
	return tx.Query(ctx, todoWindow+`
 SELECT t.id,t.state_revision,t.updated_at,s.updated_at,
 coalesce(b.brief->>'started_by'='leader' AND coalesce(b.brief->'request','null'::jsonb)='null'::jsonb
 AND coalesce(s.reviews->-1->>'user_check','false') <> 'true'
 AND NOT t.owner_requested AND t.audience <> 'human'
 AND (t.done_by='cancelled' OR t.done_by='review' AND s.state IN ('accepted','cancelled')),false),
 s.history_cursor IS NOT NULL,b.id,b.history_cursor IS NOT NULL
 FROM `+todosTable+` t LEFT JOIN todo_supervision s ON s.todo_id=t.id
 LEFT JOIN task_brief_todos l ON l.todo_id=t.id LEFT JOIN task_briefs b ON b.id=l.brief_id
 WHERE t.id=ANY($2) AND NOT EXISTS (SELECT FROM reachable WHERE id=t.id)`, cutoff, ids)
}
