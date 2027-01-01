package proc

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/proto"
)

// A refresh replaces the lists: one handed out before it stays as it was, and a reader never sees two rounds mixed.
func TestToolListsSurviveRefresh(t *testing.T) {
	var round atomic.Int32 // the refresh under way, which every listed tool carries in its description
	c := newPipeConn(t, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		kind := map[string]string{serve.MTools: "read", serve.MActions: "send"}[method]
		switch {
		case method == serve.MStatus:
			return connector.Status{State: connector.StateOK}, nil
		case kind == "":
			return map[string]any{}, nil
		}
		var list []proto.Tool
		for i := range 5 {
			list = append(list, proto.Tool{Name: fmt.Sprintf("example_%s_%d", kind, i), Description: fmt.Sprint(round.Load())})
		}
		return serve.ToolsResult{Tools: list}, nil
	})
	c.cfg.Manifest.Capabilities = append(c.cfg.Manifest.Capabilities, connector.CapActions)
	c.refresh(t.Context())

	stop := make(chan struct{})
	var wg sync.WaitGroup
	walk := func(check func() bool) {
		wg.Go(func() {
			for check() {
				select {
				case <-stop:
					return
				default:
				}
			}
		})
	}
	// Each list has a reader that takes no other lock, which would hide a missing one from the race detector.
	for _, list := range []func() []proto.Tool{c.Tools, c.Actions} {
		walk(func() bool {
			got := list()
			if len(got) != 5 || slices.ContainsFunc(got, func(tl proto.Tool) bool { return tl.Description != got[0].Description }) {
				t.Errorf("a mixed list: %v", got)
				return false
			}
			return true
		})
	}
	for i := range int32(30) {
		tools, actions := c.Tools(), c.Actions()
		wantTools, wantActions := slices.Clone(tools), slices.Clone(actions)
		round.Store(i + 1)
		c.refresh(t.Context())
		same := func(a, b proto.Tool) bool { return a.Name == b.Name && a.Description == b.Description }
		if !slices.EqualFunc(tools, wantTools, same) || !slices.EqualFunc(actions, wantActions, same) {
			t.Error("a refresh changed a list handed out before it")
		}
		if got := c.Tools()[0]; got.Name != "example_read_0" || got.Description != fmt.Sprint(i+1) {
			t.Errorf("round %d lists %s of round %s", i+1, got.Name, got.Description)
		}
	}
	close(stop)
	wg.Wait()
	c.mu.Lock()
	c.status.State = connector.StateError
	c.mu.Unlock()
	if len(c.Tools()) != 5 || len(c.Actions()) != 5 {
		t.Error("the lists are kept whatever the status")
	}
}
