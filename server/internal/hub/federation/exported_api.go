package federation

import (
	"context"
	"net/http"
	"net/netip"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
)

// Exported entry points used by the root Hub facades. They wrap the moved
// lowercase cluster methods so root call sites stay one-line delegations.

func (p *peer) MeshCall(ctx context.Context, to, method string, params any, out any) error {
	return p.meshCall(ctx, to, method, params, out)
}
func (p *peer) MeshRelay(ctx context.Context, from *Link, req RelayReq) (any, error) {
	return p.meshRelay(ctx, from, req)
}
func (p *peer) MeshLocalCall(ctx context.Context, from, method string, params []byte) (any, error) {
	return p.meshLocalCall(ctx, from, from, method, params)
}
func (p *peer) RecordOf(id string) *Record { return p.recordOf(id) }
func (p *peer) SendRevocations(to []string) {
	p.sendRevocations(to)
}
func (p *peer) LinkTunnelURL() string { return p.linkTunnelURL() }

func (p *peer) StartDialer(hubID string)                      { p.startDialer(hubID) }
func (p *peer) ConfirmPeer(ctx context.Context, hubID string) { p.confirmPeer(ctx, hubID) }
func (p *peer) StartPairedDialer(d db.Peer)                   { p.startPairedDialer(d) }
func (p *peer) StopDialer(hubID string)                       { p.stopDialer(hubID) }
func (p *peer) StoredPeer(ctx context.Context, id string) (db.Peer, bool, error) {
	pr, ok, err := p.storedPeer(ctx, id)
	return pr, ok, err
}

func (p *peer) ServePeer(w http.ResponseWriter, r *http.Request) { p.servePeer(w, r) }
func (p *peer) ServePeerPair(w http.ResponseWriter, r *http.Request) {
	p.servePeerPair(w, r)
}
func (p *peer) JoinPeer(ctx context.Context, raw string) (*db.Peer, error) {
	return p.joinPeer(ctx, raw)
}
func (p *peer) NewPeerCode(ctx context.Context) (*Code, error) { return p.newPeerCode(ctx) }
func (p *peer) UnpairPeer(ctx context.Context, hubID string, tell bool) (bool, error) {
	return p.unpairPeer(ctx, hubID, tell)
}
func (p *peer) PeerUnpaired(hubID string) { p.peerUnpaired(hubID) }
func (p *peer) PeerForCredential(id string) string {
	return p.peerForCredential(id)
}
func (p *peer) PeerPairPrincipal(ctx context.Context, tok string) (Principal, bool) {
	pr, ok := p.peerPairPrincipal(ctx, tok)
	return Principal{ID: pr.ID, Name: pr.Name, Role: pr.Role, Kind: pr.Kind, PairHash: pr.PairHash, Machine: pr.Machine}, ok
}
func (p *peer) PairedWith(hubID string) (db.Peer, bool) { return p.pairedWith(hubID) }

func (p *peer) RunPeerLink(parent context.Context, conn *websocket.Conn, hubID, dialer, address, tokenID string) error {
	return p.runPeerLink(parent, conn, hubID, dialer, address, tokenID)
}
func (p *peer) RegisterLink(l *Link) error    { return p.registerLink(l) }
func (p *peer) UnregisterLink(l *Link)        { p.unregisterLink(l) }
func (p *peer) PeerLinkTo(hubID string) *Link { return p.peerLinkTo(hubID) }
func (p *peer) NextLink(hubID string) *Link   { return p.nextLink(hubID) }
func (p *peer) ActivePeer(l *Link) bool       { return p.activePeer(l) }
func (p *peer) ActivePeerLocked(l *Link) bool { return p.activePeerLocked(l) }
func (p *peer) PeerCredentialLocked(id, credential string) bool {
	return p.peerCredentialLocked(id, credential)
}
func (p *peer) UnpairFromLink(l *Link) (func(), error) { return p.unpairFromLink(l) }
func (p *peer) ReceivePeerRecord(l *Link, raw []byte)  { p.receivePeerRecord(l, raw) }

func (p *peer) StopPeerLinks()                 { p.stopPeerLinks() }
func (p *peer) ClosePeerLinksOf(id string) int { return p.closePeerLinksOf(id) }

// FencePeerLinks closes all active peer links and cancels all peer dialers during STONITH self-fencing.
func (p *peer) FencePeerLinks() {
	ms := p.Mesh
	ms.Mu.Lock()
	links := make([]*peerLink, 0, len(*ms.Links))
	for id, l := range *ms.Links {
		links = append(links, l)
		delete(*ms.Links, id)
	}
	dialers := make([]*peerDialer, 0, len(*ms.Dialers))
	for id, d := range *ms.Dialers {
		dialers = append(dialers, d)
		delete(*ms.Dialers, id)
	}
	ms.Mu.Unlock()
	for _, d := range dialers {
		if d != nil {
			d.cancel()
		}
	}
	for _, l := range links {
		if l != nil {
			l.close(websocket.StatusPolicyViolation, "dr self-fenced")
		}
	}
}

