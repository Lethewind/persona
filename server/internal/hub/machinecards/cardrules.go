package machinecards

import (
	"strings"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/proto"
)

// Error codes the apps show for a computer card (docs/assistant/onboarding.md 5.3): what the error is about, for a
// client's own words. They are the card's ErrorCode wire value; the hub fills ErrorCode while shaping the roster.
const (
	ErrorCodeNodeServiceDown = "node_service_down" // the computer's link is up, its resident node is not
	ErrorCodeLinkOffline     = "link_offline"      // it was connected and is not now
	ErrorCodeNeverConnected  = "never_connected"   // a computer that connects to the hub never has
	ErrorCodeNodeOutdated    = "node_outdated"     // its node is another build and too old to be updated from here
)

// KindLink and KindService are the reached-over-a-link kinds ErrorCode distinguishes (the hub root's kindLink and
// kindService literals); an ssh computer's offline error stays unclassified.
const (
	KindLink    = "link"
	KindService = "service"
)

// ErrorCode classifies the code for card s (kind is its hub.json entry's): "" when none fits. It is a pure rule over
// the card the hub built, so the roster read boundary and its tests share one truth.
func ErrorCode(s proto.Machine, kind string) string {
	if s.Online {
		// A compatible node that could take an update but for which the hub has no build now is not outdated:
		// deploy_reason says what to supply (#10566). One this hub cannot drive still needs its own upgrade.
		if s.NodeMismatch && kind != "local" && s.CanDeploy != nil && !*s.CanDeploy && (!s.DeployNoPackage || s.NodeIncompatible != "") {
			return ErrorCodeNodeOutdated
		}
		return ""
	}
	e := s.Error
	if strings.Contains(e, "node-attach") || strings.Contains(e, link.NodeDownMarker) {
		return ErrorCodeNodeServiceDown
	}
	if kind != KindLink && kind != KindService {
		return ""
	}
	if s.LastSeen.IsZero() && s.Link == nil {
		return ErrorCodeNeverConnected
	}
	return ErrorCodeLinkOffline
}

// NodeMismatch reports whether a node's personad is another build than the hub's. Builds are named
// <commit>[-dirty]-<time> (deploy.sh); dev builds ("dev", empty) are never flagged. The local node is the hub binary
// itself.
func NodeMismatch(hub, node string) bool {
	if hub == "" || node == "" || hub == "dev" || node == "dev" {
		return false
	}
	return hub != node
}
