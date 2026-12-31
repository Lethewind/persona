package federation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Pairing two hubs (docs/archive/operations/plan-hub-mesh.md 2.2, docs/server/mesh.md "Pairing"): hub B makes a one-time code good for 10 minutes
// (admin page, `personad hub pair --peer`), a link carrying B's addresses, hub_id and key pin. Hub A, given the code,
// connects to B pinned to that key, hands over a credential it issued for B and its own pin and addresses, and gets
// B's credential for A in return. Both sides then pin each other, hold each other's credential and dial each other.
// A credential of kind and role peer opens /api/v1/peer and nothing else; only its hash is kept.

const (
	rolePeer     = "peer"      // another hub's mesh link (peer_link.go)
	rolePeerPair = "peer_pair" // a pairing code: all it can do is pair (POST /api/v1/peer/pair)
	peerCodeLife = 10 * time.Minute
)

// peerCode is a pairing code as the admin page shows it.
type peerCode struct {
	Code      string    `json:"code"` // persona://peer?…
	ExpiresAt time.Time `json:"expires_at"`
}

// peerInfo is what each side tells the other when pairing.
type peerInfo struct {
	HubID     string   `json:"hub_id"`
	Name      string   `json:"name"`
	Version   string   `json:"version,omitempty"`
	FP        string   `json:"fp"`
	FPNext    string   `json:"fp_next,omitempty"`
	TLSPort   int      `json:"tls_port"`
	Endpoints []string `json:"endpoints"`
	// PlainEndpoints: http:// addresses the other hub may use without TLS (mesh.plaintext, peer_plain.go).
	PlainEndpoints []string `json:"plain_endpoints,omitempty"`
	Token          string   `json:"token"` // the credential the sender issued to the other hub
	// Center, Term, and Instance: the sender's group (mesh_group.go). The hub that used the code joins the code's group.
	Center   string `json:"center,omitempty"`
	Term     int64  `json:"term,omitempty"`
	Instance string `json:"instance,omitempty"`
}

func (h *peer) selfPeerInfo() peerInfo {
	port, fp, fpNext := h.tlsPins()
	if fp == "" || fpNext == fp {
		fpNext = ""
	}
	g := h.groupState()
	info := peerInfo{HubID: h.hubID(), Name: h.hubName(), Version: h.version(), FP: fp, FPNext: fpNext, TLSPort: port, Center: g.Center, Term: g.Term,
		Instance: h.centerInstance(g, h.DRCenterInstance()), PlainEndpoints: h.PlainEndpoints()}
	for _, e := range h.endpointList() {
		if e.Scheme == "https" {
			info.Endpoints = append(info.Endpoints, e.URL)
		}
	}
	return info
}

// canPeer: this hub can be paired and linked with: it has a TLS key, or plaintext links are on (mesh.plaintext).
func (h *peer) canPeer(info peerInfo) bool {
	return (info.TLSPort != 0 && info.FP != "") || h.PlainPeersOn()
}

// newPeerCode makes a pairing code for this hub.
func (h *peer) newPeerCode(ctx context.Context) (*peerCode, error) {
	ps := h.peerStore()
	if ps == nil {
		return nil, errors.New("no database")
	}
	info := h.selfPeerInfo()
	if !h.canPeer(info) {
		return nil, errNoTLS
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return nil, err
	}
	code := "jx_" + hex.EncodeToString(secret[:])
	expires := time.Now().UTC().Add(peerCodeLife)
	if err := ps.CreatePeerCode(ctx, hashToken(code), expires); err != nil {
		return nil, err
	}
	q := url.Values{"hub": {info.HubID}, "name": {info.Name}, "fp": {info.FP}, "tls": {strconv.Itoa(info.TLSPort)}, "code": {code}}
	if info.FP != "" && info.FPNext != "" && info.FPNext != info.FP {
		q.Set("fp_next", info.FPNext)
	}
	for i, e := range info.Endpoints {
		if i == 6 {
			break
		}
		q.Add("url", e)
	}
	for i, e := range info.PlainEndpoints { // hubs before #4514 skip these
		if i == 3 {
			break
		}
		q.Add("url", e)
	}
	return &peerCode{Code: "persona://peer?" + q.Encode(), ExpiresAt: expires}, nil
}

