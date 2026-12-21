package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Use the member's real reverse proxy and the primary's peer ingress without
// opening a network listener. Each hop receives a separate HTTP header map.
func historyMember(primary *Hub) *Hub {
	member := historyHub("member", newMeshStore())
	id := primary.hubID()
	member.mesh.group.Center = id
	l := historyLink(member, id, "member", "current")
	member.setupPeerHTTP(l)
	l.Proxy.Transport = registrationTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		primary.servePeerHTTP(w, r)
		return w.Result(), nil
	})
	member.mesh.links[id] = l
	member.mesh.view.Store(&meshView{self: "member", hubs: map[string]*viewHub{id: {reachable: true, next: id}}})
	return member
}

func TestPeerHistory(t *testing.T) {
	t.Run("HUB-PEER-CLI-BIND", func(t *testing.T) { // #9210 82633dd9
		rng := rand.New(rand.NewPCG(0xac4ca79dc24aeef4, 1))
		for range 12 {
			port := strconv.Itoa(1024 + rng.IntN(63000))
			for host, want := range map[string]string{"127.0.0.1": "127.0.0.1", "::1": "::1", "0.0.0.0": "127.0.0.1", "::": "127.0.0.1", "hub.example.test": "127.0.0.1", "192.0.2.123": "127.0.0.1"} {
				if got := managerconf.CLIHubURL(net.JoinHostPort(host, port)); got != "http://"+net.JoinHostPort(want, port) {
					t.Fatalf("listen %s selected %s", host, got)
				}
			}
		}
		host := "127.0.0.1"
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			t.Fatal(err)
		}
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP.To4() != nil && !ipnet.IP.IsLoopback() && ipnet.IP.IsPrivate() {
				host = ipnet.IP.String()
				break
			}
		}
		ln, err := net.Listen("tcp4", net.JoinHostPort(host, "0"))
		if err != nil {
			t.Fatal(err)
		}
		if host != "127.0.0.1" {
			// managerconf.CLIDial sends from loopback to this machine's own address; a system that refuses that (macOS:
			// "can't assign requested address") gets the plain dial, which this local-source rule refuses by design.
			probe := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)}}
			c, err := probe.DialContext(t.Context(), "tcp4", ln.Addr().String())
			if err != nil {
				_ = ln.Close()
				t.Skipf("this system does not send from loopback to its own address %s: %v", host, err)
			}
			_ = c.Close()
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !remoteIP(r).IsLoopback() {
				http.Error(w, "local source required", http.StatusForbidden)
				return
			}
			writeJSON(w, struct{ OK bool }{true})
		})}
		go server.Serve(ln)
		defer server.Close()
		cfg := &Config{Listen: ln.Addr().String()}
		var answer struct{ OK bool }
		if err := cfg.adminCall(t.Context(), http.MethodGet, "/api/v1/admin/cli/peers", nil, &answer); err != nil || !answer.OK {
			t.Fatalf("bound local CLI call: %v", err)
		}
	})
	t.Run("HUB-PEER-CLOSE-ORDER", func(t *testing.T) { // #18403 9450b6e0
		synctest.Test(t, func(t *testing.T) {
			h := historyHub("self", newMeshStore())
			h.mesh.ping = [2]time.Duration{time.Second, time.Second}
			type live struct {
				socket *websocket.Conn
				rpc    *rpc.Peer
				read   <-chan error
				ended  <-chan struct{}
			}
			connect := func(pong bool) live {
				ended := make(chan struct{})
				transport := relayPipeTransport{ended: ended, handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					c, err := websocket.Accept(w, r, nil)
					if err == nil {
						h.runPeerLink(r.Context(), c, "other", "other", "pipe", "current")
					}
				})}
				c, _, err := websocket.Dial(t.Context(), "ws://hub.example.test"+peerPath, &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport},
					OnPingReceived: func(context.Context, []byte) bool { return pong }})
				if err != nil {
					t.Fatal(err)
				}
				rw := &wsFrameRW{ctx: t.Context(), conn: c}
				p := rpc.New("r", rw)
				p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
					return peerHello{HubID: wireids.HubID("other")}, nil
				}
				read := make(chan error, 1)
				go func() { read <- p.Serve(t.Context(), rw) }()
				synctest.Wait()
				return live{c, p, read, ended}
			}
			rng := rand.New(rand.NewPCG(0x09c9c71dcbe40c12, 1))
			first := connect(false)
			for range 4 {
				previous := h.peerLinkTo("other")
				synctest.Sleep(time.Second + time.Duration(rng.IntN(500))*time.Millisecond)
				next := connect(false)
				if code := websocket.CloseStatus(<-first.read); code != peerCloseDuplicate {
					t.Fatalf("old wire close %v", code)
				}
				<-first.ended
				h.unregisterLink(previous)
				h.unpairFromLink(previous)
				var hello peerHello
				if err := next.rpc.Call(t.Context(), peerMethodHello, peerHello{}, &hello); err != nil || string(hello.HubID) != h.hubID() {
					t.Fatalf("replacement round trip: %v", err)
				}
				first = next
			}
			first.socket.CloseNow()
			<-first.ended
		})
	})
	t.Run("HUB-PEER-DOUBLE-COUNT", func(t *testing.T) { // #19625 4bf438d2
		primary := historyHub("primary", newMeshStore())
		primary.mesh.centerAPI.Store(primary.auth(http.NotFoundHandler()))
		member := historyMember(primary)
		primary.cfg.Security.AuthFailures, member.cfg.Security.AuthFailures = 100, 100
		rng := rand.New(rand.NewPCG(0x6e400fcfd2c5093d, 1))
		handler := member.memberForward(http.NotFoundHandler())
		want := map[string]int{}
		for range 25 {
			v := rng.IntN(5) + 1
			host := fmt.Sprintf("198.51.100.%d", v)
			key := host
			if rng.IntN(2) == 0 {
				host = fmt.Sprintf("2001:db8:12::%x", v)
				key = "2001:db8:12::/64"
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/tokens", nil)
			r.RemoteAddr = net.JoinHostPort(host, "1234")
			// Only a credential the primary read and refused is charged (#28863); one without any is not.
			presented := rng.IntN(3) != 0
			if presented {
				r.Header.Set("Authorization", "Bearer jd_"+randomHex(24))
				want[key]++
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized || member.devtok.failures.buckets[key].failures != want[key] || len(primary.devtok.failures.buckets) != 0 {
				t.Fatalf("source %s, credential %t, status %d, expected member charges %v", host, presented, w.Code, want)
			}
		}
		direct := httptest.NewRequest(http.MethodPost, "/api/v1/auth/tokens", nil)
		direct.RemoteAddr = "198.51.100.23:1234"
		w := httptest.NewRecorder()
		primary.auth(http.NotFoundHandler()).ServeHTTP(w, direct)
		if w.Code != http.StatusUnauthorized || primary.devtok.failures.buckets["198.51.100.23"].failures != 1 {
			t.Fatal("direct attempt was not charged at the primary")
		}
	})
	t.Run("HUB-PEER-FORWARD-ORIGIN", func(t *testing.T) { // #1148 f051cedc, #5267 2f74a285; R16
		rng := rand.New(rand.NewPCG(0xc5a47f1f81f3f767, 1))
		for i := range 16 {
			primary := historyHub("primary", newMeshStore())
			private := i&1 != 0
			public := i&2 != 0
			primary.cfg.Security.PrivateNetworkOnly = private
			member := historyMember(primary)
			host := fmt.Sprintf("192.168.7.%d", 1+rng.IntN(200))
			if public {
				host = fmt.Sprintf("198.51.100.%d", 1+rng.IntN(200))
			}
			called := false
			primary.mesh.centerAPI.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				origin, ok := forwardedOf(r)
				if !ok || origin.ip != netip.MustParseAddr(host) || !origin.tls || (origin.src == sourcePublic) != public || r.Header.Get("Authorization") != "Bearer example" ||
					compat.Header(r.Header, hdrPeerNode) != "" || compat.Header(r.Header, hdrPeerFrom) != "" {
					t.Errorf("incorrect origin or caller metadata: %+v", origin)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			r := httptest.NewRequest(http.MethodGet, "https://member.example.test/api/v1/example", nil)
			r.RemoteAddr = net.JoinHostPort(host, "12345")
			r.Header.Set("Authorization", "Bearer example")
			for _, hdr := range []string{hdrPeerNode, hdrPeerFrom, hdrPeerSource} {
				compat.SetHeader(r.Header, hdr, "caller value")
			}
			before := r.Header.Clone()
			w := httptest.NewRecorder()
			member.memberForward(http.NotFoundHandler()).ServeHTTP(w, r)
			want := http.StatusNoContent
			if private && public {
				want = http.StatusForbidden
			}
			if w.Code != want || called != (want == http.StatusNoContent) || !reflect.DeepEqual(r.Header, before) {
				t.Fatalf("private %v public %v: status %d dispatched %v", private, public, w.Code, called)
			}
		}
	})
	t.Run("HUB-PEER-IMPORT-CACHE", func(t *testing.T) { // #14451 98968ce1
		h := historyHub("primary", newMeshStore())
		h.mesh.records["member"] = &hubRecord{HubID: "member", Center: h.hubID()}
		rng := rand.New(rand.NewPCG(0xd64f831be0ee6517, 1))
		keys := make([]string, 12)
		for i := range keys {
			keys[i] = fmt.Sprintf("jd_example_%d", i)
			if _, ok, err := h.lookupToken(t.Context(), keys[i]); ok || err != nil {
				t.Fatal("unexpected initial credential")
			}
		}
		known := make(map[string]bool)
		for _, i := range rng.Perm(len(keys)) {
			k := keys[i]
			token := db.ExportedToken{DeviceToken: db.DeviceToken{ID: k, Role: roleFull}, Hash: hashToken(k)}
			raw, _ := json.Marshal(struct {
				Tokens []db.ExportedToken `json:"tokens"`
			}{[]db.ExportedToken{token}})
			if _, err := h.meshLocalCall(t.Context(), "member", "creds.import", raw); err != nil {
				t.Fatal(err)
			}
			known[k] = true
			for _, key := range keys {
				_, ok, err := h.lookupToken(t.Context(), key)
				if err != nil || ok != known[key] {
					t.Fatalf("cached import decision for %s: %v, %v", key, ok, err)
				}
			}
		}
	})
	t.Run("HUB-PEER-JOIN-ROLLBACK", func(t *testing.T) { // #20838 7d943bf6; M12/M13 local compensation
		rng := rand.New(rand.NewPCG(0xde44c86218e02443, 1))
		for _, failure := range rng.Perm(3) {
			st := newMeshStore()
			h := historyHub("local", st)
			h.cfg.dir = t.TempDir()
			h.public.port, h.public.fp = 443, "local-pin"
			ctx, cancel := context.WithCancel(t.Context())
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id := "remote"
				if failure == 0 {
					id = "different"
				}
				if failure == 1 {
					cancel()
				}
				writeJSON(w, peerInfo{HubID: id, Token: "jd_example", Center: "remote", Term: 5})
			}))
			if failure == 2 {
				st.savePeerErr = errors.New("store unavailable")
			}
			q := url.Values{"hub": {"remote"}, "code": {"jx_example"}, "fp": {link.Pin(server.Certificate())}, "url": {server.URL}}
			before := h.group()
			_, err := h.joinPeer(ctx, "persona://peer?"+q.Encode())
			cancel()
			server.Close()
			if err == nil || h.group() != before {
				t.Fatalf("failed join changed group, failure=%d", failure)
			}
			tokens, _ := st.DeviceTokens(t.Context())
			if len(tokens) != 1 || !st.revoked[tokens[0].ID] || len(st.peers) != 0 || h.peerLinkTo("remote") != nil {
				t.Fatalf("failed join retained provisioning, failure=%d", failure)
			}
		}
	})
	t.Run("HUB-PEER-LOCK-ORDER", func(t *testing.T) { // #17391 5e999e1a
		synctest.Test(t, func(t *testing.T) {
			defer synctest.Sleep(time.Second) // Drain the scheduled role notifications.
			s := &historyGroupStore{meshStore: newMeshStore(), groups: map[string]meshGroup{}, started: make(chan struct{}), release: make(chan struct{})}
			h := historyHub("self", s)
			done := make(chan bool, 1)
			go func() { done <- h.adoptGroup("next", 1, "blocked persistence") }()
			<-s.started
			rng := rand.New(rand.NewPCG(0xeb47b8278eb15db5, 1))
			l := historyLink(h, "other", "other", "current")
			for _, step := range rng.Perm(3) {
				switch step {
				case 0:
					if err := h.registerLink(l); err != nil {
						t.Fatal(err)
					}
				case 1:
					if _, ok, err := h.lookupToken(t.Context(), "jd_example_absent"); ok || err != nil {
						t.Fatal("unexpected identity")
					}
				case 2:
					h.meshPersist(true)
				}
			}
			close(s.release)
			if !<-done || h.peerLinkTo("other") != l {
				t.Fatal("registration or election lost")
			}
		})
	})
	t.Run("HUB-PEER-REGISTRATION", func(t *testing.T) { // #17391 5e999e1a; M15/M17/M18
		rng := rand.New(rand.NewPCG(0x40ad20582b342894, 1))
		for _, transition := range rng.Perm(4) {
			h := historyHub("self", newMeshStore())
			l := historyLink(h, "other", "self", "current")
			if _, err := h.peerRequest(t.Context(), l, peerMethodStream, nil); !errors.Is(err, errLinkUnpaired) {
				t.Fatalf("pre-admission dispatch: %v", err)
			}
			switch transition {
			case 0:
				delete(h.mesh.peers, "other")
			case 1:
				h.mesh.peers["other"] = db.Peer{HubID: "other", CredentialID: "new"}
			case 2:
				h.devtok.revokedIDs = map[string]time.Time{"current": time.Now()}
			}
			err := h.registerLink(l)
			if (err == nil) != (transition == 3) || (h.peerLinkTo("other") == l) != (transition == 3) {
				t.Fatalf("transition %d registered: %v", transition, err)
			}
			if transition == 3 {
				l.Serial = 2
				late := historyLink(h, "other", "self", "current")
				late.Serial = 1
				if err := h.registerLink(late); !errors.Is(err, errDuplicateLink) || h.peerLinkTo("other") != l {
					t.Fatalf("older hello displaced the published connection: %v", err)
				}
			}
			if transition == 1 {
				next := historyLink(h, "other", "self", "new")
				if err := h.registerLink(next); err != nil {
					t.Fatal(err)
				}
				h.unpairFromLink(l)
				h.unregisterLink(l)
				if !h.activePeer(next) {
					t.Fatal("old generation retired its replacement")
				}
			}
		}
	})
}

