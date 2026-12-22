//go:build !node_shard || node_codex

package node

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A registry lock can delay logging across a sample boundary after the dial returned.
func TestCodexRejectRunDatesRefusalBeforeLock(t *testing.T) {
	closed := make(chan struct{})
	var once sync.Once
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			once.Do(func() { close(closed) })
		}
	}
	srv.Start()
	defer srv.Close()
	r := newCodexRegistry()
	n := &Node{codices: r}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	endpoint := "ws://" + srv.Listener.Addr().String()
	c := &codexRemote{n: n, spec: proto.CodexServer{ID: "reject-time", Endpoint: endpoint}, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	r.mu.Lock()
	locked := true
	defer func() {
		if locked {
			r.mu.Unlock()
		}
	}()
	ended := make(chan struct{})
	go func() { c.run(); close(ended) }()
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("refused transport did not close")
	}
	// Confirm run is waiting on the registry mutex, so its dial has already returned.
	deadline := time.Now().Add(time.Second)
	for {
		buf := make([]byte, 1<<20)
		size := runtime.Stack(buf, true)
		waiting := false
		for _, block := range strings.Split(string(buf[:size]), "\n\n") {
			if strings.Contains(block, "(*codexRemote).run") && strings.Contains(block, "sync.(*Mutex).Lock") {
				waiting = true
				break
			}
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not reach registry mutex")
		}
		runtime.Gosched()
	}
	boundary := time.Now()
	r.mu.Unlock()
	locked = false
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("run did not finish")
	}
	r.mu.Lock()
	at, _ := r.rejectLog.LastAt(endpoint)
	r.mu.Unlock()
	if !at.Before(boundary) {
		t.Fatalf("dial returned before boundary but last_at was recorded after registry wait: last_at=%s boundary=%s", at.Format(time.RFC3339Nano), boundary.Format(time.RFC3339Nano))
	}
}