type parsedPeerCode struct {
	hubID, name, fp, fpNext, secret string
	tlsPort                         int
	endpoints                       []string
}

func parsePeerCode(raw string) (*parsedPeerCode, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "persona" || u.Host != "peer" {
		return nil, i18n.Err("hub-peer_pair.not_a_code")
	}
	q := u.Query()
	p := &parsedPeerCode{hubID: q.Get("hub"), name: q.Get("name"), fp: strings.TrimSpace(q.Get("fp")), fpNext: strings.TrimSpace(q.Get("fp_next")), secret: q.Get("code")}
	if p.fpNext != "" {
		if p.fp == "" || !link.ValidPin(p.fpNext) {
			return nil, i18n.Err("hub-peer_pair.incomplete")
		}
		if p.fpNext == p.fp {
			p.fpNext = ""
		}
	}
	p.tlsPort, _ = strconv.Atoi(q.Get("tls"))
	if p.hubID == "" || !strings.HasPrefix(p.secret, "jx_") {
		return nil, i18n.Err("hub-peer_pair.incomplete")
	}
	p.endpoints = rankEndpoints(q["url"])
	if len(p.endpoints) == 0 {
		return nil, i18n.Err("hub-peer_pair.no_address")
	}
	// No fp only from a hub without a TLS key, which hands out http:// addresses alone (mesh.plaintext).
	if p.fp == "" && slices.ContainsFunc(p.endpoints, func(e string) bool { return !isPlainEndpoint(e) }) {
		return nil, i18n.Err("hub-peer_pair.incomplete")
	}
	return p, nil
}

