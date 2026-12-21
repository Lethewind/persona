package node

import "github.com/nwverse/persona/server/internal/agentexec/modelswitch"

// mergeModelFallback uses the existing incremental scan: a session-scoped fallback can be far before the quick
// tail, including on the first read after a node restart. A pending scan leaves the tail's evidence alone.
func (n *Node) mergeModelFallback(path string, m *quickMeta) {
	sc := n.backgroundScan(path)
	if sc == nil {
		return
	}
	sc.mu.Lock()
	defer sc.mu.Unlock()
	var fallbackModel string
	if r := sc.meta.ModelFallback; r != nil {
		fallbackModel = r.FallbackModel
	}
	view, apply := modelswitch.MergeFallback(modelswitch.QuickMetaView{
		Size:          m.size,
		ModelFallback: m.modelFallback,
		Model:         m.model,
		TurnErrText:   m.turnErr.text,
		TurnErrCode:   m.turnErr.code,
		TurnErrKind:   m.turnErr.kind,
		Rewound:       m.rewound,
	}, modelswitch.FallbackScanView{
		Pending: sc.pending,
		Off:     sc.off,
		Meta: modelswitch.FallbackScanMeta{
			ModelFallback: sc.meta.ModelFallback,
			FallbackModel: fallbackModel,
			TurnError:     sc.meta.TurnError,
			TurnErrorCode: sc.meta.TurnErrorCode,
		},
	})
	if !apply {
		return
	}
	m.modelFallback = view.ModelFallback
	m.model = view.Model
	if m.turnErr.text != "" {
		m.turnErr.code = view.TurnErrCode
		m.turnErr.kind = view.TurnErrKind
	}
}
