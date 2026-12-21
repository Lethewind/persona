package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Disaster-recovery enum constants matching migrations/hub/20261220030000_dr_quarantine_and_events.sql
// and migrations/manager/20261220030001_dr_quarantine_and_uncertain.sql.
const (
	DRQuarantineCauseNone       = ""
	DRQuarantineCausePromote    = "dr_promote"
	DRQuarantineCauseSelfFenced = "self_fenced"
	DRQuarantineCauseManual     = "manual"

	DREventKindBackup       = "backup"
	DREventKindVerify       = "verify"
	DREventKindPromote      = "promote"
	DREventKindSelfFence    = "self_fence"
	DREventKindUnquarantine = "unquarantine"

	DREventOutcomeOK     = "ok"
	DREventOutcomeFailed = "failed"
	DREventOutcomeActive = "active"

	DRUncertainKindOutboxPush       = "outbox_push"
	DRUncertainKindOutboxBroadcast  = "outbox_broadcast"
	DRUncertainKindPreparedApproval = "prepared_approval"
	DRUncertainKindSentMessage      = "sent_message"
	DRUncertainKindSentAsUser       = "sent_as_user"
	DRUncertainKindClientOp         = "client_op"
	DRUncertainKindHubPushSent      = "hub_push_sent"
	DRUncertainKindSchedule         = "schedule"
	DRUncertainKindTask             = "task"

	DRUncertainStateUncertain     = "uncertain"
	DRUncertainStateConfirmedSent = "confirmed_sent"
	DRUncertainStateDiscarded     = "discarded"
	DRUncertainStateReconciled    = "reconciled"

	DRPromoteEpochBump   int64 = 100
	DRInstanceSettingKey       = "dr.instance_id"

	hubDRQuarantineTable     = "hub_dr_quarantine"
	hubDREventsTable         = "hub_dr_events"
	managerDRQuarantineTable = "manager_dr_quarantine"
	managerDREventsTable     = "manager_dr_events"
)

var (
	drQuarantineCauses     = []string{DRQuarantineCauseNone, DRQuarantineCausePromote, DRQuarantineCauseSelfFenced, DRQuarantineCauseManual}
	drEventKinds           = []string{DREventKindBackup, DREventKindVerify, DREventKindPromote, DREventKindSelfFence, DREventKindUnquarantine}
	drEventOutcomes        = []string{DREventOutcomeOK, DREventOutcomeFailed, DREventOutcomeActive}
	drUncertainStates      = []string{DRUncertainStateUncertain, DRUncertainStateConfirmedSent, DRUncertainStateDiscarded, DRUncertainStateReconciled}
	drUncertainResolutions = []string{DRUncertainStateConfirmedSent, DRUncertainStateDiscarded, DRUncertainStateReconciled}
)

// DRQuarantineTable returns the side-owned quarantine table name for part ("hub" or "manager").
func DRQuarantineTable(part string) (string, error) {
	switch part {
	case "hub":
		return hubDRQuarantineTable, nil
	case "manager":
		return managerDRQuarantineTable, nil
	default:
		return "", fmt.Errorf("invalid DR part %q", part)
	}
}

// DREventsTable returns the side-owned DR events table name for part ("hub" or "manager").
func DREventsTable(part string) (string, error) {
	switch part {
	case "hub":
		return hubDREventsTable, nil
	case "manager":
		return managerDREventsTable, nil
	default:
		return "", fmt.Errorf("invalid DR part %q", part)
	}
}

func (d *DB) defaultDRPart() string {
	if d.sets == HubSet {
		return "hub"
	}
	return "manager"
}

func (d *DB) drTablesForPart(part string) (qTable, eTable string, err error) {
	switch part {
	case "hub":
		if d.sets&HubSet == 0 {
			return "", "", errors.New("hub DR tables require a hub database")
		}
		return hubDRQuarantineTable, hubDREventsTable, nil
	case "manager":
		if d.sets&ManagerSet == 0 {
			return "", "", errors.New("manager DR tables require a manager database")
		}
		return managerDRQuarantineTable, managerDREventsTable, nil
	default:
		return "", "", fmt.Errorf("invalid DR part %q", part)
	}
}

// DRQuarantine is the singleton fail-closed disaster-recovery quarantine state.
type DRQuarantine struct {
	Active       bool      `json:"active"`
	Cause        string    `json:"cause"`
	PromoteRef   string    `json:"promote_ref"`
	LocalTerm    int64     `json:"local_term"`
	ObservedTerm int64     `json:"observed_term"`
	ObservedFrom string    `json:"observed_from"`
	Reason       string    `json:"reason"`
	Operator     string    `json:"operator"`
	ActivatedAt  time.Time `json:"activated_at,omitzero"`
	LiftedAt     time.Time `json:"lifted_at,omitzero"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
}

// DREvent is one immutable audit record in hub_dr_events / manager_dr_events.
type DREvent struct {
	Seq        int64           `json:"seq"`
	Event      string          `json:"kind"`
	Outcome    string          `json:"outcome"`
	PromoteRef string          `json:"promote_ref"`
	Operator   string          `json:"operator"`
	Detail     json.RawMessage `json:"detail"`
	CreatedAt  time.Time       `json:"created_at"`
}

// DRUncertainSideEffect is a pre-disaster in-flight side effect fenced on DR promote.
type DRUncertainSideEffect struct {
	Seq         int64     `json:"seq"`
	PromoteRef  string    `json:"promote_ref"`
	SourceTable string    `json:"source_table"`
	RowKey      string    `json:"row_key"`
	Category    string    `json:"item_kind"`
	Prior       string    `json:"prior_state"`
	Resolution  string    `json:"state"`
	Summary     string    `json:"summary"`
	Payload     []byte    `json:"payload,omitempty"`
	Note        string    `json:"note,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ResolvedAt  time.Time `json:"resolved_at,omitzero"`
}

// DRWatermark captures a snapshot-consistent logical watermark and exact table row counts.
type DRWatermark struct {
	Part           string           `json:"part"`
	Database       string           `json:"database"`
	TailSeq        int64            `json:"tail_seq"`
	MeshTerm       int64            `json:"mesh_term,omitempty"`
	MaxBusEpoch    int64            `json:"max_bus_epoch,omitempty"`
	MaxWriterEpoch int64            `json:"max_writer_epoch,omitempty"`
	LeaseEpoch     int64            `json:"lease_epoch,omitempty"`
	SealingKey     string           `json:"sealing_key_fingerprint,omitempty"`
	SchemaCount    int64            `json:"schema_count"`
	TableRows      map[string]int64 `json:"table_rows"`
}

