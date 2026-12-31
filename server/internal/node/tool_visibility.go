package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	mcpDiscoverFlightTimeout = 45 * time.Second
	mcpPrewarmTimeout        = 10 * time.Second
	mcpPrewarmMaxFlights     = 16
)

type mcpFlightKey = assistantwire.FlightKey[localext.Key]
type mcpDiscoverFlight = assistantwire.DiscoverFlight
type toolVisibilityCache = assistantwire.VisibilityCache[localext.Key, localext.Snapshots]

func init() {
	nodeRPC(assistantwire.NodeMCPVisibilityInvalidate, (*Node).invalidateToolVisibility)
}

func (n *Node) invalidateToolVisibility(_ context.Context, _ struct{}) (struct{}, error) {
	c := &n.toolVisibility
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.Epoch++
	localext.ClearLocked(c)
	return struct{}{}, nil
}

// visibilityStateLocked also notices transport resumes, when the same Node and runtimes remain in use.
func (n *Node) visibilityStateLocked() (epoch uint64, transport uint64, live bool) {
	c := &n.toolVisibility
	if n.peer == nil {
		return c.Epoch, c.Transport, false
	}
	transport, live = n.peer.TransportEpoch()
	if !live || transport != c.Transport {
		c.Epoch++
		c.Transport = transport
		localext.ClearLocked(c)
	}
	return c.Epoch, c.Transport, live
}

func (n *Node) visibilityEpochLocked() (uint64, bool) {
	epoch, _, live := n.visibilityStateLocked()
	return epoch, live
}

func (n *Node) normalizeMCPQuery(params assistantwire.MCPToolsQuery) assistantwire.MCPToolsQuery {
	if params.ToolSet == "" && params.SessionID != "" && n.assistantOrigin(params.SessionID.String()) == originAside {
		params.ToolSet = asideToolSet
	}
	params.ModelSourceKnown, params.ModelSourceRoutine = false, ""
	if routine, known := n.assistantRoutineAttestation(params.SessionID.String()); known {
		params.ModelSourceKnown, params.ModelSourceRoutine = true, routine
	}
	n.sessionFlags().RouterMCPAttestation(params.SessionID.String()).ApplyQuery(&params)
	return params
}

// assistantRoutineAttestation reads only node-owned start/process metadata. Discovery fields arriving from a runtime
// are deliberately overwritten above, so a model cannot turn a routine id into page authority.
func (n *Node) assistantRoutineAttestation(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	if n.state != nil {
		if st, ok := n.state.Get(id); ok && st.ModelSource().Role == "routine" && st.ModelSource().Routine != "" {
			return st.ModelSource().Routine, true
		}
	}
	idn, ok := n.Assistants().Local(id)
	if !ok {
		return "", false
	}
	if idn.ModelRoutine != "" {
		return idn.ModelRoutine, true
	}
	return "", false
}

func (n *Node) runMCPDiscoverFlight(ctx context.Context, peer *rpc.Peer, params assistantwire.MCPToolsQuery, key localext.Key, fkey mcpFlightKey, flight *mcpDiscoverFlight) {
	flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mcpDiscoverFlightTimeout)
	defer cancel()
	var res assistantwire.MCPToolsReply
	err := peer.Call(flightCtx, assistantwire.NodeMCPTools, params, &res)

	c := &n.toolVisibility
	c.Mu.Lock()
	retired := c.Flights[fkey] != flight
	if !retired {
		delete(c.Flights, fkey)
	}
	if err == nil {
		current, curTransport, curLive := n.visibilityStateLocked()
		if !curLive || fkey.Epoch != current || fkey.Transport != curTransport {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else if retired {
			// The revision-aware watcher won the race. Give earlier callers the accepted directory when
			// it covers their client variant, or let them retry without restoring the obsolete snapshot.
			var ok bool
			if res, ok = c.Snapshots.Get(key, curTransport, current, localext.NowTime(c)); !ok {
				err = i18n.Err("assistant-tool_visibility.unavailable")
			}
		} else if n.managerToolVisibility.Load() && (params.SessionID.String() != "" || params.VisibilityOnly) && res.Error == "" && res.ToolVisibility == nil {
			res = assistantwire.MCPToolsReply{}
			err = i18n.Err("assistant-tool_visibility.unavailable")
		} else {
			if params.SessionID.String() != "" && res.Error == "" {
				if c.Decisions == nil {
					c.Decisions = make(map[string]assistantwire.ToolVisibilityDecision)
				}
				c.Decisions[params.SessionID.String()] = localext.DiscoveryVisibility(res)
			}
			if localext.Cacheable(res) {
				c.Snapshots.Put(key, curTransport, current, res, localext.NowTime(c))
			}
		}
	}
	flight.Res = res
	flight.Err = err
	close(flight.Done)
	c.Mu.Unlock()
}

