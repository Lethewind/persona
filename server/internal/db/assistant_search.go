package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The assistant's chat search index (#6282, migrations/manager/0511_assistant_search.sql,
// docs/design/proposals/assistant-search.md "The index"): one row per message the user wrote or the assistant replied
// in the assistant's conversations, and per conversation how far it is read.
//
// The index is updated incrementally (migrations/manager/*_assistant_search_incremental.sql): every row keeps a
// content checksum and a rolling prefix hash over its conversation's rows in (seq, item_id) order, so a history-token
// change can verify the indexed prefix against the source and rewrite only from the first diverged seq. A full rebuild
// writes a staged generation beside the live index and swaps atomically once caught up.
// Rows predating the role constraint can remain stored. Exclude other roles from cursor hashes, prefix verification
// and search hits, just as the source indexer does (#33772).

// SearchItemRow is one message of a conversation as the index keeps it: Body is the text the chat shows of it, Folded
// the same after NFKC and lower case (what a search matches).
type SearchItemRow struct {
	Seq    int
	ItemID string
	Role   string
	TS     time.Time
	Body   string
	Folded string
	// Checksum is the content fingerprint of the row (SearchRowChecksum); PrefixHash is the rolling hash of the
	// conversation's rows through this one in (seq, item_id) order (SearchPrefixHash).
	Checksum   string
	PrefixHash string
}

// SearchCursorRow is how far a conversation is indexed: its transcript's history token and the last seq read.
type SearchCursorRow struct {
	MachineID  string
	SessionID  string
	History    string
	AfterSeq   int
	IndexedAt  time.Time
	PrefixHash string
}

// SearchRebuildRow is a requested or in-progress online staged rebuild: its generation, the reset count it serves,
// and when it started. It lives in assistant_search_rebuild until SwapSearchStage removes it atomically.
type SearchRebuildRow struct {
	Generation  string
	TargetReset int64
	StartedAt   time.Time
}

// ErrSearchRebuildStale is returned by SwapSearchStage when the staged rebuild it was asked to publish is no longer
// the current generation (a newer search-reindex replaced the rebuild record).
var ErrSearchRebuildStale = errors.New("db: search rebuild generation is stale")

const searchRebuildLockSQL = `SELECT pg_advisory_xact_lock(hashtext('assistant_search_rebuild')::bigint)`

func lockSearchRebuild(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, searchRebuildLockSQL)
	return err
}

// fenceSearchRebuildTx takes a shared row lock on the current rebuild record and verifies it still names the generation
// the caller is writing for. The shared lock is compatible with other stage writers but conflicts with the row update
// BeginSearchRebuild/ResetSearch perform and the FOR UPDATE lock SwapSearchStage takes, so a generation change cannot
// interleave with the fenced write: either the write commits before the rebuild is replaced (and the rebuild clears
// its staged rows), or it observes the new generation/absent record and is refused. Stage writes call this inside the
// same transaction as their page/tail mutation.
func fenceSearchRebuildTx(ctx context.Context, tx pgx.Tx, generation string) error {
	var got string
	err := tx.QueryRow(ctx, `SELECT generation FROM assistant_search_rebuild WHERE id = true FOR SHARE`).Scan(&got)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSearchRebuildStale
	}
	if err != nil {
		return err
	}
	if got != generation {
		return ErrSearchRebuildStale
	}
	return nil
}

