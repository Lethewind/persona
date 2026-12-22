package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/setuproutestest"
)

// The shared HTTP benchmark needs only the discard writer on Windows. Its
// byte-counting variant is defined alongside the Unix session benchmarks.
type discardResponse = discardWriter

func TestFocusLoopback(t *testing.T) {
	setuproutestest.CheckPrivateLoopback(t, roleFull, func(request func(context.Context, string, json.RawMessage) (any, error)) http.Handler {
		return sessionRoutesAs(sessionTestHub(t, request))
	})
}
