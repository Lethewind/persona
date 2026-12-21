package hub

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/machineremove"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Type aliases keep every root production and white-box call site compiling
// against the federation concrete types. The federation definitions stay
// unexported; these aliases introduce no app-exported-record.
type (
	peerLink        = federation.Link
	peerDialer      = federation.Dialer
	peerDialState   = federation.DialState
	linkTunnelState = federation.TunnelState
	tunnelConn      = federation.TunnelConn
	peerHello       = federation.Hello
	peerStreamOpen  = federation.StreamOpen
	peerInfo        = federation.Info
	peerCode        = federation.Code
	parsedPeerCode  = federation.ParsedCode
	meshRelayReq    = federation.RelayReq
	peerHTTPError   = federation.HTTPError
	peerTransport   = federation.Transport
	peerBackoff     = federation.Backoff
	peerOut         = federation.OutRecord
)

// Wire/behavior constants and sentinels. Values are the same singletons the
// moved code declares; root references bind to them.
const (
	rolePeer     = federation.RolePeer
	rolePeerPair = federation.RolePeerPair

	peerPath       = federation.PeerPath
	peerPairPath   = federation.PeerPairPath
	peerQueueLimit = federation.PeerQueueLimit

	peerCloseDuplicate = federation.PeerCloseDuplicate
	peerCloseUnpaired  = federation.PeerCloseUnpaired
	peerCloseSlow      = federation.PeerCloseSlow

	peerMethodHello  = federation.PeerMethodHello
	peerMethodUnpair = federation.PeerMethodUnpair
	peerMethodStream = federation.PeerMethodStream
	peerMethodRelay  = federation.PeerMethodRelay
)

var (
	errLinkStopping   = federation.ErrLinkStopping
	errLinkUnpaired   = federation.ErrLinkUnpaired
	errDuplicateLink  = federation.ErrDuplicateLink
	errHubUnreachable = federation.ErrHubUnreachable
	errNoTLS          = federation.ErrNoTLS
	errPeerPin        = federation.ErrPeerPin

	peerHelloMethod  = federation.PeerHelloMethod
	peerUnpairMethod = federation.PeerUnpairMethod
	peerStreamMethod = federation.PeerStreamMethod
	peerRelayMethod  = federation.PeerRelayMethod
)

// Function aliases for the pure cores root tests/helpers call. The generic
// raceEndpoints is instantiated at its call sites in root tests.
var (
	rankEndpoints       = federation.RankEndpoints
	samePairing         = federation.SamePairing
	endpointKindOf      = federation.EndpointKindOf
	parsePeerCode       = federation.ParsePeerCode
	peerWSURL           = federation.PeerWSURL
	peerCredName        = federation.PeerCredName
	linkTunnelHost      = federation.LinkTunnelHost
	linkTunnelAuthority = federation.LinkTunnelAuthority
	isLinkTunnelRequest = federation.IsLinkTunnelRequest
	joinTunnel          = federation.JoinTunnel
	relayCall           = federation.RelayCall
)

// federationPort adapts *Hub to federation.Host. The embedded *Hub promotes the
// methods whose signatures already match; private-type crossings are bridged.
type federationPort struct{ *Hub }

