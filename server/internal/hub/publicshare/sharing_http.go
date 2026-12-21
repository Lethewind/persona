package publicshare

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/publicpage"
	"github.com/nwverse/persona/server/internal/shareproof"
	"github.com/nwverse/persona/server/internal/wireids"
)

const publicSharePrefix = AgentSharePrefix

func (h *Sharing) publicShareBuildExists() bool {
	if h.host.Config() == nil {
		return false
	}
	if st, err := os.Stat(filepath.Join(h.host.Config().Dir, "web", "public-share", "index.html")); err == nil && st.Mode().IsRegular() {
		return true
	}
	st, err := fs.Stat(h.host.WebDist(), "webdist/public-share/index.html")
	return err == nil && st.Mode().IsRegular()
}

func (h *Sharing) sharingOrigin() string {
	origin, _, _ := h.sharingOriginTarget()
	return origin
}

// sharingDispatchTarget returns the sharing origin and isolation mode for request dispatch on this hub, reading
// the primary hub's advertised sharing target when this hub is a mesh member (entry hub).
func (h *Sharing) sharingDispatchTarget() (origin string, dedicated bool) {
	if h.host.Config() == nil || h.host.Config().PrivateNetworkOnly {
		return "", false
	}
	if !h.host.IsMember() {
		origin, _, dedicated = h.sharingOriginTarget()
		return origin, dedicated
	}
	centerID := h.host.CenterID()
	rec := h.host.Record(centerID)
	if rec == nil || rec.HubID() != centerID || rec.Center() != centerID {
		return "", false
	}
	origin = CanonicalOrigin(strings.TrimSpace(rec.SharingOrigin()))
	if origin == "" {
		return "", false
	}
	dedicated = rec.SharingDedicated() && !h.isAppOrigin(origin, nil)
	return origin, dedicated
}

