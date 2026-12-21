package federation

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/link"
)

func genTestPinCert(t *testing.T, host string) (tls.Certificate, string) {
	t.Helper()
	cert, fp, err := link.LoadOrCreateHubTLS(filepath.Join(t.TempDir(), "tls"), []string{host}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	return cert, fp
}

func TestPeerClientDualPinVerification(t *testing.T) {
	c1, fp1 := genTestPinCert(t, "127.0.0.1")
	c2, fp2 := genTestPinCert(t, "127.0.0.1")
	c3, _ := genTestPinCert(t, "127.0.0.1")

	var mu sync.RWMutex
	active := &c1
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			mu.RLock()
			defer mu.RUnlock()
			return active, nil
		},
	})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(tlsLn) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	target := "https://" + ln.Addr().String()

	// Dual-pin client accepts cert1 and cert2, and rejects cert3.
	c := (&peer{}).peerClient(fp1, fp2)
	resp, err := c.Get(target)
	if err != nil {
		t.Fatalf("dial cert1 with {fp1, fp2}: %v", err)
	}
	resp.Body.Close()

	mu.Lock()
	active = &c2
	mu.Unlock()
	c.CloseIdleConnections()
	resp, err = c.Get(target)
	if err != nil {
		t.Fatalf("dial cert2 with {fp1, fp2}: %v", err)
	}
	resp.Body.Close()

	mu.Lock()
	active = &c3
	mu.Unlock()
	c.CloseIdleConnections()
	if resp, err := c.Get(target); err == nil {
		resp.Body.Close()
		t.Fatal("dual-pin peerClient accepted unpinned cert3")
	}
}

func TestParsePeerCodeAndProbeHubFPNext(t *testing.T) {
	_, fp1 := genTestPinCert(t, "127.0.0.1")
	_, fp2 := genTestPinCert(t, "127.0.0.1")

	q := url.Values{
		"code":    {"jx_abc"},
		"hub":     {"hub-remote"},
		"name":    {"Remote"},
		"fp":      {fp1},
		"fp_next": {fp2},
		"tls":     {"18662"},
		"url":     {"https://203.0.113.20:18662"},
	}
	parsed, err := ParsePeerCode("persona://peer?" + q.Encode())
	if err != nil {
		t.Fatalf("ParsePeerCode: %v", err)
	}
	if parsed.fp != fp1 || parsed.fpNext != fp2 {
		t.Fatalf("parsed pins = (%q, %q), want (%q, %q)", parsed.fp, parsed.fpNext, fp1, fp2)
	}

	// Duplicate fp_next is cleared cleanly; malformed fp_next is rejected!
	q.Set("fp_next", fp1)
	parsedDup, err := ParsePeerCode("persona://peer?" + q.Encode())
	if err != nil || parsedDup.fpNext != "" {
		t.Fatalf("duplicate fp_next not cleared: %+v %v", parsedDup, err)
	}
	q.Set("fp_next", "not-valid")
	if _, err := ParsePeerCode("persona://peer?" + q.Encode()); err == nil {
		t.Fatal("malformed fp_next in peer code must be rejected")
	}

	// ProbeHub decodes optional fp_next from /api/v1/health and ignores invalid values.
	healthFPNext := fp2
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/health" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"hub_id":   "hub-remote",
			"hub_name": "Remote",
			"tls_port": 18662,
			"fp":       fp1,
			"fp_next":  healthFPNext,
			"version":  "v1.0.0",
		})
	}))
	defer srv.Close()

	info, err := ProbeHub(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("ProbeHub: %v", err)
	}
	if info.FP != fp1 || info.FPNext != fp2 {
		t.Fatalf("ProbeHub pins = (%q, %q), want (%q, %q)", info.FP, info.FPNext, fp1, fp2)
	}

	healthFPNext = "malformed"
	info, err = ProbeHub(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("ProbeHub malformed fp_next: %v", err)
	}
	if info.FPNext != "" {
		t.Fatalf("ProbeHub kept malformed fp_next %q", info.FPNext)
	}
}

// --- Adversarial harness for ServePeerPair, JoinPeer, Gossip Auth, and FlushPeerSeen ---

type testPeerMemStore struct {
	mu           sync.Mutex
	peers        map[string]db.Peer
	codes        map[string]bool
	tokens       map[string]db.DeviceToken
	group        Group
	onWriteStart func(p db.Peer) // optional synchronization hook for race tests
}

func newTestPeerMemStore() *testPeerMemStore {
	return &testPeerMemStore{
		peers:  map[string]db.Peer{},
		codes:  map[string]bool{},
		tokens: map[string]db.DeviceToken{},
	}
}

