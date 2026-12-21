package node

import (
	"encoding/json"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// toolViewTracker captures out-of-band ToolViews from mcp.call / cli.call results BEFORE
// returning sanitized tool outputs to model runtimes (Super Rule 2), then correlates and
// attaches them onto KindToolResult transcript items on outbound page/push paths.
type toolViewTracker struct {
	inner runtimeextras.ToolViewTracker
}

type pendingToolView struct {
	tool      string
	connector string
}

func (t *toolViewTracker) purgeConn(serial int, minGen uint64) {
	if t != nil {
		t.inner.PurgeConn(serial, minGen)
	}
}

func (t *toolViewTracker) record(sessionID, toolName string, views []wire.View) {
	if t != nil {
		t.inner.RecordOwned(sessionID, 0, 0, toolName, views)
	}
}

func (t *toolViewTracker) stripResult(sessionID, toolName string, res *proto.ToolResult) {
	t.stripResultOwned(sessionID, 0, 0, toolName, res, nil)
}

func (t *toolViewTracker) stripResultIf(sessionID, toolName string, res *proto.ToolResult, allow func() bool) {
	t.stripResultOwned(sessionID, 0, 0, toolName, res, allow)
}

func (t *toolViewTracker) stripResultOwned(sessionID string, serial int, gen uint64, toolName string, res *proto.ToolResult, allow func() bool) {
	if t != nil {
		t.inner.StripResultOwned(sessionID, serial, gen, toolName, res, allow)
	} else if res != nil {
		res.ToolViews = nil
	}
}

func (t *toolViewTracker) stripRaw(sessionID, toolName string, raw json.RawMessage) json.RawMessage {
	return t.stripRawOwned(sessionID, 0, 0, toolName, raw)
}

func (t *toolViewTracker) stripRawOwned(sessionID string, serial int, gen uint64, toolName string, raw json.RawMessage) json.RawMessage {
	if t == nil {
		return runtimeextras.StripToolViewsRaw(raw, nil)
	}
	return t.inner.StripRawOwned(sessionID, serial, gen, toolName, raw)
}

func (t *toolViewTracker) attach(sessionID string, items []proto.Item, allowBind bool, f *transcript.File) bool {
	return t != nil && t.inner.Attach(sessionID, items, allowBind, f)
}

func (t *toolViewTracker) attachWithUses(sessionID string, items []proto.Item, allowBind bool, extraUses map[string]proto.Item) bool {
	return t.attachWithUsesIf(sessionID, items, allowBind, extraUses, nil)
}

func (t *toolViewTracker) attachWithUsesIf(sessionID string, items []proto.Item, allowBind bool, extraUses map[string]proto.Item, allow func() bool) bool {
	return t.attachWithUsesOwnedIf(sessionID, 0, 0, items, allowBind, extraUses, allow)
}
func (t *toolViewTracker) attachWithUsesOwnedIf(sessionID string, serial int, gen uint64, items []proto.Item, allowBind bool, extraUses map[string]proto.Item, allow func() bool) bool {
	return t != nil && t.inner.AttachWithUsesLazyOwnedIf(sessionID, serial, gen, items, allowBind, func() map[string]proto.Item { return extraUses }, allow)
}
func (t *toolViewTracker) attachWithUsesLazy(sessionID string, items []proto.Item, allowBind bool, extraUsesFn func() map[string]proto.Item) bool {
	return t != nil && t.inner.AttachWithUsesLazyIf(sessionID, items, allowBind, extraUsesFn, nil)
}
func (t *toolViewTracker) hasSession(id string) bool { return t != nil && t.inner.HasSession(id) }
func (t *toolViewTracker) hasSessionExact(id string) bool {
	return t != nil && t.inner.HasSessionExact(id)
}
func (t *toolViewTracker) mayAttachRawOwned(sessionID string, serial int, gen uint64, raw json.RawMessage, allowBind bool) bool {
	return t != nil && t.inner.MayAttachRawOwned(sessionID, serial, gen, raw, allowBind)
}
func (t *toolViewTracker) attachRaw(sessionID string, raw json.RawMessage, field string, allowBind bool) json.RawMessage {
	return t.attachRawOwnedChecked(sessionID, 0, 0, raw, field, allowBind, nil)
}
func (t *toolViewTracker) attachRawOwnedChecked(sessionID string, serial int, gen uint64, raw json.RawMessage, field string, allowBind bool, allow func() bool) json.RawMessage {
	if t == nil {
		return raw
	}
	return t.inner.AttachRawOwnedChecked(sessionID, serial, gen, raw, field, allowBind, allow)
}
func (t *toolViewTracker) attachItemRaw(sessionID string, raw json.RawMessage) json.RawMessage {
	return t.attachItemRawOwnedChecked(sessionID, 0, 0, raw, nil)
}
func (t *toolViewTracker) attachItemRawOwnedChecked(sessionID string, serial int, gen uint64, raw json.RawMessage, allow func() bool) json.RawMessage {
	if t == nil {
		return raw
	}
	return t.inner.AttachItemRawOwnedChecked(sessionID, serial, gen, raw, allow)
}

func pendingMatchesUse(p pendingToolView, use proto.Item) bool {
	return runtimeextras.PendingToolViewMatchesUse(p.tool, p.connector, use)
}
