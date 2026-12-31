package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// lockTodosByRow is lockTodosTx as it was: two round trips a row, one for the lock and one for a read it drops.
func lockTodosByRow(ctx context.Context, tx pgx.Tx, ids []string) error {
	for _, id := range ids {
		if _, err := lockTodoShare(ctx, tx, id); err != nil {
			return err
		}
	}
	_, err := syncTrackedTx(ctx, tx, ids)
	return err
}

// scopeMembersByRow is scopeMembersTx as it was: a read a live member.
func scopeMembersByRow(ctx context.Context, tx pgx.Tx, scopeID string) ([]ScopeMember, error) {
	rows, err := tx.Query(ctx, `SELECT m.source_key, m.todo_id, m.instance_id, m.origin_ref, i.revision, i.closed
		FROM project_todo_mappings m JOIN project_todo_instances i ON i.instance_id = m.instance_id
		WHERE m.scope_id = $1 ORDER BY m.source_key FOR SHARE OF m`, scopeID)
	if err != nil {
		return nil, err
	}
	members, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ScopeMember, error) {
		var m ScopeMember
		err := r.Scan(&m.SourceKey, &m.TodoID, &m.InstanceID, &m.OriginRef, &m.Revision, &m.Closed)
		return m, err
	})
	if err != nil {
		return nil, err
	}
	for i := range members {
		if members[i].Closed {
			continue
		}
		r, err := getTodo(ctx, tx, members[i].TodoID, false)
		if err != nil && !errors.Is(err, ErrTodoNotFound) {
			return nil, err
		}
		members[i].Row = r
	}
	return members, nil
}

type lockTodosFunc func(context.Context, pgx.Tx, []string) error

