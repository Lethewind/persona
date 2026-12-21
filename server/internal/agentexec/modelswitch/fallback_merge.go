package modelswitch

import "github.com/nwverse/persona/server/internal/proto"

type FallbackScanView = fallbackScanView
type FallbackScanMeta = fallbackScanMeta
type QuickMetaView = quickMetaView

// FallbackScanView is the background incremental scan's projection the
// refusal-fallback merge decision reads.
type fallbackScanView struct {
	Pending bool
	Off     int64
	Meta    FallbackScanMeta
}

// FallbackScanMeta is the scan metadata relevant to the merge.
type fallbackScanMeta struct {
	ModelFallback *proto.ModelRefusal
	FallbackModel string
	TurnError     string
	TurnErrorCode string
}

// QuickMetaView is the quick-tail snapshot the merge writes into. The leaf
// returns the mutations; the root applies them to its quickMeta record.
type quickMetaView struct {
	Size          int64
	ModelFallback *proto.ModelRefusal
	Model         string
	TurnErrText   string
	TurnErrCode   string
	TurnErrKind   string
	Rewound       []string
}

// MergeFallback decides the quick-meta mutations from an incremental background
// scan. It returns a fresh QuickMetaView with the merged fields and whether the
// scan should be applied at all. When apply is false the caller leaves the tail
// evidence untouched (pending scan or scan offset beyond the tail size).
func MergeFallback(q QuickMetaView, sc FallbackScanView) (out QuickMetaView, apply bool) {
	out = q
	if sc.Pending || sc.Off > q.Size {
		return out, false
	}
	out.ModelFallback = nil
	if r := sc.Meta.ModelFallback; r != nil {
		copyRef := *r
		out.ModelFallback = &copyRef
		out.Model = sc.Meta.FallbackModel
	}
	if q.TurnErrText != "" {
		keepUpstream := q.TurnErrCode == proto.TurnErrorUpstreamUnavailable
		out.TurnErrCode = ""
		if q.TurnErrText == sc.Meta.TurnError {
			if sc.Meta.TurnErrorCode == proto.TurnErrorModelFallbackUnavailable || len(q.Rewound) == 0 {
				out.TurnErrCode = sc.Meta.TurnErrorCode
			}
		}
		if out.TurnErrCode == "" && keepUpstream {
			out.TurnErrCode = proto.TurnErrorUpstreamUnavailable
		}
		if out.TurnErrCode == proto.TurnErrorModelFallbackUnavailable {
			out.TurnErrKind = proto.TurnErrorUser
		}
	}
	return out, true
}
