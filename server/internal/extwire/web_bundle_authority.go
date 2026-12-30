package extwire

import (
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

type WebBundleGrantID string

type WebBundleAvailability string

const (
	WebBundlePendingOwner WebBundleAvailability = "reviewed_pending_owner"
	WebBundleEnabled      WebBundleAvailability = "enabled"
)

const webBundleReviewSessionPrefix = "77656272-6576-"

// IsWebBundleReviewSession identifies a one-shot review session, whose identity
// is reserved even after the node and manager restart.
func IsWebBundleReviewSession(id string) bool {
	return len(id) == 36 && strings.EqualFold(id[:len(webBundleReviewSessionPrefix)], webBundleReviewSessionPrefix)
}

func PlainWebBundleText(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, s)
}

type WebBundleIntent struct {
	PageRevision PageRevision `json:"page_revision"`
	Digest       PageDigest   `json:"digest"`
}

type WebBundleGrant struct {
	ID WebBundleGrantID `json:"id"`
	WebBundleIntent
	OwnerDevice wireids.DeviceID `json:"owner_device"`
	GrantedAt   time.Time        `json:"granted_at"`
}

type WebBundleStatus struct {
	Identity PageSnapshotIdentity `json:"identity"`
	WebBundleIntent
	ActivationID          WebBundleActivationID `json:"activation_id"`
	Entry                 string                `json:"entry"`
	ExtensionName         string                `json:"extension_name,omitempty"`
	ExtensionVersion      string                `json:"extension_version,omitempty"`
	PackageDir            string                `json:"package_dir,omitempty"`
	PageTitle             string                `json:"page_title,omitempty"`
	Tier                  WebBundleTier         `json:"tier"`
	State                 WebBundleAvailability `json:"state"`
	Publisher             string                `json:"publisher"`
	Provenance            WebBundleProvenance   `json:"provenance"`
	Files                 []PageSnapshotFile    `json:"files"`
	UpgradeDiff           []PageFileChange      `json:"upgrade_diff"`
	UpgradeActions        PageActionDiff        `json:"upgrade_actions,omitzero"`
	StaticScanSummary     StaticScanSummary     `json:"static_scan_summary"`
	ActionContract        PageActionContract    `json:"action_contract"`
	AllowedQueries        []string              `json:"allowed_queries,omitempty"`
	UpgradeQueries        PageActionDiff        `json:"upgrade_queries,omitzero"`
	BackendArtifactDigest PageDigest            `json:"backend_artifact_digest,omitempty"`
	Revoked               bool                  `json:"revoked,omitempty"`
	Grant                 *WebBundleGrant       `json:"grant,omitempty"`
}

type WebBundleOperation string

const (
	WebBundleQuery          WebBundleOperation = "query"
	WebBundleAuthorize      WebBundleOperation = "authorize"
	WebBundleRevoke         WebBundleOperation = "revoke"
	WebBundleServe          WebBundleOperation = "serve"
	WebBundleInvoke         WebBundleOperation = "invoke"
	WebBundleDataQuery      WebBundleOperation = "data_query"
	WebBundleConsumeCopyRef WebBundleOperation = "consume_copy_ref"
)

func (op WebBundleOperation) Runtime() bool {
	return op == WebBundleServe || op == WebBundleInvoke || op == WebBundleDataQuery || op == WebBundleConsumeCopyRef
}

const webBundlePath = "/api/v1/extensions/{id}/-/web-bundles/{page}"

func WebBundleRoute(pattern string) WebBundleOperation {
	switch pattern {
	case "GET " + webBundlePath:
		return WebBundleQuery
	case "POST " + webBundlePath + "/authorize":
		return WebBundleAuthorize
	case "POST " + webBundlePath + "/revoke":
		return WebBundleRevoke
	case "GET " + webBundleRuntimePath + "/payload":
		return WebBundleServe
	case "POST " + webBundleRuntimePath + "/actions/{action}":
		return WebBundleInvoke
	case "POST " + webBundleRuntimePath + "/queries/{query}":
		return WebBundleDataQuery
	case webBundleConsumeCopyRoute:
		return WebBundleConsumeCopyRef
	default:
		return ""
	}
}

const HeaderWebBundleOwnerProof = "X-Persona-Web-Bundle-Owner-Proof"

const (
	CodeWebBundleOwner     = "web_bundle_owner_required"
	CodeWebBundleNotFound  = "web_bundle_not_found"
	CodeWebBundleStale     = "web_bundle_stale"
	CodeWebBundleNeedsPass = "web_bundle_needs_pass"
)

type WebBundleOwnerCommand struct {
	Proof   string        `json:"proof"`
	Current *PageSnapshot `json:"current,omitempty"`
}

type WebBundleOwnerReply struct {
	Status       WebBundleStatus  `json:"status"`
	RevokedGrant WebBundleGrantID `json:"revoked_grant,omitempty"`
	Use          *WebBundleUse    `json:"use,omitempty"`
}

// WebBundleUse binds active instances and pending confirmations to one grant.
// An authorization after revocation gives the page a different grant ID.
type WebBundleUse struct {
	Identity       PageSnapshotIdentity `json:"identity"`
	SourceRevision string               `json:"source_revision,omitempty"`
	WebBundleInstance
}

func (s WebBundleStatus) Instance() WebBundleInstance {
	var grantID WebBundleGrantID
	if s.Grant != nil {
		grantID = s.Grant.ID
	}
	return WebBundleInstance{WebBundleIntent: s.WebBundleIntent, ActivationID: s.ActivationID,
		GrantID: grantID, BackendArtifactDigest: s.BackendArtifactDigest}
}

var (
	WebBundlePruneMethod = buswire.Method[WebBundleInstallation, buswire.None]{Name: "extensions.web_bundle_prune"}
	WebBundleOwnerMethod = buswire.Method[WebBundleOwnerCommand, WebBundleOwnerReply]{Name: "extensions.web_bundle_owner"}
	WebBundleUseMethod   = buswire.Method[WebBundleUse, buswire.None]{Name: "extensions.web_bundle_check_use"}
)
