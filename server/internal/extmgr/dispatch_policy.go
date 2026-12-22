package extmgr

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

// dispatchProvider pins one signed, independently installed program. It is
// deliberately not a module alias and gains no built-in settings authority.
func (h *Manager) dispatchProvider(ctx context.Context) (Installation, bool) {
	const id = "dispatch-policy"
	if h == nil || !h.ready(ctx) || h.extensions == nil || h.extensions.reg == nil || ctx.Err() != nil {
		return Installation{}, false
	}
	p, epoch := h.extensions.reg.SnapshotExactWithSettingsEpoch(id)
	if epoch%2 != 0 || p == nil || p.Problem != "" || p.Full == nil || p.Full.ID != id || p.Full.Version != p.Record.Version || p.Record.ID != id || p.Record.StorageKey() != id || p.Record.InstalledAt.IsZero() || p.Record.Remote != nil || p.Record.BuiltinPredecessor || !p.Record.Enabled || !officialPackage(p.Record, h.signedMarketSpec(ctx)) {
		return Installation{}, false
	}
	slot := Installation{host: h, provider: p, epoch: epoch}
	slot.runtime = slot.currentRuntime()
	if slot.runtime == nil {
		return Installation{}, false
	}
	slot.generation = slot.runtime.proc.Generation()
	return slot, slot.activeRuntime() != nil
}

// DispatchPolicyAdvice accepts only the dispatch read contribution. Do not
// expose a general-purpose tool name or an Installation to the caller.
func (h *Manager) DispatchPolicyAdvice(ctx context.Context, args json.RawMessage) (proto.ToolResult, bool) {
	const tool = "dispatchpolicy_decide"
	slot, ok := h.dispatchProvider(ctx)
	if !ok || !h.extensionCallAllowed(ctx, true) {
		return proto.ToolResult{}, false
	}
	item, runtime := slot.readTool(tool)
	if runtime == nil || item.item.Agents {
		return proto.ToolResult{}, false
	}
	result := runtime.invokeMCPTool(ctx, asker{}, item, args, true)
	latest, ok := h.dispatchProvider(ctx)
	if !ok || ctx.Err() != nil || !slot.SamePackage(latest) || slot.epoch != latest.epoch || !slot.matchesRun(latest.runtime) || slot.activeRuntime() == nil {
		return proto.ToolResult{}, false
	}
	return result, true
}