// DRPromoteHubResult summarizes the atomic Hub DB mutations performed by PromoteHubDBTx.
type DRPromoteHubResult struct {
	PromoteRef          string `json:"promote_ref"`
	Instance            string `json:"instance"`
	MeshTerm            int64  `json:"mesh_term"`
	BusIdentitiesBumped int64  `json:"bus_identities_bumped"`
	MaxBusEpoch         int64  `json:"max_bus_epoch"`
	MaxWriterEpoch      int64  `json:"max_writer_epoch"`
	SentMessagesMarked  int64  `json:"sent_messages_marked"`
	ClientOpsMarked     int64  `json:"client_ops_marked"`
	HubPushesMarked     int64  `json:"hub_pushes_marked"`
	EventSeq            int64  `json:"event_seq"`
}

// DRPromoteManagerResult summarizes the atomic Manager DB mutations performed by PromoteManagerDBTx.
type DRPromoteManagerResult struct {
	PromoteRef          string `json:"promote_ref"`
	LeaseEpoch          int64  `json:"lease_epoch"`
	OutboxMoved         int64  `json:"outbox_moved"`
	ApprovalsMarked     int64  `json:"approvals_marked"`
	SentMessagesMarked  int64  `json:"sent_messages_marked"`
	SentAsUserMarked    int64  `json:"sent_as_user_marked"`
	SchedulesDisarmed   int64  `json:"schedules_disarmed"`
	TasksDisarmed       int64  `json:"tasks_disarmed"`
	UnresolvedUncertain int64  `json:"unresolved_uncertain"`
	EventSeq            int64  `json:"event_seq"`
}

func normalizeDREventDetail(raw json.RawMessage) (json.RawMessage, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return json.RawMessage(`{}`), nil
	}
	if !json.Valid([]byte(s)) || s[0] != '{' {
		return nil, errors.New("dr event detail must be a JSON object")
	}
	return json.RawMessage(s), nil
}

func scanDRQuarantineRow(row pgx.Row) (DRQuarantine, error) {
	var q DRQuarantine
	var act, lift sql.NullTime
	err := row.Scan(&q.Active, &q.Cause, &q.PromoteRef, &q.LocalTerm, &q.ObservedTerm, &q.ObservedFrom,
		&q.Reason, &q.Operator, &act, &lift, &q.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return DRQuarantine{}, nil
	}
	if err != nil {
		return DRQuarantine{}, err
	}
	if act.Valid {
		q.ActivatedAt = act.Time.UTC()
	}
	if lift.Valid {
		q.LiftedAt = lift.Time.UTC()
	}
	q.UpdatedAt = q.UpdatedAt.UTC()
	return q, nil
}

func upsertDRQuarantine(ctx context.Context, exec interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, table string, q DRQuarantine) error {
	if !slices.Contains(drQuarantineCauses, q.Cause) {
		return fmt.Errorf("invalid dr_quarantine cause %q", q.Cause)
	}
	if q.Active && q.Cause == DRQuarantineCauseNone {
		return errors.New("active dr_quarantine requires a non-empty cause")
	}
	_, err := exec.Exec(ctx, `INSERT INTO `+table+` (
			singleton, active, cause, promote_ref, local_term, observed_term, observed_from,
			reason, operator, activated_at, lifted_at, updated_at
		) VALUES (1, $1, $2, $3, $4, $5, $6, $7, $8,
			CASE WHEN $1 THEN now() ELSE NULL END, CASE WHEN $1 THEN NULL ELSE now() END, now())
		ON CONFLICT (singleton) DO UPDATE SET
			active = EXCLUDED.active, cause = EXCLUDED.cause, promote_ref = EXCLUDED.promote_ref,
			local_term = EXCLUDED.local_term, observed_term = EXCLUDED.observed_term, observed_from = EXCLUDED.observed_from,
			reason = EXCLUDED.reason, operator = EXCLUDED.operator,
			activated_at = CASE WHEN EXCLUDED.active THEN now() ELSE `+table+`.activated_at END,
			lifted_at = CASE WHEN EXCLUDED.active THEN NULL ELSE now() END, updated_at = now()`,
		q.Active, q.Cause, q.PromoteRef, q.LocalTerm, q.ObservedTerm, q.ObservedFrom, q.Reason, q.Operator)
	return err
}

func insertDREvent(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, table string, ev DREvent) (int64, error) {
	if !slices.Contains(drEventKinds, ev.Event) {
		return 0, fmt.Errorf("invalid dr event kind %q", ev.Event)
	}
	if !slices.Contains(drEventOutcomes, ev.Outcome) {
		return 0, fmt.Errorf("invalid dr event outcome %q", ev.Outcome)
	}
	detail, err := normalizeDREventDetail(ev.Detail)
	if err != nil {
		return 0, err
	}
	var seq int64
	err = q.QueryRow(ctx, `INSERT INTO `+table+` (kind, outcome, promote_ref, operator, detail)
		VALUES ($1, $2, $3, $4, $5::jsonb) RETURNING seq`,
		ev.Event, ev.Outcome, ev.PromoteRef, ev.Operator, detail).Scan(&seq)
	return seq, err
}

func scanDREventRow(r pgx.Row) (DREvent, error) {
	var ev DREvent
	var detail string
	if err := r.Scan(&ev.Seq, &ev.Event, &ev.Outcome, &ev.PromoteRef, &ev.Operator, &detail, &ev.CreatedAt); err != nil {
		return DREvent{}, err
	}
	if strings.TrimSpace(detail) == "" {
		ev.Detail = json.RawMessage(`{}`)
	} else {
		ev.Detail = json.RawMessage(detail)
	}
	ev.CreatedAt = ev.CreatedAt.UTC()
	return ev, nil
}

// GetHubDRQuarantine returns the singleton Hub DR quarantine state (touches hub_dr_quarantine only).
func (d *DB) GetHubDRQuarantine(ctx context.Context) (DRQuarantine, error) {
	if d.sets&HubSet == 0 {
		return DRQuarantine{}, errors.New("hub DR tables require a hub database")
	}
	q, err := scanDRQuarantineRow(d.pool.QueryRow(ctx, `SELECT active, cause, promote_ref, local_term, observed_term,
		observed_from, reason, operator, activated_at, lifted_at, updated_at FROM `+hubDRQuarantineTable+` WHERE singleton = 1`))
	if err != nil {
		return DRQuarantine{}, fmt.Errorf("read dr_quarantine: %w", err)
	}
	return q, nil
}

