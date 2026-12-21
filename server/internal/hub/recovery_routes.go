package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	recoveryops "github.com/nwverse/persona/server/internal/operations/recovery"
)

type recoveryService = httpauth.RecoveryService

// recoveryRoutes are hub installation administration, not manager business
// APIs. There is deliberately no create, restore, drill, download or key route:
// a running hub cannot quiesce the whole installation, and no reauth boundary
// authorizes exporting a bundle's private keys.
func (h *Hub) recoveryRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/hub/recovery", func(w http.ResponseWriter, r *http.Request) {
		who := principalOf(r.Context())
		httpauth.ServeRecoveryOverview(w, r, h.recoveryForRequest(), who.ID, who.Role == roleFull, h.logf)
	})
	api.HandleFunc("POST /api/v1/hub/recovery/bundles/{id}/inspect", func(w http.ResponseWriter, r *http.Request) {
		who := principalOf(r.Context())
		httpauth.ServeRecoveryBundleCheck(w, r, "inspect", h.recoveryForRequest().Inspect, who.ID, who.Role == roleFull, h.logf)
	})
	api.HandleFunc("POST /api/v1/hub/recovery/bundles/{id}/verify", func(w http.ResponseWriter, r *http.Request) {
		who := principalOf(r.Context())
		httpauth.ServeRecoveryBundleCheck(w, r, "verify", h.recoveryForRequest().Verify, who.ID, who.Role == roleFull, h.logf)
	})
}

func (h *Hub) recoveryForRequest() recoveryService {
	if h.recovery != nil {
		return h.recovery
	}
	return recoveryops.NewService(h.cfg.dir)
}
