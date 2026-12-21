package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/publicpage"
)

// Page storage and owner sign-in on the publishing origin (#26565; docs/server/web-publishing.md "Page storage").
//
// Under every published page's base path the hub answers a few platform routes the page runtime calls:
//
//	GET  /s/<token>/__persona/login?return_to=   302 to the owner's Persona web app (/artifacts/sign-in)
//	GET  /s/<token>/__persona/claim?c=<code>     consumes a one-time code, sets the owner cookie, 303 back
//	POST /s/<token>/__persona/logout             ends this browser's owner session
//	     /s/<token>/__state/...                  the page's stored data (also under /p/<preview_token>/)
//
// The owner cookie is host-only and HttpOnly; the HTML is the same for the owner and for visitors, and the page asks
// __state/_session who it is talking to. Every __state request and the logout carry X-Persona-State: 1, and every
// write's Origin must be the publishing origin, so another site cannot send a request with the owner's cookie.

const (
	artifactOwnerSessionTTL = 30 * 24 * time.Hour
	artifactOwnerRenewAfter = time.Hour
	artifactOwnerClaimTTL   = 60 * time.Second
	hdrArtifactServedOrigin = "X-Persona-Artifact-Origin"     // the publishing origin an entry hub received a request on
	hdrArtifactAppOrigin    = "X-Persona-Artifact-App-Origin" // the entry hub's web app origin, for the sign-in redirect
	artifactStateMaxBody    = artifactrules.StateMaxBody
	artifactStateBatchMax   = artifactrules.StateBatchMax

	// The guest-append scope's own caps (#27556; docs/server/web-publishing.md "Guest entries"): an entry's compacted
	// JSON, an append's request body, and a page's entries and their bytes. Guest bytes also count toward the owner's
	// and the hub's totals (artifacts.limits.max_state_bytes_per_owner, max_state_total_hub_bytes). The canonical
	// constants live in artifactrules; these aliases keep the root call sites and tests naming the root values.
	artifactGuestAppendMaxValue = artifactrules.GuestAppendMaxValue
	artifactGuestAppendMaxBody  = artifactrules.GuestAppendMaxBody
	artifactGuestAppendMaxKeys  = artifactrules.GuestAppendMaxKeys
	artifactGuestAppendMaxBytes = artifactrules.GuestAppendMaxBytes
)

// --- Responses ------------------------------------------------------------------------------------------------------

func (h *Hub) artifactStateErr(w http.ResponseWriter, r *http.Request, status int, code string, extra map[string]any) {
	body := map[string]any{"code": code, "error": i18n.T(h.requestLang(r), artifactrules.StateErrorKey(code))}
	for k, v := range extra {
		body[k] = v
	}
	artifactrules.WriteStateJSON(w, r, status, body)
}

func (h *Hub) artifactStateRateLimited(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	secs := max(1, int(wait.Round(time.Second)/time.Second))
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	h.artifactStateErr(w, r, http.StatusTooManyRequests, "RATE_LIMITED", map[string]any{"retry_after": secs})
}

// artifactStateUnavailable is the answer when the page's storage cannot be reached right now (also on an entry hub
// that cannot reach the center): 503, so the page retries instead of treating the page as gone.
func (h *Hub) artifactStateUnavailable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "5")
	h.artifactStateErr(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", nil)
}

func (h *Hub) writeArtifactStateErr(w http.ResponseWriter, r *http.Request, err error, page bool) {
	var conflict *db.ArtifactStateConflictError
	if errors.As(err, &conflict) {
		var cur any
		if conflict.Current != nil {
			cur = artifactrules.StateItemOf(*conflict.Current, !page)
		}
		h.artifactStateErr(w, r, http.StatusConflict, "CONFLICT", map[string]any{"current": cur})
		return
	}
	status, code := artifactrules.StateErrorVerdict(err)
	if code == "UNAVAILABLE" {
		h.artifactStateUnavailable(w, r)
		return
	}
	h.artifactStateErr(w, r, status, code, nil)
}

// --- Who is asking ----------------------------------------------------------------------------------------------------

// artifactServedOrigin is the publishing origin the request arrived on: the one this hub matched, or the one the
// entry hub that passed the request on received it on.
func (h *Hub) artifactServedOrigin(r *http.Request) string {
	if o, _ := r.Context().Value(artifactServedOriginKey{}).(string); o != "" {
		return o
	}
	if _, forwarded := forwardedOf(r); forwarded {
		if o, err := canonicalArtifactOrigin(r.Header.Get(hdrArtifactServedOrigin)); err == nil && o != "" {
			return o
		}
	}
	return h.artifactsOrigin()
}

