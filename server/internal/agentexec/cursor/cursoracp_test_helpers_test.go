package cursor

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func cursorACPTestPeerPair(t *testing.T, onReq func(context.Context, string, json.RawMessage) (any, error), onEvt func(string, json.RawMessage)) *rpc.Peer {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	srv := rpc.New("srv", serverConn)
	srv.OnRequest = onReq
	srv.OnEvent = onEvt
	cli := rpc.New("cli", clientConn)
	go func() { _ = srv.Serve(ctx, serverConn) }()
	go func() { _ = cli.Serve(ctx, clientConn) }()
	t.Cleanup(func() {
		cancel()
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	return cli
}

func pollCursorACPCondition(t *testing.T, timeout, interval time.Duration, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ticker.C:
			if cond() {
				return
			}
		case <-timer.C:
			if cond() {
				return
			}
			t.Fatalf("condition not met within %s", timeout)
		}
	}
}

func newCursorSessionForTest(id, uuid, status string, stopping bool, proc *cursorACPProc) *cursorACPSession {
	return &cursorACPSession{id: id, uuid: uuid, status: status, stopping: stopping, proc: proc}
}

func newCursorBridgeForTest(home string, peer *rpc.Peer) *cursorACPBridge {
	b := newCursorACPBridge(home, nil, func(string, ...any) {})
	b.peer = peer
	return b
}
