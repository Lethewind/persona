package federation

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// record is the immutable mesh topology record one hub publishes. It is the
// same wire shape as the root hub's hubRecord; the exported Record alias lets
// the root share the type while the domain ratchet sees no new exported
// defined record. Cfg is opaque to federation: the root stores its
// MachineConfig value (local records directly, remote records decoded through
// the injected MachineCfgDecoder) and only JSON-marshals it at the handover
// boundary, so unknown fields are filtered and zero fields normalized.
type record struct {
	HubID                  string                        `json:"hub_id"`
	Name                   string                        `json:"name"`
	Version                string                        `json:"version,omitempty"`
	Epoch                  int64                         `json:"epoch"`
	Rev                    int64                         `json:"rev"`
	TLSPort                int                           `json:"tls_port,omitempty"`
	FP                     string                        `json:"fp,omitempty"`
	FPNext                 string                        `json:"fp_next,omitempty"`
	Endpoints              []string                      `json:"endpoints,omitempty"`
	PlainEndpoints         []string                      `json:"plain_endpoints,omitempty"`
	Neighbors              []neighbor                    `json:"neighbors,omitempty"`
	Center                 string                        `json:"center,omitempty"`
	Term                   int64                         `json:"term,omitempty"`
	Instance               string                        `json:"instance,omitempty"`
	CenterInstance         string                        `json:"center_instance,omitempty"`
	Machines               []recMachine                  `json:"machines,omitempty"`
	AppOrigins             []string                      `json:"app_origins,omitempty"`
	ShareOrigins           []string                      `json:"share_origins,omitempty"`
	SharingOrigin          string                        `json:"sharing_origin,omitempty"`
	SharingDedicated       bool                          `json:"sharing_dedicated,omitempty"`
	ArtifactsOrigin        string                        `json:"artifacts_origin,omitempty"`
	ArtifactsAliasOrigins  []string                      `json:"artifacts_alias_origins,omitempty"`
	ArtifactsAllowIndexing bool                          `json:"artifacts_allow_indexing,omitempty"`
	SignIn                 *signInIdentity               `json:"sign_in,omitempty"`
	RevokedSync            bool                          `json:"revoked_sync,omitempty"`
	RevokedMachines        []wireids.MachineID           `json:"revoked_machines,omitempty"`
	RevokedNodeUIDs        []devicewire.NodeUID          `json:"revoked_node_uids,omitempty"`
	RevokedEntries         []devicewire.RevokedNodeEntry `json:"revoked_entries,omitempty"`
}

// Record is the exported alias used across the hub/federation seam.
type Record = record

// neighbor is one live link in a published record.
type neighbor struct {
	HubID string `json:"hub_id"`
	RTTMS int    `json:"rtt_ms,omitempty"`
}

// Neighbor is the exported alias.
type Neighbor = neighbor

// recMachine is one computer reachable through a hub's record.
type recMachine struct {
	ID    string `json:"id"`
	Cfg   any    `json:"cfg"`
	Kind  string `json:"kind"`
	Avail bool   `json:"avail,omitempty"`
	RTTMS int    `json:"rtt_ms,omitempty"`
}

// RecMachine is the exported alias.
type RecMachine = recMachine

// Newer reports whether r's (epoch, rev) replaces than's. A nil than is always
// older, matching the root hubRecord.newer semantics.
func (r *record) Newer(than *record) bool {
	if than == nil {
		return true
	}
	if r.Epoch != than.Epoch {
		return r.Epoch > than.Epoch
	}
	return r.Rev > than.Rev
}

// group is the center/term election value crossing the boundary.
type group struct {
	Center string `json:"center"`
	Term   int64  `json:"term"`
}

// Group is the exported alias.
type Group = group

// principal is the identity the peer HTTP admission derives from a token.
type principal struct {
	ID       string
	Name     string
	Role     string
	Kind     string
	PairHash string
	Machine  string
}

// Principal is the exported alias.
type Principal = principal

// mesh is a pure pointer view over the root Hub's meshState fields. Every
// shared field is a pointer to the exact root field, so root and federation
// read/write one and the same memory under the single mesh.mu boundary. There
// are no value copies and no refresh step: reassigned map headers/channels/
// scalars stay visible because the pointer targets the meshState field itself.
type mesh struct {
	Mu      *sync.Mutex
	GroupMu *sync.Mutex

	Running *bool
	Ctx     *context.Context
	Epoch   *int64

	CommittedPeers *map[string]string
	PeerReadRetry  *map[string]struct{}
	LinkSerial     *uint64
	Links          *map[string]*Link
	Records        *map[string]*Record
	SeenAt         *map[string]time.Time
	Peers          *map[string]db.Peer
	Dialers        *map[string]*Dialer
	SeenWake       *chan struct{}
	SeenPending    *map[string]db.Peer
	Dirty          *bool
	PendingLocal   *Group
	DialErr        *map[string]DialState
	Ping           *[2]time.Duration
	Proxied        *map[*context.CancelFunc]struct{}
}

// Mesh is the exported alias.
type Mesh = mesh

// View is the read-only routing picture the peer core needs. Root adapts its
// concrete *meshView to this interface so the private type never crosses.
type View interface {
	Reachable(id string) bool
	Next(id string) string
}

// endpointInfo is the scheme/URL projection of a hub endpoint.
type endpointInfo struct {
	Scheme string
	URL    string
}

// EndpointInfo is the exported alias.
type EndpointInfo = endpointInfo