// seedMembers makes an enabled scope of n mapped to-dos named project-0001 and on, and its reader. ptDelivering takes
// no *testing.B, and a transaction for each to-do.
func seedMembers(tb testing.TB, d *DB, project string, n int) (*ProjectTodoScope, ProjectTodoPrincipal) {
	tb.Helper()
	ctx := context.Background()
	s, err := d.CreateProjectTodoScope(ctx, project, "ns-synth", ptManager, "owner-synth")
	if err != nil {
		tb.Fatal(err)
	}
	_, token, err := d.IssueProjectTodoCredential(ctx, s.ID, ProjectTodoReader, "owner-synth")
	if err != nil {
		tb.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE project_todo_scopes SET status = 'enabled' WHERE scope_id = $1`, []any{s.ID}},
		{`INSERT INTO todos (id, title, notes, project, created_at, updated_at)
			SELECT $1::text || to_char(n, '"-"FM0000'), 'to-do ' || n, repeat('notes ', 20), $1, now(), now() FROM generate_series(1, $2::int) n`, []any{project, n}},
		{`INSERT INTO project_todo_instances (todo_id, instance_id, scope_id, tracked_digest, tracked_project, todo_created_at)
			SELECT t.id, 'pti_' || md5(t.id), $1, ` + trackedDigest + `, t.project, t.created_at FROM todos t WHERE t.project = $2`, []any{s.ID, project}},
		{`INSERT INTO project_todo_mappings (scope_id, source_key, todo_id, instance_id, origin_ref, body_digest, via)
			SELECT $1, 'ledger-issue:' || right(todo_id, 4)::int, todo_id, instance_id, tracked_digest, tracked_digest, 'create'
			FROM project_todo_instances WHERE scope_id = $1`, []any{s.ID}},
	} {
		if _, err := d.pool.Exec(ctx, q.sql, q.args...); err != nil {
			tb.Fatal(err)
		}
	}
	p, ok, err := d.LookupProjectTodoCredential(ctx, Sha256Hex([]byte(token)), ptManager)
	if err != nil || !ok {
		tb.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	return s, p
}

func memberIDs(tb testing.TB, d *DB, scopeID string) []string {
	tb.Helper()
	ids, err := d.ProjectTodoIDsOfScope(context.Background(), scopeID)
	if err != nil {
		tb.Fatal(err)
	}
	return ids
}

// shownSnaps is a snapshot of every to-do as it is stored, shown.
func shownSnaps(tb testing.TB, d *DB) map[string]ProjectTodoSnap {
	tb.Helper()
	todos, err := d.ListTodos(context.Background())
	if err != nil {
		tb.Fatal(err)
	}
	snaps := map[string]ProjectTodoSnap{}
	for _, r := range todos {
		snaps[r.ID] = ProjectTodoSnap{Present: true, Shown: true, Fields: rowSnapDigest(&r)}
	}
	return snaps
}

func textRows(t *testing.T, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string, args ...any) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// scopeRead is what a locking read of a scope returns, writes and holds.
type scopeRead struct {
	Members           []ScopeMember
	Instances, Events []string
	Free              map[string][]string // by lock: the rows another transaction can take it on
}

// readScope runs a locking read and rolls it back.
func readScope(t *testing.T, d *DB, scopeID string, lock lockTodosFunc, read func(context.Context, pgx.Tx, string) ([]ScopeMember, error)) scopeRead {
	t.Helper()
	ctx := context.Background()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := lock(ctx, tx, memberIDs(t, d, scopeID)); err != nil {
		t.Fatal(err)
	}
	members, err := read(ctx, tx, scopeID)
	if err != nil {
		t.Fatal(err)
	}
	out := scopeRead{Members: members, Free: map[string][]string{},
		Instances: textRows(t, tx, `SELECT i::text FROM project_todo_instances i ORDER BY todo_id`),
		Events: textRows(t, tx, `SELECT concat_ws('|', todo_id, instance_id, scope_id, kind, revision, project, last_revision, deleted_via)
			FROM todo_instance_events ORDER BY id`)}
	for _, from := range []string{`id FROM todos ORDER BY id`, `todo_id FROM project_todo_instances ORDER BY todo_id`,
		`todo_id FROM project_todo_mappings ORDER BY todo_id`} {
		for _, mode := range []string{` FOR SHARE`, ` FOR NO KEY UPDATE`, ` FOR UPDATE`} {
			out.Free[from+mode] = textRows(t, d.pool, `SELECT `+from+mode+` SKIP LOCKED`)
		}
	}
	return out
}

func TestScopeMembersMatchReadsByRow(t *testing.T) {
	d, ctx := open(t), t.Context()
	s, reader := seedMembers(t, d, "proj-mixed", 40)
	empty, emptyReader := seedMembers(t, d, "proj-empty", 0)
	writes := []string{
		"UPDATE todos SET title = title || ' \u00e9\u4e00' WHERE id = $1",
		`UPDATE todos SET notes = '', done_at = now() WHERE id = $1`,
		`UPDATE todos SET start_error = 'failed', after_ids = array_append(after_ids, 'other') WHERE id = $1`,
		`UPDATE todos SET priority = 'high' WHERE id = $1`, // not tracked
		`UPDATE todos SET project = 'proj-elsewhere' WHERE id = $1`,
		`UPDATE todos SET project = 'proj-mixed' WHERE id = $1`,
		`UPDATE todos SET created_at = created_at + interval '1 second' WHERE id = $1`, // another to-do with the id
		`DELETE FROM todos WHERE id = $1`,
		`INSERT INTO todos (id, title, project, created_at, updated_at) VALUES ($1, 'again', 'proj-mixed', now(), now()) ON CONFLICT DO NOTHING`,
		`UPDATE project_todo_instances SET closed = true, tracked_digest = NULL WHERE todo_id = $1`,
	}
	rng := rand.New(rand.NewPCG(5, 26))
	for round := range 6 {
		for _, id := range memberIDs(t, d, s.ID) {
			if rng.IntN(3) == 0 {
				if _, err := d.pool.Exec(ctx, writes[rng.IntN(len(writes))], id); err != nil {
					t.Fatal(err)
				}
			}
		}
		var want scopeRead
		for _, scopeID := range []string{empty.ID, s.ID} {
			want = readScope(t, d, scopeID, lockTodosByRow, scopeMembersByRow)
			if got := readScope(t, d, scopeID, lockTodosTx, scopeMembersTx); !reflect.DeepEqual(got, want) {
				g, _ := json.Marshal(got)
				w, _ := json.Marshal(want)
				t.Fatalf("round %d, scope %s:\ngot  %s\nwant %s", round, scopeID, g, w)
			}
		}
		// ScopeMembers keeps the sync, so the next round starts from it.
		listed := []PreviewMember{}
		for _, m := range want.Members {
			if m.Row != nil && m.Row.Project == s.Project {
				listed = append(listed, previewMember(m.SourceKey, m.TodoID, m.InstanceID, m.Revision, m.Row))
			}
		}
		res, err := d.ScopeMembers(ctx, reader, reader.BindingID, ptManager, RouteList, shownSnaps(t, d))
		if err != nil || !reflect.DeepEqual(res.Members, listed) {
			t.Fatalf("round %d: %+v %v\nwant %+v", round, res, err, listed)
		}
	}
	res, err := d.ScopeMembers(ctx, emptyReader, emptyReader.BindingID, ptManager, RouteList, nil)
	if err != nil || res.Members == nil || len(res.Members) != 0 {
		t.Fatalf("no members: %+v %v", res, err)
	}
	reader.CredentialID = "ptk_unknown"
	if res, err = d.ScopeMembers(ctx, reader, reader.BindingID, ptManager, RouteList, nil); err != nil || res.Refused == nil || res.Refused.Code != "credential_unknown" {
		t.Fatalf("unknown credential: %+v %v", res, err)
	}
}

// holdTodo locks to-do id in a transaction of its own until release.
func holdTodo(t *testing.T, d *DB, id string) (release func()) {
	t.Helper()
	tx, err := d.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release = func() { _ = tx.Rollback(context.Background()) }
	t.Cleanup(release)
	if _, err := tx.Exec(context.Background(), `SELECT 1 FROM todos WHERE id = $1 FOR UPDATE`, id); err != nil {
		t.Fatal(err)
	}
	return release
}

func TestLockTodosWaitsInTheCallersOrder(t *testing.T) {
	d, ctx := open(t), t.Context()
	s, _ := seedMembers(t, d, "proj-order", 5)
	up := memberIDs(t, d, s.ID)
	down := slices.Clone(up)
	slices.Reverse(down)
	for name, lock := range map[string]lockTodosFunc{"by row": lockTodosByRow, "current": lockTodosTx} {
		for _, ids := range [][]string{up, down} {
			release := holdTodo(t, d, ids[2])
			done := make(chan error, 1)
			go func() {
				done <- d.Transaction(ctx, func(tx pgx.Tx) error { return lock(ctx, tx, ids) })
			}()
			waitForPGBackendLock(t, d, ctx, "", done)
			if got := textRows(t, d.pool, `SELECT id FROM todos ORDER BY array_position($1::text[], id) FOR UPDATE SKIP LOCKED`, ids); !slices.Equal(got, ids[3:]) {
				t.Fatalf("%s: waiting for %s, %v are not locked; want %v", name, ids[2], got, ids[3:])
			}
			release()
			if err := <-done; err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
	}
}

// A wait that ends without the lock: the error, the refusals counted and the connections lost are those of the locks
// by row. The held row is the third of five, or one so late that the server has already sent answers.
func TestLockTodosErrorsMatchLocksByRow(t *testing.T) {
	open(t)
	type ended struct {
		Err           error
		Refused, Lost int64
	}
	for _, c := range []struct {
		name                  string
		lockTimeout, deadline time.Duration
		cancel                bool
		text                  string
		refused               int64
	}{
		{"lock timeout", 100 * time.Millisecond, time.Minute, false, "SQLSTATE 55P03", 1},
		{"deadline", 0, 500 * time.Millisecond, false, "context deadline exceeded", 0},
		{"cancelled", 0, time.Minute, true, "context canceled", 0},
	} {
		d, _ := guardedTestDB(t, AllSets, WithSessionTimeouts(0, c.lockTimeout))
		for n, held := range map[int]int{5: 2, 200: 150} {
			s, reader := seedMembers(t, d, fmt.Sprintf("proj-%s-%d", c.name, n), n)
			ids := memberIDs(t, d, s.ID)
			end := func(call func(context.Context) error) ended {
				defer holdTodo(t, d, ids[held])()
				ctx, cancel := context.WithTimeout(t.Context(), c.deadline)
				defer cancel()
				before, done := d.PoolStats(), make(chan error, 1)
				go func() { done <- call(ctx) }()
				if c.cancel {
					waitForPGBackendLock(t, d, t.Context(), "", done)
					cancel()
				}
				err, after := <-done, d.PoolStats()
				return ended{err, after.LockNotAvailableTotal - before.LockNotAvailableTotal, after.AbnormalDestroyTotal - before.AbnormalDestroyTotal}
			}
			locking := func(lock lockTodosFunc) func(context.Context) error {
				return func(ctx context.Context) error {
					return d.Transaction(ctx, func(tx pgx.Tx) error { return lock(ctx, tx, ids) })
				}
			}
			want := end(locking(lockTodosByRow))
			if want.Err == nil || !strings.Contains(want.Err.Error(), c.text) || want.Refused != c.refused {
				t.Fatalf("%s, row %d of %d, by row: %+v", c.name, held+1, n, want)
			}
			for name, call := range map[string]func(context.Context) error{
				"lockTodosTx": locking(lockTodosTx),
				"ScopeMembers": func(ctx context.Context) error {
					_, err := d.ScopeMembers(ctx, reader, reader.BindingID, ptManager, RouteList, nil)
					return err
				},
			} {
				if got := end(call); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s, row %d of %d, %s: %+v (%#v)\nby row: %+v (%#v)", c.name, held+1, n, name, got, got.Err, want, want.Err)
				}
			}
		}
	}
}

func TestLockTodosCancelledBeforeMatchesLocksByRow(t *testing.T) {
	d := open(t)
	s, _ := seedMembers(t, d, "proj-cancelled", 3)
	for _, ids := range [][]string{nil, memberIDs(t, d, s.ID)} {
		run := func(lock lockTodosFunc) error {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			return d.Transaction(ctx, func(tx pgx.Tx) error {
				cancel()
				return lock(ctx, tx, ids)
			})
		}
		want := run(lockTodosByRow)
		if got := run(lockTodosTx); !errors.Is(want, context.Canceled) || !reflect.DeepEqual(got, want) {
			t.Fatalf("%d ids: %#v, by row %#v", len(ids), got, want)
		}
	}
}

// A write that commits during the wait for its row is in the sync that follows the locks.
func TestLockTodosSyncsWhatItWaitedFor(t *testing.T) {
	d, ctx := open(t), t.Context()
	s, _ := seedMembers(t, d, "proj-waited", 1)
	ids := memberIDs(t, d, s.ID)
	for i, lock := range []lockTodosFunc{lockTodosByRow, lockTodosTx} {
		done := make(chan error, 1)
		if err := d.Transaction(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE todos SET title = title || '+' WHERE id = $1`, ids[0]); err != nil {
				return err
			}
			go func() { done <- d.Transaction(ctx, func(tx pgx.Tx) error { return lock(ctx, tx, ids) }) }()
			waitForPGBackendLock(t, d, ctx, "", done)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if got := textRows(t, d.pool, `SELECT revision::text FROM project_todo_instances`); !slices.Equal(got, []string{fmt.Sprint(2 + i)}) {
			t.Fatalf("lock %d: revision %v", i, got)
		}
	}
}

