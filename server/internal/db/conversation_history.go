package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

var ErrConversationHistoryChanged = errors.New("conversation history changed during read")

// ConversationHistory is durable source coverage, separate from payload completeness.
// TailSeq is nil until a runtime page proves the current end (including an empty history).
type ConversationHistory struct {
	MachineID, SessionID, History string
	Revision                      int64
	Coverage                      []logwire.Range
	TailSeq                       *int
	Summary                       string
	SummaryKnown                  bool
	// Navigation projection state for the lightweight read model.
	NavigationHistory  string
	NavigationCoverage []logwire.Range
	ClearFloorSeq      *int
}

// ConversationPage is an unfolded source page. ExpectedHistory is a compare-and-swap
// fence read before fetching: a late fetch cannot resurrect an abandoned generation.
// ObservedTailSeq, when non-nil, is the tail_seq the same-generation write was based on:
// the transaction rejects the page with ErrConversationHistoryChanged if the stored row
// already advanced its tail_seq past it. A same-generation tail write never lowers the
// stored tail_seq.
type ConversationPage struct {
	MachineID, SessionID, History, ExpectedHistory string
	Revision                                       int64
	FromSeq, ThroughSeq                            int
	Tail                                           bool
	ObservedTailSeq                                *int
	ClearFloorSeq                                  *int
	Items                                          []proto.Item
}

func (d *DB) ConversationHistory(ctx context.Context, machine, session string) (*ConversationHistory, error) {
	var h ConversationHistory
	var coverage, navCoverage, summary []byte
	err := d.pool.QueryRow(ctx, `SELECT machine_id,session_id,history,revision,coverage,tail_seq,nav_history,nav_coverage,nav_clear_floor,summary,summary_known
		FROM conversation_histories WHERE machine_id=$1 AND session_id=$2`, machine, session).
		Scan(&h.MachineID, &h.SessionID, &h.History, &h.Revision, &coverage, &h.TailSeq,
			&h.NavigationHistory, &navCoverage, &h.ClearFloorSeq, &summary, &h.SummaryKnown)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h.Summary = string(summary)
	if err = json.Unmarshal(coverage, &h.Coverage); err != nil {
		return nil, err
	}
	err = json.Unmarshal(navCoverage, &h.NavigationCoverage)
	return &h, err
}

type preparedConversationItem struct {
	id          string
	seq         int
	payload     []byte
	complete    bool
	sourceBytes int
	position    int
	nav         logwire.NavigationRow
}

// prepareConversationPageRows validates, bounds, and JSON-marshals every item before
// acquiring a pooled connection or row lock inside PutConversationPage.
func prepareConversationPageRows(p ConversationPage) ([]preparedConversationItem, bool, error) {
	if p.MachineID == "" || p.SessionID == "" || len(p.History) > 512 || p.FromSeq < 0 || p.ThroughSeq < p.FromSeq ||
		(p.ObservedTailSeq != nil && *p.ObservedTailSeq < 0) || (p.ClearFloorSeq != nil && *p.ClearFloorSeq < 0) {
		return nil, false, errors.New("invalid conversation page")
	}
	prepared := make([]preparedConversationItem, 0, len(p.Items))
	positions := make(map[int]int, len(p.Items))
	hasCompact := false
	for _, it := range p.Items {
		if it.Seq <= p.FromSeq || it.Seq > p.ThroughSeq || it.Fold != nil {
			return nil, false, errors.New("conversation page contains an out-of-range or folded item")
		}
		row, err := logread.Bound(it)
		if err != nil {
			return nil, false, err
		}
		raw, err := json.Marshal(row.Item)
		if err != nil {
			return nil, false, err
		}
		if row.Item.Compact != nil {
			hasCompact = true
		}
		pos := positions[row.Item.Seq]
		positions[row.Item.Seq] = pos + 1
		prepared = append(prepared, preparedConversationItem{
			id:          row.Item.ID,
			seq:         row.Item.Seq,
			payload:     raw,
			complete:    row.Complete,
			sourceBytes: row.SourceBytes,
			position:    pos,
			nav:         transcript.NavigationRow(row, pos),
		})
	}
	return prepared, hasCompact, nil
}