func (p federationPort) HubID() string                             { return p.Hub.hubID() }
func (p federationPort) HubName() string                           { return p.Hub.hubName() }
func (p federationPort) HubNameOf(id string) string                { return p.Hub.hubNameOf(id) }
func (p federationPort) ContextLang(ctx context.Context) i18n.Lang { return p.Hub.contextLang(ctx) }
func (p federationPort) EnterWS() bool                             { return p.Hub.enterWS() }
func (p federationPort) FleetRegroup()                             { p.Hub.fleetRegroup() }
func (p federationPort) ForgetToken(id string)                     { p.Hub.forgetToken(id) }
func (p federationPort) ForgetUnknownTokens(hs []string)           { p.Hub.forgetUnknownTokens(hs) }
func (p federationPort) LeftGroup()                                { p.Hub.leftGroup() }
func (p federationPort) CenterID() string                          { return p.Hub.centerID() }
func (p federationPort) HubLabel(id string) string                 { return p.Hub.hubLabel(id) }
func (p federationPort) Version() string                           { return p.Hub.version }
func (p federationPort) PublicCertificate() *tls.Certificate {
	p.Hub.public.mu.RLock()
	defer p.Hub.public.mu.RUnlock()
	return p.Hub.public.certificate
}
func (p federationPort) AllowPublicPlaintext() bool {
	return p.Hub.cfg != nil && p.Hub.cfg.Security.AllowPublicPlaintext
}
func (p federationPort) EndpointList() []federation.EndpointInfo {
	eps := p.Hub.endpointList()
	out := make([]federation.EndpointInfo, 0, len(eps))
	for _, e := range eps {
		out = append(out, federation.EndpointInfo{Scheme: e.Scheme, URL: e.URL})
	}
	return out
}
func (p federationPort) SourceIsPublic(r *http.Request) bool {
	return p.Hub.sourceOf(r) == sourcePublic
}
func (p federationPort) AuthSourceKey(r *http.Request) string { return authSourceKey(r) }

func (p federationPort) Store() federation.TokenStore {
	if s, ok := p.Hub.store.(federation.TokenStore); ok {
		return s
	}
	return nil
}
func (p federationPort) StoreDB() *db.DB {
	if pg, ok := p.Hub.store.(*db.DB); ok {
		return pg
	}
	return nil
}
func (p federationPort) PeerStore() federation.PeerStore     { return p.Hub.peerStore() }
func (p federationPort) CenterStore() federation.CenterStore { return p.Hub.centerStore() }

func (p federationPort) Group() federation.Group {
	g := p.Hub.group()
	return federation.Group{Center: g.Center, Term: g.Term}
}
func (p federationPort) InstallGroup(cur, next federation.Group, why string) {
	p.Hub.installGroup(meshGroup{Center: cur.Center, Term: cur.Term}, meshGroup{Center: next.Center, Term: next.Term}, why)
}
func (p federationPort) ProposeGroupLocked(cur, g federation.Group, promote bool) (federation.Group, error) {
	got, err := p.Hub.proposeGroupLocked(meshGroup{Center: cur.Center, Term: cur.Term}, meshGroup{Center: g.Center, Term: g.Term}, promote)
	return federation.Group{Center: got.Center, Term: got.Term}, err
}
func (p federationPort) DRSelfFenced() bool       { return p.Hub.drSelfFenced() }
func (p federationPort) DRCenterInstance() string { return p.Hub.drCenterInstance() }
func (p federationPort) RememberDRCenterInstance(id, inst string) {
	p.Hub.admin.dr.RememberInstance(id, inst)
}
func (p federationPort) CheckDRPeerHello(peerHubID string, hello federation.Hello) error {
	return p.Hub.checkDRPeerHello(peerHubID, hello)
}
func (p federationPort) ApplyDRPeerHello(l *federation.Link) error {
	return p.Hub.applyDRPeerHello(l)
}
func (p federationPort) PersistGroup(ctx context.Context, qr func(context.Context, string, ...any) pgx.Row, self string, g federation.Group, promote bool) (federation.Group, error) {
	got, err := persistGroup(ctx, qr, self, meshGroup{Center: g.Center, Term: g.Term}, promote)
	return federation.Group{Center: got.Center, Term: got.Term}, err
}

func (p federationPort) View() federation.View { return p.Hub.mesh.view.Load() }
func (p federationPort) MeshRecord(from *federation.Link, rec *federation.Record) {
	p.Hub.meshRecord(from, (*hubRecord)(rec))
}
func (p federationPort) RecordOf(id string) *federation.Record {
	return (*federation.Record)(p.Hub.recordOf(id))
}

