package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

func TestSettingMapUpgradeAndHandover(t *testing.T) {
	t.Setenv("PERSONA_SETTING_MAP_WRITES", "1")
	d := open(t)
	ctx := t.Context()
	sql, err := migrations.ReadFile("migrations/manager/20261219195600_setting_map_entries.sql")
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"sessions.archived", "assistant.acceptance", TodoStagesKey}
	for _, key := range keys {
		if _, err := d.pool.Exec(ctx, `INSERT INTO settings(key,value) VALUES ($1,'{"keep":{"unknown":9007199254740993},"remove":true}')`, key); err != nil {
			t.Fatal(err)
		}
	}
	run := func() {
		t.Helper()
		if _, err := d.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run()
	lease, err := d.AcquireManagerWriterLease(ctx, "writer", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("lease: %v", err)
	}
	d.SetWriterLease(lease)
	for _, key := range keys {
		version := func() string {
			t.Helper()
			var x string
			if err := d.pool.QueryRow(ctx, `SELECT xmin::text FROM setting_map_entries WHERE setting_key=$1 AND member='keep'`, key).Scan(&x); err != nil {
				t.Fatal(err)
			}
			return x
		}
		initial := version()
		// An old writer changes the document between schema expansion and cutover.
		if _, err := d.pool.Exec(ctx, `UPDATE settings SET value=value || '{"late":42}' WHERE key=$1`, key); err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		rev, ok, err := d.SettingWithRevision(ctx, key, &doc)
		if err != nil || !ok || string(doc["late"]) != "42" {
			t.Fatalf("legacy read: %v %v", doc, err)
		}
		delete(doc, "remove")
		doc["added"] = json.RawMessage(`{"stage":"ready"}`)
		if _, ok, err := d.CompareSettingRevision(ctx, key, rev, doc); err != nil || !ok {
			t.Fatalf("split: %v", err)
		}
		if _, ok, err := d.CompareSettingRevision(ctx, key, rev, map[string]int{}); err != nil || ok {
			t.Fatalf("stale replacement: %v", err)
		}
		run()
		if initial != version() {
			t.Fatal("unchanged member rewritten")
		}
		var valid bool
		if err := d.pool.QueryRow(ctx, `SELECT pg_column_size(value)<40 AND
 (SELECT count(*) FROM setting_map_entries WHERE setting_key=$1)=3 FROM settings WHERE key=$1`, key).Scan(&valid); err != nil || !valid {
			t.Fatalf("physical split %s: %v", key, err)
		}
	}
	stage, err := d.TodoStageSnapshot(ctx, "added")
	if err != nil || string(stage) != `{"stage": "ready"}` {
		t.Fatalf("stage: %s %v", stage, err)
	}
	values, err := d.Settings(ctx, keys)
	if err != nil || len(values) != len(keys) {
		t.Fatalf("batch: %v", err)
	}
	if err := d.ReleaseManagerWriterLease(ctx, lease); err != nil {
		t.Fatal(err)
	}
	d.SetWriterLease(nil)
	for _, key := range keys {
		var same bool
		if err := d.pool.QueryRow(ctx, `SELECT value=$2::jsonb AND value->'keep'->>'unknown'='9007199254740993'
 AND value ? 'added' AND value ? 'late' AND NOT (value ? 'remove') FROM settings WHERE key=$1`, key, values[key]).Scan(&same); err != nil || !same {
			t.Fatalf("legacy handover %s: %v", key, err)
		}
		if _, err := d.pool.Exec(ctx, `UPDATE settings SET value='{}' WHERE key=$1`, key); err != nil {
			t.Fatal(err)
		}
		var empty map[string]int
		if ok, err := d.Setting(ctx, key, &empty); err != nil || !ok || len(empty) != 0 {
			t.Fatalf("legacy deletion resurrected: %v %v", empty, err)
		}
		// The old writer reuses the key. Its complete replacement wins over
		// previously seeded members, including ones deleted during rollback.
		if _, err := d.pool.Exec(ctx, `UPDATE settings SET value='{"legacy":17}' WHERE key=$1`, key); err != nil {
			t.Fatal(err)
		}
		if _, err := d.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
			var m map[string]int
			if err := json.Unmarshal(raw, &m); err != nil {
				return nil, err
			}
			m["fresh"] = 18
			return json.Marshal(m)
		}); err != nil {
			t.Fatal(err)
		}
		var roundtrip map[string]int
		if _, err := d.Setting(ctx, key, &roundtrip); err != nil || !maps.Equal(roundtrip, map[string]int{"legacy": 17, "fresh": 18}) {
			t.Fatalf("re-split after rollback: %v %v", roundtrip, err)
		}
		if _, err := d.pool.Exec(ctx, `DELETE FROM settings WHERE key=$1`, key); err != nil {
			t.Fatal(err)
		}
		if ok, err := d.Setting(ctx, key, &roundtrip); ok || err != nil {
			t.Fatalf("legacy delete: %v", err)
		}

	}
}

