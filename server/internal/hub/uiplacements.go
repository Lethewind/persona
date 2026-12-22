package hub

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
)

func (h *Hub) uiPlacementsOwner() string {
	if h.cfg == nil {
		return assistantwire.AssistantID
	}
	return cmp.Or(h.cfg.UIPlacementsOwner, assistantwire.AssistantID)
}

// fixedManagerRole identifies Manager-only configuration at the component enrollment boundary.
func (cfg *Config) fixedManagerRole(id string) string {
	switch id {
	case cmp.Or(cfg.DevicesOwner, assistantwire.AssistantID):
		return "devices_owner"
	case cmp.Or(cfg.UIPlacementsOwner, assistantwire.AssistantID):
		return "ui_placements_owner"
	default:
		return ""
	}
}

func (h *Hub) publicUIPlacementOwner() assistantwire.UIPlacementOwnerRef {
	return assistantwire.UIPlacementOwnerRef{
		Kind: assistantwire.UIPlacementOwnerKindHubPublic, HubScope: h.hubID(),
		ManagerID: assistantwire.UIPlacementManagerID(h.uiPlacementsOwner()),
	}
}

// Read capabilities on the same live connection. The public owner need not be the default assistant.
func (h *Hub) placementManager(id string) (*busConn, []string) {
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	conn := h.bus.current[id]
	if conn == nil || conn.ident.Role != bus.RoleManager || !slices.Contains(conn.presence.Capabilities, assistantwire.CapabilityUIPlacementsV1) {
		return nil, nil
	}
	return conn, conn.presence.Capabilities
}

func (h *Hub) forwardUIPlacements(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !isFullCredential(principalOf(r.Context())) {
		writeErr(w, http.StatusForbidden, errors.New(http.StatusText(http.StatusForbidden)))
		return
	}
	id := h.uiPlacementsOwner()
	if target := r.PathValue("id"); target != "" {
		if !h.knownManager(r.Context(), target) {
			writeErrCode(w, http.StatusNotFound, "no_manager", errUnknownManager)
			return
		}
		id = target
	}
	if !assistantwire.ValidUIPlacementTimelineQuery(r.URL.Query()) {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, assistantwire.UIPlacementRejection{Code: assistantwire.UIPlacementRejectCodeInvalidOperation})
		return
	}
	c, capabilities := h.placementManager(id)
	if c == nil || (r.URL.Query().Has("view") && !slices.Contains(capabilities, assistantwire.CapabilityUIPlacementsEntryPresentationV1)) || (r.URL.Query().Has(assistantwire.UIPlacementTimelineQuery) && !slices.Contains(capabilities, assistantwire.CapabilityUIPlacementsTimelineV1)) {
		if h.busConnOf(id) == nil {
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		} else {
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeUIPlacementsUnavailable, errors.New(http.StatusText(http.StatusServiceUnavailable)))
		}
		return
	}
	// Keep the negotiated connection even when a Manager rolls back while a request is being read.
	h.forwardHTTP(w, withManagerHTTPConnection(r, managerHTTPConnection{conn: c}), id)
}

func isUIPlacementsRoute(pattern string) bool {
	return pattern == assistantwire.RouteUIPlacementsGet || pattern == assistantwire.RouteUIPlacementsPatch ||
		pattern == assistantwire.RoutePrivatePlacementsGet || pattern == assistantwire.RoutePrivatePlacementsPatch
}

// A public invalidation is only ever accepted from the same Manager that serves the public routes.
func (h *Hub) checkUIPlacementInvalidation(from string, raw []byte) error {
	var event assistantwire.UIPlacementChangedEvent
	if err := json.Unmarshal(raw, &event); err != nil {
		return err
	}
	owner := event.Owner
	if !owner.Kind.Valid() || owner.HubScope != h.hubID() || owner.ManagerID.String() != from ||
		(owner.Kind == assistantwire.UIPlacementOwnerKindHubPublic && owner != h.publicUIPlacementOwner()) {
		return fmt.Errorf("%s: %w", assistantwire.UIPlacementChangedType, errOtherManager)
	}
	if event.Revision == "" || len(event.Scopes) == 0 || slices.Contains(event.Scopes, "") {
		return errors.New("placement invalidation needs a revision and nonempty scopes")
	}
	return nil
}