// The to-dos' table is locked elsewhere, and the statements are prepared: the refusal comes with the rows.
func TestScopeMembersReadRefusedMatchesReadsByRow(t *testing.T) {
	holder, ctx := open(t), t.Context()
	d, _ := guardedTestDB(t, AllSets, WithSessionTimeouts(0, 100*time.Millisecond), WithMaxConns(1))
	s, _ := seedMembers(t, d, "proj-refused", 2)
	refused := func(read func(context.Context, pgx.Tx, string) ([]ScopeMember, error)) error {
		call := func() error {
			return d.Transaction(ctx, func(tx pgx.Tx) error { _, err := read(ctx, tx, s.ID); return err })
		}
		if err := call(); err != nil {
			t.Fatal(err)
		}
		tx, err := holder.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx) //nolint:errcheck
		if _, err := tx.Exec(ctx, `LOCK TABLE todos`); err != nil {
			t.Fatal(err)
		}
		return call()
	}
	want := refused(scopeMembersByRow)
	if got := refused(scopeMembersTx); want == nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v, by row %v", got, want)
	}
}

// Writers change a tracked field that no snapshot covers: every list stays whole while each of them syncs revisions.
func TestScopeMembersBesideWriters(t *testing.T) {
	d, ctx := open(t), t.Context()
	s, reader := seedMembers(t, d, "proj-busy", 8)
	ids, snaps := memberIDs(t, d, s.ID), shownSnaps(t, d)
	var wg sync.WaitGroup
	for w := range 3 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(9, uint64(w)))
			for i := range 40 {
				pair := rng.Perm(len(ids))[:2]
				slices.Sort(pair)
				if err := d.Transaction(ctx, func(tx pgx.Tx) error {
					for _, k := range pair {
						if _, err := tx.Exec(ctx, `UPDATE todos SET after_ids = ARRAY[$2] WHERE id = $1`, ids[k], fmt.Sprintf("%d-%d", w, i)); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					t.Errorf("writer: %v", err)
					return
				}
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			for range 30 {
				res, err := d.ScopeMembers(ctx, reader, reader.BindingID, ptManager, RouteList, snaps)
				if err != nil || len(res.Members) != len(ids) {
					t.Errorf("reader: %+v %v", res, err)
					return
				}
			}
		})
	}
	wg.Go(func() {
		for range 30 {
			if err := d.syncProjectTodoScope(ctx, s.ID); err != nil {
				t.Errorf("sync: %v", err)
				return
			}
		}
	})
	wg.Wait()
	res, err := d.ScopeMembers(ctx, reader, reader.BindingID, ptManager, RouteList, snaps)
	if err != nil {
		t.Fatal(err)
	}
	var revised, events int64
	for _, m := range res.Members {
		revised += m.Version - 1
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM todo_instance_events WHERE kind = 'revised'`).Scan(&events); err != nil || revised == 0 || events != revised {
		t.Fatalf("%d events for %d revisions: %v", events, revised, err)
	}
}

// tripConn counts round trips: a read that follows a write.
type tripConn struct {
	net.Conn
	wrote atomic.Bool
	trips *atomic.Int64
}

func (c *tripConn) Write(p []byte) (int, error) {
	c.wrote.Store(true)
	return c.Conn.Write(p)
}

func (c *tripConn) Read(p []byte) (int, error) {
	if c.wrote.Swap(false) {
		c.trips.Add(1)
	}
	return c.Conn.Read(p)
}

// tripCountedDB is a handle of one connection on the test database that counts its round trips.
func tripCountedDB(tb testing.TB) (*DB, *atomic.Int64) {
	tb.Helper()
	cfg, err := pgxpool.ParseConfig(os.Getenv("PERSONA_TEST_DATABASE_URL"))
	if err != nil {
		tb.Fatal(err)
	}
	cfg.MaxConns = 1
	trips := &atomic.Int64{}
	dial := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &tripConn{Conn: c, trips: trips}, nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	return &DB{pool: wrapPool(pool)}, trips
}

// countedMembers is a list of n members on a connection that has its statements prepared, and the round trips made.
func countedMembers(tb testing.TB, n int) (list func(), trips *atomic.Int64) {
	tb.Helper()
	seed := open(tb)
	_, reader := seedMembers(tb, seed, "proj-counted", n)
	seedMembers(tb, seed, "proj-others", 2000)
	if _, err := seed.pool.Exec(context.Background(), `ANALYZE todos, project_todo_instances, project_todo_mappings`); err != nil {
		tb.Fatal(err)
	}
	snaps := shownSnaps(tb, seed)
	d, trips := tripCountedDB(tb)
	list = func() {
		res, err := d.ScopeMembers(context.Background(), reader, reader.BindingID, ptManager, RouteList, snaps)
		if err != nil || len(res.Members) != n {
			tb.Fatalf("%+v %v", res, err)
		}
	}
	list()
	trips.Store(0)
	return list, trips
}

func TestScopeMembersRoundTripsDoNotGrow(t *testing.T) {
	count := func(n int) int64 {
		list, trips := countedMembers(t, n)
		list()
		return trips.Load()
	}
	if few, many := count(2), count(40); few != many {
		t.Fatalf("%d round trips for 2 members, %d for 40", few, many)
	}
}

// BenchmarkScopeMembersList is one list of a scope next to 2,000 other to-dos, on a connection to a local Postgres.
func BenchmarkScopeMembersList(b *testing.B) {
	for _, n := range []int{0, 5, 20, 200} {
		b.Run(fmt.Sprintf("members=%d", n), func(b *testing.B) {
			list, trips := countedMembers(b, n)
			b.ReportAllocs()
			for b.Loop() {
				list()
			}
			b.ReportMetric(float64(trips.Load())/float64(b.N), "roundtrips/op")
		})
	}
}
