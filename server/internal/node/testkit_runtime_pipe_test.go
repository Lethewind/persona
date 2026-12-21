package node

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/rpc"
	"io"
	"testing"
)

func newPipeRuntimeConn(t *testing.T, handler func(ctx context.Context, method string, params json.RawMessage) (any, error)) *runtimeConn {
	t.Helper()
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()

	clientPeer := rpc.New("node-test", c2sW)
	serverPeer := rpc.New("rt-test", s2cW)
	serverPeer.OnRequest = handler

	ctx, cancel := context.WithCancel(context.Background())
	clientDone := make(chan struct{})
	serverDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		_ = clientPeer.Serve(ctx, s2cR)
	}()
	go func() {
		defer close(serverDone)
		_ = serverPeer.Serve(ctx, c2sR)
	}()
	t.Cleanup(func() {
		cancel()
		_ = c2sW.Close()
		_ = s2cW.Close()
		_ = c2sR.Close()
		_ = s2cR.Close()
		<-clientDone
		<-serverDone
	})

	return &runtimeConn{
		peer:  clientPeer,
		hello: runtimeHello{Runtime: "fake-rt", Name: "FakeRT"},
	}
}
