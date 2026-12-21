package dispatchwaitpg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwait"
	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitwire"
)

// TxRunner is the minimal transaction seam the store needs. *db.DB satisfies it through its
// Transaction method.
type TxRunner interface {
	Transaction(ctx context.Context, fn func(tx pgx.Tx) error) error
}

// Store is the Postgres implementation of the dispatchwait persistence seam. Every transition
// takes a row lock and compares the optimistic UpdatedAt fence inside one transaction, so
// concurrent resumes and recovery sweeps serialise and the open->hit transition happens once.
//
// Its public row shapes are the contract package dispatchwaitwire; the state machine's aliases are
// identical types, so this store is passed directly to dispatchwait.New without an adapter.
type Store struct {
	db    TxRunner
	owner string
	lease time.Duration
}

// NewStore builds a Postgres store over a transaction runner. Migrations must be applied first.
func NewStore(db TxRunner) (*Store, error) {
	if db == nil {
		return nil, errors.New("dispatchwaitpg: a transaction runner is required")
	}
	s := &Store{db: db, lease: DefaultLease}
	var b [8]byte
	_, _ = rand.Read(b[:])
	s.owner = "dwpg-" + hex.EncodeToString(b[:])
	return s, nil
}

const selectColumns = `key, wait_id, todo_id, revision, action_key, attempt_id, generation,
	condition, baseline_cursor, baseline_value, cursor, deadline, outcome, wake_event_id,
	wake_at, registered_at, updated_at, last_fault, consumed_events, body`

func scanRecord(row pgx.Row) (*dispatchwaitwire.Record, error) {
	var (
		key, waitID, todoID, revision, actionKey, attemptID string
		generation                                          int
		condRaw, eventsRaw, body                            []byte
		baselineCursor, baselineValue, cursor               string
		deadline                                            time.Time
		outcome, wakeEventID                                string
		wakeAt                                              *time.Time
		registeredAt, updatedAt                             time.Time
		lastFault                                           string
	)
	if err := row.Scan(&key, &waitID, &todoID, &revision, &actionKey, &attemptID, &generation,
		&condRaw, &baselineCursor, &baselineValue, &cursor, &deadline, &outcome, &wakeEventID,
		&wakeAt, &registeredAt, &updatedAt, &lastFault, &eventsRaw, &body); err != nil {
		return nil, err
	}
	var rec dispatchwaitwire.Record
	if len(body) > 0 {
		if err := json.Unmarshal(body, &rec); err != nil {
			return nil, err
		}
	} else {
		if err := json.Unmarshal(condRaw, &rec.Condition); err != nil {
			return nil, err
		}
		if len(eventsRaw) > 0 {
			_ = json.Unmarshal(eventsRaw, &rec.ConsumedEvents)
		}
	}
	rec.Key = key
	rec.WaitID = dispatchwaitwire.WaitID(waitID)
	rec.TodoID = dispatchwaitwire.TodoID(todoID)
	rec.Revision = revision
	rec.ActionKey = actionKey
	rec.AttemptID = dispatchwaitwire.AttemptID(attemptID)
	rec.Generation = generation
	rec.BaselineCursor = baselineCursor
	rec.BaselineValue = baselineValue
	rec.Cursor = cursor
	rec.Deadline = deadline
	rec.Outcome = outcome
	rec.WakeEventID = dispatchwaitwire.EventID(wakeEventID)
	if wakeAt != nil {
		rec.WakeAt = *wakeAt
	}
	rec.RegisteredAt = registeredAt
	rec.UpdatedAt = updatedAt
	rec.LastFault = lastFault
	return &rec, nil
}

