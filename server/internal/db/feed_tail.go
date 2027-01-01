package db

import (
	"context"
	"database/sql"
	"time"
)

// archivedTailFeed is one row: an object with the ids of the conversation's archived cards as its keys.
const archivedTailFeed = `WITH archived_feed AS (
	SELECT jsonb_object_agg(feed_id, true) FILTER (WHERE feed_id IS NOT NULL) AS ids
	FROM conversation_branches, jsonb_array_elements_text(feed_ids) AS e(feed_id)
	WHERE session_id = $1 AND state = 'committed'
)`

// notArchivedFeed leaves out the archived cards. As a filter it keeps assistant_feed_timeline's order, so a page's scan
// stops at the limit; as an anti-join (NOT EXISTS), Postgres hashes and sorts the whole conversation first. The ids are
// NULL when nothing is archived.
const notArchivedFeed = `((SELECT ids FROM archived_feed) ? f.id) IS NOT TRUE`

// FeedTail reads newest first so the caller can take one extra row to detect older history.
func (d *DB) FeedTail(ctx context.Context, conversation string, floor, until, beforeAt time.Time, beforeID string, limit int) ([]FeedRow, error) {
	q := archivedTailFeed + ` SELECT ` + feedColumnsAliased("f") + ` FROM assistant_feed f
		WHERE conversation = $1 AND at > $2 AND at <= $3 AND kind NOT IN ('receipt', 'report', 'review')
		AND ` + notArchivedFeed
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
//
// OFFSET 0 has a unit's cards read by ref (assistant_feed_task_evidence), newest first, before the window's end applies:
// with both ends in one WHERE, a generic plan expects a row or two in the window and reads all of it for every unit.
func (d *DB) FeedPending(ctx context.Context, conversation string, floor, until time.Time, includeMainPlans bool, afterKind int, afterID string, limit int) ([]PendingFeedUnit, error) {
	rows, err := d.pool.Query(ctx, archivedTailFeed+`, pending AS (
			SELECT * FROM (
				SELECT 1 AS kind, p.id, p.conversation, p.id AS plan_id
				FROM task_plans p WHERE (p.state = 'open' OR (p.state = 'started' AND p.tasks @> '[{"permission_deferred":true}]'::jsonb))
				AND p.created_at <= $3
				AND (p.conversation = $1 AND p.created_at > $2 OR $4 AND p.conversation <> $1)
				UNION ALL
				SELECT 2, t.id, $1, t.plan_id FROM `+todosTable+` t
				LEFT JOIN task_plans p ON p.id = t.plan_id
				WHERE t.done_at IS NULL AND t.created_at <= $3 AND (
					p.conversation = $1 AND p.created_at > $2 AND p.created_at <= $3
					OR EXISTS (SELECT 1 FROM (SELECT f.id, f.at FROM assistant_feed f
							WHERE f.conversation = $1 AND f.ref = t.id
							AND f.kind IN ('task', 'receipt', 'report', 'review', 'start_remedy') AND f.at > $2 OFFSET 0) f
						WHERE f.at <= $3 AND `+notArchivedFeed+`))
				UNION ALL
				SELECT 3, f.id, $1, '' FROM assistant_feed f
				WHERE f.conversation = $1 AND f.at > $2 AND f.at <= $3
				AND (`+feedDraftOpen+` OR f.kind = 'start_remedy')
				AND (f.kind = 'message' OR `+feedTodoOpen+`)
				AND `+notArchivedFeed+`
			) units
			WHERE (kind, id) > ($5, $6)
			ORDER BY kind, id LIMIT $7
		)
		SELECT p.kind AS unit_kind, p.id AS unit_id, p.conversation, p.plan_id,
			f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch
		FROM pending p LEFT JOIN LATERAL (
			(SELECT f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch FROM (
					SELECT * FROM assistant_feed f WHERE p.kind = 1 AND p.conversation = $1
					AND f.conversation = $1 AND f.kind = 'plan' AND f.ref = p.id AND f.at > $2
					ORDER BY f.at DESC, f.id COLLATE "C" DESC OFFSET 0) f
				WHERE f.at <= $3 AND `+notArchivedFeed+`
				ORDER BY f.at DESC, f.id COLLATE "C" DESC LIMIT 1)
			UNION ALL
			(SELECT f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch
				FROM unnest(ARRAY['task','receipt','report','review']) AS evidence(kind)
				CROSS JOIN LATERAL (
					SELECT f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch FROM (
						SELECT * FROM assistant_feed f WHERE p.kind = 2 AND f.conversation = $1 AND f.kind = evidence.kind
						AND f.kind IN ('task', 'receipt', 'report', 'review') AND f.ref = p.id AND f.at > $2
						ORDER BY f.at DESC, f.id COLLATE "C" DESC OFFSET 0) f
					WHERE f.at <= $3 AND `+notArchivedFeed+`
					ORDER BY f.at DESC, f.id COLLATE "C" DESC LIMIT 1
				) f)
			UNION ALL
			(SELECT f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch FROM assistant_feed f WHERE p.kind = 3 AND f.id = p.id)
		) f ON true
		ORDER BY p.kind, p.id`, conversation, floor, until, includeMainPlans, afterKind, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var units []PendingFeedUnit
	for rows.Next() {
		var unit PendingFeedUnit
		var id, kind, ref, turnID, afterItemID sql.NullString
		var at sql.NullTime
		var body []byte
		var causalSeq, causalEpoch sql.NullInt64
		if err := rows.Scan(&unit.Kind, &unit.ID, &unit.Conversation, &unit.PlanID, &id, &at, &kind, &ref, &body,
			&turnID, &afterItemID, &causalSeq, &causalEpoch); err != nil {
			return nil, err
		}
		if len(units) == 0 || units[len(units)-1].ID != unit.ID || units[len(units)-1].Kind != unit.Kind {
			units = append(units, unit)
		}
		if id.Valid {
			last := &units[len(units)-1]
			row := FeedRow{ID: id.String, Conversation: conversation, At: at.Time,
				Kind: kind.String, Ref: ref.String, Body: body, TurnID: turnID.String, AfterItemID: afterItemID.String}
			if causalSeq.Valid {
				row.CausalSeq = causalSeq.Int64
			}
			if causalEpoch.Valid {
				row.CausalEpoch = causalEpoch.Int64
			}
			last.Items = append(last.Items, row)
		}
	}
	return units, rows.Err()
}