func (s *testPeerMemStore) Peers(_ context.Context) ([]db.Peer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.Peer, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p)
	}
	return out, nil
}
func (s *testPeerMemStore) SavePeer(_ context.Context, p db.Peer) error {
	s.mu.Lock()
	s.peers[p.HubID] = p
	s.mu.Unlock()
	return nil
}
func (s *testPeerMemStore) UpdatePeerSeen(_ context.Context, hubID, name string, endpoints []string) error {
	s.mu.Lock()
	if p, ok := s.peers[hubID]; ok {
		p.Name, p.Endpoints = name, endpoints
		s.peers[hubID] = p
	}
	s.mu.Unlock()
	return nil
}
func (s *testPeerMemStore) UpdatePeerSeenWithPins(_ context.Context, p db.Peer) (bool, error) {
	if s.onWriteStart != nil {
		s.onWriteStart(p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.peers[p.HubID]
	if !ok || cur.CredentialID != p.CredentialID || cur.Token != p.Token {
		return false, nil
	}
	cur.Name, cur.Endpoints, cur.FP, cur.FPNext = p.Name, p.Endpoints, p.FP, p.FPNext
	s.peers[p.HubID] = cur
	return true, nil
}
func (s *testPeerMemStore) DeletePeer(_ context.Context, hubID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.peers[hubID]
	delete(s.peers, hubID)
	return ok, nil
}
func (s *testPeerMemStore) CreatePeerCode(_ context.Context, hash string, _ time.Time) error {
	s.mu.Lock()
	s.codes[hash] = true
	s.mu.Unlock()
	return nil
}
func (s *testPeerMemStore) PeerCodeValid(_ context.Context, hash string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.codes[hash], nil
}
func (s *testPeerMemStore) RedeemPeerCode(_ context.Context, codeHash string, p db.Peer, cred db.DeviceToken, _ string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.codes[codeHash] {
		return false, nil
	}
	delete(s.codes, codeHash)
	s.peers[p.HubID] = p
	s.tokens[cred.ID] = cred
	return true, nil
}
func (s *testPeerMemStore) CreateDeviceToken(_ context.Context, t db.DeviceToken, _ string) error {
	s.mu.Lock()
	s.tokens[t.ID] = t
	s.mu.Unlock()
	return nil
}
func (s *testPeerMemStore) RevokeDeviceToken(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.tokens[id]
	delete(s.tokens, id)
	return ok, nil
}
func (s *testPeerMemStore) MeshGroup(_ context.Context, _ string) (string, int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.group.Center, s.group.Term, s.group.Center != "", nil
}
func (s *testPeerMemStore) SaveMeshGroup(_ context.Context, _, center string, term int64) error {
	s.mu.Lock()
	s.group = Group{Center: center, Term: term}
	s.mu.Unlock()
	return nil
}
func (s *testPeerMemStore) AppTokens(_ context.Context) ([]db.ExportedToken, error) { return nil, nil }
func (s *testPeerMemStore) ImportDeviceTokens(_ context.Context, _ []db.ExportedToken) (int, error) {
	return 0, nil
}
func (s *testPeerMemStore) RevokedAppTokens(_ context.Context) ([]db.ExportedToken, error) {
	return nil, nil
}
func (s *testPeerMemStore) ApplyRevokedTokens(_ context.Context, _ []db.ExportedToken) ([]string, error) {
	return nil, nil
}

type stubPeerHost struct {
	Host
	id, name      string
	port          int
	fp, fpNext    string
	store         *testPeerMemStore
	principal     Principal
	group         Group
	tlsPinsCalled int
}

func (h *stubPeerHost) HubID() string                         { return h.id }
func (h *stubPeerHost) HubName() string                       { return h.name }
func (h *stubPeerHost) Version() string                       { return "test" }
func (h *stubPeerHost) Logf(string, ...any)                   {}
func (h *stubPeerHost) ContextLang(context.Context) i18n.Lang { return i18n.En }
func (h *stubPeerHost) TLSPin() (int, string)                 { return h.port, h.fp }
func (h *stubPeerHost) TLSPins() (int, string, string) {
	h.tlsPinsCalled++
	return h.port, h.fp, h.fpNext
}
func (h *stubPeerHost) SealKey(s string) (string, error) { return "sealed:" + s, nil }
func (h *stubPeerHost) OpenKey(s string) (string, error) {
	return strings.TrimPrefix(s, "sealed:"), nil
}
func (h *stubPeerHost) PlainPeersOn() bool                                   { return false }
func (h *stubPeerHost) PlainEndpoints() []string                             { return nil }
func (h *stubPeerHost) PlainPeerRequest(*http.Request) bool                  { return false }
func (h *stubPeerHost) PeerDialable(eps []string) []string                   { return eps }
func (h *stubPeerHost) EndpointList() []EndpointInfo                         { return nil }
func (h *stubPeerHost) Store() TokenStore                                    { return h.store }
func (h *stubPeerHost) StoreDB() *db.DB                                      { return nil }
func (h *stubPeerHost) PeerStore() PeerStore                                 { return h.store }
func (h *stubPeerHost) CenterStore() CenterStore                             { return h.store }
func (h *stubPeerHost) Group() Group                                         { return h.group }
func (h *stubPeerHost) DRCenterInstance() string                             { return "" }
func (h *stubPeerHost) RememberDRCenterInstance(string, string)              {}
func (h *stubPeerHost) ProposeGroupLocked(_, g Group, _ bool) (Group, error) { return g, nil }
func (h *stubPeerHost) InstallGroup(_, next Group, _ string)                 { h.group = next }
func (h *stubPeerHost) ForgetToken(string)                                   {}
func (h *stubPeerHost) MeshTouch()                                           {}
func (h *stubPeerHost) PrincipalOf(context.Context) Principal                { return h.principal }
func (h *stubPeerHost) DecodeJSONBody(_ http.ResponseWriter, r *http.Request, v any, _ int64) error {
	return json.NewDecoder(r.Body).Decode(v)
}
func (h *stubPeerHost) WriteBodyErr(w http.ResponseWriter, err, bad error) {
	if err == nil {
		err = bad
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

func newTestMeshHandle() *Mesh {
	var mu, groupMu sync.Mutex
	var running, dirty bool
	var epoch int64
	var serial uint64
	var pending Group
	peers := map[string]db.Peer{}
	links := map[string]*Link{}
	records := map[string]*Record{}
	seenAt := map[string]time.Time{}
	dialers := map[string]*Dialer{}
	seenPending := map[string]db.Peer{}
	dialErr := map[string]DialState{}
	committed := map[string]string{}
	retry := map[string]struct{}{}
	seenWake := make(chan struct{}, 1)
	ctx := context.Background()
	return &Mesh{
		Mu: &mu, GroupMu: &groupMu, Running: &running, Ctx: &ctx, Dirty: &dirty, Epoch: &epoch, LinkSerial: &serial,
		Peers: &peers, Links: &links, Records: &records, SeenAt: &seenAt, Dialers: &dialers,
		SeenWake: &seenWake, SeenPending: &seenPending, DialErr: &dialErr, CommittedPeers: &committed, PeerReadRetry: &retry,
		PendingLocal: &pending,
	}
}

func TestServePeerPairAdversarialPinContinuity(t *testing.T) {
	_, fpSelf := genTestPinCert(t, "127.0.0.1")
	_, fpA1 := genTestPinCert(t, "127.0.0.1")
	_, fpA2 := genTestPinCert(t, "127.0.0.1")
	_, fpA3 := genTestPinCert(t, "127.0.0.1")
	_, fpEvil := genTestPinCert(t, "127.0.0.1")

	st := newTestPeerMemStore()
	st.codes["pair-hash-1"] = true
	st.codes["pair-hash-2"] = true
	st.codes["pair-hash-3"] = true

	ms := newTestMeshHandle()
	(*ms.Peers)["hub-a"] = db.Peer{HubID: "hub-a", Name: "A", FP: fpA1, FPNext: fpA2, CredentialID: "dev_old", Token: "sealed:old"}

	host := &stubPeerHost{
		id: "hub-b", name: "B", port: 18662, fp: fpSelf, store: st,
		group:     Group{Center: "hub-b", Term: 1},
		principal: Principal{ID: "peerpair_1", Role: rolePeerPair, PairHash: "pair-hash-1"},
	}
	p := NewPeer(host, ms, &TunnelState{}, nil)

	postPair := func(pairHash string, body peerInfo) *httptest.ResponseRecorder {
		host.principal.PairHash = pairHash
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, peerPairPath, bytes.NewReader(raw))
		req.TLS = &tls.ConnectionState{}
		rec := httptest.NewRecorder()
		p.ServePeerPair(rec, req)
		return rec
	}

	// 1. P0 hijack attempt: attacker submits {fp: fpEvil, fp_next: fpA1} claiming hub-a -> MUST be 409!
	rec := postPair("pair-hash-1", peerInfo{HubID: "hub-a", Name: "Evil", FP: fpEvil, FPNext: fpA1, Token: "jd_evil123456"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("hijack {fp: fpEvil, fp_next: fpA1}: got HTTP %d %s, want 409", rec.Code, rec.Body.String())
	}

	// 2. Malformed fp or fp_next -> MUST be 400!
	rec = postPair("pair-hash-1", peerInfo{HubID: "hub-a", Name: "A", FP: fpA1, FPNext: "not-valid", Token: "jd_valid123456"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed fp_next: got HTTP %d %s, want 400", rec.Code, rec.Body.String())
	}
	rec = postPair("pair-hash-1", peerInfo{HubID: "hub-new", Name: "New", FP: "not-valid", Token: "jd_valid123456"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed fp: got HTTP %d %s, want 400", rec.Code, rec.Body.String())
	}

	// 3. Legitimate rotation continuity: hub-a rotated to fpA2 and prepared fpA3 -> 200 and persisted!
	rec = postPair("pair-hash-2", peerInfo{HubID: "hub-a", Name: "A", FP: fpA2, FPNext: fpA3, Token: "jd_rotated1234"})
	if rec.Code != http.StatusOK {
		t.Fatalf("valid rotation re-pair: got HTTP %d %s, want 200", rec.Code, rec.Body.String())
	}
	saved := st.peers["hub-a"]
	if saved.FP != fpA2 || saved.FPNext != fpA3 {
		t.Fatalf("persisted pins = (%q, %q), want (%q, %q)", saved.FP, saved.FPNext, fpA2, fpA3)
	}
	// Verify selfPeerInfo used atomic TLSPins().
	if host.tlsPinsCalled == 0 {
		t.Fatal("selfPeerInfo did not call atomic TLSPins()")
	}
}

func TestJoinPeerAdversarialAndRotationResponseMerge(t *testing.T) {
	cSelf, fpSelf := genTestPinCert(t, "127.0.0.1")
	_ = cSelf
	cB1, fpB1 := genTestPinCert(t, "127.0.0.1")
	cB2, fpB2 := genTestPinCert(t, "127.0.0.1")
	_, fpB3 := genTestPinCert(t, "127.0.0.1")
	_, fpEvil := genTestPinCert(t, "127.0.0.1")

	var mu sync.RWMutex
	activeCert := &cB1
	reply := peerInfo{HubID: "hub-b", Name: "B", FP: fpB1, FPNext: "", Token: "jd_from_b", Center: "hub-b", Term: 2}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsLn := tls.NewListener(ln, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			mu.RLock()
			defer mu.RUnlock()
			return activeCert, nil
		},
	})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.RLock()
		out := reply
		mu.RUnlock()
		_ = json.NewEncoder(w).Encode(out)
	})}
	go func() { _ = srv.Serve(tlsLn) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	peerURL := "https://" + ln.Addr().String()

	makeCode := func(fp, fpNext string) string {
		q := url.Values{"hub": {"hub-b"}, "name": {"B"}, "fp": {fp}, "tls": {"18662"}, "code": {"jx_code123"}, "url": {peerURL}}
		if fpNext != "" {
			q.Set("fp_next", fpNext)
		}
		return "persona://peer?" + q.Encode()
	}

	st := newTestPeerMemStore()
	ms := newTestMeshHandle()
	host := &stubPeerHost{id: "hub-a", name: "A", port: 18662, fp: fpSelf, store: st, group: Group{Center: "hub-a", Term: 1}}
	p := NewPeer(host, ms, &TunnelState{}, nil)

	// 1. P0 hijack: already paired with hub-b@fpB1, incoming code {fp: fpEvil, fp_next: fpB1} MUST fail!
	(*ms.Peers)["hub-b"] = db.Peer{HubID: "hub-b", Name: "B", FP: fpB1, CredentialID: "dev_old", Token: "sealed:old"}
	if _, err := p.JoinPeer(context.Background(), makeCode(fpEvil, fpB1)); err == nil {
		t.Fatal("joinPeer allowed asymmetric hijack {fp: fpEvil, fp_next: oldFP}")
	}

	// 2. Abort during code lifetime: code carries {fpB1, fpB2}, remote replies {fpB1, ""} -> stale fpB2 cleared!
	delete(*ms.Peers, "hub-b")
	mu.Lock()
	activeCert = &cB1
	reply = peerInfo{HubID: "hub-b", Name: "B", FP: fpB1, FPNext: "", Token: "jd_from_b_1", Center: "hub-b", Term: 2}
	mu.Unlock()
	got, err := p.JoinPeer(context.Background(), makeCode(fpB1, fpB2))
	if err != nil {
		t.Fatalf("joinPeer after remote abort: %v", err)
	}
	if got.FP != fpB1 || got.FPNext != "" {
		t.Fatalf("after abort got (%q, %q), want (%q, \"\")", got.FP, got.FPNext, fpB1)
	}

	// 3. Commit + re-prepare during code lifetime: code carries {fpB1, fpB2}, remote now serves cB2 and replies {fpB2, fpB3}!
	mu.Lock()
	activeCert = &cB2
	reply = peerInfo{HubID: "hub-b", Name: "B", FP: fpB2, FPNext: fpB3, Token: "jd_from_b_2", Center: "hub-b", Term: 3}
	mu.Unlock()
	got, err = p.JoinPeer(context.Background(), makeCode(fpB1, fpB2))
	if err != nil {
		t.Fatalf("joinPeer after commit+re-prepare: %v", err)
	}
	if got.FP != fpB2 || got.FPNext != fpB3 {
		t.Fatalf("after commit+re-prepare got (%q, %q), want (%q, %q)", got.FP, got.FPNext, fpB2, fpB3)
	}

	// 4. Remote returns malformed fp_next -> MUST fail!
	mu.Lock()
	reply = peerInfo{HubID: "hub-b", Name: "B", FP: fpB2, FPNext: "malformed", Token: "jd_from_b_3", Center: "hub-b", Term: 4}
	mu.Unlock()
	if _, err := p.JoinPeer(context.Background(), makeCode(fpB2, fpB3)); err == nil {
		t.Fatal("joinPeer accepted malformed got.FPNext")
	}

	// 5. N-1 remote omits got.FP and got.FPNext -> falls back cleanly to (code.fp, code.fpNext).
	mu.Lock()
	reply = peerInfo{HubID: "hub-b", Name: "B", FP: "", FPNext: "", Token: "jd_from_b_4", Center: "hub-b", Term: 5}
	mu.Unlock()
	got, err = p.JoinPeer(context.Background(), makeCode(fpB2, fpB3))
	if err != nil {
		t.Fatalf("joinPeer N-1 empty got.FP: %v", err)
	}
	if got.FP != fpB2 || got.FPNext != fpB3 {
		t.Fatalf("N-1 fallback got (%q, %q), want (%q, %q)", got.FP, got.FPNext, fpB2, fpB3)
	}
}

func TestMeshGossipCannotHijackPeerPinsAndResolvedMemberPins(t *testing.T) {
	_, fpB1 := genTestPinCert(t, "127.0.0.1")
	_, fpB2 := genTestPinCert(t, "127.0.0.1")
	_, fpEvil := genTestPinCert(t, "127.0.0.1")

	peerB := db.Peer{HubID: "hub-b", Name: "B", FP: fpB1, CredentialID: "dev_b", Token: "sealed:b"}

	// Item 2 [P0]: 2-step forged gossip from compromised Hub C targeting Hub B MUST NEVER alter peerB!
	after1, changed1 := ApplyDirectPeerRecordPins("hub-c", "hub-b", peerB, fpB1, fpEvil)
	if changed1 || after1.FP != fpB1 || after1.FPNext != "" {
		t.Fatalf("gossip step 1 mutated peerB: %+v changed=%v", after1, changed1)
	}
	after2, changed2 := ApplyDirectPeerRecordPins("hub-c", "hub-b", after1, fpEvil, "")
	if changed2 || after2.FP != fpB1 || after2.FPNext != "" {
		t.Fatalf("gossip step 2 mutated peerB: %+v changed=%v", after2, changed2)
	}
	// Empty sender (persisted/reconciled record) MUST NOT mutate pins either.
	afterNil, changedNil := ApplyDirectPeerRecordPins("", "hub-b", peerB, fpB1, fpEvil)
	if changedNil || afterNil.FPNext != "" {
		t.Fatalf("nil-sender record mutated peerB: %+v", afterNil)
	}

	// reconcilePeerRecord must NOT mutate pins from persisted gossiped ms.Records!
	ms := newTestMeshHandle()
	(*ms.Peers)["hub-b"] = peerB
	(*ms.Records)["hub-b"] = &Record{HubID: "hub-b", Name: "B-renamed", FP: fpB1, FPNext: fpEvil}
	ms.Mu.Lock()
	ms.reconcilePeerRecord(peerB)
	ms.Mu.Unlock()
	if (*ms.Peers)["hub-b"].FPNext != "" {
		t.Fatalf("reconcilePeerRecord leaked gossiped fp_next: %+v", (*ms.Peers)["hub-b"])
	}

	// Direct authenticated record from Hub B itself DOES apply prepare -> commit.
	directPrep, chP := ApplyDirectPeerRecordPins("hub-b", "hub-b", peerB, fpB1, fpB2)
	if !chP || directPrep.FP != fpB1 || directPrep.FPNext != fpB2 {
		t.Fatalf("direct prepare failed: %+v ch=%v", directPrep, chP)
	}
	directCommit, chC := ApplyDirectPeerRecordPins("hub-b", "hub-b", directPrep, fpB2, "")
	if !chC || directCommit.FP != fpB2 || directCommit.FPNext != "" {
		t.Fatalf("direct commit failed: %+v ch=%v", directCommit, chC)
	}

	// Item 3 [P1]: ResolvedMemberPins ALWAYS uses authenticated ms.Peers pins for paired peers, never forged gossip!
	gotFP, gotNext := ResolvedMemberPins(peerB, true, fpEvil, fpB2)
	if gotFP != fpB1 || gotNext != "" {
		t.Fatalf("paired member leaked forged gossip pins: (%q, %q), want (%q, \"\")", gotFP, gotNext, fpB1)
	}
	// Unpaired multi-hop member keeps valid recFPNext and scrubs invalid recFPNext.
	gotFP, gotNext = ResolvedMemberPins(db.Peer{}, false, fpB1, fpB2)
	if gotFP != fpB1 || gotNext != fpB2 {
		t.Fatalf("unpaired valid member pins = (%q, %q), want (%q, %q)", gotFP, gotNext, fpB1, fpB2)
	}
	gotFP, gotNext = ResolvedMemberPins(db.Peer{}, false, fpB1, "not-valid-pin")
	if gotFP != fpB1 || gotNext != "" {
		t.Fatalf("unpaired invalid fp_next not scrubbed: (%q, %q)", gotFP, gotNext)
	}
}

func TestFlushPeerSeenRaceDoesNotRevertConcurrentPrepareCommit(t *testing.T) {
	_, fpB1 := genTestPinCert(t, "127.0.0.1")
	_, fpB2 := genTestPinCert(t, "127.0.0.1")

	st := newTestPeerMemStore()
	basePeer := db.Peer{HubID: "hub-b", Name: "B", FP: fpB1, CredentialID: "dev_b", Token: "sealed:b"}
	st.peers["hub-b"] = basePeer

	ms := newTestMeshHandle()
	(*ms.Peers)["hub-b"] = basePeer
	// Queue an initial metadata flush (with fpB1, fpNext="") before prepare arrives.
	(*ms.SeenPending)["hub-b"] = db.Peer{HubID: "hub-b", Name: "B-1", FP: fpB1, FPNext: "", CredentialID: "dev_b", Token: "sealed:b"}

	inWrite := make(chan struct{})
	releaseWrite := make(chan struct{})
	st.onWriteStart = func(p db.Peer) {
		if p.Name == "B-1" {
			close(inWrite)
			<-releaseWrite
		}
	}

	done := make(chan struct{})
	go func() {
		FlushPeerSeen(context.Background(), ms, st)
		close(done)
	}()

	// Wait until the first flush is mid-flight in the DB write.
	<-inWrite

	// Concurrently, direct peer announces prepare (fp_next=fpB2) -> mutates ms.Peers and queues newer seenPending!
	ms.Mu.Lock()
	cur := (*ms.Peers)["hub-b"]
	cur, ok := ApplyDirectPeerRecordPins("hub-b", "hub-b", cur, fpB1, fpB2)
	if !ok {
		ms.Mu.Unlock()
		t.Fatal("prepare announcement failed")
	}
	(*ms.Peers)["hub-b"] = cur
	(*ms.SeenPending)["hub-b"] = cur
	ms.Mu.Unlock()

	// Let the stale flush complete.
	close(releaseWrite)
	<-done

	// Verify the stale flush did NOT revert ms.Peers["hub-b"].FPNext back to ""!
	ms.Mu.Lock()
	afterStaleFlush := (*ms.Peers)["hub-b"]
	ms.Mu.Unlock()
	if afterStaleFlush.FP != fpB1 || afterStaleFlush.FPNext != fpB2 {
		t.Fatalf("stale flush reverted concurrent prepare: %+v", afterStaleFlush)
	}

	// Subsequent commit must succeed cleanly against preserved fpB2, and second flush persists it.
	ms.Mu.Lock()
	committed, ok := ApplyDirectPeerRecordPins("hub-b", "hub-b", (*ms.Peers)["hub-b"], fpB2, "")
	if !ok {
		ms.Mu.Unlock()
		t.Fatal("commit after concurrent flush failed")
	}
	(*ms.Peers)["hub-b"] = committed
	(*ms.SeenPending)["hub-b"] = committed
	ms.Mu.Unlock()

	FlushPeerSeen(context.Background(), ms, st)
	if st.peers["hub-b"].FP != fpB2 || st.peers["hub-b"].FPNext != "" {
		t.Fatalf("persisted peer after commit flush = %+v, want fp=%s fp_next=\"\"", st.peers["hub-b"], fpB2)
	}
}

func TestDirectDuplicatePeerRecordAppliesPinsAfterRelayAndIgnoresStale(t *testing.T) {
	_, fpB1 := genTestPinCert(t, "127.0.0.1")
	_, fpB2 := genTestPinCert(t, "127.0.0.1")
	_, fpEvil := genTestPinCert(t, "127.0.0.1")

	st := newTestPeerMemStore()
	peerB := db.Peer{HubID: "hub-b", Name: "B", FP: fpB1, CredentialID: "dev_b", Token: "sealed:b"}
	st.peers["hub-b"] = peerB

	ms := newTestMeshHandle()
	(*ms.Peers)["hub-b"] = peerB

	// Step 1 (B-C-A triangle race): C relays B's prepare record {epoch:1, rev:2, fp:fpB1, fp_next:fpB2} first.
	relayedPrep := &Record{HubID: "hub-b", Name: "B", Epoch: 1, Rev: 2, FP: fpB1, FPNext: fpB2}
	ms.Mu.Lock()
	(*ms.Records)["hub-b"] = relayedPrep
	ms.ApplyPeerRecordUpdate("hub-c", nil, relayedPrep)
	ms.Mu.Unlock()
	if (*ms.Peers)["hub-b"].FP != fpB1 || (*ms.Peers)["hub-b"].FPNext != "" {
		t.Fatalf("relayed record from hub-c must not stage pins: %+v", (*ms.Peers)["hub-b"])
	}

	// Step 2: B delivers the identical {epoch:1, rev:2, fp:fpB1, fp_next:fpB2} directly over B's pinned link.
	// Even though !rec.Newer(cur), ApplyDirectDuplicatePeerPins MUST stage fpB2 and queue persistence.
	directPrep := &Record{HubID: "hub-b", Name: "B", Epoch: 1, Rev: 2, FP: fpB1, FPNext: fpB2}
	ms.Mu.Lock()
	cur := (*ms.Records)["hub-b"]
	if directPrep.Newer(cur) {
		ms.Mu.Unlock()
		t.Fatal("expected duplicate record to satisfy !rec.Newer(cur)")
	}
	pinChanged := ms.ApplyDirectDuplicatePeerPins("hub-b", cur, directPrep)
	ms.Mu.Unlock()
	if !pinChanged {
		t.Fatal("ApplyDirectDuplicatePeerPins failed to apply direct duplicate prepare record")
	}
	if (*ms.Peers)["hub-b"].FP != fpB1 || (*ms.Peers)["hub-b"].FPNext != fpB2 {
		t.Fatalf("peer after direct duplicate prepare = %+v, want fp=%s fp_next=%s", (*ms.Peers)["hub-b"], fpB1, fpB2)
	}
	FlushPeerSeen(context.Background(), ms, st)
	if st.peers["hub-b"].FP != fpB1 || st.peers["hub-b"].FPNext != fpB2 {
		t.Fatalf("persisted peer after direct duplicate prepare = %+v", st.peers["hub-b"])
	}

	// Step 3: Even if C relayed a tampered copy of {epoch:1, rev:2} with fpEvil, B's direct copy never trusts C,
	// and a second relayed duplicate from C cannot change pins.
	ms.Mu.Lock()
	if ms.ApplyDirectDuplicatePeerPins("hub-c", cur, &Record{HubID: "hub-b", Epoch: 1, Rev: 2, FP: fpB1, FPNext: fpEvil}) {
		ms.Mu.Unlock()
		t.Fatal("relayed duplicate from hub-c must be rejected")
	}
	ms.Mu.Unlock()

	// Step 4: B commits {epoch:1, rev:3, fp:fpB2, fp_next:""} directly -> promotes cleanly to fpB2.
	directCommit := &Record{HubID: "hub-b", Name: "B", Epoch: 1, Rev: 3, FP: fpB2, FPNext: ""}
	ms.Mu.Lock()
	prev := (*ms.Records)["hub-b"]
	(*ms.Records)["hub-b"] = directCommit
	ms.ApplyPeerRecordUpdate("hub-b", prev, directCommit)
	ms.Mu.Unlock()
	if (*ms.Peers)["hub-b"].FP != fpB2 || (*ms.Peers)["hub-b"].FPNext != "" {
		t.Fatalf("peer after commit = %+v, want fp=%s fp_next=\"\"", (*ms.Peers)["hub-b"], fpB2)
	}
	FlushPeerSeen(context.Background(), ms, st)
	if st.peers["hub-b"].FP != fpB2 || st.peers["hub-b"].FPNext != "" {
		t.Fatalf("persisted peer after commit = %+v", st.peers["hub-b"])
	}

	// Step 5: Stale older record from B ({epoch:1, rev:1} or {epoch:0, rev:99}) MUST NOT mutate or revert pins!
	ms.Mu.Lock()
	cur = (*ms.Records)["hub-b"]
	if ms.ApplyDirectDuplicatePeerPins("hub-b", cur, &Record{HubID: "hub-b", Epoch: 1, Rev: 1, FP: fpB2, FPNext: fpB1}) {
		ms.Mu.Unlock()
		t.Fatal("stale rev<cur.Rev direct record must be ignored")
	}
	if ms.ApplyDirectDuplicatePeerPins("hub-b", cur, &Record{HubID: "hub-b", Epoch: 0, Rev: 99, FP: fpB2, FPNext: fpB1}) {
		ms.Mu.Unlock()
		t.Fatal("stale epoch<cur.Epoch direct record must be ignored")
	}
	ms.Mu.Unlock()
	if (*ms.Peers)["hub-b"].FP != fpB2 || (*ms.Peers)["hub-b"].FPNext != "" {
		t.Fatalf("stale records mutated peer: %+v", (*ms.Peers)["hub-b"])
	}
}

type failingFallbackPeerStore struct {
	PeerStore
	peersErr        error
	updateSeenCalls int
}

func (f *failingFallbackPeerStore) Peers(context.Context) ([]db.Peer, error) { return nil, f.peersErr }
func (f *failingFallbackPeerStore) SavePeer(context.Context, db.Peer) error  { return nil }
func (f *failingFallbackPeerStore) UpdatePeerSeen(context.Context, string, string, []string) error {
	f.updateSeenCalls++
	return nil
}

func TestFlushPeerSeenFallbackReturnsErrorOnPeersFailureAndScrubsOfflinePins(t *testing.T) {
	_, fpB1 := genTestPinCert(t, "127.0.0.1")
	_, fpB2 := genTestPinCert(t, "127.0.0.1")

	// Nit #1: When ps.Peers(ctx) errors on fallback store, FlushPeerSeen must NOT drop pin updates via UpdatePeerSeen;
	// it must return the error and requeue the pending pin update for retry.
	ps := &failingFallbackPeerStore{peersErr: errors.New("db unavailable")}
	ms := newTestMeshHandle()
	p := db.Peer{HubID: "hub-b", Name: "B", FP: fpB1, FPNext: fpB2, CredentialID: "dev_b", Token: "sealed:b"}
	(*ms.Peers)["hub-b"] = p
	(*ms.SeenPending)["hub-b"] = p

	FlushPeerSeen(context.Background(), ms, ps)
	if ps.updateSeenCalls != 0 {
		t.Fatalf("fallback called UpdatePeerSeen (%d times) after Peers() error", ps.updateSeenCalls)
	}
	if _, requeued := (*ms.SeenPending)["hub-b"]; !requeued {
		t.Fatal("failed fallback pin flush was not requeued in SeenPending")
	}

	// Nit #3: Offline paired peer pins scrubbed uniformly by ResolvedMemberPins.
	fp, fpNext := ResolvedMemberPins(db.Peer{FP: fpB1, FPNext: "malformed"}, true, "", "")
	if fp != fpB1 || fpNext != "" {
		t.Fatalf("offline paired malformed fp_next not scrubbed: (%q, %q)", fp, fpNext)
	}
	fp, fpNext = ResolvedMemberPins(db.Peer{FP: fpB1, FPNext: fpB1}, true, "", "")
	if fp != fpB1 || fpNext != "" {
		t.Fatalf("offline paired duplicate fp_next not scrubbed: (%q, %q)", fp, fpNext)
	}
}
