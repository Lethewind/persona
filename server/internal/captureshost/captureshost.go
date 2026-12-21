// Package captureshost is the seam between the Core assistant and the optional quick-capture module
// (internal/modules/captures, tracking issue #35361 "make quick capture an optional built-in module with a Core read
// plane"): what the Core asks of the module (Layer) and what the module asks of the Core (Host), each in terms both
// sides name (the standard library, the contracts and the leaf libraries).
//
// The historical READ plane (GET /api/v1/assistant/captures, the category sensitivity projection and the briefing
// lines) stays in Core (internal/assistant/captures); the module owns the WRITE route, the sort/tag/file/push engine
// and its background loop. The composition root (internal/modules/all) provides the module in the init of
// captures.go, under the module's build constraint; without it nothing is provided and the Core serves only the read
// plane: GET and BriefLines keep working over existing assistant_captures rows, POST is absent and the sort loop does
// not start.
//
// The module is provided while the program initializes, before main runs, and only read afterwards.
//
//persona:layer application
package captureshost

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/capturetext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// ModuleID is the captures module's id (its module.json): the modules row switches it off by this name.
const ModuleID = "captures"

// RoundBatch is how many captures one sort round takes up; AttemptsMost is how often a capture is tried before it
// is left to the user. The module keeps the same bounds; the seam exports them so Core's integration tests assert
// the engine through the seam without reaching into the module package.
const (
	RoundBatch   = 8
	AttemptsMost = 5
)

// JSONModel is a model that answers in JSON, as the capture.sort use's client does.
type JSONModel = interface {
	JSON(ctx context.Context, system, user string, out any) error
}

// ModelPort is the narrow model surface the sort engine uses: resolve the capture.sort binding, decide whether it is
// usable and obtain its JSON client. The Core's *models.Component satisfies it without the module importing models.
type ModelPort = interface {
	ResolveModel(ctx context.Context, purpose string) (assistantwire.ModelBinding, error)
	ModelUsable(ctx context.Context, b assistantwire.ModelBinding) bool
	PurposeModel(purpose string) JSONModel
}

// CategoryStore keeps the information categories the sort engine tags and reads through the neutral capture contract
// (the Core adapts the manager's info-category store to these strongly typed rows).
type CategoryStore = interface {
	InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]captureswire.Category, error)
	AddInfoCategories(ctx context.Context, kind, ref string, cats []string, by, model string) error
}

// Track is a registered track as the capture module reads it. It is an alias to the structural shape both sides
// name, so the Core adapter and the module's own identical interface match across the seam.
type Track = interface {
	Slug() string
	Title() string
	Description() string
	// DefaultCategories are the information categories everything produced in the track carries at least.
	DefaultCategories() []string
	// CaptureTarget is whether the track's effective config takes captures.
	CaptureTarget() bool
	// Dir is the track's directory relative to the home, as on assistant.prepare.
	Dir() string
}

// Host is what the capture module asks of the Core: the routes, the store planes, the models, the tracks, the
// machines and the pushes, in the module's own words.
type Host interface {
	// Logf writes to the assistant's log.
	Logf(format string, args ...any)
	// Background marks ctx as background model work (the connection's slot cap), exactly as the Core's loop did.
	Background(ctx context.Context) context.Context
	// Handle registers an HTTP route on the Core mux (used by the layer's Routes as needed).
	Handle(pattern string, fn http.HandlerFunc)
	// Lang is the user's language; Location their time zone.
	Lang(ctx context.Context) i18n.Lang
	Location(ctx context.Context) *time.Location
	// Call is a device.call to one of the user's machines, its answer read into out.
	Call(ctx context.Context, device, method string, params, out any) error
	// Device is the user's machine by id; false when the hub has none.
	Device(ctx context.Context, id string) (assistantwire.Device, bool)
	// UserOnly answers 403 for a request from a non-full-access client.
	UserOnly(w http.ResponseWriter, r *http.Request) bool

	// CaptureStore is the neutral capture store (Reader+Writer); nil when the manager runs without a database.
	CaptureStore() captureswire.Store
	// Categories is the neutral info-category store; nil when the store keeps no categories.
	Categories() CategoryStore
	// Models are the assistant's models, of which capture.sort uses one.
	Models() ModelPort

	// OwnMachine is the assistant's computer as the settings name it; "" when none is set.
	OwnMachine(ctx context.Context) string
	// SpaceTracks are the slugs of the tracks with a directory of their own here, sorted.
	SpaceTracks(ctx context.Context) []string
	// SpaceTrack is a registered track slug when it has a directory of its own here and takes captures.
	SpaceTrack(ctx context.Context, slug string) (Track, bool)
	// Track is a registered track slug; false for "" and for a slug no track has.
	Track(ctx context.Context, slug string) (Track, bool)
	// NormalCategories keeps known categories only, each once, in order. ok is false when one was unknown.
	NormalCategories(cats []string) (out []string, ok bool)
	// TrackInboxNode reports whether machine's node writes into a track's inbox/.
	TrackInboxNode(machine string) bool
	// PushCaptureSorted pushes n to the owner under the card source of a capture sorted and filed.
	PushCaptureSorted(ctx context.Context, n assistantwire.Notification)
}

// Layer is what the Core asks of the capture module.
type Layer interface {
	// Routes registers the module's HTTP routes through handle (the POST write route).
	Routes(handle func(pattern string, fn http.HandlerFunc))
	// Loop runs the sort/tag/file loop until ctx ends, matching healthhost.Layer.ReminderLoop.
	Loop(ctx context.Context)
	// SortRound runs one sort round directly against st (the Core's integration tests drive the engine through the
	// seam exactly as the loop does); true when a whole batch was taken up and more may be waiting.
	SortRound(ctx context.Context, st captureswire.Store) bool
}

// Cats is the shared sensitivity projection re-exported so callers name it from the seam when convenient.
type Cats = capturetext.Cats

var port = moduleswitch.NewPort[func(Host) Layer]("captureshost")

// Provide provides the module under its id: new makes its layer for one manager's host (init only; twice panics).
func Provide(module string, new func(Host) Layer) { port.Provide(module, new) }

// InBuild says whether the captures module is in this build and s has it on.
func InBuild(s moduleswitch.Set) bool { return port.On(s) }

// Available says whether the seam has a provider in the default switch set (the composition root linked into the
// test binary or the binary). Tests use it to skip write-plane integration tests in trimmed builds.
func Available() bool { return port.On(moduleswitch.Set{}) }

// New is the module's layer for h; false when the module is not in this build or s switched it off, so it is absent
// exactly as one built out: the Core keeps its read plane and serves no write route or loop.
func New(s moduleswitch.Set, h Host) (Layer, bool) {
	newLayer, ok := port.Get(s)
	if !ok {
		return nil, false
	}
	return newLayer(h), true
}