// lockSearchRebuildRowTx takes the rebuild record's exclusive row lock before a rebuild transition clears the stage.
// Stage writers hold a FOR SHARE lock on the same row for their whole write, so this blocks until every in-flight
// fenced writer commits; only then does the caller delete stage rows, which guarantees those rows are removed instead
// of surviving a clear that ran before the writer's insert. A missing row is fine for the first rebuild (the advisory
// lock already serializes transitions, and no writer can fence against a record that does not exist).
func lockSearchRebuildRowTx(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT 1 FROM assistant_search_rebuild WHERE id = true FOR UPDATE`)
	return err
}

// SearchHitRow is a message that holds every word searched for; Hits is how many of its conversation's do.
type SearchHitRow struct {
	MachineID string
	SessionID string
	Seq       int
	ItemID    string
	Role      string
	TS        time.Time
	Body      string
	Hits      int
}

// SearchRowChecksum is the content fingerprint stored with an indexed row. The SQL migration backfill uses the same
// formula: sha256 hex of seq, item_id, role, body and folded joined by ASCII unit separator 0x1f.
func SearchRowChecksum(seq int, itemID, role, body, folded string) string {
	h := sha256.New()
	h.Write([]byte(strconv.Itoa(seq)))
	h.Write([]byte{0x1f})
	h.Write([]byte(itemID))
	h.Write([]byte{0x1f})
	h.Write([]byte(role))
	h.Write([]byte{0x1f})
	h.Write([]byte(body))
	h.Write([]byte{0x1f})
	h.Write([]byte(folded))
	return hex.EncodeToString(h.Sum(nil))
}

// SearchPrefixHash extends a conversation's rolling row hash chain with one row checksum. The SQL migration backfill
// uses the same formula: sha256 hex of prev, 0x1f and checksum (prev is empty for the first row).
func SearchPrefixHash(prev, checksum string) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte{0x1f})
	h.Write([]byte(checksum))
	return hex.EncodeToString(h.Sum(nil))
}

func searchItemRowChecksum(r SearchItemRow) string {
	if r.Checksum != "" {
		return r.Checksum
	}
	return SearchRowChecksum(r.Seq, r.ItemID, r.Role, r.Body, r.Folded)
}

// SearchConversationKey identifies one indexed conversation in SwapSearchStage's caught-up set.
type SearchConversationKey struct {
	MachineID string
	SessionID string
}

// SearchCursors returns every conversation's cursor. The prefix hash it reports is computed through the last indexed
// row with seq <= after_seq (Go-side self-heal for cursors rewound by 0514 while later rows stayed stored), so a stale
// stored prefix_hash never becomes the chain base of new incremental rows.
func (d *DB) SearchCursors(ctx context.Context) ([]SearchCursorRow, error) {
	return d.searchCursors(ctx, "assistant_search_cursors", "assistant_search_items")
}

// SearchStageCursors returns every conversation's staged-generation cursor, with the same prefix self-heal.
func (d *DB) SearchStageCursors(ctx context.Context) ([]SearchCursorRow, error) {
	return d.searchCursors(ctx, "assistant_search_stage_cursors", "assistant_search_stage_items")
}

func (d *DB) searchCursors(ctx context.Context, cursorsTable, itemsTable string) ([]SearchCursorRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT c.machine_id, c.session_id, c.history, c.after_seq, c.indexed_at,
		COALESCE((SELECT i.prefix_hash FROM `+itemsTable+` i
			WHERE i.machine_id = c.machine_id AND i.session_id = c.session_id AND i.seq <= c.after_seq AND i.role IN ('user', 'assistant')
			ORDER BY i.seq DESC, i.item_id DESC LIMIT 1), '')
		FROM `+cursorsTable+` c`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchCursorRow
	for rows.Next() {
		var r SearchCursorRow
		if err := rows.Scan(&r.MachineID, &r.SessionID, &r.History, &r.AfterSeq, &r.IndexedAt, &r.PrefixHash); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PutSearchItems stores a page of a conversation's messages and moves its cursor to afterSeq, in one transaction.
// reset drops the conversation's rows first: its transcript was rewritten, so the page starts it over. New code uses
// PutSearchPage and PruneSearchTail instead, which preserve the verified common prefix.
func (d *DB) PutSearchItems(ctx context.Context, machine, session, history string, afterSeq int, items []SearchItemRow, reset bool) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, machine, session); err != nil {
			return err
		}
		var batch pgx.Batch
		if reset {
			batch.Queue(`DELETE FROM assistant_search_items WHERE machine_id = $1 AND session_id = $2`, machine, session)
		}
		checksums := make([]string, len(items))
		for i, r := range items {
			checksums[i] = searchItemRowChecksum(r)
			queueSearchItem(&batch, "assistant_search_items", machine, session, r, checksums[i])
		}
		batch.Queue(`INSERT INTO assistant_search_cursors (machine_id, session_id, history, after_seq, indexed_at, prefix_hash)
			VALUES ($1, $2, $3, $4, now(), $5)
			ON CONFLICT (machine_id, session_id)
			DO UPDATE SET history = EXCLUDED.history, after_seq = EXCLUDED.after_seq, indexed_at = EXCLUDED.indexed_at,
				prefix_hash = EXCLUDED.prefix_hash`,
			machine, session, history, afterSeq, lastPrefix(items))
		return tx.SendBatch(ctx, &batch).Close()
	})
}

