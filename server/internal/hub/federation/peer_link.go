package federation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"sync"
	"sync/atomic"
	"time"

	"cmp"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Peers run RPC over a pinned WebSocket. The smaller dialer's connection wins a simultaneous dial.
const (
	peerPath                                = "/api/v1/peer"
	peerPairPath                            = "/api/v1/peer/pair"
	peerQueueLimit                          = 8192
	peerCloseDuplicate websocket.StatusCode = 4011
	peerCloseUnpaired  websocket.StatusCode = 4012
	peerCloseSlow      websocket.StatusCode = 4013

	peerMethodHello  = "hello"
	peerMethodUnpair = "unpair"
	peerMethodStream = "stream.open"
	peerMethodRelay  = "relay"
)

var (
	peerHelloMethod  = buswire.Method[peerHello, peerHello]{Name: peerMethodHello}
	peerUnpairMethod = buswire.Method[buswire.None, buswire.None]{Name: peerMethodUnpair}
	peerStreamMethod = buswire.Method[peerStreamOpen, buswire.None]{Name: peerMethodStream}
	// relay carries a call for another hub of the group; its reply is whatever that call answers, passed on as it is.
	peerRelayMethod = buswire.Method[meshRelayReq, json.RawMessage]{Name: peerMethodRelay}
)

// peerHello is the first call each way on a link: the hub's id, its name, its version, mesh epoch, and optional DR fence metadata.
type peerHello struct {
	HubID    wireids.HubID `json:"hub_id"`
	Name     string        `json:"name"`
	Version  string        `json:"version,omitempty"`
	Epoch    int64         `json:"epoch"`
	Center   wireids.HubID `json:"center,omitempty"`
	Term     int64         `json:"term,omitempty"`
	Instance string        `json:"instance,omitempty"`
}

func (hello peerHello) checkIdentity(expected string) error {
	if string(hello.HubID) != expected || expected == "" {
		return fmt.Errorf("the hub there is %q, not %q", hello.HubID, expected)
	}
	return nil
}

// peerStreamOpen asks the other hub to accept a new stream on the link.
type peerStreamOpen struct {
	ID string `json:"id"` // the stream on the link's multiplexer: the opening side's letter, a counter, a random suffix
}

// linkMeshHolder is the minimal back-reference a link needs for the
// duplicate-close check. Both *Peer and the root *Hub adapter satisfy it.
type linkMeshHolder interface {
	PeerMesh() *Mesh
	HubID() string
}

type peerLink struct {
	H          linkMeshHolder
	HubID      string // the other hub
	Dialer     string // the hub that dialed this link
	Address    string // where it was dialed to, or (accepted) the masked source
	TokenID    string // the credential presented on an incoming link
	Credential string // local credential of the expected pairing on either direction
	Serial     uint64
	Conn       *websocket.Conn
	RPC        *rpc.Peer
	Mux        *streams.Mux
	Out        chan peerOut
	Ctx        context.Context
	Cancel     context.CancelCauseFunc
	Since      time.Time
	RTT        atomic.Int64 // the last ping round trip, ns
	Every      time.Duration
	Timeout    time.Duration
	Info       peerHello // what the other hub said about itself

	StreamN   atomic.Int64
	Transport *http.Transport
	Proxy     *httputil.ReverseProxy
	closeOnce sync.Once
}

// A link queues only immutable topology records.
type peerOut = *Record

func (h *peer) peerHello() peerHello {
	ms := h.Mesh
	ms.Mu.Lock()
	epoch := (*ms.Epoch)
	ms.Mu.Unlock()
	g := h.Host.Group()
	return peerHello{
		HubID:    wireids.HubID(h.hubID()),
		Name:     h.hubName(),
		Version:  h.version(),
		Epoch:    epoch,
		Center:   wireids.HubID(g.Center),
		Term:     g.Term,
		Instance: h.Host.DRCenterInstance(),
	}
}

func (l *peerLink) rttMS() int {
	if d := l.RTT.Load(); d > 0 {
		return max(1, int(time.Duration(d).Milliseconds()))
	}
	return 0
}

// Drop slow links at the queue limit. They resync on reconnect.
func (l *peerLink) sendRecord(rec *Record) {
	select {
	case l.Out <- rec:
	default:
		l.close(peerCloseSlow, "peer link too slow")
	}
}

