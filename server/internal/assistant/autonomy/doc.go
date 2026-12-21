// Package autonomy implements the opt-in "autonomous" orchestration tier's trusted internal
// session-chain evaluator, cardless adjudication gates (internal core, outward messaging/mail,
// extensions, and non-secret device/phone writes), four-layer security isolation (anti-self-escalation,
// untrusted-source/external-data-turn tainting, redacted durable structured audit log, and exact
// reversible rollback with dirty-write and duplicate-rollback protection), and HTTP endpoints.
//
//persona:layer application
package autonomy

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/autonomy/taint"
)

const (
	// AuditStorageKey is the manager settings key storing structured autonomous audit records.
	AuditStorageKey = "assistant.autonomous_audit_v1"

	// MaxAuditEntries bounds persisted autonomous audit history (newest-first).
	MaxAuditEntries = 500
	// DefaultAuditLimit is the default page size for GET /api/v1/assistant/autonomy/audit.
	DefaultAuditLimit = 50
	// MaxAuditLimit caps the limit query parameter on GET /api/v1/assistant/autonomy/audit.
	MaxAuditLimit = 200

	// AutonomousReason tags assistant-resolved interactions decided under the autonomous tier.
	AutonomousReason = "autonomous"

	// ExternalDataTurnTTL bounds in-memory external-data-turn taint marks when a TurnEnded event is missed.
	ExternalDataTurnTTL = taint.ExternalDataTurnTTL
)

var (
	// ErrAuditNotFound reports that the requested autonomous audit entry does not exist.
	ErrAuditNotFound = errors.New("autonomous audit entry not found")
	// ErrNotReversible reports that the audited action does not support one-click rollback.
	ErrNotReversible = errors.New("autonomous audit entry is not reversible")
	// ErrAlreadyRolledBack reports that an audited action has already been rolled back.
	ErrAlreadyRolledBack = errors.New("autonomous audit entry was already rolled back")
	// ErrRollbackConflict reports that current state changed after the audited action or a rollback is in flight.
	ErrRollbackConflict = errors.New("autonomous rollback conflict: target changed since the audited action")
	// ErrRollbackEscalationForbidden blocks any rollback that would re-escalate orchestration_policy to autonomous.
	ErrRollbackEscalationForbidden = errors.New("rollback cannot escalate assistant.orchestration_policy to autonomous")
	// ErrRollbackUnavailable reports that durable storage or rollback handlers are unavailable.
	ErrRollbackUnavailable = errors.New("autonomous audit storage or rollback handler is unavailable")
)

// SettingStore is the minimal durable KV surface used to persist autonomous audit records.
type SettingStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}
