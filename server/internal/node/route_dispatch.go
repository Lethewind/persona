package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// errCodexMultipleOwners is returned by codexOwner when more than one ready app-server of the same Codex home
// has a thread loaded and the caller did not specify a manager-leased route (#12604).
var errCodexMultipleOwners = errors.New("仅查看：多个 app-server 声称运行这个会话，不能确定发送目标") // i18n-ignore

// codeRouteUnavailable is returned when a manager-leased route is no longer live/loaded on this node (#12604).
const codeRouteUnavailable = "route_unavailable"

type sessionRouteKey struct{}

func withSessionRoute(ctx context.Context, route proto.SessionRouteRef) context.Context {
	return context.WithValue(ctx, sessionRouteKey{}, route)
}

func sessionRouteFrom(ctx context.Context) (proto.SessionRouteRef, bool) {
	route, ok := ctx.Value(sessionRouteKey{}).(proto.SessionRouteRef)
	return route, ok && route.Valid()
}

func routeUnavailable(route proto.SessionRouteRef) error {
	return refusal(codeRouteUnavailable, fmt.Sprintf("leased route %s:%s is unavailable", route.Kind, route.ID), nil)
}

func (n *Node) onRouteFenceEvent(event string, params json.RawMessage) bool {
	if event != nodeproto.EventRouteFence {
		return false
	}
	var p struct {
		SessionID string                  `json:"session_id"`
		Route     *proto.SessionRouteRef  `json:"route"`
		Epoch     proto.SessionRouteEpoch `json:"route_epoch"`
	}
	if json.Unmarshal(params, &p) != nil || p.SessionID == "" || p.Epoch == "" {
		return true
	}
	var route proto.SessionRouteRef
	if p.Route != nil && p.Route.Valid() {
		route = *p.Route
	}
	n.execution().Routes().Advance(n.resolveAlias(p.SessionID), route, p.Epoch)
	return true
}

type admissionKey struct{}

func admissionFrom(ctx context.Context) sessionexec.Admission {
	a, _ := ctx.Value(admissionKey{}).(sessionexec.Admission)
	return a
}

func codexOwnerRefusal(err error, fallback string) error {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re
	}
	return refusal("codex_read_only", firstNonEmpty(err.Error(), fallback), nil)
}

// parseRouteParam extracts an optional manager-supplied `route` from RPC params.
func parseRouteParam(params json.RawMessage) (proto.SessionRouteRef, bool) {
	r, present, valid := runtimeextras.ParseRouteParamStrict(params)
	return r, present && valid
}

func parseRouteParamStrict(params json.RawMessage) (proto.SessionRouteRef, bool, bool) {
	return runtimeextras.ParseRouteParamStrict(params)
}

func remoteRouteID(c *codexRemote) proto.SessionRouteID {
	if c == nil {
		return ""
	}
	if c.spec.ID != "" {
		return proto.SessionRouteID(c.spec.ID)
	}
	return proto.SessionRouteID(c.spec.Endpoint)
}

// codexOwnerCtx returns the app-server owning session id, honoring a manager-leased app_server route in ctx (#12604).
// Without an explicit app_server route in ctx, it keeps codexOwner's existing local rules unchanged.
func (n *Node) codexOwnerCtx(ctx context.Context, id string) (*codexRemote, remoteThread, error) {
	route, ok := sessionRouteFrom(ctx)
	if !ok || route.Kind != proto.SessionRouteAppServer {
		return n.codexOwner(id)
	}
	return n.codexOwnerByRoute(id, route)
}