// GetManagerDRQuarantine returns the singleton Manager DR quarantine state (touches manager_dr_quarantine only).
func (d *DB) GetManagerDRQuarantine(ctx context.Context) (DRQuarantine, error) {
	if d.sets&ManagerSet == 0 {
		return DRQuarantine{}, errors.New("manager DR tables require a manager database")
	}
	q, err := scanDRQuarantineRow(d.pool.QueryRow(ctx, `SELECT active, cause, promote_ref, local_term, observed_term,
		observed_from, reason, operator, activated_at, lifted_at, updated_at FROM `+managerDRQuarantineTable+` WHERE singleton = 1`))
	if err != nil {
		return DRQuarantine{}, fmt.Errorf("read dr_quarantine: %w", err)
	}
	return q, nil
}

// GetDRQuarantine returns the singleton DR quarantine state for d's default side
// ("hub" for HubSet; "manager" for ManagerSet or AllSets; use GetDRQuarantineFor on AllSets).
func (d *DB) GetDRQuarantine(ctx context.Context) (DRQuarantine, error) {
	return d.GetDRQuarantineFor(ctx, d.defaultDRPart())
}

// GetDRQuarantineFor returns the singleton DR quarantine state for part ("hub" or "manager").
func (d *DB) GetDRQuarantineFor(ctx context.Context, part string) (DRQuarantine, error) {
	switch part {
	case "hub":
		return d.GetHubDRQuarantine(ctx)
	case "manager":
		return d.GetManagerDRQuarantine(ctx)
	default:
		return DRQuarantine{}, fmt.Errorf("invalid DR part %q", part)
	}
}

// SetHubDRQuarantine atomically upserts the singleton Hub DR quarantine state (touches hub_dr_quarantine only).
func (d *DB) SetHubDRQuarantine(ctx context.Context, q DRQuarantine) error {
	if d.sets&HubSet == 0 {
		return errors.New("hub DR tables require a hub database")
	}
	if err := upsertDRQuarantine(ctx, d.pool, hubDRQuarantineTable, q); err != nil {
		return fmt.Errorf("write dr_quarantine: %w", err)
	}
	return nil
}

// SetManagerDRQuarantine atomically upserts the singleton Manager DR quarantine state (touches manager_dr_quarantine only).
func (d *DB) SetManagerDRQuarantine(ctx context.Context, q DRQuarantine) error {
	if d.sets&ManagerSet == 0 {
		return errors.New("manager DR tables require a manager database")
	}
	if l := d.WriterLease(); l != nil {
		if err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
			if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
				return err
			}
			return upsertDRQuarantine(ctx, tx, managerDRQuarantineTable, q)
		}); err != nil {
			return fmt.Errorf("write dr_quarantine: %w", err)
		}
		return nil
	}
	if err := upsertDRQuarantine(ctx, d.pool, managerDRQuarantineTable, q); err != nil {
		return fmt.Errorf("write dr_quarantine: %w", err)
	}
	return nil
}

// SetDRQuarantine atomically upserts the singleton DR quarantine state for d's default side.
func (d *DB) SetDRQuarantine(ctx context.Context, q DRQuarantine) error {
	return d.SetDRQuarantineFor(ctx, d.defaultDRPart(), q)
}

// SetDRQuarantineFor atomically upserts the singleton DR quarantine state for part ("hub" or "manager").
// Manager writes enforce d.WriterLease() when a live manager lease is bound to d.
func (d *DB) SetDRQuarantineFor(ctx context.Context, part string, q DRQuarantine) error {
	switch part {
	case "hub":
		return d.SetHubDRQuarantine(ctx, q)
	case "manager":
		return d.SetManagerDRQuarantine(ctx, q)
	default:
		return fmt.Errorf("invalid DR part %q", part)
	}
}

// RecordHubDREvent appends one Hub DR audit event (touches hub_dr_events only).
func (d *DB) RecordHubDREvent(ctx context.Context, ev DREvent) (int64, error) {
	if d.sets&HubSet == 0 {
		return 0, errors.New("hub DR tables require a hub database")
	}
	seq, err := insertDREvent(ctx, d.pool, hubDREventsTable, ev)
	if err != nil {
		return 0, fmt.Errorf("record dr event: %w", err)
	}
	return seq, nil
}

// RecordManagerDREvent appends one Manager DR audit event (touches manager_dr_events only).
func (d *DB) RecordManagerDREvent(ctx context.Context, ev DREvent) (int64, error) {
	if d.sets&ManagerSet == 0 {
		return 0, errors.New("manager DR tables require a manager database")
	}
	if l := d.WriterLease(); l != nil {
		var seq int64
		if err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
			if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
				return err
			}
			var iErr error
			seq, iErr = insertDREvent(ctx, tx, managerDREventsTable, ev)
			return iErr
		}); err != nil {
			return 0, fmt.Errorf("record dr event: %w", err)
		}
		return seq, nil
	}
	seq, err := insertDREvent(ctx, d.pool, managerDREventsTable, ev)
	if err != nil {
		return 0, fmt.Errorf("record dr event: %w", err)
	}
	return seq, nil
}

// RecordDREvent appends one audit event to d's default side and returns its sequence number.
func (d *DB) RecordDREvent(ctx context.Context, ev DREvent) (int64, error) {
	return d.RecordDREventFor(ctx, d.defaultDRPart(), ev)
}

// RecordDREventFor appends one audit event for part ("hub" or "manager") and returns its sequence number.
// Manager writes enforce d.WriterLease() when a live manager lease is bound to d.
func (d *DB) RecordDREventFor(ctx context.Context, part string, ev DREvent) (int64, error) {
	switch part {
	case "hub":
		return d.RecordHubDREvent(ctx, ev)
	case "manager":
		return d.RecordManagerDREvent(ctx, ev)
	default:
		return 0, fmt.Errorf("invalid DR part %q", part)
	}
}