// artifactWriteOriginOK is the CSRF check of every write: its Origin is the publishing origin the request came to,
// or this hub's publishing origin or one of its aliases. The Host is not used: an entry hub rewrites it. The pure
// verdict lives in artifactrules.WriteOriginAllowed.
func (h *Hub) artifactWriteOriginOK(r *http.Request, served string) bool {
	return artifactrules.WriteOriginAllowed(r.Header.Values("Origin"), served, h.artifactsOrigin(), h.localArtifactsAliasOrigins())
}

func (h *Hub) artifactAnonymousKeys(r *http.Request, tokenHash string) []artifactrules.RateKey {
	return []artifactrules.RateKey{
		artifactrules.NewRateKey("anon:ip:"+shareSourceKey(r.RemoteAddr), artifactrules.RateAnonIP),
		artifactrules.NewRateKey("anon:page:"+tokenHash, artifactrules.RateAnonPage),
	}
}

// resolveArtifactStateCaller finds the page (an online published page, or a live preview) and who is asking, spending
// the matching rate limits. It writes the response and returns false when the request goes no further.
func (h *Hub) resolveArtifactStateCaller(w http.ResponseWriter, r *http.Request, s *db.DB, isPreview bool, tokenHash string, now time.Time) (artifactrules.Caller, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if isPreview {
		if wait, ok := h.artifacts.state.Take(now, artifactrules.NewRateKey("preview:"+tokenHash, artifactrules.RatePreview)); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactrules.Caller{}, false
		}
		_, _, _, _, found, err := s.ResolveArtifactPreview(ctx, tokenHash, now)
		if err != nil {
			h.artifactStateUnavailable(w, r)
			return artifactrules.Caller{}, false
		}
		if !found {
			h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
			return artifactrules.Caller{}, false
		}
		return artifactrules.NewPreviewCaller(tokenHash), true
	}

	origin := h.artifactServedOrigin(r)
	sid := artifactrules.OwnerSID(r, origin)
	charged := false
	if sid != "" {
		if wait, ok := h.artifacts.state.Take(now, artifactrules.NewRateKey("owner:"+hashToken(sid), artifactrules.RateOwner)); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactrules.Caller{}, false
		}
	} else {
		if wait, ok := h.artifacts.state.Take(now, h.artifactAnonymousKeys(r, tokenHash)...); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactrules.Caller{}, false
		}
		charged = true
	}
	art, err := s.GetArtifactByTokenHash(ctx, tokenHash)
	if errors.Is(err, db.ErrArtifactNotFound) || (err == nil && !artifactrules.Online(art, now)) {
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
		return artifactrules.Caller{}, false
	}
	if err != nil {
		h.artifactStateUnavailable(w, r)
		return artifactrules.Caller{}, false
	}
	caller := artifactrules.NewCaller(artifactrules.ModeVisitor, art)
	if sid == "" {
		return caller, true
	}
	sess, renewed, err := s.LookupArtifactOwnerSession(ctx, hashToken(sid), artifactOwnerSessionTTL, artifactOwnerRenewAfter, now)
	switch {
	case err == nil && sess.Issuer == art.Issuer && sess.OwnerSubject == art.OwnerSubject:
		caller = caller.AsOwner()
		if renewed {
			artifactrules.SetOwnerCookie(w, origin, sid, artifactOwnerSessionTTL)
		}
		return caller, true
	case err == nil: // a live session, but not of this page's owner
	case errors.Is(err, db.ErrArtifactOwnerSessionInvalid):
		artifactrules.SetOwnerCookie(w, origin, "", 0) // ended or unknown: stop sending it
	default:
		h.artifactStateUnavailable(w, r)
		return artifactrules.Caller{}, false
	}
	if !charged {
		if wait, ok := h.artifacts.state.Take(now, h.artifactAnonymousKeys(r, tokenHash)...); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactrules.Caller{}, false
		}
	}
	return caller, true
}

// artifactStateItemDTO/artifactStateListDTO are the wire projections; their pure construction lives in
// artifactrules (StateItemOf/StateListOf). The aliases keep the owner-panel response embedding and map types
// unchanged and add no exported record to the root ratchet.
type artifactStateItemDTO = artifactrules.StateItemDTO

type artifactStateListDTO = artifactrules.StateListDTO

// --- Routes ---------------------------------------------------------------------------------------------------------

