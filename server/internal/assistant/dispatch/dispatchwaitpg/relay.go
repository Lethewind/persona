package dispatchwaitpg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/dispatch/dispatchwaitwire"
)

// WakeSink is the assembly-owned delivery edge. The hub root Service implements it by resuming
// the waiting todo/turn through the existing agent-wait wake path. This package never imports the
// root assistant package, so the root entry stays the only place touching session/machine routing.
type WakeSink interface {
	DeliverDispatchWake(ctx context.Context, wake dispatchwaitwire.Wake) error
}

// WakeSinkFunc adapts a function to WakeSink.
type WakeSinkFunc func(ctx context.Context, wake dispatchwaitwire.Wake) error

// DeliverDispatchWake implements WakeSink.
func (f WakeSinkFunc) DeliverDispatchWake(ctx context.Context, wake dispatchwaitwire.Wake) error {
	if f == nil {
		return errors.New("dispatchwaitpg: nil wake sink")
	}
	return f(ctx, wake)
}

// MaxClaimAttempts bounds how many times a poison row is claimed before it is left for operator
// repair. A row at the cap is not dead: ResetOutboxForRetry restores it.
const MaxClaimAttempts = 64

// DefaultLease is how long a claim blocks other consumers. It must exceed the worst sink delivery
// time; a crashed owner leaves the lease to expire and the row is redelivered.
const DefaultLease = 2 * time.Minute

type outboxRow struct {
	eventID    string
	key        string
	waitID     string
	todoID     string
	generation int
	outcome    string
	wakeAt     time.Time
	body       []byte
	owner      string
}

// NewStoreWithOwner builds a store with an explicit consumer owner (tests and single-consumer
// deployments).
func NewStoreWithOwner(db TxRunner, owner string) (*Store, error) {
	s, err := NewStore(db)
	if err != nil {
		return nil, err
	}
	if owner == "" {
		var b [8]byte
		_, _ = rand.Read(b[:])
		owner = "dwpg-" + hex.EncodeToString(b[:])
	}
	s.owner = owner
	s.lease = DefaultLease
	return s, nil
}

// SetLease overrides the claim lease duration (tests use a short lease).
func (s *Store) SetLease(d time.Duration) {
	if d > 0 {
		s.lease = d
	}
}

// Owner returns this consumer's stable claim identity.
func (s *Store) Owner() string { return s.owner }

// ClaimBatch atomically claims up to limit pending rows whose lease is free. The UPDATE ...
// SKIP LOCKED makes concurrent consumers take disjoint rows; the lease columns prevent a second
// consumer from taking a row this owner already claimed but has not finished delivering.
func (s *Store) ClaimBatch(ctx context.Context, limit int) ([]outboxRow, error) {
	if limit <= 0 {
		limit = 32
	}
	now := time.Now().UTC()
	var rows []outboxRow
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		rs, err := tx.Query(ctx, `UPDATE dispatch_wait_wake_outbox o
			SET attempts = attempts + 1,
			    lease_owner = $2,
			    leased_at = $3,
			    lease_until = $4
			WHERE o.event_id IN (
				SELECT event_id FROM dispatch_wait_wake_outbox
				WHERE delivered_at IS NULL
				  AND attempts < $5
				  AND (lease_until IS NULL OR lease_until < $3)
				ORDER BY wake_at, event_id
				LIMIT $1
				FOR UPDATE SKIP LOCKED
			)
			RETURNING event_id, key, wait_id, todo_id, generation, outcome, wake_at, body, lease_owner`,
			limit, s.owner, now, now.Add(s.lease), MaxClaimAttempts)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var r outboxRow
			if err := rs.Scan(&r.eventID, &r.key, &r.waitID, &r.todoID, &r.generation,
				&r.outcome, &r.wakeAt, &r.body, &r.owner); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return rs.Err()
	})
	return rows, err
}

// MarkDelivered completes a claim only when this owner still holds the lease. A row whose lease
// expired and was reclaimed by another owner must not be completed by the stale worker.
func (s *Store) MarkDelivered(ctx context.Context, eventID string) (bool, error) {
	var ok bool
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE dispatch_wait_wake_outbox
			SET delivered_at=now(), last_error=''
			WHERE event_id=$1 AND lease_owner=$2 AND delivered_at IS NULL`,
			eventID, s.owner)
		if err != nil {
			return err
		}
		ok = tag.RowsAffected() == 1
		return nil
	})
	return ok, err
}

// RecordDeliveryError stores the failure. The lease is intentionally retained until expiry so a
// slow/retrying sink does not cause a duplicate claim within the lease window.
func (s *Store) RecordDeliveryError(ctx context.Context, eventID, msg string) error {
	return s.db.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`UPDATE dispatch_wait_wake_outbox SET last_error=$2 WHERE event_id=$1 AND lease_owner=$3`,
			eventID, clipMsg(msg), s.owner)
		return err
	})
}

// ResetOutboxForRetry is the recoverability path for an exhausted/poison row: an operator or the
// repair loop clears the attempt cap and lease so the row becomes claimable again. The sink still
// dedupes on event_id, so resetting never creates a second logical wake.
func (s *Store) ResetOutboxForRetry(ctx context.Context, eventID string) (bool, error) {
	var ok bool
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE dispatch_wait_wake_outbox
			SET attempts=0, lease_owner='', leased_at=NULL, lease_until=NULL, last_error=''
			WHERE event_id=$1 AND delivered_at IS NULL`, eventID)
		if err != nil {
			return err
		}
		ok = tag.RowsAffected() == 1
		return nil
	})
	return ok, err
}

// ExhaustedOutboxCount reports pending rows that hit the attempt cap and need repair.
func (s *Store) ExhaustedOutboxCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT count(*) FROM dispatch_wait_wake_outbox
			 WHERE delivered_at IS NULL AND attempts >= $1`, MaxClaimAttempts).Scan(&n)
	})
	return n, err
}

// DeliverPending claims and delivers due outbox wakes. Delivery is at-least-once: the sink and
// hub resume entrypoint dedupe on wake.EventID. A failed delivery is recorded and retried after the
// lease expires; the durable hit row is never rolled back by a delivery failure.
func (s *Store) DeliverPending(ctx context.Context, sink WakeSink, limit int) (delivered int, err error) {
	if sink == nil {
		return 0, errors.New("dispatchwaitpg: wake sink is required")
	}
	rows, err := s.ClaimBatch(ctx, limit)
	if err != nil {
		return 0, err
	}
	for _, row := range rows {
		wake := dispatchwaitwire.Wake{
			Key: row.key, WaitID: dispatchwaitwire.WaitID(row.waitID),
			EventID: dispatchwaitwire.EventID(row.eventID), At: row.wakeAt, Outcome: row.outcome,
		}
		if len(row.body) > 0 {
			_ = json.Unmarshal(row.body, &wake)
		}
		if derr := sink.DeliverDispatchWake(ctx, wake); derr != nil {
			_ = s.RecordDeliveryError(ctx, row.eventID, derr.Error())
			continue
		}
		ok, merr := s.MarkDelivered(ctx, row.eventID)
		if merr != nil {
			return delivered, merr
		}
		if ok {
			delivered++
		}
	}
	return delivered, nil
}

// PendingOutboxCount is a read-only health/verification helper (includes leased rows).
func (s *Store) PendingOutboxCount(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.Transaction(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT count(*) FROM dispatch_wait_wake_outbox WHERE delivered_at IS NULL`).Scan(&n)
	})
	return n, err
}

func clipMsg(s string) string {
	if len(s) > 500 {
		return s[:500]
	}
	return s
}
