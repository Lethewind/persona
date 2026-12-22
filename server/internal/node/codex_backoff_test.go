//go:build !node_shard || node_codex

package node

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestCodexRetryBackoff (the pure 5/10/20/40/60 schedule table) moved with the
// RetryBook state machine to agentexec/codex/codexdaemon/endpointstate_test.go
// (#33387, W10-1a2). This file keeps the live registry join behavior.

// A Unix endpoint whose socket is missing is not dialled again on the next call; once its app-server listens there,
// the next call joins it.
func TestCodexRemoteBackoffJoinsANewSocketAtOnce(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	dir, err := os.MkdirTemp("/tmp", "cxb") // sun_path is short on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "app-server-control.sock")
	spec := proto.CodexServer{ID: "unix", Home: canonicalCodexHome(home, n.home), Endpoint: "unix://" + socket}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	retry := func() (fails int, at time.Time, live bool) {
		n.codices.mu.Lock()
		defer n.codices.mu.Unlock()
		_, live = n.codices.remotes[spec.ID]
		at, _ = n.codices.retryBook.At(spec.ID)
		return n.codices.retryBook.Fails(spec.ID), at, live
	}

	n.ensureCodexRemote(ctx, spec)
	waitFor(t, "the failed attempt", func() bool { b, _, live := retry(); return !live && b == 1 })
	first, firstAt, _ := retry()
	n.ensureCodexRemote(ctx, spec)
	if b, at, live := retry(); live || b != first || !at.Equal(firstAt) {
		t.Fatal("dialled again at once, the socket still missing")
	}

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(socket, 0o600)
	f := &remoteFixture{home: home, threads: []string{remoteRaw}}
	server := &http.Server{Handler: http.HandlerFunc(f.serve)}
	go server.Serve(ln)
	defer server.Close()
	n.ensureCodexRemote(ctx, spec)
	waitFor(t, "joined the new socket", func() bool {
		_, _, err := n.codexOwner(n.registerCodex(home, remoteRaw, ""))
		return err == nil
	})
	n.codices.mu.Lock()
	c := n.codices.remotes[spec.ID]
	n.codices.mu.Unlock()
	c.close()
	waitFor(t, "the backoff cleared", func() bool { b, _, live := retry(); return !live && b == 0 })
}
