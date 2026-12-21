package hub

import (
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// sharingHost adapts *Hub to the publicshare.Host port. It is the only place
// the moved sharing takeover names root-private types; the publicshare package
// never imports internal/hub.
type sharingHost struct{ h *Hub }

var _ publicshare.Host = sharingHost{}

func (a sharingHost) HubID() string           { return a.h.hubID() }
func (a sharingHost) IsMember() bool          { return a.h.isMember() }
func (a sharingHost) Logf(f string, x ...any) { a.h.logf(f, x...) }
func (a sharingHost) RequestLang(r *http.Request) i18n.Lang {
	return a.h.requestLang(r)
}
func (a sharingHost) WebDist() fs.FS { return webDist }

func (a sharingHost) PublicShareBuildExists() bool {
	h := a.h
	if h.cfg == nil {
		return false
	}
	if st, err := os.Stat(filepath.Join(h.cfg.dir, "web", "public-share", "index.html")); err == nil && st.Mode().IsRegular() {
		return true
	}
	st, err := fs.Stat(webDist, "webdist/public-share/index.html")
	return err == nil && st.Mode().IsRegular()
}

func (a sharingHost) Config() *publicshare.ConfigView {
	if a.h.cfg == nil {
		return nil
	}
	c := a.h.cfg
	v := &publicshare.ConfigView{
		Listen:             c.Listen,
		PublicURL:          c.PublicURL,
		TLSListen:          c.Public.TLSListen,
		Advertise:          append([]string(nil), c.Public.Advertise...),
		LinkAdvertise:      append([]string(nil), c.Public.LinkAdvertise...),
		PrivateNetworkOnly: c.Security.PrivateNetworkOnly,
		Dir:                c.dir,
	}
	if c.Sharing != nil {
		v.HasSharing = true
		v.SharingPublicOrigin = c.Sharing.PublicOrigin
		v.SharingIngressKey = c.Sharing.IngressKey
	}
	return v
}

func (a sharingHost) OriginConflict(origin string) bool {
	h := a.h
	if h.cfg == nil {
		return false
	}
	c := *h.cfg
	c.Sharing = &SharingConfig{PublicOrigin: origin}
	if h.cfg.Sharing != nil {
		c.Sharing.IngressKey = h.cfg.Sharing.IngressKey
	}
	return c.checkArtifacts() != nil || c.checkPreview() != nil || c.checkSandboxOrigin() != nil
}

func (a sharingHost) SiteConfigCode(origin string) string {
	h := a.h
	if h.cfg == nil {
		return ""
	}
	c := *h.cfg
	c.Sharing = &SharingConfig{PublicOrigin: origin}
	if h.cfg.Sharing != nil {
		c.Sharing.IngressKey = h.cfg.Sharing.IngressKey
	}
	if c.checkPrivateNetworkOnly() != nil {
		return "site_private_network"
	}
	if c.checkArtifacts() != nil || c.checkPreview() != nil || c.checkSandboxOrigin() != nil {
		return "site_conflict"
	}
	return ""
}

func (a sharingHost) EndpointURL(raw, scheme string, port int) (string, bool) {
	ep, ok := configuredEndpoint(raw, scheme, port, time.Time{})
	if !ok {
		return "", false
	}
	return ep.URL, true
}

func (a sharingHost) HasStore() bool { return a.h.store != nil }
func (a sharingHost) Store() any     { return a.h.store }

func (a sharingHost) Setting(ctx context.Context, key string, out any) (bool, error) {
	return a.h.store.Setting(ctx, key, out)
}
func (a sharingHost) PutSetting(ctx context.Context, key string, v any) error {
	return a.h.store.PutSetting(ctx, key, v)
}
func (a sharingHost) DeviceTokenByHash(ctx context.Context, hash string) (*db.DeviceToken, error) {
	return a.h.store.DeviceTokenByHash(ctx, hash)
}
func (a sharingHost) DeviceTokens(ctx context.Context) ([]db.DeviceToken, error) {
	return a.h.store.DeviceTokens(ctx)
}

func (a sharingHost) OwnerAuth() publicshare.OwnerAuthStore {
	s, _ := a.h.store.(ownerAuthStore)
	return s
}
func (a sharingHost) SingleOwnerClaim() publicshare.SingleOwnerClaimStore {
	s, _ := a.h.store.(singleOwnerClaimStore)
	return s
}
func (a sharingHost) ShareRouting() publicshare.ShareRoutingStore {
	s, _ := a.h.store.(shareRoutingStore)
	return s
}
func (a sharingHost) ManagerOwner() publicshare.ManagerOwnerStore {
	s, _ := a.h.store.(managerOwnerStore)
	return s
}
func (a sharingHost) FirstShareEnroll() publicshare.FirstShareEnrollStore {
	s, _ := a.h.store.(firstShareEnrollStore)
	return s
}

func (a sharingHost) EnrollFirstShare(ctx context.Context, tokenHash, label string) (bool, string, error) {
	s, _ := a.h.store.(firstShareEnrollStore)
	if s == nil || tokenHash == "" {
		return false, "", nil
	}
	res, err := s.AutoEnrollFirstShareDevice(ctx, a.h.hubID(), tokenHash, label)
	if err != nil || res == nil {
		return false, "", err
	}
	return res.CreatedSubject, res.Binding.CredentialID, nil
}

func (a sharingHost) ManagerPresence(id string) (bool, bool) {
	h := a.h
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[id]
	if c == nil || c.ended || c.replaced {
		return false, false
	}
	return true, slices.Contains(c.presence.Capabilities, devicewire.SharingCapability)
}
func (a sharingHost) ManagerCaller(id string) buswire.Caller {
	return a.h.managerCaller(id)
}
func (a sharingHost) BusIdentities(ctx context.Context) ([]db.BusIdentity, error) {
	bs := a.h.busStore()
	if bs == nil {
		return nil, publicshare.ErrNoBusStore
	}
	return bs.BusIdentities(ctx)
}

func (a sharingHost) ManagementSlots() chan struct{} { return shareManagementSlots }
func (a sharingHost) IngressEnter(ip, token string, now time.Time) (func(), bool) {
	return a.h.shareIngress.enter(ip, token, now)
}
func (a sharingHost) SharingPeer(r *http.Request, now time.Time) (string, bool) {
	return a.h.sharingPeer(r, now)
}
func (a sharingHost) ShareSourceKey(remote string) string { return shareSourceKey(remote) }

func (a sharingHost) LocalMachine(id string) publicshare.MachineView {
	m := a.h.localMachine(id)
	if m == nil {
		return nil
	}
	return machineView{m}
}
func (a sharingHost) IsMachineRevoked(id wireids.MachineID) bool { return a.h.isMachineRevoked(id, "") }
func (a sharingHost) MachinesNow() []publicshare.MachineView {
	ms := a.h.machinesNow()
	out := make([]publicshare.MachineView, 0, len(ms))
	for _, m := range ms {
		out = append(out, machineView{m})
	}
	return out
}
func (a sharingHost) AdminMachines() []publicshare.AdminMachineView {
	ms := a.h.adminMachines()
	out := make([]publicshare.AdminMachineView, 0, len(ms))
	for _, m := range ms {
		out = append(out, adminMachineView{m})
	}
	return out
}
func (a sharingHost) MachineOwner(mid string) string { return a.h.machineOwner(mid) }
func (a sharingHost) IsMainOn(machine, session string) bool {
	return a.h.isMainOn(machine, session)
}
func (a sharingHost) FetchManagerInventory(ctx context.Context, managerID, adminHash, machineID string, includeShares bool) (publicshare.InventoryResponse, bool) {
	inv, ok := a.h.fetchManagerSharingInventory(ctx, managerID, adminHash, machineID, includeShares)
	if !ok {
		return publicshare.InventoryResponse{}, false
	}
	return publicshare.InventoryResponse{
		Ownerships: toInventorySessions(inv.Ownerships),
		Candidates: toInventorySessions(inv.Candidates),
		Sessions:   toInventorySessions(inv.Sessions),
	}, true
}
func (a sharingHost) SharingCapableManagers() []string { return a.h.sharingCapableManagers() }
func (a sharingHost) DevicesOwner() string             { return a.h.devicesOwner() }
func (a sharingHost) MachineNamesAndLiveSessions() (map[string]string, map[string]proto.Session) {
	return a.h.machineNamesAndLiveSessions()
}

func (a sharingHost) MeshCenterHubs() []publicshare.HubRecordView {
	v := a.h.meshView()
	if v == nil {
		return nil
	}
	self := a.h.hubID()
	var out []publicshare.HubRecordView
	for _, id := range v.reachableIDs() {
		if id == self {
			continue
		}
		vh := v.hubs[id]
		if vh == nil || !vh.reachable || vh.rec == nil || vh.rec.Center != self {
			continue
		}
		out = append(out, hubRecordView{vh.rec})
	}
	return out
}
func (a sharingHost) CenterID() string { return a.h.centerID() }
func (a sharingHost) Record(id string) publicshare.HubRecordView {
	if r := a.h.recordOf(id); r != nil {
		return hubRecordView{r}
	}
	return nil
}
func (a sharingHost) TLSPin() (int, string) { return a.h.tlsPin() }
func (a sharingHost) PushConfigNow()        { a.h.pushDevicesConfigNow() }
func (a sharingHost) MeshTouch()            { a.h.meshTouch() }

func (a sharingHost) MemberRefuses(w http.ResponseWriter) bool { return a.h.memberRefuses(w) }
func (a sharingHost) MemberForward(next http.Handler) http.Handler {
	return a.h.memberForward(next)
}
func (a sharingHost) AdminSession(w http.ResponseWriter, r *http.Request) (*db.AdminSession, bool) {
	return a.h.adminSession(w, r)
}
func (a sharingHost) ServeReviewSite(w http.ResponseWriter, r *http.Request) {
	a.h.serveReviewSite(w, r)
}
func (a sharingHost) HandlePublicReviewAPI(w http.ResponseWriter, r *http.Request) {
	a.h.handlePublicReviewAPI(w, r)
}

func (a sharingHost) PushRevoke(build publicshare.Localized, collapseID string, allowed map[string]bool) {
	if a.h.push == nil {
		return
	}
	policy := pushPolicy{kind: kindAlert, level: assistantwire.LevelP0, system: true}
	rootBuild := localized(build)
	a.h.push.sendFromPolicy("", policy, rootBuild, collapseID, nil, quietNone, func(d Device) bool {
		return d.CredentialID != "" && allowed[d.CredentialID]
	}, nil)
}
func (a sharingHost) NotifyWS(kind string, build publicshare.Localized, allowed map[string]bool) {
	a.h.notifyWSForCredentials(kind, localized(build), allowed)
}

func (a sharingHost) Principal(ctx context.Context) (string, string, string, bool) {
	p, ok := ctx.Value(principalKey{}).(principal)
	if !ok {
		return "", "", "", false
	}
	return p.ID, p.Role, p.Kind, true
}
func (a sharingHost) LegacyTodoStart(ctx context.Context) bool { return isLegacyTodoStart(ctx) }
func (a sharingHost) AllowTodoCreationID(ctx context.Context) bool {
	return isAllowTodoCreationID(ctx)
}
func (a sharingHost) DelegatedShare(ctx context.Context) (publicshare.DelegatedShare, bool) {
	v, ok := verifiedDelegatedShareOf(ctx)
	if !ok {
		return publicshare.DelegatedShare{}, false
	}
	return publicshare.DelegatedShare{Caller: v.Caller, Authority: v.Authority, Mode: v.Mode}, true
}
func (a sharingHost) Caller(ctx context.Context) (string, bool) { return callerOf(ctx) }

func (a sharingHost) WithTrustedSubmission(ctx context.Context, submission devicewire.Submission) context.Context {
	return context.WithValue(ctx, trustedSubmissionKey{}, submission)
}
func (a sharingHost) TrustedSubmission(ctx context.Context) (devicewire.Submission, bool) {
	v, ok := ctx.Value(trustedSubmissionKey{}).(devicewire.Submission)
	return v, ok
}

func (a sharingHost) ClaimRoute(r *http.Request) bool   { return isShareClaimRoute(r) }
func (a sharingHost) CatalogRoute(r *http.Request) bool { return isShareCatalogRoute(r) }
func (a sharingHost) AdminWriteCheck(r *http.Request) (string, error) {
	return adminWriteCheck(r)
}

// --- view adapters ---

type machineView struct{ m *Machine }

func (v machineView) ID() string { return v.m.cfg.ID }
func (v machineView) Derived() bool {
	if v.m == nil {
		return false
	}
	v.m.mu.Lock()
	derived := v.m.derived
	v.m.mu.Unlock()
	return derived || v.m.kind() == viaHub
}
func (v machineView) Kind() string { return v.m.kind() }
func (v machineView) KeptSessions() []proto.Session {
	return v.m.keptSessions()
}
func (v machineView) IsAssistant(s proto.Session) bool { return v.m.isAssistant(s) }

type adminMachineView struct{ m adminMachine }

func (v adminMachineView) ID() string   { return v.m.ID }
func (v adminMachineView) Name() string { return v.m.Name }
func (v adminMachineView) Online() bool { return v.m.Online }

type hubRecordView struct{ r *hubRecord }

func (v hubRecordView) HubID() string          { return v.r.HubID }
func (v hubRecordView) Center() string         { return v.r.Center }
func (v hubRecordView) SharingOrigin() string  { return v.r.SharingOrigin }
func (v hubRecordView) SharingDedicated() bool { return v.r.SharingDedicated }
func (v hubRecordView) ShareOrigins() []string { return v.r.ShareOrigins }
func (v hubRecordView) AppOrigins() []string   { return v.r.AppOrigins }
func (v hubRecordView) Endpoints() []string    { return v.r.Endpoints }

func toInventorySessions(in []managerInventorySession) []publicshare.InventorySession {
	if len(in) == 0 {
		return nil
	}
	out := make([]publicshare.InventorySession, len(in))
	for i, s := range in {
		out[i] = publicshare.InventorySession(s)
	}
	return out
}
