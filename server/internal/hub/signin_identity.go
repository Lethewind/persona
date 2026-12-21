package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/webasset"
)

const (
	signInIdentityPath     = "/api/v1/auth/identity"
	signInAvatarPathPrefix = "/api/v1/auth/identity/avatar/"
	defaultBrandName       = "Persona"
	defaultBuiltinMgrName  = "助手" // i18n-ignore: seed name created by assistant_process.go / setup_manager.go when unrenamed
	signInAvatarTargetPx   = 256
	meshSignInTimeout      = 2 * time.Second
)

var signInHexColorRe = lazyre.New(`^#[0-9a-fA-F]{6}$`)

// signInAccent is the chosen look's light/dark accent color pair (#rrggbb).
type signInAccent = federation.SignInAccent

// signInIdentity is the minimal unauthenticated identity exposed for the signed-out web sign-in page.
// Nothing else (no owner name, machines, conversations, settings, or extra IDs) belongs here.
type signInIdentity struct {
	AssistantName string        `json:"assistant_name"`
	LookID        string        `json:"look_id"`
	LookRev       string        `json:"look_rev,omitempty"`
	AvatarLight   string        `json:"avatar_light,omitempty"`
	AvatarDark    string        `json:"avatar_dark,omitempty"`
	Accent        *signInAccent `json:"accent,omitempty"`
}

// meshSignInIdentity is the federation wire DTO alias.
type meshSignInIdentity = federation.SignInIdentity

// indexSignInMeta holds everything serveIndex needs to personalize index.html before first paint.
type indexSignInMeta struct {
	Identity signInIdentity
	LightSVG bool
	DarkSVG  bool
}

type signInLookManifest struct {
	Name   string            `json:"name"`
	Names  map[string]string `json:"names,omitempty"`
	Avatar struct {
		Sizes map[string]string `json:"sizes"`
		SVG   string            `json:"svg,omitempty"`
		Dark  *struct {
			Sizes map[string]string `json:"sizes,omitempty"`
			SVG   string            `json:"svg,omitempty"`
		} `json:"dark,omitempty"`
	} `json:"avatar"`
	Colors *struct {
		Light map[string]string `json:"light,omitempty"`
		Dark  map[string]string `json:"dark,omitempty"`
	} `json:"colors,omitempty"`
}

type resolvedSignInIdentity struct {
	identity   signInIdentity
	customName string
	lookName   string
	lookNames  map[string]string
	lightFile  string
	darkFile   string
	lightSVG   bool
	darkSVG    bool
	pkg        *personaPackage
}

// pickSignInAvatarFile mirrors web/src/lib/persona.ts avatarFile: SVG wins for its scheme unless dark PNGs
// override the light SVG; otherwise pick the smallest PNG >= px, or the largest available.
func pickSignInAvatarFile(m signInLookManifest, px int, dark bool) string {
	var darkSizes map[string]string
	if dark && m.Avatar.Dark != nil {
		if m.Avatar.Dark.SVG != "" {
			return m.Avatar.Dark.SVG
		}
		if len(m.Avatar.Dark.Sizes) > 0 {
			darkSizes = m.Avatar.Dark.Sizes
		}
	}
	if len(darkSizes) == 0 && m.Avatar.SVG != "" {
		return m.Avatar.SVG
	}
	sizesMap := m.Avatar.Sizes
	if len(darkSizes) > 0 {
		sizesMap = darkSizes
	}
	type sizedFile struct {
		px   int
		file string
	}
	var sizes []sizedFile
	for k, v := range sizesMap {
		n, err := strconv.Atoi(k)
		if err != nil || n <= 0 || v == "" {
			continue
		}
		sizes = append(sizes, sizedFile{px: n, file: v})
	}
	if len(sizes) == 0 {
		return ""
	}
	sort.Slice(sizes, func(i, j int) bool {
		if sizes[i].px != sizes[j].px {
			return sizes[i].px < sizes[j].px
		}
		return sizes[i].file < sizes[j].file
	})
	for _, s := range sizes {
		if s.px >= px {
			return s.file
		}
	}
	return sizes[len(sizes)-1].file
}

