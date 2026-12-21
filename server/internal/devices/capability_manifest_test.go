package devices

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func wireTestManifestPeer(t *testing.T, handler rpc.Handler) (*rpc.Peer, func()) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	serverPeer := rpc.New("n", serverConn)
	serverPeer.OnRequest = handler
	clientPeer := rpc.New("h", clientConn)
	go func() { _ = serverPeer.Serve(ctx, serverConn) }()
	go func() { _ = clientPeer.Serve(ctx, clientConn) }()
	cleanup := func() {
		cancel()
		_ = clientConn.Close()
		_ = serverConn.Close()
	}
	return clientPeer, cleanup
}

// T4a: 20 goroutines concurrently refreshing one machine's manifest coalesce into a single node RPC,
// return independent cloned manifests, and pass cleanly under -race.
func TestCapabilityManifestConcurrentRefreshCoalescingAndTTL(t *testing.T) {
	var rpcCalls atomic.Int32
	started := make(chan struct{}, 1)
	gate := make(chan struct{})
	peer, cleanup := wireTestManifestPeer(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method != proto.MethodMachineCapabilityManifest {
			return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: method}
		}
		n := rpcCalls.Add(1)
		if n == 1 {
			select {
			case started <- struct{}{}:
			default:
			}
			<-gate
		}
		return proto.MachineCapabilityManifest{
			SchemaVersion: proto.CapabilityManifestSchemaV1,
			CheckedAt:     time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC),
			OS:            "linux",
			Arch:          "amd64",
			CLIs:          []proto.CapabilityCLI{{Name: "go", Found: true, Version: "1.27.1", State: proto.CapabilityCLIReady}},
			Skills:        proto.CapabilitySkills{Fingerprint: "s1-aaaa", FileCount: 2, Names: []string{"review"}},
			Egress:        proto.CapabilityEgress{Class: "direct"},
			Repos:         []proto.CapabilityRepo{{Origin: "github.com/nwverse/persona"}},
		}, nil
	})
	defer cleanup()

	var clockMu sync.Mutex
	now := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	d := New(Options{})
	m := &Machine{
		cfg:    MachineConfig{ID: "m1", Name: "Worker 1"},
		d:      d,
		ctx:    t.Context(),
		peer:   peer,
		online: true,
		info: proto.NodeInfo{
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions, nodeproto.MachineCapabilityManifest},
		},
	}
	m.capManifest.now = getNow
	d.entries = []*Machine{m}
	d.byID = map[string]*Machine{"m1": m}

	const concurrency = 20
	results := make([]*proto.MachineCapabilityManifest, concurrency)
	errs := make([]error, concurrency)
	var wg sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = d.RefreshCapabilityManifest(t.Context(), "m1", false)
		}()
	}

	// Wait until the single coalesced RPC starts, then release it.
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for coalesced capability manifest RPC")
	}
	close(gate)
	wg.Wait()

	if got := rpcCalls.Load(); got != 1 {
		t.Fatalf("20 concurrent refreshes issued %d RPCs, want exactly 1 coalesced RPC", got)
	}
	for i := 0; i < concurrency; i++ {
		if errs[i] != nil || results[i] == nil || results[i].Skills.Fingerprint != "s1-aaaa" {
			t.Fatalf("caller %d got manifest=%+v err=%v", i, results[i], errs[i])
		}
	}
	// Mutating one returned slice must not race with or corrupt the cached copy.
	results[0].CLIs[0].Version = "mutated"
	cached, ok := d.CapabilityManifest("m1")
	if !ok || cached.CLIs[0].Version != "1.27.1" {
		t.Fatalf("cached manifest was mutated by caller: %+v", cached)
	}

	// Within 5m TTL, RefreshCapabilityManifest(force=false) hits cache without calling RPC.
	if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", false); err != nil {
		t.Fatal(err)
	}
	if rpcCalls.Load() != 1 {
		t.Fatalf("expected cache hit within TTL, got %d RPCs", rpcCalls.Load())
	}

	// InvalidateCapabilityManifest clears cache and forces the next refresh to hit the node.
	d.InvalidateCapabilityManifest("m1")
	if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", false); err != nil {
		t.Fatal(err)
	}
	if rpcCalls.Load() != 2 {
		t.Fatalf("expected fresh RPC after invalidation, got %d", rpcCalls.Load())
	}

	// Advancing past 5m TTL triggers a fresh RPC.
	clockMu.Lock()
	now = now.Add(capabilityManifestTTL + time.Second)
	clockMu.Unlock()
	if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", false); err != nil {
		t.Fatal(err)
	}
	if rpcCalls.Load() != 3 {
		t.Fatalf("expected fresh RPC after TTL expiry, got %d", rpcCalls.Load())
	}
}

