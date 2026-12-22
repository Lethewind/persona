//go:build !node_shard || node_codex

package node

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/proto"
)

// An accepted socket is registered before run waits on the registry, so a close() in that wait closes it.
func TestCodexRemoteCloseDuringRegistryWaitClosesSocket(t *testing.T) {
	gone := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for {
			if _, _, err := ws.Read(context.Background()); err != nil {
				close(gone)
				return
			}
		}
	}))
	defer srv.Close()
	r := newCodexRegistry()
	n := &Node{codices: r}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := &codexRemote{n: n, spec: proto.CodexServer{ID: "close-race", Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http")},
		ctx: ctx, cancel: cancel, done: make(chan struct{}), threads: map[string]remoteThread{}, asks: map[string]*remoteAsk{}, finished: map[string]bool{}}
	r.mu.Lock()
	ended := make(chan struct{})
	go func() { c.run(); close(ended) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		st := string(buf[:runtime.Stack(buf, true)])
		waiting := false
		for _, g := range strings.Split(st, "\n\n") {
			if strings.Contains(g, "(*codexRemote).run") && strings.Contains(g, "sync.(*Mutex).Lock") {
				waiting = true
			}
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			r.mu.Unlock()
			t.Fatal("run did not reach the registry wait")
		}
		runtime.Gosched()
	}
	c.close()
	r.mu.Unlock()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("accepted socket stayed open after close()")
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("run did not finish")
	}
}