func lastPrefix(items []SearchItemRow) string {
	if len(items) == 0 {
		return ""
	}
	return items[len(items)-1].PrefixHash
}

func queueSearchItem(b *pgx.Batch, table, machine, session string, r SearchItemRow, checksum string) {
	var ts *time.Time
	if !r.TS.IsZero() {
		ts = &r.TS
	}
	b.Queue(`INSERT INTO `+table+` (machine_id, session_id, seq, item_id, role, ts, body, folded, checksum, prefix_hash)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (machine_id, session_id, seq, item_id)
		DO UPDATE SET role = EXCLUDED.role, ts = EXCLUDED.ts, body = EXCLUDED.body, folded = EXCLUDED.folded,
			checksum = EXCLUDED.checksum, prefix_hash = EXCLUDED.prefix_hash`,
		machine, session, r.Seq, r.ItemID, r.Role, ts, r.Body, r.Folded, checksum, r.PrefixHash)
}

// PutSearchPage stores a page of a conversation's messages in the live generation and moves its cursor to afterSeq
// together with the rolling prefix hash of every indexed row of the conversation.
func (d *DB) PutSearchPage(ctx context.Context, machine, session, history string, afterSeq int, prefixHash string, items []SearchItemRow) error {
	return d.putSearchPage(ctx, "assistant_search_items", "assistant_search_cursors", "", machine, session, history, afterSeq, prefixHash, items)
}

// PutSearchStagePage is PutSearchPage into the staged rebuild generation. generation is the rebuild the page belongs
// to: the write is fenced against the rebuild record in its transaction and fails with ErrSearchRebuildStale once a
// newer rebuild/reset or a swap replaced it, so a stale worker cannot land a page or advance the stage cursor.
func (d *DB) PutSearchStagePage(ctx context.Context, generation, machine, session, history string, afterSeq int, prefixHash string, items []SearchItemRow) error {
	return d.putSearchPage(ctx, "assistant_search_stage_items", "assistant_search_stage_cursors", generation, machine, session, history, afterSeq, prefixHash, items)
}

func (d *DB) putSearchPage(ctx context.Context, itemsTable, cursorTable, generation, machine, session, history string, afterSeq int, prefixHash string, items []SearchItemRow) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		return d.putSearchPageTx(ctx, tx, itemsTable, cursorTable, generation, machine, session, history, afterSeq, prefixHash, items)
	})
}

// putSearchPageTx runs the page write on an existing transaction. It is split out so a two-connection interleaving
// test can hold the fenced transaction open while another connection starts a rebuild.
func (d *DB) putSearchPageTx(ctx context.Context, tx pgx.Tx, itemsTable, cursorTable, generation, machine, session, history string, afterSeq int, prefixHash string, items []SearchItemRow) error {
	// Rebuild fence before the deletion ledger lock so every transaction that takes both acquires them in the
	// same order as SwapSearchStage (rebuild row, then deletion row), which avoids a lock-order deadlock.
	if generation != "" {
		if err := fenceSearchRebuildTx(ctx, tx, generation); err != nil {
			return err
		}
	}
	if err := conversationAvailableTx(ctx, tx, machine, session); err != nil {
		return err
	}
	b := &pgx.Batch{}
	for _, r := range items {
		queueSearchItem(b, itemsTable, machine, session, r, searchItemRowChecksum(r))
	}
	b.Queue(`INSERT INTO `+cursorTable+` (machine_id, session_id, history, after_seq, indexed_at, prefix_hash)
		VALUES ($1, $2, $3, $4, now(), $5)
		ON CONFLICT (machine_id, session_id)
		DO UPDATE SET history = EXCLUDED.history, after_seq = EXCLUDED.after_seq, indexed_at = EXCLUDED.indexed_at,
			prefix_hash = EXCLUDED.prefix_hash`,
		machine, session, history, afterSeq, prefixHash)
	return tx.SendBatch(ctx, b).Close()
}

// PruneSearchTail atomically removes every row of a conversation at or after divergeSeq from the live generation and
// moves its cursor to divergeSeq-1 under the new history token, keeping the verified common prefix before it.
func (d *DB) PruneSearchTail(ctx context.Context, machine, session, history string, divergeSeq int, prefixHash string) error {
	return d.pruneSearchTail(ctx, "assistant_search_items", "assistant_search_cursors", "", machine, session, history, divergeSeq, prefixHash)
}