// sameGenerationTailFence rejects a same-generation page whose observed tail was already overtaken, and any
// same-generation tail write that would move the stored tail_seq backwards. It runs inside the row-locked write
// transaction so concurrent managers cannot race between a read and the tail update. Non-tail backfills are not
// fenced by their range.
func sameGenerationTailFence(storedTail *int, p ConversationPage) error {
	if storedTail == nil {
		return nil
	}
	if p.ObservedTailSeq != nil && *storedTail > *p.ObservedTailSeq {
		return ErrConversationHistoryChanged
	}
	if p.Tail && p.ThroughSeq < *storedTail {
		return ErrConversationHistoryChanged
	}
	return nil
}

// reconcileSameGenerationRevision merges a page's revision into an existing same-generation history row.
// Non-tail older or zero-revision backfills never downgrade the stored revision or clear its verified tail_seq,
// while stale tail writes are still rejected with ErrConversationHistoryChanged.
func reconcileSameGenerationRevision(storedRev, pageRev int64, pageTail bool, storedTail *int) (int64, *int, error) {
	if pageTail && pageRev != 0 && storedRev != 0 && pageRev < storedRev {
		return 0, nil, ErrConversationHistoryChanged
	}
	nextRev := max(pageRev, storedRev)
	nextTail := storedTail
	if nextRev != storedRev {
		nextTail = nil // the old end is no proof of the new end
	}
	return nextRev, nextTail, nil
}

