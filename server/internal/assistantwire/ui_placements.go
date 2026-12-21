package assistantwire

const (
	// CapabilityUIPlacementsV1 is a live Manager read/write capability. The Hub publishes it for the public owner.
	CapabilityUIPlacementsV1    = "ui_placements_v1"
	UIPlacementsPath            = "/api/v1/navigation/placements"
	PrivateUIPlacementsPath     = "/api/v1/managers/{id}/navigation/placements"
	RouteUIPlacementsGet        = "GET " + UIPlacementsPath
	RouteUIPlacementsPatch      = "PATCH " + UIPlacementsPath
	RoutePrivatePlacementsGet   = "GET " + PrivateUIPlacementsPath
	RoutePrivatePlacementsPatch = "PATCH " + PrivateUIPlacementsPath
	UIPlacementBodyMax          = 64 << 10

	// After hello advertises both placement capabilities, send ?view=ui_placements_entry_presentation_v1
	// on every public GET and PATCH. Omission selects the original two regions. Use the selected view's
	// recommendation digest for adoption; revisions and invalidations are shared across views.
	CapabilityUIPlacementsEntryPresentationV1 = "ui_placements_entry_presentation_v1"

	// UIPlacementHubHeader is stamped by the Hub on placement requests forwarded over the Manager bus.
	UIPlacementHubHeader        = "X-Persona-Placement-Hub"
	UIPlacementChangedType      = "ui_placements_changed"
	CodeUIPlacementsUnavailable = "ui_placements_unavailable"
)

func init() {
	Routes = append(Routes, RouteUIPlacementsGet, RouteUIPlacementsPatch, RoutePrivatePlacementsGet, RoutePrivatePlacementsPatch)
}

// UIPlacementChangedEvent invalidates one owner's state. Clients reread the owner named in the event.
type UIPlacementChangedEvent struct {
	Type UIPlacementEventType `json:"type"`
	UIPlacementInvalidation
}

// UIPlacementEventType identifies the placement invalidation envelope on the WebSocket.
type UIPlacementEventType string

// UIPlacementState contains the accepted layout, the previewable recommendation and the effective
// Manager projections for the shared scopes and any projectable scopes named in the layout or recommendation.
// ProtectedUndo is present only while the current revision still matches the latest grouped adoption commit.
type UIPlacementState struct {
	Layout         UIPlacementLayout         `json:"layout"`
	Recommendation UIPlacementRecommendation `json:"recommendation"`
	Effective      []UIPlacementBucket       `json:"effective"`
	ProtectedUndo  *UIPlacementProtectedUndo `json:"protected_undo,omitempty"`
}