func (p federationPort) PrincipalOf(ctx context.Context) federation.Principal {
	pr := principalOf(ctx)
	return federation.Principal{ID: pr.ID, Name: pr.Name, Role: pr.Role, Kind: pr.Kind, PairHash: pr.PairHash, Machine: pr.Machine}
}

func (p federationPort) NewPairCode(ctx context.Context, machine string) (any, error) {
	return p.Hub.newPairCode(ctx, machine)
}
func (p federationPort) MachineRemove(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return machineremove.Serve(ctx, removePort{p.Hub}, from, params)
}
func (p federationPort) MachineRevoke(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return machineremove.ServeRevoke(ctx, revokePort{p.Hub}, wireids.HubID(from), params)
}
func (p federationPort) MachineUnrevoke(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return machineremove.ServeUnrevoke(ctx, revokePort{p.Hub}, wireids.HubID(from), params)
}

func (p federationPort) DecodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return decodeJSONBody(w, r, v, limit)
}
func (p federationPort) WriteBodyErr(w http.ResponseWriter, err, bad error) {
	writeBodyErr(w, err, bad)
}

func (p federationPort) MarkTunnelGraceful() { p.Hub.tunnel.Graceful.Store(true) }
func (p federationPort) SetTunnelHandler(h http.Handler) {
	p.Hub.tunnel.Handler.Store(&h)
}
func (p federationPort) HasMeshMembers() bool { return p.Hub.meshHasMembersOriginal() }

// meshHandleLocked builds the pure pointer view over h.mesh's real fields.
// Every field is an address of the root meshState field, so root and
// federation share one source of truth. Caller must hold h.mesh.mu (or be in
// single-goroutine construction).
func (h *Hub) meshHandleLocked() *federation.Mesh {
	ms := &h.mesh
	return &federation.Mesh{
		Mu:             &ms.mu,
		GroupMu:        &ms.groupMu,
		Running:        &ms.running,
		Ctx:            &ms.ctx,
		Epoch:          &ms.epoch,
		CommittedPeers: &ms.committedPeers,
		PeerReadRetry:  &ms.peerReadRetry,
		LinkSerial:     &ms.linkSerial,
		Links:          &ms.links,
		Records:        &ms.records,
		SeenAt:         &ms.seenAt,
		Peers:          &ms.peers,
		Dialers:        &ms.dialers,
		SeenWake:       &ms.seenWake,
		SeenPending:    &ms.seenPending,
		Dirty:          &ms.dirty,
		PendingLocal:   (*federation.Group)(&ms.pendingLocal),
		DialErr:        &ms.dialErr,
		Ping:           &ms.ping,
		Proxied:        &ms.proxied,
	}
}

// peerComponent constructs the federation Peer exactly once. The Mesh view
// points at h.mesh fields directly, so there is no scalar copy, no refresh and
// no TryLock; construction only takes field addresses and needs no lock.
func (h *Hub) peerComponent() *federation.Peer {
	h.peerFedOnce.Do(func() {
		h.peerFed = federation.NewPeer(federationPort{h}, h.meshHandleLocked(), &h.tunnel, federation.DecodeMachineCfg[MachineConfig])
	})
	return h.peerFed
}

var _ federation.Host = federationPort{}

