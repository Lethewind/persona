package db

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ErrMachineRevoked is returned when issuing or redeeming a credential for a revoked machine.
var ErrMachineRevoked = errors.New("machine is revoked")

// SanitizeOpenError strips raw DSN details from pgconn.ParseConfigError so CLI errors never echo database credentials.
func SanitizeOpenError(err error) error {
	if err == nil {
		return nil
	}
	var pce *pgconn.ParseConfigError
	if errors.As(err, &pce) {
		return errors.New("invalid database_url (credentials redacted)")
	}
	return err
}

// MachineRevocation is one persisted compromised-node revocation record (machine_revocations).
type MachineRevocation struct {
	MachineID  wireids.MachineID  `json:"machine_id"`
	MachineUID devicewire.NodeUID `json:"machine_uid,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	RevokedBy  string             `json:"revoked_by,omitempty"`
	RevokedAt  time.Time          `json:"revoked_at"`
}

// MachineRevokeResult summarizes the credentials invalidated when revoking a machine.
type MachineRevokeResult struct {
	Record           MachineRevocation
	RevokedTokenIDs  []wireids.DeviceID
	ConnectorRevoked bool
	AlreadyRevoked   bool
}

// RevokeMachine records machineID (and optional machineUID) in machine_revocations and atomically
// invalidates all machine credentials: live role='link' device_tokens, unused pair_tokens, and
// service connector_credentials. Non-link tokens (app/peer credentials) are untouched.
func (d *DB) RevokeMachine(ctx context.Context, machineID wireids.MachineID, machineUID devicewire.NodeUID, reason, revokedBy string) (MachineRevokeResult, error) {
	mid := wireids.MachineID(strings.TrimSpace(string(machineID)))
	if mid == "" {
		return MachineRevokeResult{}, errors.New("machine_id is required")
	}
	uid := devicewire.NodeUID(strings.TrimSpace(string(machineUID)))
	reason = strings.TrimSpace(reason)
	revokedBy = strings.TrimSpace(revokedBy)

	var res MachineRevokeResult
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('machine_revoke:' || $1))`, string(mid)); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM machine_revocations WHERE machine_id = $1)`, string(mid)).Scan(&exists); err != nil {
			return err
		}
		res.AlreadyRevoked = exists

		var gotID, gotUID string
		err := tx.QueryRow(ctx, `INSERT INTO machine_revocations (machine_id, machine_uid, reason, revoked_by, revoked_at)
			VALUES ($1, $2, $3, $4, now())
			ON CONFLICT (machine_id) DO UPDATE SET
				machine_uid = CASE WHEN EXCLUDED.machine_uid <> '' THEN EXCLUDED.machine_uid ELSE machine_revocations.machine_uid END,
				reason = CASE WHEN EXCLUDED.reason <> '' THEN EXCLUDED.reason ELSE machine_revocations.reason END,
				revoked_by = CASE WHEN EXCLUDED.revoked_by <> '' THEN EXCLUDED.revoked_by ELSE machine_revocations.revoked_by END
			RETURNING machine_id, machine_uid, reason, revoked_by, revoked_at`,
			string(mid), string(uid), reason, revokedBy).Scan(
			&gotID, &gotUID, &res.Record.Reason, &res.Record.RevokedBy, &res.Record.RevokedAt,
		)
		if err != nil {
			return err
		}
		res.Record.MachineID = wireids.MachineID(gotID)
		res.Record.MachineUID = devicewire.NodeUID(gotUID)

		// Expire all pair_tokens for this machine (including recently used ones) to close the 2m pairGrace window.
		if _, err := tx.Exec(ctx, `UPDATE pair_tokens SET expires_at = `+endedNow+`
			WHERE machine_id = $1 AND expires_at > LEAST(now(), $2)`, string(mid), time.Now()); err != nil {
			return err
		}

		rows, err := tx.Query(ctx, `UPDATE device_tokens SET revoked_at = now()
			WHERE machine_id = $1 AND role = 'link' AND revoked_at IS NULL
			RETURNING id`, string(mid))
		if err != nil {
			return err
		}
		rawIDs, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(rawIDs) > 0 {
			res.RevokedTokenIDs = make([]wireids.DeviceID, 0, len(rawIDs))
			for _, id := range rawIDs {
				if err := dropDeviceRows(ctx, tx, id); err != nil {
					return err
				}
				res.RevokedTokenIDs = append(res.RevokedTokenIDs, wireids.DeviceID(id))
			}
		}

		tag, err := tx.Exec(ctx, `DELETE FROM connector_credentials WHERE machine_id = $1`, string(mid))
		if err != nil {
			return err
		}
		res.ConnectorRevoked = tag.RowsAffected() > 0

		// Retire any active share authorities for this machine atomically (covers both live Hub and offline CLI).
		if _, err := tx.Exec(ctx, `UPDATE share_machine_authorities SET retired_at = now()
			WHERE machine_id = $1 AND retired_at IS NULL`, string(mid)); err != nil {
			return err
		}
		return nil
	})
	return res, err
}

// UnrevokeMachine removes machineID from machine_revocations only. Previously revoked
// device_tokens, pair_tokens, and connector_credentials remain permanently revoked so
// the machine must re-pair.
func (d *DB) UnrevokeMachine(ctx context.Context, machineID wireids.MachineID) (bool, error) {
	mid := wireids.MachineID(strings.TrimSpace(string(machineID)))
	if mid == "" {
		return false, errors.New("machine_id is required")
	}
	tag, err := d.pool.Exec(ctx, `DELETE FROM machine_revocations WHERE machine_id = $1`, string(mid))
	return err == nil && tag.RowsAffected() > 0, err
}

// ListMachineRevocations returns every active revocation record, newest first.
func (d *DB) ListMachineRevocations(ctx context.Context) ([]MachineRevocation, error) {
	rows, err := d.pool.Query(Control(ctx), `SELECT machine_id, machine_uid, reason, revoked_by, revoked_at
		FROM machine_revocations ORDER BY revoked_at DESC, machine_id ASC`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (MachineRevocation, error) {
		var rec MachineRevocation
		var id, uid string
		err := r.Scan(&id, &uid, &rec.Reason, &rec.RevokedBy, &rec.RevokedAt)
		rec.MachineID = wireids.MachineID(id)
		rec.MachineUID = devicewire.NodeUID(uid)
		return rec, err
	})
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []MachineRevocation{}
	}
	return list, nil
}

// IsMachineRevoked reports whether machineID or non-empty machineUID appears in machine_revocations.
func (d *DB) IsMachineRevoked(ctx context.Context, machineID wireids.MachineID, machineUID devicewire.NodeUID) (bool, error) {
	mid := strings.TrimSpace(string(machineID))
	uid := strings.TrimSpace(string(machineUID))
	if mid == "" && uid == "" {
		return false, nil
	}
	var revoked bool
	err := d.pool.QueryRow(Control(ctx), `SELECT EXISTS (
		SELECT 1 FROM machine_revocations
		WHERE ($1 <> '' AND machine_id = $1)
		   OR ($2 <> '' AND machine_uid = $2)
	)`, mid, uid).Scan(&revoked)
	return revoked, err
}
