package federation

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

// A paired hub redials until either side has an admitted link. Preferred endpoints start first.
const (
	peerStagger     = 300 * time.Millisecond
	peerDialTimeout = 8 * time.Second
	peerRefusedWait = 5 * time.Minute
)

type peerDialer struct {
	credential string
	cancel     context.CancelFunc
	Done       chan struct{}
}

// peerDialState is how dialing a peer went, for the admin page.
type peerDialState struct {
	Error string
	// Refused: the other hub does not take this hub's credential (it unpaired, most likely).
	Refused bool
}

// Concurrent peerSaved callbacks can arrive out of order. Install only the committed pairing.
func (h *peer) startDialer(hubID string) {
	ms := h.Mesh
	ms.Mu.Lock()
	if (*ms.SeenWake) != nil {
		meshPut(&(*ms.PeerReadRetry), hubID, struct{}{})
		meshWake((*ms.SeenWake))
		ms.Mu.Unlock()
		return
	}
	ms.Mu.Unlock()
	h.confirmPeer(context.Background(), hubID)
}

func (h *peer) storedPeer(ctx context.Context, id string) (db.Peer, bool, error) {
	if pg := h.StoreDB(); pg != nil {
		p := db.Peer{HubID: id}
		var endpoints []byte
		err := pg.QueryRow(ctx, `SELECT name, fp, fp_next, endpoints, token, credential_id FROM peers WHERE hub_id = $1`, id).
			Scan(&p.Name, &p.FP, &p.FPNext, &endpoints, &p.Token, &p.CredentialID)
		if errors.Is(err, pgx.ErrNoRows) {
			return p, false, nil
		}
		if err == nil {
			err = json.Unmarshal(endpoints, &p.Endpoints)
		}
		return p, err == nil, err
	}
	rows, err := h.peerStore().Peers(ctx)
	for _, p := range rows {
		if p.HubID == id {
			return p, true, err
		}
	}
	return db.Peer{}, false, err
}

func (h *peer) confirmPeer(parent context.Context, hubID string) {
	ms := h.Mesh
	observed, paired := h.pairedWith(hubID)
	if !paired {
		return
	}
	durable := observed
	if h.peerStore() != nil {
		ctx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()
		var err error
		durable, paired, err = h.storedPeer(ctx, hubID)
		if err != nil {
			ms.Mu.Lock()
			meshPut(&(*ms.PeerReadRetry), hubID, struct{}{})
			ms.Mu.Unlock()
			h.logf("mesh: read committed pairing for %s: %v", hubID, err)
			return
		}
	}
	ms.Mu.Lock()
	if current, ok := (*ms.Peers)[hubID]; !ok || !samePairing(current, observed) {
		ms.Mu.Unlock()
		return // another publication will finish its own readback
	}
	if paired {
		(*ms.Peers)[hubID] = durable
		ms.reconcilePeerRecord(durable)
		if (*ms.CommittedPeers) != nil {
			(*ms.CommittedPeers)[hubID] = durable.CredentialID
		}
	} else {
		delete((*ms.Peers), hubID)
		delete((*ms.CommittedPeers), hubID)
		if d := (*ms.Dialers)[hubID]; d != nil {
			d.cancel()
			delete((*ms.Dialers), hubID)
		}
	}
	old := (*ms.Links)[hubID]
	if old != nil && (!paired || durable.CredentialID != "" && old.Credential != durable.CredentialID) {
		delete((*ms.Links), hubID)
	} else {
		old = nil
	}
	ms.Mu.Unlock()
	if old != nil {
		old.close(peerCloseDuplicate, "paired again")
		h.MeshRebuild()
	}
	if paired {
		h.startPairedDialer(durable)
	} else {
		h.leftGroup()
	}
}

func samePairing(a, b db.Peer) bool {
	return a.CredentialID == b.CredentialID && a.Token == b.Token
}

