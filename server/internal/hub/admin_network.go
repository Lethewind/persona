package hub

import (
	"errors"
	"net/http"
	"net/netip"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// Network page + public/access edits moved to hub/httpauth/admin_handlers_network.go. The root keeps the exact route
// literals, the generic slice/CIDR helpers other root files use, and the machine-network diagnostic wrapper (which
// stays Hub-coupled through withMachine/callNode).

func nonNilSlice[T any](s []T) []T { return httpauth.NonNilSlice(s) }

func cidrStrings(cidrs []netip.Prefix) []string { return httpauth.CIDRStrings(cidrs) }

type networkField = httpauth.NetworkField

func editNetworkSection(o *jsonObject, section string, fields []networkField) error {
	return httpauth.EditNetworkSection(o, section, fields)
}

func (h *Hub) adminNetworkView(r *http.Request) map[string]any {
	return h.adminCore().NetworkView(r)
}

func (h *Hub) adminNetworkRoutes(mux *http.ServeMux) {
	a := h.adminCore()
	mux.HandleFunc("GET /api/v1/admin/network", a.HandleNetwork)
	mux.HandleFunc("PUT /api/v1/admin/network/access", a.HandleNetworkAccess)
	mux.HandleFunc("PUT /api/v1/admin/network/public", a.HandleNetworkPublic)
}

const machineNetworkTimeout = 15 * time.Second

// Full devices may request diagnostics. The node always receives empty probe parameters.
func (h *Hub) machineNetwork() http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		if principalOf(r.Context()).Role != roleFull {
			writeErr(w, http.StatusForbidden, errors.New("machine network diagnostics require a full device"))
			return
		}
		if out, ok := h.callNode(w, r, m, proto.MethodMachineNetwork, proto.MachineNetworkParams{}, machineNetworkTimeout, "", nil); ok {
			writeRawJSON(w, out)
		}
	})
}

func (h *Hub) machineNetworkRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/machines/{mid}/network", h.machineNetwork())
}