func (l *peerLink) writeLoop() {
	for {
		select {
		case <-l.Ctx.Done():
			return
		case rec := <-l.Out:
			if err := l.RPC.NotifyContext(l.Ctx, "rec", rec); err != nil {
				if l.Ctx.Err() == nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, rpc.ErrClosed) {
					l.Cancel(fmt.Errorf("write: %w", err))
					_ = l.Conn.CloseNow()
				}
				return
			}
		}
	}
}

// close ends the link with a close frame saying why.
func (l *peerLink) close(code websocket.StatusCode, reason string) {
	if code == peerCloseDuplicate && l.H != nil {
		ms := l.H.PeerMesh()
		ms.Mu.Lock()
		installed := (*ms.Links)[l.HubID] == l
		ms.Mu.Unlock()
		if installed { // startDialer compares the committed pairing before retiring this link.
			return
		}
	}
	l.closeOnce.Do(func() {
		l.Cancel(errors.New(reason))
		if l.Mux != nil {
			l.Mux.CloseAll()
		}
		if l.Conn != nil {
			go l.Conn.Close(code, reason)
		}
	})
}

func (l *peerLink) keepAlive(socketCtx context.Context) {
	err := bus.KeepaliveWithRTT(socketCtx, l.Conn, l.Every, l.Timeout, func(rtt time.Duration) {
		l.RTT.Store(int64(rtt))
	})
	if socketCtx.Err() == nil && l.Ctx.Err() == nil && !errors.Is(err, net.ErrClosed) {
		l.Cancel(err)
		_ = l.Conn.CloseNow()
	}
}

