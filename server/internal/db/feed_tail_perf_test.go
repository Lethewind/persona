package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// archivedFeedRows and notInArchivedFeedRows are how FeedTail and FeedPending left out archived cards before: one row
// for each archived id, and an anti-join.
const archivedFeedRows = `WITH archived_feed AS (
	SELECT jsonb_array_elements_text(feed_ids) AS id FROM conversation_branches
	WHERE session_id = $1 AND state = 'committed'
)`

const notInArchivedFeedRows = `NOT EXISTS (SELECT 1 FROM archived_feed a WHERE a.id = f.id)`

// feedTailByAntiJoin is FeedTail with its former statement.
func feedTailByAntiJoin(ctx context.Context, d *DB, conversation string, floor, until, beforeAt time.Time, beforeID string, limit int) ([]FeedRow, error) {
	q := archivedFeedRows + ` SELECT ` + feedColumnsAliased("f") + ` FROM assistant_feed f
		WHERE conversation = $1 AND at > $2 AND at <= $3 AND kind NOT IN ('receipt', 'report', 'review')
		AND ` + notInArchivedFeedRows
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

// feedPendingByAntiJoin is FeedPending with its former statement, which had a unit's ref and the window in one WHERE.
func feedPendingByAntiJoin(ctx context.Context, d *DB, conversation string, floor, until time.Time, includeMainPlans bool, afterKind int, afterID string, limit int) ([]PendingFeedUnit, error) {
	rows, err := d.pool.Query(ctx, archivedFeedRows+`, pending AS (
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
					OR EXISTS (SELECT 1 FROM assistant_feed f
						WHERE f.conversation = $1 AND f.ref = t.id AND f.at > $2 AND f.at <= $3
						AND f.kind IN ('task', 'receipt', 'report', 'review', 'start_remedy')
						AND `+notInArchivedFeedRows+`))
				UNION ALL
				SELECT 3, f.id, $1, '' FROM assistant_feed f
				WHERE f.conversation = $1 AND f.at > $2 AND f.at <= $3
				AND (`+feedDraftOpen+` OR f.kind = 'start_remedy')
				AND (f.kind = 'message' OR `+feedTodoOpen+`)
				AND `+notInArchivedFeedRows+`
			) units
			WHERE (kind, id) > ($5, $6)
			ORDER BY kind, id LIMIT $7
		)
		SELECT p.kind AS unit_kind, p.id AS unit_id, p.conversation, p.plan_id,
			f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch
		FROM pending p LEFT JOIN LATERAL (
			(SELECT f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch FROM assistant_feed f
				WHERE p.kind = 1 AND p.conversation = $1 AND f.conversation = $1 AND f.kind = 'plan'
				AND f.ref = p.id AND f.at > $2 AND f.at <= $3
				AND `+notInArchivedFeedRows+`
				ORDER BY f.at DESC, f.id COLLATE "C" DESC LIMIT 1)
			UNION ALL
			(SELECT f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch
				FROM unnest(ARRAY['task','receipt','report','review']) AS evidence(kind)
				CROSS JOIN LATERAL (
					SELECT f.id, f.at, f.kind, f.ref, f.body, f.turn_id, f.after_item_id, f.causal_seq, f.causal_epoch FROM assistant_feed f
					WHERE p.kind = 2 AND f.conversation = $1 AND f.kind = evidence.kind
					AND f.kind IN ('task', 'receipt', 'report', 'review')
					AND f.ref = p.id AND f.at > $2 AND f.at <= $3
					AND `+notInArchivedFeedRows+`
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
		if n := len(units); n == 0 || units[n-1].ID != unit.ID || units[n-1].Kind != unit.Kind {
			units = append(units, unit)
		}
		if id.Valid {
			last := &units[len(units)-1]
			last.Items = append(last.Items, FeedRow{ID: id.String, Conversation: conversation, At: at.Time,
				Kind: kind.String, Ref: ref.String, Body: body, TurnID: turnID.String, AfterItemID: afterItemID.String,
				CausalSeq: causalSeq.Int64, CausalEpoch: causalEpoch.Int64})
		}
	}
	return units, rows.Err()
}

func execTest(t testing.TB, d *DB, statement string, args ...any) {
	t.Helper()
	if _, err := d.pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

// openPlanned connects one connection whose statements are all planned by mode (plan_cache_mode).
func openPlanned(t testing.TB, url, mode string) *DB {
	t.Helper()
	d, err := Attach(context.Background(), url+"&plan_cache_mode="+mode, ManagerSet, WithMaxConns(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

func pick[T any](rng *rand.Rand, from ...T) T { return from[rng.IntN(len(from))] }

// feedCases is a random data set: conversations of 0 to 60 cards, each size with each shape of archived ids, and few
// enough instants that many cards share one. Some plans and cards stray into chat-0-0, away from what names them.
type feedCases struct {
	conversations, refs []string
	cards               []FeedRow
}

var feedCasesStart = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func feedCasesInstant(rng *rand.Rand) time.Time {
	return feedCasesStart.Add(time.Duration(rng.IntN(6)) * time.Minute)
}

func seedFeedCases(t *testing.T, d *DB, rng *rand.Rand) feedCases {
	t.Helper()
	var data feedCases
	serial := 0
	newID := func() string {
		serial++
		return pick(rng, "a", "A", "b", "B", "_", "\u00e9", "e\u0301", "\u4e2d") + fmt.Sprint(serial)
	}
	for _, size := range []int{0, 3, 30, 60} {
		for shape := range 6 {
			conversation := fmt.Sprintf("chat-%d-%d", size, shape)
			data.conversations = append(data.conversations, conversation)
			refs, plans := []string{"", "absent"}, []string{"absent"}
			for range 4 {
				plan := newID()
				plans = append(plans, plan)
				execTest(t, d, `INSERT INTO task_plans (id, conversation, tasks, state, created_at) VALUES ($1, $2, $3, $4, $5)`,
					plan, pick(rng, conversation, conversation, conversation, "chat-0-0"), pick(rng, `[]`, `[{"permission_deferred":true}]`), pick(rng, "open", "started", "dismissed"), feedCasesInstant(rng))
				todo := newID()
				execTest(t, d, `INSERT INTO todos (id, title, plan_id, done_at, created_at) VALUES ($1, 'Example', $2, $3, $4)`,
					todo, pick(rng, "", "absent", plan), pick(rng, nil, nil, &feedCasesStart), feedCasesInstant(rng))
				refs = append(refs, plan, todo)
			}
			var ids []string
			for range size {
				card := FeedRow{ID: newID(), At: feedCasesInstant(rng), Ref: pick(rng, refs...),
					Kind: pick(rng, "task", "receipt", "report", "review", "plan", "plan", "message", "start_remedy", "machine_handoff")}
				if card.Kind == "plan" {
					card.Ref = pick(rng, plans...)
				}
				execTest(t, d, `INSERT INTO assistant_feed (id, conversation, at, kind, ref, body, sent_at, turn_id, after_item_id, causal_seq, causal_epoch)
					VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $9)`, card.ID,
					pick(rng, conversation, conversation, conversation, conversation, conversation, "chat-0-0"), card.At, card.Kind, card.Ref,
					pick(rng, `{"n":1}`, `{"dismissed_at":null}`, `{"dismissed_at":"2026-12-01T00:00:00Z"}`),
					pick(rng, nil, nil, &feedCasesStart), pick(rng, nil, &conversation), pick(rng, nil, &serial))
				ids = append(ids, card.ID)
				data.cards = append(data.cards, card)
			}
			data.refs = append(data.refs, refs...)
			branch := func(state string, archived ...any) {
				execTest(t, d, `INSERT INTO conversation_branches (id, group_id, machine_id, session_id, replaced_item_id, version_index, kind, feed_ids, state)
					VALUES ($1, 'group', 'box', $2, 'item', 1, 'edit', $3, $4)`, newID(), conversation, archived, state)
			}
			some := func() []any { // about a third of the cards, and an id no card has
				archived := []any{"absent"}
				for _, id := range ids {
					if rng.IntN(3) == 0 {
						archived = append(archived, id)
					}
				}
				return archived
			}
			switch shape { // 0 has no branch
			case 1:
				branch("pending", some()...)
			case 2:
				branch("committed", []any{}...)
			case 3:
				branch("committed", nil, nil)
			case 4:
				branch("committed", slices.Concat(some(), some(), []any{nil, "", 5, true, map[string]int{"a": 1}})...)
			case 5:
				branch("committed", some()...)
				branch("committed", some()...)
				branch("pending", some()...)
			}
		}
	}
	execTest(t, d, `ANALYZE assistant_feed, task_plans, todos, conversation_branches`)
	return data
}

// FeedTail and FeedPending return what their former statements did: rows, order, units and errors.
func TestFeedTailAndPendingMatchAntiJoin(t *testing.T) {
	d, url := historyDB(t)
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(20, 26))
	data := seedFeedCases(t, d, rng)
	modes := map[string]*DB{}
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		modes[mode] = openPlanned(t, url, mode)
	}
	for _, conversation := range append(data.conversations, "absent", "not\x00text") {
		for range 40 {
			floor := pick(rng, time.Time{}, feedCasesInstant(rng))
			until := pick(rng, feedCasesStart.Add(time.Hour), feedCasesInstant(rng))
			limit := pick(rng, -1, 0, 1, 3, 100, 100, 100)
			card := pick(rng, data.cards...)
			beforeID := pick(rng, "", card.ID, "absent")
			mainPlans := pick(rng, false, true)
			afterKind, afterID := 0, ""
			if rng.IntN(2) == 0 {
				afterKind, afterID = 1+rng.IntN(4), pick(rng, card.ID, pick(rng, data.refs...))
			}
			for mode, p := range modes {
				tail, tailErr := p.FeedTail(ctx, conversation, floor, until, card.At, beforeID, limit)
				wantTail, wantErr := feedTailByAntiJoin(ctx, p, conversation, floor, until, card.At, beforeID, limit)
				if !reflect.DeepEqual(tail, wantTail) || fmt.Sprint(tailErr) != fmt.Sprint(wantErr) {
					t.Fatalf("%s: FeedTail(%q, %v, %v, %v, %q, %d)\n got %+v %v\nwant %+v %v",
						mode, conversation, floor, until, card.At, beforeID, limit, tail, tailErr, wantTail, wantErr)
				}
				units, unitsErr := p.FeedPending(ctx, conversation, floor, until, mainPlans, afterKind, afterID, limit)
				wantUnits, wantErr := feedPendingByAntiJoin(ctx, p, conversation, floor, until, mainPlans, afterKind, afterID, limit)
				if !reflect.DeepEqual(units, wantUnits) || fmt.Sprint(unitsErr) != fmt.Sprint(wantErr) {
					t.Fatalf("%s: FeedPending(%q, %v, %v, %t, %d, %q, %d)\n got %+v %v\nwant %+v %v",
						mode, conversation, floor, until, mainPlans, afterKind, afterID, limit, units, unitsErr, wantUnits, wantErr)
				}
			}
		}
	}
}

// seedLongFeed fills d with a main chat of 12,000 cards and 30 short ones of 100, over 600 plans and 800 to-dos of
// which 62 are open, and archives 100 of the main chat's cards. The cards are a minute apart.
func seedLongFeed(t testing.TB, d *DB) {
	t.Helper()
	const chat = `CASE WHEN g % 5 < 4 THEN 'main' ELSE 'short-' || g % 150 / 5 END`
	const start = `'2026-01-01T00:00:00Z'::timestamptz`
	execTest(t, d, `INSERT INTO task_plans (id, conversation, tasks, state, created_at)
		SELECT 'plan-' || g, `+chat+`, jsonb_build_array(jsonb_build_object('prompt', repeat('p', 1500))),
			CASE WHEN g % 50 = 0 THEN 'open' ELSE 'started' END, `+start+` + g * interval '25 minutes'
		FROM generate_series(0, 599) g`)
	execTest(t, d, `INSERT INTO todos (id, title, plan_id, done_at, created_at)
		SELECT 'todo-' || g, 'Task ' || g, CASE WHEN g % 2 = 0 THEN 'plan-' || g * 3 / 4 ELSE '' END,
			CASE WHEN g % 13 <> 1 THEN now() END, `+start+` + g * interval '18 minutes'
		FROM generate_series(0, 799) g`)
	execTest(t, d, `INSERT INTO assistant_feed (id, conversation, at, kind, ref, body, sent_at)
		SELECT 'card-' || g, `+chat+`, `+start+` + g * interval '1 minute', kind,
			CASE kind WHEN 'plan' THEN 'plan-' || g / 25 WHEN 'message' THEN 'inbox-' || g ELSE 'todo-' || g * 4 / 75 END,
			jsonb_build_object('text', repeat(md5(g::text), 12)), CASE WHEN g % 200 <> 1 THEN now() END
		FROM (SELECT g, CASE WHEN g % 100 = 3 THEN 'start_remedy' ELSE
				(ARRAY['task', 'receipt', 'report', 'message', 'review', 'plan', 'receipt', 'message', 'report', 'task'])[g / 7 % 10 + 1]
			END AS kind FROM generate_series(0, 14999) g) cards`)
	execTest(t, d, `INSERT INTO conversation_branches (id, group_id, machine_id, session_id, replaced_item_id, version_index, kind, feed_ids, state)
		SELECT 'branch-' || b, 'group-' || b, 'box', 'main', 'item-' || b, 1, 'edit',
			(SELECT jsonb_agg('card-' || b * 700 + 940 + g) FROM generate_series(1, 5) g), 'committed'
		FROM generate_series(1, 20) b`)
	execTest(t, d, `VACUUM ANALYZE assistant_feed, task_plans, todos, conversation_branches`)
}

// scanNode is the part of EXPLAIN (ANALYZE, FORMAT JSON) that counts the rows a plan reads.
type scanNode struct {
	Relation string     `json:"Relation Name"`
	Rows     float64    `json:"Actual Rows"`
	Filtered float64    `json:"Rows Removed by Filter"`
	Loops    float64    `json:"Actual Loops"`
	Plans    []scanNode `json:"Plans"`
}

func (n scanNode) rowsRead(table string) float64 {
	var rows float64
	if n.Relation == table {
		rows = (n.Rows + n.Filtered) * n.Loops
	}
	for _, child := range n.Plans {
		rows += child.rowsRead(table)
	}
	return rows
}

// cachedRowsRead executes the one statement on table that d's connection has cached and returns how many of the table's
// rows it reads, those its filters drop included.
func cachedRowsRead(t *testing.T, d *DB, table, args string) float64 {
	t.Helper()
	ctx := context.Background()
	var name string
	if err := d.pool.QueryRow(ctx, `SELECT name FROM pg_prepared_statements WHERE statement LIKE '%FROM ' || $1 || '%'`, table).Scan(&name); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := d.pool.QueryRow(ctx, `EXPLAIN (ANALYZE, FORMAT JSON) EXECUTE `+pgx.Identifier{name}.Sanitize()+args).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plans []struct{ Plan scanNode }
	if err := json.Unmarshal(raw, &plans); err != nil {
		t.Fatal(err)
	}
	return plans[0].Plan.rowsRead(table)
}

// A page's cost follows the page, not the chat, also under the generic plan a connection turns to after five
// executions: FeedTail stops at its limit, and FeedPending does not read the window again for each unit.
func TestFeedTailAndPendingReadBoundedRows(t *testing.T) {
	d, url := historyDB(t)
	seedLongFeed(t, d)
	ctx := context.Background()
	until := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
		tail := openPlanned(t, url, mode)
		if rows, err := tail.FeedTail(ctx, "main", time.Time{}, until, time.Time{}, "", 81); err != nil || len(rows) != 81 {
			t.Fatalf("%s: FeedTail returned %d cards, %v", mode, len(rows), err)
		}
		if n := cachedRowsRead(t, tail, "assistant_feed", `('main', '0001-01-01T00:00:00Z', '2026-02-01T00:00:00Z', 81)`); n > 500 {
			t.Errorf("%s: FeedTail read %.0f rows for a page of 81", mode, n)
		}
		pending := openPlanned(t, url, mode)
		if units, err := pending.FeedPending(ctx, "main", time.Time{}, until, true, 0, "", 101); err != nil || len(units) != 101 {
			t.Fatalf("%s: FeedPending returned %d units, %v", mode, len(units), err)
		}
		// The table has 15,000 rows. Reading the window for each unit takes 3,000,000.
		if n := cachedRowsRead(t, pending, "assistant_feed", `('main', '0001-01-01T00:00:00Z', '2026-02-01T00:00:00Z', true, 0, '', 101)`); n > 15000 {
			t.Errorf("%s: FeedPending read %.0f rows for 101 units", mode, n)
		}
	}
}

// benchmarkSettled times read on one connection from its seventh execution on. Postgres plans the first five with
// their arguments and may then keep a generic plan.
func benchmarkSettled(b *testing.B, read func(d *DB) error) {
	d := openPlanned(b, os.Getenv(dbtest.Env), "auto")
	for range 6 {
		if err := read(d); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := read(d); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkFeedPendingAfterFiveExecutions reads the first page of pending units, 100 and one to tell whether more follow.
func BenchmarkFeedPendingAfterFiveExecutions(b *testing.B) {
	seedLongFeed(b, open(b))
	until := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	b.Run("main-chat-12000-cards", func(b *testing.B) {
		benchmarkSettled(b, func(d *DB) error {
			_, err := d.FeedPending(b.Context(), "main", time.Time{}, until, true, 0, "", 101)
			return err
		})
	})
	b.Run("short-chat-100-cards", func(b *testing.B) {
		benchmarkSettled(b, func(d *DB) error {
			_, err := d.FeedPending(b.Context(), "short-1", time.Time{}, until, false, 0, "", 101)
			return err
		})
	})
}

// BenchmarkFeedTailOf12000CardsAfterFiveExecutions reads the newest 81 cards of the main chat.
func BenchmarkFeedTailOf12000CardsAfterFiveExecutions(b *testing.B) {
	seedLongFeed(b, open(b))
	until := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	benchmarkSettled(b, func(d *DB) error {
		_, err := d.FeedTail(b.Context(), "main", time.Time{}, until, time.Time{}, "", 81)
		return err
	})
}