// Uppercase Host forwards for Hub methods that remain lowercase in root.
func (p federationPort) IsCenter() bool                        { return p.Hub.isCenter() }
func (p federationPort) IsMember() bool                        { return p.Hub.isMember() }
func (p federationPort) MeshTouch()                            { p.Hub.meshTouch() }
func (p federationPort) MeshRebuild()                          { p.Hub.meshRebuild() }
func (p federationPort) MeshPublish(f bool)                    { p.Hub.meshPublish(f) }
func (p federationPort) MeshPersist(f bool)                    { p.Hub.meshPersist(f) }
func (p federationPort) IsDeviceRevoked(id string) bool        { return p.Hub.isDeviceRevoked(id) }
func (p federationPort) RevokePeerAuth(l []db.ExportedToken)   { p.Hub.revokePeerAuth(l) }
func (p federationPort) Revoked(id string)                     { p.Hub.revoked(id) }
func (p federationPort) PlainEndpoints() []string              { return p.Hub.plainEndpoints() }
func (p federationPort) PlainPeersOn() bool                    { return p.Hub.plainPeersOn() }
func (p federationPort) PlainPeerRequest(r *http.Request) bool { return p.Hub.plainPeerRequest(r) }
func (p federationPort) PlainPeerDial(ctx context.Context, d *net.Dialer, n, a string) (net.Conn, error) {
	return p.Hub.plainPeerDial(ctx, d, n, a)
}
func (p federationPort) PeerDialable(eps []string) []string { return p.Hub.peerDialable(eps) }
func (p federationPort) SecurityError(w http.ResponseWriter, r *http.Request, st int, code string, f int) {
	p.Hub.securityError(w, r, st, code, f)
}
func (p federationPort) SealKey(s string) (string, error) { return p.Hub.sealKey(s) }
func (p federationPort) OpenKey(s string) (string, error) { return p.Hub.openKey(s) }
func (p federationPort) TLSPin() (int, string)            { return p.Hub.tlsPin() }
func (p federationPort) TLSPins() (int, string, string)   { return p.Hub.tlsPins() }
func (p federationPort) UserLang() i18n.Lang              { return p.Hub.userLang() }
func (p federationPort) Logf(format string, args ...any)  { p.Hub.logf(format, args...) }

func (p federationPort) MeshHandleArtifactsBus(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return p.Hub.meshHandleArtifactsBus(ctx, from, params)
}
func (p federationPort) MeshHandleArtifactsCardRaise(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return p.Hub.meshHandleArtifactsCardRaise(ctx, from, params)
}
func (p federationPort) MeshHandleArtifactsCardResolve(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return p.Hub.meshHandleArtifactsCardResolve(ctx, from, params)
}
func (p federationPort) MeshHandleArtifactsDraftSettled(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return p.Hub.meshHandleArtifactsDraftSettled(ctx, from, params)
}
func (p federationPort) MeshHandleArtifactsStateSettled(ctx context.Context, from string, params json.RawMessage) (any, error) {
	return p.Hub.meshHandleArtifactsStateSettled(ctx, from, params)
}

func (p federationPort) SetupPeerHTTP(l *federation.Link) { p.Hub.setupPeerHTTP(l) }

func (p federationPort) WSDone() { p.Hub.wsHandlers.Done() }

// PeerMesh satisfies federation.linkMeshHolder for root-constructed test links.
func (h *Hub) PeerMesh() *federation.Mesh { return h.peerComponent().Mesh }

const peerCodeLife = federation.PeerCodeLife

// raceEndpoints is the generic endpoint racer re-exposed for root white-box tests.
func raceEndpoints[T any](ctx context.Context, eps []string, try func(context.Context, string) (T, error), drop func(T)) (T, string, error) {
	return federation.RaceEndpoints(ctx, eps, try, drop)
}

const (
	maxLinkTunnelsPerMember = federation.MaxLinkTunnelsPerMember
	maxLinkTunnelsPerIP     = federation.MaxLinkTunnelsPerIP
	maxLinkTunnelsTotal     = federation.MaxLinkTunnelsTotal
)

// Scalar mesh-state write-throughs so the federation handle and root
// meshState stay identical for lifecycle/election transitions.
func (p federationPort) StopHandoverRetry() { p.Hub.mesh.stopHandoverRetry() }

func (p federationPort) WithPublicProxy(ctx context.Context) context.Context {
	return context.WithValue(ctx, publicProxyKey{}, true)
}