func (h *Sharing) matchesSameOriginShareHost(r *http.Request, origin string) bool {
	if MatchesOriginHost(r, origin) {
		return true
	}
	for _, o := range h.localPublicShareOrigins() {
		if MatchesOriginHost(r, o) {
			return true
		}
	}
	return false
}
func (h *Sharing) sharingRoutes(api *http.ServeMux) {
	for _, pattern := range devicewire.ShareRoutes {
		api.HandleFunc(pattern, h.forwardShareManagement)
	}
}
func (h *Sharing) centerSharing(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, publicSharePrefix) {
			ShareHeaders(w)
			if !ExactAgentShare(r) {
				ShareNotFound(w)
				return
			}
			h.forwardSharePublic(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, Prefix) {
			h.host.HandlePublicReviewAPI(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (h *Sharing) shareTransportError(w http.ResponseWriter, r *http.Request, status int, code string) {
	ShareHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "error": i18n.Localize(i18n.Err(ShareErrorKey(code)), h.host.RequestLang(r))})
}
func (h *Sharing) shareManagerState(id string) (connected, capable bool) {
	return h.host.ManagerPresence(id)
}
func (h *Sharing) shareManagerCapable(id string) bool {
	_, capable := h.host.ManagerPresence(id)
	return capable
}

// isDerivedMachine reports a machine only reachable through a member hub: either
// marked derived in hub.json or whose kind is the via-hub path.
func isDerivedMachine(m MachineView) bool {
	if m == nil {
		return false
	}
	return m.Derived() || m.Kind() == viaHubKind
}

// viaHubKind is the root machines.go viaHub constant value ("hub").
const viaHubKind = "hub"

func (h *Sharing) isAssistantSession(machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	if h.host.IsMainOn(machine, session) {
		return true
	}
	m := h.host.LocalMachine(machine)
	if m == nil {
		return false
	}
	for _, s := range m.KeptSessions() {
		if s.SessionID == session {
			return s.Assistant || m.IsAssistant(s)
		}
	}
	return false
}
func (h *Sharing) forwardShareManagement(w http.ResponseWriter, r *http.Request) {
	ShareHeaders(w)
	if h.host.IsMember() && h.host.ClaimRoute(r) {
		h.shareTransportError(w, r, http.StatusConflict, "member_hub")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if _, err := h.host.AdminWriteCheck(r); err != nil {
			h.shareTransportError(w, r, 400, "invalid_request")
			return
		}
	}
	id := r.Header.Get(assistantwire.ManagerHeader)
	if id == "" || len(r.Header.Values(assistantwire.ManagerHeader)) != 1 || r.URL.Query().Has("manager") {
		h.shareTransportError(w, r, 400, "manager_required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 || r.URL.Query().Has("token") {
		h.shareTransportError(w, r, 403, "owner_enrollment_required")
		return
	}
	s := h.host.OwnerAuth()
	if s == nil {
		h.shareTransportError(w, r, 503, "authority_unavailable")
		return
	}
	// An admitted relay holds one database connection for its whole duration and
	// takes up to two more briefly. Bounding concurrent relays keeps that well below
	// the hub's pool, so sharing traffic can never starve every other hub query.
	select {
	case h.host.ManagementSlots() <- struct{}{}:
		defer func() { <-h.host.ManagementSlots() }()
	case <-time.After(3 * time.Second):
		w.Header().Set("Retry-After", "1")
		h.shareTransportError(w, r, 429, "busy")
		return
	case <-ctx.Done():
		h.shareTransportError(w, r, 503, "authority_unavailable")
		return
	}
	tokenHash := hashToken(strings.TrimPrefix(auth, "Bearer "))
	var (
		binding   db.OwnerBinding
		release   func()
		err       error
		soleOwner bool
	)
	needsSingleOwnerFence := !h.host.IsMember() && !IsAssistantShareRoute(r) && ((r.Method == http.MethodPost && h.host.ClaimRoute(r)) ||
		(r.Method == http.MethodGet && h.host.CatalogRoute(r)) ||
		(r.Method == http.MethodPost && (r.URL.Path == "/api/v1/agent-shares" || strings.HasSuffix(r.URL.Path, "/share-preview"))))
	admit := func() {
		if needsSingleOwnerFence {
			if fence := h.host.SingleOwnerClaim(); fence != nil {
				binding, soleOwner, release, err = fence.AdmitOwnerWithSingleOwnerFence(ctx, h.host.HubID(), tokenHash)
				return
			}
		}
		binding, release, err = s.AdmitOwner(ctx, h.host.HubID(), tokenHash)
	}
	admit()
	// The owner of a single-owner hub shares from their own device on first use, with no administrator step
	// (#26515, sharing_site.go): enrollment is audited, and hubs with two or more owners still need approval.
	if errors.Is(err, db.ErrOwnerAdmission) && !h.host.IsMember() {
		h.enrollOnFirstShare(ctx, r, tokenHash)
		admit() // also after a concurrent first share enrolled this device
	}
	if err != nil {
		h.shareTransportError(w, r, 403, "owner_enrollment_required")
		return
	}
	defer release()
	if !h.host.IsMember() && !IsAssistantShareRoute(r) && r.Method == http.MethodGet && h.host.ClaimRoute(r) {
		if fence := h.host.SingleOwnerClaim(); fence != nil && binding.Subject != nil {
			if ok, checkErr := fence.IsSoleOwnerSubject(ctx, h.host.HubID(), *binding.Subject); checkErr == nil {
				soleOwner = ok
			}
		}
	}
	c := devicewire.Caller{
		Kind:                 devicewire.CallerKindDevice,
		Issuer:               h.host.HubID(),
		CredentialID:         devicewire.CredentialID(binding.CredentialID),
		OwnerSubject:         *binding.Subject,
		BindingRevision:      binding.Revision,
		AdmissionID:          devicewire.AdmissionID(rand.Text()),
		SingleOwnerSelfClaim: soleOwner,
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		h.shareTransportError(w, r, 400, "invalid_request")
		return
	}
	if IsAssistantShareRoute(r) {
		ms := h.host.ManagerOwner()
		if ms == nil {
			h.shareTransportError(w, r, 503, "authority_unavailable")
			return
		}
		mgrBinding, err := ms.ManagerOwnerBindingByID(ctx, h.host.HubID(), id)
		if err != nil {
			h.shareTransportError(w, r, 503, "authority_unavailable")
			return
		}
		if mgrBinding == nil {
			if ab, ok := ms.(managerOwnerAutoBindStore); ok {
				mgrBinding, err = ab.EnsureSingleOwnerBuiltinManagerBinding(ctx, h.host.HubID(), id)
				if err != nil {
					h.shareTransportError(w, r, 503, "authority_unavailable")
					return
				}
			}
		}
		var aa *devicewire.AssistantShareAuthority
		if mgrBinding != nil {
			if mgrBinding.Subject != c.OwnerSubject {
				if r.Method == http.MethodGet && r.URL.Path == "/api/v1/assistant-shares" && !r.URL.Query().Has("machine") && !r.URL.Query().Has("session_id") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"shares":[]}`))
					return
				}
				h.shareTransportError(w, r, http.StatusNotFound, "not_found")
				return
			}
			aa = &devicewire.AssistantShareAuthority{
				Issuer:          wireids.HubID(h.host.HubID()),
				Manager:         devicewire.ManagerShareID(id),
				OwnerSubject:    devicewire.OwnerSubjectID(mgrBinding.Subject),
				BindingRevision: mgrBinding.Revision,
			}
		} else {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/share-catalog") {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"can_share":false,"reason":"manager_owner_unbound","can_include_future":false,"messages":[]}`))
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/v1/assistant-shares/conversations/") || (r.URL.Path == "/api/v1/assistant-shares" && r.Method == http.MethodPost) || (strings.HasSuffix(r.URL.Path, "/link") && r.Method == http.MethodPost) {
				h.shareTransportError(w, r, http.StatusConflict, "manager_owner_unbound")
				return
			}
		}
		connected, capable := h.host.ManagerPresence(id)
		if !connected {
			h.shareTransportError(w, r, 503, "authority_unavailable")
			return
		}
		if !capable {
			h.shareTransportError(w, r, 409, "manager_unsupported")
			return
		}
		h.shareRelay(w, r, id, c, nil, aa, body, false)
		return
	}
	machine := r.PathValue("mid")
	if r.URL.Path == "/api/v1/agent-shares" && r.Method == http.MethodPost {
		var p struct {
			Machine string `json:"machine"`
		}
		if json.Unmarshal(body, &p) != nil {
			h.shareTransportError(w, r, 400, "invalid_request")
			return
		}
		machine = p.Machine
	}
	var a *devicewire.ShareAuthority
	if machine != "" {
		if h.host.IsMachineRevoked(wireids.MachineID(machine)) {
			h.shareTransportError(w, r, 403, "machine_revoked")
			return
		}
		m := h.host.LocalMachine(machine)
		if h.host.MachineOwner(machine) != id || m == nil {
			h.shareTransportError(w, r, 409, "authority_unavailable")
			return
		}
		if h.host.ClaimRoute(r) {
			if isDerivedMachine(m) {
				h.shareTransportError(w, r, 409, "mesh_machine_unsupported")
				return
			}
			if h.isAssistantSession(machine, r.PathValue("sid")) {
				h.shareTransportError(w, r, 409, "source_unsupported")
				return
			}
		}
		if !isDerivedMachine(m) {
			store := h.host.ShareRouting()
			if store == nil {
				h.shareTransportError(w, r, 503, "authority_unavailable")
				return
			}
			route, err := store.ShareRouting(ctx, h.host.HubID(), machine, id)
			if err != nil {
				h.shareTransportError(w, r, 409, "authority_unavailable")
				return
			}
			a = &route.Authority
		}
	}
	connected, capable := h.host.ManagerPresence(id)
	if !connected {
		h.shareTransportError(w, r, 503, "authority_unavailable")
		return
	}
	if !capable {
		h.shareTransportError(w, r, 409, "manager_unsupported")
		return
	}
	h.shareRelay(w, r, id, c, a, nil, body, false)
}