// joinPeer pairs this hub with the hub whose code it was given (this hub is A).
func (h *peer) joinPeer(ctx context.Context, raw string) (*db.Peer, error) {
	code, err := parsePeerCode(raw)
	if err != nil {
		return nil, err
	}
	ps := h.peerStore()
	if ps == nil || h.Store() == nil {
		return nil, errors.New("no database")
	}
	me := h.selfPeerInfo()
	if !h.canPeer(me) {
		return nil, errNoTLS
	}
	eps := h.PeerDialable(code.endpoints)
	if len(eps) == 0 {
		return nil, errPlainNotAllowed
	}
	if code.hubID == me.HubID {
		return nil, i18n.Err("hub-peer_pair.own_code")
	}
	if old, had := h.pairedWith(code.hubID); had && !link.PinContinues(old.FP, old.FPNext, code.fp) {
		return nil, i18n.Err("hub-peer_pair.fingerprint_changed")
	}
	tok := "jd_" + randomHex(24)
	cred := db.DeviceToken{ID: "dev_" + randomHex(6), Name: peerCredName(code.name, code.hubID), Kind: "peer", Role: rolePeer, MachineID: code.hubID}
	if err := h.Store().CreateDeviceToken(ctx, cred, hashToken(tok)); err != nil {
		return nil, err
	}
	saved := false
	defer func() {
		if !saved {
			_, _ = h.Store().RevokeDeviceToken(context.WithoutCancel(ctx), cred.ID)
			h.forgetToken(cred.ID)
			h.closePeerLinksOf(cred.ID)
		}
	}()
	me.Token = tok
	body, _ := json.Marshal(me)
	client := h.peerClient(code.fp, code.fpNext)
	defer client.CloseIdleConnections()
	got, address, err := raceEndpoints(ctx, eps, func(ctx context.Context, ep string) (peerInfo, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep+peerPairPath, bytes.NewReader(body))
		if err != nil {
			return peerInfo{}, err
		}
		req.Header.Set("Authorization", "Bearer "+code.secret)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return peerInfo{}, err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if resp.StatusCode != http.StatusOK {
			why := apierr.Reason(b) // the other hub's cause, not the summary it localized it into (#5728)
			if resp.StatusCode == http.StatusUnauthorized {
				why = i18n.T(h.contextLang(ctx), "hub-peer_pair.code_invalid")
			}
			if why == "" {
				why = resp.Status
			}
			return peerInfo{}, i18n.Err("hub-peer_pair.refused", i18n.Args{"err": why})
		}
		var out peerInfo
		if err := json.Unmarshal(b, &out); err != nil || out.Token == "" {
			return peerInfo{}, i18n.Err("hub-peer_pair.no_credentials")
		}
		return out, nil
	}, func(peerInfo) {})
	if err == nil && got.HubID != code.hubID {
		err = i18n.Err("hub-peer_pair.wrong_hub", i18n.Args{"got": strconv.Quote(got.HubID), "want": strconv.Quote(code.hubID)})
	}
	if err != nil {
		return nil, err
	}
	sealed, err := h.sealKey(got.Token)
	if err != nil {
		return nil, err
	}
	peerFP, peerFPNext := code.fp, code.fpNext
	gotFP, gotFPNext := strings.TrimSpace(got.FP), strings.TrimSpace(got.FPNext)
	if gotFPNext != "" && (code.fp == "" || !link.ValidPin(gotFPNext)) {
		return nil, errors.New("peer returned invalid fp_next")
	}
	if code.fp != "" && gotFP != "" {
		if !link.PinContinues(code.fp, code.fpNext, gotFP) {
			return nil, i18n.Err("hub-peer_pair.fingerprint_changed")
		}
		peerFP, peerFPNext, _ = link.ApplyPinAnnouncement(code.fp, code.fpNext, gotFP, gotFPNext)
	}
	p := db.Peer{HubID: got.HubID, Name: got.Name, FP: peerFP, FPNext: peerFPNext, Endpoints: rankEndpoints(slices.Concat(got.Endpoints, got.PlainEndpoints, code.endpoints)),
		Token: sealed, CredentialID: cred.ID}
	center := got.Center
	if center == "" {
		center = got.HubID
	}
	if got.Instance != "" {
		h.rememberDRCenterInstance(center, got.Instance)
	}
	if err := h.savePeer(ctx, p, meshGroup{center, got.Term}); err != nil {
		return nil, err
	}
	saved = true
	h.logf("mesh: paired with %q (%s) via %s", got.Name, got.HubID, address)
	return &p, nil
}

func peerCredName(name, hubID string) string {
	if strings.TrimSpace(name) == "" {
		name = shortID(hubID)
	}
	return "互联：" + clip(oneLine(name), 60)
}

// Commit the pairing and its election together. After a crash, the first link
// must advertise the selected primary even if neither hub saw a record yet.
func (h *peer) savePeer(ctx context.Context, p db.Peer, group meshGroup) error {
	h.groupMu.Lock()
	cur := h.groupState()
	old, had := h.pairedWith(p.HubID)
	group, err := h.proposeGroupLocked(cur, group, true)
	if err == nil {
		group, err = h.persistJoinedPeer(ctx, p, cur, group)
	}
	if err != nil {
		h.groupMu.Unlock()
		return err
	}
	if had && old.CredentialID != "" && old.CredentialID != p.CredentialID {
		if h.Store() != nil {
			if _, err := h.Store().RevokeDeviceToken(ctx, old.CredentialID); err != nil {
				h.logf("mesh: revoke the old credential of %s: %v", p.HubID, err)
			}
		}
		h.forgetToken(old.CredentialID)
		h.closePeerLinksOf(old.CredentialID)
	}
	h.pendingLocal = meshGroup{}
	h.installGroup(cur, group, "joined the group of "+clip(oneLine(p.Name), 40))
	h.publishPeer(p)
	h.groupMu.Unlock()
	h.startDialer(p.HubID)
	return nil
}

