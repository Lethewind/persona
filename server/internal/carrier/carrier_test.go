package carrier_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/carrier"
	"github.com/nwverse/persona/server/internal/depguard"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }

// Check the link graph, including dependencies the carrier and SDK import indirectly.
func TestIndependentDependencies(t *testing.T) {
	for _, dir := range []string{".", "../../cmd/persona-carrier", "../component"} {
		t.Run(dir, func(t *testing.T) {
			for _, dep := range depguard.Deps(t, dir, runtime.GOOS, runtime.GOARCH) {
				for _, forbidden := range []string{"internal/assistant", "internal/extmgr", "internal/ai"} {
					if depguard.Under(dep, forbidden) {
						t.Errorf("%s links %s", dir, dep)
					}
				}
			}
		})
	}
}

func TestCarrierRunReturnsErrSuperseded(t *testing.T) {
	t.Setenv(bus.EnvEpochMode, "enforce")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != bus.Path {
			http.NotFound(w, r)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(ctx, ws)
		p := rpc.New("h", conn)
		helloed := make(chan struct{}, 1)
		p.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
			select {
			case helloed <- struct{}{}:
			default:
			}
			return map[string]any{"name": "carrier", "role": bus.RoleManager, "bus_epoch": 1}, nil
		}
		done := make(chan error, 1)
		go func() { done <- p.Serve(ctx, conn) }()
		select {
		case <-helloed:
			_ = ws.Close(bus.CloseReplaced, bus.FormatReplacedReason(2, 1, "other-carrier", false))
		case <-ctx.Done():
		}
		<-done
	}))
	defer srv.Close()

	err := carrier.Run(ctx, carrier.Configure(srv.URL, "jb_carrier_test", "carrier-1").WithLogf(func(string, ...any) {}))
	if !errors.Is(err, bus.ErrSuperseded) {
		t.Fatalf("carrier.Run = %v, want bus.ErrSuperseded", err)
	}
}