// prewarmMCPDiscovery starts a bounded, non-blocking tool-snapshot discovery for session so a cold cache miss
// overlaps with runtime process startup instead of counting against a runtime's MCP preload deadline.
func (n *Node) prewarmMCPDiscovery(session string, assistant bool, override ...assistantwire.MCPToolsQuery) {
	if n == nil || session == "" {
		return
	}
	if assistant {
		session = n.canonicalAssistantSession(session)
	}
	if isGuest, _, _, _, _ := n.guests(nil).Lookup(session, "", false); session == "" || isGuest {
		return
	}
	params := n.normalizeMCPQuery(localext.PrewarmQuery(session, assistant, override...))
	key, cacheable := localext.CacheKey(params)
	if !cacheable {
		return
	}
	c := &n.toolVisibility
	c.Mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.Mu.Unlock()
		return
	}
	if _, ok := c.Snapshots.Get(key, transport, epoch, localext.NowTime(c)); ok {
		c.Mu.Unlock()
		return
	}
	fkey := mcpFlightKey{Transport: transport, Epoch: epoch, Key: key}
	if c.Flights[fkey] != nil || len(c.Flights) >= mcpPrewarmMaxFlights {
		c.Mu.Unlock()
		return
	}
	c.Mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpPrewarmTimeout)
		defer cancel()
		_, _ = n.discoverMCP(ctx, params)
	}()
}

func (n *Node) discoverMCP(ctx context.Context, params assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
	params = n.normalizeMCPQuery(params)
	session := params.SessionID.String()
	key, cacheable := localext.CacheKey(params)

	c := &n.toolVisibility
	c.Mu.Lock()
	epoch, transport, live := n.visibilityStateLocked()
	if !live {
		c.Mu.Unlock()
		return assistantwire.MCPToolsReply{}, errors.New("Persona hub is not connected")
	}
	peer := n.peer
	if cacheable {
		if hit, ok := c.Snapshots.Get(key, transport, epoch, localext.NowTime(c)); ok {
			if session != "" && hit.Error == "" {
				if c.Decisions == nil {
					c.Decisions = make(map[string]assistantwire.ToolVisibilityDecision)
				}
				c.Decisions[session] = localext.DiscoveryVisibility(hit)
			}
			c.Mu.Unlock()
			return hit, nil
		}
		fkey := mcpFlightKey{Transport: transport, Epoch: epoch, Key: key}
		flight := c.Flights[fkey]
		if flight == nil {
			if err := ctx.Err(); err != nil {
				c.Mu.Unlock()
				return assistantwire.MCPToolsReply{}, err
			}
			flight = &mcpDiscoverFlight{Done: make(chan struct{})}
			if c.Flights == nil {
				c.Flights = make(map[mcpFlightKey]*mcpDiscoverFlight)
			}
			c.Flights[fkey] = flight
			go n.runMCPDiscoverFlight(ctx, peer, params, key, fkey, flight)
		}
		c.Mu.Unlock()
		select {
		case <-ctx.Done():
			return assistantwire.MCPToolsReply{}, ctx.Err()
		case <-flight.Done:
			if flight.Err != nil {
				return assistantwire.MCPToolsReply{}, flight.Err
			}
			return localext.Clone(flight.Res), nil
		}
	}
	c.Mu.Unlock()

	var res assistantwire.MCPToolsReply
	if err := peer.Call(ctx, assistantwire.NodeMCPTools, params, &res); err != nil {
		return res, err
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	current, curTransport, curLive := n.visibilityStateLocked()
	if !curLive || epoch != current || transport != curTransport {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	if n.managerToolVisibility.Load() && (session != "" || params.VisibilityOnly) && res.Error == "" && res.ToolVisibility == nil {
		return assistantwire.MCPToolsReply{}, i18n.Err("assistant-tool_visibility.unavailable")
	}
	if session != "" && res.Error == "" {
		if c.Decisions == nil {
			c.Decisions = make(map[string]assistantwire.ToolVisibilityDecision)
		}
		c.Decisions[session] = localext.DiscoveryVisibility(res)
	}
	if params.Revision != "" && session != "" && !res.Unchanged {
		c.Snapshots.Evict(session)
		if params.WithSOTASurface && params.SOTAClient != nil {
			for key := range c.Flights {
				if key.Key.CompactFor(session) {
					delete(c.Flights, key)
				}
			}
		}
		params.Revision = ""
		if watchKey, ok := localext.CacheKey(params); ok && localext.Cacheable(res) {
			c.Snapshots.Put(watchKey, curTransport, current, res, localext.NowTime(c))
		}
	}
	return res, nil
}

func (n *Node) localToolVisible(ctx context.Context, session, name string) bool {
	return n.localToolVisibleThrough(ctx, session, name, name)
}

func (n *Node) localToolVisibleThrough(ctx context.Context, session, name, authority string) bool {
	c := &n.toolVisibility
	c.Mu.Lock()
	_, live := n.visibilityEpochLocked()
	decision := c.Decisions[session]
	c.Mu.Unlock()
	if !live {
		return false
	}
	if decision.Mode == assistantwire.ToolVisibilityOpen {
		return true
	}
	// Recheck missing, restricted and fail-closed decisions. An empty session never borrows any cached decision.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := n.discoverMCP(ctx, assistantwire.MCPToolsQuery{
		SessionID: wireids.SessionID(session), VisibilityOnly: true,
	})
	return err == nil && res.Error == "" && localext.DiscoveryVisibility(res).AllowsAdapter(name, authority)
}

func toolVisibilityDenied() proto.ToolResult {
	return proto.TextResult(i18n.Err("assistant-tool_visibility.refused").Error(), true)
}