// runPeerLink serves one link until it ends, and says why.
func (h *peer) runPeerLink(parent context.Context, conn *websocket.Conn, hubID, dialer, address, tokenID string) error {
	defer conn.CloseNow()
	if h.Host.DRSelfFenced() {
		_ = conn.Close(websocket.StatusPolicyViolation, "dr self-fenced")
		return ErrDRSelfFenced
	}
	conn.SetReadLimit(64 << 20)
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	// The byte stream is not bound to ctx: a link closed with a reason must still get its close frame out.
	nctx, ncancel := context.WithCancel(context.Background())
	defer ncancel()
	l := &peerLink{H: h, HubID: hubID, Dialer: dialer, Address: address, Credential: tokenID, Conn: conn,
		Ctx: ctx, Cancel: cancel, Since: time.Now().UTC(),
		Every: link.PingEvery, Timeout: link.PingTimeout}
	if dialer != h.hubID() {
		l.TokenID = tokenID
	}
	ms := h.Mesh
	ms.Mu.Lock()
	(*ms.LinkSerial)++
	l.Serial = (*ms.LinkSerial)
	if (*ms.Ping)[0] > 0 {
		l.Every, l.Timeout = (*ms.Ping)[0], (*ms.Ping)[1]
	}
	ms.Mu.Unlock()
	nc := websocket.NetConn(nctx, conn, websocket.MessageBinary)
	l.RPC = rpc.New("p", nc)
	l.RPC.TrackReplies = true
	l.Mux = streams.New(l.RPC.Notify)
	defer l.Mux.CloseAll()
	// Buffer early records without blocking the reader that must deliver hello.
	ready := make(chan struct{})
	var earlyMu sync.Mutex
	early := []json.RawMessage{}
	var earlyBytes int
	l.RPC.OnEvent = func(event string, params json.RawMessage) {
		if event == "rec" {
			earlyMu.Lock()
			if early != nil {
				earlyBytes += len(params)
				if earlyBytes > 64<<20 || len(early) >= peerQueueLimit {
					l.close(peerCloseSlow, "too many records before hello")
				} else {
					early = append(early, params)
				}
				earlyMu.Unlock()
				return
			}
			earlyMu.Unlock()
			h.receivePeerRecord(l, params)
		} else {
			select {
			case <-ready:
				if h.activePeer(l) {
					l.Mux.Event(event, params)
				}
			default:
			}
		}
	}
	l.RPC.OnRequest = func(rctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != peerMethodHello {
			select {
			case <-ready:
			default:
				return nil, &rpc.Error{Code: "handshake_pending", Message: "peer hello has not completed"}
			}
		}
		return h.peerRequest(rctx, l, method, params)
	}
	served := make(chan error, 1)
	go func() { served <- l.RPC.Serve(ctx, nc) }()

	hctx, hcancel := context.WithTimeout(ctx, 10*time.Second)
	info, err := buswire.Call(hctx, l.RPC, peerHelloMethod, h.peerHello())
	hcancel()
	if err == nil {
		l.Info = info
		err = info.checkIdentity(hubID)
	}
	if err == nil {
		err = h.Host.CheckDRPeerHello(hubID, info)
	}
	if err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "hello failed")
		return fmt.Errorf("hello: %w", err)
	}
	l.Out = make(chan peerOut, peerQueueLimit)
	h.setupPeerHTTP(l)
	defer l.Transport.CloseIdleConnections()
	if err := h.registerLink(l); err != nil {
		switch {
		case errors.Is(err, ErrDRSelfFenced):
			_ = conn.Close(websocket.StatusPolicyViolation, "dr self-fenced")
		case errors.Is(err, errLinkStopping):
			_ = conn.Close(websocket.StatusGoingAway, "hub stopping")
		case errors.Is(err, errLinkUnpaired):
			_ = conn.Close(peerCloseUnpaired, "credential revoked")
		default:
			_ = conn.Close(peerCloseDuplicate, "the two hubs already have a link")
		}
		return err
	}
	defer h.unregisterLink(l)
	if err := h.Host.ApplyDRPeerHello(l); err != nil {
		l.close(websocket.StatusPolicyViolation, "dr self-fenced")
		return fmt.Errorf("hello: %w", err)
	}
	earlyMu.Lock()
	close(ready)
	records := early
	early = nil
	earlyMu.Unlock()
	var workers sync.WaitGroup
	workers.Go(l.writeLoop)
	// A ping write can close the socket when cancelled. Keep it under the socket lifetime so a close frame can go out.
	workers.Go(func() { l.keepAlive(nctx) })
	defer func() {
		cancel(nil)
		ncancel()
		workers.Wait()
	}()
	h.logf("mesh: link up with %q (%s), dialed by %s, via %s", l.Info.Name, hubID, shortID(dialer), address)
	h.linkUp(l)
	for _, rec := range records {
		h.receivePeerRecord(l, rec)
	}
	select {
	case err = <-served:
	case <-l.Ctx.Done():
		err = context.Cause(l.Ctx)
		if parent.Err() != nil {
			l.close(websocket.StatusGoingAway, "hub stopping")
		}
		select { // Allow the peer to return its close frame.
		case <-served:
		case <-time.After(5 * time.Second):
		}
	}
	if errors.Is(err, context.Canceled) {
		err = errors.New("link closed")
	}
	h.logf("mesh: link down with %q (%s): %v", l.Info.Name, hubID, err)
	return err
}

// registerLink checks the pairing again after hello, then keeps the preferred dialer and newest handshake.
func (h *peer) registerLink(l *peerLink) error {
	preferred := min(h.hubID(), l.HubID)
	ms := h.Mesh
	ms.Mu.Lock()
	if !(*ms.Running) {
		ms.Mu.Unlock()
		return errLinkStopping
	}
	if h.Host.DRSelfFenced() {
		ms.Mu.Unlock()
		return ErrDRSelfFenced
	}
	l.Credential = cmp.Or(l.Credential, l.TokenID, (*ms.Peers)[l.HubID].CredentialID)
	if !h.peerCredentialLocked(l.HubID, l.Credential) {
		ms.Mu.Unlock()
		return errLinkUnpaired
	}
	old := (*ms.Links)[l.HubID]
	if old != nil && old.Ctx.Err() == nil && old.Credential == l.Credential &&
		(old.Dialer == l.Dialer && old.Serial > l.Serial || old.Dialer != l.Dialer && l.Dialer != preferred) {
		ms.Mu.Unlock()
		return errDuplicateLink
	}
	meshPut(&(*ms.Links), l.HubID, l)
	ms.Mu.Unlock()
	if old != nil {
		old.close(peerCloseDuplicate, "replaced by another link between the two hubs")
	}
	return nil
}

