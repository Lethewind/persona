package nodecmd

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/stoploss"
)

func TestBindStopLossWithFenceStandaloneAndContextDispatch(t *testing.T) {
	var methods node.Methods
	fence := stoploss.NewFence()
	cancelCalls := 0
	BindStopLossWithFence(&methods, fence, func(_ context.Context, snap proto.StopLossSnapshot) int {
		cancelCalls++
		return len(snap.Directives)
	})

	params, _ := json.Marshal(proto.StopLossSyncParams{
		Snapshot: proto.StopLossSnapshot{
			Revision: 7,
			Directives: []proto.StopLossDirective{
				{ID: "sl-1", Scope: proto.StopLossScopeMachine, Target: "m1", Action: proto.StopLossActionCancel, State: proto.StopLossStateActive, Revision: 7},
			},
		},
	})

	// Standalone fallback updates fence and invokes onCancel.
	rawRes, err, ok := methods.Dispatch(context.Background(), nodeproto.MethodStopLossSync, params)
	if !ok || err != nil {
		t.Fatalf("standalone dispatch: ok=%v err=%v", ok, err)
	}
	res, ok := rawRes.(proto.StopLossSyncResult)
	if !ok || res.AppliedRevision != 7 || res.Interrupted != 1 || cancelCalls != 1 {
		t.Fatalf("standalone result = %+v cancelCalls=%d", rawRes, cancelCalls)
	}

	// Context-bound handler takes precedence when attached by active Node.
	ctx := stoploss.WithSync(context.Background(), func(_ context.Context, p proto.StopLossSyncParams) (proto.StopLossSyncResult, error) {
		return proto.StopLossSyncResult{AppliedRevision: p.Snapshot.Revision + 100, Interrupted: 3}, nil
	})
	rawRes, err, ok = methods.Dispatch(ctx, nodeproto.MethodStopLossSync, params)
	if !ok || err != nil {
		t.Fatalf("context dispatch: ok=%v err=%v", ok, err)
	}
	res = rawRes.(proto.StopLossSyncResult)
	if res.AppliedRevision != 107 || res.Interrupted != 3 {
		t.Fatalf("context dispatch result = %+v", res)
	}
}