// shareRelay has a positive response-header allowlist, an explicit caller, a
// bounded deadline/body, and no operation receipt or capability response cache.
func (h *Sharing) shareRelay(w http.ResponseWriter, r *http.Request, id string, c devicewire.Caller, a *devicewire.ShareAuthority, aa *devicewire.AssistantShareAuthority, body []byte, public bool) {
	query := r.URL.Query()
	query.Del("token")
	query.Del(httpauth.URLSignParam)
	query.Del("manager")
	req := assistantwire.HTTPRequest{Method: r.Method, Path: r.URL.EscapedPath(), Query: query.Encode(), Body: body, Caller: &c, ShareAuthority: a, AssistantShareAuthority: aa, Header: map[string][]string{"Content-Type": {"application/json"}, assistantwire.RoleHeader: {string(c.Kind)}, "Accept-Language": {string(h.host.RequestLang(r))}}}
	if c.Kind == devicewire.CallerKindAdmin {
		req.Header[assistantwire.AdminHeader] = []string{"1"}
	}
	res, err := buswire.Call(r.Context(), h.host.ManagerCaller(id), assistantwire.HTTPMethod, req)
	if err != nil {
		if public {
			ShareNotFound(w)
		} else {
			h.shareTransportError(w, r, 503, "authority_unavailable")
		}
		return
	}
	maxBody := 512 << 10
	if !public {
		maxBody = 2 << 20
	}
	if len(res.Body) > maxBody || res.Status < 200 || res.Status >= 300 && res.Status < 400 || res.Status > 599 || !json.Valid(res.Body) {
		if public {
			ShareNotFound(w)
		} else {
			h.shareTransportError(w, r, 502, "authority_unavailable")
		}
		return
	}
	if res.Status < 300 {
		if res.ShareAuthority != nil && res.AssistantShareAuthority != nil {
			if public {
				ShareNotFound(w)
			} else {
				h.shareTransportError(w, r, 409, "authority_unavailable")
			}
			return
		}
		if public && res.ShareAuthority == nil && res.AssistantShareAuthority == nil {
			ShareNotFound(w)
			return
		}
		if res.ShareAuthority != nil {
			store := h.host.ShareRouting()
			if store == nil || h.host.MachineOwner(res.ShareAuthority.Machine) != id || (a != nil && *a != *res.ShareAuthority) || store.VerifyShareAuthority(r.Context(), id, *res.ShareAuthority) != nil {
				if public {
					ShareNotFound(w)
				} else {
					h.shareTransportError(w, r, 409, "authority_unavailable")
				}
				return
			}
		}
		if res.AssistantShareAuthority != nil {
			ms := h.host.ManagerOwner()
			got := res.AssistantShareAuthority
			ok := ms != nil && string(got.Issuer) == h.host.HubID() && string(got.Manager) == id && got.OwnerSubject.Valid()
			if ok && aa != nil && (aa.Issuer != got.Issuer || aa.Manager != got.Manager || aa.OwnerSubject != got.OwnerSubject) {
				ok = false
			}
			if ok {
				_, verified, err := ms.VerifyManagerOwnerBinding(r.Context(), h.host.HubID(), id, string(got.OwnerSubject))
				ok = err == nil && verified
			}
			if !ok {
				if public {
					ShareNotFound(w)
				} else {
					h.shareTransportError(w, r, 409, "authority_unavailable")
				}
				return
			}
		}
	}
	if public && res.Status != 200 && res.Status != 409 && res.Status != 429 {
		ShareNotFound(w)
		return
	}
	// Manager error strings are not trusted to avoid echoing a bearer or SQL text.
	if res.Status >= 400 {
		var e struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(res.Body, &e)
		allowed := map[string]bool{"share_changed": true, "revision_conflict": true, "creation_already_committed": true, "idempotency_conflict": true, "owner_enrollment_required": true, "ownership_unbound": true, "manager_owner_unbound": true, "empty_after_filter": true, "conversation_cleared": true, "conversation_archived": true, "snapshot_changed": true, "preview_required": true, "preview_changed": true, "public_origin_unavailable": true, "insecure_transport_ack_required": true, "invalid_request": true, "invalid_selection": true, "invalid_expiry": true, "source_limit": true, "source_incomplete": true, "source_unsupported": true, "source_changed": true, "member_hub": true, "share_limit": true, "not_found": true, "authority_unavailable": true, "inspection_changed": true, "ownership_conflict": true, proto.CodeNodeOutdated: true, devicewire.CodeMachineOffline: true, "mesh_machine_unsupported": true, "manager_unsupported": true}
		if !allowed[e.Code] {
			e.Code = "authority_unavailable"
		}
		if public && res.Status != 429 && e.Code != "share_changed" {
			ShareNotFound(w)
			return
		}
		if res.Status == 409 && e.Code == "creation_already_committed" && !public {
			// Only tokenless metadata survives an idempotent creation replay.
			var replay struct {
				Share json.RawMessage `json:"share"`
			}
			_ = json.Unmarshal(res.Body, &replay)
			if replay.Share != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": e.Code, "share": replay.Share})
				return
			}
		}
		h.shareTransportError(w, r, res.Status, e.Code)
		return
	}
	ShareHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.Status)
	_, _ = w.Write(res.Body)
}

