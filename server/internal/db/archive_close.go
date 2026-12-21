package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// archiveClose updates just the timestamp of an existing archive generation.
// Lock the writer lease and parent in the same order as a full settings write.
type archiveClose interface {
	ArchiveClose() (member string, changed, closed time.Time)
}

func (d *DB) closeArchiveMember(ctx context.Context, key string, change archiveClose) error {
	id, changed, closed := change.ArchiveClose()
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, d.writerLease.Load()); err != nil {
			return err
		}
		var record map[string]json.RawMessage
		if err := settingmap.LockedEntry(ctx, tx, key, id, false, &record); err != nil {
			return err
		}
		var archived bool
		var current time.Time
		if json.Unmarshal(record["archived"], &archived) != nil || !archived || json.Unmarshal(record["changed_at"], &current) != nil || !current.Equal(changed) {
			return errors.New("archive generation changed before close")
		}
		at, err := json.Marshal(closed)
		if err != nil {
			return err
		}
		record["closed_at"] = at
		raw, err := marshalSettingJSONB(key, record)
		if err != nil {
			return err
		}
		return settingmap.ReplaceEntry(ctx, tx, key, id, raw)
	})
}