// PruneSearchStageTail is PruneSearchTail on the staged rebuild generation, fenced to generation like
// PutSearchStagePage: a stale worker's trim is refused once the rebuild changed or swapped.
func (d *DB) PruneSearchStageTail(ctx context.Context, generation, machine, session, history string, divergeSeq int, prefixHash string) error {
	return d.pruneSearchTail(ctx, "assistant_search_stage_items", "assistant_search_stage_cursors", generation, machine, session, history, divergeSeq, prefixHash)
}

func (d *DB) pruneSearchTail(ctx context.Context, itemsTable, cursorTable, generation, machine, session, history string, divergeSeq int, prefixHash string) error {
	if divergeSeq < 0 {
		divergeSeq = 0
	}
	after := max(divergeSeq-1, 0)
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if generation != "" {
			if err := fenceSearchRebuildTx(ctx, tx, generation); err != nil {
				return err
			}
		}
		if err := conversationAvailableTx(ctx, tx, machine, session); err != nil {
			return err
		}
		b := &pgx.Batch{}
		b.Queue(`DELETE FROM `+itemsTable+` WHERE machine_id = $1 AND session_id = $2 AND seq >= $3`, machine, session, divergeSeq)
		b.Queue(`INSERT INTO `+cursorTable+` (machine_id, session_id, history, after_seq, indexed_at, prefix_hash)
			VALUES ($1, $2, $3, $4, now(), $5)
			ON CONFLICT (machine_id, session_id)
			DO UPDATE SET history = EXCLUDED.history, after_seq = EXCLUDED.after_seq, indexed_at = EXCLUDED.indexed_at,
				prefix_hash = EXCLUDED.prefix_hash`,
			machine, session, history, after, prefixHash)
		return tx.SendBatch(ctx, b).Close()
	})
}

// UpdateSearchHistory updates a live conversation's history token and prefix hash without touching its indexed rows.
func (d *DB) UpdateSearchHistory(ctx context.Context, machine, session, history string, prefixHash string) error {
	return d.updateSearchHistory(ctx, "assistant_search_cursors", machine, session, history, prefixHash)
}

// UpdateSearchStageHistory updates a staged conversation's history token and prefix hash.
func (d *DB) UpdateSearchStageHistory(ctx context.Context, machine, session, history string, prefixHash string) error {
	return d.updateSearchHistory(ctx, "assistant_search_stage_cursors", machine, session, history, prefixHash)
}

