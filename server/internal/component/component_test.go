package component_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/archguard/domainrules"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/component"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDomainRules(t *testing.T) { domainrules.Check(t) }

func TestBroadcastUsesDeclaredEvents(t *testing.T) {
	declaration := component.Declaration{ID: "reports", WSEvents: []string{"reports.changed"}}
	c, err := component.New("http://hub.example", "example-token", declaration, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	declaration.WSEvents[0] = "changed"
	if err := c.Broadcast("reports.changed", nil); !errors.Is(err, bus.ErrOffline) {
		t.Fatalf("declared event while offline: %v", err)
	}
	if err := c.Broadcast("changed", nil); err == nil || errors.Is(err, bus.ErrOffline) {
		t.Fatalf("undeclared event: %v", err)
	}
}

func TestComponentRunReturnsErrSuperseded(t *testing.T) {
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
			return map[string]any{"name": "comp", "role": bus.RoleComponent, "bus_epoch": 1}, nil
		}
		done := make(chan error, 1)
		go func() { done <- p.Serve(ctx, conn) }()
		select {
		case <-helloed:
			_ = ws.Close(bus.CloseReplaced, bus.FormatReplacedReason(2, 1, "other-comp", false))
		case <-ctx.Done():
		}
		<-done
	}))
	defer srv.Close()

	c, err := component.New(srv.URL, "jb_comp_test", component.Declaration{ID: "reports"}, http.NotFoundHandler(), component.WithLogf(func(string, ...any) {}))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Run(ctx); !errors.Is(err, bus.ErrSuperseded) {
		t.Fatalf("component.Run = %v, want bus.ErrSuperseded", err)
	}
}