func (h *peer) startPairedDialer(p db.Peer) {
	hubID := p.HubID
	ms := h.Mesh
	ms.Mu.Lock()
	current, paired := (*ms.Peers)[hubID]
	if !(*ms.Running) || h.Host.DRSelfFenced() || (*ms.Ctx) == nil || (*ms.Ctx).Err() != nil || !paired || !samePairing(current, p) {
		ms.Mu.Unlock()
		return
	}
	if old := (*ms.Dialers)[hubID]; old != nil {
		if old.credential == p.CredentialID {
			ms.Mu.Unlock()
			return
		}
		old.cancel()
	}
	ctx, cancel := context.WithCancel((*ms.Ctx))
	d := &peerDialer{credential: p.CredentialID, cancel: cancel, Done: make(chan struct{})}
	(*ms.Dialers)[hubID] = d
	ms.Mu.Unlock()
	go func() {
		defer close(d.Done)
		defer cancel()
		h.dialLoop(ctx, hubID, d)
		ms.Mu.Lock()
		if (*ms.Dialers)[hubID] == d {
			delete((*ms.Dialers), hubID)
		}
		ms.Mu.Unlock()
	}()
}

func (h *peer) stopDialer(hubID string) {
	ms := h.Mesh
	ms.Mu.Lock()
	d := (*ms.Dialers)[hubID]
	delete((*ms.Dialers), hubID)
	if _, paired := (*ms.Peers)[hubID]; !paired {
		delete((*ms.CommittedPeers), hubID)
	}
	ms.Mu.Unlock()
	if d != nil {
		d.cancel()
	}
}

func (h *peer) setDialState(hubID string, d *peerDialer, st peerDialState) {
	ms := h.Mesh
	ms.Mu.Lock()
	if (*ms.Dialers)[hubID] != d {
		ms.Mu.Unlock()
		return
	}
	meshPut(&(*ms.DialErr), hubID, st)
	ms.Mu.Unlock()
}

type peerBackoff struct{ n int }

func (b *peerBackoff) next() time.Duration {
	d := min(time.Second<<b.n, time.Minute)
	if d < time.Minute {
		b.n++
	}
	return d/2 + rand.N(d/2+1)
}

func (h *peer) dialLoop(ctx context.Context, hubID string, d *peerDialer) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	wait := func(delay time.Duration) bool {
		timer.Reset(delay)
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	var b peerBackoff
	self := h.hubID()
	for ctx.Err() == nil {
		if l := h.peerLinkTo(hubID); l != nil {
			select {
			case <-ctx.Done():
				return
			case <-l.Ctx.Done():
			}
			continue
		}
		if self > hubID && !wait(500*time.Millisecond+rand.N(1500*time.Millisecond)) {
			return
		}
		if h.peerLinkTo(hubID) != nil {
			continue
		}
		row, ok := h.pairedWith(hubID)
		if !ok || row.CredentialID != d.credential {
			return
		}
		token, err := h.openKey(row.Token)
		if err != nil {
			h.setDialState(hubID, d, peerDialState{Error: i18n.T(h.userLang(), "hub-peer_dial.credentials_unreadable", i18n.Args{"err": err.Error()})})
			wait(peerRefusedWait)
			continue
		}
		conn, address, err := h.dialPeerPins(ctx, row.FP, row.FPNext, token, h.peerEndpoints(hubID))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			delay := b.next()
			st := peerDialState{Error: i18n.Localize(err, h.userLang())}
			var he *peerHTTPError
			if errors.As(err, &he) && (he.status == http.StatusUnauthorized || he.status == http.StatusForbidden) {
				st.Refused, st.Error, delay = true, i18n.T(h.userLang(), "hub-peer_dial.refused"), peerRefusedWait
			}
			h.setDialState(hubID, d, st)
			wait(delay)
			continue
		}
		h.setDialState(hubID, d, peerDialState{})
		start := time.Now()
		err = h.runPeerLink(ctx, conn, hubID, self, address, row.CredentialID)
		if time.Since(start) > time.Minute {
			b = peerBackoff{}
		}
		if ctx.Err() != nil {
			return
		}
		if websocket.CloseStatus(err) == peerCloseUnpaired {
			h.setDialState(hubID, d, peerDialState{Error: i18n.T(h.userLang(), "hub-peer_dial.unpaired"), Refused: true})
			wait(peerRefusedWait)
			continue
		}
		if errors.Is(err, errDuplicateLink) || websocket.CloseStatus(err) == peerCloseDuplicate {
			wait(time.Second) // the other link stays: wait until it is gone (top of the loop)
			continue
		}
		h.setDialState(hubID, d, peerDialState{Error: err.Error()})
		wait(b.next())
	}
}