func TestCapabilityManifestNMinusOneFallbackMakesZeroRPCs(t *testing.T) {
	var rpcCalls atomic.Int32
	peer, cleanup := wireTestManifestPeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
		rpcCalls.Add(1)
		return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: "unknown"}
	})
	defer cleanup()

	d := New(Options{})
	mOld := &Machine{
		cfg:    MachineConfig{ID: "legacy-node", Name: "Legacy"},
		d:      d,
		ctx:    t.Context(),
		peer:   peer,
		online: true,
		info: proto.NodeInfo{
			Protocol:     nodeproto.Version,
			Capabilities: []string{nodeproto.Sessions}, // lacks machine.capability_manifest
		},
	}
	mPreHandshake := &Machine{
		cfg:    MachineConfig{ID: "pre-handshake", Name: "Ancient"},
		d:      d,
		ctx:    t.Context(),
		peer:   peer,
		online: true,
		info:   proto.NodeInfo{Protocol: 0},
	}
	d.entries = []*Machine{mOld, mPreHandshake}
	d.byID = map[string]*Machine{"legacy-node": mOld, "pre-handshake": mPreHandshake}

	for _, id := range []string{"legacy-node", "pre-handshake"} {
		m, err := d.RefreshCapabilityManifest(t.Context(), id, true)
		if err != nil || m != nil {
			t.Fatalf("%s: got (%+v, %v), want (nil, nil)", id, m, err)
		}
		if got, ok := d.CapabilityManifest(id); ok || got != nil {
			t.Fatalf("%s: cached=%+v ok=%v, want nil/false", id, got, ok)
		}
	}
	online, manifests, supported := d.CapabilityManifestSnapshot()
	if len(online) != 2 || len(manifests) != 0 || supported["legacy-node"] || supported["pre-handshake"] {
		t.Fatalf("unexpected N-1 snapshot: online=%v manifests=%v supported=%v", online, manifests, supported)
	}
	if rpcCalls.Load() != 0 {
		t.Fatalf("N-1 nodes must not receive capability manifest RPCs, got %d", rpcCalls.Load())
	}
}

// Adversarial P1-4: InvalidateCapabilityManifest and disconnect/reconnect fence stale in-flight write-backs.
func TestCapabilityManifestFencingOnInvalidateAndReconnect(t *testing.T) {
	t.Run("invalidate during blocked flight prevents stale cache write-back", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		peer, cleanup := wireTestManifestPeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
			return proto.MachineCapabilityManifest{
				SchemaVersion: 1,
				Skills:        proto.CapabilitySkills{Fingerprint: "s1-stale"},
			}, nil
		})
		defer cleanup()

		d := New(Options{})
		m := &Machine{
			cfg:    MachineConfig{ID: "m1", Name: "Box"},
			d:      d,
			ctx:    t.Context(),
			peer:   peer,
			online: true,
			info: proto.NodeInfo{
				Protocol:     nodeproto.Version,
				Capabilities: []string{nodeproto.Sessions, nodeproto.MachineCapabilityManifest},
			},
		}
		d.entries = []*Machine{m}
		d.byID = map[string]*Machine{"m1": m}

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = d.RefreshCapabilityManifest(t.Context(), "m1", true)
		}()
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for flight start")
		}
		// Invalidate while flight is in progress.
		d.InvalidateCapabilityManifest("m1")
		close(release)
		<-done

		// Inspect cached directly under lock without triggering a new async refresh.
		m.capManifest.mu.Lock()
		cached := m.capManifest.cached
		m.capManifest.mu.Unlock()
		if cached != nil {
			t.Fatalf("stale flight wrote back after InvalidateCapabilityManifest: %+v", cached)
		}
	})

	t.Run("disconnect and reconnect to peer2 fences late peer1 completion", func(t *testing.T) {
		p1Started := make(chan struct{}, 1)
		p1Release := make(chan struct{})
		peer1, cleanup1 := wireTestManifestPeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			select {
			case p1Started <- struct{}{}:
			default:
			}
			<-p1Release
			return proto.MachineCapabilityManifest{
				SchemaVersion: 1,
				Skills:        proto.CapabilitySkills{Fingerprint: "s1-from-peer1"},
			}, nil
		})
		defer cleanup1()

		peer2, cleanup2 := wireTestManifestPeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			return proto.MachineCapabilityManifest{
				SchemaVersion: 1,
				Skills:        proto.CapabilitySkills{Fingerprint: "s1-from-peer2"},
			}, nil
		})
		defer cleanup2()

		d := New(Options{})
		m := &Machine{
			cfg:    MachineConfig{ID: "m1", Name: "Box"},
			d:      d,
			ctx:    t.Context(),
			peer:   peer1,
			online: true,
			info: proto.NodeInfo{
				Protocol:     nodeproto.Version,
				Capabilities: []string{nodeproto.Sessions, nodeproto.MachineCapabilityManifest},
			},
		}
		d.entries = []*Machine{m}
		d.byID = map[string]*Machine{"m1": m}

		p1Done := make(chan struct{})
		go func() {
			defer close(p1Done)
			_, _ = d.RefreshCapabilityManifest(t.Context(), "m1", true)
		}()
		select {
		case <-p1Started:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for peer1 flight")
		}

		// Simulate detach + reconnect to peer2.
		m.mu.Lock()
		m.peer = peer2
		m.mu.Unlock()
		m.fenceCapabilityManifest(false)

		got2, err := d.RefreshCapabilityManifest(t.Context(), "m1", true)
		if err != nil || got2 == nil || got2.Skills.Fingerprint != "s1-from-peer2" {
			t.Fatalf("peer2 refresh = (%+v, %v), want s1-from-peer2", got2, err)
		}

		// Now let peer1's late RPC complete; it MUST NOT overwrite peer2's manifest.
		close(p1Release)
		<-p1Done

		cached, ok := d.CapabilityManifest("m1")
		if !ok || cached.Skills.Fingerprint != "s1-from-peer2" {
			t.Fatalf("late peer1 overwrote peer2 manifest: %+v", cached)
		}
	})
}

