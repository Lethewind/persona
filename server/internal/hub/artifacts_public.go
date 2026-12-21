package hub

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/pageruntime"
	"github.com/nwverse/persona/server/internal/publicpage"
)

// The public mount prefixes and the state-route / HTML-path predicates are pure rules in artifactrules; these
// root constants keep the dispatcher, HTTP wiring and log masking naming the same literals at root call sites.
const (
	publicArtifactSitePrefix    = artifactrules.PublicSitePrefix
	publicArtifactPreviewPrefix = artifactrules.PublicPreviewPrefix
)

type artifactServedOriginKey struct{}

func newArtifactToken() (raw string, tokenHash string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(b[:])
	return raw, hashToken(raw), nil
}

func artifactUnavailableHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, noarchive, nofollow")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Content-Security-Policy", publicpage.UnavailableCSP())
}

func artifactNotFoundJSON(w http.ResponseWriter, r *http.Request) {
	artifactUnavailableHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	if r == nil || r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "not_found", "error": i18n.T(i18n.En, "sharing.unavailable_heading")})
	}
}

func artifactNotFound(w http.ResponseWriter, r *http.Request) {
	apiPath := r != nil && strings.HasPrefix(r.URL.Path, "/api/") &&
		!strings.HasPrefix(r.URL.Path, publicArtifactSitePrefix) &&
		!strings.HasPrefix(r.URL.Path, publicArtifactPreviewPrefix)
	if publicpage.WantsJSON(r, apiPath) {
		artifactNotFoundJSON(w, r)
		return
	}
	artifactUnavailableHeaders(w)
	publicpage.WriteUnavailableHTML(w, r, http.StatusNotFound)
}

// isArtifactHTMLRequestPath is a one-line forwarder to artifactrules.IsHTMLRequestPath.
func isArtifactHTMLRequestPath(rel string) bool { return artifactrules.IsHTMLRequestPath(rel) }

