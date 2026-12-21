package federation

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Store is the device-token subset of the root hub.Store the peer core uses.
type TokenStore interface {
	CreateDeviceToken(ctx context.Context, t db.DeviceToken, hash string) error
	RevokeDeviceToken(ctx context.Context, id string) (bool, error)
}

// PeerStore is the pairing-code/peer persistence surface.
type PeerStore interface {
	Peers(ctx context.Context) ([]db.Peer, error)
	SavePeer(ctx context.Context, p db.Peer) error
	UpdatePeerSeen(ctx context.Context, hubID, name string, endpoints []string) error
	DeletePeer(ctx context.Context, hubID string) (bool, error)
	CreatePeerCode(ctx context.Context, hash string, expiresAt time.Time) error
	PeerCodeValid(ctx context.Context, hash string) (bool, error)
	RedeemPeerCode(ctx context.Context, codeHash string, p db.Peer, cred db.DeviceToken, credHash string) (bool, error)
}

// CenterStore is the center credential/election surface.
type CenterStore interface {
	MeshGroup(ctx context.Context, self string) (center string, term int64, ok bool, err error)
	SaveMeshGroup(ctx context.Context, self, center string, term int64) error
	AppTokens(ctx context.Context) ([]db.ExportedToken, error)
	ImportDeviceTokens(ctx context.Context, list []db.ExportedToken) (int, error)
	RevokedAppTokens(ctx context.Context) ([]db.ExportedToken, error)
	ApplyRevokedTokens(ctx context.Context, list []db.ExportedToken) ([]string, error)
}

// Host is the root Hub as the peer subsystem sees it. The root federationPort
// adapter implements it; every method is a leaf collaboration that stays in
// the root because it owns lifecycle, stores, secrets, TLS, election,
// artifacts, voice or HTTP framing.
type Host interface {
	HubID() string
	HubName() string
	HubNameOf(id string) string
	HubLabel(id string) string
	PrincipalOf(ctx context.Context) Principal
	Version() string
	Logf(format string, args ...any)
	UserLang() i18n.Lang
	ContextLang(ctx context.Context) i18n.Lang

	TLSPin() (port int, fp string)
	TLSPins() (port int, fp, fpNext string)
	SealKey(plain string) (string, error)
	OpenKey(sealed string) (string, error)
	PublicCertificate() *tls.Certificate

	AllowPublicPlaintext() bool
	PlainEndpoints() []string
	PlainPeersOn() bool
	PlainPeerRequest(r *http.Request) bool
	PlainPeerDial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error)
	PeerDialable(eps []string) []string
	EndpointList() []EndpointInfo
	SourceIsPublic(r *http.Request) bool
	WithPublicProxy(ctx context.Context) context.Context
	AuthSourceKey(r *http.Request) string

	Store() TokenStore
	StoreDB() *db.DB
	PeerStore() PeerStore
	CenterStore() CenterStore

	IsDeviceRevoked(id string) bool
	ForgetToken(id string)
	ForgetUnknownTokens(hashes []string)
	RevokePeerAuth(list []db.ExportedToken)
	Revoked(id string)

	Group() Group
	CenterID() string
	IsCenter() bool
	IsMember() bool
	LeftGroup()
	FleetRegroup()
	InstallGroup(cur, next Group, why string)
	ProposeGroupLocked(cur, g Group, promote bool) (Group, error)
	DRSelfFenced() bool
	DRCenterInstance() string
	RememberDRCenterInstance(hubID, instance string)
	CheckDRPeerHello(peerHubID string, hello Hello) error
	ApplyDRPeerHello(l *Link) error

	MeshTouch()
	MeshRebuild()
	MeshPublish(force bool)
	MeshPersist(force bool)
	MeshRecord(from *Link, rec *Record)
	View() View
	RecordOf(id string) *Record

	SecurityError(w http.ResponseWriter, r *http.Request, status int, code string, failures int)
	EnterWS() bool
	WSDone()
	AcceptPeerStream(l *Link, id string) error
	SetupPeerHTTP(l *Link)
	NewPairCode(ctx context.Context, machine string) (any, error)
	MachineRemove(ctx context.Context, from string, params json.RawMessage) (any, error)
	MachineRevoke(ctx context.Context, from string, params json.RawMessage) (any, error)
	MachineUnrevoke(ctx context.Context, from string, params json.RawMessage) (any, error)

	MeshHandleArtifactsBus(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsCardRaise(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsCardResolve(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsDraftSettled(ctx context.Context, from string, params json.RawMessage) (any, error)
	MeshHandleArtifactsStateSettled(ctx context.Context, from string, params json.RawMessage) (any, error)

	MarkTunnelGraceful()
	SetTunnelHandler(h http.Handler)
	HasMeshMembers() bool
	StopHandoverRetry()
	DecodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error
	WriteBodyErr(w http.ResponseWriter, err, bad error)
	PersistGroup(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, self string, g Group, promote bool) (Group, error)
}