// Adversarial P1-5: unknown_method negative caching and exponential error backoff suppress RPC storms.
func TestCapabilityManifestNegativeCacheAndErrorBackoff(t *testing.T) {
	t.Run("unknown_method suppresses subsequent non-forced refreshes for same peer", func(t *testing.T) {
		var calls atomic.Int32
		peer, cleanup := wireTestManifestPeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			calls.Add(1)
			return nil, &rpc.Error{Code: bus.CodeUnknownMethod, Message: "unknown method"}
		})
		defer cleanup()

		d := New(Options{})
		m := &Machine{
			cfg:    MachineConfig{ID: "m1", Name: "Box"},
			d:      d,
			ctx:    t.Context(),
			peer:   peer,
			online: true,
			info: proto.NodeInfo{
				Protocol:     nodeproto.Version,
				Capabilities: []string{nodeproto.Sessions, nodeproto.MachineCapabilityManifest},
			},
		}
		d.entries = []*Machine{m}
		d.byID = map[string]*Machine{"m1": m}

		if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", false); err == nil {
			t.Fatal("expected unknown_method error on first attempt")
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d, want 1", calls.Load())
		}
		// Repeated non-forced refreshes and cache reads must NOT hammer the node.
		for i := 0; i < 5; i++ {
			if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", false); err != nil {
				t.Fatalf("suppressed refresh returned unexpected error: %v", err)
			}
			_, _ = d.CapabilityManifest("m1")
		}
		if calls.Load() != 1 {
			t.Fatalf("unknown_method negative cache failed: got %d calls, want 1", calls.Load())
		}
	})

	t.Run("transient errors back off exponentially and force=true bypasses backoff", func(t *testing.T) {
		var calls atomic.Int32
		peer, cleanup := wireTestManifestPeer(t, func(_ context.Context, _ string, _ json.RawMessage) (any, error) {
			calls.Add(1)
			return nil, &rpc.Error{Code: "internal", Message: "probe failed"}
		})
		defer cleanup()

		var clockMu sync.Mutex
		now := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
		getNow := func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}

		d := New(Options{})
		m := &Machine{
			cfg:    MachineConfig{ID: "m1", Name: "Box"},
			d:      d,
			ctx:    t.Context(),
			peer:   peer,
			online: true,
			info: proto.NodeInfo{
				Protocol:     nodeproto.Version,
				Capabilities: []string{nodeproto.Sessions, nodeproto.MachineCapabilityManifest},
			},
		}
		m.capManifest.now = getNow
		d.entries = []*Machine{m}
		d.byID = map[string]*Machine{"m1": m}

		// Failure #1 sets 15s backoff.
		if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", false); err == nil {
			t.Fatal("expected error")
		}
		if calls.Load() != 1 {
			t.Fatalf("calls=%d, want 1", calls.Load())
		}
		// Within 15s, non-forced refresh is suppressed.
		clockMu.Lock()
		now = now.Add(10 * time.Second)
		clockMu.Unlock()
		_, _ = d.RefreshCapabilityManifest(t.Context(), "m1", false)
		if calls.Load() != 1 {
			t.Fatalf("backoff failed to suppress call at +10s: calls=%d", calls.Load())
		}

		// Past 15s, retry fires and sets 30s backoff.
		clockMu.Lock()
		now = now.Add(6 * time.Second)
		clockMu.Unlock()
		if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", false); err == nil {
			t.Fatal("expected error on retry")
		}
		if calls.Load() != 2 {
			t.Fatalf("expected retry after 15s backoff, calls=%d", calls.Load())
		}
		// At +20s (< 30s backoff), suppressed.
		clockMu.Lock()
		now = now.Add(20 * time.Second)
		clockMu.Unlock()
		_, _ = d.RefreshCapabilityManifest(t.Context(), "m1", false)
		if calls.Load() != 2 {
			t.Fatalf("30s backoff failed to suppress call at +20s: calls=%d", calls.Load())
		}

		// Explicit force=true bypasses backoff.
		if _, err := d.RefreshCapabilityManifest(t.Context(), "m1", true); err == nil {
			t.Fatal("expected error on forced call")
		}
		if calls.Load() != 3 {
			t.Fatalf("force=true must bypass backoff: calls=%d, want 3", calls.Load())
		}
	})
}
