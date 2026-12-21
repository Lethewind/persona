package federation

// Exported surface for root aliases/adapters. The concrete types stay
// unexported; these constants/vars/functions expose the same singletons and
// pure cores without adding app-exported-record types.

const (
	PeerPath       = peerPath
	PeerPairPath   = peerPairPath
	PeerQueueLimit = peerQueueLimit

	PeerCloseDuplicate = peerCloseDuplicate
	PeerCloseUnpaired  = peerCloseUnpaired
	PeerCloseSlow      = peerCloseSlow

	PeerMethodHello  = peerMethodHello
	PeerMethodUnpair = peerMethodUnpair
	PeerMethodStream = peerMethodStream
	PeerMethodRelay  = peerMethodRelay

	MeshTTL        = meshTTL
	MeshRecordKeep = meshRecordKeep
)

const (
	RolePeer     = rolePeer
	RolePeerPair = rolePeerPair
)

var (
	ErrLinkStopping    = errLinkStopping
	ErrLinkUnpaired    = errLinkUnpaired
	ErrDuplicateLink   = errDuplicateLink
	ErrHubUnreachable  = errHubUnreachable
	ErrNoTLS           = errNoTLS
	ErrPeerPin         = errPeerPin
	ErrPlainNotAllowed = errPlainNotAllowed
	ErrMeshElection    = errMeshElection

	PeerHelloMethod  = peerHelloMethod
	PeerUnpairMethod = peerUnpairMethod
	PeerStreamMethod = peerStreamMethod
	PeerRelayMethod  = peerRelayMethod
)

// Pure core aliases.
var (
	RankEndpoints       = rankEndpoints
	SamePairing         = samePairing
	EndpointKindOf      = endpointKindOf
	ParsePeerCode       = parsePeerCode
	PeerWSURL           = peerWSURL
	PeerCredName        = peerCredName
	LinkTunnelHost      = linkTunnelHost
	LinkTunnelAuthority = linkTunnelAuthority
	IsLinkTunnelRequest = isLinkTunnelRequest
	JoinTunnel          = joinTunnel
	RelayCall           = relayCall
)

// NodePipe exposes the tunnel byte pipe to root.
type NodePipe = nodePipe

const PeerCodeLife = peerCodeLife

const (
	MaxLinkTunnelsPerMember = maxLinkTunnelsPerMember
	MaxLinkTunnelsPerIP     = maxLinkTunnelsPerIP
	MaxLinkTunnelsTotal     = maxLinkTunnelsTotal
)
