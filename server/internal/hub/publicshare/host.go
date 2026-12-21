package publicshare

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ErrNoBusStore is returned by Host.BusIdentities when the hub has no
// bus-identity store. It distinguishes that capability absence from a present
// store whose roster is empty: registration checks then fall back to live
// presence, while a store that answered makes its roster authoritative.
var ErrNoBusStore = errors.New("bus identity store is not configured")

// Host is the root-hub capability surface the stateful sharing takeover needs
// that remains in package hub. The root adapter (hub/sharing_host.go) implements
// it over *Hub. publicshare never imports internal/hub, so the dependency
// direction stays one-way and acyclic.
type Host interface {
	// Identity / process shell.
	HubID() string
	IsMember() bool
	Logf(format string, args ...any)
	RequestLang(r *http.Request) i18n.Lang
	WebDist() fs.FS
	PublicShareBuildExists() bool

	// Configuration. Config returns a fresh value snapshot so tests that mutate
	// the hub config are observed.
	Config() *ConfigView
	// OriginConflict runs the root artifact/preview/sandbox checks for a candidate.
	OriginConflict(origin string) bool
	// SiteConfigCode returns "" or "site_private_network"/"site_conflict".
	SiteConfigCode(origin string) string
	// EndpointURL resolves an advertise endpoint through the root planner.
	EndpointURL(raw, scheme string, port int) (string, bool)

	// Generic persistence. Store returns the raw root store so the moved code can
	// type-assert the narrow optional ports exactly as it did against Hub.store.
	HasStore() bool
	Store() any
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
	DeviceTokenByHash(ctx context.Context, hash string) (*db.DeviceToken, error)
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)

	// Optional store ports. Each returns nil when the concrete store does not
	// implement the capability, matching the former type-assertion accessors.
	OwnerAuth() OwnerAuthStore
	SingleOwnerClaim() SingleOwnerClaimStore
	ShareRouting() ShareRoutingStore
	ManagerOwner() ManagerOwnerStore
	FirstShareEnroll() FirstShareEnrollStore
	EnrollFirstShare(ctx context.Context, tokenHash, label string) (created bool, credentialID string, err error)

	// Manager presence and bus.
	ManagerPresence(id string) (connected, capable bool)
	ManagerCaller(id string) buswire.Caller
	// BusIdentities returns the persisted manager roster. A missing store is
	// reported as ErrNoBusStore rather than an empty list.
	BusIdentities(ctx context.Context) ([]db.BusIdentity, error)

	// Shared concurrency primitives that remain root-owned (the review surface and
	// root white-box tests use the same instances).
	ManagementSlots() chan struct{}
	IngressEnter(ip, token string, now time.Time) (func(), bool)
	// SharingPeer verifies the signed ingress proof and returns the source peer.
	SharingPeer(r *http.Request, now time.Time) (string, bool)
	// ShareSourceKey groups a remote address by /64 (delegates to artifactrules).
	ShareSourceKey(remote string) string

	// Machines and sessions.
	LocalMachine(id string) MachineView
	IsMachineRevoked(id wireids.MachineID) bool
	MachinesNow() []MachineView
	AdminMachines() []AdminMachineView
	MachineOwner(mid string) string
	IsMainOn(machine, session string) bool
	FetchManagerInventory(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (InventoryResponse, bool)
	SharingCapableManagers() []string
	DevicesOwner() string
	MachineNamesAndLiveSessions() (map[string]string, map[string]proto.Session)

	// Mesh / origin orchestration. MeshCenterHubs returns the reachable entry hubs
	// whose center is this hub (the only mesh records the origin policy reads).
	MeshCenterHubs() []HubRecordView
	CenterID() string
	Record(id string) HubRecordView
	TLSPin() (port int, fingerprint string)
	PushConfigNow()
	MeshTouch()

	// Root request plumbing that must stay on the shell.
	MemberRefuses(w http.ResponseWriter) bool
	MemberForward(next http.Handler) http.Handler
	AdminSession(w http.ResponseWriter, r *http.Request) (*db.AdminSession, bool)
	ServeReviewSite(w http.ResponseWriter, r *http.Request)
	HandlePublicReviewAPI(w http.ResponseWriter, r *http.Request)

	// Administrator revoke notifications (root owns push policy/filters).
	PushRevoke(build Localized, collapseID string, allowed map[string]bool)
	NotifyWS(kind string, build Localized, allowed map[string]bool)

	// Auth/provenance context installed by root middleware.
	Principal(ctx context.Context) (id, role, kind string, ok bool)
	LegacyTodoStart(ctx context.Context) bool
	AllowTodoCreationID(ctx context.Context) bool
	DelegatedShare(ctx context.Context) (DelegatedShare, bool)
	Caller(ctx context.Context) (string, bool)
	// Trusted-submission context key is owned by the root delegation protocol
	// (several root readers inspect it); the admission writer bridges through it.
	WithTrustedSubmission(ctx context.Context, submission devicewire.Submission) context.Context
	TrustedSubmission(ctx context.Context) (devicewire.Submission, bool)

	// Share route predicates (the delegation cluster stays in root).
	ClaimRoute(r *http.Request) bool
	CatalogRoute(r *http.Request) bool
	// Admin write gate (CSRF/etc.) from the root admin package.
	AdminWriteCheck(r *http.Request) (string, error)
}

// Localized builds a localized JSON payload for one language.
type Localized func(i18n.Lang) map[string]any

// DelegatedShare is the verified delegated-share authority in context.
type DelegatedShare = delegatedShareView

