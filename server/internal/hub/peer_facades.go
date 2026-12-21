package hub

import (
	"context"
	"net/http"
	"net/netip"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
)

// Thin root facades for the converged peer core. Each delegates to the lazily
// constructed federation Peer; signatures stay identical so production and
// white-box call sites compile unchanged.

func (h *Hub) meshCall(ctx context.Context, to, method string, params any, out any) error {
	return h.peerComponent().MeshCall(ctx, to, method, params, out)
}
func (h *Hub) meshRelay(ctx context.Context, from *peerLink, req meshRelayReq) (any, error) {
	return h.peerComponent().MeshRelay(ctx, from, req)
}
func (h *Hub) meshLocalCall(ctx context.Context, from, method string, params []byte) (any, error) {
	return h.peerComponent().MeshLocalCall(ctx, from, method, params)
}
func (h *Hub) recordOf(id string) *hubRecord { return h.peerComponent().RecordOf(id) }
func (h *Hub) sendRevocations(to []string)   { h.peerComponent().SendRevocations(to) }
func (h *Hub) linkTunnelURL() string         { return h.peerComponent().LinkTunnelURL() }

func (h *Hub) startDialer(hubID string) { h.peerComponent().StartDialer(hubID) }
func (h *Hub) confirmPeer(ctx context.Context, hubID string) {
	h.peerComponent().ConfirmPeer(ctx, hubID)
}
func (h *Hub) startPairedDialer(p db.Peer) { h.peerComponent().StartPairedDialer(p) }
func (h *Hub) stopDialer(hubID string)     { h.peerComponent().StopDialer(hubID) }
func (h *Hub) storedPeer(ctx context.Context, id string) (db.Peer, bool, error) {
	return h.peerComponent().StoredPeer(ctx, id)
}

func (h *Hub) servePeer(w http.ResponseWriter, r *http.Request) {
	h.peerComponent().ServePeer(w, r)
}
func (h *Hub) servePeerPair(w http.ResponseWriter, r *http.Request) {
	h.peerComponent().ServePeerPair(w, r)
}
func (h *Hub) joinPeer(ctx context.Context, raw string) (*db.Peer, error) {
	return h.peerComponent().JoinPeer(ctx, raw)
}
func (h *Hub) newPeerCode(ctx context.Context) (*peerCode, error) {
	return h.peerComponent().NewPeerCode(ctx)
}
func (h *Hub) unpairPeer(ctx context.Context, hubID string, tell bool) (bool, error) {
	return h.peerComponent().UnpairPeer(ctx, hubID, tell)
}
func (h *Hub) peerUnpaired(hubID string) { h.peerComponent().PeerUnpaired(hubID) }
func (h *Hub) peerForCredential(id string) string {
	return h.peerComponent().PeerForCredential(id)
}
func (h *Hub) peerPairPrincipal(ctx context.Context, tok string) (principal, bool) {
	p, ok := h.peerComponent().PeerPairPrincipal(ctx, tok)
	if !ok {
		return principal{}, false
	}
	return principal{ID: p.ID, Name: p.Name, Role: p.Role, Kind: p.Kind, PairHash: p.PairHash, Machine: p.Machine}, true
}
func (h *Hub) pairedWith(hubID string) (db.Peer, bool) { return h.peerComponent().PairedWith(hubID) }

func (h *Hub) runPeerLink(parent context.Context, conn *websocket.Conn, hubID, dialer, address, tokenID string) error {
	return h.peerComponent().RunPeerLink(parent, conn, hubID, dialer, address, tokenID)
}
func (h *Hub) registerLink(l *peerLink) error    { return h.peerComponent().RegisterLink(l) }
func (h *Hub) unregisterLink(l *peerLink)        { h.peerComponent().UnregisterLink(l) }
func (h *Hub) peerLinkTo(hubID string) *peerLink { return h.peerComponent().PeerLinkTo(hubID) }
func (h *Hub) nextLink(hubID string) *peerLink   { return h.peerComponent().NextLink(hubID) }
func (h *Hub) activePeer(l *peerLink) bool       { return h.peerComponent().ActivePeer(l) }
func (h *Hub) activePeerLocked(l *peerLink) bool { return h.peerComponent().ActivePeerLocked(l) }
func (h *Hub) peerCredentialLocked(id, credential string) bool {
	return h.peerComponent().PeerCredentialLocked(id, credential)
}
func (h *Hub) unpairFromLink(l *peerLink) (func(), error) {
	return h.peerComponent().UnpairFromLink(l)
}
func (h *Hub) receivePeerRecord(l *peerLink, raw []byte) {
	h.peerComponent().ReceivePeerRecord(l, raw)
}

