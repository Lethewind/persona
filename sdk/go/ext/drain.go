package ext

import (
	"context"
	"sync"

	"github.com/nwverse/persona/sdk/go/wire"
)

// DrainGate pauses admission of optional work while existing calls finish.
// The zero value admits work, including on older hosts without lifecycle support.
type DrainGate struct {
	mu      sync.Mutex
	enabled bool
	paused  bool
	active  int
}

// Enable records whether the host advertised drain support during initialization.
func (g *DrainGate) Enable(enabled bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.enabled = enabled
	if !enabled {
		g.paused = false
	}
}

// Begin admits one unit of work. On success, defer the returned release function.
func (g *DrainGate) Begin() (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.paused {
		return nil, false
	}
	g.active++
	return sync.OnceFunc(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.active--
	}), true
}

// Handler returns the callback for Program.Drain.
func (g *DrainGate) Handler() func(context.Context, wire.DrainParams) (wire.DrainResult, error) {
	return func(_ context.Context, req wire.DrainParams) (wire.DrainResult, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !g.enabled {
			return wire.DrainResult{}, UnknownMethod(wire.MethodDrain)
		}
		switch req.Action {
		case wire.DrainActionDrain:
			g.paused = true
		case wire.DrainActionResume:
			g.paused = false
		}
		return wire.DrainResult{Drained: g.paused && g.active == 0, SafeToCutover: g.active == 0, Resumed: req.Action == wire.DrainActionResume}, nil
	}
}
