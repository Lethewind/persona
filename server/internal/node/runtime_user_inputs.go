package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/proto"
)

type runtimeUserInputsFlightKey struct {
	conn       *runtimeConn
	profileGen uint64
	leased     bool
	sessionID  string
	beforeSeq  int
	metaOnly   bool
	highlights bool
	pendingKey string
	starredKey string
}

type runtimeUserInputsFlightGroup struct {
	fg transcriptindex.FlightGroup[runtimeUserInputsFlightKey, proto.UserInputIndex]
}

func canonicalIDSetKey(ids []string) string { return transcriptindex.CanonicalIDSetKey(ids) }
func cloneUserInputIndex(in proto.UserInputIndex) proto.UserInputIndex {
	return transcriptindex.CloneUserInputIndex(in)
}
func (g *runtimeUserInputsFlightGroup) invalidate(sessionID string) {
	if g != nil && sessionID != "" {
		g.fg.Invalidate(func(k runtimeUserInputsFlightKey) bool { return k.sessionID == sessionID })
	}
}
func (g *runtimeUserInputsFlightGroup) invalidateConn(conn *runtimeConn) {
	if g != nil && conn != nil {
		g.fg.InvalidateCancel(func(k runtimeUserInputsFlightKey) bool { return k.conn == conn })
	}
}
func (g *runtimeUserInputsFlightGroup) do(ctx context.Context, key runtimeUserInputsFlightKey, fn func(context.Context) (proto.UserInputIndex, error)) (proto.UserInputIndex, error) {
	return g.fg.Do(ctx, key, 0, cloneUserInputIndex, fn)
}

func (n *Node) callRuntimeUserInputs(ctx context.Context, h *runtimeConn, label string, p runtimeCallParams) (proto.UserInputIndex, error) {
	if h.quarantined() {
		return proto.UserInputIndex{}, runtimeextras.ErrRuntimeQuarantined(label)
	}
	isDesktop := isAgyDesktopSessionID(p.SessionID)
	dctx := runtimeDispatchFrom(ctx)
	expectGen, err := n.runtimes.checkDispatchCtx(h, p.SessionID, isDesktop, dctx)
	if err != nil {
		return proto.UserInputIndex{}, err
	}
	curDctx := runtimeextras.RuntimeDispatchFrom(runtimeextras.PreserveRuntimeDispatchCtx(ctx, dctx, expectGen))
	echoKey := n.runtimeTrackKey(h, expectGen, p.SessionID)
	stillValid := func(c context.Context) error {
		if err := c.Err(); err != nil {
			return err
		}
		if h.quarantined() {
			return runtimeextras.ErrRuntimeQuarantined(label)
		}
		_, err := n.runtimes.checkDispatchCtx(h, p.SessionID, isDesktop, curDctx)
		return err
	}
	read := func(callCtx context.Context, req any) (json.RawMessage, error) {
		if err := stillValid(callCtx); err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(callCtx, runtimeCallTimeout)
		defer cancel()
		var out json.RawMessage
		err := h.peer.Call(cctx, "session.items", req, &out)
		if err != nil {
			if !isRPCError(err) {
				err = fmt.Errorf("%s: %w", label, err)
			}
			return nil, err
		}
		if err := stillValid(callCtx); err != nil {
			return nil, err
		}
		return out, nil
	}
	res, err := n.collectRuntimeUserInputsCoalesced(ctx, h, expectGen, curDctx.Leased(), p.SessionID, echoKey, p.BeforeSeq, p.MetaOnly, p.Highlights, p.PendingToolUseIDs, p.StarredItemIDs, read, stillValid)
	if verr := stillValid(ctx); verr != nil {
		return proto.UserInputIndex{}, verr
	}
	if err != nil && ctx.Err() == nil && errors.Is(err, context.Canceled) {
		return proto.UserInputIndex{}, n.runtimeAway(ctx, label)
	}
	return res, err
}

// Runtime sessions use their existing item paging, without requiring #2071 or a new runtime SDK method.
// Companions that support compact_events return the full nav-relevant event slice in 1 RPC; older
// runtimes ignore compact_events and fall back seamlessly on page 1 without an extra probe RPC.
// The server reduces a complete, coherent read to the input index. A partial scan never supplies a total.
func (n *Node) runtimeUserInputs(ctx context.Context, sid string, before int, metaOnly bool, read func(any) (json.RawMessage, error)) (proto.UserInputIndex, error) {
	return n.collectRuntimeUserInputsCoalesced(ctx, nil, 0, false, sid, sid, before, metaOnly, false, nil, nil, func(_ context.Context, req any) (json.RawMessage, error) {
		return read(req)
	}, nil)
}

func (n *Node) runtimeUserInputsWithHighlights(ctx context.Context, sid string, before int, metaOnly bool, pendingToolUseIDs, starredItemIDs []string, read func(any) (json.RawMessage, error)) (proto.UserInputIndex, error) {
	return n.collectRuntimeUserInputsCoalesced(ctx, nil, 0, false, sid, sid, before, metaOnly, true, pendingToolUseIDs, starredItemIDs, func(_ context.Context, req any) (json.RawMessage, error) {
		return read(req)
	}, nil)
}

func (n *Node) collectRuntimeUserInputsCoalesced(ctx context.Context, conn *runtimeConn, profileGen uint64, leased bool, sid, echoKey string, before int, metaOnly, highlights bool, pendingToolUseIDs, starredItemIDs []string, read func(context.Context, any) (json.RawMessage, error), validate func(context.Context) error) (proto.UserInputIndex, error) {
	serial := 0
	if conn != nil {
		serial = conn.serial
	}
	run := func(runCtx context.Context) (proto.UserInputIndex, error) {
		allow := func() bool { return validate == nil || validate(runCtx) == nil }
		out, err := n.collectRuntimeUserInputs(runCtx, serial, profileGen, sid, echoKey, before, metaOnly, highlights, pendingToolUseIDs, starredItemIDs, read, allow)
		if validate != nil {
			if verr := validate(runCtx); verr != nil {
				return proto.UserInputIndex{}, verr
			}
		}
		return out, err
	}
	if sid == "" {
		return run(ctx)
	}
	key := runtimeUserInputsFlightKey{
		conn:       conn,
		profileGen: profileGen,
		leased:     leased,
		sessionID:  sid,
		beforeSeq:  before,
		metaOnly:   metaOnly,
		highlights: highlights,
	}
	if highlights {
		key.pendingKey = canonicalIDSetKey(pendingToolUseIDs)
		key.starredKey = canonicalIDSetKey(starredItemIDs)
	}
	return n.runtimeUserInputsFlights.do(ctx, key, run)
}

func (n *Node) collectRuntimeUserInputs(ctx context.Context, serial int, gen uint64, sid, echoKey string, before int, metaOnly, highlights bool, pendingToolUseIDs, starredItemIDs []string, read func(context.Context, any) (json.RawMessage, error), allowMutate func() bool) (proto.UserInputIndex, error) {
	return transcriptindex.CollectRuntimeUserInputs(ctx, sid, before, metaOnly, highlights, pendingToolUseIDs, starredItemIDs, read,
		func(items []proto.Item) []proto.Item {
			if allowMutate != nil && !allowMutate() {
				return items
			}
			return n.echoes.tagReadOnlyOwned(echoKey, serial, gen, echoInRuntime, items)
		},
		func(items []proto.Item) []proto.Item {
			out, _ := n.echoedRuntimeItemsOwned(echoKey, serial, gen, items, allowMutate)
			return out
		},
	)
}
