package db

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// CommitTodoAnswer accepts one complete manual answer: its decisions, durable delivery settings and to-do completion
// commit together, before any message is sent. A to-do deleted after the answer's claim stays deleted; its answer
// still enters the delivery settings, without recreating its ledger. Returned decisions are only the newly inserted ones.
func (d *DB) CommitTodoAnswer(ctx context.Context, id string, decisions []TodoDecisionRow, settings map[string]any, at time.Time) (*TodoRow, []TodoDecisionRow, error) {
	if len(decisions) == 0 {
		return nil, nil, errors.New("an answer must contain decisions")
	}
	for _, r := range decisions {
		if r.TodoID != id || r.Source != DecisionManual || r.SupersedesID != "" {
			return nil, nil, errors.New("an answer must contain manual decisions of the same to-do")
		}
	}
	keys := slices.Sorted(maps.Keys(settings))
	raws := make([][]byte, len(keys))
	for i, key := range keys {
		if isHubKey(key) {
			return nil, nil, fmt.Errorf("answer settings: %s is a hub key", key)
		}
		raw, err := marshalSettingJSONB(key, settings[key])
		if err != nil {
			return nil, nil, err
		}
		raws[i] = raw
	}
	var row *TodoRow
	var inserted []TodoDecisionRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, d.writerLease.Load()); err != nil {
			return err
		}
		var cur TodoRow
		err := tx.QueryRow(ctx, `SELECT `+todoColumns+` FROM todos WHERE id = $1 FOR UPDATE`, id).Scan(todoDest(&cur)...)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil {
			if cur.Kind == KindConcern && cur.DoneAt == nil {
				return ErrConcernUnreported
			}
			for _, r := range decisions {
				r.AskID, r.GrantsExecute = "", false
				written, err := insertDecisionRow(ctx, tx, r, false)
				if err != nil {
					return err
				}
				if written {
					inserted = append(inserted, r)
				}
			}
			done := true
			TodoEdit{Done: &done}.Apply(&cur, at)
			if err := writeTodoDoneEdit(ctx, tx, &cur, true, false, d.todoState, nil); err != nil {
				return err
			}
			row = &cur
		}
		return putSettings(ctx, tx, d.settingsTable(), keys, raws)
	})
	if err != nil {
		return nil, nil, err
	}
	return row, inserted, nil
}