// PutConversationPage atomically stores bounded items and coverage, fencing both
// concurrent deletion and generation replacement across manager processes.
func (d *DB) PutConversationPage(ctx context.Context, p ConversationPage) error {
	prepared, hasCompact, err := prepareConversationPageRows(p)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, p.MachineID, p.SessionID); err != nil {
			return err
		}
		inserted, err := tx.Exec(ctx, `INSERT INTO conversation_histories(machine_id,session_id)
			VALUES($1,$2) ON CONFLICT DO NOTHING`, p.MachineID, p.SessionID)
		if err != nil {
			return err
		}
		var old string
		var revision int64
		var coverage []byte
		var tail *int
		var navHistory string
		var navCoverageRaw []byte
		var navClearFloor *int
		var navBackfillSeq, navBackfillPos int
		var navBackfillItem string
		var navBackfillDone bool
		if err := tx.QueryRow(ctx, `SELECT history,revision,coverage,tail_seq,nav_history,nav_coverage,nav_clear_floor,
			nav_backfill_seq,nav_backfill_position,nav_backfill_item,nav_backfill_done
			FROM conversation_histories WHERE machine_id=$1 AND session_id=$2 FOR UPDATE`, p.MachineID, p.SessionID).
			Scan(&old, &revision, &coverage, &tail, &navHistory, &navCoverageRaw, &navClearFloor,
				&navBackfillSeq, &navBackfillPos, &navBackfillItem, &navBackfillDone); err != nil {
			return err
		}
		if old != p.ExpectedHistory {
			return ErrConversationHistoryChanged
		}
		var ranges, navCoverage []logwire.Range
		if err := json.Unmarshal(coverage, &ranges); err != nil {
			return err
		}
		if err := json.Unmarshal(navCoverageRaw, &navCoverage); err != nil {
			return err
		}
		nextRevision := p.Revision
		generationChanged := old != p.History
		if generationChanged {
			if p.FromSeq != 0 && inserted.RowsAffected() == 0 {
				return ErrConversationHistoryChanged // fetch the replacement from its beginning
			}
			if _, err := tx.Exec(ctx, `DELETE FROM conversation_items WHERE machine_id=$1 AND session_id=$2`, p.MachineID, p.SessionID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM conversation_navigation_items WHERE machine_id=$1 AND session_id=$2`, p.MachineID, p.SessionID); err != nil {
				return err
			}
			ranges, tail = nil, nil
			if _, err := tx.Exec(ctx, `UPDATE conversation_histories SET summary='',summary_known=false WHERE machine_id=$1 AND session_id=$2`, p.MachineID, p.SessionID); err != nil {
				return err
			}
			navHistory = p.History
			navCoverage = nil
			navClearFloor = nil
			navBackfillSeq, navBackfillPos, navBackfillItem = 0, 0, ""
			navBackfillDone = true
		} else {
			if err := sameGenerationTailFence(tail, p); err != nil {
				return err
			}
			nextRevision, tail, err = reconcileSameGenerationRevision(revision, p.Revision, p.Tail, tail)
			if err != nil {
				return err
			}
			if navHistory != p.History {
				// Older durable histories predate the projection: reset it for this generation and
				// let bounded lazy backfill cover rows written before the upgrade.
				if _, err := tx.Exec(ctx, `DELETE FROM conversation_navigation_items WHERE machine_id=$1 AND session_id=$2`, p.MachineID, p.SessionID); err != nil {
					return err
				}
				navHistory = p.History
				navCoverage = nil
				navClearFloor = nil
				navBackfillSeq, navBackfillPos, navBackfillItem = 0, 0, ""
				navBackfillDone = inserted.RowsAffected() > 0
			}
		}
		if p.ClearFloorSeq != nil {
			floor := *p.ClearFloorSeq
			if navClearFloor == nil || floor > *navClearFloor {
				v := floor
				navClearFloor = &v
			}
		}
		ranges = logread.MergeRanges(ranges, logwire.Range{From: p.FromSeq, Through: p.ThroughSeq})
		if len(ranges) > 128 {
			return errors.New("too many disjoint conversation ranges; synchronize the missing prefix")
		}
		if p.Tail {
			end := p.ThroughSeq
			tail = &end
		}
		if !generationChanged && p.Tail && p.FromSeq == 0 {
			// A full tail rewrite proves the current end and may retract stored rows. A page can
			// still be a partial suffix (one that omits older stored items), and a same-tail replay
			// is indistinguishable from a truncation by content alone, so only treat the omitted
			// in-range rows as retracted when the page starts at the earliest stored item. Stored
			// items, projection rows and both coverage ranges move together so full and projected
			// reads agree and backfill cannot resurrect rows.
			itemIDs := make([]string, 0, len(prepared))
			minSeq := 0
			for _, row := range prepared {
				itemIDs = append(itemIDs, row.id)
				if minSeq == 0 || row.seq < minSeq {
					minSeq = row.seq
				}
			}
			var earliest int
			if err := tx.QueryRow(ctx, `SELECT coalesce(min(seq),0) FROM conversation_items
				WHERE machine_id=$1 AND session_id=$2`, p.MachineID, p.SessionID).Scan(&earliest); err != nil {
				return err
			}
			fullSnapshot := len(prepared) > 0 && (earliest == 0 || minSeq <= earliest)
			var deletedItems int64
			if fullSnapshot {
				tag, err := tx.Exec(ctx, `DELETE FROM conversation_items
					WHERE machine_id=$1 AND session_id=$2
					AND (seq > $3 OR (seq <= $3 AND NOT (item_id = ANY($4::text[]))))`,
					p.MachineID, p.SessionID, p.ThroughSeq, itemIDs)
				if err != nil {
					return err
				}
				deletedItems = tag.RowsAffected()
			} else {
				tag, err := tx.Exec(ctx, `DELETE FROM conversation_items
					WHERE machine_id=$1 AND session_id=$2 AND seq > $3`,
					p.MachineID, p.SessionID, p.ThroughSeq)
				if err != nil {
					return err
				}
				deletedItems = tag.RowsAffected()
			}
			if fullSnapshot {
				if _, err := tx.Exec(ctx, `DELETE FROM conversation_navigation_items
					WHERE machine_id=$1 AND session_id=$2 AND history=$3
					AND (seq > $4 OR (seq <= $4 AND NOT (item_id = ANY($5::text[]))))`,
					p.MachineID, p.SessionID, p.History, p.ThroughSeq, itemIDs); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(ctx, `DELETE FROM conversation_navigation_items
					WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND seq > $4`,
					p.MachineID, p.SessionID, p.History, p.ThroughSeq); err != nil {
					return err
				}
			}
			ranges = trimNavigationRanges(ranges, p.ThroughSeq)
			navCoverage = trimNavigationRanges(navCoverage, p.ThroughSeq)
			if deletedItems > 0 {
				if _, err := tx.Exec(ctx, `UPDATE conversation_histories SET summary='',summary_known=false
					WHERE machine_id=$1 AND session_id=$2`, p.MachineID, p.SessionID); err != nil {
					return err
				}
			}
		}
		navCoverage = logread.MergeRanges(navCoverage, logwire.Range{From: p.FromSeq, Through: p.ThroughSeq})
		b := &pgx.Batch{}
		if hasCompact {
			b.Queue(`UPDATE conversation_histories SET summary='',summary_known=false WHERE machine_id=$1 AND session_id=$2`, p.MachineID, p.SessionID)
		}
		// A row equal to the stored one is not written again: a sweep re-reading a page the database already holds
		// (some runtimes answer every probe with its last items) otherwise rewrote each row, a dead tuple and WAL
		// every time, about a hundred rows a second on a hub with a few such conversations open.
		for _, row := range prepared {
			b.Queue(`INSERT INTO conversation_items(machine_id,session_id,item_id,seq,payload,complete,source_bytes,position)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(machine_id,session_id,item_id) DO UPDATE
				SET seq=EXCLUDED.seq,payload=EXCLUDED.payload,complete=EXCLUDED.complete,source_bytes=EXCLUDED.source_bytes,position=EXCLUDED.position
				WHERE (NOT conversation_items.complete OR EXCLUDED.complete)
				AND (conversation_items.seq,conversation_items.payload,conversation_items.complete,conversation_items.source_bytes,conversation_items.position)
					IS DISTINCT FROM (EXCLUDED.seq,EXCLUDED.payload,EXCLUDED.complete,EXCLUDED.source_bytes,EXCLUDED.position)`,
				p.MachineID, p.SessionID, row.id, row.seq, row.payload, row.complete, row.sourceBytes, row.position)
			queueNavigationUpsert(b, p.MachineID, p.SessionID, p.History, row.nav, row.complete)
		}
		// The checkpoint tuple fences readers across short snapshots. An
		// in-place item correction can change the contents without extending coverage.
		changed := false
		for _, q := range b.QueuedQueries {
			q.Exec(func(tag pgconn.CommandTag) error {
				changed = changed || tag.RowsAffected() > 0
				return nil
			})
		}
		if b.Len() > 0 {
			if err := tx.SendBatch(ctx, b).Close(); err != nil {
				return err
			}
		}
		if navClearFloor != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM conversation_navigation_items
				WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND seq <= $4`, p.MachineID, p.SessionID, p.History, *navClearFloor); err != nil {
				return err
			}
		}
		raw, err := json.Marshal(ranges)
		if err != nil {
			return err
		}
		navRaw, err := json.Marshal(navCoverage)
		if err != nil {
			return err
		}
		if navCoverage == nil {
			navRaw = []byte("[]")
		}
		// Likewise the checkpoint: a page that proves nothing new leaves the row (and its updated_at) as it is.
		_, err = tx.Exec(ctx, `UPDATE conversation_histories SET history=$3,revision=$4,coverage=$5,tail_seq=$6,
			nav_history=$7,nav_coverage=$8,nav_clear_floor=$9,nav_backfill_seq=$10,nav_backfill_position=$11,
			nav_backfill_item=$12,nav_backfill_done=$13,updated_at=now()
			WHERE machine_id=$1 AND session_id=$2
			AND ($14 OR (history,revision,coverage,tail_seq,nav_history,nav_coverage,nav_clear_floor,
				nav_backfill_seq,nav_backfill_position,nav_backfill_item,nav_backfill_done)
			 IS DISTINCT FROM ($3::text,$4::bigint,$5::jsonb,$6::integer,$7::text,$8::jsonb,$9::integer,
				$10::integer,$11::integer,$12::text,$13::boolean))`,
			p.MachineID, p.SessionID, p.History, nextRevision, raw, tail,
			navHistory, navRaw, navClearFloor, navBackfillSeq, navBackfillPos, navBackfillItem, navBackfillDone, changed)
		return err
	})
}

