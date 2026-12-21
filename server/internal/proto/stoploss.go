package proto

import (
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// MethodStopLossSync synchronizes authoritative stop-loss directives to a node over ControlLane.
	MethodStopLossSync = nodeproto.MethodStopLossSync
	// EventStopLossSync pushes stop-loss directive updates to a node over ControlLane.
	EventStopLossSync = nodeproto.EventStopLossSync
	// CodeStopLossBlocked is the machine-readable refusal code when a stop-loss directive blocks work.
	CodeStopLossBlocked = "stoploss_blocked"
)

type (
	// StopLossDirectiveID uniquely identifies a persisted stop-loss directive.
	StopLossDirectiveID string
	// StopLossScope names the blast-radius dimension targeted by a stop-loss directive.
	StopLossScope string
	// StopLossAction names whether a directive drains new work or cancels active work.
	StopLossAction string
	// StopLossState names the persisted lifecycle state of a stop-loss directive.
	StopLossState string
)

const (
	StopLossScopeWorkflow  StopLossScope = "workflow"
	StopLossScopeDirection StopLossScope = "direction"
	StopLossScopeLauncher  StopLossScope = "launcher"
	StopLossScopeModel     StopLossScope = "model"
	StopLossScopeMachine   StopLossScope = "machine"

	StopLossActionDrain  StopLossAction = "drain"
	StopLossActionCancel StopLossAction = "cancel"

	StopLossStateActive  StopLossState = "active"
	StopLossStateCleared StopLossState = "cleared"
	StopLossStateExpired StopLossState = "expired"
)

// StopLossDirective is one durable propagating drain/cancel stop-loss directive on the wire.
type StopLossDirective struct {
	ID        StopLossDirectiveID `json:"id"`
	Scope     StopLossScope       `json:"scope"`
	Target    string              `json:"target"`
	Action    StopLossAction      `json:"action"`
	State     StopLossState       `json:"state"`
	Reason    string              `json:"reason,omitempty"`
	CreatedBy string              `json:"created_by,omitempty"`
	ClearedBy string              `json:"cleared_by,omitempty"`
	Revision  int64               `json:"revision"`
	CreatedAt time.Time           `json:"created_at,omitzero"`
	UpdatedAt time.Time           `json:"updated_at,omitzero"`
	ExpiresAt time.Time           `json:"expires_at,omitzero"`
	ClearedAt time.Time           `json:"cleared_at,omitzero"`
}

// StopLossSnapshot is the authoritative monotonic snapshot of active stop-loss directives.
type StopLossSnapshot struct {
	Revision   int64               `json:"revision"`
	MachineID  wireids.MachineID   `json:"machine_id,omitempty"`
	Directives []StopLossDirective `json:"directives,omitempty"`
	SyncedAt   time.Time           `json:"synced_at,omitzero"`
}

// StopLossSyncParams is the ControlLane payload for MethodStopLossSync and EventStopLossSync.
type StopLossSyncParams struct {
	Snapshot StopLossSnapshot `json:"snapshot"`
}

// StopLossSyncResult is the reply payload for MethodStopLossSync.
type StopLossSyncResult struct {
	AppliedRevision int64               `json:"applied_revision"`
	Interrupted     int                 `json:"interrupted,omitempty"`
	InterruptedIDs  []wireids.SessionID `json:"interrupted_ids,omitempty"`
}
