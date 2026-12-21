package captures

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host is what the module asks of the Core: structurally identical to internal/captureshost.Host (the composition
// root's closure passes a captureshost.Host where this Host is expected; internal/modules/all checks the alignment).
type Host interface {
	Logf(format string, args ...any)
	Background(ctx context.Context) context.Context
	Handle(pattern string, fn http.HandlerFunc)
	Lang(ctx context.Context) i18n.Lang
	Location(ctx context.Context) *time.Location
	Call(ctx context.Context, device, method string, params, out any) error
	Device(ctx context.Context, id string) (assistantwire.Device, bool)
	UserOnly(w http.ResponseWriter, r *http.Request) bool

	CaptureStore() captureswire.Store
	Categories() CategoryStore
	Models() ModelPort

	OwnMachine(ctx context.Context) string
	SpaceTracks(ctx context.Context) []string
	SpaceTrack(ctx context.Context, slug string) (Track, bool)
	Track(ctx context.Context, slug string) (Track, bool)
	NormalCategories(cats []string) (out []string, ok bool)
	TrackInboxNode(machine string) bool
	PushCaptureSorted(ctx context.Context, n assistantwire.Notification)
}

// JSONModel is a model that answers in JSON, as the capture.sort use's client does.
type JSONModel = interface {
	JSON(ctx context.Context, system, user string, out any) error
}

// ModelPort is the narrow model surface the sort engine uses.
type ModelPort = interface {
	ResolveModel(ctx context.Context, purpose string) (assistantwire.ModelBinding, error)
	ModelUsable(ctx context.Context, b assistantwire.ModelBinding) bool
	PurposeModel(purpose string) JSONModel
}

// CategoryStore keeps the information categories the sort engine tags and reads.
type CategoryStore = interface {
	InfoCategories(ctx context.Context, kind string, refs []string) (map[string][]captureswire.Category, error)
	AddInfoCategories(ctx context.Context, kind, ref string, cats []string, by, model string) error
}

// Track is a registered track as the module reads it (the same shape as captureshost.Track).
type Track = interface {
	Slug() string
	Title() string
	Description() string
	DefaultCategories() []string
	CaptureTarget() bool
	Dir() string
}