func (h *Sharing) forwardSharePublic(w http.ResponseWriter, r *http.Request) {
	ShareHeaders(w)
	token := strings.TrimPrefix(r.URL.Path, publicSharePrefix)
	raw, wellFormed := WellFormedShareToken(token)
	// Only a well-formed capability gets a token bucket; malformed paths spend the
	// source's budget alone and cannot fill the table with throwaway keys.
	tokenKey := ""
	if wellFormed {
		hash := sha256.Sum256([]byte(token))
		tokenKey = hex.EncodeToString(hash[:])
	}
	now := time.Now()
	peer, authenticated := h.host.SharingPeer(r, now)
	if authenticated {
		w.Header().Set(shareproof.Acknowledgement, shareproof.Accepted)
	}
	release, ok := h.host.IngressEnter(h.host.ShareSourceKey(peer), tokenKey, now)
	if !ok {
		w.Header().Set("Retry-After", "15")
		h.shareTransportError(w, r, 429, "rate_limited")
		return
	}
	defer release()
	if !wellFormed || h.sharingOrigin() == "" {
		ShareNotFound(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	store := h.host.ShareRouting()
	if store == nil {
		ShareNotFound(w)
		return
	}
	id, err := store.ShareManagerByHandle(ctx, raw[:16])
	if err != nil || !h.shareManagerCapable(id) {
		ShareNotFound(w)
		return
	}
	h.shareRelay(w, r, id, devicewire.Caller{Kind: devicewire.CallerKindAnonymous}, nil, nil, nil, true)
}

type shareMetaCapture struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (c *shareMetaCapture) Header() http.Header {
	if c.header == nil {
		c.header = make(http.Header)
	}
	return c.header
}

func (c *shareMetaCapture) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
}

func (c *shareMetaCapture) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	const limit = 8 << 10
	if c.body.Len() < limit {
		take := min(len(p), limit-c.body.Len())
		c.body.Write(p[:take])
	}
	return len(p), nil
}

