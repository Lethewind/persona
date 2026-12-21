package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// MethodPing is the bus heartbeat on the control lane.
	MethodPing = "ping"
	lanesWait  = 10 * time.Second
)

// EnableManagerLanes configures both bus peers before Serve. Cancel and credit acknowledgements already use control.
// Large request/reply traffic is still interactive. HTTP upload bodies and relay streams use separate sockets.
func EnableManagerLanes(p *rpc.Peer) {
	p.EnableLanes([]string{
		MethodPing,
		assistantwire.MethodHello,
		assistantwire.MethodHealthDeep,
		assistantwire.MethodDebugGoroutineDump,
		assistantwire.MethodDebugTraceQuery,
	}, nil)
}

func enableManagerReplies(p *rpc.Peer) {
	p.CreditReplies(
		assistantwire.MethodHTTP, assistantwire.MethodHTTPStreamed, // either HTTP envelope can return a large body
		devicewire.MethodCall, devicewire.MethodReadCall, // node files, transcripts, images, and inventories
		assistantwire.MethodTools, assistantwire.MethodTool, assistantwire.MethodContext, // tool output and context
		assistantwire.MethodAssistantConversations, assistantwire.MethodAssistantMessages, assistantwire.MethodAssistantSessionPlaces, assistantwire.MethodAssistantExtensionRead,
		assistantwire.MethodAssistantEntriesList, assistantwire.MethodAssistantMemory,
		assistantwire.MethodKBList, assistantwire.MethodKBGet, assistantwire.MethodKBDay, assistantwire.MethodKBSearch,
		assistantwire.MethodKBRecent, assistantwire.MethodKBExtensionDay, assistantwire.MethodKBBodylessItems,
		assistantwire.MethodModelsLauncherHTTP, assistantwire.MethodModelsExtensionComplete,
		assistantwire.MethodModelsPurposeComplete, assistantwire.MethodTranscriptionExtension,
		extwire.MethodHubCall, extwire.MethodSourceExport, // arbitrary extension call results and source bundles
	)
}

func (c *Client) upgradeManagerLanes(ctx context.Context, p *rpc.Peer, res json.RawMessage) {
	var hello assistantwire.BusLanesHello
	if json.Unmarshal(res, &hello) != nil || !hello.BusLanes {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, lanesWait)
	defer cancel()
	if err := p.UpgradeLanes(ctx); err != nil {
		// A refusal leaves JSON lines. A late grant still switches both directions in rpc.Peer.
		c.slog().Warn("lanes upgrade fallback", slog.String("event", "lanes_fallback"), slog.Any("reason", err))
	}
}

// Keepalive uses WebSocket pings in legacy mode. Framed peers send ping and pong on the control lane.
func (c *Conn) Keepalive(ctx context.Context, p *rpc.Peer, every, timeout time.Duration) error {
	return keepalive(ctx, func(ctx context.Context) error {
		if !p.Framed() {
			return c.ws.Ping(ctx)
		}
		start := time.Now()
		err := p.Call(ctx, MethodPing, nil, nil)
		if errors.Is(err, context.DeadlineExceeded) && p.PingActivity().After(start) {
			return nil // a reply is still coming through
		}
		return err
	}, every, timeout, nil)
}

// RPCFrameReader reads binary batches after the last incoming JSON line.
func (c *Conn) RPCFrameReader(maxBatch int) io.Reader {
	c.ws.SetReadLimit(int64(maxBatch))
	return &rpcFrames{ws: c.ws, ctx: c.ctx}
}

// RPCFrameWriter writes binary batches after the last outgoing JSON line.
func (c *Conn) RPCFrameWriter() io.Writer { return &rpcFrames{ws: c.ws, ctx: c.ctx} }

type rpcFrames struct {
	ws  *websocket.Conn
	ctx context.Context
	msg io.Reader
}

func (f *rpcFrames) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if f.msg == nil {
			typ, r, err := f.ws.Reader(f.ctx)
			if err != nil {
				return 0, readError(err)
			}
			if typ != websocket.MessageBinary {
				return 0, fmt.Errorf("bus: expected a binary RPC frame, got %v", typ)
			}
			f.msg = r
		}
		n, err := f.msg.Read(p)
		if err == io.EOF {
			f.msg, err = nil, nil
		}
		if n > 0 || err != nil {
			return n, err
		}
	}
}

func (f *rpcFrames) Write(p []byte) (int, error) {
	if err := f.ws.Write(f.ctx, websocket.MessageBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (f *rpcFrames) InterruptWrite() { _ = f.ws.CloseNow() }
