package hub

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// First-run setup code now lives in hub/httpauth/admin_setupcode.go. The root keeps the Hub method names the tests
// and startup use; the code book is owned by the component.

const setupCodeLifetime = httpauth.SetupCodeLifetime

// setupCode is the retained root record type for the adminState field (the live book itself moved to the component).
type setupCode struct {
	hash    string
	expires time.Time
}

func (h *Hub) newSetupCode() (string, time.Time) {
	return h.adminCore().NewSetupCode()
}

func (h *Hub) useSetupCode(code string) bool { return h.adminCore().UseSetupCode(code) }

func (h *Hub) setupCodeLive() bool { return h.adminCore().SetupCodeLive() }

func (h *Hub) setupCodeRequired(r *http.Request) bool { return h.adminCore().SetupCodeRequired(r) }

func (h *Hub) logSetupCode(code string, expires time.Time) {
	h.adminCore().LogSetupCode(code, expires)
}

func (h *Hub) adminStartup(ctx context.Context) {
	store, ok := h.adminDB()
	if !ok {
		return
	}
	h.adminCore().Startup(ctx, store)
}

// setupCodeRoute keeps the exact route literal in the root package for the route ownership guard; the handler is
// the component's.
func (h *Hub) setupCodeRoute(open *http.ServeMux) {
	open.HandleFunc("POST /api/v1/admin/setup-code", h.adminCore().HandleSetupCode)
}
