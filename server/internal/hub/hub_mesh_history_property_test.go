package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/mdns"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
	"github.com/nwverse/persona/server/internal/wireids"
)

func historyHub(id string, store Store) *Hub {
	h := newPeerLinkTestHub("other", "current")
	h.public.id, h.store = id, store
	h.mesh.group = meshGroup{Center: id}
	h.mesh.started = time.Now()
	h.mesh.records = make(map[string]*hubRecord)
	h.mesh.seenAt = make(map[string]time.Time)
	h.mesh.dialers = make(map[string]*peerDialer)
	return h
}

func historyLink(h *Hub, peer, dialer, credential string) *peerLink {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &peerLink{H: h, HubID: peer, Dialer: dialer, TokenID: credential, Credential: credential, Ctx: ctx, Cancel: cancel, Out: make(chan peerOut, 32)}
}

// The store deliberately has no monotonic-write guard. Each hub must order its own writes.
type historyGroupStore struct {
	*meshStore
	groupMu            sync.Mutex
	groups             map[string]meshGroup
	started, release   chan struct{}
	failSave, failLoad bool
}

func (s *historyGroupStore) SaveMeshGroup(_ context.Context, id, center string, term int64) error {
	if s.started != nil && term == 1 {
		close(s.started)
		<-s.release
	}
	s.groupMu.Lock()
	defer s.groupMu.Unlock()
	if s.failSave {
		return errors.New("write unavailable")
	}
	s.groups[id] = meshGroup{Center: center, Term: term}
	return nil
}
func (s *historyGroupStore) MeshGroup(_ context.Context, id string) (string, int64, bool, error) {
	s.groupMu.Lock()
	defer s.groupMu.Unlock()
	if s.failLoad {
		return "", 0, false, errors.New("read unavailable")
	}
	g, ok := s.groups[id]
	return g.Center, g.Term, ok, nil
}

