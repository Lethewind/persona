// Package machineresources serves read-only machine resource and task-aware placement recommendation routes. The
// snapshots and recommendations are the assistant's, behind Host; this package decides transport and space redaction.
//
//persona:layer application
package machineresources

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/placement"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// The roles the hub names on a relayed request (assistantwire.RoleHeader) whose answer leaves out space sessions.
const (
	roleExtension      = "extension"
	roleScoped         = "scoped"
	placementBodyLimit = 16 << 10
)

// Host is the single read port the routes need from the assistant, as wire values only.
type Host interface {
	// MachineResources reads the projection named by query. A nil Recommendation preserves the original resource
	// response; a non-nil Recommendation performs no plan, start or feed write.
	MachineResources(ctx context.Context, query assistantwire.MachineResourcesQuery) (assistantwire.MachineResourcesResult, error)
}

func excludeSpaceSessions(r *http.Request) bool {
	role := r.Header.Get(assistantwire.RoleHeader)
	return role == roleExtension || role == roleScoped
}

// RegisterRoutes serves machine-resources and placement/recommend under machines.read. Neither route calls /feed or
// performs a write. Extension and scoped tokens retain the admission_procs redaction from BuildScopedRecommendations.
func RegisterRoutes(handle func(string, http.HandlerFunc), host Host) {
	handle("GET /api/v1/assistant/machine-resources", func(w http.ResponseWriter, r *http.Request) {
		forDispatch := r.URL.Query().Get("for_dispatch") == "1"
		result, err := host.MachineResources(r.Context(), assistantwire.MachineResourcesQuery{ExcludeSpaces: excludeSpaceSessions(r), ForDispatch: forDispatch})
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		if forDispatch {
			response := result.DispatchResources
			if response.Machines == nil {
				response.Machines = []assistantwire.MachineResourceSummary{}
			}
			if response.Recommendations == nil {
				response.Recommendations = []assistantwire.MachinePlacementRecommendation{}
			}
			apierr.WriteJSON(w, response)
			return
		}
		response := result.Resources
		// Clients read both lists as arrays: a host's nil list still answers [], never null.
		if response.Machines == nil {
			response.Machines = []assistantwire.MachineResourceSummary{}
		}
		if response.Recommendations == nil {
			response.Recommendations = []assistantwire.MachinePlacementRecommendation{}
		}
		apierr.WriteJSON(w, response)
	})
	handle(assistantwire.RouteMachineCapabilities, func(w http.ResponseWriter, r *http.Request) {
		result, err := host.MachineResources(r.Context(), assistantwire.MachineResourcesQuery{
			ExcludeSpaces: excludeSpaceSessions(r),
			Capabilities:  true,
		})
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		response := result.Capabilities
		if response.Machines == nil {
			response.Machines = []assistantwire.MachineCapabilityEntry{}
		}
		apierr.WriteJSON(w, response)
	})
	handle("POST /api/v1/assistant/placement/recommend", func(w http.ResponseWriter, r *http.Request) {
		var req assistantwire.PlacementRecommendRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, placementBodyLimit))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		req, err := placement.NormalizePlacementRecommendRequest(req)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		result, err := host.MachineResources(r.Context(), assistantwire.MachineResourcesQuery{ExcludeSpaces: excludeSpaceSessions(r), Recommendation: &req})
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		response := result.Recommendation
		if response.Recommendations == nil {
			response.Recommendations = []assistantwire.MachinePlacementRecommendation{}
		}
		apierr.WriteJSON(w, response)
	})
}
