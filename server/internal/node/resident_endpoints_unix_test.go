//go:build unix

package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestResidentEndpointsSurviveManagerChanges(t *testing.T) {
	started := make(chan struct{}, 1)
	var effects atomic.Int32
	r := startResidentAttachWithRequests(t, func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method != "mcp.call" {
			return struct{}{}, nil
		}
		effects.Add(1)
		started <- struct{}{}
		// The side effect already happened. The old manager loses its reply.
		<-ctx.Done()
		return nil, ctx.Err()
	})
	defer r.end()
	ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
	defer cancel()

	config := DefaultLocalConfig()
	paths := []string{config.AttachPath, config.HookPath, config.RuntimePath}
	inodes := make(map[string]os.FileInfo, len(paths))
	for _, path := range paths {
		holdSocketEntry(t, path)
		inodes[path] = socketFile(t, path)
	}
	rh := r.node.Load().runtimeHost
	rt := dialRuntimeAt(t, config.RuntimePath, withInstance(agyTestHello("agy"), "resident-agy"))
	registration := lookupTestRuntime(rh.reg, "agy")
	if registration == nil {
		t.Fatal("agy hello did not register")
	}
	checkEndpoints := func() {
		t.Helper()
		for _, path := range paths {
			if !os.SameFile(inodes[path], socketFile(t, path)) {
				t.Fatalf("manager transition rebound %s", path)
			}
		}
		if lookupTestRuntime(rh.reg, "agy") != registration {
			t.Fatal("agy registered again during a manager transition")
		}
	}

	r.first.Close()
	select {
	case <-r.lost:
	case <-ctx.Done():
		t.Fatal("manager loss was not detected")
	}
	resumed, err := net.Dial("unix", config.AttachPath)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if err := r.hub.Resume(ctx, resumed, resumed); err != nil {
		t.Fatal(err)
	}
	checkEndpoints()

	mcp := sendLine(t, config.HookPath, `{"kind":"mcp.call","name":"fixture_write","args":{}}`)
	defer mcp.Close()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("MCP never reached the first manager")
	}
	connect := func(handler rpc.Handler) net.Conn {
		t.Helper()
		c, err := net.Dial("unix", config.AttachPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		peer := rpc.New("replacement", c)
		peer.OnRequest = handler
		go func() { _ = peer.Serve(ctx, c) }()
		if err := peer.Call(ctx, "ping", nil, nil); err != nil {
			t.Fatal(err)
		}
		// A manager's first call on a connection is node.info; its answer releases the stop-loss sync barrier.
		if err := peer.Call(ctx, "node.info", map[string]any{}, nil); err != nil {
			t.Fatal(err)
		}
		return c
	}
	nextRequest := func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "mcp.call" {
			effects.Add(1)
		}
		return struct{}{}, nil
	}
	manager := connect(nextRequest)
	_ = mcp.SetReadDeadline(time.Now().Add(3 * time.Second))
	var reply proto.ToolResult
	if err := json.NewDecoder(mcp).Decode(&reply); err == nil && !reply.IsError || err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("request started under the old manager did not end with it: %+v, %v", reply, err)
	}
	checkEndpoints()

	for range 2 {
		manager.Close()
		waitFor(t, "standby after the manager ended", func() bool {
			got, err := nodeclient.Dial(ctx, sockRequest{Kind: "ping"})
			var ping struct{ Standby bool }
			return err == nil && json.Unmarshal(got, &ping) == nil && ping.Standby
		})
		checkEndpoints()
		notice, err := nodeclient.NotifyNode(ctx, nodeclient.Dial, nodeclient.NotifyRequest{Title: "Offline notice"}, "")
		if err != nil || !notice.Queued {
			t.Fatalf("offline notification: %+v, %v", notice, err)
		}
		replayed, release := make(chan string, 1), make(chan struct{})
		manager = connect(func(callCtx context.Context, method string, raw json.RawMessage) (any, error) {
			if method != "notify" {
				return nextRequest(callCtx, method, raw)
			}
			var notice struct {
				ID string `json:"spool_id"`
			}
			_ = json.Unmarshal(raw, &notice)
			replayed <- notice.ID
			select {
			case <-release:
				return map[string]bool{"sent": true}, nil
			case <-callCtx.Done():
				return nil, callCtx.Err()
			}
		})
		select {
		case id := <-replayed:
			if id == "" {
				t.Fatal("offline notification lost its spool ID")
			}
		case <-ctx.Done():
			t.Fatal("offline notification was not replayed")
		}
		client := sendLine(t, config.HookPath, `{"kind":"ping"}`)
		_ = client.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		var b [1]byte
		if _, err := client.Read(b[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
			client.Close()
			t.Fatalf("online dispatch opened before replay completed: %v", err)
		}
		close(release)
		_ = client.SetReadDeadline(time.Now().Add(3 * time.Second))
		var ping struct{ OK, Standby bool }
		err = json.NewDecoder(client).Decode(&ping)
		client.Close()
		if err != nil || !ping.OK || ping.Standby {
			t.Fatalf("after replay: %+v %v", ping, err)
		}
		checkEndpoints()
	}
	if len(hooks.OpenSpool(hooks.SpoolPath()).Load()) != 0 || effects.Load() != 1 {
		t.Fatalf("replay left spool entries or repeated a side effect (calls: %d)", effects.Load())
	}
	select {
	case <-rt.closed:
		t.Fatal("the original agy stream closed")
	default:
	}
}