func (d *DB) listDREventsFrom(ctx context.Context, table, kind string, limit int) ([]DREvent, error) {
	if kind != "" && !slices.Contains(drEventKinds, kind) {
		return nil, fmt.Errorf("invalid dr event kind filter %q", kind)
	}
	limit = min(max(limit, 1), 500)
	rows, err := d.pool.Query(ctx, `SELECT seq, kind, outcome, promote_ref, operator, detail::text, created_at
		FROM `+table+` WHERE ($1 = '' OR kind = $1) ORDER BY seq DESC LIMIT $2`, kind, limit)
	if err != nil {
		return nil, fmt.Errorf("list dr events: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DREvent, error) { return scanDREventRow(r) })
}

// ListHubDREvents returns up to limit recent Hub DR audit events ordered newest-first (touches hub_dr_events only).
func (d *DB) ListHubDREvents(ctx context.Context, kind string, limit int) ([]DREvent, error) {
	if d.sets&HubSet == 0 {
		return nil, errors.New("hub DR tables require a hub database")
	}
	return d.listDREventsFrom(ctx, hubDREventsTable, kind, limit)
}

// ListManagerDREvents returns up to limit recent Manager DR audit events ordered newest-first (touches manager_dr_events only).
func (d *DB) ListManagerDREvents(ctx context.Context, kind string, limit int) ([]DREvent, error) {
	if d.sets&ManagerSet == 0 {
		return nil, errors.New("manager DR tables require a manager database")
	}
	return d.listDREventsFrom(ctx, managerDREventsTable, kind, limit)
}

// ListDREvents returns up to limit recent DR audit events ordered newest-first for d's default side.
func (d *DB) ListDREvents(ctx context.Context, kind string, limit int) ([]DREvent, error) {
	return d.ListDREventsFor(ctx, d.defaultDRPart(), kind, limit)
}

// ListDREventsFor returns up to limit recent DR audit events ordered newest-first for part.
func (d *DB) ListDREventsFor(ctx context.Context, part, kind string, limit int) ([]DREvent, error) {
	switch part {
	case "hub":
		return d.ListHubDREvents(ctx, kind, limit)
	case "manager":
		return d.ListManagerDREvents(ctx, kind, limit)
	default:
		return nil, fmt.Errorf("invalid DR part %q", part)
	}
}

func (d *DB) latestDREventFrom(ctx context.Context, table, kind, outcome string) (DREvent, bool, error) {
	if !slices.Contains(drEventKinds, kind) {
		return DREvent{}, false, fmt.Errorf("invalid dr event kind %q", kind)
	}
	if outcome != "" && !slices.Contains(drEventOutcomes, outcome) {
		return DREvent{}, false, fmt.Errorf("invalid dr event outcome %q", outcome)
	}
	ev, err := scanDREventRow(d.pool.QueryRow(ctx, `SELECT seq, kind, outcome, promote_ref, operator, detail::text, created_at
		FROM `+table+` WHERE kind = $1 AND ($2 = '' OR outcome = $2) ORDER BY seq DESC LIMIT 1`, kind, outcome))
	if errors.Is(err, pgx.ErrNoRows) {
		return DREvent{}, false, nil
	}
	if err != nil {
		return DREvent{}, false, fmt.Errorf("read latest dr event: %w", err)
	}
	return ev, true, nil
}

// LatestHubDREvent returns the newest Hub DR event matching kind and optional outcome (touches hub_dr_events only).
func (d *DB) LatestHubDREvent(ctx context.Context, kind, outcome string) (DREvent, bool, error) {
	if d.sets&HubSet == 0 {
		return DREvent{}, false, errors.New("hub DR tables require a hub database")
	}
	return d.latestDREventFrom(ctx, hubDREventsTable, kind, outcome)
}

// LatestManagerDREvent returns the newest Manager DR event matching kind and optional outcome (touches manager_dr_events only).
func (d *DB) LatestManagerDREvent(ctx context.Context, kind, outcome string) (DREvent, bool, error) {
	if d.sets&ManagerSet == 0 {
		return DREvent{}, false, errors.New("manager DR tables require a manager database")
	}
	return d.latestDREventFrom(ctx, managerDREventsTable, kind, outcome)
}

// LatestDREvent returns the newest DR event matching kind and optional outcome for d's default side.
func (d *DB) LatestDREvent(ctx context.Context, kind, outcome string) (DREvent, bool, error) {
	return d.LatestDREventFor(ctx, d.defaultDRPart(), kind, outcome)
}

// LatestDREventFor returns the newest DR event matching kind and optional outcome for part.
func (d *DB) LatestDREventFor(ctx context.Context, part, kind, outcome string) (DREvent, bool, error) {
	switch part {
	case "hub":
		return d.LatestHubDREvent(ctx, kind, outcome)
	case "manager":
		return d.LatestManagerDREvent(ctx, kind, outcome)
	default:
		return DREvent{}, false, fmt.Errorf("invalid DR part %q", part)
	}
}

// ListDRUncertainSideEffects lists rows from dr_uncertain_side_effects ordered by seq ASC.
func (d *DB) ListDRUncertainSideEffects(ctx context.Context, promoteRef, state string, limit int) ([]DRUncertainSideEffect, error) {
	if d.sets == HubSet {
		return nil, errors.New("dr_uncertain_side_effects requires a manager database")
	}
	if state != "" && !slices.Contains(drUncertainStates, state) {
		return nil, fmt.Errorf("invalid dr uncertain state filter %q", state)
	}
	limit = min(max(limit, 1), 2000)
	rows, err := d.pool.Query(ctx, `SELECT seq, promote_ref, source_table, row_key, item_kind, prior_state,
		state, summary, payload, note, created_at, resolved_at FROM dr_uncertain_side_effects
		WHERE ($1 = '' OR promote_ref = $1) AND ($2 = '' OR state = $2) ORDER BY seq ASC LIMIT $3`, promoteRef, state, limit)
	if err != nil {
		return nil, fmt.Errorf("list dr uncertain side effects: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (DRUncertainSideEffect, error) {
		var it DRUncertainSideEffect
		var resolved sql.NullTime
		err := r.Scan(&it.Seq, &it.PromoteRef, &it.SourceTable, &it.RowKey, &it.Category, &it.Prior,
			&it.Resolution, &it.Summary, &it.Payload, &it.Note, &it.CreatedAt, &resolved)
		if err != nil {
			return DRUncertainSideEffect{}, err
		}
		it.CreatedAt = it.CreatedAt.UTC()
		if resolved.Valid {
			it.ResolvedAt = resolved.Time.UTC()
		}
		return it, nil
	})
}

// ResolveDRUncertainSideEffect resolves an unresolved uncertain side effect once.
// Enforces d.WriterLease() when a live manager lease is bound to d.
func (d *DB) ResolveDRUncertainSideEffect(ctx context.Context, seq int64, resolution, note string) (bool, error) {
	if d.sets == HubSet {
		return false, errors.New("dr_uncertain_side_effects requires a manager database")
	}
	if !slices.Contains(drUncertainResolutions, resolution) {
		return false, fmt.Errorf("invalid dr uncertain resolution %q", resolution)
	}
	if l := d.WriterLease(); l != nil {
		var updated bool
		if err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
			if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE dr_uncertain_side_effects SET state = $2, note = $3, resolved_at = now()
				WHERE seq = $1 AND state = 'uncertain'`, seq, resolution, note)
			if err != nil {
				return err
			}
			updated = tag.RowsAffected() == 1
			return nil
		}); err != nil {
			return false, fmt.Errorf("resolve dr uncertain side effect %d: %w", seq, err)
		}
		return updated, nil
	}
	tag, err := d.pool.Exec(ctx, `UPDATE dr_uncertain_side_effects SET state = $2, note = $3, resolved_at = now()
		WHERE seq = $1 AND state = 'uncertain'`, seq, resolution, note)
	if err != nil {
		return false, fmt.Errorf("resolve dr uncertain side effect %d: %w", seq, err)
	}
	return tag.RowsAffected() == 1, nil
}

// CountUnresolvedDRUncertain counts rows in dr_uncertain_side_effects still in 'uncertain' state.
func (d *DB) CountUnresolvedDRUncertain(ctx context.Context, promoteRef string) (int64, error) {
	if d.sets == HubSet {
		return 0, errors.New("dr_uncertain_side_effects requires a manager database")
	}
	var n int64
	err := d.pool.QueryRow(ctx, `SELECT count(*) FROM dr_uncertain_side_effects
		WHERE state = 'uncertain' AND ($1 = '' OR promote_ref = $1)`, promoteRef).Scan(&n)
	return n, err
}

// ReadDRWatermarkTx reads a snapshot-consistent DRWatermark inside an existing REPEATABLE READ READ ONLY tx.
func ReadDRWatermarkTx(ctx context.Context, tx pgx.Tx, part string) (DRWatermark, error) {
	if part != "hub" && part != "manager" {
		return DRWatermark{}, fmt.Errorf("invalid DR watermark part %q", part)
	}
	wm := DRWatermark{Part: part, TableRows: map[string]int64{}}
	if err := tx.QueryRow(ctx, `SELECT pg_catalog.current_database()`).Scan(&wm.Database); err != nil {
		return DRWatermark{}, err
	}
	type tbl struct{ schema, name string }
	rows, err := tx.Query(ctx, `SELECT schemaname, tablename FROM pg_catalog.pg_tables
		WHERE left(schemaname, 3) <> 'pg_' AND schemaname <> 'information_schema' AND tablename <> 'schema_migrations'
		ORDER BY schemaname, tablename`)
	if err != nil {
		return DRWatermark{}, err
	}
	tables, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (tbl, error) {
		var t tbl
		return t, r.Scan(&t.schema, &t.name)
	})
	if err != nil {
		return DRWatermark{}, err
	}
	present := make(map[string]bool, len(tables))
	for _, t := range tables {
		var n int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{t.schema, t.name}.Sanitize()).Scan(&n); err != nil {
			return DRWatermark{}, err
		}
		key := t.name
		if t.schema != "public" {
			key = t.schema + "." + t.name
		} else {
			present[t.name] = true
		}
		wm.TableRows[key] = n
	}
	var hasMig bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('public.schema_migrations') IS NOT NULL`).Scan(&hasMig); err != nil {
		return DRWatermark{}, err
	}
	if hasMig {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&wm.SchemaCount); err != nil {
			return DRWatermark{}, err
		}
	}
	if wm.SchemaCount <= 0 || len(wm.TableRows) == 0 {
		return DRWatermark{}, fmt.Errorf("%s database %q is uninitialized (schema_migrations=%d, tables=%d)", part, wm.Database, wm.SchemaCount, len(wm.TableRows))
	}
	if part == "hub" && (!present["hub_settings"] || !present[hubDRQuarantineTable]) {
		return DRWatermark{}, fmt.Errorf("database %q is not a migrated hub database (missing hub_settings or %s)", wm.Database, hubDRQuarantineTable)
	}
	if part == "manager" && (!present["manager_writer_leases"] || !present[managerDRQuarantineTable]) {
		return DRWatermark{}, fmt.Errorf("database %q is not a migrated manager database (missing manager_writer_leases or %s)", wm.Database, managerDRQuarantineTable)
	}
	sumQuery := func(table, expr string) error {
		if !present[table] {
			return nil
		}
		var v int64
		if err := tx.QueryRow(ctx, expr).Scan(&v); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		wm.TailSeq += v
		return nil
	}
	if part == "hub" {
		if present["mesh_group"] {
			if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(term), 0) FROM mesh_group`).Scan(&wm.MeshTerm); err != nil {
				return DRWatermark{}, err
			}
		}
		if present["bus_identities"] {
			if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(bus_epoch), 0), COALESCE(MAX(writer_epoch), 0) FROM bus_identities`).
				Scan(&wm.MaxBusEpoch, &wm.MaxWriterEpoch); err != nil {
				return DRWatermark{}, err
			}
		}
		for _, pair := range [][2]string{
			{"hub_push_sent", `SELECT COALESCE(MAX(id), 0) FROM hub_push_sent`},
			{hubDREventsTable, `SELECT COALESCE(MAX(seq), 0) FROM ` + hubDREventsTable},
			{"hub_settings", `SELECT COALESCE((value->>'seq')::bigint, 0) FROM hub_settings WHERE key = 'hub.event_log' AND jsonb_typeof(value) = 'object' AND COALESCE(value->>'seq', '') ~ '^(0|[1-9][0-9]{0,17})$'`},
		} {
			if err := sumQuery(pair[0], pair[1]); err != nil {
				return DRWatermark{}, err
			}
		}
		return wm, nil
	}
	if present["manager_writer_leases"] {
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(epoch), 0) FROM manager_writer_leases`).Scan(&wm.LeaseEpoch); err != nil {
			return DRWatermark{}, err
		}
	}
	if present["sealing_key"] {
		if err := tx.QueryRow(ctx, `SELECT fingerprint FROM sealing_key`).Scan(&wm.SealingKey); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return DRWatermark{}, err
		}
	}
	for _, pair := range [][2]string{
		{"conversation_histories", `SELECT COALESCE(SUM(COALESCE(tail_seq, 0)), 0) FROM conversation_histories`},
		{"manager_outbox", `SELECT COALESCE(MAX(seq), 0) FROM manager_outbox`},
		{"sent_as_user", `SELECT COALESCE(MAX(COALESCE(settled_seq, id)), 0) FROM sent_as_user`},
		{managerDREventsTable, `SELECT COALESCE(MAX(seq), 0) FROM ` + managerDREventsTable},
	} {
		if err := sumQuery(pair[0], pair[1]); err != nil {
			return DRWatermark{}, err
		}
	}
	return wm, nil
}

// ReadDRWatermark opens a REPEATABLE READ READ ONLY snapshot transaction on d and reads its DRWatermark.
func (d *DB) ReadDRWatermark(ctx context.Context, part string) (DRWatermark, error) {
	var wm DRWatermark
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var rErr error
		wm, rErr = ReadDRWatermarkTx(ctx, tx, part)
		return rErr
	})
	return wm, err
}

// PromoteHubDBTx atomically fences the Hub DB on DR promotion: bumps mesh_group.term and
// bus_identities epochs by +DRPromoteEpochBump, rotates dr.instance_id, drops stale hub.event_log,
// marks in-flight sent_messages/client_ops/hub_push_sent unknown, activates quarantine, and logs an event.
func (d *DB) PromoteHubDBTx(ctx context.Context, promoteRef, selfHubID, operator, reason, newInstance string) (DRPromoteHubResult, error) {
	if d.sets&HubSet == 0 {
		return DRPromoteHubResult{}, errors.New("PromoteHubDBTx requires a hub database")
	}
	if promoteRef = strings.TrimSpace(promoteRef); promoteRef == "" {
		return DRPromoteHubResult{}, errors.New("promote_ref is required")
	}
	selfHubID = strings.TrimSpace(selfHubID)
	if strings.TrimSpace(reason) == "" {
		reason = DRQuarantineCausePromote
	}
	if strings.TrimSpace(newInstance) == "" {
		newInstance = leaseRandom()
	}

	res := DRPromoteHubResult{PromoteRef: promoteRef, Instance: newInstance}
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `UPDATE mesh_group SET term = term + $1, updated_at = now() RETURNING hub_id, term`, DRPromoteEpochBump)
		if err != nil {
			return err
		}
		type meshRow struct {
			hub  string
			term int64
		}
		bumped, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (meshRow, error) {
			var m meshRow
			return m, r.Scan(&m.hub, &m.term)
		})
		if err != nil {
			return err
		}
		if selfHubID == "" {
			var stored string
			if tx.QueryRow(ctx, `SELECT value #>> '{}' FROM hub_settings WHERE key = 'hub_id'`).Scan(&stored) == nil {
				selfHubID = strings.TrimSpace(stored)
			}
		}
		seenSelf := false
		for _, m := range bumped {
			res.MeshTerm = max(res.MeshTerm, m.term)
			if selfHubID != "" && m.hub == selfHubID {
				seenSelf = true
			}
		}
		if selfHubID != "" && !seenSelf {
			seedTerm := max(res.MeshTerm, DRPromoteEpochBump)
			var seeded int64
			if err := tx.QueryRow(ctx, `INSERT INTO mesh_group (hub_id, center, term, updated_at) VALUES ($1, $1, $2, now())
				ON CONFLICT (hub_id) DO UPDATE SET term = GREATEST(mesh_group.term + $3, $2), updated_at = now() RETURNING term`,
				selfHubID, seedTerm, DRPromoteEpochBump).Scan(&seeded); err != nil {
				return err
			}
			res.MeshTerm = max(res.MeshTerm, seeded)
		}

		if err := tx.QueryRow(ctx, `WITH b AS (
				UPDATE bus_identities SET bus_epoch = bus_epoch + $1, writer_epoch = writer_epoch + $1
				RETURNING bus_epoch, writer_epoch
			) SELECT count(*), COALESCE(MAX(bus_epoch), 0), COALESCE(MAX(writer_epoch), 0) FROM b`,
			DRPromoteEpochBump).Scan(&res.BusIdentitiesBumped, &res.MaxBusEpoch, &res.MaxWriterEpoch); err != nil {
			return err
		}

		// Follow global settings -> hub_settings lock order (settings.go:syncOlderHub).
		var hasSharedSettings bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.settings') IS NOT NULL`).Scan(&hasSharedSettings); err != nil {
			return err
		}
		if hasSharedSettings {
			if _, err := tx.Exec(ctx, `DELETE FROM settings WHERE key = 'hub.event_log'`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO hub_settings (key, value, updated_at) VALUES ($1, to_jsonb($2::text), now())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, DRInstanceSettingKey, newInstance); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM hub_settings WHERE key = 'hub.event_log'`); err != nil {
			return err
		}

		var hasUncertain bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass('public.dr_uncertain_side_effects') IS NOT NULL`).Scan(&hasUncertain); err != nil {
			return err
		}
		if hasUncertain {
			if err := tx.QueryRow(ctx, `WITH marked AS (
					UPDATE sent_messages SET state = $2 WHERE state = $3 RETURNING client_msg_id, machine_id, session_id
				), ins AS (
					INSERT INTO dr_uncertain_side_effects (promote_ref, source_table, row_key, item_kind, prior_state, state, summary)
					SELECT $1, 'sent_messages', m.client_msg_id, $4, 'sending', 'uncertain',
						'sent_messages ' || m.machine_id || '/' || m.session_id || ' (' || m.client_msg_id || ')' FROM marked m
					ON CONFLICT (promote_ref, source_table, row_key) DO NOTHING
				) SELECT count(*) FROM marked`,
				promoteRef, SendStateUnknown, SendStateSending, DRUncertainKindSentMessage).Scan(&res.SentMessagesMarked); err != nil {
				return err
			}
		} else {
			tag, err := tx.Exec(ctx, `UPDATE sent_messages SET state = $1 WHERE state = $2`, SendStateUnknown, SendStateSending)
			if err != nil {
				return err
			}
			res.SentMessagesMarked = tag.RowsAffected()
		}

		tag, err := tx.Exec(ctx, `UPDATE client_ops SET state = 'unknown', recovered_at = NULL, updated_at = now()
			WHERE state = 'pending' OR (state = 'unknown' AND recovered_at IS NOT NULL)`)
		if err != nil {
			return err
		}
		res.ClientOpsMarked = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `UPDATE hub_push_sent SET outcome = 'unknown',
			last_error = CASE WHEN last_error = '' THEN 'dr_promote' ELSE last_error END WHERE outcome = 'pending'`)
		if err != nil {
			return err
		}
		res.HubPushesMarked = tag.RowsAffected()

		if err := upsertDRQuarantine(ctx, tx, hubDRQuarantineTable, DRQuarantine{
			Active: true, Cause: DRQuarantineCausePromote, PromoteRef: promoteRef,
			LocalTerm: res.MeshTerm, Reason: reason, Operator: operator,
		}); err != nil {
			return err
		}
		detail, err := json.Marshal(res)
		if err != nil {
			return err
		}
		res.EventSeq, err = insertDREvent(ctx, tx, hubDREventsTable, DREvent{
			Event: DREventKindPromote, Outcome: DREventOutcomeActive, PromoteRef: promoteRef, Operator: operator, Detail: detail,
		})
		return err
	})
	return res, err
}

