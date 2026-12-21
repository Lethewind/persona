package dispatchwait

import (
	"context"
	"fmt"
)

// RouterReader routes one condition kind to the trusted adapter that reads it. The hub assembly registers its
// PR/CI/deploy/batch/background-task readers here; the package never imports those sources itself. A kind without
// a registered reader is an observation fault (not a condition failure): Register stays open and Recover retries.
type RouterReader struct {
	readers map[string]Reader
}

// NewRouterReader builds an empty router.
func NewRouterReader() *RouterReader {
	return &RouterReader{readers: map[string]Reader{}}
}

// Register binds a reader for one whitelisted condition kind. It returns the router for chaining. Registering a
// second reader for the same kind replaces it only when the hub explicitly rebinds.
func (r *RouterReader) Register(kind string, reader Reader) *RouterReader {
	if r.readers == nil {
		r.readers = map[string]Reader{}
	}
	r.readers[kind] = reader
	return r
}

// Read implements Reader.
func (r *RouterReader) Read(ctx context.Context, cond Condition, cursor string) (Observation, error) {
	reader, ok := r.readers[cond.Kind]
	if !ok || reader == nil {
		return Observation{}, fmt.Errorf("%w: no trusted reader bound for condition kind %q", ErrObservationUnavailable, cond.Kind)
	}
	return reader.Read(ctx, cond, cursor)
}

// ErrObservationUnavailable marks a missing or failing trusted source. Callers keep the wait open and record the
// fault; it must never be treated as a satisfied or failed condition.
var ErrObservationUnavailable = fmt.Errorf("dispatchwait: observation source unavailable")
