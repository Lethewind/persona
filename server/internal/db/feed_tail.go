package db

import (
	"context"
	"database/sql"
	"time"
)

const archivedTailFeed = `WITH archived_feed AS (
	SELECT jsonb_array_elements_text(feed_ids) AS id FROM conversation_branches
	WHERE session_id = $1 AND state = 'committed'
)`

// FeedTail reads newest first so the caller can take one extra row to detect older history.
func (d *DB) FeedTail(ctx context.Context, conversation string, floor, until, beforeAt time.Time, beforeID string, limit int) ([]FeedRow, error) {
	q := archivedTailFeed + ` SELECT id, conversation, at, kind, ref, body FROM assistant_feed f
		WHERE conversation = $1 AND at > $2 AND at <= $3 AND kind NOT IN ('receipt', 'report', 'review')
		AND NOT EXISTS (SELECT 1 FROM archived_feed a WHERE a.id = f.id)`
	args := []any{conversation, floor, until, limit}
	if beforeID != "" {
		q += ` AND (at, id COLLATE "C") < ($5, $6)`
		args = append(args, beforeAt, beforeID)
	}
	rows, err := d.pool.Query(ctx, q+` ORDER BY at DESC, id COLLATE "C" DESC LIMIT $4`, args...)
	if err != nil {
		return nil, err
	}
	return scanFeed(rows)
}

// PendingFeedUnit keeps a plan, task, or standalone card together at a page boundary.
type PendingFeedUnit struct {
	Kind         int
	ID           string
	Conversation string
	PlanID       string
	Items        []FeedRow
}

const (
	PendingFeedPlan = 1
	PendingFeedTask = 2
	PendingFeedCard = 3
)

// FeedPending pages the live pending set by unit kind and ID. Limit the units before loading feed bodies.
// A task belongs here if its current plan or a task event places it in this conversation's window.
func (d *DB) FeedPending(ctx context.Context, conversation string, floor, until time.Time, includeMainPlans bool, afterKind int, afterID string, limit int) ([]PendingFeedUnit, error) {
	rows, err := d.pool.Query(ctx, archivedTailFeed+`, pending AS (
			SELECT * FROM (
				SELECT 1 AS kind, p.id, p.conversation, p.id AS plan_id
				FROM task_plans p WHERE (p.state = 'open' OR (p.state = 'started' AND p.tasks @> '[{"permission_deferred":true}]'::jsonb))
				AND p.created_at <= $3
				AND (p.conversation = $1 AND p.created_at > $2 OR $4 AND p.conversation <> $1)
				UNION ALL
				SELECT 2, t.id, $1, t.plan_id FROM todos t
				LEFT JOIN task_plans p ON p.id = t.plan_id
				WHERE t.done_at IS NULL AND t.created_at <= $3 AND (
					p.conversation = $1 AND p.created_at > $2 AND p.created_at <= $3
					OR EXISTS (SELECT 1 FROM assistant_feed f
						WHERE f.conversation = $1 AND f.ref = t.id AND f.at > $2 AND f.at <= $3
						AND f.kind IN ('task', 'receipt', 'report', 'review', 'start_remedy')
						AND NOT EXISTS (SELECT 1 FROM archived_feed a WHERE a.id = f.id)))
				UNION ALL
				SELECT 3, f.id, $1, '' FROM assistant_feed f
				WHERE f.conversation = $1 AND f.at > $2 AND f.at <= $3
				AND (`+feedDraftOpen+` OR f.kind = 'start_remedy')
				AND (f.kind = 'message' OR `+feedTodoOpen+`)
				AND NOT EXISTS (SELECT 1 FROM archived_feed a WHERE a.id = f.id)
			) units
			WHERE (kind, id) > ($5, $6)
			ORDER BY kind, id LIMIT $7
		)
		SELECT p.kind AS unit_kind, p.id AS unit_id, p.conversation, p.plan_id, f.id, f.at, f.kind, f.ref, f.body
		FROM pending p LEFT JOIN LATERAL (
			(SELECT f.id, f.at, f.kind, f.ref, f.body FROM assistant_feed f
				WHERE p.kind = 1 AND p.conversation = $1 AND f.conversation = $1 AND f.kind = 'plan'
				AND f.ref = p.id AND f.at > $2 AND f.at <= $3
				AND NOT EXISTS (SELECT 1 FROM archived_feed a WHERE a.id = f.id)
				ORDER BY f.at DESC, f.id COLLATE "C" DESC LIMIT 1)
			UNION ALL
			(SELECT f.id, f.at, f.kind, f.ref, f.body
				FROM unnest(ARRAY['task','receipt','report','review']) AS evidence(kind)
				CROSS JOIN LATERAL (
					SELECT f.id, f.at, f.kind, f.ref, f.body FROM assistant_feed f
					WHERE p.kind = 2 AND f.conversation = $1 AND f.kind = evidence.kind
					AND f.kind IN ('task', 'receipt', 'report', 'review')
					AND f.ref = p.id AND f.at > $2 AND f.at <= $3
					AND NOT EXISTS (SELECT 1 FROM archived_feed a WHERE a.id = f.id)
					ORDER BY f.at DESC, f.id COLLATE "C" DESC LIMIT 1
				) f)
			UNION ALL
			(SELECT f.id, f.at, f.kind, f.ref, f.body FROM assistant_feed f WHERE p.kind = 3 AND f.id = p.id)
		) f ON true
		ORDER BY p.kind, p.id`, conversation, floor, until, includeMainPlans, afterKind, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var units []PendingFeedUnit
	for rows.Next() {
		var unit PendingFeedUnit
		var id, kind, ref sql.NullString
		var at sql.NullTime
		var body []byte
		if err := rows.Scan(&unit.Kind, &unit.ID, &unit.Conversation, &unit.PlanID, &id, &at, &kind, &ref, &body); err != nil {
			return nil, err
		}
		if len(units) == 0 || units[len(units)-1].ID != unit.ID || units[len(units)-1].Kind != unit.Kind {
			units = append(units, unit)
		}
		if id.Valid {
			last := &units[len(units)-1]
			last.Items = append(last.Items, FeedRow{ID: id.String, Conversation: conversation, At: at.Time,
				Kind: kind.String, Ref: ref.String, Body: body})
		}
	}
	return units, rows.Err()
}
