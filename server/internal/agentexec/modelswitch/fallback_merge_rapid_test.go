package modelswitch_test

import (
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidMergeFallbackApplyGate pins the scan-vs-tail admission gate as a
// state invariant: a pending scan or an offset beyond the tail size never
// applies, and the view is returned untouched in that case.
func TestRapidMergeFallbackApplyGate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		size := rapid.Int64Range(0, 1<<20).Draw(rt, "size")
		off := rapid.Int64Range(0, 1<<21).Draw(rt, "off")
		pending := rapid.Bool().Draw(rt, "pending")
		q := modelswitch.QuickMetaView{Size: size}
		sc := modelswitch.FallbackScanView{Pending: pending, Off: off}
		out, apply := modelswitch.MergeFallback(q, sc)
		if pending || off > size {
			if apply {
				t.Fatalf("scan pending=%v off=%d size=%d must not apply", pending, off, size)
			}
			if !reflect.DeepEqual(out, q) {
				t.Fatalf("rejected scan mutated the view: %+v vs %+v", out, q)
			}
			return
		}
		if !apply {
			t.Fatalf("admissible scan (pending=false off=%d size=%d) must apply", off, size)
		}
	})
}

// TestRapidMergeFallbackRefusalProjection is a differential test: the core
// merge is compared against an independent oracle written straight from the
// rule's specification, over randomized prior tail state and scan metadata.
// It also checks the model-refusal copy is detached (mutating the scan's
// pointer after the merge cannot reach the returned view).
func TestRapidMergeFallbackRefusalProjection(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		size := rapid.Int64Range(1, 1<<20).Draw(rt, "size")
		off := rapid.Int64Range(0, size).Draw(rt, "off")

		turnText := rapid.SampledFrom([]string{"", "rate limited", "model unavailable", "upstream pool exhausted"}).Draw(rt, "turnText")
		prevCode := rapid.SampledFrom([]string{"", proto.TurnErrorUpstreamUnavailable, proto.TurnErrorModelFallbackUnavailable}).Draw(rt, "prevCode")
		rewound := rapid.IntRange(0, 3).Draw(rt, "rewound")
		rewoundList := make([]string, rewound)
		for i := range rewoundList {
			rewoundList[i] = rapid.String().Draw(rt, "rewound")
		}
		q := modelswitch.QuickMetaView{
			Size:        size,
			TurnErrText: turnText,
			TurnErrCode: prevCode,
			Rewound:     rewoundList,
		}

		sameText := rapid.Bool().Draw(rt, "sameText")
		scanText := turnText
		if !sameText {
			scanText = rapid.SampledFrom([]string{"", "different error", "timeout"}).Draw(rt, "scanText")
		}
		scanCode := rapid.SampledFrom([]string{"", proto.TurnErrorModelFallbackUnavailable, proto.TurnErrorUpstreamUnavailable}).Draw(rt, "scanCode")
		withRefusal := rapid.Bool().Draw(rt, "withRefusal")
		fallbackModel := rapid.SampledFrom([]string{"", "claude-sonnet-5-5", "gpt-6"}).Draw(rt, "fallbackModel")
		var refusal *proto.ModelRefusal
		if withRefusal {
			refusal = &proto.ModelRefusal{FallbackModel: fallbackModel, OriginalModel: "claude-opus-5-5"}
		}
		sc := modelswitch.FallbackScanView{
			Off: off,
			Meta: modelswitch.FallbackScanMeta{
				ModelFallback: refusal,
				FallbackModel: fallbackModel,
				TurnError:     scanText,
				TurnErrorCode: scanCode,
			},
		}

		out, apply := modelswitch.MergeFallback(q, sc)
		if !apply {
			t.Fatal("admissible input unexpectedly rejected")
		}

		// Independent oracle for the refusal projection.
		var wantRefusal *proto.ModelRefusal
		wantModel := ""
		if refusal != nil {
			copyRef := *refusal
			wantRefusal = &copyRef
			wantModel = fallbackModel
		}
		if !reflect.DeepEqual(out.ModelFallback, wantRefusal) || out.Model != wantModel {
			t.Fatalf("refusal projection mismatch: %+v model=%q want %+v model=%q", out.ModelFallback, out.Model, wantRefusal, wantModel)
		}

		// Independent oracle for the turn-error code/kind projection. When the
		// prior tail had no turn error text the whole projection block is
		// skipped and the prior code/kind survive untouched.
		wantCode := prevCode
		wantKind := q.TurnErrKind
		if turnText != "" {
			wantCode = ""
			wantKind = ""
			keepUpstream := prevCode == proto.TurnErrorUpstreamUnavailable
			if turnText == scanText {
				if scanCode == proto.TurnErrorModelFallbackUnavailable || len(rewoundList) == 0 {
					wantCode = scanCode
				}
			}
			if wantCode == "" && keepUpstream {
				wantCode = proto.TurnErrorUpstreamUnavailable
			}
			if wantCode == proto.TurnErrorModelFallbackUnavailable {
				wantKind = proto.TurnErrorUser
			}
		}
		if out.TurnErrCode != wantCode || out.TurnErrKind != wantKind {
			t.Fatalf("turn error projection = code %q kind %q, want code %q kind %q", out.TurnErrCode, out.TurnErrKind, wantCode, wantKind)
		}
		if out.Size != size {
			t.Fatalf("size mutated: %d", out.Size)
		}

		// Detachment: mutating the scan's refusal after the merge must not leak.
		if refusal != nil && out.ModelFallback != nil {
			refusal.FallbackModel = "mutated"
			if out.ModelFallback.FallbackModel == "mutated" {
				t.Fatal("merged refusal aliases the scan pointer")
			}
		}
	})
}

// TestMergeFallbackOffsetBoundary pins the exact off<=size admission boundary
// deterministically so a one-line predicate mutation is caught on every run.
func TestMergeFallbackOffsetBoundary(t *testing.T) {
	q := modelswitch.QuickMetaView{Size: 100}
	for _, tc := range []struct {
		name string
		off  int64
		want bool
	}{
		{"offset at tail size applies", 100, true},
		{"offset one past tail rejects", 101, false},
		{"offset zero applies", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, apply := modelswitch.MergeFallback(q, modelswitch.FallbackScanView{Off: tc.off})
			if apply != tc.want {
				t.Fatalf("off=%d apply=%v, want %v", tc.off, apply, tc.want)
			}
		})
	}
}

// TestRapidMergeFallbackDeterministic checks equal inputs yield equal outputs.
func TestRapidMergeFallbackDeterministic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		q := modelswitch.QuickMetaView{
			Size:        rapid.Int64Range(0, 1000).Draw(rt, "size"),
			TurnErrText: rapid.String().Draw(rt, "text"),
		}
		sc := modelswitch.FallbackScanView{Off: q.Size}
		a, okA := modelswitch.MergeFallback(q, sc)
		b, okB := modelswitch.MergeFallback(q, sc)
		if okA != okB || !reflect.DeepEqual(a, b) {
			t.Fatalf("nondeterministic merge: %+v/%v vs %+v/%v", a, okA, b, okB)
		}
	})
}
