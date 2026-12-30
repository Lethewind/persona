package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/kbwire"
)

// AppendKBDurableEvents mirrors committed file receipts at their original
// positions. Repeated appends return the same identity without using another
// position. A conflicting receipt is a storage error, never an overwrite.
func (d *DB) AppendKBDurableEvents(ctx context.Context, stream kbwire.EventStreamID, events []kbwire.DurableEvent) error {
	if stream == "" || len(events) > kbwire.SourceEventPageMost {
		return errors.New("invalid source event batch")
	}
	if len(events) == 0 {
		return nil
	}
	// Validate and encode the bounded page before acquiring the writer fence.
	// Queue a read after every insert so a replay needs no extra round trip.
	batch := &pgx.Batch{}
	for _, event := range events {
		if event.StreamID != stream || event.Position <= 0 || event.EventID == "" || len(event.SourceRefs) == 0 || event.ObservedAt.IsZero() {
			return errors.New("invalid source event")
		}
		ref := event.SourceRefs[0]
		if ref.SourceID == "" || ref.SourceRevision == "" || ref.SourceEpoch == "" {
			return errors.New("invalid source event revision")
		}
		for _, r := range event.SourceRefs {
			if r.SourceID != ref.SourceID || r.SourceRevision != ref.SourceRevision || r.SourceEpoch != ref.SourceEpoch || r.Digest == "" {
				return errors.New("inconsistent source event references")
			}
			switch r.Kind {
			case kbwire.SourceRemember:
				if r.DocID == "" || r.Revision <= 0 {
					return errors.New("invalid remember source reference")
				}
			default:
				if r.ChatID == "" {
					return errors.New("invalid chat source reference")
				}
			}
		}
		refs, err := json.Marshal(event.SourceRefs)
		if err != nil {
			return err
		}
		args := []any{stream, event.Position, event.EventID, event.Kind,
			ref.SourceID, ref.SourceRevision, ref.SourceEpoch, refs, event.ObservedAt}
		batch.Queue(`INSERT INTO kb_source_events
				(stream_id, position, event_id, kind, source_id, source_revision, source_epoch, source_refs, observed_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
				ON CONFLICT (stream_id, position) DO NOTHING`, args...)
		batch.Queue(`SELECT event_id=$3 AND kind=$4 AND source_id=$5
				AND source_revision=$6 AND source_epoch=$7 AND source_refs=$8::jsonb AND observed_at=$9
				FROM kb_source_events WHERE stream_id=$1 AND position=$2`, args...)
	}
	return d.fencedWriteTx(ctx, "kb_source_events", func(ctx context.Context, tx pgx.Tx) error {
		// Consume pairs in input order. On failure, drain the batch before
		// rollback but preserve the first error, including its position.
		br := tx.SendBatch(ctx, batch)
		for _, event := range events {
			tag, err := br.Exec()
			if err != nil {
				_ = br.Close()
				return err
			}
			var same bool
			if err := br.QueryRow().Scan(&same); err != nil {
				_ = br.Close()
				return err
			}
			if tag.RowsAffected() == 0 && !same {
				_ = br.Close()
				return fmt.Errorf("conflicting source event at position %d", event.Position)
			}
		}
		return br.Close()
	})
}

// KBDurableEventFrontier finds the last contiguous mirrored receipt. It can
// detect an interior hole as well as an unmirrored tail after a crash/restore.
func (d *DB) KBDurableEventFrontier(ctx context.Context, stream kbwire.EventStreamID) (kbwire.EventPosition, error) {
	var position kbwire.EventPosition
	err := d.pool.QueryRow(ctx, `SELECT COALESCE(
		(SELECT MIN(previous) FROM (
		 SELECT position, LAG(position, 1, 0::bigint) OVER (ORDER BY position) AS previous
		 FROM kb_source_events WHERE stream_id=$1
		 ) ordered WHERE position>previous+1),
		(SELECT MAX(position) FROM kb_source_events WHERE stream_id=$1), 0)`, stream).Scan(&position)
	return position, err
}

func (d *DB) KBDurableEventsAfter(ctx context.Context, stream kbwire.EventStreamID, after kbwire.EventPosition, limit int) ([]kbwire.DurableEvent, error) {
	if stream == "" || after < 0 || limit <= 0 || limit > kbwire.SourceEventPageMost {
		return nil, errors.New("invalid source event page")
	}
	rows, err := d.pool.Query(ctx, `SELECT position, event_id, kind, source_refs, observed_at
		FROM kb_source_events WHERE stream_id=$1 AND position>$2 ORDER BY position LIMIT $3`, stream, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kbwire.DurableEvent
	for rows.Next() {
		event := kbwire.DurableEvent{StreamID: stream}
		var refs []byte
		if err := rows.Scan(&event.Position, &event.EventID, &event.Kind, &refs, &event.ObservedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(refs, &event.SourceRefs); err != nil {
			return nil, err
		}
		out = append(out, event)
	}
	return out, rows.Err()
}

// KBEventCheckpoint is the independent applied position of a consumer in
// this stream. A consumer that has never acknowledged anything starts at zero.
func (d *DB) KBEventCheckpoint(ctx context.Context, stream kbwire.EventStreamID, consumer kbwire.EventConsumer) (kbwire.EventPosition, error) {
	if stream == "" || strings.TrimSpace(string(consumer)) == "" {
		return 0, errors.New("invalid source event consumer")
	}
	var position kbwire.EventPosition
	err := d.pool.QueryRow(ctx, `SELECT position FROM kb_event_checkpoints WHERE stream_id=$1 AND consumer=$2`, stream, consumer).Scan(&position)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return position, err
}

// AdvanceKBEventCheckpoint acknowledges exactly the next settled event.
// Duplicated or stale acknowledgements are harmless. A gap or an event that
// has not been registered cannot advance the watermark, even across workers.
func (d *DB) AdvanceKBEventCheckpoint(ctx context.Context, stream kbwire.EventStreamID, consumer kbwire.EventConsumer, position kbwire.EventPosition) error {
	if stream == "" || strings.TrimSpace(string(consumer)) == "" || position <= 0 {
		return errors.New("invalid source event acknowledgement")
	}
	return d.fencedWriteTx(ctx, "kb_event_checkpoints", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO kb_event_checkpoints (stream_id,consumer,position) VALUES ($1,$2,0)
			ON CONFLICT (stream_id,consumer) DO NOTHING`, stream, consumer); err != nil {
			return err
		}
		var current kbwire.EventPosition
		if err := tx.QueryRow(ctx, `SELECT position FROM kb_event_checkpoints WHERE stream_id=$1 AND consumer=$2 FOR UPDATE`, stream, consumer).Scan(&current); err != nil {
			return err
		}
		if position <= current {
			return nil
		}
		if position != current+1 {
			return kbwire.ErrSourceEventGap
		}
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM kb_source_events WHERE stream_id=$1 AND position=$2)`, stream, position).Scan(&found); err != nil {
			return err
		}
		if !found {
			return kbwire.ErrSourceEventGap
		}
		_, err := tx.Exec(ctx, `UPDATE kb_event_checkpoints SET position=$3, updated_at=now(),
			retain_progress=NULL, retain_version=retain_version+1 WHERE stream_id=$1 AND consumer=$2`, stream, consumer, position)
		return err
	})
}
