package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// runtimeHub is the hub end of a node under test: the events it got and how it answers interactions.
type runtimeHub struct {
	modeSets     []proto.ModeSetEvent
	mu           sync.Mutex
	events       []string
	lists        [][]proto.Session
	items        []json.RawMessage
	deltas       []json.RawMessage
	cancels      []string
	asked        []proto.Interaction
	askedOrigins []string
	resolve      func(proto.Interaction) proto.Resolution
	resolveErr   func(proto.Interaction) error
	nodePeer     *rpc.Peer
	cancel       context.CancelFunc
	// drop ends the link from the hub's side: the node's connection closes, as when the hub goes away.
	drop func()
	// answer takes the other hub calls (mcp.tools, assistant.context…); handled false: an unexpected call.
	answer func(method string, params json.RawMessage) (res any, err error, handled bool)
}

func (b *runtimeHub) lastList() []proto.Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.lists) == 0 {
		return nil
	}
	return b.lists[len(b.lists)-1]
}

func (b *runtimeHub) listCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.lists)
}

// runtimeNode is a node with a runtime socket in a short temp dir (unix socket paths are short on macOS) and a fake hub.
func runtimeNode(t *testing.T) (*Node, *runtimeHub) {
	t.Helper()
	return runtimeNodeOn(t, nil)
}

// runtimeNodeOn is runtimeNode serving a hub connection on a resident node's shared runtime host (nil: its own socket).
func runtimeNodeOn(t *testing.T, shared *RuntimeHost) (*Node, *runtimeHub) {
	t.Helper()
	return runtimeNodeTapped(t, shared, nil)
}

// runtimeNodeTapped is runtimeNodeOn writing whatever the node writes to the hub to tap first (nil: no tap). A write
// that fails on tap fails, and the hub does not get it.
func runtimeNodeTapped(t *testing.T, shared *RuntimeHost, tap io.Writer) (*Node, *runtimeHub) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "jb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// A launchers.list here fills the package's launcher cache from this test's home, where no claude is: a later test
	// in the process would be answered that list for its own home until the cache expires, and refused its claude
	// launcher (TestScheduledPromptDeliveryThroughNode after TestRuntimeLaunchers). The next list reads its own.
	t.Cleanup(invalidateLauncherCache)
	n, _ := testNode(t)
	n.logger = log.New(io.Discard, "", 0)
	n.runtimes = newRuntimeRegistry()
	n.hosts = herdrHosts(&herdr.Client{Bin: filepath.Join(dir, "no-herdr")}) // herdr unreachable: no socket, no binary
	// No running claude to find: the real scan found the hub's assistant, and the list read its transcripts.
	n.cdirs = newClaudeDirs()
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{}
	n.modes = map[string]sessionModes{}

	ctx, cancel := context.WithCancel(context.Background())
	n2hR, n2hW := io.Pipe()
	h2nR, h2nW := io.Pipe()
	var toHub io.Writer = n2hW
	if tap != nil {
		toHub = io.MultiWriter(tap, n2hW)
	}
	n.peer = rpc.New("n", toHub)
	n.peer.OnRequest = n.handle
	peer := n.peer // served below: a test may give the node another connection later
	hub := rpc.New("h", h2nW)
	end := &runtimeHub{nodePeer: hub, cancel: cancel, resolve: func(proto.Interaction) proto.Resolution { return proto.Resolution{Dismiss: true} },
		drop: func() { _ = h2nW.Close() }}
	hub.OnEvent = func(event string, params json.RawMessage) {
		end.mu.Lock()
		defer end.mu.Unlock()
		end.events = append(end.events, event)
		switch event {
		case proto.EventModeSet:
			var e proto.ModeSetEvent
			_ = json.Unmarshal(params, &e)
			end.modeSets = append(end.modeSets, e)
		case "sessions.changed":
			var p struct {
				Sessions []proto.Session `json:"sessions"`
			}
			_ = json.Unmarshal(params, &p)
			end.lists = append(end.lists, p.Sessions)
		case "session.items":
			end.items = append(end.items, params)
		case "session.delta":
			end.deltas = append(end.deltas, params)
		case "interaction.cancel":
			var p struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(params, &p)
			end.cancels = append(end.cancels, p.ID)
		}
	}
	hub.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "interaction.create":
			var p struct {
				Interaction proto.Interaction `json:"interaction"`
				Origin      string            `json:"origin"`
			}
			_ = json.Unmarshal(params, &p)
			end.mu.Lock()
			end.asked = append(end.asked, p.Interaction)
			end.askedOrigins = append(end.askedOrigins, p.Origin)
			resolve := end.resolve
			resolveErr := end.resolveErr
			end.mu.Unlock()
			if resolveErr != nil {
				return nil, resolveErr(p.Interaction)
			}
			return resolve(p.Interaction), nil
		}
		end.mu.Lock()
		answer := end.answer
		end.mu.Unlock()
		if answer != nil {
			if res, err, handled := answer(method, params); handled {
				return res, err
			}
		}
		return nil, errors.New("unexpected hub call " + method)
	}
	go func() { _ = hub.Serve(ctx, n2hR) }()
	go func() { _ = peer.Serve(ctx, h2nR) }()
	var ownRH *RuntimeHost
	if shared != nil {
		shared.attach(n)
	} else {
		rh, err := listenNodeTestRuntime(ctx, n, filepath.Join(dir, "h.sock"))
		if err != nil {
			t.Fatal(err)
		}
		ownRH = rh
	}
	t.Cleanup(func() {
		cancel()
		_ = n2hW.Close()
		_ = h2nW.Close()
		ownRH.waitDone()
	})
	// Runs first, while the hub still reads: an engine switch's list, still being built, goes to it and reads package
	// state (botmuxBin) that later tests swap.
	t.Cleanup(n.engLists.Wait)
	return n, end
}