func (n *Node) codexOwnerByRoute(id string, route proto.SessionRouteRef) (*codexRemote, remoteThread, error) {
	if n.codexBlocked(id) {
		return nil, remoteThread{}, errors.New("会话 ID 与另一来源重复，不能判断操作目标")
	}
	if n.codices == nil {
		return nil, remoteThread{}, routeUnavailable(route)
	}
	src, known := n.codexSource(id)
	threadID := src.thread
	home := src.home
	if !known {
		threadID = n.runtimeCodexThreadOf(id)
		if threadID == "" {
			return nil, remoteThread{}, routeUnavailable(route)
		}
	}

	n.codices.mu.Lock()
	var remotes []*codexRemote
	for _, c := range n.codices.remotes {
		remotes = append(remotes, c)
	}
	n.codices.mu.Unlock()

	for _, c := range remotes {
		if remoteRouteID(c) != route.ID {
			continue
		}
		if home != "" && c.spec.Home != home {
			continue
		}
		c.mu.Lock()
		t, has := c.threads[threadID]
		ready := c.ready
		c.mu.Unlock()
		if ready && has && !t.provisional {
			return c, t, nil
		}
	}
	return nil, remoteThread{}, routeUnavailable(route)
}

// runtimeCodexThreadOf returns the Codex thread UUID named by a connected runtime session id, if any.
func (n *Node) runtimeCodexThreadOf(id string) string {
	if n.runtimes == nil || id == "" {
		return ""
	}
	n.runtimes.mu.Lock()
	conns := make([]*runtimeConn, 0, len(n.runtimes.conns))
	for _, h := range n.runtimes.conns {
		if h.superseded {
			continue
		}
		conns = append(conns, h)
	}
	n.runtimes.mu.Unlock()
	for _, h := range conns {
		h.mu.Lock()
		thread := h.codexThreads[id]
		h.mu.Unlock()
		if thread != "" {
			return thread
		}
	}
	return ""
}

// codexSessionIDForRoute maps a session ID (which may be a runtime session ID sharing a Codex thread) to the
// Codex public session ID on the leased app-server route, falling back to id if already a Codex ID or unavailable.
func (n *Node) codexSessionIDForRoute(id string, route proto.SessionRouteRef) string {
	if _, known := n.codexSource(id); known {
		return id
	}
	c, t, err := n.codexOwnerByRoute(id, route)
	if err != nil {
		return id
	}
	if t.publicID != "" {
		return t.publicID
	}
	if pub := n.registerCodex(c.spec.Home, t.id, t.path); pub != "" {
		return pub
	}
	return id
}

// The pane on a dialog answer is a constraint, never authority to type. A host
// scan can omit a slow pane, so confirm a missing binding once before refusing.
func (n *Node) confirmCodexPane(ctx context.Context, id, pane string, expected proto.SessionRouteRef) bool {
	// Runtime membership can coexist with a local pane. AllowsTerminal
	// already rejects a lease that selects the runtime instead.
	if _, live := n.agent(id); !live {
		h, ref, err := n.paneHost(pane)
		_, known := n.codexSource(id)
		if !known || err != nil || ref.Kind != host.Herdr && ref.Kind != host.HerdrCore || n.refreshHostForPaneStrict(ctx, h, pane) != nil {
			return false
		}
	}
	return !n.codexBlocked(id) && n.codexTerminalControlRoute("session.keys", id) == expected
}

// codexTerminalControlRoute selects the live Codex pane on this session's own row.
// The caller has already checked the lease epoch. An app-server lease can carry chat,
// but only this pane can take its screen's keys or close its terminal.
func (n *Node) codexTerminalControlRoute(method, id string) proto.SessionRouteRef {
	if method != "session.keys" && method != "session.close" && method != nodeproto.MethodSessionClear {
		return proto.SessionRouteRef{}
	}
	a, ok := n.agent(id)
	if !ok || a.Agent != "codex" || a.PaneID == "" || a.AgentStatus == proto.StatusOffline || n.isAssistantSession(id) {
		return proto.SessionRouteRef{}
	}
	h, _, err := n.paneHost(a.PaneID)
	if err != nil || !drivesScreen(h) {
		return proto.SessionRouteRef{}
	}
	if method == "session.close" {
		if _, ok := h.(host.Organizer); !ok {
			return proto.SessionRouteRef{}
		}
	}
	return terminalAgentRoute(a).Ref()
}

