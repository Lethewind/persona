package rpc

import (
	"context"
	"strconv"
)

// A request or event may optionally carry a positive monotonic manager writer epoch in the
// envelope's "epoch" field, placed after trace/lineage_id and before params so:
//   - epoch == 0 leaves wire lines byte-for-byte identical to N-1 frames;
//   - epoch > 0 causes older peers to skip canonicalEnvelope and ignore the unknown field in encoding/json.

const (
	epochMid       = `","epoch":`
	paramsAfterNum = `,"params":`
)

type epochKey struct{}
type callerEpochKey struct{}

// WithEpoch attaches an explicit outbound writer epoch (>0) to ctx, overriding Peer.CallEpoch.
// Passing epoch <= 0 clears any explicit epoch on ctx.
func WithEpoch(ctx context.Context, epoch int64) context.Context {
	if epoch <= 0 {
		epoch = 0
	}
	if epoch == epochOf(ctx) {
		return ctx
	}
	return context.WithValue(ctx, epochKey{}, epoch)
}

func epochOf(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	n, _ := ctx.Value(epochKey{}).(int64)
	if n <= 0 {
		return 0
	}
	return n
}

// CallerEpoch returns the positive writer epoch carried by the incoming request or event
// when the receiving peer enabled Peer.AcceptEpoch; 0 otherwise.
func CallerEpoch(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	n, _ := ctx.Value(callerEpochKey{}).(int64)
	if n <= 0 {
		return 0
	}
	return n
}

func (p *Peer) outboundEpoch(ctx context.Context) int64 {
	if e := epochOf(ctx); e > 0 {
		return e
	}
	if p != nil && p.CallEpoch != nil {
		if e := p.CallEpoch(); e > 0 {
			return e
		}
	}
	return 0
}

func (p *Peer) withCallerEpoch(ctx context.Context, m message) context.Context {
	if !p.AcceptEpoch || m.Epoch <= 0 {
		return ctx
	}
	return context.WithValue(ctx, callerEpochKey{}, m.Epoch)
}

// envelopeFieldWithEpoch formats optional trace, lineage_id, and epoch headers between
// method/event and params. When all three are zero it returns eventMid unchanged.
func envelopeFieldWithEpoch(trace string, lineage LineageID, epoch int64) string {
	if epoch <= 0 {
		return envelopeField(trace, lineage)
	}
	var out string
	if trace != "" {
		out += traceMid + trace
	}
	if lineage != "" {
		out += lineageMid + string(lineage)
	}
	return out + epochMid + strconv.FormatInt(epoch, 10) + paramsAfterNum
}