func (h *Hub) stopPeerLinks() { h.peerComponent().StopPeerLinks() }
func (h *Hub) closePeerLinksOf(tokenID string) int {
	return h.peerComponent().ClosePeerLinksOf(tokenID)
}
func (h *Hub) dropPeerGeneration(ctx context.Context, expected db.Peer) (bool, error) {
	return h.peerComponent().DropPeerGeneration(ctx, expected)
}
func (h *Hub) savePeer(ctx context.Context, p db.Peer, group meshGroup) error {
	return h.peerComponent().SavePeer(ctx, p, federation.Group{Center: group.Center, Term: group.Term})
}
func (h *Hub) peerSaved(p db.Peer)   { h.peerComponent().PeerSaved(p) }
func (h *Hub) publishPeer(p db.Peer) { h.peerComponent().PublishPeer(p) }

func (h *Hub) peerClient(fp string) *http.Client { return h.peerComponent().PeerClient(fp) }
func (h *Hub) dialPeer(ctx context.Context, fp, token string, eps []string) (*websocket.Conn, string, error) {
	return h.peerComponent().DialPeer(ctx, fp, token, eps)
}
func (h *Hub) peerEndpoints(hubID string) []string { return h.peerComponent().PeerEndpoints(hubID) }

func (h *Hub) startLinkTunnelServer(ctx context.Context) {
	h.peerComponent().StartLinkTunnelServer(ctx)
}
func (h *Hub) closeLinkTunnelListener() { h.peerComponent().CloseLinkTunnelListener() }
func (h *Hub) shutdownLinkTunnel(ctx context.Context) {
	h.peerComponent().ShutdownLinkTunnel(ctx)
}
func (h *Hub) linkTunnelHandler() http.Handler { return h.peerComponent().LinkTunnelHandler() }
func (h *Hub) matchPrimaryTunnelTarget(r *http.Request) (string, bool) {
	return h.peerComponent().MatchPrimaryTunnelTarget(r)
}
func (h *Hub) acquirePrimaryTunnelSlot(member string) (func(), bool) {
	return h.peerComponent().AcquirePrimaryTunnelSlot(member)
}
func (h *Hub) acquireEntryTunnelSlot(sourceKey string) (func(), int, bool) {
	return h.peerComponent().AcquireEntryTunnelSlot(sourceKey)
}
func (h *Hub) openLinkTunnel(ctx context.Context, center string, clientIP netip.Addr) (*nodePipe, int, error) {
	return h.peerComponent().OpenLinkTunnel(ctx, center, clientIP)
}
func (h *Hub) serveTunnelOpen(w http.ResponseWriter, r *http.Request, from string) {
	h.peerComponent().ServeTunnelOpen(w, r, from)
}
func (h *Hub) serveLinkTunnelConnect(w http.ResponseWriter, r *http.Request) {
	h.peerComponent().ServeLinkTunnelConnect(w, r)
}
func (h *Hub) linkTunnelDispatcher(next http.Handler) http.Handler {
	return h.peerComponent().LinkTunnelDispatcher(next)
}

// AcceptPeerStream satisfies federation.Host via the root implementation in
// peer_http.go.
func (p federationPort) AcceptPeerStream(l *federation.Link, id string) error {
	return p.Hub.acceptPeerStream(l, id)
}

func (h *Hub) hasMeshMembers() bool { return h.peerComponent().HasMeshMembers() }

// meshHasMembersOriginal is the pre-move join logic used by the Host adapter;
// it must not route back through the federation component.
func (h *Hub) meshHasMembersOriginal() bool {
	if !h.isCenter() {
		return false
	}
	self := h.hubID()
	h.mesh.mu.Lock()
	paired := len(h.mesh.peers) > 0
	h.mesh.mu.Unlock()
	if paired {
		return true
	}
	v := h.meshView()
	if v == nil {
		return false
	}
	for id, vh := range v.hubs {
		if id != self && vh != nil && vh.rec != nil && vh.rec.Center == self {
			return true
		}
	}
	return false
}

func (h *Hub) setTunnelBaseHandler(handler http.Handler) {
	h.tunnel.Handler.Store(&handler)
}

// revocationResendEvery keeps the mutable test override in the root while the
// federation ticker reads the same interval through the Host.
var revocationResendEvery = 5 * time.Minute

// forgetToken drops a credential's cached lookups in the root device-token
// cache. It is a root-owned operation; the federation Host adapter calls this
// directly so it must not route back through the federation component.
func (h *Hub) forgetToken(id string) {
	t := &h.devtok
	t.mu.Lock()
	for k, c := range t.cache {
		if c.p != nil && c.p.ID == id {
			delete(t.cache, k)
		}
	}
	t.mu.Unlock()
}

// HubID exports the id for federation link back-references in tests.
func (h *Hub) HubID() string { return h.hubID() }

func (h *Hub) peerRequest(ctx context.Context, l *peerLink, method string, params []byte) (any, error) {
	return h.peerComponent().PeerRequest(ctx, l, method, params)
}
