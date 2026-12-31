package node

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/rpc"
	"io"
	"sync"
	"testing"
)

// Universal node helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

// hubPushes gives the node a hub connection and returns what it pushes there; closing pw ends it.
func hubPushes(n *Node) (<-chan hubPush, *io.PipeWriter) {
	pr, pw := io.Pipe()
	n.peer = rpc.New("n", pw)
	out := make(chan hubPush, 64)
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var m hubPush
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				out <- m
			}
		}
	}()
	return out, pw
}

// pollNode runs the node's herdr poll loop (no event stream: a snapshot every tick) with a hub connection, and
// returns what it pushes; stop ends the loop and waits until it has returned.
func pollNode(t *testing.T, n *Node) (pushes <-chan hubPush, stop func()) {
	t.Helper()
	out, pw := hubPushes(n)
	n.events = newHerdrEvents()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { n.pollAgents(ctx); close(done) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
			pw.Close()
		})
	}
	t.Cleanup(stop)
	return out, stop
}

// hubPush is one notification the node sent the hub.
type hubPush struct {
	Event  string          `json:"event"`
	Params json.RawMessage `json:"params"`
}

// requestCtx is request with ctx as the hub's call (its deadline, as the hub gives it).
func requestCtx(t *testing.T, ctx context.Context, n *Node, method string, params map[string]any) (map[string]any, error) {
	t.Helper()
	b, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	res, err := n.handle(ctx, method, b)
	out := map[string]any{}
	if res != nil {
		rb, _ := json.Marshal(res)
		_ = json.Unmarshal(rb, &out)
	}
	return out, err
}

// request runs one hub request through the node's handler; the result comes back as decoded JSON.
func request(t *testing.T, n *Node, method string, params map[string]any) (map[string]any, error) {
	t.Helper()
	return requestCtx(t, context.Background(), n, method, params)
}

// hubPipe gives n a hub connection without starting anything: what n pushes comes out of the channel.
func hubPipe(t *testing.T, n *Node) <-chan hubPush {
	t.Helper()
	pr, pw := io.Pipe()
	n.peer, n.events = rpc.New("n", pw), newHerdrEvents()
	out := make(chan hubPush, 64)
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		for sc.Scan() {
			var m hubPush
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				out <- m
			}
		}
	}()
	t.Cleanup(func() { pw.Close() })
	return out
}

// boundedTestNode returns a remoteTestNode with the production Codex home index wait budgets
// (codexhome.DefaultScanWait and DefaultListWait), for tests that deliberately block a home's scan.
func boundedTestNode(t *testing.T) *Node {
	t.Helper()
	n := remoteTestNode(t)
	n.codices.index = codexhome.NewHomeIndex(0, 0, 0)
	return n
}