// extractSignInAccent mirrors web/src/ui/look.ts personaAccent: valid #rrggbb light/dark accent colors,
// filling a missing scheme from the other.
func extractSignInAccent(m signInLookManifest) *signInAccent {
	if m.Colors == nil {
		return nil
	}
	var light, dark string
	if v := strings.TrimSpace(m.Colors.Light["accent"]); signInHexColorRe.MatchString(v) {
		light = strings.ToLower(v)
	}
	if v := strings.TrimSpace(m.Colors.Dark["accent"]); signInHexColorRe.MatchString(v) {
		dark = strings.ToLower(v)
	}
	if light == "" && dark == "" {
		return nil
	}
	if light == "" {
		light = dark
	}
	if dark == "" {
		dark = light
	}
	return &signInAccent{Light: light, Dark: dark}
}

// localizedLookName mirrors web/src/lib/persona.ts localized: exact language, else English (except zh-Hans),
// else the manifest's source name.
func localizedLookName(fallback string, names map[string]string, lang i18n.Lang) string {
	if v := strings.TrimSpace(names[string(lang)]); v != "" {
		return v
	}
	if lang != i18n.ZhHans {
		if v := strings.TrimSpace(names[string(i18n.En)]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(fallback)
}

// customDefaultManagerName returns the owner's custom display name for the default manager, or "" when the
// built-in assistant still has its unrenamed seed name or no identity is stored.
func (h *Hub) customDefaultManagerName(ctx context.Context) string {
	return h.customManagerName(ctx, h.defaultOwner(ctx))
}

// customManagerName is customDefaultManagerName for manager defID, the default one or not.
func (h *Hub) customManagerName(ctx context.Context, defID string) string {
	var name string
	if ms := h.managerStore(); ms != nil {
		if b, err := ms.BusIdentityByID(ctx, defID); err == nil && b != nil {
			name = b.Name
		}
	} else if bs := h.busStore(); bs != nil {
		if list, err := h.busIdentities(ctx, bs); err == nil {
			for _, b := range list {
				if b.ID == defID {
					name = b.Name
					break
				}
			}
		}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	// The seed literal is treated as an unrenamed default only when the owner has not explicitly renamed the
	// built-in manager (the PATCH marker). With the marker set, the literal is the owner's chosen brand name and
	// must reach the sign-in page and mesh branding. Pre-marker hubs that renamed to this exact literal remain
	// indistinguishable from the seed (documented in manager_display_name.go).
	if defID == assistantwire.AssistantID && name == defaultBuiltinMgrName && !h.builtinNameCustom(ctx) {
		return ""
	}
	return name
}

func signInAvatarURL(prefix, variant, rev string) string {
	return prefix + signInAvatarPathPrefix + variant + "?rev=" + url.QueryEscape(rev)
}

func (h *Hub) resolveSignInIdentity(ctx context.Context, lang i18n.Lang, prefix string) resolvedSignInIdentity {
	lookSwapMu.RLock()
	defer lookSwapMu.RUnlock()
	return h.resolveSignInIdentityLocked(ctx, lang, prefix)
}

func (h *Hub) resolveSignInIdentityLocked(ctx context.Context, lang i18n.Lang, prefix string) resolvedSignInIdentity {
	res := resolvedSignInIdentity{
		identity: signInIdentity{
			AssistantName: defaultBrandName,
			LookID:        extension.DefaultLook,
		},
	}
	customName := h.customDefaultManagerName(ctx)
	res.customName = customName

	chosenID := extension.DefaultLook
	if c, err := h.lookChoice(ctx); err == nil && c != nil {
		if norm := compat.Looks(c.ID); norm != "" {
			chosenID = norm
		}
	}
	if chosenID != extension.DefaultLook {
		if pkg, err := h.personaPackageLocked(chosenID); err == nil && pkg != nil {
			if info, err := h.personaInfo(pkg); err == nil {
				var m signInLookManifest
				if json.Unmarshal(info.Manifest, &m) == nil {
					lightCand := pickSignInAvatarFile(m, signInAvatarTargetPx, false)
					if lightFile, err := pkg.file(lightCand); err == nil {
						darkCand := pickSignInAvatarFile(m, signInAvatarTargetPx, true)
						darkFile, err := pkg.file(darkCand)
						if err != nil {
							darkFile = lightFile
						}
						res.pkg = pkg
						res.lightFile = lightFile
						res.darkFile = darkFile
						res.lightSVG = strings.HasSuffix(strings.ToLower(lightFile), ".svg")
						res.darkSVG = strings.HasSuffix(strings.ToLower(darkFile), ".svg")
						res.lookName = strings.TrimSpace(m.Name)
						if len(m.Names) > 0 {
							res.lookNames = m.Names
						}
						res.identity.LookID = pkg.id
						res.identity.LookRev = info.Rev
						res.identity.AvatarLight = signInAvatarURL(prefix, "light", info.Rev)
						res.identity.AvatarDark = signInAvatarURL(prefix, "dark", info.Rev)
						res.identity.Accent = extractSignInAccent(m)
					}
				}
			}
		}
	}

	if customName != "" {
		res.identity.AssistantName = customName
	} else if res.identity.LookID != extension.DefaultLook {
		if loc := localizedLookName(res.lookName, res.lookNames, lang); loc != "" {
			res.identity.AssistantName = loc
		}
	}
	return res
}

// meshSignInIdentity builds the center hub's compact sign-in branding for hubRecord. Returns nil when the hub
// uses default branding (built-in look + no custom name) so default hubRecords carry zero extra fields.
func (h *Hub) meshSignInIdentity(ctx context.Context) *meshSignInIdentity {
	res := h.resolveSignInIdentity(ctx, i18n.Default, "")
	if res.identity.LookID == extension.DefaultLook && res.customName == "" {
		return nil
	}
	out := &meshSignInIdentity{
		AssistantName: res.customName,
		LookID:        res.identity.LookID,
		LookRev:       res.identity.LookRev,
		LightSVG:      res.lightSVG,
		DarkSVG:       res.darkSVG,
		Accent:        res.identity.Accent,
	}
	if res.customName == "" && res.identity.LookID != extension.DefaultLook {
		out.LookName = res.lookName
		out.LookNames = res.lookNames
	}
	return out
}

// indexSignInIdentity returns the identity serveIndex should inject into index.html for r. On a member hub,
// this always reads the center hub's synced record (never the member's local look/manager state); nil means
// the center record is not yet known so index.html stays un-injected and the client fetches live.
func (h *Hub) indexSignInIdentity(r *http.Request) *indexSignInMeta {
	lang := h.requestLang(r)
	prefix := webasset.ForwardedPrefix(r)
	if h.isMember() {
		centerID := h.centerID()
		rec := h.recordOf(centerID)
		if rec == nil || rec.HubID != centerID || rec.Center != centerID {
			return nil
		}
		if rec.SignIn == nil {
			return &indexSignInMeta{
				Identity: signInIdentity{
					AssistantName: defaultBrandName,
					LookID:        extension.DefaultLook,
				},
			}
		}
		return indexMetaFromMesh(rec.SignIn, lang, prefix)
	}
	res := h.resolveSignInIdentity(r.Context(), lang, prefix)
	return &indexSignInMeta{
		Identity: res.identity,
		LightSVG: res.lightSVG,
		DarkSVG:  res.darkSVG,
	}
}

func indexMetaFromMesh(ms *meshSignInIdentity, lang i18n.Lang, prefix string) *indexSignInMeta {
	lookID := extension.DefaultLook
	if ms.LookID != "" {
		lookID = ms.LookID
	}
	id := signInIdentity{
		AssistantName: defaultBrandName,
		LookID:        lookID,
	}
	if lookID != extension.DefaultLook && ms.LookRev != "" {
		id.LookRev = ms.LookRev
		id.AvatarLight = signInAvatarURL(prefix, "light", ms.LookRev)
		id.AvatarDark = signInAvatarURL(prefix, "dark", ms.LookRev)
		id.Accent = ms.Accent
	} else {
		id.LookID = extension.DefaultLook
	}
	if name := strings.TrimSpace(ms.AssistantName); name != "" {
		id.AssistantName = name
	} else if id.LookID != extension.DefaultLook {
		if loc := localizedLookName(ms.LookName, ms.LookNames, lang); loc != "" {
			id.AssistantName = loc
		}
	}
	return &indexSignInMeta{
		Identity: id,
		LightSVG: ms.LightSVG,
		DarkSVG:  ms.DarkSVG,
	}
}

// centerSignInIdentity serves the unauthenticated sign-in identity JSON and the currently chosen look's still
// avatar (light/dark) inside centerAPI so member hubs forward both straight to the primary hub.
func (h *Hub) centerSignInIdentity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == signInIdentityPath:
			h.serveSignInIdentity(w, r)
			return
		case strings.HasPrefix(r.URL.Path, signInAvatarPathPrefix):
			h.serveSignInAvatar(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Hub) serveSignInIdentity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Add("Vary", "Accept-Language")
	w.Header().Add("Vary", "X-Forwarded-Prefix")
	res := h.resolveSignInIdentity(r.Context(), h.requestLang(r), webasset.ForwardedPrefix(r))
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		return
	}
	writeJSON(w, res.identity)
}

func (h *Hub) serveSignInAvatar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.RawPath != "" {
		http.NotFound(w, r)
		return
	}
	variant := strings.TrimPrefix(r.URL.Path, signInAvatarPathPrefix)
	if variant != "light" && variant != "dark" {
		http.NotFound(w, r)
		return
	}

	lookSwapMu.RLock()
	res := h.resolveSignInIdentityLocked(r.Context(), i18n.Default, "")
	if res.pkg == nil {
		lookSwapMu.RUnlock()
		http.NotFound(w, r)
		return
	}
	file := res.lightFile
	if variant == "dark" {
		file = res.darkFile
	}
	f, err := res.pkg.fsys.Open(file)
	if err != nil {
		lookSwapMu.RUnlock()
		http.NotFound(w, r)
		return
	}
	rev := res.identity.LookRev
	lookSwapMu.RUnlock()
	defer f.Close()

	ct := mime.TypeByExtension(path.Ext(file))
	if strings.HasSuffix(strings.ToLower(file), ".svg") {
		ct = "image/svg+xml"
	} else if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	immutable := rev != "" && r.URL.Query().Get("rev") == rev
	personaFileHeaders(w, file, immutable)
	if !immutable {
		w.Header().Set("Cache-Control", "no-store")
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = io.Copy(w, f)
}

var (
	indexTitleTag      = []byte(`<title>Persona</title>`)
	indexAppleTitleTag = []byte(`<meta name="apple-mobile-web-app-title" content="Persona" />`)
	indexLightIconTag  = []byte(`<link rel="icon" href="app-icon-64.png" type="image/png" media="(prefers-color-scheme: light)" />`)
	indexDarkIconTag   = []byte(`<link rel="icon" href="app-icon-dark-64.png" type="image/png" media="(prefers-color-scheme: dark)" />`)
	indexHeadCloseTag  = []byte(`</head>`)
)

// withSignInIdentity personalizes index.html server-side so the very first paint carries the owner's assistant
// name, browser tab title, and look favicons with zero flash. Built-in default look with no custom name leaves
// the title, apple-mobile-web-app-title, and favicon tags untouched while embedding the JSON bootstrap script so
// Login renders immediately without waiting for a network fetch. The PWA manifest tag is never altered.
func withSignInIdentity(index []byte, meta *indexSignInMeta) []byte {
	if meta == nil {
		return index
	}
	out := index
	name := strings.TrimSpace(meta.Identity.AssistantName)
	if name == "" {
		name = defaultBrandName
	}
	if name != defaultBrandName {
		escaped := html.EscapeString(name)
		out = bytes.Replace(out, indexTitleTag, []byte(`<title>`+escaped+`</title>`), 1)
		out = bytes.Replace(out, indexAppleTitleTag, []byte(`<meta name="apple-mobile-web-app-title" content="`+escaped+`" />`), 1)
	}
	if meta.Identity.LookID != extension.DefaultLook && meta.Identity.LookRev != "" {
		revQ := url.QueryEscape(meta.Identity.LookRev)
		lightType := "image/png"
		if meta.LightSVG {
			lightType = "image/svg+xml"
		}
		darkType := "image/png"
		if meta.DarkSVG {
			darkType = "image/svg+xml"
		}
		// Keep data-file pointing to the built-in icon so attention-signals.ts setFaviconBase(null)
		// restores the default Persona app icon if the owner switches back to Mochi after signing in.
		lightTag := []byte(`<link rel="icon" href="api/v1/auth/identity/avatar/light?rev=` + revQ + `" data-file="app-icon-64.png" type="` + lightType + `" media="(prefers-color-scheme: light)" />`)
		darkTag := []byte(`<link rel="icon" href="api/v1/auth/identity/avatar/dark?rev=` + revQ + `" data-file="app-icon-dark-64.png" type="` + darkType + `" media="(prefers-color-scheme: dark)" />`)
		out = bytes.Replace(out, indexLightIconTag, lightTag, 1)
		out = bytes.Replace(out, indexDarkIconTag, darkTag, 1)
	}
	if payload, err := json.Marshal(meta.Identity); err == nil && bytes.Contains(out, indexHeadCloseTag) {
		script := make([]byte, 0, len(payload)+96)
		script = append(script, `<script id="persona-signin-identity" type="application/json">`...)
		script = append(script, payload...)
		script = append(script, `</script></head>`...)
		out = bytes.Replace(out, indexHeadCloseTag, script, 1)
	}
	return out
}