func (h *peer) persistJoinedPeer(ctx context.Context, p db.Peer, cur, group meshGroup) (meshGroup, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	self := h.hubID()
	if pg := h.StoreDB(); pg != nil {
		err := pg.Transaction(ctx, func(tx pgx.Tx) error {
			endpoints, _ := json.Marshal(nonNilSlice(p.Endpoints))
			_, err := tx.Exec(ctx, `INSERT INTO peers (hub_id, name, fp, fp_next, endpoints, token, credential_id) VALUES ($1,$2,$3,$4,$5,$6,$7)
				ON CONFLICT (hub_id) DO UPDATE SET name=$2, fp=$3, fp_next=$4, endpoints=$5, token=$6, credential_id=$7, updated_at=now()`,
				p.HubID, p.Name, p.FP, p.FPNext, endpoints, p.Token, p.CredentialID)
			if err != nil {
				return err
			}
			group, err = persistGroup(ctx, tx.QueryRow, self, group, true)
			return err
		})
		return group, err
	}
	// Stores without transactions must finish the election before saving the
	// peer. Restore the previous election if the pairing itself is refused.
	cs := h.centerStore()
	if cs == nil {
		return cur, errMeshElection
	}
	ps := h.peerStore()
	if ps == nil {
		return cur, errors.New("no database")
	}
	if err := cs.SaveMeshGroup(ctx, self, group.Center, group.Term); err != nil {
		return cur, err
	}
	if err := ps.SavePeer(ctx, p); err != nil {
		undo, stopUndo := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stopUndo()
		return cur, errors.Join(err, cs.SaveMeshGroup(undo, self, cur.Center, cur.Term))
	}
	return group, nil
}

// peerSaved puts a pairing into the running mesh: the old link (other credentials) goes, the dialer starts.
func (h *peer) peerSaved(p db.Peer) {
	h.publishPeer(p)
	h.startDialer(p.HubID)
}

func (h *peer) publishPeer(p db.Peer) {
	h.mu.Lock()
	meshPut(&h.peers, p.HubID, p)
	delete(h.dialErr, p.HubID)
	old := h.links[p.HubID]
	h.mu.Unlock()
	if old != nil {
		old.close(peerCloseDuplicate, "paired again")
	}
	h.meshTouch()
}

// servePeerPair is POST /api/v1/peer/pair: another hub (A) brings this hub's code (this hub is B).
func (h *peer) servePeerPair(w http.ResponseWriter, r *http.Request) {
	p := h.PrincipalOf(r.Context())
	if p.Role != rolePeerPair || p.PairHash == "" {
		writeErr(w, http.StatusForbidden, errors.New("pairing two hubs needs a pairing code"))
		return
	}
	if r.TLS == nil && !h.PlainPeerRequest(r) {
		h.securityError(w, r, http.StatusForbidden, "tls_required", 0)
		return
	}
	ps := h.peerStore()
	if ps == nil || h.Store() == nil {
		writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
		return
	}
	var req peerInfo
	if err := decodeJSONBody(w, r, &req, 64<<10); err != nil {
		writeBodyErr(w, err, err)
		return
	}
	me := h.selfPeerInfo()
	req.FP = strings.TrimSpace(req.FP)
	reqFPNext := strings.TrimSpace(req.FPNext)
	switch {
	case !h.canPeer(me):
		writeErr(w, http.StatusConflict, errNoTLS)
		return
	case req.HubID == "" || req.HubID == me.HubID || (req.FP == "" && !h.PlainPeersOn()) || !strings.HasPrefix(req.Token, "jd_"):
		writeErr(w, http.StatusBadRequest, errors.New("hub_id, fp and token are required, and the hub_id must be another hub's"))
		return
	case req.FP != "" && !link.ValidPin(req.FP):
		writeErr(w, http.StatusBadRequest, errors.New("invalid fp"))
		return
	case reqFPNext != "" && (req.FP == "" || !link.ValidPin(reqFPNext)):
		writeErr(w, http.StatusBadRequest, errors.New("invalid fp_next"))
		return
	}
	if reqFPNext == req.FP {
		reqFPNext = ""
	}
	sealed, err := h.sealKey(req.Token)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	tok := "jd_" + randomHex(24)
	cred := db.DeviceToken{ID: "dev_" + randomHex(6), Name: peerCredName(req.Name, req.HubID), Kind: "peer", Role: rolePeer, MachineID: req.HubID}
	peer := db.Peer{HubID: req.HubID, Name: clip(oneLine(req.Name), 64), FP: req.FP, FPNext: reqFPNext, Endpoints: rankEndpoints(slices.Concat(req.Endpoints, req.PlainEndpoints)),
		Token: sealed, CredentialID: cred.ID}
	old, had := h.pairedWith(req.HubID)
	if had && !link.PinContinues(old.FP, old.FPNext, req.FP) {
		// Whoever holds a code must not take over a paired hub's place by claiming its hub_id.
		writeErr(w, http.StatusConflict, errors.New("already paired with that hub_id under another key: unpair it first"))
		return
	}
	ok, err := ps.RedeemPeerCode(r.Context(), p.PairHash, peer, cred, hashToken(tok))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok {
		h.securityError(w, r, http.StatusUnauthorized, "", 0)
		return
	}
	if had && old.CredentialID != cred.ID {
		h.forgetToken(old.CredentialID)
		h.closePeerLinksOf(old.CredentialID)
	}
	if req.Instance != "" {
		if req.Center != "" {
			h.rememberDRCenterInstance(req.Center, req.Instance)
		} else {
			h.rememberDRCenterInstance(req.HubID, req.Instance)
		}
	}
	h.peerSaved(peer)
	h.logf("mesh: paired with %q (%s)", peer.Name, peer.HubID)
	me.Token = tok
	writeJSON(w, me)
}

