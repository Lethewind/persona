package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// ---- inbox ----

const putInboxItemSQL = `INSERT INTO inbox_items (id, data, updated_at, done_at) VALUES ($1, $2, $3, $4)
	ON CONFLICT (id) DO UPDATE SET data = $2, updated_at = $3, done_at = $4`

// PutInboxItem stores one inbox item (the manager's inbox, assistant/inbox/record, owns the JSON). data is stored as json,
// the bytes as written (0471: every reader unmarshals them). NUL bytes and \u0000 / \U0000 escapes in JSON string
// values are stripped before writing (preserving literal \\u0000 and normal fields) because Postgres computes the
// source column from data and rejects U+0000 with SQLSTATE 22P05. Invalid JSON and NUL in object keys are still
// rejected (ErrSettingJSONBNULKey).
func (d *DB) PutInboxItem(ctx context.Context, id string, data []byte, updatedAt time.Time, doneAt *time.Time) error {
	data, err := sanitizeSettingJSONB("inbox_items "+id, data)
	if err != nil {
		return err
	}
	return d.fencedWrite(ctx, "inbox_items", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, putInboxItemSQL, id, data, updatedAt, doneAt)
		return err
	})
}

// InboxRow is one inbox item for PutInboxItems.
type InboxRow struct {
	ID        string
	Data      []byte
	UpdatedAt time.Time
	DoneAt    *time.Time
}

// PutInboxItems stores inbox items in one round trip and one transaction: when one fails none is stored.
func (d *DB) PutInboxItems(ctx context.Context, rows []InboxRow) error {
	if len(rows) == 0 {
		return nil
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		return WriteInboxItems(ctx, tx, rows)
	})
}

// WriteInboxItems lets the Inbox commit source receipts in the same transaction as its rows.
// Each row's JSON string values are sanitized of NUL bytes and \u0000 / \U0000 escapes before queueing;
// object keys containing NUL fail closed with ErrSettingJSONBNULKey and abort the transaction.
func WriteInboxItems(ctx context.Context, tx pgx.Tx, rows []InboxRow) error {
	if err := checkFencedWriterTx(ctx, tx, "inbox_items"); err != nil {
		return err
	}
	var batch pgx.Batch
	for _, row := range rows {
		data, err := sanitizeSettingJSONB("inbox_items "+row.ID, row.Data)
		if err != nil {
			return err
		}
		batch.Queue(putInboxItemSQL, row.ID, data, row.UpdatedAt, row.DoneAt)
	}
	return tx.SendBatch(ctx, &batch).Close()
}

// PutConversationInboxItems commits an assistant post only while its source
// conversation is available. The ledger's shared lock and the Inbox write use
// the same transaction and connection, including across overlapping managers.
// Previously committed derived rows are retained when their source is deleted.
func (d *DB) PutConversationInboxItems(ctx context.Context, machine, session string, rows []InboxRow) error {
	if len(rows) == 0 {
		return nil
	}
	return d.fencedWriteTx(ctx, "inbox_items", func(ctx context.Context, tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, machine, session); err != nil {
			return err
		}
		return WriteInboxItems(ctx, tx, rows)
	})
}

// deleteInboxSourceSQL finds a source's rows through inbox_items_source: source is the item's, kept by Postgres (0471),
// so the delete reads no document. data->>'source' read every row's JSON (the done ones kept as history included).
const deleteInboxSourceSQL = `DELETE FROM inbox_items WHERE id = ANY($1) OR source = $2 RETURNING id`