func (d *DB) updateSearchHistory(ctx context.Context, table, machine, session, history string, prefixHash string) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, machine, session); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO `+table+` (machine_id, session_id, history, after_seq, indexed_at, prefix_hash)
			VALUES ($1, $2, $3, 0, now(), $4)
			ON CONFLICT (machine_id, session_id)
			DO UPDATE SET history = EXCLUDED.history, prefix_hash = EXCLUDED.prefix_hash, indexed_at = now()`,
			machine, session, history, prefixHash)
		return err
	})
}

// SearchIndexRowsAfter returns the live generation's rows for a conversation after the (seq, item_id) key, in
// (seq, item_id) order, at most limit. Pass afterSeq -1 and an empty item id to start at the beginning.
func (d *DB) SearchIndexRowsAfter(ctx context.Context, machine, session string, afterSeq int, afterItemID string, limit int) ([]SearchItemRow, error) {
	return d.searchIndexRowsAfter(ctx, "assistant_search_items", machine, session, afterSeq, afterItemID, limit)
}

// SearchStageIndexRowsAfter is SearchIndexRowsAfter on the staged rebuild generation.
func (d *DB) SearchStageIndexRowsAfter(ctx context.Context, machine, session string, afterSeq int, afterItemID string, limit int) ([]SearchItemRow, error) {
	return d.searchIndexRowsAfter(ctx, "assistant_search_stage_items", machine, session, afterSeq, afterItemID, limit)
}

func (d *DB) searchIndexRowsAfter(ctx context.Context, table, machine, session string, afterSeq int, afterItemID string, limit int) ([]SearchItemRow, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := d.pool.Query(ctx, `SELECT seq, item_id, role, ts, body, folded, checksum, prefix_hash
		FROM `+table+`
		WHERE machine_id = $1 AND session_id = $2
		  AND role IN ('user', 'assistant')
		  AND (seq > $3 OR (seq = $3 AND item_id > $4))
		ORDER BY seq, item_id
		LIMIT $5`, machine, session, afterSeq, afterItemID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchItemRow
	for rows.Next() {
		var r SearchItemRow
		var ts *time.Time
		if err := rows.Scan(&r.Seq, &r.ItemID, &r.Role, &ts, &r.Body, &r.Folded, &r.Checksum, &r.PrefixHash); err != nil {
			return nil, err
		}
		if ts != nil {
			r.TS = *ts
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SearchLastRowThrough is a conversation's last indexed row at or before seq, of the staged rebuild generation when
// staging; false when it has none.
func (d *DB) SearchLastRowThrough(ctx context.Context, staging bool, machine, session string, seq int) (SearchItemRow, bool, error) {
	table := "assistant_search_items"
	if staging {
		table = "assistant_search_stage_items"
	}
	var r SearchItemRow
	err := d.pool.QueryRow(ctx, `SELECT seq, item_id, prefix_hash FROM `+table+`
		WHERE machine_id = $1 AND session_id = $2 AND role IN ('user', 'assistant') AND seq <= $3
		ORDER BY seq DESC, item_id DESC LIMIT 1`, machine, session, seq).Scan(&r.Seq, &r.ItemID, &r.PrefixHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return SearchItemRow{}, false, nil
	}
	return r, err == nil, err
}

// SearchRebuildState returns the requested or in-progress staged rebuild, false when there is none.
func (d *DB) SearchRebuildState(ctx context.Context) (SearchRebuildRow, bool, error) {
	var r SearchRebuildRow
	err := d.pool.QueryRow(ctx, `SELECT generation, target_reset, started_at FROM assistant_search_rebuild WHERE id = true`).
		Scan(&r.Generation, &r.TargetReset, &r.StartedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return SearchRebuildRow{}, false, nil
	}
	if err != nil {
		return SearchRebuildRow{}, false, err
	}
	return r, true, nil
}

// BeginSearchRebuild starts a fresh staged generation for targetReset: it clears any staged rows and cursors and
// records the generation, leaving the live generation untouched so searches keep answering while the stage builds.
func (d *DB) BeginSearchRebuild(ctx context.Context, generation string, targetReset int64) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockSearchRebuild(ctx, tx); err != nil {
			return err
		}
		if err := lockSearchRebuildRowTx(ctx, tx); err != nil {
			return err
		}
		b := &pgx.Batch{}
		b.Queue(`DELETE FROM assistant_search_stage_items`)
		b.Queue(`DELETE FROM assistant_search_stage_cursors`)
		b.Queue(`INSERT INTO assistant_search_rebuild (id, generation, target_reset, started_at, completed_at)
			VALUES (true, $1, $2, now(), NULL)
			ON CONFLICT (id) DO UPDATE SET generation = EXCLUDED.generation, target_reset = EXCLUDED.target_reset,
				started_at = now(), completed_at = NULL`, generation, targetReset)
		return tx.SendBatch(ctx, b).Close()
	})
}

// SwapSearchStage atomically replaces the live generation with the staged one and removes the rebuild record. The
// swap is fenced against the rebuild record: it fails with ErrSearchRebuildStale unless the current record names the
// expected generation and reset count, so a sweep from before a newer reset cannot publish a stale stage or clear the
// new generation's record. Only conversations in caughtUp (those the caller proved caught up in this staged rebuild)
// are covered: partial stage rows/cursors of any other conversation, and of deleted conversations, are discarded, and
// live conversations not covered (temporarily absent from the inventory, such as an offline machine's chats) are
// carried over whole from the live generation unless they are deleted.
func (d *DB) SwapSearchStage(ctx context.Context, generation string, targetReset int64, caughtUp []SearchConversationKey) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockSearchRebuild(ctx, tx); err != nil {
			return err
		}
		var gotGeneration string
		var gotReset int64
		err := tx.QueryRow(ctx, `SELECT generation, target_reset FROM assistant_search_rebuild WHERE id = true FOR UPDATE`).
			Scan(&gotGeneration, &gotReset)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && (gotGeneration != generation || gotReset != targetReset)) {
			return ErrSearchRebuildStale
		}
		if err != nil {
			return err
		}
		live, err := liveSearchConversationKeys(ctx, tx)
		if err != nil {
			return err
		}
		covered := make(map[SearchConversationKey]bool, len(live)+len(caughtUp))
		for _, k := range live {
			covered[k] = false
		}
		for _, k := range caughtUp {
			covered[k] = true
		}

		// Keep uncovered live rows in place. Reinserting a historical role
		// into either table would check it as a new write (#34490).
		// Read every conversation's deletion status in one locked query instead of one round trip per conversation.
		keys := make([]SearchConversationKey, 0, len(covered))
		for k := range covered {
			keys = append(keys, k)
		}
		deleted, err := conversationDeletionStatusTx(ctx, tx, keys)
		if err != nil {
			return err
		}
		var remove, publish searchSwapKeys
		for k, ready := range covered {
			switch {
			case deleted[k]:
				remove.add(k)
			case ready:
				// An empty caught-up chat must clear its old rows too.
				remove.add(k)
				publish.add(k)
			}
		}
		// Filter the rows at publication, even if a partial conversation
		// appeared in staging after the coverage snapshot.
		const pairs = ` WHERE (machine_id, session_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`
		b := &pgx.Batch{}
		if len(remove.machines) > 0 {
			b.Queue(`DELETE FROM assistant_search_items`+pairs, remove.machines, remove.sessions)
			b.Queue(`DELETE FROM assistant_search_cursors`+pairs, remove.machines, remove.sessions)
		}
		if len(publish.machines) > 0 {
			b.Queue(`INSERT INTO assistant_search_items (machine_id, session_id, seq, item_id, role, ts, body, folded, checksum, prefix_hash)
				SELECT machine_id, session_id, seq, item_id, role, ts, body, folded, checksum, prefix_hash
				FROM assistant_search_stage_items`+pairs, publish.machines, publish.sessions)
			b.Queue(`INSERT INTO assistant_search_cursors (machine_id, session_id, history, after_seq, indexed_at, prefix_hash)
				SELECT machine_id, session_id, history, after_seq, indexed_at, prefix_hash
				FROM assistant_search_stage_cursors`+pairs, publish.machines, publish.sessions)
		}
		b.Queue(`DELETE FROM assistant_search_stage_items`)
		b.Queue(`DELETE FROM assistant_search_stage_cursors`)
		b.Queue(`DELETE FROM assistant_search_rebuild`)
		return tx.SendBatch(ctx, b).Close()
	})
}

type searchSwapKeys struct{ machines, sessions []string }

func (s *searchSwapKeys) add(k SearchConversationKey) {
	s.machines = append(s.machines, k.MachineID)
	s.sessions = append(s.sessions, k.SessionID)
}

func liveSearchConversationKeys(ctx context.Context, tx pgx.Tx) ([]SearchConversationKey, error) {
	rows, err := tx.Query(ctx, `SELECT machine_id, session_id FROM assistant_search_cursors
		UNION SELECT machine_id, session_id FROM assistant_search_items`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchConversationKey
	for rows.Next() {
		var k SearchConversationKey
		if err := rows.Scan(&k.MachineID, &k.SessionID); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// DropSearchConversation removes a conversation from the index: its rows and its cursor in both the live and the
// staged generation, so a deletion takes effect immediately during an online rebuild too.
func (d *DB) DropSearchConversation(ctx context.Context, machine, session string) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		return dropSearchConversationTx(ctx, tx, machine, session)
	})
}

func dropSearchConversationTx(ctx context.Context, tx pgx.Tx, machine, session string) error {
	b := &pgx.Batch{}
	b.Queue(`DELETE FROM assistant_search_items WHERE machine_id = $1 AND session_id = $2`, machine, session)
	b.Queue(`DELETE FROM assistant_search_cursors WHERE machine_id = $1 AND session_id = $2`, machine, session)
	b.Queue(`DELETE FROM assistant_search_stage_items WHERE machine_id = $1 AND session_id = $2`, machine, session)
	b.Queue(`DELETE FROM assistant_search_stage_cursors WHERE machine_id = $1 AND session_id = $2`, machine, session)
	return tx.SendBatch(ctx, b).Close()
}

// PurgeSearch empties the index: every live and staged row and cursor, and any pending rebuild record.
func (d *DB) PurgeSearch(ctx context.Context) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		b := &pgx.Batch{}
		b.Queue(`DELETE FROM assistant_search_items`)
		b.Queue(`DELETE FROM assistant_search_cursors`)
		b.Queue(`DELETE FROM assistant_search_stage_items`)
		b.Queue(`DELETE FROM assistant_search_stage_cursors`)
		b.Queue(`DELETE FROM assistant_search_rebuild`)
		return tx.SendBatch(ctx, b).Close()
	})
}

// searchResetKey is the manager setting that counts the index's resets (ResetSearch).
const searchResetKey = "assistant_search.reset"

// ResetSearch requests an online full rebuild of the chat search index (`assistant search-reindex`, #6340): it counts
// one more reset and records a staged generation for it without touching the live index, which keeps answering searches
// until the rebuilt generation catches up and SwapSearchStage makes it active in one transaction.
func (d *DB) ResetSearch(ctx context.Context) error {
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := lockSearchRebuild(ctx, tx); err != nil {
			return err
		}
		// Hold the rebuild row exclusively before clearing the stage so a fenced writer cannot insert after the clear.
		if err := lockSearchRebuildRowTx(ctx, tx); err != nil {
			return err
		}
		var n int64
		err := tx.QueryRow(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, '1', now())
			ON CONFLICT (key) DO UPDATE SET value = to_jsonb(COALESCE((settings.value #>> '{}')::bigint, 0) + 1), updated_at = now()
			RETURNING (value #>> '{}')::bigint`, searchResetKey).Scan(&n)
		if err != nil {
			return err
		}
		b := &pgx.Batch{}
		b.Queue(`DELETE FROM assistant_search_stage_items`)
		b.Queue(`DELETE FROM assistant_search_stage_cursors`)
		b.Queue(`INSERT INTO assistant_search_rebuild (id, generation, target_reset, started_at, completed_at)
			VALUES (true, $1, $2, now(), NULL)
			ON CONFLICT (id) DO UPDATE SET generation = EXCLUDED.generation, target_reset = EXCLUDED.target_reset,
				started_at = now(), completed_at = NULL`, fmt.Sprintf("reset-%d", n), n)
		return tx.SendBatch(ctx, b).Close()
	})
}