func TestMeshHistory(t *testing.T) {
	t.Run("HUB-MESH-ADDRESS-PROJECTION", func(t *testing.T) { // #631 8b84dbc5
		rng := rand.New(rand.NewPCG(0x40855a12ac1685f3, 1))
		for range 32 {
			h := historyHub("primary", newMeshStore())
			local := "machine-" + strconv.Itoa(rng.IntN(4))
			want := map[[2]string]string{}
			for _, n := range rng.Perm(4) {
				owner := "member-" + strconv.Itoa(n)
				name := owner + "-display"
				h.mesh.peers[owner] = db.Peer{HubID: owner}
				h.mesh.records[owner] = &hubRecord{HubID: owner, Center: h.hubID(), Machines: []recMachine{{ID: local, Cfg: MachineConfig{ID: local, Name: name}}}}
				h.mesh.seenAt[owner] = time.Now()
				want[[2]string{owner, local}] = name
			}
			wire, err := json.Marshal(h.devicesMesh())
			if err != nil {
				t.Fatal(err)
			}
			var projection devicewire.Mesh
			if err := json.Unmarshal(wire, &projection); err != nil {
				t.Fatal(err)
			}
			got := map[[2]string]string{}
			for _, member := range projection.Members {
				for _, machine := range member.Machines {
					var cfg MachineConfig
					if err := json.Unmarshal(machine.Cfg, &cfg); err != nil {
						t.Fatal(err)
					}
					got[[2]string{member.HubID, machine.ID}] = cfg.Name
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("projected machine identities %v, want %v", got, want)
			}
			synctest.Test(t, func(t *testing.T) {
				manager := devices.New(devices.Options{})
				manager.Configure(devicewire.Config{HubID: h.hubID()})
				manager.Configure(devicewire.Config{HubID: h.hubID(), Mesh: &projection})
				// Run loads saved path identities before publishing the configured fleet.
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = manager.Run(ctx)
				}()
				defer func() {
					cancel()
					<-done
				}()
				synctest.Wait()
				app := &client{hub: h, out: make(chan []byte, 1)}
				addTestClient(h, app)
				received := map[string]bool{}
				for _, m := range manager.List() {
					h.broadcast(proto.NewSessionsEvent(wireids.MachineID(m.ID), []proto.Session{{SessionID: m.Name}}))
					var frame proto.SessionsEvent
					if err := json.Unmarshal(<-app.out, &frame); err != nil {
						t.Fatal(err)
					}
					id := string(frame.MachineID)
					resolved, ok := manager.Summary(id)
					if !ok || len(frame.Sessions) != 1 || resolved.Name != frame.Sessions[0].SessionID || received[id] {
						t.Fatalf("app frame for %s resolved to %+v", m.Name, resolved)
					}
					received[id] = true
				}
				removeTestClient(h, app)
				if len(received) != len(want) {
					t.Fatalf("received %d distinct machines, want %d", len(received), len(want))
				}
			})
		}
	})
	t.Run("HUB-MESH-ADVERTISEMENT", func(t *testing.T) { // #6385 0821d1ac; W5
		h := historyHub("local", newMeshStore())
		rng := rand.New(rand.NewPCG(0x193bf8f193ea0c1b, 1))
		for _, txt := range []int{0, -1, 1, 65535, 65536, 1 << 23} {
			port := rng.IntN(65535) + 1
			ip := netip.MustParseAddr("fd00::20")
			entry := mdns.Entry{Port: port, Addrs: []netip.Addr{ip}, TXT: map[string]string{"hub_id": "lan", "tls": strconv.Itoa(txt)},
				TTL: time.Minute, Seen: time.Now().Add(-11 * time.Minute)}
			h.discovered(entry)
			// The browser has silently refreshed the same service for eleven minutes.
			old := h.mesh.discovered["lan"]
			old.Seen = entry.Seen
			h.mesh.discovered["lan"] = old
			if txt > 0 && txt <= 65535 {
				port = txt
			}
			found := h.discoveredHubs()
			want := "https://" + net.JoinHostPort(ip.String(), strconv.Itoa(port))
			if len(found) != 1 || found[0].TLSPort != port || !reflect.DeepEqual(found[0].Addresses, []string{want}) {
				t.Fatalf("TXT %d: %+v", txt, found)
			}
			entry.TTL = 0
			h.discovered(entry)
			if len(h.discoveredHubs()) != 0 {
				t.Fatal("goodbye kept advertisement")
			}
			for _, bind := range []string{"::1", "127.0.0.1", "fd00::20"} {
				if got := loopbackOnly(net.JoinHostPort(bind, strconv.Itoa(port))); got != (bind != ip.String()) {
					t.Fatalf("wrong advertisement scope for %s", bind)
				}
			}
		}
	})
	t.Run("HUB-MESH-DUPLICATE-PEER", func(t *testing.T) { // #631 8b84dbc5
		synctest.Test(t, func(t *testing.T) {
			for _, self := range []string{"a", "z"} {
				h := historyHub(self, newMeshStore())
				first := historyLink(h, "other", min(self, "other"), "current")
				loser := historyLink(h, "other", max(self, "other"), "current")
				if err := h.registerLink(first); err != nil {
					t.Fatal(err)
				}
				for range 5 {
					if err := h.registerLink(loser); !errors.Is(err, errDuplicateLink) {
						t.Fatalf("competing direction: %v", err)
					}
					if h.peerLinkTo("other") != first {
						t.Fatal("lost preferred link")
					}
				}
				h.mesh.ctx = t.Context()
				h.startPairedDialer(h.mesh.peers["other"])
				d := h.mesh.dialers["other"]
				synctest.Wait()
				if len(h.mesh.dialErr) != 0 {
					t.Fatal("dialed while the winning link was active")
				}
				h.stopDialer("other")
				<-d.Done
				h.mesh.ctx = nil
				h.unregisterLink(first)
				if err := h.registerLink(loser); err != nil {
					t.Fatal(err)
				}
				h.unregisterLink(loser)
			}
		})
	})
	t.Run("HUB-MESH-GROUP-STORAGE", func(t *testing.T) { // #631 8b84dbc5; M05
		synctest.Test(t, func(t *testing.T) {
			defer synctest.Sleep(time.Second) // Drain the scheduled role notifications.
			s := &historyGroupStore{meshStore: newMeshStore(), groups: map[string]meshGroup{}, started: make(chan struct{}), release: make(chan struct{})}
			a, b := historyHub("a", s), historyHub("b", s)
			var writers sync.WaitGroup
			writers.Go(func() { a.adoptGroup("c", 1, "first") })
			<-s.started
			entered := make(chan struct{})
			writers.Go(func() { close(entered); a.adoptGroup("d", 2, "second") })
			<-entered
			if a.group() != (meshGroup{Center: "a", Term: 0}) {
				t.Fatal("uncommitted role was visible")
			}
			close(s.release)
			writers.Wait()
			rng := rand.New(rand.NewPCG(0x384c533e585469e3, 1))
			want := map[string]meshGroup{"a": {Center: "d", Term: 2}, "b": {Center: "b", Term: 0}}
			for range 40 {
				h := []*Hub{a, b}[rng.IntN(2)]
				id := h.hubID()
				g := meshGroup{Center: string(rune('a' + rng.IntN(5))), Term: rng.Int64N(12)}
				old := want[id]
				if g.Term > old.Term || g.Term == old.Term && g.Center < old.Center {
					want[id] = g
				}
				h.adoptGroup(g.Center, g.Term, "gossip")
				restart := historyHub(id, s)
				restart.loadGroup(t.Context())
				if restart.group() != want[id] {
					t.Fatalf("restart %s: %+v, want %+v", id, restart.group(), want[id])
				}
			}
			s.failSave = true
			if a.adoptGroup("other", 99, "failed") || a.group() != want["a"] {
				t.Fatal("failed save changed primary")
			}
			s.failLoad = true
			restart := historyHub("a", s)
			restart.loadGroup(t.Context())
			if restart.isCenter() {
				t.Fatal("store outage elected an independent primary")
			}
		})
	})
	t.Run("HUB-MESH-MACHINE-REUSE", func(t *testing.T) { // #1980 bf2eda62
		h := historyHub("self", newMeshStore())
		rng := rand.New(rand.NewPCG(0x869c3450f894895c, 1))
		retired := map[string][]string{}
		for i := range 16 {
			mid := fmt.Sprintf("machine-%d", rng.IntN(3))
			key := fmt.Sprintf("jd_example_%d", i)
			token := db.DeviceToken{ID: fmt.Sprint("generation-", i), MachineID: mid, Role: roleLink, Kind: "link"}
			if err := h.store.CreateDeviceToken(t.Context(), token, hashToken(key)); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := h.lookupToken(t.Context(), key); err != nil || !ok {
				t.Fatalf("new pairing: %v", err)
			}
			for _, previous := range retired[mid] {
				if _, ok, err := h.lookupToken(t.Context(), previous); err != nil || ok {
					t.Fatalf("reused machine %s revived a previous generation", mid)
				}
			}
			retired[mid] = append(retired[mid], key)
			if n, err := h.revokeComputer(t.Context(), mid); err != nil || n != 1 {
				t.Fatalf("retire %s: %d %v", mid, n, err)
			}
			if _, ok, err := h.lookupToken(t.Context(), key); err != nil || ok {
				t.Fatalf("retired pairing: %v", err)
			}
		}
	})
	t.Run("HUB-MESH-PEER-IDENTITY", func(t *testing.T) { // #631 8b84dbc5
		rng := rand.New(rand.NewPCG(0xd725cd776b0f3972, 1))
		for range 64 {
			ids := []string{"", "a", "b", "ab"}
			expected, reported := ids[rng.IntN(4)], ids[rng.IntN(4)]
			hello := peerHello{HubID: wireids.HubID(reported)}
			if got := hello.CheckIdentity(expected) == nil; got != (expected != "" && expected == reported) {
				t.Fatalf("expected %q, reported %q", expected, reported)
			}
		}
	})
	t.Run("HUB-MESH-REVOCATION", func(t *testing.T) { // #1160 5af09ffd
		rng := rand.New(rand.NewPCG(0x5b99ef0006734eb1, 1))
		nodes := []*Hub{historyHub("a", newMeshStore()), historyHub("b", newMeshStore()), historyHub("c", newMeshStore())}
		current := &meshView{self: "a", hubs: map[string]*viewHub{"a": {reachable: true}, "b": {reachable: true}}}
		rejoined := &meshView{self: "a", hubs: map[string]*viewHub{"a": {reachable: true}, "b": {reachable: true}, "c": {reachable: true}}}
		if got := newlyReachable(current, rejoined); !reflect.DeepEqual(got, []string{"c"}) {
			t.Fatalf("revocation catch-up targets %v", got)
		}
		for i := range 12 {
			key := fmt.Sprintf("jd_example_%d", i)
			retired := db.ExportedToken{DeviceToken: db.DeviceToken{ID: key, Role: roleFull}, Hash: hashToken(key)}
			unrelated := db.ExportedToken{DeviceToken: db.DeviceToken{ID: key + "peer", Role: rolePeer}, Hash: hashToken(key + "peer")}
			payload, _ := json.Marshal(struct {
				Tokens []db.ExportedToken `json:"tokens"`
			}{[]db.ExportedToken{retired, unrelated}})
			for _, n := range rng.Perm(3) {
				h := nodes[n]
				h.mesh.group.Center = h.hubID()
				h.mesh.records["member"] = &hubRecord{HubID: "member", Center: h.hubID()}
				// Some members see the retirement before the corresponding import.
				for _, method := range [][]string{{"creds.import", "creds.revoked"}, {"creds.revoked", "creds.import"}}[(i+n)%2] {
					if _, err := h.meshLocalCall(t.Context(), "member", method, payload); err != nil {
						t.Fatal(err)
					}
				}
				if token, err := h.store.DeviceTokenByHash(t.Context(), retired.Hash); err != nil || token != nil {
					t.Fatalf("retired credential reappeared on %s", h.hubID())
				}
				if st := h.store.(*meshStore); st.revoked[unrelated.ID] {
					t.Fatal("unrelated credential class retired")
				}
			}
		}
	})
	t.Run("HUB-MESH-SETTLING", func(t *testing.T) { // #631 8b84dbc5
		synctest.Test(t, func(t *testing.T) {
			defer synctest.Sleep(time.Second) // Drain the scheduled role notifications.
			h := historyHub("former", newMeshStore())
			start := time.Now()
			for _, elapsed := range []time.Duration{0, meshSettle - 1, meshSettle, meshSettle + 1} {
				h.mesh.started = start.Add(-elapsed)
				projection := h.devicesMesh()
				if projection.Member || projection.SettleUntil.After(start) != (elapsed < meshSettle) {
					t.Fatalf("settle boundary %v: %+v", elapsed, projection)
				}
			}
			h.mesh.started = start
			h.adoptGroup("current", 2, "peer returned")
			if !h.devicesMesh().Member {
				t.Fatal("returning primary kept driving machines")
			}
			h.adoptGroup("former", 1, "older record")
			if !h.devicesMesh().Member {
				t.Fatal("old term reclaimed machines")
			}
		})
	})
	t.Run("HUB-MESH-STREAM-LIFETIME", func(t *testing.T) { // #631 8b84dbc5
		synctest.Test(t, func(t *testing.T) {
			h := historyHub("local", newMeshStore())
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			local, remote := historyLink(h, "remote", "local", "current"), historyLink(h, "local", "local", "other")
			local.RPC, remote.RPC = rpc.New("l", a), rpc.New("r", b)
			local.Mux, remote.Mux = streams.New(local.RPC.Notify), streams.New(remote.RPC.Notify)
			defer local.Mux.CloseAll()
			defer remote.Mux.CloseAll()
			local.RPC.OnEvent = func(e string, p json.RawMessage) { local.Mux.Event(e, p) }
			remote.RPC.OnEvent = func(e string, p json.RawMessage) { remote.Mux.Event(e, p) }
			server := &chanListener{ch: make(chan net.Conn, 1), done: make(chan struct{})}
			h.mesh.server = &peerServer{ln: server}
			remote.RPC.OnRequest = func(_ context.Context, _ string, p json.RawMessage) (any, error) {
				var open peerStreamOpen
				if err := json.Unmarshal(p, &open); err != nil {
					return nil, err
				}
				return struct{}{}, h.acceptPeerStream(remote, open.ID)
			}
			go local.RPC.Serve(ctx, a)
			go remote.RPC.Serve(ctx, b)
			setup, cancel := context.WithCancel(ctx)
			conn, err := local.DialStream(setup)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
			mate := <-server.ch
			defer mate.Close()
			go io.Copy(mate, mate)
			rng := rand.New(rand.NewPCG(0x132598d867f9e9e3, 1))
			for _, n := range []int{1, 127, 4097} {
				payload := make([]byte, n)
				for i := range payload {
					payload[i] = byte(rng.Uint32())
				}
				if _, err := conn.Write(payload); err != nil {
					t.Fatal(err)
				}
				got := make([]byte, n)
				if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, payload) {
					t.Fatalf("stream after setup: %v", err)
				}
			}
			conn.Close()
		})
	})
}