// lookupPublicShareMeta resolves the display title and availability status of a
// share through the same anonymous ingress and authority checks as the public JSON read.
// Any error, revocation, expiry, or timeout fails closed to an empty title.
func (h *Sharing) lookupPublicShareMeta(r *http.Request, token string) (string, int) {
	if _, ok := WellFormedShareToken(token); !ok {
		return "", http.StatusNotFound
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	req := r.Clone(ctx)
	req.Method = http.MethodGet
	req.Body = http.NoBody
	req.ContentLength = 0
	req.URL = &url.URL{Path: publicSharePrefix + token, RawQuery: "meta=1"}
	req.Header = make(http.Header)
	if proof := r.Header.Get(shareproof.Header); proof != "" {
		req.Header.Set(shareproof.Header, proof)
	}
	rec := &shareMetaCapture{}
	h.host.MemberForward(h.centerSharing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ShareNotFound(w) }))).ServeHTTP(rec, req)
	if rec.status == 0 {
		return "", http.StatusServiceUnavailable
	}
	if rec.status != http.StatusOK {
		return "", rec.status
	}
	var payload struct {
		Title string `json:"title"`
	}
	if json.Unmarshal(rec.body.Bytes(), &payload) != nil {
		return "", http.StatusOK
	}
	return SanitizeMetaTitle(payload.Title), http.StatusOK
}

// serveShareRequest serves /share/{token}, /share-assets/*, /api/public/agent-shares/{token}, and (in dedicated
// mode) favicons with strict CSP, noindex, no-referrer, and no-store headers. Any invalid share route returns 404
// with the same headers and never falls through to the authenticated web app shell.
func (h *Sharing) serveShareRequest(w http.ResponseWriter, r *http.Request, embedded fs.FS, useAppIcons bool) {
	ShareHeaders(w)
	if !useAppIcons && publicpage.ServeFavicon(w, r) {
		return
	}
	if ExactAgentShare(r) {
		h.host.MemberForward(h.centerSharing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ShareNotFound(w) }))).ServeHTTP(w, AnonymousAPIRequest(r))
		return
	}
	apiPath := strings.HasPrefix(r.URL.Path, "/api/")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		ShareNotFoundResponse(w, r, apiPath, useAppIcons)
		return
	}
	name := ""
	shareToken := ""
	if rest, ok := strings.CutPrefix(r.URL.Path, "/share/"); ok && rest != "" && !strings.Contains(rest, "/") && r.URL.RawPath == "" {
		if _, ok := WellFormedShareToken(rest); ok {
			name = "index.html"
			shareToken = rest
		}
	} else if strings.HasPrefix(r.URL.Path, "/share-assets/") && r.URL.RawPath == "" && path.Clean(r.URL.Path) == r.URL.Path {
		name = strings.TrimPrefix(r.URL.Path, "/")
	}
	if name == "" || strings.Contains(name, "..") {
		ShareNotFoundResponse(w, r, apiPath, useAppIcons)
		return
	}
	var metaTitle string
	if name == "index.html" {
		title, status := h.lookupPublicShareMeta(r, shareToken)
		if status == http.StatusNotFound {
			ShareNotFoundResponse(w, r, false, useAppIcons)
			return
		}
		metaTitle = title
	}
	var site fs.FS
	dir := filepath.Join(h.host.Config().Dir, "web", "public-share")
	if st, err := os.Stat(filepath.Join(dir, "index.html")); err == nil && st.Mode().IsRegular() {
		site = os.DirFS(dir)
	} else {
		site = embedded
	}
	if site == nil {
		ShareNotFoundResponse(w, r, false, useAppIcons)
		return
	}
	f, err := site.Open(name)
	if err != nil {
		ShareNotFoundResponse(w, r, false, useAppIcons)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 2<<20 {
		ShareNotFoundResponse(w, r, false, useAppIcons)
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, (2<<20)+1))
	if err != nil || len(b) > 2<<20 {
		ShareNotFoundResponse(w, r, false, useAppIcons)
		return
	}
	w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
	if r.Method == http.MethodGet {
		if name == "index.html" {
			b = InjectPageMeta(b, metaTitle)
		}
		_, _ = w.Write(b)
	}
}

