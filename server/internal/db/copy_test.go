package db

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The manager's tables copy from a shared database into its own as they are: rows (a parent before what refers to
// it), settings, values of every kind; sequences go on past them; a second copy replaces the first; the source is
// left as it was.
func TestCopyTables(t *testing.T) {
	ctx := context.Background()
	from, err := Open(ctx, migratedDatabase(t, AllSets), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	for _, q := range []string{
		`INSERT INTO assistant_space_docs(slug,content,digest,epoch) VALUES('qa-plain','',repeat('a',64),repeat('b',32))`,
		`INSERT INTO assistant_space_node_sync(slug,machine_id,digest) VALUES('qa-plain','node-a',repeat('a',64))`,
		`INSERT INTO assistant_space_doc_history(slug,revision,content,digest) VALUES('qa-plain',1,'',repeat('a',64))`,
		`INSERT INTO todos (id, title, notes) VALUES ('t1', '早报', 'a line
and a tab	and a \ backslash')`,
		`INSERT INTO todo_agents (todo_id, machine_id, session_id) VALUES ('t1', 'm', 's')`,
		`INSERT INTO settings (key, value) VALUES ('assistant', '{"main":"m-1","list":[1,2]}')`,
	} {
		if _, err := from.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := from.OutboxAdd(ctx, OutboxItem{ID: "ntf_1", Kind: "push", Body: []byte{0, 1, 2, 255}, CreatedAt: time.Now()}, 10, time.Time{}); err != nil {
		t.Fatal(err)
	}
	rep, err := CopyTables(ctx, from, to, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"assistant_space_docs", "assistant_space_doc_history", "assistant_space_node_sync"} {
		if rep.Rows[table] != 1 {
			t.Fatalf("missing copy of %s", table)
		}
	}
	if rep.Rows["todos"] != 1 || rep.Rows["todo_agents"] != 1 || rep.Rows["settings"] != 1 || rep.Rows["manager_outbox"] != 1 {
		t.Fatalf("copied %v", rep.Rows)
	}
	if _, ok, err := to.MovedIn(ctx); err != nil || !ok {
		t.Fatalf("the copy is not recorded with the data: %v %v", ok, err)
	}
	if _, ok, _ := from.MovedIn(ctx); ok {
		t.Fatal("recorded in the source")
	}
	// Never a second copy over the first (its data may have changed since).
	if _, err := CopyTables(ctx, from, to, t.Logf); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("copied over the first copy: %v", err)
	}
	var notes, value string
	if err := to.pool.QueryRow(ctx, `SELECT notes FROM todos WHERE id = 't1'`).Scan(&notes); err != nil || notes != "a line\nand a tab\tand a \\ backslash" {
		t.Fatalf("notes %q %v", notes, err)
	}
	if err := to.pool.QueryRow(ctx, `SELECT value::text FROM settings WHERE key = 'assistant'`).Scan(&value); err != nil || value != `{"list": [1, 2], "main": "m-1"}` {
		t.Fatalf("settings %q %v", value, err)
	}
	var n int
	items, err := to.OutboxItems(ctx, 10)
	if err != nil || len(items) != 1 || string(items[0].Body) != string([]byte{0, 1, 2, 255}) {
		t.Fatalf("outbox %+v %v", items, err)
	}
	// Its sequence goes on past what was copied.
	if err := to.OutboxAdd(ctx, OutboxItem{ID: "ntf_2", Kind: "push", Body: []byte(`{}`), CreatedAt: time.Now()}, 10, time.Time{}); err != nil {
		t.Fatalf("a new row after the copy: %v", err)
	}
	if items, _ := to.OutboxItems(ctx, 10); len(items) != 2 || items[1].Seq <= items[0].Seq {
		t.Fatalf("after the copy: %+v", items)
	}
	if err := from.pool.QueryRow(ctx, `SELECT count(*) FROM todos`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the source changed: %d %v", n, err)
	}
}

// The destination's triggers do not run on the copied rows: node_sessions' would write the session_creation_receipts
// copied after it (a duplicate key, at every start). They run again after.
func TestCopyTablesLeavesTriggersOut(t *testing.T) {
	ctx := context.Background()
	from, err := Open(ctx, migratedDatabase(t, AllSets), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	const triggers = `SELECT string_agg(tgrelid::regclass || '.' || tgname || '=' || tgenabled::text, ',' ORDER BY tgrelid::regclass::text, tgname)
		FROM pg_trigger WHERE NOT tgisinternal`
	var before, after string
	if err := to.pool.QueryRow(ctx, triggers).Scan(&before); err != nil {
		t.Fatal(err)
	}
	const session = `INSERT INTO node_sessions (machine_id, session_id, creation_id, incarnation) VALUES ('m', $1, $2, $3)`
	if _, err := from.pool.Exec(ctx, session, "s1", "c1", "i1"); err != nil {
		t.Fatal(err)
	}
	rep, err := CopyTables(ctx, from, to, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rows["node_sessions"] != 1 || rep.Rows["session_creation_receipts"] != 1 {
		t.Fatalf("copied %v", rep.Rows)
	}
	if err := to.pool.QueryRow(ctx, triggers).Scan(&after); err != nil || after != before {
		t.Fatalf("triggers after the copy %s, before %s: %v", after, before, err)
	}
	if _, err := to.pool.Exec(ctx, session, "s2", "c2", "i2"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := to.pool.QueryRow(ctx, `SELECT count(*) FROM session_creation_receipts`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("receipts after a new session: %d %v", n, err)
	}
}

// Rows older than a NOT VALID constraint may break it: they are copied as they are, and the constraint is there after,
// for the new ones.
func TestCopyTablesKeepsRowsOlderThanAConstraint(t *testing.T) {
	ctx := context.Background()
	from, err := Open(ctx, migratedDatabase(t, AllSets), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	const constraints = `SELECT string_agg(conrelid::regclass || ' ' || conname || ' ' || pg_get_constraintdef(oid), ', '
		ORDER BY conrelid::regclass::text, conname) FROM pg_constraint WHERE NOT convalidated`
	var before, after string
	if err := to.pool.QueryRow(ctx, constraints).Scan(&before); err != nil {
		t.Fatal(err)
	}
	const round = `INSERT INTO task_estimate_rounds (round_id, todo_id, brief_id, plan_id, dispatched_at, kind, read_only, role, tier, machine_id, repository)
		VALUES ($1, 't1', 'b1', 'p1', now(), 'code', false, '', '', 'm', '')`
	for _, q := range []string{
		`INSERT INTO todos (id, title) VALUES ('t1', 'a')`,
		`INSERT INTO task_briefs (id, brief) VALUES ('b1', '{}')`,
		`ALTER TABLE task_estimate_rounds DROP CONSTRAINT task_estimate_rounds_role_check`,
		strings.Replace(round, "$1", "'r1'", 1),
		`ALTER TABLE task_estimate_rounds ADD CONSTRAINT task_estimate_rounds_role_check CHECK (role IN ('worker', 'leader')) NOT VALID`,
	} {
		if _, err := from.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := CopyTables(ctx, from, to, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Rows["task_estimate_rounds"] != 1 {
		t.Fatalf("copied %v", rep.Rows)
	}
	if err := to.pool.QueryRow(ctx, constraints).Scan(&after); err != nil || after != before {
		t.Fatalf("NOT VALID constraints after the copy %s, before %s: %v", after, before, err)
	}
	var refused *pgconn.PgError
	if _, err := to.pool.Exec(ctx, round, "r2"); !errors.As(err, &refused) || refused.ConstraintName != "task_estimate_rounds_role_check" {
		t.Fatalf("a new row that breaks the constraint: %v", err)
	}
}

func TestCopyTablesProtectsControlledMigrationReceipts(t *testing.T) {
	for _, side := range []string{"source", "destination"} {
		t.Run(side, func(t *testing.T) {
			ctx := t.Context()
			from, err := Open(ctx, migratedDatabase(t, AllSets), AllSets)
			if err != nil {
				t.Fatal(err)
			}
			defer from.Close()
			to, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			defer to.Close()
			// Seed the persisted receipt of a controlled manager cutover.
			changed := from
			if side == "destination" {
				changed = to
			}
			if _, err := changed.pool.Exec(ctx, `INSERT INTO schema_migrations (version, name, part)
				VALUES (-2, 'upgrade:manager-cutover', 'upgrade:manager')`); err != nil {
				t.Fatal(err)
			}
			if _, err := CopyTables(ctx, from, to, nil); !errors.Is(err, ErrManagerGenerationCopy) {
				t.Fatalf("copy with a cutover in the %s: %v", side, err)
			}
			if _, moved, err := to.MovedIn(ctx); moved || err != nil {
				t.Fatalf("destination move record = %v, error = %v", moved, err)
			}
			// Old-table cleanup builds its drop candidates from Tables on both databases.
			for _, d := range []*DB{from, to} {
				tables, err := d.Tables(ctx)
				if err != nil || slices.Contains(tables, "schema_migrations") {
					t.Fatalf("cleanup candidates = %v, error = %v", tables, err)
				}
			}
			ledger, err := ReadMigrationLedger(ctx, changed)
			if err != nil {
				t.Fatal(err)
			}
			if receipt, ok := ledger.Receipt(ManagerMigrationTrack(), "manager-cutover"); !ok || receipt.Generation != 2 {
				t.Fatalf("receipt = %+v, found = %v", receipt, ok)
			}
		})
	}
}

// The move waits for the managers running on the shared database (the lock's share) and for connections of a build
// from before (no application_name), and gives up after its wait.
func TestLockManagerMove(t *testing.T) {
	ctx := context.Background()
	url := migratedDatabase(t, ManagerSet)
	running, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	mover, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer mover.Close()
	share, err := HoldManagerShare(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if err := share.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mover.LockManagerMove(ctx, 700*time.Millisecond); !errors.Is(err, ErrManagerBusy) {
		t.Fatalf("moved while a manager runs: %v", err)
	}
	share.Release()
	unlock, err := mover.LockManagerMove(ctx, 5*time.Second)
	if err != nil {
		t.Fatalf("after it stopped: %v", err)
	}
	unlock()
	// A connection that gives no application_name (a build from before) holds it back too.
	old, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mover.LockManagerMove(ctx, 700*time.Millisecond); !errors.Is(err, ErrManagerBusy) {
		t.Fatalf("moved while an older build is connected: %v", err)
	}
	_ = old.Close(ctx)
	unlock, err = mover.LockManagerMove(ctx, 5*time.Second)
	if err != nil {
		t.Fatalf("after the older build left: %v", err)
	}
	unlock()
}

// A copy into data that is there already, or into the source itself, is refused before it touches anything.
func TestCopyTablesRefuses(t *testing.T) {
	ctx := context.Background()
	url := migratedDatabase(t, AllSets)
	from, err := Open(ctx, url, AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	same, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer same.Close()
	if _, err := CopyTables(ctx, from, same, t.Logf); !errors.Is(err, ErrSameDatabase) {
		t.Fatalf("into itself: %v", err)
	}
	to, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if _, err := to.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('live', 'written there')`); err != nil {
		t.Fatal(err)
	}
	if _, err := CopyTables(ctx, from, to, t.Logf); !errors.Is(err, ErrNotEmpty) {
		t.Fatalf("over data there: %v", err)
	}
	var n int
	if err := to.pool.QueryRow(ctx, `SELECT count(*) FROM todos WHERE id = 'live'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the data there: %d %v", n, err)
	}
}

// Dates and times mean the same on both sides whatever each server's DateStyle is.
func TestCopyTablesKeepsDates(t *testing.T) {
	ctx := context.Background()
	src, dst := migratedDatabase(t, AllSets), migratedDatabase(t, ManagerSet)
	for url, style := range map[string]string{src: "SQL, DMY", dst: "SQL, MDY"} {
		c, err := pgx.Connect(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Exec(ctx, `ALTER DATABASE `+pgx.Identifier{DatabaseName(url)}.Sanitize()+` SET DateStyle = '`+style+`'`); err != nil {
			t.Fatal(err)
		}
		_ = c.Close(ctx)
	}
	from, err := Open(ctx, src, AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := Open(ctx, dst, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if _, err := from.pool.Exec(ctx, `INSERT INTO todos (id, title, created_at) VALUES ('t1', 'x', '2026-03-11 10:00:00+00')`); err != nil {
		t.Fatal(err)
	}
	if _, err := CopyTables(ctx, from, to, t.Logf); err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := to.pool.QueryRow(ctx, `SELECT created_at FROM todos WHERE id = 't1'`).Scan(&at); err != nil || at.UTC().Month() != time.March || at.UTC().Day() != 11 {
		t.Fatalf("the date: %v %v", at, err)
	}
}

// HubTables are exactly the tables a database the hub's set alone was migrated with has.
func TestHubTablesAreTheHubSets(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, migratedDatabase(t, HubSet), HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	got, err := d.Tables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := HubTables()
	for _, tbl := range got {
		if !slices.Contains(want, tbl) {
			t.Errorf("%s: in a hub-set database, not in HubTables", tbl)
		}
	}
	m, err := Open(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	mine, err := m.Tables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range mine {
		if !slices.Contains(ManagerTables(), tbl) {
			t.Errorf("%s: in a manager-set database, not in ManagerTables", tbl)
		}
	}
}

// TestCopyTablesExemptsStatementTimeoutAndRestoresPoolDefault proves that both the source
// COPY TO STDOUT transaction and the destination COPY FROM STDIN transaction are exempt from
// the pool's default statement_timeout, and that pooled connections enforce their default
// statement_timeout again once CopyTables returns.
func TestCopyTablesExemptsStatementTimeoutAndRestoresPoolDefault(t *testing.T) {
	ctx := t.Context()
	srcURL := migratedDatabase(t, AllSets)
	dstURL := migratedDatabase(t, ManagerSet)

	from, err := Open(ctx, srcURL, AllSets,
		WithMaxConns(1),
		WithStatementTimeout(80*time.Millisecond),
		WithSessionTimeouts(5*time.Second, 2*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := Open(ctx, dstURL, ManagerSet,
		WithMaxConns(1),
		WithStatementTimeout(80*time.Millisecond),
		WithSessionTimeouts(5*time.Second, 2*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()

	if _, err := from.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('t1', 'copy-timeout-exempt')`); err != nil {
		t.Fatal(err)
	}
	// Make COPY FROM STDIN on the destination take 200ms (> 80ms statement_timeout).
	if _, err := to.pool.Exec(ctx, `
		CREATE FUNCTION test_copy_slow_insert() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_sleep(0.2);
			RETURN NEW;
		END;
		$$;
		CREATE TRIGGER test_copy_slow_insert_trg BEFORE INSERT ON todos
			FOR EACH ROW EXECUTE FUNCTION test_copy_slow_insert();
	`); err != nil {
		t.Fatal(err)
	}

	// Hold an ACCESS EXCLUSIVE lock on todos in the source database so COPY TO STDOUT blocks
	// past the 80ms statement_timeout before we release the lock.
	blocker, err := pgx.Connect(ctx, srcURL)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close(context.Background())
	blockingTx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blockingTx.Rollback(context.Background())
	if _, err := blockingTx.Exec(ctx, `LOCK TABLE todos IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	type copyResult struct {
		rep CopyReport
		err error
	}
	copyDone := make(chan copyResult, 1)
	go func() {
		rep, err := CopyTables(ctx, from, to, t.Logf)
		copyDone <- copyResult{rep: rep, err: err}
	}()

	waitTick := time.NewTicker(5 * time.Millisecond)
	defer waitTick.Stop()
	waitLimit := time.NewTimer(3 * time.Second)
	defer waitLimit.Stop()
	observedWait := false
	for !observedWait {
		select {
		case res := <-copyDone:
			t.Fatalf("CopyTables ended before waiting on source table lock: rep=%+v err=%v", res.rep, res.err)
		case <-waitTick.C:
			var waiting int
			if err := blockingTx.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
				WHERE datname = current_database() AND pid <> pg_backend_pid() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
				t.Fatalf("poll source lock wait: %v", err)
			}
			if waiting > 0 {
				observedWait = true
			}
		case <-waitLimit.C:
			t.Fatal("timed out waiting for CopyTables source COPY TO STDOUT to block on todos lock")
		}
	}

	// Keep the lock held past the 80ms pool statement_timeout, then release it.
	time.Sleep(180 * time.Millisecond) // sleep-ok: hold source lock past 80ms pool statement_timeout
	if err := blockingTx.Rollback(ctx); err != nil {
		t.Fatalf("release source lock: %v", err)
	}

	res := <-copyDone
	if res.err != nil {
		t.Fatalf("CopyTables failed under 80ms pool statement_timeout: %v", res.err)
	}
	if res.rep.Rows["todos"] != 1 {
		t.Fatalf("CopyTables rows[todos] = %d, want 1", res.rep.Rows["todos"])
	}
	if _, ok, err := to.MovedIn(ctx); err != nil || !ok {
		t.Fatalf("destination MovedIn = (%v, %v), want (true, nil)", ok, err)
	}

	// Both MaxConns=1 pools must still enforce their 80ms statement_timeout after CopyTables returns.
	for name, d := range map[string]*DB{"from": from, "to": to} {
		var setting string
		if err := d.QueryRow(ctx, `SHOW statement_timeout`).Scan(&setting); err != nil {
			t.Fatalf("%s SHOW statement_timeout: %v", name, err)
		}
		if setting != "80ms" {
			t.Fatalf("%s statement_timeout after CopyTables = %q, want %q", name, setting, "80ms")
		}
		var one int
		err := d.QueryRow(ctx, `SELECT pg_sleep(0.25)`).Scan(&one)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
			t.Fatalf("%s post-copy pg_sleep error = %v, want SQLSTATE 57014", name, err)
		}
		if err := d.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil || one != 1 {
			t.Fatalf("%s pool recovery after 57014: one=%d err=%v", name, one, err)
		}
	}
}

func TestIdentityBindsResolvedMigrationSchema(t *testing.T) {
	ctx := t.Context()
	raw := migratedDatabase(t, ManagerSet)
	attach := func(path string) *DB {
		t.Helper()
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", path)
		u.RawQuery = q.Encode()
		d, err := Attach(ctx, u.String(), ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Close)
		return d
	}
	public := attach("public")
	if _, err := public.pool.Exec(ctx, "CREATE SCHEMA other"); err != nil {
		t.Fatal(err)
	}
	var legacy string
	if err := public.QueryRow(ctx, "SELECT system_identifier::text || '/' || current_database() FROM pg_control_system()").Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	shadow := attach("other,public")
	if id, err := shadow.Identity(ctx); err != nil || id != legacy {
		t.Fatalf("public ledger identity = %q, %v, want %q", id, err, legacy)
	}
	other := attach("other")
	if id, err := other.Identity(ctx); err != nil || id == legacy {
		t.Fatalf("different schema identity = %q, %v", id, err)
	}
	if _, err := CopyTables(ctx, public, other, nil); !errors.Is(err, ErrSameDatabase) {
		t.Fatalf("same physical database copy: %v", err)
	}
	if _, err := public.pool.Exec(ctx, "CREATE TABLE other.schema_migrations (LIKE public.schema_migrations INCLUDING ALL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Identity(ctx); err == nil {
		t.Fatal("ambiguous target schema accepted")
	}
}

func TestStandaloneStepChecksTargetInsideTransaction(t *testing.T) {
	ctx := t.Context()
	d, err := Attach(ctx, migratedDatabase(t, ManagerSet), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	id, err := d.Identity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := ControlledMigration{
		Track: ManagerMigrationTrack(), ID: "target-check", FromGeneration: 1,
		Transform: func(context.Context, MigrationSQL) error { t.Fatal("wrong target reached transform"); return nil },
		Assert:    func(context.Context, MigrationSQL) error { return nil },
	}
	if _, err := ApplyControlledMigration(ctx, d, m.ForStandaloneManager(id+"/other"), nil); !errors.Is(err, ErrMigrationPrerequisite) {
		t.Fatalf("wrong schema: %v", err)
	}
	if _, err := d.pool.Exec(ctx, "CREATE SCHEMA hidden; CREATE TABLE hidden.device_tokens (id int)"); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyControlledMigration(ctx, d, m.ForStandaloneManager(id), nil); err == nil || !strings.Contains(err.Error(), "separate database") {
		t.Fatalf("shared database: %v", err)
	}
}
