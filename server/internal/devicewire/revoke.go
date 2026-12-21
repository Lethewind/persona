package devicewire

import (
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// NodeUID is a node's stable hardware/installation identifier (NodeInfo.MachineUID), typed so
// revocation blacklists and wire payloads never carry bare string IDs.
type NodeUID string

// String returns the UID as it is on the wire.
func (v NodeUID) String() string { return string(v) }

// MethodRevokeMachine is the Hub -> Manager bus RPC that immediately disconnects and fences a revoked machine.
const MethodRevokeMachine = "devices.revoke_machine"

// MethodRevokeAlias is the Manager -> Hub bus RPC reporting that a revoked NodeUID attempted to connect under a new MachineID alias.
const MethodRevokeAlias = "devices.revoke_alias"

// RevokeMachineMethod is the typed bus method descriptor for immediate machine revocation.
var RevokeMachineMethod = buswire.Method[RevokeMachineRequest, RevokeMachineReply]{Name: MethodRevokeMachine}

// RevokeAliasMethod is the typed bus method descriptor for reporting a revoked NodeUID appearing under a new MachineID.
var RevokeAliasMethod = buswire.Method[RevokeAliasRequest, buswire.None]{Name: MethodRevokeAlias}

// RevokeAliasRequest tells the Hub that a machine with a revoked NodeUID attempted to handshake under MachineID.
type RevokeAliasRequest struct {
	MachineID  wireids.MachineID `json:"machine_id"`
	MachineUID NodeUID           `json:"machine_uid"`
}

// RevokedNodeEntry carries one structured revoked machine pair (plus any known co-UID aliases) in Center mesh records.
type RevokedNodeEntry struct {
	MachineID  wireids.MachineID   `json:"machine_id"`
	MachineUID NodeUID             `json:"machine_uid,omitempty"`
	Aliases    []wireids.MachineID `json:"aliases,omitempty"`
}

// RevokeMachineRequest tells a manager to immediately disconnect a compromised machine,
// abort any in-flight node_resume_v1 retry loop, close links/tunnels, and reject reconnects.
type RevokeMachineRequest struct {
	MachineID  wireids.MachineID `json:"machine_id"`
	MachineUID NodeUID           `json:"machine_uid,omitempty"`
	Reason     string            `json:"reason,omitempty"`
}

// RevokeMachineReply reports the immediate local enforcement performed by a manager.
type RevokeMachineReply struct {
	Disconnected bool `json:"disconnected"`
	LinksClosed  int  `json:"links_closed,omitempty"`
}

// MachineRevocationRecord is one persisted or in-memory compromised-node revocation entry.
type MachineRevocationRecord struct {
	MachineID  wireids.MachineID `json:"machine_id"`
	MachineUID NodeUID           `json:"machine_uid,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	RevokedBy  string            `json:"revoked_by,omitempty"`
	RevokedAt  time.Time         `json:"revoked_at"`
}

// MachineRevokeResult summarizes a one-click compromised-node revocation.
type MachineRevokeResult struct {
	Record             MachineRevocationRecord `json:"revocation"`
	CredentialsRevoked int                     `json:"credentials_revoked"`
	ConnectorRevoked   bool                    `json:"connector_revoked"`
	AlreadyRevoked     bool                    `json:"already_revoked,omitempty"`
	MembersNotified    []wireids.HubID         `json:"members_notified,omitempty"`
	MembersDeferred    []wireids.HubID         `json:"members_deferred,omitempty"`
}

// MachineUnrevokeResult summarizes removing a machine from the revocation blacklist (old credentials remain revoked).
type MachineUnrevokeResult struct {
	MachineID       wireids.MachineID `json:"machine_id"`
	Unrevoked       bool              `json:"unrevoked"`
	RePairRequired  bool              `json:"re_pair_required"`
	MembersNotified []wireids.HubID   `json:"members_notified,omitempty"`
	MembersDeferred []wireids.HubID   `json:"members_deferred,omitempty"`
}
