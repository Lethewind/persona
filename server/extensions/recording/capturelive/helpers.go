package capturelive

import (
	"math"
	"net/http"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = encodeJSON(w, v)
}

func (st *recordingState) revision() int64 {
	// The projection revision advances on every accepted write: live lines,
	// topic/highlight/artifact revisions.
	return st.topicsRev + st.highRev + st.artifactsRev + int64(len(st.live))
}

func toSegmentWires(segs []liveSegment) []segmentWire {
	if segs == nil {
		return nil
	}
	out := make([]segmentWire, len(segs))
	for i, sg := range segs {
		out[i] = segmentWire{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source}
	}
	return out
}

func toLiveSegments(segs []segmentWire) []liveSegment {
	out := make([]liveSegment, len(segs))
	for i, sg := range segs {
		out[i] = liveSegment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source}
	}
	return out
}

// finiteTime reports a finite, non-negative recording timestamp.
func finiteTime(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}