// unpairPeer ends a pairing from this side: the credential this hub issued is revoked, the other hub told (when it
// can be reached), the link closed and the dialing stopped.
func (h *peer) unpairPeer(ctx context.Context, hubID string, tell bool) (bool, error) {
	h.mu.Lock()
	row, ok := h.peers[hubID]
	h.mu.Unlock()
	if !ok {
		return false, nil
	}
	if tell {
		if l := h.peerLinkTo(hubID); l != nil {
			cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, err := buswire.Call(cctx, l.RPC, peerUnpairMethod, buswire.None{})
			cancel()
			if err != nil {
				return false, err
			}
		}
	}
	if ps := h.peerStore(); ps != nil {
		if _, err := ps.DeletePeer(ctx, hubID); err != nil {
			return false, err
		}
	}
	h.mu.Lock()
	cur := h.peers[hubID]
	delete(h.peers, hubID)
	delete(h.committedPeers, hubID)
	delete(h.dialErr, hubID)
	delete(h.seenPending, hubID)
	delete(h.peerReadRetry, hubID)
	l := h.links[hubID]
	delete(h.links, hubID)
	h.mu.Unlock()
	h.stopDialer(hubID)
	revokeCred := func(credID string) {
		if credID == "" {
			return
		}
		if h.Store() != nil {
			rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			if _, err := h.Store().RevokeDeviceToken(rctx, credID); err != nil {
				h.logf("mesh: revoke the credential of %s: %v", hubID, err)
			}
			rcancel()
		}
		h.forgetToken(credID)
	}
	revokeCred(row.CredentialID)
	if cur.CredentialID != row.CredentialID {
		revokeCred(cur.CredentialID)
	}
	if l != nil {
		l.close(peerCloseUnpaired, "unpaired")
	}
	h.meshTouch()
	h.meshRebuild()
	if v := h.Host.View(); v != nil && !v.Reachable(hubID) {
		h.mu.Lock()
		if _, paired := h.peers[hubID]; !paired {
			h.forgetRecordLocked(hubID)
		}
		h.mu.Unlock()
		h.meshRebuild()
	}
	h.logf("mesh: unpaired %q (%s)", row.Name, hubID)
	h.leftGroup() // no peer left: this hub is its own center again
	h.fleetRegroup()
	return true, nil
}

