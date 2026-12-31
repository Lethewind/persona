package sessionops_test

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// plugin is a plugin runtime's process as its hello describes it. Connecting it again is the same process reconnecting.
type plugin struct {
	id     string // the runtime id, and the agent its sessions run unless agent names another
	agent  string
	caps   map[string]bool // what the hello declares: "start", "send", "interrupt", "close", …
	many   bool            // names no process in its hello: several of them may be connected at once
	answer func(c *pluginConn, method string, params json.RawMessage) (any, error)

	instance string // the process its hello names, "" one of its own (many)
	dataDir  string // the profile its hello names, "" none
}

// pluginConn is one connection of a plugin to the node.
type pluginConn struct {
	n    *testNode
	id   string
	conn net.Conn
	peer *rpc.Peer

	mu    sync.Mutex
	got   map[string][]string      // the parameters of the requests the node sent it, by method
	holds map[string]chan struct{} // the methods whose next request is answered only once the channel is closed
}

// connect dials the node's runtime socket and says hello.
func (n *testNode) connect(p plugin) *pluginConn {
	n.t.Helper()
	conn, err := net.Dial("unix", n.socket)
	if err != nil {
		n.t.Fatal(err)
	}
	return n.attach(p, conn)
}

// attach is connect over a connection that is there already.
func (n *testNode) attach(p plugin, conn net.Conn) *pluginConn {
	n.t.Helper()
	c := &pluginConn{n: n, id: p.id, conn: conn, peer: rpc.New("plugin", conn), got: map[string][]string{}}
	c.peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		c.mu.Lock()
		c.got[method] = append(c.got[method], string(params))
		hold := c.holds[method]
		delete(c.holds, method)
		c.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if p.answer == nil {
			return map[string]any{"ok": true}, nil
		}
		return p.answer(c, method, params)
	}
	var done sync.WaitGroup
	done.Go(func() { _ = c.peer.Serve(n.ctx, conn) })
	n.t.Cleanup(func() { _ = conn.Close(); done.Wait() })
	c.hello(p)
	return c
}

// hello introduces the connection as p. A plugin may say it again on the same connection, with other capabilities. Its
// launcher is its id: a plugin that declares "assistant" runs assistant conversations under that name.
func (c *pluginConn) hello(p plugin) {
	c.n.t.Helper()
	caps := map[string]bool{"driver_spi": true}
	maps.Copy(caps, p.caps)
	hello := map[string]any{
		"runtime": p.id, "agent": cmp.Or(p.agent, p.id), "name": p.id, "launcher": p.id, "version": "test", "caps": caps,
		"driver": proto.DriverDescriptorWire{Version: 1, DisplayName: p.id, RuntimeID: proto.DriverRuntimeID(p.id)},
	}
	if !p.many {
		hello["instance"] = cmp.Or(p.instance, p.id+"-process")
	}
	if p.dataDir != "" {
		hello["data_dir"] = p.dataDir
	}
	ctx, cancel := context.WithTimeout(c.n.ctx, patience)
	defer cancel()
	if err := c.peer.Call(ctx, "runtime.hello", hello, nil); err != nil {
		c.n.t.Fatalf("runtime.hello: %v", err)
	}
}

// list says which sessions run in the plugin now and waits until the manager sees them there.
func (c *pluginConn) list(sessions ...string) {
	c.n.t.Helper()
	rows := make([]map[string]any, 0, len(sessions))
	for _, id := range sessions {
		rows = append(rows, map[string]any{"session_id": id, "agent": c.id, "status": proto.StatusWorking, "cwd": "/w"})
	}
	c.tell("runtime.sessions", map[string]any{"sessions": rows})
	for _, id := range sessions {
		c.n.untilRow(id+" in "+c.id, id, func(s proto.Session) bool { return s.Agent == c.id && s.Status == proto.StatusWorking })
	}
}

// asked is the parameters of each request of this method the connection got.
func (c *pluginConn) asked(method string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got[method])
}

// tell sends the node an event.
func (c *pluginConn) tell(event string, params any) {
	c.n.t.Helper()
	if err := c.peer.Notify(event, params); err != nil {
		c.n.t.Fatal(err)
	}
}

// lists says that the plugin has one session, in this status and at this version, and waits until the manager sees it.
func (c *pluginConn) lists(id, status string, rev int64) {
	c.n.t.Helper()
	c.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": id, "agent": c.id, "status": status, "cwd": "/w", "rev": rev}}})
	c.n.untilRow(id+" "+status, id, func(s proto.Session) bool { return s.Agent == c.id && s.Status == status && s.Rev == rev })
}
