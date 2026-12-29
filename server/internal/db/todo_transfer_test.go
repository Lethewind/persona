package db

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestTodoSupervisionN1RoundTrip(t *testing.T) {
	ctx := t.Context()
	url := freshDatabase(t)
	old, err := Attach(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if err := old.migrateFrom(ctx, buildOf(t, func(version int64) bool { return version < 20261229063251 }, nil)); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := old.pool.Exec(ctx, `INSERT INTO todos (id,title,origin) VALUES ('handoff','N-1','main')`); err != nil {
		t.Fatal(err)
	}
	if _, err := old.pool.Exec(ctx, `INSERT INTO todo_supervision (todo_id,supervisor,updated_at) VALUES ('handoff','main',$1)`, now); err != nil {
		t.Fatal(err)
	}
	legacy := func(from, to string, at time.Time) {
		t.Helper()
		tag, err := old.pool.Exec(ctx, `UPDATE todo_supervision SET supervisor = $2, supervisor_source = 'explicit', updated_at = $3
            WHERE todo_id = $1 AND supervisor = $4 AND updated_at = $5`, "handoff", to, at, from, at.Add(-time.Second))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("previous transfer: %v %v", tag, err)
		}
	}
	legacy("main", "first", now.Add(time.Second))
	upgraded, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	upgraded.UseTodoState(testTodoState)
	read := func(owner, id string) TodoSupervisionRow {
		t.Helper()
		rows, err := upgraded.ListTodoSupervision(ctx)
		if err != nil || len(rows) != 1 || rows[0].Supervisor != owner || rows[0].SupervisorSource != "explicit" || rows[0].TransferIntentFor(owner) != id {
			t.Fatalf("expected %s handoff %q, got %+v: %v", owner, id, rows, err)
		}
		return rows[0]
	}
	read("first", "")
	legacy("first", "second", now.Add(2*time.Second))
	var legacyID string
	if err := old.pool.QueryRow(ctx, `SELECT transfer_id FROM todo_supervision WHERE todo_id='handoff'`).Scan(&legacyID); err != nil || legacyID == "" {
		t.Fatalf("previous writer did not advance assignment: %q %v", legacyID, err)
	}
	prior := read("second", legacyID)
	if err := upgraded.Transaction(ctx, func(tx pgx.Tx) error {
		moved, err := TransferTodoSupervisionTx(ctx, tx, prior, "third", now.Add(3*time.Second), "candidate")
		if err == nil && !moved {
			return errors.New("candidate missed predecessor write")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	next := read("third", "candidate")
	next.ExpectMinutes = 17
	if err := upgraded.PutTodoSupervision(ctx, next); err != nil {
		t.Fatal(err)
	}
	if got := read("third", "candidate"); got.ExpectMinutes != 17 || got.TransferIntentFor("other") != "" {
		t.Fatalf("lost ledger edit: %+v", got)
	}
	// An N-1 upsert changes just the source. The manager projects no
	// explicit intent for a planned supervisor when it builds the CAS.
	planned := TodoSupervisionRow{TodoID: "handoff", Supervisor: "third", SupervisorSource: "plan", UpdatedAt: now.Add(4 * time.Second)}
	var generated string
	err = old.pool.QueryRow(ctx, `INSERT INTO todo_supervision (todo_id, supervisor, supervisor_source, updated_at)
		VALUES ($1, $2, $3, $4) ON CONFLICT (todo_id) DO UPDATE
		SET supervisor=EXCLUDED.supervisor, supervisor_source=EXCLUDED.supervisor_source, updated_at=EXCLUDED.updated_at
		RETURNING transfer_id`, planned.TodoID, planned.Supervisor, planned.SupervisorSource, planned.UpdatedAt).Scan(&generated)
	if err != nil || generated == "" || generated == "candidate" {
		t.Fatalf("legacy upsert identity %q: %v", generated, err)
	}
	if err := upgraded.Transaction(ctx, func(tx pgx.Tx) error {
		moved, err := TransferTodoSupervisionTx(ctx, tx, planned, "fourth", now.Add(5*time.Second), "next")
		if err == nil && !moved {
			return errors.New("planned supervisor could not be transferred")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read("fourth", "next")
}

// Exercise the same file-only bootstrap as the restore drill. Only the version
// width differs from its old example: timestamped names require bigint.
func fromManagerSQL(t *testing.T) *DB {
	t.Helper()
	ctx, url := t.Context(), freshDatabase(t)
	c, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, `CREATE TABLE schema_migrations(version bigint NOT NULL, name text NOT NULL,
		applied_at timestamptz NOT NULL DEFAULT now(), part text);
		CREATE UNIQUE INDEX schema_migrations_version_part ON schema_migrations(version, (coalesce(part, '')))`); err != nil {
		t.Fatal(err)
	}
	for _, name := range setFiles(t)["manager"] {
		body, err := migrations.ReadFile("migrations/manager/" + name)
		if err != nil {
			t.Fatal(err)
		}
		version, err := migrationVersion(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(body)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations(version,name,part) VALUES($1,$2,'manager')`, version, name)
			return err
		}); err != nil {
			t.Fatalf("manager SQL %s: %v", name, err)
		}
	}
	d, err := Open(ctx, url, ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	d.UseTodoState(testTodoState)
	return d
}

func TestTodoSupervisionN1NonemptyReturn(t *testing.T) {
	checkLegacyHandoff(t, open(t))
}

func TestTodoSupervisionSQLBootstrap(t *testing.T) {
	checkLegacyHandoff(t, fromManagerSQL(t))
}

func checkLegacyHandoff(t *testing.T, d *DB) {
	t.Helper()
	ctx := t.Context()
	var hooks int
	if err := d.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgrelid='todo_supervision'::regclass AND NOT tgisinternal`).Scan(&hooks); err != nil || hooks != 0 {
		t.Errorf("unexpected supervision hooks: %d %v", hooks, err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(ctx, TodoRow{ID: "back", Title: "Handoff", Origin: "main", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	row := TodoSupervisionRow{TodoID: "back", Supervisor: "main", UpdatedAt: now}
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	read := func(owner string) TodoSupervisionRow {
		t.Helper()
		rows, err := d.ListTodoSupervision(ctx)
		if err != nil || len(rows) != 1 || rows[0].Supervisor != owner {
			t.Fatalf("owner %q: %+v %v", owner, rows, err)
		}
		if err := d.Transaction(ctx, func(tx pgx.Tx) error {
			locked, ok, _, err := getTodoSupervisionLockedTx(ctx, tx, "back")
			if err == nil && (!ok || locked.transferID != rows[0].transferID) {
				return errors.New("list and locked read disagree")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return rows[0]
	}
	transfer := func(from TodoSupervisionRow, to, intent string) TodoSupervisionRow {
		t.Helper()
		now = now.Add(time.Second)
		if err := d.Transaction(ctx, func(tx pgx.Tx) error {
			changed, err := TransferTodoSupervisionTx(ctx, tx, from, to, now, intent)
			if err == nil && !changed {
				return errors.New("transfer missed")
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return read(to)
	}
	legacy := func(from, to, source string) string {
		t.Helper()
		now = now.Add(time.Second)
		var id string
		err := d.pool.QueryRow(ctx, `UPDATE todo_supervision SET supervisor=$2,supervisor_source=$3,updated_at=$4
			WHERE todo_id='back' AND supervisor=$1 RETURNING transfer_id`, from, to, source, now).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := transfer(row, "A", "intent-A")
	if first.TransferIntentFor("A") != "intent-A" || transfer(first, "A", "retry").transferID != "intent-A" {
		t.Fatal("same-owner retry lost its intent")
	}
	// Both changes commit before any manager read. RETURNING sees the same
	// identity that the next list and locked read expose.
	away := legacy("A", "B", "explicit")
	back := legacy("B", "A", "explicit")
	if away == "" || back == "" || away == "intent-A" || back == "intent-A" || away == back {
		t.Errorf("N-1 reused assignment: initial=intent-A away=%q return=%q", away, back)
	}
	row = read("A")
	if row.TransferIntentFor("A") != back {
		t.Fatal("inconsistent return identity")
	}
	now = now.Add(time.Second)
	row.ExpectMinutes, row.UpdatedAt = 42, now
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	if got := read("A"); got.transferID != back || got.ExpectMinutes != 42 {
		t.Fatalf("ledger edit changed identity: %q", got.transferID)
	}
	// N-1 can also touch the same owner. Its final revision can be that
	// of an unseen round trip, so give it a new identity exactly once.
	touch := legacy("A", "A", "explicit")
	if touch == "" || touch == back || read("A").transferID != touch {
		t.Errorf("N-1 rewrite reused identity: %q", touch)
	}
	legacy("A", "B", "explicit")
	legacy("B", "A", "explicit")
	now = now.Add(time.Second)
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_supervision(todo_id,supervisor,supervisor_source,expect_minutes,updated_at)
		VALUES('back','A','explicit',51,$1) ON CONFLICT(todo_id) DO UPDATE SET
		supervisor=EXCLUDED.supervisor,supervisor_source=EXCLUDED.supervisor_source,
		expect_minutes=EXCLUDED.expect_minutes,updated_at=EXCLUDED.updated_at`, now); err != nil {
		t.Fatal(err)
	}
	edited := read("A")
	if edited.ExpectMinutes != 51 || edited.transferID == "" || edited.transferID == touch || edited.transferID == back {
		t.Errorf("N-1 edit masked return: %q", edited.transferID)
	}
	source := legacy("A", "A", "plan")
	if got := read("A"); source == "" || source == edited.transferID || got.transferID != source || got.TransferIntentFor("A") != "" {
		t.Errorf("source change reused assignment: %+v", got)
	}
	current := transfer(read("A"), "A", "new-A")
	current = transfer(current, "B", "new-B")
	if current.transferID != "new-B" || transfer(current, "A", "next-A").transferID != "next-A" {
		t.Fatal("new writer reused identity")
	}
	// Existing explicit rows may have no prior intent. Exercise the same
	// return without any intervening read on both bootstrap paths.
	row = TodoSupervisionRow{TodoID: "empty", Supervisor: "A", SupervisorSource: "explicit", UpdatedAt: now}
	if err := d.CreateTodo(ctx, TodoRow{ID: row.TodoID, Title: "Empty", Origin: "main", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	var before, after string
	if err := d.QueryRow(ctx, `SELECT transfer_id FROM todo_supervision WHERE todo_id='empty'`).Scan(&before); err != nil || before != "" {
		t.Fatalf("expected empty initial intent %q: %v", before, err)
	}
	for _, dest := range []string{"B", "A"} {
		now = now.Add(time.Second)
		if err := d.pool.QueryRow(ctx, `UPDATE todo_supervision SET supervisor=$1,updated_at=$2 WHERE todo_id='empty'
			RETURNING transfer_id`, dest, now).Scan(&after); err != nil || after == "" || after == before {
			t.Errorf("empty-start transfer to %s: %q -> %q: %v", dest, before, after, err)
		}
		before = after
	}
}
