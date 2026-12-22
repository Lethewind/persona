package assistantwire

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Entity Graph routes and Execution Pool / Link bus RPCs (docs/assistant/execution-pools.md):
// Peer ResourceEntity nodes and arbitrary EntityLinks live in Core, allowing Sessions, Resources, and extension-owned
// entities to link freely while staying decoupled from higher-level project/kanban semantics.

const (
	CapabilityExecutionPools       = proto.FeatureExecutionPools
	CapabilityEntityLinks          = proto.FeatureEntityLinks
	CapabilityExecutionPoolReserve = "execution_pool_reserve"

	// MethodExecutionPoolResolve resolves a pool request on behalf of POST /api/v1/sessions {pool}.
	MethodExecutionPoolResolve = "execution.pool_resolve"
	// MethodExecutionPoolReserve resolves a pool request and atomically reserves a concurrency slot when capped.
	MethodExecutionPoolReserve = "execution.pool_reserve"
	// MethodExecutionPoolRelease releases a concurrency slot previously reserved by MethodExecutionPoolReserve.
	MethodExecutionPoolRelease = "execution.pool_release"
	// MethodEntitySessionLinks attaches initial links requested by POST /api/v1/sessions {links}.
	MethodEntitySessionLinks = "entities.session_links"
)

// ExecutionPoolReservationID is an opaque handle for an in-flight execution-pool concurrency reservation.
type ExecutionPoolReservationID string

// ExecutionPoolResolveParams is the bus request for MethodExecutionPoolResolve and MethodExecutionPoolReserve.
type ExecutionPoolResolveParams struct {
	Request proto.ExecutionPoolResolveRequest `json:"request"`
	Lang    string                            `json:"lang,omitempty"`
}

// ExecutionPoolReserveResult is the bus response for MethodExecutionPoolReserve.
type ExecutionPoolReserveResult struct {
	Result        proto.ExecutionPoolResolveResult `json:"result"`
	ReservationID ExecutionPoolReservationID       `json:"reservation_id,omitempty"`
}

// ExecutionPoolReleaseParams is the bus request for MethodExecutionPoolRelease.
type ExecutionPoolReleaseParams struct {
	ReservationID ExecutionPoolReservationID `json:"reservation_id"`
	// MachineID and SessionID name the session the reservation started, when it started one: the pool then counts
	// that session as its own and no other pool counts it. Older hubs send neither and older managers ignore them.
	MachineID wireids.MachineID `json:"machine_id,omitempty"`
	SessionID wireids.SessionID `json:"session_id,omitempty"`
}

// ExecutionPoolReleaseResult is the bus response for MethodExecutionPoolRelease.
type ExecutionPoolReleaseResult struct {
	Released bool `json:"released"`
}

// EntitySessionLinksParams is the bus request for MethodEntitySessionLinks.
type EntitySessionLinksParams struct {
	Session proto.EntityRef         `json:"session"`
	Links   []proto.EntityLinkInput `json:"links"`
}

var entityRoutes = []string{
	"GET /api/v1/entities/resources",
	"PUT /api/v1/entities/resources/{id}",
	"DELETE /api/v1/entities/resources/{id}",
	"GET /api/v1/entities/links",
	"PUT /api/v1/entities/links/{id}",
	"DELETE /api/v1/entities/links/{id}",
}

func init() { Routes = append(Routes, entityRoutes...) }
