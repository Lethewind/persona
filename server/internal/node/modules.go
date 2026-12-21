package node

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/proto"
)

// hubModules is the run-time module switch as this computer's hub announced it (node.configure's hub_features, by the
// clients' rule: moduleswitch.FromFeatures). A node has no settings row; its hub's manager reads the `modules` row and
// announces a module.<id> flag for each module it loaded. The node's provider seams (imessageport, …) ask it. It is the
// process's, not one connection's: a node serves one hub, and a reconnect's node.configure replaces it. Before the
// first node.configure, or from a hub that publishes no module flags, every module is on.
var hubModules atomic.Pointer[moduleswitch.Set]

// nodeModules is the switch the node's seams read now.
func nodeModules() moduleswitch.Set {
	if s := hubModules.Load(); s != nil {
		return *s
	}
	return moduleswitch.Set{}
}

// setHubModules records the hub's features: the modules whose seams this build has (moduleswitch.Seams) and whose flag
// the hub does not announce are off.
func setHubModules(features []string) {
	var known []string
	for _, s := range moduleswitch.Seams() {
		known = append(known, s.Module)
	}
	s := moduleswitch.FromFeatures(features, known)
	hubModules.Store(&s)
}

// applyHubModules installs the feature snapshot and updates the extra hosts in one turn with engine.use.
// Lock order is eng.use, eng.mu, then n.mu. RPC notifications and session refreshes follow after unlock.
func (n *Node) applyHubModules(features []string) {
	n.eng.use.Lock()
	_, wasOn := extraEngines()
	setHubModules(features)
	_, on := extraEngines()
	changed, terms := n.syncExtraEngineHostsLocked(on)
	n.eng.use.Unlock()

	if !screenport.On(nodeModules()) {
		n.endScreenLinks()
		screenport.EndAll(n.media)
	}
	if wasOn != on {
		select {
		case n.engRep.extraKick <- struct{}{}:
		default:
		}
	}
	n.finishTermStreams(terms, "the machine's terminal engine is unavailable: module engines-extra is switched off")
	if changed && !n.sessionListingPending.Load() {
		n.publishSessionsSoon()
	}
}

// screenLinks are the screen-share module's sessions (screenport), nil when this build has none or the hub switched
// the module off: a live screen is then the plain relayed stream, as in a build without it.
func (n *Node) screenLinks() screenport.Links {
	if n.links == nil || !screenport.On(nodeModules()) {
		return nil
	}
	return n.links
}

func (n *Node) screenSession(pair string) screenport.Session {
	if links := n.screenLinks(); links != nil {
		return links.Get(pair)
	}
	return nil
}

func (n *Node) endScreenLinks() {
	n.linksMu.Lock()
	defer n.linksMu.Unlock()
	if n.links != nil {
		n.links.EndAll()
	}
}

// nodeScreenHost adapts the live Node to screenport.Host for the screen-share module's per-node service. Every method
// reads n lazily: n.streams is created when the node starts serving, after New builds the media service.
type nodeScreenHost struct{ n *Node }

func (h *nodeScreenHost) Logf() func(string, ...any) {
	if h.n.logger != nil {
		return h.n.logger.Printf
	}
	return func(string, ...any) {}
}

func (h *nodeScreenHost) Streams() screenport.StreamHost { return h.n.streams }

func (h *nodeScreenHost) AwakeWatch() func() { return awake.watch() }

func (h *nodeScreenHost) Session(pair string) screenport.Session { return h.n.screenSession(pair) }

// screenMedia returns the per-node screen-share media service when this build has the module and the hub has it on;
// nil in a trimmed build or after the switch turns it off. Callers treat nil as "plain RFB relay only".
func (n *Node) screenMedia() screenport.Media {
	if n.media == nil || !screenport.MediaOn(nodeModules()) {
		return nil
	}
	return n.media
}

// screenMethod is the screen.* dispatch. With the module present it delegates to the typed Media service; without it
// (tag-cut build or hub switch off) screenport.ScreenMethod returns the unavailable error the node used to return.
func (n *Node) screenMethod(ctx context.Context, method string, params json.RawMessage) (any, error) {
	return screenport.ScreenMethod(n.screenMedia(), method, ctx, params)
}

// screen.helper_install is a node method of its own, dispatched from the node's method table rather than as a label of
// handleMethod's switch: that switch's labels are a frozen list (central_lists/node_handle_method.txt) and the table is
// consulted before it (node.go). It reaches the same forwarder as screen.dial and screen.phone.
func init() {
	nodeRPC("screen.helper_install", func(n *Node, ctx context.Context, params json.RawMessage) (any, error) {
		return n.screenMethod(ctx, "screen.helper_install", params)
	})
}

// screenVideoStatus is the computer/browser screen_video status through the module's Status port; nil when the
// screen-share module is absent or switched off. screen_input stays a core status (inputhelper.go).
func screenVideoStatus(ctx context.Context) *proto.ScreenVideo {
	st := screenport.StatusFor(nodeModules())
	if st == nil {
		return nil
	}
	return st.Video(ctx)
}

// phoneScreenStatus is the phone_screen status through the module's Status port, sharing the core Input preflight
// cache via screenport.InputHost.
func phoneScreenStatus(ctx context.Context) *proto.PhoneScreen {
	st := screenport.StatusFor(nodeModules())
	if st == nil {
		return nil
	}
	return st.Phone(ctx)
}