func (h *peer) unregisterLink(l *peerLink) {
	ms := h.Mesh
	ms.Mu.Lock()
	gone := (*ms.Links)[l.HubID] == l
	if gone {
		delete((*ms.Links), l.HubID)
	}
	ms.Mu.Unlock()
	l.Cancel(errors.New("link closed"))
	if gone {
		h.MeshTouch()
		h.MeshRebuild()
	}
}

// linkUp sends a new link every record this hub holds, and has the picture worked out again.
func (h *peer) linkUp(l *peerLink) {
	self := h.hubID()
	ms := h.Mesh
	ms.Mu.Lock()
	recs := make([]*Record, 0, len((*ms.Records)))
	for id, r := range *ms.Records {
		if r.HubID != self && time.Since((*ms.SeenAt)[id]) < meshRecordKeep {
			recs = append(recs, r)
		}
	}
	if p, ok := (*ms.Peers)[l.HubID]; ok && (*ms.Links)[l.HubID] == l {
		if (*ms.Records)[l.HubID] != nil {
			ms.reconcilePeerRecord(p)
		} else if l.Info.Name != p.Name {
			ms.queuePeerSeen(p, l.Info.Name, p.Endpoints)
		}
	}
	ms.Mu.Unlock()
	h.MeshPublish(true) // the new neighbor, at once
	for _, r := range recs {
		l.sendRecord(r)
	}
}

// peerLinkTo is the live link to a direct peer.
func (h *peer) peerLinkTo(hubID string) *peerLink {
	ms := h.Mesh
	ms.Mu.Lock()
	defer ms.Mu.Unlock()
	if l := (*ms.Links)[hubID]; l != nil && l.Ctx.Err() == nil &&
		((*ms.CommittedPeers) == nil || h.peerCredentialLocked(hubID, l.Credential)) {
		return l
	}
	return nil
}

// nextLink is the link to send something for hubID through.
func (h *peer) nextLink(hubID string) *peerLink {
	next := h.Host.View().Next(hubID)
	if next == "" {
		return nil
	}
	return h.peerLinkTo(next)
}

// peerCredentialLocked requires the committed pairing even during a stale peerSaved callback.
func (h *peer) peerCredentialLocked(id, credential string) bool {
	ms := h.Mesh
	p, paired := (*ms.Peers)[id]
	return paired && ms.confirmedPairing(id, p.CredentialID) &&
		(p.CredentialID == "" || p.CredentialID == credential) && !h.isDeviceRevoked(credential)
}

func (ms *Mesh) confirmedPairing(id, credential string) bool {
	current, found := (*ms.CommittedPeers)[id]
	return (*ms.CommittedPeers) == nil || found && current == credential
}

// activePeer checks both the socket instance and the credential generation.
func (h *peer) activePeer(l *peerLink) bool {
	ms := h.Mesh
	ms.Mu.Lock()
	defer ms.Mu.Unlock()
	return h.activePeerLocked(l)
}

func (h *peer) activePeerLocked(l *peerLink) bool {
	ms := h.Mesh
	return (*ms.Running) && (*ms.Links)[l.HubID] == l && l.Ctx.Err() == nil && h.peerCredentialLocked(l.HubID, l.Credential)
}

func (h *peer) peerRequest(ctx context.Context, l *peerLink, method string, params json.RawMessage) (any, error) {
	if method == peerMethodHello {
		var remote peerHello
		if len(params) > 0 && json.Unmarshal(params, &remote) == nil {
			if err := h.Host.CheckDRPeerHello(l.HubID, remote); err != nil {
				l.close(websocket.StatusPolicyViolation, "dr self-fenced")
				return nil, &rpc.Error{Code: assistantwire.CodeDRSelfFenced, Message: err.Error()}
			}
		}
		return h.peerHello(), nil
	}
	if method == peerMethodUnpair {
		closeLink, err := h.unpairFromLink(l)
		if closeLink != nil && !rpc.AfterReply(ctx, closeLink) {
			closeLink()
		}
		return buswire.None{}, err
	}
	if !h.activePeer(l) {
		return nil, errLinkUnpaired
	}
	switch method {
	case peerMethodStream:
		var p peerStreamOpen
		if err := json.Unmarshal(params, &p); err != nil || p.ID == "" {
			return nil, errors.New("stream.open needs an id")
		}
		return buswire.None{}, h.acceptPeerStream(l, p.ID)
	case peerMethodRelay:
		var req meshRelayReq
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		return h.meshRelay(ctx, l, req)

	}
	return nil, fmt.Errorf("unknown method %s", method)
}