// peerEndpoints are a peer's candidates: what its newest record says, then what pairing (or the last link) saved.
func (h *peer) peerEndpoints(hubID string) []string {
	ms := h.Mesh
	ms.Mu.Lock()
	var out []string
	if r := (*ms.Records)[hubID]; r != nil {
		out = append(append(out, r.Endpoints...), r.PlainEndpoints...)
	}
	out = append(out, (*ms.Peers)[hubID].Endpoints...)
	ms.Mu.Unlock()
	return h.peerDialable(rankEndpoints(out))
}

func endpointKindOf(raw string) int {
	u, err := url.Parse(raw)
	if err != nil {
		return 2
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return 2 // a name
	}
	switch ip = ip.Unmap(); {
	case ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback():
		return 0
	case ip.Is6():
		return 1
	}
	return 3
}

// Prefer HTTPS and then LAN endpoints, preserving the order of equally ranked candidates.
func rankEndpoints(eps []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range eps {
		e = strings.TrimRight(strings.TrimSpace(e), "/")
		if !strings.HasPrefix(e, "https://") && !isPlainEndpoint(e) || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	rank := func(e string) int {
		if isPlainEndpoint(e) {
			return 10 + endpointKindOf(e)
		}
		return endpointKindOf(e)
	}
	slices.SortStableFunc(out, func(a, b string) int { return rank(a) - rank(b) })
	return out
}

type peerHTTPError struct{ status int }

func (e *peerHTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.status) }

// net/http detaches its dial context. Carry request cancellation through the TLS handshake.
type peerRequestContextKey struct{}
type peerTransport struct{ *http.Transport }

func (p peerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	ctx := context.WithValue(r.Context(), peerRequestContextKey{}, r.Context())
	return p.Transport.RoundTrip(r.WithContext(ctx))
}

