package node

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

type runtimeNavigation struct {
	node     *Node
	read     func(any) (json.RawMessage, error)
	serial   int
	gen      uint64
	scopeKey string
	validate func() error
}

func (r runtimeNavigation) nav() runtimeextras.RuntimeNavigation {
	return runtimeextras.NewRuntimeNavigation(
		r.read, r.validate,
		func(sid string, items []proto.Item, allow func() bool) []proto.Item {
			return r.node.echoes.tagIfOwned(cmp.Or(r.scopeKey, sid), r.serial, r.gen, echoInRuntime, items, allow)
		},
		func(sid string, items []proto.Item, allow func() bool) {
			r.node.toolViews.attachWithUsesOwnedIf(cmp.Or(r.scopeKey, sid), r.serial, r.gen, items, false, nil, allow)
		},
		func(sid string, items []proto.Item, allow func() bool) {
			r.node.ttft.annotateOwnedIf(cmp.Or(r.scopeKey, sid), r.serial, r.gen, items, false, allow)
		},
		func(items []proto.Item) { markTextLang(items) },
	)
}

func (r runtimeNavigation) InputPreviews(ctx context.Context, p proto.InputPreviewRequest) (proto.InputPreviews, error) {
	return r.nav().InputPreviews(ctx, p)
}

func (r runtimeNavigation) ItemsWindow(ctx context.Context, p proto.ItemsWindowRequest) (proto.ItemsWindow, error) {
	return r.nav().ItemsWindow(ctx, p)
}
