package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

const (
	TodoFreshnessSourcePRStatus        = "pr_status"
	TodoFreshnessSourceExternalRun     = "external_run"
	TodoFreshnessSourceBlockerResolved = "blocker_resolved"
	TodoFreshnessSourceMachineOnline   = "machine_online"
)

// TodoFreshnessSignal is one deterministic observation. ObservedAt orders source facts; MaterialChangedAt is the
// source timestamp at which Fingerprint last changed, not the time a poller happened to read the same facts again.
type TodoFreshnessSignal struct {
	TodoID            string          `json:"todo_id"`
	SourceKind        string          `json:"source_kind"`
	SourceRef         string          `json:"source_ref"`
	Fingerprint       string          `json:"fingerprint"`
	Summary           string          `json:"summary"`
	ObservedAt        time.Time       `json:"observed_at"`
	MaterialChangedAt time.Time       `json:"material_changed_at"`
	Payload           json.RawMessage `json:"payload"`
}

// TodoFreshnessReview is the application result, kept in the core so the application package exports no data record.
type TodoFreshnessReview struct {
	KeepActive bool
}

// TodoCloseProposal is Grade-A evidence for the separately wired reconcile component. Freshness has no close method.
type TodoCloseProposal struct {
	TodoID      string
	SourceKind  string
	SourceRef   string
	Fingerprint string
	Grade       string
	Evidence    string
	Summary     string
	ObservedAt  time.Time
}

// RecordTodoFreshnessSignal applies the material-change gate while holding the owning to-do lock. An unchanged or
// older observation performs zero writes. A material observation writes only this side table and last_reviewed_at;
// owner fields, including updated_at and all completion fields, are untouched.
func (d *DB) RecordTodoFreshnessSignal(ctx context.Context, signal TodoFreshnessSignal) (
	current TodoFreshnessSignal, changed bool, err error,
) {
	if err := validateTodoFreshnessSignal(signal); err != nil {
		return TodoFreshnessSignal{}, false, err
	}
	signal.ObservedAt = signal.ObservedAt.UTC().Truncate(time.Microsecond)
	signal.MaterialChangedAt = signal.ObservedAt
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		row, err := LockTodoTx(ctx, tx, signal.TodoID)
		if err != nil {
			return err
		}
		if row.DoneAt != nil {
			return nil
		}
		current, err = todoFreshnessSignalTx(ctx, tx, signal.TodoID, signal.SourceKind, signal.SourceRef, true)
		if err != nil {
			return err
		}
		if current.TodoID != "" {
			if current.Fingerprint == signal.Fingerprint || signal.ObservedAt.Before(current.ObservedAt) {
				return nil // the gate is deliberately before every write, including observed_at and the outbox.
			}
			_, err = tx.Exec(ctx, `UPDATE todo_freshness_signals SET fingerprint = $4, summary = $5,
				observed_at = $6, material_changed_at = $6, payload = $7
				WHERE todo_id = $1 AND source_kind = $2 AND source_ref = $3`,
				signal.TodoID, signal.SourceKind, signal.SourceRef, signal.Fingerprint, signal.Summary,
				signal.ObservedAt, signal.Payload)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO todo_freshness_signals
				(todo_id, source_kind, source_ref, fingerprint, summary, observed_at, material_changed_at, payload)
				VALUES ($1,$2,$3,$4,$5,$6,$6,$7)`, signal.TodoID, signal.SourceKind, signal.SourceRef,
				signal.Fingerprint, signal.Summary, signal.ObservedAt, signal.Payload)
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE todos SET last_reviewed_at = GREATEST(COALESCE(last_reviewed_at, $2), $2)
			WHERE id = $1 AND done_at IS NULL`, signal.TodoID, signal.ObservedAt); err != nil {
			return err
		}
		current, changed = signal, true
		return nil
	})
	return current, changed, err
}

func validateTodoFreshnessSignal(s TodoFreshnessSignal) error {
	if s.TodoID == "" || s.SourceRef == "" || s.Fingerprint == "" || s.ObservedAt.IsZero() {
		return fmt.Errorf("freshness signal requires a to-do, source reference, fingerprint and observation time")
	}
	switch s.SourceKind {
	case TodoFreshnessSourcePRStatus, TodoFreshnessSourceExternalRun,
		TodoFreshnessSourceBlockerResolved, TodoFreshnessSourceMachineOnline:
	default:
		return fmt.Errorf("unknown freshness source %q", s.SourceKind)
	}
	if len(s.Payload) == 0 {
		return fmt.Errorf("freshness payload must be a JSON object")
	}
	var payload map[string]any
	if err := json.Unmarshal(s.Payload, &payload); err != nil {
		return fmt.Errorf("freshness payload must be a JSON object: %w", err)
	}
	if payload == nil {
		return fmt.Errorf("freshness payload must be a JSON object")
	}
	return nil
}

func todoFreshnessSignalTx(ctx context.Context, tx pgx.Tx, todoID, kind, ref string, lock bool) (TodoFreshnessSignal, error) {
	query := `SELECT todo_id, source_kind, source_ref, fingerprint, summary, observed_at, material_changed_at, payload
		FROM todo_freshness_signals WHERE todo_id = $1 AND source_kind = $2 AND source_ref = $3`
	if lock {
		query += ` FOR UPDATE`
	}
	var s TodoFreshnessSignal
	err := tx.QueryRow(ctx, query, todoID, kind, ref).Scan(&s.TodoID, &s.SourceKind, &s.SourceRef,
		&s.Fingerprint, &s.Summary, &s.ObservedAt, &s.MaterialChangedAt, &s.Payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoFreshnessSignal{}, nil
	}
	return s, err
}

// ListTodoFreshnessSignals returns newest material observations first for a full-credential read projection.
func (d *DB) ListTodoFreshnessSignals(ctx context.Context, todoID string, limit int) ([]TodoFreshnessSignal, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	return listTodoFreshnessSignals(ctx, d.pool, todoID, limit)
}

func listTodoFreshnessSignals(ctx context.Context, q rowQuerier, todoID string, limit int) ([]TodoFreshnessSignal, error) {
	rows, err := q.Query(ctx, `SELECT todo_id, source_kind, source_ref, fingerprint, summary,
		observed_at, material_changed_at, payload FROM todo_freshness_signals WHERE todo_id = $1
		ORDER BY material_changed_at DESC, observed_at DESC, source_kind, source_ref LIMIT $2`, todoID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TodoFreshnessSignal
	for rows.Next() {
		var s TodoFreshnessSignal
		if err := rows.Scan(&s.TodoID, &s.SourceKind, &s.SourceRef, &s.Fingerprint, &s.Summary,
			&s.ObservedAt, &s.MaterialChangedAt, &s.Payload); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// TodoStageSnapshot reads only the cached PR projection for one to-do; it never contacts a code host.
func (d *DB) TodoStageSnapshot(ctx context.Context, todoID string) (json.RawMessage, error) {
	var raw json.RawMessage
	err := d.pool.QueryRow(ctx, `SELECT COALESCE(`+settingmap.Entry("$2::text")+`, '{}'::jsonb) FROM `+d.settingsTable()+
		` WHERE key = $1`, TodoStagesKey, todoID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return json.RawMessage(`{}`), nil
	}
	return raw, err
}

// ListOpenTodoIDsForResponsibleMachine selects the durable responsible.machine_id projection used by reconnect events.
func (d *DB) ListOpenTodoIDsForResponsibleMachine(ctx context.Context, machineID string) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT id FROM todos
		WHERE done_at IS NULL AND responsible->>'machine_id' = $1 ORDER BY id`, machineID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
