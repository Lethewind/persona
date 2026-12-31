package assistantwire

import "slices"

// FeatureAnchor marks where a declared feature is appended in the Hub's feature assembly. The Hub keeps the
// historical positions so the advertised order does not change.
type FeatureAnchor int

const (
	// BeforeDefaultManager is appended before the Hub forwards the default manager's own hello features.
	BeforeDefaultManager FeatureAnchor = iota
	// AfterDefaultManager is appended after those hello features.
	AfterDefaultManager
)

// ManagerFeatureDecl declares one Hub feature the default manager can promise in its hello. The Hub derives the
// advertised feature list from the manager's capabilities once per feature assembly; features an extension report
// carries are never added for a ManagerOnly declaration.
type ManagerFeatureDecl struct {
	// Feature is the feature name the Hub advertises to clients (usually the manager capability of the same name).
	Feature string
	// Capabilities are the hello capabilities that must all be present.
	Capabilities []string
	// RequiresFeatures names other declared features that must be derived first (transitive dependencies).
	RequiresFeatures []string
	// ManagerOnly marks a feature only the default manager's hello may promise; extension reports cannot add it.
	ManagerOnly bool
	// Anchor chooses the Hub assembly position; the zero value is BeforeDefaultManager.
	Anchor FeatureAnchor
}

// managerFeatureDecls is the ordered source of the manager-derived feature list. Within one anchor the order is the
// order the Hub appends the features to its own list. A feature's RequiresFeatures must be declared earlier.
var managerFeatureDecls = []ManagerFeatureDecl{
	// Execution-channel writes are relayed to the default manager, so its live hello owns this compatibility promise.
	{
		Feature:      CapabilityChannelProxyPreserve,
		Capabilities: []string{CapabilityChannelProxyPreserve},
		ManagerOnly:  true,
	},
	// Meeting and all-day recording features keep their historical position before the forwarded hello features.
	{
		Feature:      CapabilityMeetingAttendance,
		Capabilities: []string{CapabilityMeetingAttendance},
		ManagerOnly:  true,
	},
	{
		Feature:          CapabilityMeetingConversation,
		Capabilities:     []string{CapabilityMeetingConversation},
		RequiresFeatures: []string{CapabilityMeetingAttendance},
		ManagerOnly:      true,
	},
	{
		Feature:          CapabilityMeetingPhotos,
		Capabilities:     []string{CapabilityMeetingPhotos},
		RequiresFeatures: []string{CapabilityMeetingConversation},
		ManagerOnly:      true,
	},
	{
		Feature:          CapabilityMeetingLiveView,
		Capabilities:     []string{CapabilityMeetingLiveView},
		RequiresFeatures: []string{CapabilityMeetingConversation},
		ManagerOnly:      true,
	},
	{
		Feature:          CapabilityMeetingHighlights,
		Capabilities:     []string{CapabilityMeetingHighlights},
		RequiresFeatures: []string{CapabilityMeetingLiveView},
		ManagerOnly:      true,
	},
	{
		Feature:          CapabilityMeetingNotes,
		Capabilities:     []string{CapabilityMeetingNotes},
		RequiresFeatures: []string{CapabilityMeetingLiveView},
		ManagerOnly:      true,
	},
	{
		Feature:          CapabilityMeetingEcho,
		Capabilities:     []string{CapabilityMeetingEcho},
		RequiresFeatures: []string{CapabilityMeetingAttendance},
		ManagerOnly:      true,
	},
	{
		Feature:          CapabilityMeetingTranscription,
		Capabilities:     []string{CapabilityMeetingTranscription},
		RequiresFeatures: []string{CapabilityMeetingLiveView},
		ManagerOnly:      true,
	},
	{
		Feature:          CapabilityMeetingSpeakers,
		Capabilities:     []string{CapabilityMeetingSpeakers},
		RequiresFeatures: []string{CapabilityMeetingTranscription},
		ManagerOnly:      true,
	},
	{
		Feature:      CapabilityRecordingDay,
		Capabilities: []string{CapabilityRecordingDay},
		ManagerOnly:  true,
	},
	// Health features keep their historical position after the forwarded hello features.
	{
		Feature:      CapabilityHealthIntake,
		Capabilities: []string{CapabilityHealthIntake},
		ManagerOnly:  true,
		Anchor:       AfterDefaultManager,
	},
	{
		Feature:      CapabilityHealthTell,
		Capabilities: []string{CapabilityHealthTell},
		ManagerOnly:  true,
		Anchor:       AfterDefaultManager,
	},
	{
		Feature:      CapabilityHealthStrength,
		Capabilities: []string{CapabilityHealthStrength},
		ManagerOnly:  true,
		Anchor:       AfterDefaultManager,
	},
	{
		Feature:      CapabilityHealthItems,
		Capabilities: []string{CapabilityHealthItems},
		ManagerOnly:  true,
		Anchor:       AfterDefaultManager,
	},
	{
		Feature:      CapabilityPhoneHealth,
		Capabilities: []string{CapabilityPhoneHealth},
		ManagerOnly:  true,
		Anchor:       AfterDefaultManager,
	},
}

// ManagerFeatures derives the declared features for one assembly anchor from the default manager's hello. With no
// connected manager (connected false) nothing is derived.
func ManagerFeatures(connected bool, capabilities []string, anchor FeatureAnchor) []string {
	var decls []ManagerFeatureDecl
	for _, decl := range managerFeatureDecls {
		if decl.Anchor == anchor {
			decls = append(decls, decl)
		}
	}
	return deriveManagerFeatures(connected, capabilities, decls)
}

// ManagerOnlyFeature reports whether feature is reserved for the default manager's hello.
func ManagerOnlyFeature(feature string) bool {
	for _, decl := range managerFeatureDecls {
		if decl.ManagerOnly && decl.Feature == feature {
			return true
		}
	}
	return false
}

// deriveManagerFeatures evaluates decls in order: a feature is ready when every required capability is present and
// every required earlier feature was derived. It returns ready features in declaration order.
func deriveManagerFeatures(connected bool, capabilities []string, decls []ManagerFeatureDecl) []string {
	if !connected {
		return nil
	}
	ready := make(map[string]bool, len(decls))
	for _, decl := range decls {
		ok := true
		for _, capability := range decl.Capabilities {
			if !slices.Contains(capabilities, capability) {
				ok = false
				break
			}
		}
		if ok {
			for _, required := range decl.RequiresFeatures {
				if !ready[required] {
					ok = false
					break
				}
			}
		}
		ready[decl.Feature] = ok
	}
	out := make([]string, 0, len(decls))
	for _, decl := range decls {
		if ready[decl.Feature] {
			out = append(out, decl.Feature)
		}
	}
	return out
}