// codexLoadedSummary aggregates status and core metadata across ready app-server instances holding id's thread
// when multiple instances claim it, so a manager with session_route_leases_v1 gets accurate row metadata while
// older managers still see ReadOnlyReason = errCodexMultipleOwners.
func (n *Node) codexLoadedSummary(id string) (remoteThread, bool) {
	if n.codices == nil {
		return remoteThread{}, false
	}
	src, known := n.codexSource(id)
	if !known {
		return remoteThread{}, false
	}
	n.codices.mu.Lock()
	var remotes []*codexRemote
	for _, c := range n.codices.remotes {
		if c.spec.Home == src.home {
			remotes = append(remotes, c)
		}
	}
	n.codices.mu.Unlock()

	var best remoteThread
	found := false
	statusRank := func(st string) int {
		switch st {
		case proto.StatusWorking:
			return 3
		case proto.StatusBlocked:
			return 2
		case proto.StatusDone, proto.StatusIdle:
			return 1
		default:
			return 0
		}
	}
	for _, c := range remotes {
		c.mu.Lock()
		t, ok := c.threads[src.thread]
		ready := c.ready
		c.mu.Unlock()
		if !ready || !ok || t.provisional {
			continue
		}
		if !found {
			best, found = t, true
			continue
		}
		if statusRank(t.status) > statusRank(best.status) {
			best.status = t.status
		}
		if (t.status == proto.StatusWorking || t.status == proto.StatusBlocked) && t.externalTurn {
			best.externalTurn = true
		}
		if best.title == "" {
			best.title = t.title
		}
		if best.cwd == "" {
			best.cwd = t.cwd
		}
		if best.model == "" {
			best.model = t.model
		}
		if best.parent == "" {
			best.parent = t.parent
		}
	}
	return best, found
}

// runtimeForRoute finds the specific connected runtime matching a manager-leased runtime route (#12604).
func (n *Node) runtimeForRoute(route proto.SessionRouteRef) (*runtimeConn, string, bool) {
	h, sid, _, ok := n.runtimeForRouteGen(route)
	return h, sid, ok
}

func (n *Node) runtimeForRouteGen(route proto.SessionRouteRef) (*runtimeConn, string, uint64, bool) {
	if n.runtimes == nil || route.Kind != proto.SessionRouteRuntime {
		return nil, "", 0, false
	}
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	var best *runtimeConn
	var bestSID string
	var bestGen uint64
	for _, h := range n.runtimes.conns {
		if h.superseded {
			continue
		}
		h.mu.Lock()
		if !h.ready {
			h.mu.Unlock()
			continue
		}
		rtID, gen := h.hello.Runtime, h.profileGen
		for i := range h.sessions {
			s := &h.sessions[i]
			if s.SessionID != "" && runtimeRouteID(rtID, s.SessionID) == route.ID && s.Status != proto.StatusOffline {
				if best == nil || h.serial > best.serial {
					best, bestSID, bestGen = h, s.SessionID, gen
				}
				break
			}
		}
		h.mu.Unlock()
	}
	return best, bestSID, bestGen, best != nil
}

// paneForRoute resolves the exact live terminal pane named by a manager-leased terminal route (#12604).
func (n *Node) paneForRoute(id string, route proto.SessionRouteRef) (string, error) {
	if a, ok := n.agent(id); ok && a.PaneID != "" && a.AgentStatus != proto.StatusOffline && terminalRouteID(a.PaneID) == route.ID {
		return a.PaneID, nil
	}
	for _, a := range n.contestedPanesSnapshot()[id] {
		if a.PaneID != "" && a.AgentStatus != proto.StatusOffline && terminalRouteID(a.PaneID) == route.ID {
			return a.PaneID, nil
		}
	}
	return "", routeUnavailable(route)
}