// serveArtifactPlatform answers a page's platform route on the center (rel starts with __state/ or __persona/).
func (h *Hub) serveArtifactPlatform(w http.ResponseWriter, r *http.Request, isPreview bool, token, rel string) {
	if !artifactrules.PublishingMethodAllowed(r.Method, rel, isPreview) {
		artifactNotFound(w, r)
		return
	}
	release, ok := h.artifacts.state.Enter()
	if !ok {
		w.Header().Set("Retry-After", "1")
		h.artifactStateErr(w, r, http.StatusTooManyRequests, "RATE_LIMITED", map[string]any{"retry_after": 1})
		return
	}
	defer release()
	now := time.Now().UTC()
	if action, ok := strings.CutPrefix(rel, "__persona/"); ok {
		if isPreview {
			artifactNotFound(w, r)
			return
		}
		h.serveArtifactOwnerAuth(w, r, token, action, now)
		return
	}
	h.serveArtifactState(w, r, isPreview, hashToken(token), strings.TrimPrefix(rel, "__state/"), now)
}

func (h *Hub) serveArtifactState(w http.ResponseWriter, r *http.Request, isPreview bool, tokenHash, route string, now time.Time) {
	if r.Header.Get(artifactrules.StateHeader) != "1" {
		h.artifactStateErr(w, r, http.StatusForbidden, "FORBIDDEN", nil)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !h.artifactWriteOriginOK(r, h.artifactServedOrigin(r)) {
		h.artifactStateErr(w, r, http.StatusForbidden, "FORBIDDEN", nil)
		return
	}
	scope, op, _ := strings.Cut(route, "/")
	if route == "_session" || route == "_quota" {
		scope, op = "", route
	}
	allowed := map[string]bool{"_session": r.Method == http.MethodGet || r.Method == http.MethodHead,
		"_quota": r.Method == http.MethodGet || r.Method == http.MethodHead,
		"list":   r.Method == http.MethodGet || r.Method == http.MethodHead, "batch-get": r.Method == http.MethodPost,
		"item": r.Method != http.MethodPost, "append": r.Method == http.MethodPost && scope == db.ArtifactStateGuestAppend}
	if !allowed[op] || (scope == "") != (op == "_session" || op == "_quota") || strings.Contains(op, "/") {
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
		return
	}
	if h.artifacts.paused.Load() {
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
		return
	}
	s, ok := h.artifactStore()
	if !ok {
		h.artifactStateUnavailable(w, r)
		return
	}
	caller, ok := h.resolveArtifactStateCaller(w, r, s, isPreview, tokenHash, now)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	switch op {
	case "_session":
		artifactrules.WriteStateJSON(w, r, http.StatusOK, map[string]any{
			"mode": caller.Mode(), "canWriteMine": caller.CanWriteMine(), "canWritePublic": caller.CanWritePublic(),
			"canAppend": caller.CanAppend(),
		})
		return
	case "_quota":
		h.serveArtifactStateQuota(ctx, w, r, s, caller, now)
		return
	}
	if !db.ValidArtifactStateScope(scope) {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
		return
	}
	if scope == db.ArtifactStateGuestAppend && r.Method == http.MethodPut {
		h.artifactStateErr(w, r, http.StatusForbidden, "APPEND_ONLY", nil) // entries are added (append), never set
		return
	}
	write := r.Method == http.MethodPut || r.Method == http.MethodDelete
	if (write && caller.Mode() == artifactrules.ModeVisitor) || !caller.CanRead(scope) {
		h.artifactStateErr(w, r, http.StatusUnauthorized, "OWNER_REQUIRED", nil)
		return
	}
	switch op {
	case "append":
		h.serveArtifactStateAppend(ctx, w, r, s, caller, now)
	case "list":
		opts, ok := artifactrules.ParseStateList(r.URL.Query())
		if !ok {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
			return
		}
		var page db.ArtifactStateListPage
		var err error
		if caller.Mode() == artifactrules.ModePreview {
			page, err = s.ListArtifactPreviewState(ctx, caller.PreviewHash(), scope, opts, now)
		} else {
			page, err = s.ListArtifactState(ctx, caller.Art().Issuer, caller.Art().OwnerSubject, caller.Art().ArtifactID, scope, opts)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		artifactrules.WriteStateJSON(w, r, http.StatusOK, artifactrules.StateListOf(page, false))
	case "batch-get":
		var in struct {
			Keys []string `json:"keys"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&in); err != nil || len(in.Keys) > artifactStateBatchMax {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
			return
		}
		var items map[string]db.ArtifactStateItem
		var err error
		if caller.Mode() == artifactrules.ModePreview {
			items, err = s.GetArtifactPreviewStateMany(ctx, caller.PreviewHash(), scope, in.Keys, now)
		} else {
			items, err = s.GetArtifactStateMany(ctx, caller.Art().Issuer, caller.Art().OwnerSubject, caller.Art().ArtifactID, scope, in.Keys)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		out := make(map[string]artifactStateItemDTO, len(items))
		for k, it := range items {
			out[k] = artifactrules.StateItemOf(it, false)
		}
		artifactrules.WriteStateJSON(w, r, http.StatusOK, map[string]any{"items": out})
	case "item":
		h.serveArtifactStateItem(ctx, w, r, s, caller, scope, now)
	}
}

func (h *Hub) serveArtifactStateQuota(ctx context.Context, w http.ResponseWriter, r *http.Request, s *db.DB, caller artifactrules.Caller, now time.Time) {
	if caller.Mode() == artifactrules.ModeVisitor {
		h.artifactStateErr(w, r, http.StatusUnauthorized, "OWNER_REQUIRED", nil)
		return
	}
	limits := h.artifactStateLimits()
	var usage db.ArtifactStateUsage
	var err error
	if caller.Mode() == artifactrules.ModePreview {
		limits = h.artifactPreviewStateLimits()
		usage, err = s.ArtifactPreviewStateUsage(ctx, caller.PreviewHash(), now)
	} else {
		usage, err = s.ArtifactStateUsageFor(ctx, caller.Art().Issuer, caller.Art().OwnerSubject, caller.Art().ArtifactID)
	}
	if err != nil {
		h.writeArtifactStateErr(w, r, err, true)
		return
	}
	artifactrules.WriteStateJSON(w, r, http.StatusOK, map[string]any{
		"used_bytes": usage.Bytes(), "max_bytes": limits.MaxPageBytes,
		"used_keys": usage.Keys(), "max_keys": limits.MaxPageKeys,
		"max_value_bytes": limits.MaxValueBytes,
	})
}

func (h *Hub) serveArtifactStateItem(ctx context.Context, w http.ResponseWriter, r *http.Request, s *db.DB, caller artifactrules.Caller, scope string, now time.Time) {
	key, ok := artifactrules.StateKeyParam(r)
	if !ok {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
		return
	}
	ifMatch, ok := artifactrules.ParseIfMatch(r)
	if !ok {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
		return
	}
	preview := caller.Mode() == artifactrules.ModePreview
	a := caller.Art()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		var it db.ArtifactStateItem
		var found bool
		var err error
		if preview {
			it, found, err = s.GetArtifactPreviewState(ctx, caller.PreviewHash(), scope, key, now)
		} else {
			it, found, err = s.GetArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, scope, key)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		if !found {
			artifactrules.WriteStateJSON(w, r, http.StatusOK, nil) // a key that does not exist reads as null
			return
		}
		w.Header().Set("ETag", `"`+strconv.FormatInt(it.Revision, 10)+`"`)
		artifactrules.WriteStateJSON(w, r, http.StatusOK, artifactrules.StateItemOf(it, false))
	case http.MethodPut:
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, artifactStateMaxBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				h.artifactStateErr(w, r, http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE", nil)
				return
			}
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
			return
		}
		var in struct {
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(raw, &in); err != nil || in.Value == nil {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
			return
		}
		write := db.ArtifactStateWrite{Scope: scope, Key: key, Value: in.Value, IfMatch: ifMatch, By: db.ArtifactStateByOwnerPage, Now: now}
		var it db.ArtifactStateItem
		if preview {
			write.Limits = h.artifactPreviewStateLimits()
			it, err = s.SetArtifactPreviewState(ctx, caller.PreviewHash(), write)
		} else {
			write.Limits = h.artifactStateLimits()
			it, err = s.SetArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, write)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		w.Header().Set("ETag", `"`+strconv.FormatInt(it.Revision, 10)+`"`)
		artifactrules.WriteStateJSON(w, r, http.StatusOK, artifactrules.StateItemOf(it, false))
	case http.MethodDelete:
		del := db.ArtifactStateDelete{Scope: scope, Key: key, IfMatch: ifMatch, By: db.ArtifactStateByOwnerPage, Now: now}
		var deleted bool
		var err error
		if preview {
			deleted, err = s.DeleteArtifactPreviewState(ctx, caller.PreviewHash(), del)
		} else {
			deleted, err = s.DeleteArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, del)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		artifactrules.WriteStateJSON(w, r, http.StatusOK, map[string]any{"deleted": deleted})
	default:
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
	}
}

// --- Owner sign-in on the publishing origin -------------------------------------------------------------------------

// artifactSignInAppOrigin is the Persona web app the sign-in sends the owner to: the entry hub's own app when the
// request came through one (so the owner lands where they are already signed in), else this hub's.
func (h *Hub) artifactSignInAppOrigin(r *http.Request) string {
	if _, forwarded := forwardedOf(r); forwarded {
		if want := strings.TrimSpace(r.Header.Get(hdrArtifactAppOrigin)); want != "" {
			for _, o := range h.artifactAppOrigins() {
				if o == want {
					return o
				}
			}
		}
	}
	if own := h.localArtifactAppOrigins(); len(own) > 0 {
		return own[0]
	}
	return ""
}

func (h *Hub) serveArtifactOwnerAuth(w http.ResponseWriter, r *http.Request, token, action string, now time.Time) {
	tokenHash := hashToken(token)
	switch action {
	case "login", "claim":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			artifactNotFound(w, r)
			return
		}
		if wait, ok := h.artifacts.state.Take(now, artifactrules.NewRateKey("auth:ip:"+shareSourceKey(r.RemoteAddr), artifactrules.RateAuthIP)); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(wait/time.Second))))
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
	case "logout":
		if r.Method != http.MethodPost {
			artifactNotFound(w, r)
			return
		}
	default:
		artifactNotFound(w, r)
		return
	}
	if h.artifacts.paused.Load() {
		artifactNotFound(w, r)
		return
	}
	s, ok := h.artifactStore()
	if !ok {
		artifactNotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	origin := h.artifactServedOrigin(r)

	if action == "logout" {
		if r.Header.Get(artifactrules.StateHeader) != "1" || !h.artifactWriteOriginOK(r, origin) {
			h.artifactStateErr(w, r, http.StatusForbidden, "FORBIDDEN", nil)
			return
		}
		sid := artifactrules.OwnerSID(r, origin)
		key := artifactrules.NewRateKey("owner:"+hashToken(sid), artifactrules.RateOwner)
		if sid == "" {
			key = artifactrules.NewRateKey("anon:ip:"+shareSourceKey(r.RemoteAddr), artifactrules.RateAnonIP)
		}
		if wait, ok := h.artifacts.state.Take(now, key); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return
		}
		if sid != "" {
			if _, err := s.RevokeArtifactOwnerSession(ctx, hashToken(sid), now); err != nil {
				h.artifactStateUnavailable(w, r)
				return
			}
		}
		artifactrules.SetOwnerCookie(w, origin, "", 0)
		artifactrules.WriteStateJSON(w, r, http.StatusOK, map[string]any{"mode": artifactrules.ModeVisitor})
		return
	}

	art, err := s.GetArtifactByTokenHash(ctx, tokenHash)
	if err != nil || !artifactrules.Online(art, now) {
		artifactNotFound(w, r)
		return
	}
	home := "/s/" + token + "/"
	artifactrules.AuthHeaders(w)
	if action == "login" {
		app := h.artifactSignInAppOrigin(r)
		if app == "" {
			artifactNotFound(w, r)
			return
		}
		target := app + "/artifacts/sign-in?return_to=" + url.QueryEscape(artifactrules.ReturnTo(r.URL.Query().Get("return_to"), token))
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	// claim: a code minted by POST /api/v1/artifacts/owner-session for a live owner device.
	code := r.URL.Query().Get("c")
	if !artifactrules.DocumentNavigation(r) || !artifactrules.WellFormedToken(code) {
		http.Redirect(w, r, home, http.StatusSeeOther)
		return
	}
	sid, sidHash, err := newArtifactToken()
	if err != nil {
		artifactUnavailableHeaders(w)
		publicpage.WriteUnavailableHTML(w, r, http.StatusServiceUnavailable)
		return
	}
	sess, err := s.ClaimArtifactOwnerSession(ctx, hashToken(code), sidHash, r.UserAgent(), artifactOwnerSessionTTL, now)
	if errors.Is(err, db.ErrArtifactOwnerSessionInvalid) {
		http.Redirect(w, r, home, http.StatusSeeOther) // used, expired or revoked: the page opens as a visitor
		return
	}
	if err != nil {
		artifactUnavailableHeaders(w)
		publicpage.WriteUnavailableHTML(w, r, http.StatusServiceUnavailable)
		return
	}
	artifactrules.SetOwnerCookie(w, origin, sid, artifactOwnerSessionTTL)
	http.Redirect(w, r, sess.ReturnTo, http.StatusSeeOther)
}
