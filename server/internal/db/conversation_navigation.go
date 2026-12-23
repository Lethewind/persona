package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	navigationReadColumns = `item_id,seq,position,role,kind,safe_plain,safe_highlight,highlight,meta`
	// navigationBackfillMax bounds a caller's requested batch size.
	navigationBackfillMax = 5000
	// navigationBackfillMaxDecodeBytes bounds the JSON payload bytes decoded in one backfill call. A row-count-only
	// cap can still decode thousands of large tool/body payloads at once; the byte budget keeps a batch's decode and
	// memory work bounded and resumes at the last decoded row on the next call.
	navigationBackfillMaxDecodeBytes int64 = 8 << 20 // 8 MiB
)

// NavigationIndexResult is a navigation read answered from the lightweight projection.
// Covered is false when the projection does not span the requested range or a row is not
// safe to project; Backfill reports whether the missing projection can be built lazily.
type NavigationIndexResult struct {
	Index    proto.UserInputIndex
	Covered  bool
	Backfill bool
}

// NavigationPreviewResult is a bounded input-preview read answered from the projection.
type NavigationPreviewResult struct {
	Previews proto.InputPreviews
	Covered  bool
	Backfill bool
}

type conversationNavigationState struct {
	version      string
	history      string
	coverage     []logwire.Range
	tailSeq      *int
	navHistory   string
	navCoverage  []logwire.Range
	clearFloor   *int
	backfillDone bool
}

func scanNavigationRows(rows pgx.Rows) ([]logwire.NavigationRow, error) {
	var out []logwire.NavigationRow
	for rows.Next() {
		var row logwire.NavigationRow
		var highlight, meta []byte
		var id string
		if err := rows.Scan(&id, &row.Seq, &row.Position, &row.Role, &row.Kind,
			&row.SafePlain, &row.SafeHighlight, &highlight, &meta); err != nil {
			return nil, err
		}
		row.ID = logwire.NavigationItemID(id)
		row.Highlight = append(json.RawMessage(nil), highlight...)
		row.Meta = append(json.RawMessage(nil), meta...)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (d *DB) withNavigationSnapshot(ctx context.Context, machine, session, history string, read func(pgx.Tx, conversationNavigationState) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var st conversationNavigationState
		var coverageRaw, navCoverageRaw []byte
		err := tx.QueryRow(ctx, `SELECT xmin::text || ctid::text,history,coverage,tail_seq,nav_history,nav_coverage,nav_clear_floor,nav_backfill_done
			FROM conversation_histories WHERE machine_id=$1 AND session_id=$2`, machine, session).
			Scan(&st.version, &st.history, &coverageRaw, &st.tailSeq, &st.navHistory, &navCoverageRaw, &st.clearFloor, &st.backfillDone)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConversationHistoryChanged
		}
		if err != nil {
			return err
		}
		if st.history != history {
			return ErrConversationHistoryChanged
		}
		if err := json.Unmarshal(coverageRaw, &st.coverage); err != nil {
			return err
		}
		if err := json.Unmarshal(navCoverageRaw, &st.navCoverage); err != nil {
			return err
		}
		return read(tx, st)
	})
}

func navigationFloor(st conversationNavigationState) int {
	if st.clearFloor == nil || *st.clearFloor < 0 {
		return 0
	}
	return *st.clearFloor
}

type truncatedNavigationKey struct{}

// WithTruncatedNavigation lets ConversationNavigationIndex answer from rows whose stored body was cut to fit: for a
// source whose transcript is gone, those rows are all there is, and their positions are still exact.
func WithTruncatedNavigation(ctx context.Context) context.Context {
	return context.WithValue(ctx, truncatedNavigationKey{}, true)
}

// TruncatedNavigation reports whether ctx came from WithTruncatedNavigation.
func TruncatedNavigation(ctx context.Context) bool {
	return ctx.Value(truncatedNavigationKey{}) != nil
}