// ConversationHistoryStats exposes aggregate capacity evidence, never message text or session IDs.
type ConversationHistoryStats struct {
	Conversations int64 `json:"conversations"`
	Items         int64 `json:"items"`
	PayloadBytes  int64 `json:"payload_bytes"`
	Incomplete    int64 `json:"incomplete"`
	SummaryBytes  int64 `json:"summary_bytes"`
}

func (d *DB) ConversationHistoryStats(ctx context.Context) (ConversationHistoryStats, error) {
	var out ConversationHistoryStats
	err := d.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM conversation_histories),count(*),
		coalesce(sum(octet_length(payload)),0),count(*) FILTER (WHERE NOT complete),
		(SELECT coalesce(sum(octet_length(summary)),0) FROM conversation_histories) FROM conversation_items`).
		Scan(&out.Conversations, &out.Items, &out.PayloadBytes, &out.Incomplete, &out.SummaryBytes)
	return out, err
}

// conversationItemsQuery selects up to $6 rows of ($4,$5] from the newest or the oldest end, widened to whole
// sequence groups: one runtime line can contain many blocks.
//
// The rows picked are always one contiguous run of sequence numbers, so the page is everything between the first
// and last picked seq. The bounds are computed once (a materialized CTE read through scalar subqueries, which
// Postgres runs as init plans) and the page is a single index range scan on conversation_items_sequence.
//
// It used to be `seq IN (SELECT seq FROM selected)` with the CTE inlined. When the table's statistics did not know a
// conversation (a session created after the last ANALYZE: every new segment of a logical conversation after an
// engine switch) or its newest sequence numbers (a busy conversation outgrowing the histogram), Postgres estimated a
// handful of rows and chose a nested-loop semi join that re-ran the LIMIT subquery for every row in the range:
// tens of millions of rows compared, 19 s for the newest 80 rows of a 30,000-line conversation and over the hub's
// 29.5 s deadline for larger pages, so /items answered 502 before the node was ever asked (#19453).
func conversationItemsQuery(newest bool) string {
	order := "ASC"
	if newest {
		order = "DESC"
	}
	return fmt.Sprintf(`WITH bounds AS MATERIALIZED (
		SELECT min(s.seq) AS lo, max(s.seq) AS hi FROM (
			SELECT i.seq FROM conversation_items i JOIN conversation_histories h USING(machine_id,session_id)
			WHERE i.machine_id=$1 AND i.session_id=$2 AND h.history=$3 AND i.seq>$4 AND i.seq<=$5
			ORDER BY i.seq %s,i.position %s,i.item_id LIMIT $6
		) s
	) SELECT payload,complete,source_bytes FROM conversation_items i
		WHERE i.machine_id=$1 AND i.session_id=$2 AND i.seq>$4 AND i.seq<=$5
		AND i.seq>=(SELECT lo FROM bounds) AND i.seq<=(SELECT hi FROM bounds)
		ORDER BY i.seq,i.position,i.item_id`, order, order)
}

// ConversationItems returns bounded ordered rows of the expected generation.
// A changed generation is an error, never a mixture of old and new items.
func (d *DB) ConversationItems(ctx context.Context, machine, session, history string, after, through, limit int, newest bool) ([]logwire.Item, error) {
	if limit <= 0 || limit > 10000 {
		return nil, errors.New("conversation item limit must be between 1 and 10000")
	}
	// Large callers may request thousands of bodies. Bound the extra raw
	// buffer per snapshot and advance only across whole source lines.
	const batchLimit = 256
	query := conversationItemsQuery(newest)
	var checkpoint string
	var out []logwire.Item
	for len(out) < limit {
		n := min(batchLimit, limit-len(out))
		batch, err := d.readConversationPage(ctx, machine, session, history, &checkpoint, query, machine, session, history, after, through, n)
		if err != nil {
			return nil, err
		}
		if len(out) == 0 && (len(batch) < n || len(batch) >= limit) {
			return batch, nil
		}
		if newest {
			slices.Reverse(batch)
		}
		out = append(out, batch...)
		if len(batch) < n {
			break
		}
		last := batch[len(batch)-1].Item.Seq
		if newest {
			through = last - 1
		} else {
			after = last
		}
		if through <= after {
			break
		}
	}
	if newest {
		slices.Reverse(out)
	}
	return out, ctx.Err()
}

// readConversationPage holds the snapshot just for the checkpoint and the
// query. A correction between pages invalidates the result even when the
// history identifier is unchanged.
func (d *DB) readConversationPage(ctx context.Context, machine, session, history string, checkpoint *string, query string, args ...any) ([]logwire.Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var stored logread.StoredItems
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var current, version string
		if err := tx.QueryRow(ctx, `SELECT history,xmin::text || ctid::text FROM conversation_histories
			WHERE machine_id=$1 AND session_id=$2`, machine, session).Scan(&current, &version); err != nil {
			return err
		}
		if current != history || *checkpoint != "" && version != *checkpoint {
			return ErrConversationHistoryChanged
		}
		*checkpoint = version
		rows, err := tx.Query(ctx, query, args...)
		if err != nil {
			return err
		}
		stored, err = logread.Collect(rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	return stored.Decode(ctx)
}

// conversationHighlightsQuery selects candidates for the compact timeline, in source order.
// Keep keys, not payloads, in the CTE so a result can match a call anywhere in the range.
// Drive indexed lookups from the candidates. A semi-join can rescan the CTE per row
// when statistics do not know this conversation yet (#19453).
// Include incomplete text for the caller's safety check and legacy supervision text for
// ParseInjected. The suffix match includes namespaced tools. The transcript classifier makes the final decision.
// Postgres cannot decode escaped NULs. Replace them only in the filter, never in the returned bytes.
const conversationHighlightsQuery = `WITH meta AS MATERIALIZED (
		SELECT i.item_id, i.seq, i.position, x.kind, x.tool_use_id,
			x.kind = 'tool_use' AND x.tool_name LIKE ANY($4) AS relevant,
			(x.role = 'user' AND x.kind IN ('text','image'))
				OR (x.kind = 'text' AND (NOT i.complete OR position('persona-supervision'::bytea IN i.payload)>0))
				OR x.wake OR x.supervision_user OR x.injected IS NOT NULL OR x.fold IS NOT NULL
				OR i.item_id = ANY($6) OR (x.kind = 'tool_use' AND x.tool_use_id = ANY($5)) AS keep
		FROM conversation_items i
		CROSS JOIN LATERAL json_to_record(replace(convert_from(i.payload,'UTF8'),'\u0000','\ufffd')::json)
			AS x(role text, kind text, tool_use_id text, tool_name text, wake bool, supervision_user bool, injected json, fold json)
		WHERE i.machine_id=$1 AND i.session_id=$2 AND i.seq<=$3 AND i.seq>$7
	)
	SELECT i.payload,i.complete,i.source_bytes FROM meta m
	CROSS JOIN LATERAL (
		SELECT payload,complete,source_bytes FROM conversation_items
		WHERE machine_id=$1 AND session_id=$2 AND seq=m.seq AND position=m.position AND item_id=m.item_id LIMIT 1
	) i
	WHERE m.keep OR m.relevant OR
		(m.kind='tool_result' AND (m.tool_use_id = ANY($8::text[]) OR m.tool_use_id IN (SELECT tool_use_id FROM meta WHERE relevant)))
	ORDER BY m.seq,m.position,m.item_id`

// ConversationHighlights reads bounded batches. A replacement checkpoint
// (including a new clear floor) invalidates the entire accumulated index.
func (d *DB) ConversationHighlights(ctx context.Context, machine, session, history string, through int, pending, starred []string) (proto.UserInputIndex, error) {
	if res, err := d.ConversationNavigationIndex(ctx, machine, session, history, through, true, true, pending, starred); err == nil && res.Covered {
		return res.Index, nil
	} else if err != nil {
		return proto.UserInputIndex{}, err
	}
	tools := transcript.HighlightToolNames()
	patterns := make([]string, len(tools))
	for i, tool := range tools {
		patterns[i] = "%" + tool
	}
	// Legacy rows need a JSON filter. Use the background pool when available.
	ctx = Background(ctx)
	index := transcript.NewCompactHighlightIndex(pending, starred)
	var clearFloor *int
	var version string
	const batchLimit = 256
	relevant := make(map[string]struct{})
	after := 0
	for {
		var page logread.StoredItems
		var last, count int
		prior := slices.Collect(maps.Keys(relevant))
		first := version == ""
		err := d.withNavigationSnapshot(ctx, machine, session, history, func(tx pgx.Tx, st conversationNavigationState) error {
			if !first && st.version != version {
				return ErrConversationHistoryChanged
			}
			version = st.version
			clearFloor = st.clearFloor
			if clearFloor != nil {
				after = max(after, *clearFloor)
			}
			// Widen to a whole source line, as for ConversationItems. Seek by seq
			// instead of walking empty sequence ranges or using an offset.
			if err := tx.QueryRow(ctx, `SELECT COALESCE(max(seq),$4),count(*) FROM (
				SELECT seq FROM conversation_items WHERE machine_id=$1 AND session_id=$2
				AND seq>$3 AND seq<=$4 ORDER BY seq,position,item_id LIMIT $5) batch`,
				machine, session, after, through, batchLimit).Scan(&last, &count); err != nil {
				return err
			}
			if count < batchLimit {
				last = through
			}
			if count == 0 {
				return nil
			}
			// Fetch only results of relevant calls from this or earlier batches.
			rows, err := tx.Query(ctx, conversationHighlightsQuery, machine, session, last, patterns, pending, starred, after, prior)
			if err != nil {
				return err
			}
			page, err = logread.Collect(rows)
			return err
		})
		if err != nil {
			return proto.UserInputIndex{}, err
		}
		if err := page.AddHighlights(ctx, index, tools, relevant); err != nil {
			return proto.UserInputIndex{}, err
		}
		if last >= through {
			break
		}
		after = last
	}
	out := index.Index(history)
	// Report the floor on the fallback result exactly as the projection-hit path does, including an explicit zero
	// boundary, so presence semantics match across backfilling, incomplete-row and covered reads. The SQL already
	// excluded seq <= floor (zero excludes nothing).
	if clearFloor != nil {
		floor := *clearFloor
		out.ClearFloorSeq = &floor
	}
	return out, ctx.Err()
}

// ConversationItemsContaining returns up to limit durable items of the expected generation
// in (after, through] whose stored JSON payload contains needle, ordered newest-first.
// It scans conversation_items_sequence backwards without a join so Postgres cannot pick a
// nested-loop semi-join when table statistics lag behind a new or busy conversation.
func (d *DB) ConversationItemsContaining(ctx context.Context, machine, session, history string, after, through int, needle []byte, limit int) ([]logwire.Item, error) {
	if limit <= 0 || limit > 1000 {
		return nil, errors.New("conversation item search limit must be between 1 and 1000")
	}
	if len(needle) == 0 || through <= after {
		return nil, nil
	}
	var checkpoint string
	return d.readConversationPage(Background(ctx), machine, session, history, &checkpoint, `SELECT payload,complete,source_bytes FROM conversation_items
			WHERE machine_id=$1 AND session_id=$2 AND seq>$3 AND seq<=$4 AND position($5::bytea in payload)>0
			ORDER BY seq DESC,position DESC,item_id DESC LIMIT $6`,
		machine, session, after, through, needle, limit)
}

func dropConversationHistoryTx(ctx context.Context, tx pgx.Tx, machine, session string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM conversation_histories WHERE machine_id=$1 AND session_id=$2`, machine, session); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM conversation_branches WHERE machine_id=$1 AND session_id=$2`, machine, session)
	return err
}

// PutConversationSummary checkpoints the source engine's compaction result, without
// calling a model. Both generation and revision must still match the source read.
func (d *DB) PutConversationSummary(ctx context.Context, machine, session, history string, revision int64, summary string) error {
	return d.putConversationSummary(ctx, machine, session, history, revision, nil, summary)
}

// PutConversationSummaryAtTail also fences the summary against the exact stored tail_seq it was read at, so a
// concurrent same-generation tail append cannot let an older compaction summary verify for the newer boundary.
func (d *DB) PutConversationSummaryAtTail(ctx context.Context, machine, session, history string, revision int64, tailSeq int, summary string) error {
	return d.putConversationSummary(ctx, machine, session, history, revision, &tailSeq, summary)
}

func (d *DB) putConversationSummary(ctx context.Context, machine, session, history string, revision int64, tailSeq *int, summary string) error {
	if len(summary) > logwire.MaxItemBytes {
		return errors.New("conversation summary exceeds item limit")
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, machine, session); err != nil {
			return err
		}
		if tailSeq == nil {
			tag, err := tx.Exec(ctx, `UPDATE conversation_histories SET summary=$5,summary_known=true
				WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND revision=$4`, machine, session, history, revision, []byte(summary))
			if err == nil && tag.RowsAffected() != 1 {
				return ErrConversationHistoryChanged
			}
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE conversation_histories SET summary=$6,summary_known=true
			WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND revision=$4 AND tail_seq=$5`, machine, session, history, revision, *tailSeq, []byte(summary))
		if err == nil && tag.RowsAffected() != 1 {
			return ErrConversationHistoryChanged
		}
		return err
	})
}

