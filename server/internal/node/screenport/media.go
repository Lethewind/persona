package screenport

// Strong-typed seams for the screen-share module's live-video, RFB login observation, pixel-scroll input and Phone
// Screen cluster. The node core owns the stream mux, the awake hold, the screen session registry and the Persona Input
// helper lifecycle; the optional module (internal/modules/screen-share/nodescreen) owns the Screen helper orchestration
// and the Phone Screen sessions. Nothing here degrades to map[string]any: the wire types stay proto/rpc and the
// callbacks use the standard stream and context types.

import (
	"context"
	"encoding/json"
	"io"
	"net"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// InputSink receives decoded RFB pixel-scroll records from the module's parser: the node core's Persona Input session
// implements it. Methods are exported because the sink crosses the port package.
type InputSink interface {
	// Hello the phone can scroll by pixels: start the helper, or ask for its permission once.
	Hello()
	// Scroll hands a record to the helper as it came; false when it can't take it (the stream falls back to notches).
	Scroll(raw []byte) bool
	// Close ends the record stream and releases the helper slot.
	Close()
}

// InputWrap wraps a paired 5900 connection with the pixel-scroll record parser. The module provides the constructor.
type InputWrap func(c net.Conn, sink InputSink) net.Conn

// StreamHost is the subset of the node's streams.Mux the media service drives.
type StreamHost interface {
	Open(id string) error
	Start(id string, c io.ReadWriteCloser)
	Abort(id string, why error)
}

// InputHost is the node core's Persona Input helper surface the Phone Screen session needs.
type InputHost interface {
	// Helper resolves the Input helper to run and its installed-version stamp.
	Helper(ctx context.Context, logf func(string, ...any)) (path, stamp string)
	// PreflightRaw returns the helper's whole --preflight output (cached by the core).
	PreflightRaw(ctx context.Context, helper string) string
	// ForgetPermission drops the cached answer after the helper reports it may not act.
	ForgetPermission()
}

// Host is the node-core environment a per-node Media service needs.
type Host interface {
	// Logf is the node's logger.
	Logf() func(string, ...any)
	// Streams is the node's stream multiplexer.
	Streams() StreamHost
	// AwakeWatch takes an awake hold for one stream and returns its release.
	AwakeWatch() func()
	// Session is the pair's live screen session (the Links registry), nil when none or the module is off.
	Session(pair string) Session
}

// Media is the screen-share module's per-node service behind screen.dial, screen.phone, the 5900 login observer and
// the permission ask.
type Media interface {
	// Dial answers screen.dial: start the live-screen video helper for a signed-in pair.
	Dial(ctx context.Context, params json.RawMessage) (any, error)
	// Phone answers screen.phone: the virtual display and its window requests.
	Phone(ctx context.Context, params json.RawMessage) (any, error)
	// Observe wraps a 5900 relay connection to follow its RFB login for pair.
	Observe(pair string, c net.Conn) net.Conn
	// SignedIn reports whether the pair's observed RFB stream is open and Screen Sharing accepted its login.
	SignedIn(pair string) bool
	// AskPermission asks macOS for the helper's Screen Recording grant once the pair signs in.
	AskPermission(pair string, done func())
	// EndAll stops every active video stream and Phone Screen session and releases their helpers, virtual displays and
	// moved windows. The node calls it on a run-time switch-off, after which the gated Dial/Phone ports are unreachable,
	// so in-flight work must be withdrawn directly rather than through a stop RPC. Safe with no sessions and repeated.
	EndAll()
}

// HelperInstaller is an optional capability of a Media service: install the release's helper for this
// computer (screen.helper_install). Kept separate from Media so a build or test double that only serves the
// live screen does not have to provide it.
type HelperInstaller interface {
	InstallHelper(ctx context.Context, params json.RawMessage) (any, error)
}

// Status is the machine-wide screen status the computer/browser statuses read, without a Node receiver.
type Status interface {
	Video(ctx context.Context) *proto.ScreenVideo
	Phone(ctx context.Context) *proto.PhoneScreen
}

// MediaFactory builds a per-node Media service from the node core host.
type MediaFactory func(host Host) Media

var (
	mediaPort      = moduleswitch.NewPort[MediaFactory]("node/screenport/media")
	statusPort     = moduleswitch.NewPort[Status]("node/screenport/status")
	inputWrapPort  = moduleswitch.NewPort[InputWrap]("node/screenport/inputwrap")
	inputHostValue InputHost
)

// ProvideMedia sets the module's per-node media factory.
func ProvideMedia(module string, f MediaFactory) { mediaPort.Provide(module, f) }

// NewMedia builds the module's Media for host, nil when this build has no screen-share module. The run-time switch is
// checked separately by MediaOn.
func NewMedia(host Host) Media {
	f, ok := mediaPort.Get(moduleswitch.Set{})
	if !ok {
		return nil
	}
	return f(host)
}

// MediaOn reports whether the media service is provided and s has the module on.
func MediaOn(s moduleswitch.Set) bool { return mediaPort.On(s) }

// ProvideStatus sets the module's machine-wide screen status provider.
func ProvideStatus(module string, st Status) { statusPort.Provide(module, st) }

// StatusFor returns the status provider for s, nil when the module is absent or switched off.
func StatusFor(s moduleswitch.Set) Status {
	st, _ := statusPort.Get(s)
	return st
}

// ProvideInputWrap sets the module's RFB pixel-scroll wrapper constructor.
func ProvideInputWrap(module string, w InputWrap) { inputWrapPort.Provide(module, w) }

// InputWrapFor returns the wrapper constructor for s, nil when the module is absent or switched off.
func InputWrapFor(s moduleswitch.Set) InputWrap {
	w, _ := inputWrapPort.Get(s)
	return w
}

// EndAll stops every Media session; a nil service (a tag-cut build) is a no-op.
func EndAll(m Media) {
	if m != nil {
		m.EndAll()
	}
}

// SetInputHost injects the node core's Persona Input helper surface used by the module's Phone Screen. Called once by
// the node root init; nil is ignored so a wiring gap never replaces the safe default.
func SetInputHost(h InputHost) {
	if h != nil {
		inputHostValue = h
	}
}

// GetInputHost returns the node core's input helper surface, or a safe no-op when none is wired (trimmed/test builds).
func GetInputHost() InputHost {
	if inputHostValue != nil {
		return inputHostValue
	}
	return nopInputHost{}
}

type nopInputHost struct{}

func (nopInputHost) Helper(context.Context, func(string, ...any)) (string, string) { return "", "" }
func (nopInputHost) PreflightRaw(context.Context, string) string                   { return "" }
func (nopInputHost) ForgetPermission()                                             {}