// Load returns one durable record or dispatchwait.ErrNotFound.
func (s *Store) Load(ctx context.Context, key string) (*dispatchwaitwire.Record, error) {
	var rec *dispatchwaitwire.Record
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := scanRecord(tx.QueryRow(ctx,
			`SELECT `+selectColumns+` FROM dispatch_wait_records WHERE key=$1`, key))
		if errors.Is(err, pgx.ErrNoRows) {
			return dispatchwait.ErrNotFound
		}
		if err != nil {
			return err
		}
		rec = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// InsertIfAbsent inserts rec unless its key already exists.
func (s *Store) InsertIfAbsent(ctx context.Context, rec *dispatchwaitwire.Record) (*dispatchwaitwire.Record, bool, error) {
	body, err := json.Marshal(rec)
	if err != nil {
		return nil, false, err
	}
	inserted := false
	var stored *dispatchwaitwire.Record
	err = s.db.Transaction(ctx, func(tx pgx.Tx) error {
		tag, ierr := tx.Exec(ctx, `INSERT INTO dispatch_wait_records (
			key, wait_id, todo_id, revision, action_key, attempt_id, generation, condition,
			baseline_cursor, baseline_value, cursor, deadline, outcome, wake_event_id, wake_at,
			registered_at, updated_at, last_fault, consumed_events, body)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19::jsonb,$20::jsonb)
			ON CONFLICT (key) DO NOTHING`,
			rec.Key, string(rec.WaitID), string(rec.TodoID), rec.Revision, rec.ActionKey,
			string(rec.AttemptID), rec.Generation, mustJSON(rec.Condition), rec.BaselineCursor,
			rec.BaselineValue, rec.Cursor, rec.Deadline, rec.Outcome, string(rec.WakeEventID),
			nullTime(rec.WakeAt), rec.RegisteredAt, rec.UpdatedAt, rec.LastFault,
			eventsJSON(rec.ConsumedEvents), body)
		if ierr != nil {
			return ierr
		}
		inserted = tag.RowsAffected() == 1
		r, serr := scanRecord(tx.QueryRow(ctx,
			`SELECT `+selectColumns+` FROM dispatch_wait_records WHERE key=$1`, rec.Key))
		if serr != nil {
			return serr
		}
		stored = r
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return stored, inserted, nil
}

// UpdateCAS applies mutate under the UpdatedAt fence and persists.
func (s *Store) UpdateCAS(ctx context.Context, key string, expectUpdatedAt time.Time,
	mutate func(*dispatchwaitwire.Record) (bool, error),
) (*dispatchwaitwire.Record, bool, error) {
	var out *dispatchwaitwire.Record
	changed := false
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := scanRecord(tx.QueryRow(ctx,
			`SELECT `+selectColumns+` FROM dispatch_wait_records WHERE key=$1 FOR UPDATE`, key))
		if errors.Is(err, pgx.ErrNoRows) {
			return dispatchwait.ErrNotFound
		}
		if err != nil {
			return err
		}
		if !expectUpdatedAt.IsZero() && !r.UpdatedAt.Equal(expectUpdatedAt) {
			out = r
			return nil
		}
		cp := *r
		ok, merr := mutate(&cp)
		if merr != nil {
			return merr
		}
		if !ok {
			out = r
			return nil
		}
		if !cp.UpdatedAt.After(r.UpdatedAt) {
			cp.UpdatedAt = r.UpdatedAt.Add(time.Microsecond)
		}
		body, err := json.Marshal(&cp)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE dispatch_wait_records SET
			wait_id=$2, todo_id=$3, revision=$4, action_key=$5, attempt_id=$6, generation=$7,
			condition=$8::jsonb, baseline_cursor=$9, baseline_value=$10, cursor=$11, deadline=$12,
			outcome=$13, wake_event_id=$14, wake_at=$15, registered_at=$16, updated_at=$17,
			last_fault=$18, consumed_events=$19::jsonb, body=$20::jsonb
			WHERE key=$1`,
			key, string(cp.WaitID), string(cp.TodoID), cp.Revision, cp.ActionKey,
			string(cp.AttemptID), cp.Generation, mustJSON(cp.Condition), cp.BaselineCursor,
			cp.BaselineValue, cp.Cursor, cp.Deadline, cp.Outcome, string(cp.WakeEventID),
			nullTime(cp.WakeAt), cp.RegisteredAt, cp.UpdatedAt, cp.LastFault,
			eventsJSON(cp.ConsumedEvents), body); err != nil {
			return err
		}
		if cp.Outcome == dispatchwaitwire.OutcomeHit && cp.WakeEventID != "" {
			wakeBody, _ := json.Marshal(dispatchwaitwire.Wake{
				Key: cp.Key, WaitID: cp.WaitID, EventID: cp.WakeEventID, At: cp.WakeAt, Outcome: cp.Outcome,
			})
			if _, err := tx.Exec(ctx, `INSERT INTO dispatch_wait_wake_outbox
				(event_id, key, wait_id, todo_id, generation, outcome, wake_at, body)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb)
				ON CONFLICT (event_id) DO NOTHING`,
				string(cp.WakeEventID), cp.Key, string(cp.WaitID), string(cp.TodoID),
				cp.Generation, cp.Outcome, cp.WakeAt, wakeBody); err != nil {
				return err
			}
		}
		out = &cp
		changed = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return out, changed, nil
}

// ListOpen returns every non-terminal record for restart recovery.
func (s *Store) ListOpen(ctx context.Context) ([]*dispatchwaitwire.Record, error) {
	var recs []*dispatchwaitwire.Record
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+selectColumns+` FROM dispatch_wait_records
			WHERE outcome='' ORDER BY registered_at, key`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			r, err := scanRecord(rows)
			if err != nil {
				return err
			}
			recs = append(recs, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return recs, nil
}

// FindOpenByCondition resolves the newest open wait for a trusted condition reference. Background
// completion callbacks carry only the task id.
func (s *Store) FindOpenByCondition(ctx context.Context, kind, reference string) (*dispatchwaitwire.Record, error) {
	return s.findLatestByCondition(ctx, kind, reference, true)
}

// FindLatestByCondition resolves the newest wait in any outcome for a condition reference. The
// completion path needs this so a repeated callback after a hit resolves to the terminal record and
// is reported Duplicate instead of "not found".
func (s *Store) FindLatestByCondition(ctx context.Context, kind, reference string) (*dispatchwaitwire.Record, error) {
	return s.findLatestByCondition(ctx, kind, reference, false)
}

func (s *Store) findLatestByCondition(ctx context.Context, kind, reference string, openOnly bool) (*dispatchwaitwire.Record, error) {
	where := `condition->>'kind'=$1 AND condition->>'reference'=$2`
	if openOnly {
		where = `outcome='' AND ` + where
	}
	var rec *dispatchwaitwire.Record
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		r, err := scanRecord(tx.QueryRow(ctx, `SELECT `+selectColumns+` FROM dispatch_wait_records
			WHERE `+where+`
			ORDER BY generation DESC, registered_at DESC, key LIMIT 1`, kind, reference))
		if errors.Is(err, pgx.ErrNoRows) {
			return dispatchwait.ErrNotFound
		}
		if err != nil {
			return err
		}
		rec = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return b
}

func eventsJSON(events []dispatchwaitwire.EventID) []byte {
	if events == nil {
		return []byte("[]")
	}
	return mustJSON(events)
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}