// The in-memory peer fixture uses the same conditional-delete contract as Postgres.
func (s *meshStore) DeletePeerIfCurrent(_ context.Context, expected db.Peer) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.peers[expected.HubID]
	if !ok || row.CredentialID != expected.CredentialID || row.Token != expected.Token {
		return false, nil
	}
	delete(s.peers, expected.HubID)
	return true, nil
}

type historyUnpairGate struct {
	*meshStore
	entered, proceed chan struct{}
	after            bool
}

func (s *historyUnpairGate) DeletePeerIfCurrent(ctx context.Context, expected db.Peer) (bool, error) {
	if !s.after {
		close(s.entered)
		<-s.proceed
	}
	removed, err := s.meshStore.DeletePeerIfCurrent(ctx, expected)
	if s.after {
		close(s.entered)
		<-s.proceed
	}
	return removed, err
}

// M17 covers replacement on either side of the conditional database write.
func TestPeerUnpairDuringReplacement(t *testing.T) {
	for _, after := range []bool{false, true} {
		s := &historyUnpairGate{meshStore: newMeshStore(), entered: make(chan struct{}), proceed: make(chan struct{}), after: after}
		h := historyHub("self", s)
		old := h.mesh.peers["other"]
		old.Token = "first"
		h.mesh.peers["other"] = old
		if err := s.SavePeer(t.Context(), old); err != nil {
			t.Fatal(err)
		}
		retired := historyLink(h, "other", "self", old.CredentialID)
		h.mesh.links["other"] = retired
		done := make(chan struct{})
		go func() { h.unpairFromLink(retired); close(done) }()
		<-s.entered
		replacement := old
		replacement.Token, replacement.CredentialID = "second", "new"
		if err := s.SavePeer(t.Context(), replacement); err != nil {
			t.Fatal(err)
		}
		link := historyLink(h, "other", "self", replacement.CredentialID)
		h.mesh.mu.Lock()
		h.mesh.peers["other"], h.mesh.links["other"] = replacement, link
		h.mesh.mu.Unlock()
		close(s.proceed)
		<-done
		p, ok := h.pairedWith("other")
		rows, err := s.Peers(t.Context())
		if err != nil || !ok || p.CredentialID != "new" || !h.activePeer(link) || len(rows) != 1 || rows[0].CredentialID != "new" {
			t.Fatalf("replacement lost, database write already committed: %v", after)
		}
	}
}

