package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livecalls"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The calls going on now's side of the root package (#7891, internal/assistant/livecalls): the component on each use,
// whose routes service.go's New binds, the type of the Service's calls, the Host with the apps' live_calls message,
// and the root's name for what urgentcall_wire.go calls.

// liveCalls keeps its name and its type as the Service's field (service.go): the calls going on now on the owner's
// devices.
type liveCalls = livecalls.Calls

// liveCallsOf is the Service's calls going on now (internal/assistant/livecalls). Their one state is the Service's
// calls, which New is handed, so each use makes them on the Service, a Service a test builds as a literal too.
func (s *Service) liveCallsOf() *livecalls.Component {
	s.calls.SetD3Admit(func() bool { return !s.writerLease.D3Closed() })
	return livecalls.New(livecallsHost{s, s, s}, &s.calls)
}

// reviewCallLive registers or removes review meeting call c after the device it is on reported state
// (urgentcall_wire.go).
func (s *Service) reviewCallLive(ctx context.Context, c db.UrgentCall, state string, device wireids.DeviceID, now time.Time) {
	s.liveCallsOf().ReviewCallLive(ctx, c, state, device, now)
}

// livecallsHost is the calls' Host: the Service it forwards to, held in a field (platform_host.go says why).
type livecallsHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ livecalls.Host = livecallsHost{}

// BroadcastLiveCalls sends through s, not h.s: hub's TestBroadcastTypes reads the root's sends by that receiver.
func (h livecallsHost) BroadcastLiveCalls(ctx context.Context, end ...assistantwire.LiveCallID) {
	s := h.s
	s.broadcastEvent(ctx, assistantwire.LiveCallsChanged{Type: assistantwire.LiveCallsMessageTypeLiveCalls, End: end})
}