// PromoteManagerDBTx atomically fences the Manager DB on DR promotion while obeying the global
// settings -> manager_writer_leases lock ordering, moving manager_outbox into dr_uncertain_side_effects,
// marking in-flight approvals/sends/schedules uncertain, disarming assistant.tasks, and activating quarantine.
func (d *DB) PromoteManagerDBTx(ctx context.Context, promoteRef, operator, reason string, promoteAt time.Time) (DRPromoteManagerResult, error) {
	if d.sets&ManagerSet == 0 {
		return DRPromoteManagerResult{}, errors.New("PromoteManagerDBTx requires a manager database")
	}
	if promoteRef = strings.TrimSpace(promoteRef); promoteRef == "" {
		return DRPromoteManagerResult{}, errors.New("promote_ref is required")
	}
	if strings.TrimSpace(reason) == "" {
		reason = DRQuarantineCausePromote
	}
	if promoteAt.IsZero() {
		promoteAt = time.Now().UTC()
	} else {
		promoteAt = promoteAt.UTC()
	}

	res := DRPromoteManagerResult{PromoteRef: promoteRef}
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		// Global lock order: settings['assistant.writer_lease'] -> manager_writer_leases -> settings['assistant.tasks'].
		// Normal manager writes acquire manager_writer_leases (FOR KEY SHARE) before settings[key], so locking
		// manager_writer_leases BEFORE assistant.tasks prevents 40P01 deadlocks.
		var legacyEpoch, curEpoch int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(CASE WHEN jsonb_typeof(value) = 'object' AND COALESCE(value->>'epoch', '') ~ '^[1-9][0-9]{0,17}$'
			THEN (value->>'epoch')::bigint END, 0) FROM settings WHERE key = $1 FOR UPDATE`, ManagerWriterLeaseKey).Scan(&legacyEpoch); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT epoch FROM `+managerWriterLeasesTable+` WHERE lease_key = $1 FOR UPDATE`, ManagerWriterLeaseKey).Scan(&curEpoch); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		fenceHolder, fenceToken := "dr-promote:"+promoteRef, leaseRandom()
		var acquiredAt time.Time
		if err := tx.QueryRow(ctx, `INSERT INTO `+managerWriterLeasesTable+`
			(lease_key, epoch, holder, token, acquired_at, expires_at, released, updated_at)
			VALUES ($1, $2, $3, $4, clock_timestamp(), clock_timestamp(), true, now())
			ON CONFLICT (lease_key) DO UPDATE SET epoch = GREATEST(`+managerWriterLeasesTable+`.epoch, EXCLUDED.epoch),
				holder = EXCLUDED.holder, token = EXCLUDED.token, acquired_at = clock_timestamp(),
				expires_at = clock_timestamp(), released = true,
				handover_to = '', takeback_token = '', handover_until = NULL, probation = false,
				updated_at = now()
			RETURNING epoch, acquired_at`,
			ManagerWriterLeaseKey, max(legacyEpoch, curEpoch)+DRPromoteEpochBump, fenceHolder, fenceToken,
		).Scan(&res.LeaseEpoch, &acquiredAt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, jsonb_build_object(
			'epoch', $2::bigint, 'holder', $3::text, 'token', $4::text,
			'acquired_at', to_jsonb($5::timestamptz), 'expires_at', to_jsonb($5::timestamptz),
			'released', true, 'mirror', true), now())
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`,
			ManagerWriterLeaseKey, res.LeaseEpoch, fenceHolder, fenceToken, acquiredAt); err != nil {
			return err
		}

		var err error
		if res.TasksDisarmed, err = disarmAssistantTasksTx(ctx, tx, promoteAt); err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `WITH moved AS (DELETE FROM manager_outbox RETURNING id, kind, body, created_at)
			INSERT INTO dr_uncertain_side_effects (promote_ref, source_table, row_key, item_kind, prior_state, state, summary, payload, created_at)
			SELECT $1, 'manager_outbox', m.id, CASE WHEN m.kind = 'push' THEN $2 ELSE $3 END, 'queued', 'uncertain',
				'manager_outbox ' || m.kind || ' ' || m.id, m.body, m.created_at FROM moved m
			ON CONFLICT (promote_ref, source_table, row_key) DO NOTHING`,
			promoteRef, DRUncertainKindOutboxPush, DRUncertainKindOutboxBroadcast)
		if err != nil {
			return err
		}
		res.OutboxMoved = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `WITH inflight AS (
				SELECT interaction_id, state AS prior_state, family, tool_name, envelope
				FROM prepared_approvals WHERE state IN ('composing', 'pending', 'executing') FOR UPDATE
			), marked AS (
				UPDATE prepared_approvals p SET state = $2, updated_at = clock_timestamp()
				FROM inflight i WHERE p.interaction_id = i.interaction_id
				RETURNING i.interaction_id, i.prior_state, i.family, i.tool_name, i.envelope
			) INSERT INTO dr_uncertain_side_effects (promote_ref, source_table, row_key, item_kind, prior_state, state, summary, payload)
			SELECT $1, 'prepared_approvals', m.interaction_id, $3, m.prior_state, 'uncertain',
				m.family || ':' || m.tool_name || ' (' || m.interaction_id || ')', convert_to(m.envelope::text, 'UTF8') FROM marked m
			ON CONFLICT (promote_ref, source_table, row_key) DO NOTHING`,
			promoteRef, PreparedApprovalUncertain, DRUncertainKindPreparedApproval)
		if err != nil {
			return err
		}
		res.ApprovalsMarked = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `WITH marked AS (
				UPDATE sent_messages SET state = $2 WHERE state = $3 RETURNING client_msg_id, machine_id, session_id
			) INSERT INTO dr_uncertain_side_effects (promote_ref, source_table, row_key, item_kind, prior_state, state, summary)
			SELECT $1, 'sent_messages', m.client_msg_id, $4, 'sending', 'uncertain',
				'sent_messages ' || m.machine_id || '/' || m.session_id || ' (' || m.client_msg_id || ')' FROM marked m
			ON CONFLICT (promote_ref, source_table, row_key) DO NOTHING`,
			promoteRef, SendStateUnknown, SendStateSending, DRUncertainKindSentMessage)
		if err != nil {
			return err
		}
		res.SentMessagesMarked = tag.RowsAffected()

		tag, err = tx.Exec(ctx, `WITH marked AS (
				UPDATE sent_as_user SET let_through = let_through || jsonb_build_object('outcome', 'outcome_unknown'),
					settled_seq = CASE WHEN settled_seq IS NULL THEN nextval(pg_get_serial_sequence('sent_as_user', 'id')) ELSE settled_seq END
				WHERE let_through->>'outcome' = 'pending' RETURNING id, connector, action, summary
			) INSERT INTO dr_uncertain_side_effects (promote_ref, source_table, row_key, item_kind, prior_state, state, summary)
			SELECT $1, 'sent_as_user', m.id::text, $2, 'pending', 'uncertain',
				CASE WHEN m.summary <> '' THEN m.connector || '.' || m.action || ': ' || m.summary ELSE m.connector || '.' || m.action END FROM marked m
			ON CONFLICT (promote_ref, source_table, row_key) DO NOTHING`, promoteRef, DRUncertainKindSentAsUser)
		if err != nil {
			return err
		}
		res.SentAsUserMarked = tag.RowsAffected()

		if _, err := tx.Exec(ctx, `WITH leased AS (
				SELECT extension, contribution, run_id FROM extension_schedules
				WHERE lease_token <> '' OR lease_until IS NOT NULL OR run_id <> '' FOR UPDATE
			) INSERT INTO dr_uncertain_side_effects (promote_ref, source_table, row_key, item_kind, prior_state, state, summary)
			SELECT $1, 'extension_schedules', l.extension || '/' || l.contribution, $2, 'leased', 'uncertain',
				'extension_schedule ' || l.extension || '/' || l.contribution || CASE WHEN l.run_id <> '' THEN ' run=' || l.run_id ELSE '' END
			FROM leased l ON CONFLICT (promote_ref, source_table, row_key) DO NOTHING`, promoteRef, DRUncertainKindSchedule); err != nil {
			return err
		}
		tag, err = tx.Exec(ctx, `UPDATE extension_schedules SET lease_token = '', lease_until = NULL, started_at = NULL,
			run_id = '', run_due = NULL, attempt = 0, paused_at = COALESCE(paused_at, $1), next_due = NULL, updated_at = now()
			WHERE lease_token <> '' OR lease_until IS NOT NULL OR run_id <> '' OR paused_at IS NULL OR next_due IS NOT NULL`, promoteAt)
		if err != nil {
			return err
		}
		res.SchedulesDisarmed = tag.RowsAffected()

		if err := tx.QueryRow(ctx, `SELECT count(*) FROM dr_uncertain_side_effects WHERE state = 'uncertain'`).Scan(&res.UnresolvedUncertain); err != nil {
			return err
		}
		if err := upsertDRQuarantine(ctx, tx, managerDRQuarantineTable, DRQuarantine{
			Active: true, Cause: DRQuarantineCausePromote, PromoteRef: promoteRef, Reason: reason, Operator: operator,
		}); err != nil {
			return err
		}
		detail, err := json.Marshal(res)
		if err != nil {
			return err
		}
		res.EventSeq, err = insertDREvent(ctx, tx, managerDREventsTable, DREvent{
			Event: DREventKindPromote, Outcome: DREventOutcomeActive, PromoteRef: promoteRef, Operator: operator, Detail: detail,
		})
		return err
	})
	return res, err
}

func parseTaskTimestamp(raw json.RawMessage) (time.Time, bool) {
	if len(raw) == 0 {
		return time.Time{}, false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil || strings.TrimSpace(s) == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func disarmAssistantTasksTx(ctx context.Context, tx pgx.Tx, promoteAt time.Time) (int64, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT value FROM settings WHERE key = 'assistant.tasks' FOR UPDATE`).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return 0, fmt.Errorf("decode assistant.tasks: %w", err)
	}
	stampJSON, err := json.Marshal(promoteAt.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	const minTaskIntervalMinutes = 5
	var disarmed int64
	for i := range items {
		var enabled bool
		if rawEnabled, ok := items[i]["enabled"]; ok {
			_ = json.Unmarshal(rawEnabled, &enabled)
		}
		if !enabled {
			continue
		}
		var repeat string
		if rawRepeat, ok := items[i]["repeat"]; ok {
			_ = json.Unmarshal(rawRepeat, &repeat)
		}
		switch r := strings.TrimSpace(strings.ToLower(repeat)); r {
		case "", "once":
			items[i]["enabled"] = json.RawMessage(`false`)
			items[i]["disabled_at"] = stampJSON
			disarmed++
		case "interval":
			every := minTaskIntervalMinutes
			if rawEvery, ok := items[i]["every_minutes"]; ok {
				var v int
				if json.Unmarshal(rawEvery, &v) == nil && v >= minTaskIntervalMinutes {
					every = v
				}
			}
			changed := false
			if at, hasAt := parseTaskTimestamp(items[i]["at"]); !hasAt || !at.After(promoteAt) {
				nextAtJSON, mErr := json.Marshal(promoteAt.Add(time.Duration(every) * time.Minute).UTC().Format(time.RFC3339))
				if mErr != nil {
					return 0, mErr
				}
				items[i]["at"] = nextAtJSON
				changed = true
			}
			if armedAt, hasArmed := parseTaskTimestamp(items[i]["armed_at"]); !hasArmed || armedAt.Before(promoteAt) {
				items[i]["armed_at"] = stampJSON
				changed = true
			}
			if changed {
				disarmed++
			}
		default:
			if armedAt, hasArmed := parseTaskTimestamp(items[i]["armed_at"]); !hasArmed || armedAt.Before(promoteAt) {
				items[i]["armed_at"] = stampJSON
				disarmed++
			}
		}
	}
	if disarmed == 0 {
		return 0, nil
	}
	updated, err := json.Marshal(items)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `UPDATE settings SET value = $1::jsonb, updated_at = now() WHERE key = 'assistant.tasks'`, updated)
	return disarmed, err
}