func TestSettingMapConcurrentEdits(t *testing.T) {
	t.Setenv("PERSONA_SETTING_MAP_WRITES", "1")
	d := open(t)
	other := connectTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const key = "assistant.todo_stages"
	want := map[string]int{}
	errs := make(chan error, 12)
	for i := range cap(errs) {
		db := []*DB{d, other}[i%2]
		id := fmt.Sprint(i)
		want[id] = i
		go func() {
			_, err := db.UpdateSetting(ctx, key, func(raw json.RawMessage) (json.RawMessage, error) {
				stages := map[string]int{}
				if raw != nil {
					if err := json.Unmarshal(raw, &stages); err != nil {
						return nil, err
					}
				}
				stages[id] = i
				return json.Marshal(stages)
			})
			errs <- err
		}()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var got map[string]int
	if ok, err := d.TakeSetting(ctx, key, &got); err != nil || !ok || !maps.Equal(got, want) {
		t.Fatalf("lost edit: %v %v", got, err)
	}
	if ok, err := d.Setting(ctx, key, &got); err != nil || ok {
		t.Fatalf("take: %v", err)
	}
}

func TestSettingMapStatesAndCAS(t *testing.T) {
	t.Setenv("PERSONA_SETTING_MAP_WRITES", "1")
	d, ctx := open(t), t.Context()
	const key = "assistant.acceptance"
	check := func(want string) int64 {
		t.Helper()
		var raw, batched json.RawMessage
		rev, ok, err := d.SettingWithRevision(ctx, key, &raw)
		if err != nil || ok != (want != "") || string(raw) != want {
			t.Fatalf("single: %q %t %v", raw, ok, err)
		}
		revs, err := d.SettingsWithRevisions(ctx, map[string]any{key: &batched})
		if err != nil || revs[key] != rev || string(batched) != want {
			t.Fatalf("batch: %q %v %v", batched, revs, err)
		}
		prefix, err := d.SettingsPrefix(ctx, "assistant.acc")
		if err != nil || string(prefix[key]) != want {
			t.Fatalf("prefix: %s %v", prefix[key], err)
		}
		return rev
	}
	if check("") != 0 {
		t.Fatal("missing revision")
	}
	rev, ok, err := d.CompareSettingRevision(ctx, key, 0, nil)
	if err != nil || !ok || check("null") != rev {
		t.Fatalf("null: %v", err)
	}
	revs, ok, err := d.CompareSettingsRevisions(ctx, map[string]int64{key: rev}, map[string]any{key: map[string]int{}})
	if err != nil || !ok || check("{}") != revs[key] {
		t.Fatalf("empty: %v", err)
	}
	if err := d.PutSettingIfUnset(ctx, key, map[string]int{"overwrite": 1}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := d.CompareSettingRevision(ctx, key, rev, nil); ok || err != nil {
		t.Fatalf("stale CAS: %v", err)
	}
	if err := d.PutSetting(ctx, key, map[string]int{"revision": 3}); err != nil {
		t.Fatal(err)
	}
	before := check(`{"revision": 3}`)
	for _, embedded := range []int64{0, 3} {
		if ok, err := d.CompareSetting(ctx, key, embedded, map[string]int{}); ok || err == nil || !strings.Contains(err.Error(), "CompareSettingRevision") {
			t.Fatalf("embedded CAS: %v", err)
		}
	}
	if check(`{"revision": 3}`) != before {
		t.Fatal("rejected write advanced revision")
	}
}

func TestSettingMapCutoverAndCrashTakeover(t *testing.T) {
	const env = "PERSONA_SETTING_MAP_WRITES"
	const key = "assistant.acceptance"
	t.Setenv(env, "")
	d, ctx := open(t), t.Context()
	lease, err := d.AcquireManagerWriterLease(ctx, "initial", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("initial lease: %v", err)
	}
	d.SetWriterLease(lease)
	if err := d.PutAcceptanceSettings(ctx, map[string]int{"target": 1, "other": 2}, nil); err != nil {
		t.Fatal(err)
	}
	legacy := func(want int) {
		t.Helper()
		var got int
		if err := d.pool.QueryRow(ctx, `SELECT (value->>'target')::int FROM settings WHERE key=$1`, key).Scan(&got); err != nil || got != want {
			t.Fatalf("old reader: %d %v", got, err)
		}
	}
	legacy(1)
	replace := func(value string) {
		t.Helper()
		if err := d.Transaction(ctx, func(tx pgx.Tx) error {
			if err := checkProjectionWriter(ctx, tx); err != nil {
				return err
			}
			var raw json.RawMessage
			if err := settingmap.LockedEntry(ctx, tx, key, "target", false, &raw); err != nil {
				return err
			}
			return settingmap.ReplaceEntry(ctx, tx, key, "target", []byte(value))
		}); err != nil {
			t.Fatal(err)
		}
	}
	replace("3")
	legacy(3)
	t.Setenv(env, "1")
	replace("4")
	var split bool
	if err := d.pool.QueryRow(ctx, `SELECT jsonb_typeof(value)='string' FROM settings WHERE key=$1`, key).Scan(&split); err != nil || !split {
		t.Fatalf("promotion: %v", err)
	}
	t.Setenv(env, "")
	var got map[string]int
	if _, err := d.Setting(ctx, key, &got); err != nil || !maps.Equal(got, map[string]int{"target": 4, "other": 2}) {
		t.Fatalf("compatibility read: %v %v", got, err)
	}
	// No release from the old epoch. A reader-capable binary with writes off
	// must recover the document before an older binary can be brought back.
	next, err := d.TakeoverManagerWriterLease(ctx, "replacement", time.Minute)
	if err != nil || next == nil {
		t.Fatalf("takeover: %v", err)
	}
	legacy(4)
	if err := d.PutSetting(ctx, key, map[string]int{}); !errors.Is(err, ErrWriterLeaseLost) {
		t.Fatalf("stale write: %v", err)
	}
	legacy(4)
}

func TestSettingMapReleaseOrdersLeaseBeforeProtection(t *testing.T) {
	for _, mode := range []string{"review", "automatic"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PERSONA_SETTING_MAP_WRITES", "1")
			d := open(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			at := time.Now().UTC().Truncate(time.Microsecond)
			createTodoState(t, d, mode, at)
			lease, err := d.AcquireManagerWriterLease(ctx, "holder", time.Minute)
			if err != nil || lease == nil {
				t.Fatalf("acquire: %v", err)
			}
			d.SetWriterLease(lease)
			if err := d.PutSettings(ctx, map[string]any{TodoStagesKey: map[string]any{mode: TodoReviewStage{}}, "assistant.acceptance": map[string]any{mode: map[string]time.Time{"asked_at": at, "accepted_at": at}}}); err != nil {
				t.Fatal(err)
			}
			block, err := d.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer block.Rollback(ctx)
			key := "assistant.acceptance"
			if mode == "review" {
				key = TodoStagesKey
			}
			if _, err := block.Exec(ctx, `SELECT FROM settings WHERE key=$1 FOR UPDATE`, key); err != nil {
				t.Fatal(err)
			}
			closing := make(chan error, 1)
			go func() {
				if mode == "review" {
					_, _, err := d.ReviewTodo(ctx, mode, "Verified", true, at.Add(time.Minute), nil, nil, TodoReviewGuard{OwnerPassAt: &at, Stage: &TodoReviewStage{}}, nil)
					closing <- err
				} else {
					_, _, err := d.AutoDoneTodoProtected(ctx, mode, "Complete", at.Add(time.Minute), at, nil, func(ctx context.Context, tx pgx.Tx, r TodoRow) error {
						_, _, err := d.ReadTodoReconcileProtectionTx(ctx, tx, r.ID)
						return err
					})
					closing <- err
				}
			}()
			// Hold the map until the close has pinned its lease and the release
			// is demonstrably waiting on the lease, never the other way around.
			waitForPGBackendLock(t, d, ctx, "%FROM settings WHERE key=% FOR %", closing)
			releasing := make(chan error, 1)
			go func() { releasing <- d.ReleaseManagerWriterLease(ctx, lease) }()
			waitForPGBackendLock(t, d, ctx, "%UPDATE manager_writer_leases%", releasing)
			if err := block.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-closing; err != nil {
				t.Fatal(err)
			}
			if err := <-releasing; err != nil {
				t.Fatal(err)
			}
		})
	}
}