// Admit an unpair on the live socket, then finish by pairing generation. A
// reconnect may replace the socket during the write without replacing the pairing.
func (h *peer) unpairFromLink(l *peerLink) (func(), error) {
	ms := h.Mesh
	ms.Mu.Lock()
	if !h.activePeerLocked(l) {
		ms.Mu.Unlock()
		return nil, errLinkUnpaired
	}
	expected := (*ms.Peers)[l.HubID]
	ms.Mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	removed, err := h.dropPeerGeneration(ctx, expected)
	if err != nil {
		h.logf("mesh: remove the retired pairing with %s: %v", l.HubID, err)
		return nil, err
	}
	if !removed {
		row, exists, err := h.storedPeer(ctx, l.HubID)
		if err != nil {
			return nil, err
		}
		if exists {
			if samePairing(row, expected) {
				return nil, errors.New("pairing was not removed")
			}
			return nil, nil
		}
	}
	ms.Mu.Lock()
	p, paired := (*ms.Peers)[l.HubID]
	current := (*ms.Links)[l.HubID]
	dialer := (*ms.Dialers)[l.HubID]
	if !paired || !samePairing(p, expected) || current != nil && current.Credential != expected.CredentialID ||
		dialer != nil && dialer.credential != expected.CredentialID {
		ms.Mu.Unlock()
		return nil, nil // a new pairing was published during the database write
	}
	delete((*ms.Peers), l.HubID)
	delete((*ms.CommittedPeers), l.HubID)
	delete((*ms.DialErr), l.HubID)
	delete((*ms.SeenPending), l.HubID)
	delete((*ms.PeerReadRetry), l.HubID)
	delete((*ms.Dialers), l.HubID)
	delete((*ms.Links), l.HubID)
	ms.Mu.Unlock()
	h.MeshTouch()
	h.MeshRebuild()
	ms.Mu.Lock()
	_, paired = (*ms.Peers)[l.HubID]
	if !paired {
		if v := h.Host.View(); v != nil && !v.Reachable(l.HubID) {
			ms.forgetRecord(l.HubID)
		}
	}
	ms.Mu.Unlock()
	h.MeshRebuild()
	h.leftGroup()
	h.fleetRegroup()
	h.logf("mesh: unpaired %q (%s)", expected.Name, l.HubID)
	return func() {
		if dialer != nil {
			dialer.cancel()
		}
		if current != nil {
			current.close(peerCloseUnpaired, "unpaired")
		}
	}, nil
}

func (h *peer) receivePeerRecord(l *peerLink, raw json.RawMessage) {
	rec, err := DecodeRecord(raw, h.decodeCfg)
	if err != nil {
		return
	}
	h.MeshRecord(l, rec)
}

// stopPeerLinks is part of the shutdown: every link gets a 1001, the dialers stop.
func (h *peer) stopPeerLinks() {
	h.MeshPersist(true) // the records keep the members' computers known across the restart
	ms := h.Mesh
	ms.Mu.Lock()
	links := ms.linkList()
	dialers := (*ms.Dialers)
	(*ms.Dialers) = map[string]*peerDialer{}
	(*ms.Running) = false
	h.Host.StopHandoverRetry()
	ms.Mu.Unlock()
	for _, d := range dialers {
		d.cancel()
	}
	for _, l := range links {
		l.close(websocket.StatusGoingAway, "hub stopping")
	}
}

// closePeerLinksOf closes the links that came with a revoked credential (an unpaired hub's).
func (h *peer) closePeerLinksOf(tokenID string) int {
	ms := h.Mesh
	ms.Mu.Lock()
	var gone []*peerLink
	for _, l := range *ms.Links {
		if tokenID != "" && (l.TokenID == tokenID || l.Credential == tokenID) {
			gone = append(gone, l)
		}
	}
	ms.Mu.Unlock()
	for _, l := range gone {
		l.close(peerCloseUnpaired, "credential revoked")
	}
	return len(gone)
}