// SearchReset is how many times the index was reset (ResetSearch): 0 before the first.
func (d *DB) SearchReset(ctx context.Context) (int64, error) {
	var n int64
	_, err := d.Setting(ctx, searchResetKey, &n)
	return n, err
}

// SearchAssistantItems returns the messages of the given conversations (machines[i]/sessions[i]) whose folded text
// holds every one of words (already folded), at most perConversation of each conversation (its newest), newest
// first. A substring scan of the text (no trigram index: docs/design/proposals/assistant-search.md "The index").
func (d *DB) SearchAssistantItems(ctx context.Context, machines, sessions, words []string, perConversation int) ([]SearchHitRow, error) {
	if len(machines) == 0 || len(machines) != len(sessions) || len(words) == 0 {
		return nil, nil
	}
	args := []any{machines, sessions, perConversation}
	match := ""
	for _, w := range words {
		args = append(args, w)
		match += fmt.Sprintf(" AND strpos(folded, $%d) > 0", len(args))
	}
	rows, err := d.pool.Query(ctx, `SELECT machine_id, session_id, seq, item_id, role, ts, body, hits FROM (
			SELECT machine_id, session_id, seq, item_id, role, ts, body,
				row_number() OVER (PARTITION BY machine_id, session_id ORDER BY seq DESC, item_id DESC) AS n,
				count(*) OVER (PARTITION BY machine_id, session_id) AS hits
			FROM assistant_search_items
			WHERE role IN ('user', 'assistant')
			  AND (machine_id, session_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))`+match+`
			  AND NOT EXISTS (
				-- A generation switch replaces the durable history token while the derived index is still at the old
				-- generation until the indexer prunes/rebuilds. The cursor records the generation the rows belong to;
				-- hide stale-generation rows in the same query so a replaced transcript is not searchable in the gap.
				-- Sessions without a durable history row or cursor keep the legacy behavior (indexed live).
				-- A logical (switched) conversation's generation is its logical history, which the index reads and
				-- records in the cursor; its root's durable row only holds the first segment's history.
				SELECT 1 FROM conversation_histories ch
				JOIN assistant_search_cursors sc
				  ON sc.machine_id = ch.machine_id AND sc.session_id = ch.session_id
				LEFT JOIN logical_conversations lc
				  ON lc.machine_id = ch.machine_id AND lc.session_id = ch.session_id
				WHERE ch.machine_id = assistant_search_items.machine_id
				  AND ch.session_id = assistant_search_items.session_id
				  AND coalesce(lc.history, ch.history) <> '' AND sc.history <> ''
				  AND coalesce(lc.history, ch.history) <> sc.history
			  )
		) m WHERE n <= $3 ORDER BY ts DESC NULLS LAST, seq DESC, item_id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchHitRow
	for rows.Next() {
		var r SearchHitRow
		var ts *time.Time
		if err := rows.Scan(&r.MachineID, &r.SessionID, &r.Seq, &r.ItemID, &r.Role, &ts, &r.Body, &r.Hits); err != nil {
			return nil, err
		}
		if ts != nil {
			r.TS = *ts
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

const maxSearchAnyTerms = 8

// SearchAssistantItemsAny returns messages of the given conversations whose folded text matches at least one
// of terms (already folded, deduplicated and capped at maxSearchAnyTerms). Within each conversation, messages
// matching more distinct terms rank first (newest first on ties), returning at most perConversation rows per
// conversation. Used as a bounded OR-recall fallback by semantic/BM25F session search when strict-AND yields
// too few transcript hits.
func (d *DB) SearchAssistantItemsAny(ctx context.Context, machines, sessions, terms []string, perConversation int) ([]SearchHitRow, error) {
	if len(machines) == 0 || len(machines) != len(sessions) || len(terms) == 0 || perConversation <= 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(terms))
	clean := make([]string, 0, min(len(terms), maxSearchAnyTerms))
	for _, t := range terms {
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		clean = append(clean, t)
		if len(clean) >= maxSearchAnyTerms {
			break
		}
	}
	if len(clean) == 0 {
		return nil, nil
	}
	args := make([]any, 0, 3+len(clean))
	args = append(args, machines, sessions, perConversation)
	var conds []string
	var scoreTerms []string
	for _, t := range clean {
		args = append(args, t)
		p := fmt.Sprintf("strpos(folded, $%d) > 0", len(args))
		conds = append(conds, p)
		scoreTerms = append(scoreTerms, "CASE WHEN "+p+" THEN 1 ELSE 0 END")
	}
	query := `WITH matched AS (
			SELECT machine_id, session_id, seq, item_id, role, ts, body,
				(` + strings.Join(scoreTerms, " + ") + `) AS match_count
			FROM assistant_search_items
			WHERE role IN ('user', 'assistant')
			  AND (machine_id, session_id) IN (SELECT * FROM unnest($1::text[], $2::text[]))
			  AND (` + strings.Join(conds, " OR ") + `)
		), ranked AS (
			SELECT machine_id, session_id, seq, item_id, role, ts, body, match_count,
				row_number() OVER (PARTITION BY machine_id, session_id ORDER BY match_count DESC, ts DESC NULLS LAST, seq DESC, item_id DESC) AS n,
				count(*) OVER (PARTITION BY machine_id, session_id) AS hits
			FROM matched
		)
		SELECT machine_id, session_id, seq, item_id, role, ts, body, hits
		FROM ranked
		WHERE n <= $3
		ORDER BY match_count DESC, ts DESC NULLS LAST, seq DESC, item_id DESC`
	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchHitRow
	for rows.Next() {
		var r SearchHitRow
		var ts *time.Time
		if err := rows.Scan(&r.MachineID, &r.SessionID, &r.Seq, &r.ItemID, &r.Role, &ts, &r.Body, &r.Hits); err != nil {
			return nil, err
		}
		if ts != nil {
			r.TS = *ts
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SearchUserItemsBetween returns what the user wrote in the indexed conversations at a time in [from, to), oldest
// first, at most limit (the weekly review's day digests, internal/modules/weekly-review). A message the index has no
// time for is left out.
func (d *DB) SearchUserItemsBetween(ctx context.Context, from, to time.Time, limit int) ([]SearchHitRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT machine_id, session_id, seq, item_id, role, ts, body FROM assistant_search_items
		WHERE role = 'user' AND ts >= $1 AND ts < $2 ORDER BY ts, seq, item_id LIMIT $3`, from, to, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchHitRow
	for rows.Next() {
		var r SearchHitRow
		var ts *time.Time
		if err := rows.Scan(&r.MachineID, &r.SessionID, &r.Seq, &r.ItemID, &r.Role, &ts, &r.Body); err != nil {
			return nil, err
		}
		if ts != nil {
			r.TS = *ts
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