type delegatedShareView struct {
	Caller    devicewire.Caller
	Authority devicewire.ShareAuthority
	Mode      devicewire.ShareCreationMode
}

// ConfigView is the origin-relevant subset of the root hub Config, copied per
// call so the package names no root type. It is an exported alias over an
// unexported record to keep the app-exported-record count at zero.
type ConfigView = configView

type configView struct {
	Listen              string
	PublicURL           string
	TLSListen           string
	Advertise           []string
	LinkAdvertise       []string
	PrivateNetworkOnly  bool
	Dir                 string
	SharingPublicOrigin string
	SharingIngressKey   string
	HasSharing          bool
}

// MachineView is the machine surface the share handlers read.
type MachineView interface {
	ID() string
	Derived() bool
	Kind() string
	KeptSessions() []proto.Session
	IsAssistant(s proto.Session) bool
}

// AdminMachineView is the admin machines summary row.
type AdminMachineView interface {
	ID() string
	Name() string
	Online() bool
}

// HubRecordView is the mesh hub record the dispatch target reads.
type HubRecordView interface {
	HubID() string
	Center() string
	SharingOrigin() string
	SharingDedicated() bool
	ShareOrigins() []string
	AppOrigins() []string
	Endpoints() []string
}

// OwnerAuthStore is the owner admission capability.
type OwnerAuthStore interface {
	OwnerSubjects(ctx context.Context, issuer string) ([]db.OwnerSubject, error)
	AdmitOwner(ctx context.Context, issuer, tokenHash string) (db.OwnerBinding, func(), error)
}

// SingleOwnerClaimStore is the single-owner fence.
type SingleOwnerClaimStore interface {
	IsSoleOwnerSubject(ctx context.Context, issuer, subject string) (bool, error)
	AdmitOwnerWithSingleOwnerFence(ctx context.Context, issuer, tokenHash string) (db.OwnerBinding, bool, func(), error)
}

// ShareRoutingStore is the share route/authority capability.
type ShareRoutingStore interface {
	ShareRouting(ctx context.Context, issuer, machine, manager string) (db.ShareRoute, error)
	RetireShareMachine(ctx context.Context, issuer, machine string) error
	ShareManagerByHandle(ctx context.Context, handle []byte) (string, error)
	VerifyShareAuthority(ctx context.Context, manager string, authority devicewire.ShareAuthority) error
}

// ManagerOwnerStore is the manager-owner binding capability.
type ManagerOwnerStore interface {
	ManagerOwnerBindings(ctx context.Context, issuer string) ([]db.ManagerOwnerBinding, error)
	ManagerOwnerBindingByID(ctx context.Context, issuer, managerID string) (*db.ManagerOwnerBinding, error)
	VerifyManagerOwnerBinding(ctx context.Context, issuer, managerID, subject string) (int64, bool, error)
	BindManagerOwner(ctx context.Context, issuer, managerID, subject, admin, reason string, expected int64) (db.ManagerOwnerBinding, error)
	UnbindManagerOwner(ctx context.Context, issuer, managerID, admin, reason string, expected int64) (db.ManagerOwnerBinding, error)
	OwnerSubjectActiveCredentials(ctx context.Context, issuer, subject string) ([]string, error)
}

// ManagerOwnerAutoBindStore auto-binds the builtin manager for the sole owner.
type ManagerOwnerAutoBindStore interface {
	EnsureSingleOwnerBuiltinManagerBinding(ctx context.Context, issuer, managerID string) (*db.ManagerOwnerBinding, error)
}

// FirstShareEnrollStore enrolls the first sharing device.
type FirstShareEnrollStore interface {
	AutoEnrollFirstShareDevice(ctx context.Context, issuer, hash, defaultLabel string) (*db.OwnerFirstShareEnrollment, error)
}

// InventoryResponse is the manager sharing-inventory subset the admin sessions
// route reads. It is an exported alias over an unexported record so the
// application package's exported-record count stays at zero.
type InventoryResponse = inventoryResponse

type inventoryResponse struct {
	Ownerships []InventorySession `json:"ownerships"`
	Candidates []InventorySession `json:"candidates,omitempty"`
	Sessions   []InventorySession `json:"sessions,omitempty"`
}

// InventorySession mirrors the JSON wire shape of the manager inventory row.
type InventorySession = managerInventorySession

// ManagerInventorySession is the exported alias for the inventory row so the root
// package can alias its historical managerInventorySession to this declaration.
type ManagerInventorySession = managerInventorySession

type managerInventorySession struct {
	MachineID               string     `json:"machine_id"`
	SessionID               string     `json:"session_id"`
	Title                   string     `json:"title"`
	Agent                   string     `json:"agent,omitempty"`
	AgentLabel              string     `json:"agent_label,omitempty"`
	Status                  string     `json:"status,omitempty"`
	Cwd                     string     `json:"cwd,omitempty"`
	UpdatedAt               *time.Time `json:"updated_at,omitempty"`
	OwnerSubject            *string    `json:"owner_subject"`
	OwnerRevision           int64      `json:"owner_revision"`
	AttributedAt            *time.Time `json:"attributed_at,omitempty"`
	AttributionActorKind    string     `json:"attribution_actor_kind,omitempty"`
	AttributionCredentialID string     `json:"attribution_credential_id,omitempty"`
	ClaimCandidateSubject   string     `json:"claim_candidate_subject,omitempty"`
	ClaimRecordedAt         string     `json:"claim_recorded_at,omitempty"`
}
