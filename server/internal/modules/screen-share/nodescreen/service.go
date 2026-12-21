package nodescreen

// The per-node screen-share service: the RFB login registry, the Persona Screen video helper orchestration and the
// Phone Screen sessions. The node core builds it through the screenport.MediaFactory from its screenport.Host; this
// package never imports the node root, so the module stays removable from the build. The shared helper-process
// mechanics live in node/nodekit and the core-owned Persona Input lifecycle is reached through screenport.InputHost.

import (
	"context"
	"net"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/screenport"
	"github.com/nwverse/persona/server/internal/proto"
)

// inputHost is the node core's Persona Input helper surface. Production is the injected screenport host; white-box
// tests swap it for a fake. A variable so the package's tests need no global port mutation.
var inputHost = screenport.GetInputHost

// startFunc starts the live-screen video helper for one stream and joins it to the mux/session.
type startFunc func(ctx context.Context, id, pair string, keepAwake, link, x264 bool, done func()) (linked bool, err error)

// Service is the screen-share module's per-node Media. Its zero value is usable in tests; production builds it with
// New.
type Service struct {
	host       screenport.Host // production host; nil for literal test services
	logf       func(string, ...any)
	streams    screenport.StreamHost // test override; production resolves host.Streams lazily (the mux is built after New)
	awakeWatch func() func()
	session    func(pair string) screenport.Session

	screens     *screenLogins
	screenStart startFunc // nil off macOS (or a test that does not wire the helper)
	phones      *phoneScreens
}

// streamHost returns the injected mux, or the production host's lazily resolved one.
func (s *Service) streamHost() screenport.StreamHost {
	if s.streams != nil {
		return s.streams
	}
	if s.host != nil {
		return s.host.Streams()
	}
	return nil
}

// New builds the service from the node core host. On macOS it wires the Screen helper starter and the Phone Screen
// cluster and schedules the leftover restore; on Windows it wires the stream helper starter
// (screenhelper_stream.go); elsewhere those stay nil, so Dial and Phone answer the same unavailable errors the
// node core used to return off a Mac.
func New(host screenport.Host) *Service {
	logf := func(string, ...any) {}
	if host != nil && host.Logf() != nil {
		logf = host.Logf()
	}
	s := &Service{
		host:       host,
		logf:       logf,
		screens:    newScreenLogins(),
		awakeWatch: func() func() { return func() {} },
	}
	if host != nil {
		s.session = host.Session
		s.awakeWatch = host.AwakeWatch
	}
	if runtime.GOOS == "darwin" {
		s.screenStart = s.startScreen
		s.phones = &phoneScreens{logf: s.logf, signed: s.screens.signedIn, attach: s.screens.attach}
		go s.phones.restoreLeftovers(context.Background())
	} else if streamHelperSupported() {
		s.screenStart = s.startStreamHelper
	}
	return s
}

// Observe follows the pair's RFB login on the wrapped connection.
func (s *Service) Observe(pair string, c net.Conn) net.Conn {
	return s.screens.observe(pair, c)
}

// SignedIn reports the pair's signed-in state for the core's Persona Input session gate.
func (s *Service) SignedIn(pair string) bool { return s.screens.signedIn(pair) }

// EndAll withdraws every in-flight screen job when the hub switches screen-share off at run time: all live video
// streams and the Phone Screen session. The gated Dial/Phone ports are nil afterwards, so the node reaches this
// directly on the service it built once. Safe with no sessions and repeated.
func (s *Service) EndAll() {
	if s.screens != nil {
		s.screens.endAll()
	}
	if s.phones != nil {
		s.phones.endAll()
	}
}

// VideoStatus is the machine-wide screen_video status behind screenport.Status.
func (s *Service) VideoStatus(ctx context.Context) *proto.ScreenVideo { return screenVideoStatus(ctx) }

// PhoneStatus is the machine-wide phone_screen status behind screenport.Status.
func (s *Service) PhoneStatus(ctx context.Context) *proto.PhoneScreen { return phoneScreenStatus(ctx) }

// statusProvider is the screenport.Status implementation; it is machine-wide and holds no per-node state.
type statusProvider struct{}

// Status returns the module's machine-wide status provider.
func Status() screenport.Status { return statusProvider{} }

func (statusProvider) Video(ctx context.Context) *proto.ScreenVideo { return screenVideoStatus(ctx) }
func (statusProvider) Phone(ctx context.Context) *proto.PhoneScreen { return phoneScreenStatus(ctx) }