func TestPostgresPeerGenerationDelete(t *testing.T) {
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires Postgres")
	}
	ctx := t.Context()
	pg, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	h := historyHub("self", pg)
	expected := db.Peer{HubID: "test-" + randomHex(8), CredentialID: "old-" + randomHex(8), Token: "first"}
	next := expected
	next.CredentialID, next.Token = "new-"+randomHex(8), "second"
	defer pg.DeletePeer(context.Background(), expected.HubID)
	if err := pg.SavePeer(ctx, next); err != nil {
		t.Fatal(err)
	}
	if removed, err := h.dropPeerGeneration(ctx, expected); err != nil || removed {
		t.Fatalf("stale delete: %v %v", removed, err)
	}
	if removed, err := h.dropPeerGeneration(ctx, next); err != nil || !removed {
		t.Fatalf("current delete: %v %v", removed, err)
	}
	if removed, err := h.dropPeerGeneration(ctx, next); err != nil || removed {
		t.Fatalf("repeated delete: %v %v", removed, err)
	}
}

// M15: these callbacks arrive in reverse database commit order.
func TestPeerPublicationUsesCommittedGeneration(t *testing.T) {
	s := newMeshStore()
	h := historyHub("self", s)
	h.mesh.committedPeers = make(map[string]string)
	first := db.Peer{HubID: "other", CredentialID: "first", Token: "one"}
	last := db.Peer{HubID: "other", CredentialID: "last", Token: "two"}
	for _, row := range []db.Peer{first, last} {
		if err := s.SavePeer(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	h.peerSaved(last)
	winner := historyLink(h, "other", "self", last.CredentialID)
	if err := h.registerLink(winner); err != nil {
		t.Fatal(err)
	}
	// During the stale callback its candidate is visible in the registry,
	// but it must not authorize a handshake.
	h.mesh.peers["other"] = first
	if h.mesh.confirmedPairing("other", first.CredentialID) {
		t.Fatal("uncommitted registry candidate authorized a link")
	}
	h.peerSaved(first)
	if h.peerLinkTo("other") != winner || winner.Ctx.Err() != nil {
		t.Fatal("late pairing callback closed the committed link")
	}
	current, ok := h.pairedWith("other")
	if !ok || current.CredentialID != last.CredentialID || current.Token != last.Token {
		t.Fatal("late callback rolled back the pairing")
	}
	retired := historyLink(h, "other", "self", first.CredentialID)
	if err := h.registerLink(retired); !errors.Is(err, errLinkUnpaired) {
		t.Fatalf("admitted retired pairing: %v", err)
	}
}
