package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
)

func silentHub(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	meshNoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			context.AfterFunc(t.Context(), func() { _ = conn.Close() })
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	peerCLIHubAt(t, port)
	return port
}

func servePeerCLI(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	meshNoError(t, err)
	peerCLIHubAt(t, port)
	return port
}

func peerCLIHubAt(t *testing.T, port string) {
	t.Helper()
	home := peerCLIHome(t)
	meshNoError(t, os.MkdirAll(filepath.Join(home, ".persona"), 0o700))
	meshNoError(t, os.WriteFile(filepath.Join(home, ".persona", "hub.json"), []byte(`{"listen":"127.0.0.1:`+port+`","token":"t"}`), 0o600))
}

func peerCLIHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", "")
	t.Setenv("PERSONA_LISTEN", "")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func within(t *testing.T, limit time.Duration, name string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("%s still waits on a hub that never answers after %s", name, limit)
		return nil
	}
}

// `hub pair --peer` and `hub peer …` on a silent hub end on cancel or adminCallLimit (full matrix in hub/httpauth/peer_cli_test.go).
func TestPeerCommandsOnAHubThatNeverAnswers(t *testing.T) {
	port := silentHub(t)
	saved := adminCallLimit
	adminCallLimit = 250 * time.Millisecond
	t.Cleanup(func() { adminCallLimit = saved })
	if err := within(t, 3*time.Second, "peer list", func() error {
		return PeerCommand(context.Background(), []string{"list"}, strings.NewReader(""), io.Discard)
	}); err == nil || !strings.Contains(err.Error(), "did not answer within") || !strings.Contains(err.Error(), port) {
		t.Errorf("peer list: %v, want hub on port %s not answering", err, port)
	}
	adminCallLimit = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, cancel)
	if err := within(t, 2*time.Second, "pair --peer", func() error { return PairPeer(ctx) }); !errors.Is(err, context.Canceled) {
		t.Errorf("pair --peer: %v, want context.Canceled", err)
	}
}

// A usage mistake or help flag refuses before reading or creating hub.json (full matrix in hub/httpauth/peer_cli_test.go).
func TestPeerArguments(t *testing.T) {
	home := peerCLIHome(t)
	var ue clitext.UsageError
	if err := PeerCommand(context.Background(), []string{"center", "a", "b"}, strings.NewReader(""), io.Discard); !errors.As(err, &ue) {
		t.Fatalf("peer center a b: %v, want a usage mistake", err)
	}
	var out strings.Builder
	if err := PeerCommand(context.Background(), []string{"-h"}, strings.NewReader(""), &out); err != nil || out.String() != clitext.Named(peerUsage)+"\n" {
		t.Fatalf("peer -h: err=%v out=%q", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(home, ".persona", "hub.json")); !os.IsNotExist(err) {
		t.Errorf("usage/help touched hub.json: %v", err)
	}
}

func TestPeerListAndAdminSplitFoldedAndDerived(t *testing.T) {
	h := newTestHub(t)
	h.mesh.peers = map[string]db.Peer{"hub-m": {HubID: "hub-m", Name: "Member"}, "hub-f": {HubID: "hub-f", Name: "Folded"}}
	h.mesh.records = map[string]*hubRecord{
		"hub-m": {HubID: "hub-m", Name: "Member", Machines: []recMachine{{ID: "shared"}, {ID: "relayed"}}},
		"hub-f": {HubID: "hub-f", Name: "Folded", Machines: []recMachine{{ID: "only-direct"}}},
	}
	direct := newMachine(h, MachineConfig{ID: "shared", Kind: "link"})
	direct.paths = []devicewire.PathInfo{{Via: "link", HubID: "center", ID: "shared", OK: true, Active: true}, {Via: viaHub, HubID: "hub-m", ID: "shared", OK: true}, {Via: viaHub, HubID: "hub-f", ID: "only-direct", OK: true}}
	derived := newMachine(h, MachineConfig{ID: "relayed", Kind: viaHub})
	derived.derived, derived.paths = true, []devicewire.PathInfo{{Via: viaHub, HubID: "hub-m", ID: "relayed", OK: true, Active: true}}
	h.machines, h.byID = []*Machine{direct, derived}, map[string]*Machine{"shared": direct, "relayed": derived}

	mux := http.NewServeMux()
	h.registerPeerAdmin(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/peers", nil))
	var resp struct {
		Peers []peerItem `json:"peers"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil || len(resp.Peers) != 2 ||
		resp.Peers[0].Machines != 1 || resp.Peers[0].MachinesDirect != 1 || resp.Peers[0].MachinesRelayed != 0 ||
		resp.Peers[1].Machines != 2 || resp.Peers[1].MachinesDirect != 1 || resp.Peers[1].MachinesRelayed != 1 {
		t.Fatalf("GET /api/v1/admin/peers (%d): %s", rec.Code, rec.Body.String())
	}
	servePeerCLI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/admin/cli/peers" {
			_, _ = w.Write(rec.Body.Bytes())
		} else if r.URL.Path == "/api/v1/admin/cli/mesh" {
			io.WriteString(w, `{"role":"center","term":2,"center":{"hub_id":"center","name":"Center","online":true}}`)
		} else {
			http.NotFound(w, r)
		}
	})
	t.Setenv("PERSONA_LANG", "en")
	var out strings.Builder
	meshNoError(t, PeerCommand(context.Background(), []string{"list"}, strings.NewReader(""), &out))
	for _, want := range []string{"1 computer, reached directly here\n", "2 computers (1 relayed, 1 reached directly here)\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}