// ResumePeerDialers restarts paired peer dialers when mesh is running and not self-fenced.
func (p *peer) ResumePeerDialers() {
	if p.Host.DRSelfFenced() {
		return
	}
	ms := p.Mesh
	ms.Mu.Lock()
	if !(*ms.Running) {
		ms.Mu.Unlock()
		return
	}
	peers := make([]db.Peer, 0, len(*ms.Peers))
	for _, pr := range *ms.Peers {
		peers = append(peers, pr)
	}
	ms.Mu.Unlock()
	for _, pr := range peers {
		p.startPairedDialer(pr)
	}
}
func (p *peer) DropPeerGeneration(ctx context.Context, expected db.Peer) (bool, error) {
	return p.dropPeerGeneration(ctx, expected)
}
func (p *peer) SavePeer(ctx context.Context, pr db.Peer, g Group) error {
	return p.savePeer(ctx, pr, meshGroup{g.Center, g.Term})
}
func (p *peer) PeerSaved(pr db.Peer)   { p.peerSaved(pr) }
func (p *peer) PublishPeer(pr db.Peer) { p.publishPeer(pr) }

func (p *peer) PeerClient(fp string, fpNext ...string) *http.Client {
	return p.peerClient(fp, fpNext...)
}
func (p *peer) DialPeer(ctx context.Context, fp, token string, eps []string) (*websocket.Conn, string, error) {
	return p.dialPeer(ctx, fp, token, eps)
}
func (p *peer) PeerEndpoints(hubID string) []string { return p.peerEndpoints(hubID) }

func (p *peer) HasMeshMembers() bool { return p.hasMeshMembers() }
func (p *peer) StartLinkTunnelServer(ctx context.Context) {
	p.startLinkTunnelServer(ctx)
}
func (p *peer) CloseLinkTunnelListener()               { p.closeLinkTunnelListener() }
func (p *peer) ShutdownLinkTunnel(ctx context.Context) { p.shutdownLinkTunnel(ctx) }
func (p *peer) LinkTunnelHandler() http.Handler        { return p.linkTunnelHandler() }
func (p *peer) MatchPrimaryTunnelTarget(r *http.Request) (string, bool) {
	return p.matchPrimaryTunnelTarget(r)
}
func (p *peer) AcquirePrimaryTunnelSlot(member string) (func(), bool) {
	return p.acquirePrimaryTunnelSlot(member)
}
func (p *peer) AcquireEntryTunnelSlot(sourceKey string) (func(), int, bool) {
	return p.acquireEntryTunnelSlot(sourceKey)
}
func (p *peer) OpenLinkTunnel(ctx context.Context, center string, clientIP netip.Addr) (*NodePipe, int, error) {
	return p.openLinkTunnel(ctx, center, clientIP)
}
func (p *peer) ServeTunnelOpen(w http.ResponseWriter, r *http.Request, from string) {
	p.serveTunnelOpen(w, r, from)
}
func (p *peer) ServeLinkTunnelConnect(w http.ResponseWriter, r *http.Request) {
	p.serveLinkTunnelConnect(w, r)
}
func (p *peer) LinkTunnelDispatcher(next http.Handler) http.Handler {
	return p.linkTunnelDispatcher(next)
}

func (l *Link) RTTMS() int             { return l.rttMS() }
func (l *Link) SendRecord(rec *Record) { l.sendRecord(rec) }
func (l *Link) Close(code websocket.StatusCode, reason string) {
	l.close(code, reason)
}

func (p *peer) ForgetToken(id string)           { p.forgetToken(id) }
func (p *peer) ForgetUnknownTokens(hs []string) { p.forgetUnknownTokens(hs) }

// PeerMesh returns the live mesh handle for link back-references.
func (p *peer) PeerMesh() *Mesh { return p.Mesh }

// CheckIdentity is the exported hello identity gate for root white-box tests.
func (h Hello) CheckIdentity(expected string) error { return h.checkIdentity(expected) }

func (p *peer) PeerRequest(ctx context.Context, l *Link, method string, params []byte) (any, error) {
	return p.peerRequest(ctx, l, method, params)
}

// RaceEndpoints is the generic endpoint racer exported for root white-box tests.
func RaceEndpoints[T any](ctx context.Context, eps []string, try func(context.Context, string) (T, error), drop func(T)) (T, string, error) {
	return raceEndpoints(ctx, eps, try, drop)
}
