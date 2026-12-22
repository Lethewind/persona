package dispatchcontrol

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	dw "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	pg "github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitpg"
	"github.com/nwverse/persona/server/internal/assistant/settings/dispatchcatalog"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestDispatchBackgroundLostAcknowledgement(t *testing.T) {
	ctx := t.Context()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	url, done, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if url == base {
		t.Skip("requires a private database")
	}
	database, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(query string) {
		t.Helper()
		must(database.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, query); return err }))
	}
	exec(`INSERT INTO supervised_jobs(id,supervisor_id,todo_id,title,probe_kind,probe_target,dedup_key,observed_state,enabled,shadow)
 VALUES ('job','supervisor','task','test','builtin','probe','only','running',true,false)`)
	admit := func() error { return AdmitBackground(ctx, database, "project", "task", "supervisor", "job", false) }
	if admit() == nil {
		t.Fatal("default admitted a new wait")
	}
	must(database.PutSetting(ctx, dispatchcatalog.DispatchModeKey, json.RawMessage(`{"mode":"shadow","provider":"dispatch-policy","wait":true,"projects":["project"]}`)))
	must(admit())
	if AdmitBackground(ctx, database, "project", "other", "supervisor", "job", false) == nil || AdmitBackground(ctx, database, "project", "task", "supervisor", "job", true) == nil {
		t.Fatal("unbound or mixed wait admitted")
	}
	deadline := time.Now().Add(time.Hour)
	hit := func() bool {
		ok, err := BackgroundHit(ctx, database, "task", "supervisor", "attempt", "job", deadline)
		must(err)
		return ok
	}
	if hit() {
		t.Fatal("running job woke")
	}
	must(database.PutSetting(ctx, dispatchcatalog.DispatchModeKey, json.RawMessage(`{"mode":"off"}`)))
	if admit() == nil {
		t.Fatal("closed switch admitted a new wait")
	}
	exec(`UPDATE supervised_jobs SET observed_state='completed' WHERE id='job'`)
	must(CompleteBackground(ctx, database, "job"))
	_, st, err := newBackground(database, "")
	must(err)
	// Commit the receiver's write and drop its acknowledgement. The producer
	// must retain the pending row across a new instance of the assembly.
	n, err := st.DeliverPending(ctx, pg.WakeSinkFunc(func(ctx context.Context, w dw.Wake) error {
		must(receive(database, st)(ctx, w))
		return errors.New("lost acknowledgement")
	}), 1)
	must(err)
	pending, err := st.PendingOutboxCount(ctx)
	must(err)
	if n != 0 || pending != 1 || !hit() {
		t.Fatal(n, pending)
	}
	r, err := st.FindLatestByCondition(ctx, dw.KindBackground, "job")
	must(err)
	var proof string
	before, found, err := database.SettingWithRevision(ctx, inboxKey(r.Key), &proof)
	must(err)
	if !found || proof != receipt(r) {
		t.Fatal("missing receipt")
	}
	// A second owner cannot claim the row while the first lease is valid.
	claim := func(wantAttempts int, delivered bool) string {
		t.Helper()
		var owner string
		var attempts int
		var active, acked bool
		must(database.Transaction(ctx, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT lease_owner, attempts, lease_until > now(), delivered_at IS NOT NULL FROM dispatch_wait_wake_outbox WHERE event_id=$1`, string(r.WakeEventID)).Scan(&owner, &attempts, &active, &acked)
		}))
		if owner == "" || !active || attempts != wantAttempts || acked != delivered {
			t.Fatalf("attempts=%d active=%v acked=%v", attempts, active, acked)
		}
		return owner
	}
	first := claim(1, false)
	must(RecoverBackground(ctx, database))
	if claim(1, false) != first {
		t.Fatal("live lease stolen")
	}
	// Move both timestamps back in this private database. Preserve the
	// original duration, owner, attempt count, and durable receipt.
	exec(`UPDATE dispatch_wait_wake_outbox SET leased_at=leased_at-interval '1 day',lease_until=lease_until-interval '1 day' WHERE delivered_at IS NULL`)
	must(RecoverBackground(ctx, database))
	if claim(2, true) == first {
		t.Fatal("expired lease was not reclaimed by a new owner")
	}
	won, err := st.MarkDelivered(ctx, string(r.WakeEventID))
	must(err)
	if won {
		t.Fatal("stale owner acknowledged")
	}
	must(CompleteBackground(ctx, database, "job"))
	must(RecoverBackground(ctx, database))
	pending, err = st.PendingOutboxCount(ctx)
	must(err)
	after, found, err := database.SettingWithRevision(ctx, inboxKey(r.Key), &proof)
	must(err)
	if pending != 0 || !found || after != before || proof != receipt(r) {
		t.Fatal(pending, before, after)
	}
	t.Logf("closed admission, callback hit, lease attempts 1 -> 1 -> 2, pending 1 -> %d, receiver revision %d -> %d", pending, before, after)
}