// M05 across two hub instances sharing an identity. The losing process starts
// from an older in-memory view, including at an equal-term lexical tie.
func TestPostgresMeshElectionSurvivesStaleWriter(t *testing.T) {
	dsn := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires Postgres")
	}
	ctx := t.Context()
	store, err := db.Open(ctx, dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id := "test-" + randomHex(8)
	for _, e := range []struct{ offer, want meshGroup }{
		{meshGroup{Center: "b", Term: 5}, meshGroup{Center: "b", Term: 5}},
		{meshGroup{Center: "c", Term: 1}, meshGroup{Center: "b", Term: 5}},
		{meshGroup{Center: "c", Term: 5}, meshGroup{Center: "b", Term: 5}},
		{meshGroup{Center: "a", Term: 5}, meshGroup{Center: "a", Term: 5}},
	} {
		h := historyHub(id, store)
		h.adoptGroup(e.offer.Center, e.offer.Term, "gossip")
		restart := historyHub(id, store)
		restart.loadGroup(ctx)
		if got := restart.group(); got != e.want || h.group() != e.want {
			t.Fatalf("after %+v: memory %+v, restart %+v", e.offer, h.group(), got)
		}
	}
	stale := historyHub(id, store)
	g, err := stale.setGroup("d", 0, "promotion")
	if err != nil || g != (meshGroup{Center: "d", Term: 6}) {
		t.Fatalf("promotion: %+v %v", g, err)
	}
	peer := db.Peer{HubID: "test-" + randomHex(8), CredentialID: "first", Token: "first"}
	stale.mesh.seenWake = make(chan struct{}, 1)
	defer store.DeletePeer(ctx, peer.HubID)
	requireNoError(t, stale.savePeer(ctx, peer, meshGroup{Center: peer.HubID}))
	restart := historyHub(id, store)
	restart.loadGroup(ctx)
	meshEqual(t, "committed join after restart", restart.group(), meshGroup{Center: peer.HubID, Term: g.Term + 1})

	// Another writer exhausted the term. The election fails after the peer
	// upsert inside the transaction, so the original pairing must survive.
	requireNoError(t, store.SaveMeshGroup(ctx, id, peer.HubID, math.MaxInt64))
	next := peer
	next.CredentialID, next.Token = "replacement", "replacement"
	requireThat(t, stale.savePeer(ctx, next, meshGroup{Center: peer.HubID}) != nil, "exhausted election succeeded")
	row, ok, err := restart.storedPeer(ctx, peer.HubID)
	requireNoError(t, err)
	requireThat(t, ok && samePairing(row, peer), "failed election replaced the durable pairing")
}
