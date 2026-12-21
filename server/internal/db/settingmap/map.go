// Package settingmap stores large manager maps one member per row. The settings
// row remains the lock, revision and existence fence for the public map API.
//
//persona:layer library
package settingmap

import (
	"bytes"
	"context"
	"errors"
	"os"

	"github.com/jackc/pgx/v5"
)

// WritesEnabled is an explicit cutover acknowledgement. Enable only after
// every serving, draining and rollback binary can read member storage.
// Reading either shape and restoring the old format never require the flag.
func WritesEnabled() bool { return os.Getenv("PERSONA_SETTING_MAP_WRITES") == "1" }

// Split identifies the manager settings stored as maps.
func Split(table, key string) bool {
	return table == "settings" && (key == "sessions.archived" || key == "assistant.acceptance" || key == "assistant.todo_stages")
}

// An in-band marker outside the map domain distinguishes split data from any
// legacy replacement, including an explicitly empty object or JSON null.
const headerJSON = `"setting_map_entries"`
const marker = `'` + headerJSON + `'::jsonb`
const split = `key IN ('sessions.archived','assistant.acceptance','assistant.todo_stages') AND value = ` + marker

// Value is the logical value in a settings SELECT. The subquery and its parent
// must share one statement snapshot. A hub never has manager tables.
func Value(table string, key ...string) string {
	if table != "settings" || len(key) == 1 && !Split(table, key[0]) {
		return "value"
	}
	return `CASE WHEN ` + split + ` THEN COALESCE(
		(SELECT jsonb_object_agg(member,payload) FROM setting_map_entries WHERE setting_key=settings.key),'{}'::jsonb)
		ELSE value END`
}

// Entry projects a single member without reconstructing the map.
func Entry(id string) string {
	return `CASE WHEN value = ` + marker + ` THEN
		(SELECT payload FROM setting_map_entries WHERE setting_key=settings.key AND member=` + id + `)
		ELSE value->` + id + ` END`
}

// Put replaces a snapshot. Lock the parent before taking the statement snapshot
// for the diff, so a writer that waited sees the preceding commit's children.
// A negative expected revision is unconditional. Zero is insert-only.
func Put(ctx context.Context, tx pgx.Tx, key string, raw []byte, expected int64) (int64, bool, error) {
	splitWrites := WritesEnabled()
	header := raw
	if splitWrites {
		header = []byte(headerJSON)
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		header = raw
		raw = []byte("{}")
	}
	var revision int64
	var err error
	if expected > 0 {
		err = tx.QueryRow(ctx, `UPDATE settings SET value=$2, updated_at=now()
			WHERE key=$1 AND revision=$3 RETURNING revision`, key, header, expected).Scan(&revision)
	} else {
		err = tx.QueryRow(ctx, `INSERT INTO settings (key,value) VALUES ($1,$2)
			ON CONFLICT (key) DO UPDATE SET value=excluded.value, updated_at=now()
			WHERE $3 RETURNING revision`, key, header, expected < 0).Scan(&revision)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !splitWrites {
		return revision, true, nil
	}
	// Filter equal rows before the upsert. Even an ON CONFLICT update
	// with a false WHERE clause would lock every unchanged tuple.
	_, err = tx.Exec(ctx, `WITH incoming AS MATERIALIZED (SELECT * FROM jsonb_each($2::jsonb)),
		removed AS (
			DELETE FROM setting_map_entries e WHERE setting_key=$1
			AND NOT EXISTS (SELECT FROM incoming i WHERE i.key=e.member)
		)
		INSERT INTO setting_map_entries (setting_key,member,payload)
		SELECT $1,i.key,i.value FROM incoming i
		LEFT JOIN setting_map_entries e ON e.setting_key=$1 AND e.member=i.key
		WHERE e.payload IS DISTINCT FROM i.value
		ON CONFLICT (setting_key,member) DO UPDATE SET payload=excluded.payload`, key, raw)
	return revision, err == nil, err
}

// Restore materializes the legacy read format once at writer handover, after
// the outgoing epoch is fenced. An older writer can then use normal SQL.
func Restore(ctx context.Context, tx pgx.Tx) error {
	// All callers hold the writer lease row first. Wait for each parent in
	// batch-write order, then read its children on a fresh statement snapshot.
	if _, err := tx.Exec(ctx, `SELECT key FROM settings WHERE `+split+` ORDER BY key FOR UPDATE`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE settings SET value=`+Value("settings")+` WHERE `+split)
	return err
}

// LockedEntry takes the existing parent fence before projecting a member.
// A lock wait can outlive a statement snapshot, so read in a second statement.
func LockedEntry(ctx context.Context, tx pgx.Tx, key, id string, shared bool, out any) error {
	lock := " FOR UPDATE"
	if shared {
		lock = " FOR SHARE"
	}
	if _, err := tx.Exec(ctx, `SELECT FROM settings WHERE key=$1`+lock, key); err != nil {
		return err
	}
	value := Entry("$2::text")
	if shared {
		value = "COALESCE(" + value + ",'{}'::jsonb)"
	}
	return tx.QueryRow(ctx, `SELECT `+value+` FROM settings WHERE key=$1`, key, id).Scan(out)
}

// ReplaceEntry updates a member verified by LockedEntry. A legacy parent is
// promoted once, preserving other members exactly as read under its lock.
func ReplaceEntry(ctx context.Context, tx pgx.Tx, key, id string, raw []byte) error {
	var legacy []byte
	err := tx.QueryRow(ctx, `SELECT CASE WHEN value<>`+marker+` OR NOT $4
		THEN jsonb_set(`+Value("settings")+`,ARRAY[$2::text],$3::jsonb) END
		FROM settings WHERE key=$1`, key, id, raw, WritesEnabled()).Scan(&legacy)
	if err != nil {
		return err
	}
	if legacy != nil {
		_, _, err := Put(ctx, tx, key, legacy, -1)
		return err
	}
	tag, err := tx.Exec(ctx, `WITH changed AS (
		UPDATE setting_map_entries SET payload=$3 WHERE setting_key=$1 AND member=$2 RETURNING setting_key
	) UPDATE settings SET updated_at=now() FROM changed WHERE key=changed.setting_key`, key, id, raw)
	if err == nil && tag.RowsAffected() != 1 {
		return pgx.ErrNoRows
	}
	return err
}