// ConversationItemSummary holds lightweight per-item navigation metadata without decoding full bodies.
type ConversationItemSummary struct {
	Seq               int
	TS                time.Time
	SourceFingerprint string
}

// ConversationItemMeta fetches lightweight seq, timestamp, and source_fingerprint metadata for the named item IDs
// in a single indexed query against durable conversation_items.
func (d *DB) ConversationItemMeta(ctx context.Context, machine, session, history string, ids []string) (map[string]ConversationItemSummary, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if out, ok, err := d.conversationNavigationItemMeta(ctx, machine, session, history, ids); err != nil {
		return nil, err
	} else if ok {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT i.item_id, i.seq, i.payload
		FROM conversation_items i
		JOIN conversation_histories h USING(machine_id, session_id)
		WHERE i.machine_id = $1 AND i.session_id = $2 AND h.history = $3 AND i.item_id = ANY($4)`,
		machine, session, history, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]ConversationItemSummary, len(ids))
	for rows.Next() {
		var id string
		var seq int
		var raw []byte
		if err := rows.Scan(&id, &seq, &raw); err != nil {
			return nil, err
		}
		var meta struct {
			TS                time.Time `json:"ts"`
			SourceFingerprint string    `json:"source_fingerprint"`
		}
		_ = json.Unmarshal(raw, &meta)
		out[id] = ConversationItemSummary{Seq: seq, TS: meta.TS, SourceFingerprint: meta.SourceFingerprint}
	}
	return out, rows.Err()
}

func (d *DB) ConversationItem(ctx context.Context, machine, session, history, id string) (*logwire.Item, error) {
	var row logwire.Item
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT i.payload,i.complete,i.source_bytes FROM conversation_items i
		JOIN conversation_histories h USING(machine_id,session_id)
		WHERE i.machine_id=$1 AND i.session_id=$2 AND h.history=$3 AND i.item_id=$4`, machine, session, history, id).
		Scan(&raw, &row.Complete, &row.SourceBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = json.Unmarshal(raw, &row.Item)
	return &row, err
}