// peerUnpaired: the other hub ended the pairing; this side forgets it too.
func (h *peer) peerUnpaired(hubID string) {
	if _, err := h.unpairPeer(context.Background(), hubID, false); err != nil {
		h.logf("mesh: %s unpaired this hub: %v", hubID, err)
	}
}

// peerForCredential is the paired hub a credential was issued to ("" for none).
func (h *peer) peerForCredential(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for hid, p := range h.peers {
		if p.CredentialID == id {
			return hid
		}
	}
	return ""
}

// peerPairPrincipal is the principal of a hub pairing code (jx_…), valid until used or expired.
func (h *peer) peerPairPrincipal(ctx context.Context, tok string) (principal, bool) {
	ps := h.peerStore()
	if ps == nil {
		return principal{}, false
	}
	hash := hashToken(tok)
	ok, err := ps.PeerCodeValid(ctx, hash)
	if err != nil || !ok {
		return principal{}, false
	}
	return principal{ID: "peerpair_" + hash[:12], Role: rolePeerPair, PairHash: hash}, true
}

// pairedWith is the pairing with a hub, if there is one.
func (h *peer) pairedWith(hubID string) (db.Peer, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.peers[hubID]
	return p, ok
}

// ProbeHubInfo is the public health summary returned by ProbeHub.
type ProbeHubInfo = probeHubInfo

type probeHubInfo struct {
	HubID   wireids.HubID `json:"hub_id"`
	Name    string        `json:"name"`
	TLSPort int           `json:"tls_port"`
	FP      string        `json:"fp"`
	FPNext  string        `json:"fp_next,omitempty"`
	Version string        `json:"version"`
}

// ProbeHub reads another hub's GET /api/v1/health for the admin page to check before pairing: that request only, no
// redirects, a few seconds, a small body, and only these fields of what it says.
func ProbeHub(ctx context.Context, address string) (ProbeHubInfo, error) {
	address = strings.TrimSpace(address)
	var bases []string
	if strings.Contains(address, "://") {
		u, err := url.Parse(address)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return ProbeHubInfo{}, i18n.Err("hub-peer_admin.bad_address")
		}
		bases = []string{u.Scheme + "://" + u.Host}
	} else {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return ProbeHubInfo{}, i18n.Err("hub-peer_admin.needs_port")
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return ProbeHubInfo{}, i18n.Err("hub-peer_admin.bad_port")
		}
		hp := net.JoinHostPort(strings.Trim(host, "[]"), port)
		bases = []string{"https://" + hp, "http://" + hp}
	}
	client := &http.Client{Timeout: 5 * time.Second,
		Transport:     &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}, // fp is what is shown to check
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	var last error
	for _, base := range bases {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/health", nil)
		if err != nil {
			return ProbeHubInfo{}, err
		}
		resp, err := client.Do(req)
		if err != nil {
			last = err
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			last = i18n.Err("hub-peer_admin.status", i18n.Args{"status": resp.Status})
			continue
		}
		var hv struct {
			HubID   wireids.HubID `json:"hub_id"`
			Name    string        `json:"hub_name"`
			TLSPort int           `json:"tls_port"`
			FP      string        `json:"fp"`
			FPNext  string        `json:"fp_next"`
			Version string        `json:"version"`
		}
		if err := json.Unmarshal(b, &hv); err != nil || hv.HubID == "" {
			last = i18n.Err("hub-peer_admin.not_a_hub")
			continue
		}
		fpNext := strings.TrimSpace(hv.FPNext)
		if fpNext == hv.FP || !link.ValidPin(fpNext) {
			fpNext = ""
		}
		return ProbeHubInfo{HubID: hv.HubID, Name: hv.Name, TLSPort: hv.TLSPort, FP: hv.FP, FPNext: fpNext, Version: hv.Version}, nil
	}
	return ProbeHubInfo{}, i18n.Err("hub-peer_admin.unreachable", i18n.Args{"err": i18n.Localize(last, i18n.From(ctx).Or(i18n.Default))})
}