// HasInboxSource checks both active and historical Inbox rows after deletion.
func (d *DB) HasInboxSource(ctx context.Context, source string) (bool, error) {
	var found bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM inbox_items WHERE source=$1)`, source).Scan(&found)
	return found, err
}

// DeleteInboxSource removes a source's inbox items for good (the user deleted its data): ids (the items the manager
// holds) and every other row whose item has that source, the done ones kept as history included. It returns the ids
// of the rows it deleted.
func (d *DB) DeleteInboxSource(ctx context.Context, source string, ids []string) ([]string, error) {
	var deleted []string
	err := d.fencedWrite(ctx, "inbox_items", func(ctx context.Context, q writerFenceQuerier) error {
		rows, err := q.Query(ctx, deleteInboxSourceSQL, ids, source)
		if err != nil {
			return err
		}
		deleted, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, err
	}
	return deleted, nil
}

// PurgeInboxItems deletes the items done before doneBefore (the history kept is over) and says how many went.
func (d *DB) PurgeInboxItems(ctx context.Context, doneBefore time.Time) (int64, error) {
	var purged int64
	err := d.fencedWrite(ctx, "inbox_items", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `DELETE FROM inbox_items WHERE done_at < $1`, doneBefore)
		if err != nil {
			return err
		}
		purged = tag.RowsAffected()
		return nil
	})
	return purged, err
}

// inboxItemsSQL has no ORDER BY: the manager keys what it loads by id, so the order was never used, and the sort cost
// the start read a Sort node over every row.
const inboxItemsSQL = `SELECT data FROM inbox_items WHERE done_at IS NULL OR done_at >= $1`

// InboxItems reads each open item and each one done since doneSince as owned byte slices,
// closes the underlying pgx.Rows to return the connection to the pool BEFORE invoking each,
// and stops on the first error returned by each. Holding zero pool connections during the
// callback prevents same-pool re-entry deadlocks under MaxConns=1 (#18578).
func (d *DB) InboxItems(ctx context.Context, doneSince time.Time, each func(raw []byte) error) error {
	rows, err := d.pool.Query(ctx, inboxItemsSQL, doneSince)
	if err != nil {
		return err
	}
	var items [][]byte
	for rows.Next() {
		items = append(items, bytes.Clone(rows.RawValues()[0]))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, raw := range items {
		if err := each(raw); err != nil {
			return err
		}
	}
	return nil
}

// LarkxPeerUserForChat resolves the other person's numeric user id for a
// larkx direct chat from the inbox projection's connector tags (the same
// sender/chat ids the LarkAgentX extension records). It backs the
// same-source send guard's larkx_send_dm match. Only kind='dm' items are
// consulted: a group/mention chat also carries a "sender" tag (the message's
// author), but that person is not the chat's DM peer, so using it would let a
// group turn wrongly refuse a direct message to that member. It returns
// found=false when no larkx DM inbox item names that chat; callers then fail
// open to the normal gate.
func (d *DB) LarkxPeerUserForChat(ctx context.Context, chatID string) (string, bool, error) {
	if chatID == "" {
		return "", false, nil
	}
	// The tags column is a JSON array: containment needs a one-element array
	// on the right; a bare object does not match an object element of an array.
	chatTag, _ := json.Marshal([]map[string]string{{"key": "chat", "value": chatID}})
	var data []byte
	err := d.pool.QueryRow(ctx,
		`SELECT data FROM inbox_items
		 WHERE source = 'larkx' AND data->>'kind' = 'dm'
		   AND (data->'connector'->'tags')::jsonb @> $1::jsonb
		 ORDER BY updated_at DESC LIMIT 1`, string(chatTag)).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var item struct {
		Connector struct {
			Tags []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"tags"`
		} `json:"connector"`
	}
	if err := json.Unmarshal(data, &item); err != nil {
		return "", false, err
	}
	for _, tag := range item.Connector.Tags {
		if tag.Key == "sender" && tag.Value != "" {
			return tag.Value, true, nil
		}
	}
	return "", false, nil
}

// storedInboxSourcesSQL steps through inbox_items_source one distinct source at a time: a probe for each source, not a
// read of every retained item.
const storedInboxSourcesSQL = `WITH RECURSIVE s(source) AS (
		(SELECT source FROM inbox_items WHERE source IS NOT NULL ORDER BY source LIMIT 1)
		UNION ALL
		SELECT n.source FROM s CROSS JOIN LATERAL (
			SELECT i.source FROM inbox_items i WHERE i.source > s.source ORDER BY i.source LIMIT 1) n
	) SELECT source FROM s ORDER BY source`

// storedInboxSourceLabelsSQL steps through the partial index inbox_items_source_label the same way.
const storedInboxSourceLabelsSQL = `WITH RECURSIVE l(label, source) AS (
		(SELECT data->>'source_label', source FROM inbox_items
			WHERE (data->>'source_label') <> '' AND source IS NOT NULL
			ORDER BY data->>'source_label', source LIMIT 1)
		UNION ALL
		SELECT n.label, n.source FROM l CROSS JOIN LATERAL (
			SELECT i.data->>'source_label' AS label, i.source FROM inbox_items i
			WHERE (i.data->>'source_label') <> '' AND i.source IS NOT NULL
				AND (i.data->>'source_label', i.source) > (l.label, l.source)
			ORDER BY i.data->>'source_label', i.source LIMIT 1) n
	) SELECT source, label FROM l`