// Only the plaintext dialer applies the plaintext address policy.
func (h *peer) peerClient(fp string, fpNext ...string) *http.Client {
	d := &net.Dialer{Timeout: peerDialTimeout, KeepAlive: 30 * time.Second}
	pins := append([]string{fp}, fpNext...)
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		InsecureSkipVerify: true, // the pinned public key authenticates the peer
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || !link.MatchPin(cs.PeerCertificates[0], pins...) {
				return errPeerPin
			}
			return nil
		}}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return h.plainPeerDial(ctx, d, network, addr)
		},
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			reqCtx := ctx.Value(peerRequestContextKey{}).(context.Context)
			handshake, cancel := context.WithTimeout(reqCtx, peerDialTimeout)
			defer cancel()
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
			// tls.Dialer supplies DNS SNI and closes the raw socket on a failed or cancelled handshake.
			return (&tls.Dialer{NetDialer: d, Config: cfg}).DialContext(handshake, network, addr)
		},
		DisableKeepAlives: true, ResponseHeaderTimeout: peerDialTimeout,
	}
	return &http.Client{Transport: peerTransport{tr}, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// raceEndpoints tries the candidates best first, one every peerStagger, and keeps the first that works.
func raceEndpoints[T any](ctx context.Context, eps []string, try func(context.Context, string) (T, error), drop func(T)) (T, string, error) {
	var zero T
	if len(eps) == 0 {
		return zero, "", i18n.Err("hub-peer_dial.no_endpoints")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		v   T
		ep  string
		err error
	}
	results := make(chan result)
	start := func(ep string) {
		go func() {
			actx, acancel := context.WithTimeout(ctx, peerDialTimeout)
			defer acancel()
			v, err := try(actx, ep)
			select {
			case results <- result{v, ep, err}:
			case <-ctx.Done():
				if err == nil {
					drop(v)
				}
			}
		}()
	}
	if err := context.Cause(ctx); err != nil {
		return zero, "", err
	}
	start(eps[0])
	var timer *time.Timer
	var tick <-chan time.Time
	if len(eps) > 1 {
		timer = time.NewTimer(peerStagger)
		defer timer.Stop()
		tick = timer.C
	}
	var errs []error
	for next, finished := 1, 0; finished < len(eps); {
		select {
		case <-ctx.Done():
			return zero, "", context.Cause(ctx)
		case <-tick:
			start(eps[next])
			next++
			if next < len(eps) {
				timer.Reset(peerStagger)
			} else {
				tick = nil
			}
		case r := <-results:
			finished++
			if r.err == nil {
				if ctx.Err() != nil {
					drop(r.v)
					return zero, "", context.Cause(ctx)
				}
				return r.v, r.ep, nil
			}
			if !errors.Is(r.err, context.Canceled) {
				errs = append(errs, fmt.Errorf("%s: %w", r.ep, r.err))
			}
		}
	}
	if len(errs) == 0 { // every try was cancelled: never a nil error without a value
		return zero, "", cmp.Or(context.Cause(ctx), context.Canceled)
	}
	return zero, "", errors.Join(errs...)
}

func peerWSURL(base, path string) string {
	if rest, ok := strings.CutPrefix(base, "http://"); ok {
		return "ws://" + rest + path
	}
	return "wss" + strings.TrimPrefix(base, "https") + path
}

// dialPeer opens a link to a peer: the WebSocket only, the hello is runPeerLink's.
func (h *peer) dialPeer(ctx context.Context, fp, token string, eps []string) (*websocket.Conn, string, error) {
	return h.dialPeerPins(ctx, fp, "", token, eps)
}

func (h *peer) dialPeerPins(ctx context.Context, fp, fpNext, token string, eps []string) (*websocket.Conn, string, error) {
	client := h.peerClient(fp, fpNext)
	defer client.CloseIdleConnections()
	return raceEndpoints(ctx, eps, func(ctx context.Context, ep string) (*websocket.Conn, error) {
		conn, resp, err := websocket.Dial(ctx, peerWSURL(ep, peerPath), &websocket.DialOptions{HTTPClient: client,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}, CompressionMode: websocket.CompressionContextTakeover})
		if err != nil && resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, &peerHTTPError{status: resp.StatusCode}
		}
		return conn, err
	}, func(c *websocket.Conn) { _ = c.CloseNow() })
}

// Accept authenticated peer links over TLS or an explicitly allowed plaintext source.
func (h *peer) servePeer(w http.ResponseWriter, r *http.Request) {
	p := h.PrincipalOf(r.Context())
	if p.Role != rolePeer || p.Machine == "" {
		writeErr(w, http.StatusForbidden, errors.New("only a peer credential opens a mesh link"))
		return
	}
	if r.TLS == nil && !h.plainPeerRequest(r) {
		h.securityError(w, r, http.StatusForbidden, "tls_required", 0)
		return
	}
	ms := h.Mesh
	ms.Mu.Lock()
	paired := h.peerCredentialLocked(p.Machine, p.ID)
	row, known := (*ms.Peers)[p.Machine]
	confirming := known && row.CredentialID == p.ID && !ms.confirmedPairing(p.Machine, p.ID)
	running := (*ms.Running)
	ms.Mu.Unlock()
	if !running {
		writeErr(w, http.StatusServiceUnavailable, errors.New("hub stopping"))
		return
	}
	if confirming {
		writeErr(w, http.StatusServiceUnavailable, errors.New("confirming the pairing"))
		return
	}
	if !paired {
		writeErr(w, http.StatusForbidden, errors.New("not paired with that hub"))
		return
	}
	if !h.enterWS() {
		http.Error(w, "hub stopping", http.StatusServiceUnavailable)
		return
	}
	defer h.WSDone()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true,
		CompressionMode: websocket.CompressionContextTakeover})
	if err == nil {
		_ = h.runPeerLink(r.Context(), conn, p.Machine, p.Machine, maskedSource(r), p.ID)
	}
}