// ConversationNavigationIndex serves the user-input index (plain, meta-only, or highlights) from
// the lightweight PostgreSQL projection without decoding stored message bodies. Covered=false
// asks the caller to fall back to the full durable/source path; Backfill=true says the projection
// is missing or incomplete for this generation and can be built lazily from conversation_items.
func (d *DB) ConversationNavigationIndex(ctx context.Context, machine, session, history string, through int, metaOnly, highlights bool, pending, starred []string) (NavigationIndexResult, error) {
	if through < 0 {
		return NavigationIndexResult{}, errors.New("invalid navigation sequence")
	}
	const limit = 1024
	var version string
	var clearFloor *int
	var all []logwire.NavigationRow
	for {
		var page []logwire.NavigationRow
		var backfill bool
		err := d.withNavigationSnapshot(ctx, machine, session, history, func(tx pgx.Tx, st conversationNavigationState) error {
			if version != "" && st.version != version {
				return ErrConversationHistoryChanged
			}
			version, clearFloor = st.version, st.clearFloor
			floor := navigationFloor(st)
			// Coverage ranges are (From, Through]: the From edge is excluded. Validate from the exclusive floor itself
			// (not floor+1) so a range whose From is the first visible seq is not mistaken for covering that seq.
			covered := st.navHistory == history
			if through >= floor+1 {
				covered = covered && logread.Covers(st.navCoverage, floor, through)
			}
			if !covered {
				backfill = true
				return nil
			}
			cursor := logwire.NavigationRow{Seq: floor}
			if len(all) > 0 {
				cursor = all[len(all)-1]
			}
			rows, err := tx.Query(ctx, `SELECT `+navigationReadColumns+` FROM conversation_navigation_items
				WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND seq>$4 AND seq<=$5
				AND (seq,position,item_id)>($6,$7,$8)
				ORDER BY seq,position,item_id LIMIT $9`, machine, session, history, floor, through, cursor.Seq, cursor.Position, string(cursor.ID), limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			page, err = scanNavigationRows(rows)
			return err
		})
		if err != nil || backfill {
			return NavigationIndexResult{Backfill: backfill}, err
		}
		plainOnly := metaOnly && !highlights
		for _, row := range page {
			if !TruncatedNavigation(ctx) && (plainOnly && !row.SafePlain || !plainOnly && !row.SafeHighlight) {
				return NavigationIndexResult{}, ctx.Err()
			}
		}
		all = append(all, page...)
		if len(page) < limit {
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return NavigationIndexResult{}, err
	}
	index := transcript.NavigationUserInputs(all, history, metaOnly, highlights, pending, starred)
	index.ClearFloorSeq = clearFloor
	if err := ctx.Err(); err != nil {
		return NavigationIndexResult{}, err
	}
	return NavigationIndexResult{Index: index, Covered: true}, nil
}

// ConversationNavigationPreviews serves bounded input preview windows from the lightweight
// projection. Positions are grouped by requested source sequence exactly like transcript
// ReadInputPreviews, and a window whose range is not projected or not safe falls back.
func (d *DB) ConversationNavigationPreviews(ctx context.Context, machine, session, history string, req proto.InputPreviewRequest) (NavigationPreviewResult, error) {
	if !req.Valid() {
		return NavigationPreviewResult{}, errors.New("invalid input preview request")
	}
	type window struct {
		rows []logwire.NavigationRow
		refs []proto.UserInputRef
	}
	var windows []window
	var result NavigationPreviewResult
	err := d.withNavigationSnapshot(ctx, machine, session, history, func(tx pgx.Tx, st conversationNavigationState) error {
		floor := navigationFloor(st)
		knownEnd, knownOK := 0, false
		endProven := false
		if st.tailSeq != nil {
			knownEnd, knownOK, endProven = *st.tailSeq, true, true
		} else if len(st.coverage) > 0 {
			knownEnd = st.coverage[len(st.coverage)-1].Through
			for _, r := range st.coverage {
				knownEnd = max(knownEnd, r.Through)
			}
			knownOK = true
		}
		if req.BeforeSeq > 0 {
			bound := req.BeforeSeq - 1
			if knownOK {
				knownEnd = min(knownEnd, bound)
			} else {
				knownEnd = bound
			}
			knownOK, endProven = true, true
		}
		positions := append([]proto.UserInputRef(nil), req.Positions...)
		// Stable sort by Seq matches ReadInputPreviews' ordering.
		for i := 1; i < len(positions); i++ {
			for j := i; j > 0 && positions[j].Seq < positions[j-1].Seq; j-- {
				positions[j], positions[j-1] = positions[j-1], positions[j]
			}
		}
		out := proto.InputPreviews{History: history, Inputs: []proto.UserInputPosition{}}
		for i := 0; i < len(positions); {
			seq := positions[i].Seq
			j := i + 1
			for j < len(positions) && positions[j].Seq == seq {
				j++
			}
			group := positions[i:j]
			i = j
			if through := req.Through(seq); through < seq {
				continue
			}
			if knownOK && seq > knownEnd {
				if endProven {
					continue
				}
				result = NavigationPreviewResult{Covered: false}
				return nil
			}
			through := req.Through(seq)
			if knownOK && through > knownEnd {
				if !endProven {
					result = NavigationPreviewResult{Covered: false}
					return nil
				}
				through = knownEnd
			}
			// The query includes seq and applies seq > floor, so the first included seq is max(seq, floor+1). The
			// coverage range is (From, Through], whose exclusive lower edge is one before that: max(seq-1, floor).
			firstIncluded := max(seq, floor+1)
			coverFrom := max(seq-1, floor)
			if st.navHistory != history {
				result = NavigationPreviewResult{Backfill: true}
				return nil
			}
			if through >= firstIncluded && !logread.Covers(st.navCoverage, coverFrom, through) {
				result = NavigationPreviewResult{Backfill: true}
				return nil
			}
			var navRows []logwire.NavigationRow
			if through >= firstIncluded {
				rows, err := tx.Query(ctx, `SELECT `+navigationReadColumns+` FROM conversation_navigation_items
					WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND seq >= $4 AND seq <= $5 AND seq > $6
					ORDER BY seq,position,item_id`, machine, session, history, seq, through, floor)
				if err != nil {
					return err
				}
				navRows, err = scanNavigationRows(rows)
				rows.Close()
				if err != nil {
					return err
				}
				for _, row := range navRows {
					if !row.SafeHighlight {
						result = NavigationPreviewResult{Covered: false}
						return nil
					}
				}
			}
			windows = append(windows, window{navRows, group})
		}
		result = NavigationPreviewResult{Previews: out, Covered: true}
		return nil
	})
	if err != nil || !result.Covered {
		return result, err
	}
	for _, w := range windows {
		if err := ctx.Err(); err != nil {
			return NavigationPreviewResult{}, err
		}
		result.Previews.Inputs = append(result.Previews.Inputs, transcript.NavigationInputPreviews(w.rows, w.refs, req.Highlights)...)
	}
	return result, ctx.Err()
}

// BackfillConversationNavigation projects up to limit existing conversation_items rows of the
// current generation into the navigation table, advancing a persisted keyset cursor so each call
// is bounded and repeatable. It reports more=true while additional stored rows remain. The batch
// also stops decoding once navigationBackfillMaxDecodeBytes of payload is reached.
func (d *DB) BackfillConversationNavigation(ctx context.Context, machine, session, history string, limit int) (bool, error) {
	return d.backfillConversationNavigation(ctx, machine, session, history, limit, navigationBackfillMaxDecodeBytes)
}

// backfillConversationNavigation is the testable form with an explicit decode byte budget.
func (d *DB) backfillConversationNavigation(ctx context.Context, machine, session, history string, limit int, maxDecodeBytes int64) (bool, error) {
	if limit <= 0 || limit > navigationBackfillMax {
		return false, errors.New("invalid navigation backfill limit")
	}
	if maxDecodeBytes <= 0 {
		maxDecodeBytes = navigationBackfillMaxDecodeBytes
	}
	more := false
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		var current string
		var coverageRaw, navCoverageRaw []byte
		var navHistory string
		var clearFloor *int
		var afterSeq, afterPos int
		var afterItem string
		var done bool
		err := tx.QueryRow(ctx, `SELECT history,coverage,nav_history,nav_coverage,nav_clear_floor,
			nav_backfill_seq,nav_backfill_position,nav_backfill_item,nav_backfill_done
			FROM conversation_histories WHERE machine_id=$1 AND session_id=$2 FOR UPDATE`, machine, session).
			Scan(&current, &coverageRaw, &navHistory, &navCoverageRaw, &clearFloor, &afterSeq, &afterPos, &afterItem, &done)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrConversationHistoryChanged
		}
		if err != nil {
			return err
		}
		if current != history {
			return ErrConversationHistoryChanged
		}
		var coverage, navCoverage []logwire.Range
		if err := json.Unmarshal(coverageRaw, &coverage); err != nil {
			return err
		}
		if err := json.Unmarshal(navCoverageRaw, &navCoverage); err != nil {
			return err
		}
		if navHistory != history {
			if _, err := tx.Exec(ctx, `DELETE FROM conversation_navigation_items WHERE machine_id=$1 AND session_id=$2`, machine, session); err != nil {
				return err
			}
			navHistory = history
			navCoverage = nil
			clearFloor = nil
			afterSeq, afterPos, afterItem = 0, 0, ""
			done = false
		}
		if done {
			return nil
		}
		rows, err := tx.Query(ctx, `SELECT item_id,seq,position,payload,complete,source_bytes
			FROM conversation_items
			WHERE machine_id=$1 AND session_id=$2 AND (seq,position,item_id) > ($3,$4,$5)
			ORDER BY seq,position,item_id LIMIT $6`, machine, session, afterSeq, afterPos, afterItem, limit)
		if err != nil {
			return err
		}
		type storedRow struct {
			id       string
			seq      int
			position int
			row      logwire.Item
		}
		var batch []storedRow
		var decodedBytes int64
		byteCapped := false
		for rows.Next() {
			var itemID string
			var seq, position, sourceBytes int
			var complete bool
			var payload []byte
			if err := rows.Scan(&itemID, &seq, &position, &payload, &complete, &sourceBytes); err != nil {
				rows.Close()
				return err
			}
			// Bound decode work by bytes as well as row count: once the budget is spent, stop before decoding the
			// overflow row and resume after the last decoded row on the next call.
			if len(batch) > 0 && decodedBytes+int64(len(payload)) > maxDecodeBytes {
				byteCapped = true
				break
			}
			var it proto.Item
			if err := json.Unmarshal(payload, &it); err != nil {
				rows.Close()
				return err
			}
			decodedBytes += int64(len(payload))
			batch = append(batch, storedRow{id: itemID, seq: seq, position: position,
				row: logwire.Item{Item: it, Complete: complete, SourceBytes: sourceBytes}})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		floor := 0
		if clearFloor != nil && *clearFloor > 0 {
			floor = *clearFloor
		}
		pb := &pgx.Batch{}
		for _, r := range batch {
			afterSeq, afterPos, afterItem = r.seq, r.position, r.id
			if r.seq <= floor {
				continue
			}
			queueNavigationUpsert(pb, machine, session, history, transcript.NavigationRow(r.row, r.position), r.row.Complete)
		}
		if pb.Len() > 0 {
			if err := tx.SendBatch(ctx, pb).Close(); err != nil {
				return err
			}
		}
		if !byteCapped && len(batch) < limit {
			done = true
			if len(coverage) == 0 {
				navCoverage = []logwire.Range{}
			} else {
				navCoverage = coverage
			}
		}
		if clearFloor != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM conversation_navigation_items
				WHERE machine_id=$1 AND session_id=$2 AND history=$3 AND seq <= $4`, machine, session, history, *clearFloor); err != nil {
				return err
			}
		}
		ncRaw, err := json.Marshal(navCoverage)
		if err != nil {
			return err
		}
		if navCoverage == nil {
			ncRaw = []byte("[]")
		}
		_, err = tx.Exec(ctx, `UPDATE conversation_histories SET nav_history=$3,nav_coverage=$4,
			nav_clear_floor=$5,nav_backfill_seq=$6,nav_backfill_position=$7,nav_backfill_item=$8,nav_backfill_done=$9,updated_at=now()
			WHERE machine_id=$1 AND session_id=$2
			AND (nav_history,nav_coverage,nav_clear_floor,nav_backfill_seq,nav_backfill_position,nav_backfill_item,nav_backfill_done)
			 IS DISTINCT FROM ($3::text,$4::jsonb,$5::integer,$6::integer,$7::integer,$8::text,$9::boolean)`,
			machine, session, navHistory, ncRaw, clearFloor, afterSeq, afterPos, afterItem, done)
		if err != nil {
			return err
		}
		more = !done
		return nil
	})
	return more, err
}

func queueNavigationUpsert(b *pgx.Batch, machine, session, history string, nav logwire.NavigationRow, incomingComplete bool) {
	var ts any
	if !nav.TS.IsZero() {
		ts = nav.TS
	}
	highlight := []byte(nav.Highlight)
	if len(highlight) == 0 {
		highlight = []byte("{}")
	}
	meta := []byte(nav.Meta)
	if len(meta) == 0 {
		meta = []byte("{}")
	}
	b.Queue(`INSERT INTO conversation_navigation_items(
		machine_id,session_id,history,item_id,seq,position,role,kind,ts,source_fingerprint,
		user_input,turn_marker,preview,reply_excerpt,compact,before_compact,safe_plain,safe_highlight,highlight,meta)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)
		ON CONFLICT(machine_id,session_id,history,item_id) DO UPDATE SET
		seq=EXCLUDED.seq,position=EXCLUDED.position,role=EXCLUDED.role,kind=EXCLUDED.kind,ts=EXCLUDED.ts,
		source_fingerprint=EXCLUDED.source_fingerprint,user_input=EXCLUDED.user_input,turn_marker=EXCLUDED.turn_marker,
		preview=EXCLUDED.preview,reply_excerpt=EXCLUDED.reply_excerpt,compact=EXCLUDED.compact,
		before_compact=EXCLUDED.before_compact,safe_plain=EXCLUDED.safe_plain,safe_highlight=EXCLUDED.safe_highlight,
		highlight=EXCLUDED.highlight,meta=EXCLUDED.meta
		WHERE (conversation_navigation_items.seq,conversation_navigation_items.position,conversation_navigation_items.role,
			conversation_navigation_items.kind,conversation_navigation_items.ts,conversation_navigation_items.source_fingerprint,
			conversation_navigation_items.user_input,conversation_navigation_items.turn_marker,
			conversation_navigation_items.preview,conversation_navigation_items.reply_excerpt,
			conversation_navigation_items.compact,conversation_navigation_items.before_compact,
			conversation_navigation_items.safe_plain,conversation_navigation_items.safe_highlight,
			conversation_navigation_items.highlight,conversation_navigation_items.meta)
		IS DISTINCT FROM (EXCLUDED.seq,EXCLUDED.position,EXCLUDED.role,EXCLUDED.kind,EXCLUDED.ts,
			EXCLUDED.source_fingerprint,EXCLUDED.user_input,EXCLUDED.turn_marker,EXCLUDED.preview,
			EXCLUDED.reply_excerpt,EXCLUDED.compact,EXCLUDED.before_compact,EXCLUDED.safe_plain,
			EXCLUDED.safe_highlight,EXCLUDED.highlight,EXCLUDED.meta)
		AND ($21::boolean OR NOT EXISTS (
			SELECT 1 FROM conversation_items ci
			WHERE ci.machine_id=conversation_navigation_items.machine_id
			  AND ci.session_id=conversation_navigation_items.session_id
			  AND ci.item_id=conversation_navigation_items.item_id
			  AND ci.complete))`,
		machine, session, history, string(nav.ID), nav.Seq, nav.Position, nav.Role, nav.Kind, ts, nav.SourceFingerprint,
		nav.UserInput, nav.TurnMarker, nav.Preview, nav.ReplyExcerpt, nav.Compact, nav.BeforeCompact,
		nav.SafePlain, nav.SafeHighlight, highlight, meta, incomingComplete)
}

func trimNavigationRanges(ranges []logwire.Range, through int) []logwire.Range {
	out := make([]logwire.Range, 0, len(ranges))
	for _, r := range ranges {
		if r.From > through {
			continue
		}
		if r.Through > through {
			r.Through = through
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return []logwire.Range{}
	}
	return out
}

func (d *DB) conversationNavigationItemMeta(ctx context.Context, machine, session, history string, ids []string) (map[string]ConversationItemSummary, bool, error) {
	rows, err := d.pool.Query(ctx, `SELECT n.item_id,n.seq,n.ts,n.source_fingerprint
		FROM conversation_navigation_items n
		JOIN conversation_histories h ON h.machine_id=n.machine_id AND h.session_id=n.session_id
		WHERE n.machine_id=$1 AND n.session_id=$2 AND n.history=$3 AND h.history=$3 AND n.item_id=ANY($4)`,
		machine, session, history, ids)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := make(map[string]ConversationItemSummary, len(ids))
	for rows.Next() {
		var id string
		var seq int
		var ts *time.Time
		var fingerprint string
		if err := rows.Scan(&id, &seq, &ts, &fingerprint); err != nil {
			return nil, false, err
		}
		var at time.Time
		if ts != nil {
			at = *ts
		}
		out[id] = ConversationItemSummary{Seq: seq, TS: at, SourceFingerprint: fingerprint}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	if len(out) != len(want) {
		return nil, false, nil
	}
	return out, true, nil
}