// StoredInboxSources lists the distinct source ids of every retained item, open and completed. The source index lets
// Postgres answer without decoding item JSON or returning every history row; the assistant turns the ids into its
// typed source-presence projection.
func (d *DB) StoredInboxSources(ctx context.Context) ([]string, error) {
	rows, err := d.pool.Query(ctx, storedInboxSourcesSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// InboxSourceLabel is a label attached to a retained Inbox source.
type InboxSourceLabel struct {
	Source string
	Label  string
}

func (d *DB) StoredInboxSourceLabels(ctx context.Context) ([]InboxSourceLabel, error) {
	rows, err := d.pool.Query(ctx, storedInboxSourceLabelsSQL)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[InboxSourceLabel])
}

// RecentInboxItems returns up to limit (1..200) raw inbox_items payloads for sources updated at or
// after since, newest first (tie-broken by id DESC), excluding visibility_excluded, merged members
// and merged/undone survivors (whose combined context/preview can contain text from other chats,
// sources, or accounts), and bot/bot_handoff items. When targetForms is non-empty, SQL filters to
// items targeting one of targetForms before applying LIMIT so high-volume unrelated chats cannot
// starve the target chat.
// Note: inbox_items_source narrows by source (acting as a bitmap/seq scan on high-cardinality
// sources), so callers must still enforce a short context timeout and fail open.
func (d *DB) RecentInboxItems(ctx context.Context, sources, targetForms []string, since time.Time, limit int) ([][]byte, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 200)
	if targetForms == nil {
		targetForms = []string{}
	}
	rows, err := d.pool.Query(ctx, `SELECT data FROM inbox_items
		WHERE source = ANY($1)
		  AND updated_at >= $2
		  AND COALESCE(data->>'visibility_excluded', '') <> 'true'
		  AND COALESCE(data->>'merged_into', '') = ''
		  AND COALESCE(data->>'pre_merge_tier', '') = ''
		  AND COALESCE(data->>'merge_title', '') = ''
		  AND COALESCE(data->>'title_by', '') <> 'merged'
		  AND CASE
		        WHEN data->'merged_from' IS NULL OR json_typeof(data->'merged_from') = 'null' THEN 0
		        WHEN json_typeof(data->'merged_from') = 'array' THEN json_array_length(data->'merged_from')
		        ELSE 1
		      END = 0
		  AND CASE
		        WHEN data->'visibility_content_refs' IS NULL OR json_typeof(data->'visibility_content_refs') = 'null' THEN 0
		        WHEN json_typeof(data->'visibility_content_refs') = 'array' THEN json_array_length(data->'visibility_content_refs')
		        ELSE 1
		      END = 0
		  AND CASE
		        WHEN data->'reply_content_sources' IS NULL OR json_typeof(data->'reply_content_sources') = 'null' THEN FALSE
		        WHEN json_typeof(data->'reply_content_sources') = 'array' THEN (
		          json_array_length(data->'reply_content_sources') > 1
		          OR EXISTS (
		            SELECT 1 FROM json_array_elements_text(data->'reply_content_sources') AS s(val)
		            WHERE btrim(s.val) <> '' AND btrim(s.val) <> COALESCE(data->>'source', '')
		          )
		        )
		        ELSE TRUE
		      END = FALSE
		  AND CASE
		        WHEN data->'chain' IS NULL OR json_typeof(data->'chain') = 'null' THEN FALSE
		        WHEN json_typeof(data->'chain') = 'array' THEN EXISTS (
		          SELECT 1 FROM json_array_elements(data->'chain') AS c
		          WHERE json_typeof(c) = 'object' AND c->>'kind' = 'merged'
		        )
		        ELSE TRUE
		      END = FALSE
		  AND COALESCE(data->>'kind', '') NOT IN ('bot', 'bot_handoff')
		  AND (
		    COALESCE(cardinality($3::text[]), 0) = 0
		    OR data->'lark'->>'feed_id' = ANY($3)
		    OR data->'mail'->>'thread' = ANY($3)
		    OR data->'connector'->>'thread' = ANY($3)
		    OR (
		      split_part(COALESCE(data->'connector'->>'thread', ''), ':', 2) = 'chat'
		      AND split_part(COALESCE(data->'connector'->>'thread', ''), ':', 3) = ANY($3)
		    )
		    OR (
		      json_typeof(data->'connector'->'tags') = 'array'
		      AND EXISTS (
		        SELECT 1 FROM json_array_elements(data->'connector'->'tags') AS t
		        WHERE t->>'key' = 'chat' AND t->>'value' = ANY($3)
		      )
		    )
		  )
		ORDER BY updated_at DESC, id DESC
		LIMIT $4`, sources, since, targetForms, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]byte
	for rows.Next() {
		out = append(out, bytes.Clone(rows.RawValues()[0]))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DoneInboxItemsByID returns the done items stored under ids (the history, whether the manager holds them or not); an
// id with no row, or an open one, has none.
func (d *DB) DoneInboxItemsByID(ctx context.Context, ids []string) ([][]byte, error) {
	rows, err := d.pool.Query(ctx, `SELECT data FROM inbox_items WHERE id = ANY($1) AND done_at IS NOT NULL`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[[]byte])
}

// InboxDoneQuery is one page of the done items (DoneInboxItems).
type InboxDoneQuery struct {
	// Before and BeforeID are where the page starts: the items done before Before, or at Before with an id below
	// BeforeID (the last item of the page before). Zero Before: from the newest.
	Before   time.Time
	BeforeID string
	Limit    int
	// Connectors includes the connectors' items (an item with a connector block, GitHub's…).
	Connectors bool
	InboxSourceFilter
}

type InboxSourceFilter struct {
	Source      string
	SourceLabel string
}

func (f InboxSourceFilter) Matches(source, label string) bool {
	return (f.Source == "" || f.Source == source) && (f.SourceLabel == "" || f.SourceLabel == label)
}

// The done items, newest first. The order and the cursor are (done_at, id), not done_at alone: a bulk action files
// many items at one instant, and a page ending among them would repeat or skip the rest. inbox_items_open is
// (done_at, id) (0471) and serves both: an index scan backwards from the cursor, in the page's order. data is json
// (0471), hence json_typeof; a build from before 0471 still runs its jsonb_typeof through the migration's shim.
const (
	doneInboxItemsSQL = `SELECT id, data, updated_at, done_at FROM inbox_items
	WHERE done_at IS NOT NULL AND ($1 OR json_typeof(data->'connector') IS DISTINCT FROM 'object')
	AND ($3 = '' OR source = $3) AND ($4 = '' OR ((data->>'source_label') <> '' AND data->>'source_label' = $4))
	ORDER BY done_at DESC, id DESC LIMIT $2`
	doneInboxItemsBeforeSQL = `SELECT id, data, updated_at, done_at FROM inbox_items
	WHERE (done_at, id) < ($3, $4) AND ($1 OR json_typeof(data->'connector') IS DISTINCT FROM 'object')
	AND ($5 = '' OR source = $5) AND ($6 = '' OR ((data->>'source_label') <> '' AND data->>'source_label' = $6))
	ORDER BY done_at DESC, id DESC LIMIT $2`
)

// InboxDay is how many done items one calendar day has (DoneInboxDays).
type InboxDay struct {
	Day   string `json:"day"` // YYYY-MM-DD in the zone asked for
	Count int    `json:"count"`
}

// doneInboxDaysSQL counts the done items kept per calendar day in the zone $1, newest day first. done_at is timestamptz,
// so AT TIME ZONE gives the day's wall-clock time there. With the connectors' items ($2) it reads only done_at, from
// inbox_items_open; without them, each done row's connector, as the history's pages do.
const doneInboxDaysSQL = `SELECT to_char(done_at AT TIME ZONE $1, 'YYYY-MM-DD') AS day, count(*) FROM inbox_items
	WHERE done_at IS NOT NULL AND ($2 OR json_typeof(data->'connector') IS DISTINCT FROM 'object')
	GROUP BY day ORDER BY day DESC`

// DoneInboxDays counts the done items kept per calendar day in zone (an IANA name the caller has checked), newest
// day first; days with none are left out.
func (d *DB) DoneInboxDays(ctx context.Context, zone string, connectors bool) ([]InboxDay, error) {
	rows, err := d.pool.Query(ctx, doneInboxDaysSQL, zone, connectors)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (InboxDay, error) {
		var day InboxDay
		err := row.Scan(&day.Day, &day.Count)
		return day, err
	})
}

// DoneInboxItems returns one page of the done items kept (q), newest done first.
func (d *DB) DoneInboxItems(ctx context.Context, q InboxDoneQuery) ([]InboxRow, error) {
	var rows pgx.Rows
	var err error
	if q.Before.IsZero() {
		rows, err = d.pool.Query(ctx, doneInboxItemsSQL, q.Connectors, q.Limit, q.Source, q.SourceLabel)
	} else {
		rows, err = d.pool.Query(ctx, doneInboxItemsBeforeSQL, q.Connectors, q.Limit, q.Before, q.BeforeID, q.Source, q.SourceLabel)
	}
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (InboxRow, error) {
		var r InboxRow
		err := row.Scan(&r.ID, &r.Data, &r.UpdatedAt, &r.DoneAt)
		return r, err
	})
}