// artifactsDispatcher handles requests addressed to artifacts.public_origin (and alias_origins),
// completely isolating published static sites and pre-publish previews from the App, Admin,
// and Share origins. On non-artifact hosts it blocks /api/public/artifacts/* while leaving
// App's /s/<machine>/<session> deep links untouched.
func (h *Hub) artifactsDispatcher(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if canonOrigin, matched := h.artifactsHostMatch(r.Host); matched {
			// A page with a real origin could register a Service Worker that keeps serving it from cache after it is
			// taken offline: refuse every worker script fetch (the registration fails).
			if r.Header.Get("Service-Worker") != "" {
				artifactNotFound(w, r)
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead && !artifactrules.PublishingWriteRoute(r) {
				artifactNotFound(w, r)
				return
			}
			if publicpage.ServeFavicon(w, r) {
				return
			}
			if r.URL.Path == "/robots.txt" && r.URL.RawPath == "" {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				body := "User-agent: *\nDisallow: /\n"
				if h.artifactsAllowIndexing() {
					body = "User-agent: *\nAllow: /\n"
				}
				w.WriteHeader(http.StatusOK)
				if r.Method == http.MethodGet {
					_, _ = w.Write([]byte(body))
				}
				return
			}

			var internalPrefix, rest string
			if tail, ok := strings.CutPrefix(r.URL.Path, "/s/"); ok && r.URL.RawPath == "" {
				if !strings.Contains(tail, "/") {
					if artifactrules.WellFormedToken(tail) {
						w.Header().Set("Cache-Control", "no-store")
						w.Header().Set("Referrer-Policy", "no-referrer")
						w.Header().Set("X-Content-Type-Options", "nosniff")
						http.Redirect(w, r, "/s/"+tail+"/", http.StatusTemporaryRedirect)
						return
					}
					artifactNotFound(w, r)
					return
				}
				internalPrefix = publicArtifactSitePrefix
				rest = tail
			} else if tail, ok := strings.CutPrefix(r.URL.Path, "/p/"); ok && r.URL.RawPath == "" {
				if !strings.Contains(tail, "/") {
					if artifactrules.WellFormedToken(tail) {
						w.Header().Set("Cache-Control", "no-store")
						w.Header().Set("Referrer-Policy", "no-referrer")
						w.Header().Set("X-Content-Type-Options", "nosniff")
						http.Redirect(w, r, "/p/"+tail+"/", http.StatusTemporaryRedirect)
						return
					}
					artifactNotFound(w, r)
					return
				}
				internalPrefix = publicArtifactPreviewPrefix
				rest = tail
			} else {
				artifactNotFound(w, r)
				return
			}

			isPreview := internalPrefix == publicArtifactPreviewPrefix
			_, rel, _ := strings.Cut(rest, "/")
			if !artifactrules.PublishingMethodAllowed(r.Method, rel, isPreview) {
				artifactNotFound(w, r)
				return
			}

			r2 := r.Clone(context.WithValue(r.Context(), artifactServedOriginKey{}, canonOrigin))
			r2.URL.Path = internalPrefix + rest
			r2.URL.RawPath = ""
			r2.Header.Del("Authorization")
			if !isPreview && artifactrules.PlatformPath(rel) {
				// Only the owner's sign-in cookie, and only on the platform routes; files never see a cookie.
				artifactrules.OnlyOwnerCookie(r2.Header, canonOrigin)
			} else {
				r2.Header.Del("Cookie")
			}
			r2.Header.Del(hdrArtifactServedOrigin)
			r2.Header.Del(hdrArtifactAppOrigin)
			if h.isMember() {
				// The center checks a write's Origin against the publishing origin the request arrived on, and sends a
				// signing-in owner back to this hub's web app, where they are already signed in.
				r2.Header.Set(hdrArtifactServedOrigin, canonOrigin)
				if apps := h.localArtifactAppOrigins(); len(apps) > 0 {
					r2.Header.Set(hdrArtifactAppOrigin, apps[0])
				}
			}
			r2.Header.Del("X-Persona-CSRF")
			compat.DelHeader(r2.Header, hdrPeerSource)
			compat.DelHeader(r2.Header, hdrPeerTTL)
			compat.DelHeader(r2.Header, hdrPeerLocal)
			compat.DelHeader(r2.Header, hdrPeerAuth)
			h.memberForward(h.centerArtifacts(http.HandlerFunc(artifactNotFound))).ServeHTTP(w, r2)
			return
		}

		// Non-artifact hosts must NEVER serve published sites or pre-publish previews.
		if strings.HasPrefix(r.URL.Path, publicArtifactSitePrefix) || strings.HasPrefix(r.URL.Path, publicArtifactPreviewPrefix) {
			artifactNotFoundJSON(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// centerArtifacts serves rewritten /api/public/artifacts/{site,preview}/... requests on the
// center Hub (both direct standalone requests and member-hub mesh-forwarded requests).
func (h *Hub) centerArtifacts(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, publicArtifactSitePrefix) {
			h.serveCenterArtifact(w, r, false)
			return
		}
		if strings.HasPrefix(r.URL.Path, publicArtifactPreviewPrefix) {
			h.serveCenterArtifact(w, r, true)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Hub) serveCenterArtifact(w http.ResponseWriter, r *http.Request, isPreview bool) {
	origin := h.artifactServedOrigin(r)
	if origin == "" {
		artifactNotFound(w, r)
		return
	}
	prefix := publicArtifactSitePrefix
	publicMount := "/s/"
	if isPreview {
		prefix = publicArtifactPreviewPrefix
		publicMount = "/p/"
	}
	rest, ok := strings.CutPrefix(r.URL.Path, prefix)
	if !ok || r.URL.RawPath != "" {
		artifactNotFound(w, r)
		return
	}
	token, rel, hasSlash := strings.Cut(rest, "/")
	if !hasSlash || !artifactrules.WellFormedToken(token) {
		artifactNotFound(w, r)
		return
	}
	if strings.Contains(rel, "\\") || strings.Contains(rel, "\x00") || strings.Contains(rel, "..") {
		artifactNotFound(w, r)
		return
	}
	if artifactrules.PlatformPath(rel) {
		h.serveArtifactPlatform(w, r, isPreview, token, rel)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		artifactNotFound(w, r)
		return
	}

	now := time.Now().UTC()
	tokenHash := hashToken(token)
	isHTML := isArtifactHTMLRequestPath(rel)
	limits := h.artifactLimits()
	release, allowed := h.artifacts.ingress.Enter(r.RemoteAddr, tokenHash, isHTML,
		artifactrules.NewIngressLimits(limits.RateLimitIPPerMin, limits.RateLimitTokenPerMin), now)
	if !allowed {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "15")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusTooManyRequests)
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("Too Many Requests\n"))
		}
		return
	}
	defer release()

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

	var (
		artifactID     string
		entryPath      string
		manifestJSON   []byte
		networkLevel   string
		allowDownloads bool
	)
	if isPreview {
		ep, mj, nl, dl, found, err := s.ResolveArtifactPreview(ctx, tokenHash, now)
		if err != nil || !found {
			artifactNotFound(w, r)
			return
		}
		entryPath, manifestJSON, networkLevel, allowDownloads = ep, mj, nl, dl
	} else {
		art, err := s.GetArtifactByTokenHash(ctx, tokenHash)
		if err != nil || art.Status != "active" || (art.ExpiresAt != nil && !art.ExpiresAt.After(now)) {
			artifactNotFound(w, r)
			return
		}
		artifactID = art.ArtifactID
		entryPath = art.EntryPath
		manifestJSON = art.ManifestJSON
		networkLevel = art.NetworkLevel
		allowDownloads = art.AllowDownloads
	}
	if entryPath == "" {
		entryPath = "index.html"
	}

	var entries []assistantwire.ArtifactFileEntry
	if err := json.Unmarshal(manifestJSON, &entries); err != nil {
		artifactNotFound(w, r)
		return
	}

	targetRel := rel
	if targetRel == "" {
		targetRel = entryPath
	} else if strings.HasSuffix(targetRel, "/") {
		targetRel += "index.html"
	}
	cleaned, err := artifactrules.CleanRelPath(targetRel)
	if err != nil {
		artifactNotFound(w, r)
		return
	}

	var matched *assistantwire.ArtifactFileEntry
	for i := range entries {
		if entries[i].Path == cleaned {
			matched = &entries[i]
			break
		}
	}
	if matched == nil {
		artifactNotFound(w, r)
		return
	}

	body, err := h.readArtifactBlob(matched.SHA256)
	if err != nil {
		artifactNotFound(w, r)
		return
	}

	sitePrefix := origin + publicMount + token + "/"
	frameAncestors := "'none'"
	if isPreview {
		frameAncestors = h.artifactPreviewFrameAncestors()
	}
	csp := artifactrules.BuildCSP(sitePrefix, networkLevel, allowDownloads, h.artifactCDNHosts(), frameAncestors, isPreview)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.Header().Set("Content-Security-Policy", csp)
	w.Header().Set("Content-Type", string(matched.ContentType))
	if isPreview {
		w.Header().Set("X-Robots-Tag", "noindex, noarchive, nofollow")
	} else {
		w.Header().Set("X-Frame-Options", "DENY")
		if h.cfg == nil || h.cfg.Artifacts == nil || !h.cfg.Artifacts.AllowIndexing {
			w.Header().Set("X-Robots-Tag", "noindex, noarchive, nofollow")
		}
	}

	if strings.HasPrefix(string(matched.ContentType), "text/html") {
		if isPreview {
			body = artifactrules.InjectRuntime(body, pageruntime.PreviewNamespace(token), publicMount+token+"/", true)
		} else {
			body = artifactrules.InjectRuntime(body, pageruntime.Namespace(artifactID), publicMount+token+"/", false)
		}
	}
	if !isPreview && h.cfg != nil && h.cfg.Artifacts != nil && h.cfg.Artifacts.Banner &&
		strings.HasPrefix(string(matched.ContentType), "text/html") && cleaned == entryPath {
		body = artifactrules.InjectBanner(body)
	}

	if !isPreview && r.Method == http.MethodGet && cleaned == entryPath {
		h.recordArtifactView(artifactID, now)
	}

	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}