// sharingDispatcher is outside the application's ingress gate. An HTTP sharing
// origin is an explicit deployment choice, not permission for plaintext app auth.
func (h *Sharing) sharingDispatcher(next http.Handler) http.Handler {
	embedded, _ := fs.Sub(h.host.WebDist(), "webdist/public-share")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin, dedicated := h.sharingDispatchTarget()
		if origin != "" && dedicated && MatchesOriginHost(r, origin) {
			if strings.HasPrefix(r.URL.Path, Prefix) {
				Headers(w)
				h.host.MemberForward(h.centerSharing(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { NotFound(w) }))).ServeHTTP(w, r)
				return
			}
			if IsPath(r.URL.Path) {
				h.host.ServeReviewSite(w, r)
				return
			}
			h.serveShareRequest(w, r, embedded, false)
			return
		}
		if origin != "" && !dedicated && h.matchesSameOriginShareHost(r, origin) {
			if IsSharePath(r.URL.Path) {
				h.serveShareRequest(w, r, embedded, true)
				return
			}
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
				(r.URL.Path == "/favicon.ico" || r.URL.Path == "/favicon-light.png" || r.URL.Path == "/favicon-dark.png") {
				ShareHeaders(w)
				if publicpage.ServeFavicon(w, r) {
					return
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		if IsSharePath(r.URL.Path) {
			ShareHeaders(w)
			apiPath := strings.HasPrefix(r.URL.Path, "/api/")
			ShareNotFoundResponse(w, r, apiPath, true)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type adminSessionMachine struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

type adminSessionRow struct {
	MachineID             string     `json:"machine_id"`
	MachineName           string     `json:"machine_name"`
	SessionID             string     `json:"session_id"`
	Title                 string     `json:"title"`
	Agent                 string     `json:"agent,omitempty"`
	AgentLabel            string     `json:"agent_label,omitempty"`
	Status                string     `json:"status,omitempty"`
	Cwd                   string     `json:"cwd,omitempty"`
	UpdatedAt             *time.Time `json:"updated_at,omitempty"`
	OwnerSubject          *string    `json:"owner_subject"`
	OwnerLabel            string     `json:"owner_label,omitempty"`
	OwnerRevision         int64      `json:"owner_revision"`
	AttributedAt          *time.Time `json:"attributed_at,omitempty"`
	AttributionActorKind  string     `json:"attribution_actor_kind,omitempty"`
	AttributionDeviceName string     `json:"attribution_device_name,omitempty"`
	ClaimCandidateSubject string     `json:"claim_candidate_subject,omitempty"`
	ClaimCandidateLabel   string     `json:"claim_candidate_label,omitempty"`
	ClaimRecordedAt       string     `json:"claim_recorded_at,omitempty"`
}

type adminSessionsResponse struct {
	Machine          *adminSessionMachine `json:"machine,omitempty"`
	Sessions         []adminSessionRow    `json:"sessions"`
	Total            int                  `json:"total"`
	InventoryPartial bool                 `json:"inventory_partial,omitempty"`
}

// AdminSessions handles GET /api/v1/admin/sessions. The literal route
// registration stays in the root package for the hub route guards.
func (h *Sharing) AdminSessions(w http.ResponseWriter, r *http.Request) {
	ShareHeaders(w)
	if h.host.MemberRefuses(w) {
		return
	}
	session, ok := h.host.AdminSession(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	mid := strings.TrimSpace(r.URL.Query().Get("machine_id"))
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	limit := 200
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		n, err := strconv.Atoi(rawLimit)
		if err != nil || n < 1 || n > 500 {
			h.shareTransportError(w, r, 400, "invalid_request")
			return
		}
		limit = n
	}

	var targets []MachineView
	var machineSummary *adminSessionMachine
	machineNames, _ := h.host.MachineNamesAndLiveSessions()
	if mid != "" {
		m := h.host.LocalMachine(mid)
		if m == nil {
			apierr.WriteCode(w, http.StatusNotFound, "not_found", i18n.Err("sharing.not_found"))
			return
		}
		targets = []MachineView{m}
		name := machineNames[mid]
		if name == "" {
			name = mid
		}
		online := false
		for _, am := range h.host.AdminMachines() {
			if am.ID() == mid {
				online = am.Online()
				break
			}
		}
		machineSummary = &adminSessionMachine{ID: mid, Name: name, Online: online}
	} else {
		targets = h.host.MachinesNow()
	}

	// Resolve owner labels and device names in 1 Hub DB query each.
	labelBySub := map[string]string{}
	if auth := h.host.OwnerAuth(); auth != nil && h.host.HubID() != "" {
		if subs, err := auth.OwnerSubjects(ctx, h.host.HubID()); err == nil {
			for _, s := range subs {
				labelBySub[s.Subject] = s.Label
			}
		}
	}
	deviceNameByID := map[string]string{}
	if h.host.HasStore() {
		if toks, err := h.host.DeviceTokens(ctx); err == nil {
			for _, tok := range toks {
				deviceNameByID[tok.ID] = tok.Name
			}
		}
	}

	// Batch-query ownership once per owning manager (zero N+1).
	byManager := map[string][]string{}
	for _, m := range targets {
		ownerMgr := h.host.MachineOwner(m.ID())
		byManager[ownerMgr] = append(byManager[ownerMgr], m.ID())
	}
	ownershipByKey := map[string]managerInventorySession{}
	candidateByKey := map[string]managerInventorySession{}
	extraSessions := map[string]managerInventorySession{}
	partial := false
	for mgrID, mids := range byManager {
		filter := ""
		if len(mids) == 1 {
			filter = mids[0]
		}
		inv, ok := h.host.FetchManagerInventory(ctx, mgrID, session.IDHash, filter, false)
		if !ok {
			partial = true
			continue
		}
		for _, o := range inv.Ownerships {
			ownershipByKey[o.MachineID+"\x00"+o.SessionID] = o
		}
		for _, cand := range inv.Candidates {
			candidateByKey[cand.MachineID+"\x00"+cand.SessionID] = cand
		}
		for _, s := range inv.Sessions {
			key := s.MachineID + "\x00" + s.SessionID
			extraSessions[key] = s
			if s.ClaimCandidateSubject != "" {
				if _, exists := candidateByKey[key]; !exists {
					candidateByKey[key] = s
				}
			}
		}
	}

	rows := make([]adminSessionRow, 0)
	seen := map[string]bool{}
	for _, m := range targets {
		mName := machineNames[m.ID()]
		if mName == "" {
			mName = m.ID()
		}
		for _, s := range m.KeptSessions() {
			if s.Assistant {
				continue
			}
			key := m.ID() + "\x00" + s.SessionID
			seen[key] = true
			row := adminSessionRow{
				MachineID:   m.ID(),
				MachineName: mName,
				SessionID:   s.SessionID,
				Title:       s.Title,
				Agent:       s.Agent,
				AgentLabel:  s.AgentLabel,
				Status:      s.Status,
				Cwd:         s.Cwd,
			}
			if !s.UpdatedAt.IsZero() {
				u := s.UpdatedAt
				row.UpdatedAt = &u
			}
			if o, ok := ownershipByKey[key]; ok && o.OwnerSubject != nil {
				sub := *o.OwnerSubject
				row.OwnerSubject = &sub
				row.OwnerLabel = labelBySub[sub]
				row.OwnerRevision = o.OwnerRevision
				row.AttributedAt = o.AttributedAt
				row.AttributionActorKind = o.AttributionActorKind
				if o.AttributionCredentialID != "" {
					row.AttributionDeviceName = deviceNameByID[o.AttributionCredentialID]
				}
			} else if cand, ok := candidateByKey[key]; ok && cand.ClaimCandidateSubject != "" {
				row.ClaimCandidateSubject = cand.ClaimCandidateSubject
				row.ClaimCandidateLabel = labelBySub[cand.ClaimCandidateSubject]
				row.ClaimRecordedAt = cand.ClaimRecordedAt
			}
			rows = append(rows, row)
		}
	}
	for key, s := range extraSessions {
		if seen[key] {
			continue
		}
		if mid != "" && s.MachineID != mid {
			continue
		}
		mName := machineNames[s.MachineID]
		if mName == "" {
			mName = s.MachineID
		}
		row := adminSessionRow{
			MachineID:            s.MachineID,
			MachineName:          mName,
			SessionID:            s.SessionID,
			Title:                s.Title,
			Agent:                s.Agent,
			AgentLabel:           s.AgentLabel,
			Status:               s.Status,
			Cwd:                  s.Cwd,
			UpdatedAt:            s.UpdatedAt,
			OwnerSubject:         s.OwnerSubject,
			OwnerRevision:        s.OwnerRevision,
			AttributedAt:         s.AttributedAt,
			AttributionActorKind: s.AttributionActorKind,
		}
		if s.AttributionCredentialID != "" {
			row.AttributionDeviceName = deviceNameByID[s.AttributionCredentialID]
		}
		if row.OwnerSubject != nil {
			row.OwnerLabel = labelBySub[*row.OwnerSubject]
		} else if cand, ok := candidateByKey[key]; ok && cand.ClaimCandidateSubject != "" {
			row.ClaimCandidateSubject = cand.ClaimCandidateSubject
			row.ClaimCandidateLabel = labelBySub[cand.ClaimCandidateSubject]
			row.ClaimRecordedAt = cand.ClaimRecordedAt
		}
		rows = append(rows, row)
	}

	if q != "" {
		filtered := rows[:0]
		for _, r := range rows {
			if strings.Contains(strings.ToLower(r.Title), q) ||
				strings.Contains(strings.ToLower(r.Cwd), q) ||
				strings.Contains(strings.ToLower(r.Agent), q) ||
				strings.Contains(strings.ToLower(r.AgentLabel), q) ||
				strings.Contains(strings.ToLower(r.OwnerLabel), q) ||
				strings.Contains(strings.ToLower(r.ClaimCandidateLabel), q) ||
				strings.Contains(strings.ToLower(r.MachineName), q) ||
				strings.Contains(strings.ToLower(r.SessionID), q) {
				filtered = append(filtered, r)
			}
		}
		rows = filtered
	}

	sort.SliceStable(rows, func(i, j int) bool {
		ti, tj := time.Time{}, time.Time{}
		if rows[i].UpdatedAt != nil {
			ti = *rows[i].UpdatedAt
		}
		if rows[j].UpdatedAt != nil {
			tj = *rows[j].UpdatedAt
		}
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return rows[i].SessionID < rows[j].SessionID
	})
	total := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	apierr.WriteJSON(w, adminSessionsResponse{
		Machine:          machineSummary,
		Sessions:         rows,
		Total:            total,
		InventoryPartial: partial,
	})
}

// AdminSessionOwner handles both the ownership-inspection GET and the owner
// reassignment POST for one session. The root registers the two literal
// patterns (the route guards only read root AST literals).
func (h *Sharing) AdminSessionOwner(w http.ResponseWriter, r *http.Request) {
	ShareHeaders(w)
	if h.host.MemberRefuses(w) {
		return
	}
	session, ok := h.host.AdminSession(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	machine := r.PathValue("mid")
	if h.host.IsMachineRevoked(wireids.MachineID(machine)) {
		h.shareTransportError(w, r, 403, "machine_revoked")
		return
	}
	m := h.host.LocalMachine(machine)
	if m == nil {
		h.shareTransportError(w, r, 409, "authority_unavailable")
		return
	}
	if isDerivedMachine(m) {
		h.shareTransportError(w, r, 409, "mesh_machine_unsupported")
		return
	}
	id := h.host.MachineOwner(machine)
	connected, capable := h.host.ManagerPresence(id)
	if !connected {
		h.shareTransportError(w, r, 503, "authority_unavailable")
		return
	}
	if !capable {
		h.shareTransportError(w, r, 409, "manager_unsupported")
		return
	}
	store := h.host.ShareRouting()
	if store == nil {
		h.shareTransportError(w, r, 503, "authority_unavailable")
		return
	}
	route, err := store.ShareRouting(ctx, h.host.HubID(), machine, id)
	if err != nil {
		h.shareTransportError(w, r, 409, "authority_unavailable")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		h.shareTransportError(w, r, 400, "invalid_request")
		return
	}
	caller := devicewire.Caller{Kind: devicewire.CallerKindAdmin, Issuer: h.host.HubID(), CredentialID: devicewire.CredentialID(session.IDHash), AdmissionID: devicewire.AdmissionID(rand.Text())}
	if r.Method == http.MethodPost {
		var p struct {
			Subject string `json:"owner_subject"`
		}
		if json.Unmarshal(body, &p) != nil {
			h.shareTransportError(w, r, 400, "invalid_request")
			return
		}
		auth := h.host.OwnerAuth()
		if auth == nil {
			h.shareTransportError(w, r, 503, "authority_unavailable")
			return
		}
		subjects, err := auth.OwnerSubjects(ctx, h.host.HubID())
		found := false
		for _, s := range subjects {
			if s.Subject == p.Subject {
				found = true
			}
		}
		if err != nil || !found {
			h.shareTransportError(w, r, 400, "invalid_request")
			return
		}
		caller.OwnerSubject = p.Subject
	}
	if h.isAssistantSession(machine, r.PathValue("sid")) {
		h.shareTransportError(w, r, 409, "source_unsupported")
		return
	}
	h.shareRelay(w, r, id, caller, &route.Authority, nil, body, false)
}
