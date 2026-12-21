package captures

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Host is what the Core READ plane of quick capture takes from the rest of the assistant: the route registration,
// the durable store (for the neutral Reader and the info-category projection), the user's language/zone for briefing
// lines, the track registry for their titles, category normalization and full-access admission.
//
// This is the historical read plane (#13502): GET /api/v1/assistant/captures and BriefLines stay in Core so that
// when the optional captures module (internal/modules/captures) is switched off or built out, existing
// assistant_captures rows remain readable with byte-for-byte the same redaction. The write/sort plane's wider Host
// lives in internal/captureshost and is implemented by the same root adapter.
type Host interface {
	platform.Routes

	// Store is the assistant's durable state; nil when it runs without a database (platform.Base's).
	Store() platform.Store
	// Logf writes to the assistant's log (platform.Base's).
	Logf(format string, args ...any)
	// Lang is the user's language (platform.Base's).
	Lang(ctx context.Context) i18n.Lang
	// Location is the user's time zone (platform.Base's).
	Location(ctx context.Context) *time.Location
	// Track is registered track slug; false for "" and for a slug no track has.
	Track(ctx context.Context, slug string) (Track, bool)
	// NormalCategories are cats as the manager keeps them: known ones only, each once, in order.
	NormalCategories(cats []string) (out []string, ok bool)
	// UserOnly is whether r came from a full-access client (the user's own devices); it answers 403 when not.
	UserOnly(w http.ResponseWriter, r *http.Request) bool
}

// Track is a registered track as the read plane reads it (only the briefing names its title).
type Track interface {
	Slug() string
	Title() string
}

// Component is the Core read plane on a Host. It is stateless: the root makes one on each use.
type Component struct {
	host Host
}

// New is the Core read plane on h.
func New(h Host) *Component { return &Component{host: h} }

// Device is re-exported for the root adapter's read-side signatures if needed.
type Device = assistantwire.Device
