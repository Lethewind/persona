package hub

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
)

const (
	artifactModePath = "path"

	artifactNetOffline  = artifactrules.CSPOffline
	artifactNetStandard = artifactrules.CSPStandard
	artifactNetOpen     = artifactrules.CSPOpen
)

// ArtifactsConfig configures public static web-page publishing on a dedicated,
// separate origin (docs/server/web-publishing.md). Empty/nil disables the feature.
type ArtifactsConfig struct {
	// PublicOrigin is the canonical origin serving published pages and pre-publish previews
	// (e.g. "https://pages.example.com"). Empty disables web publishing.
	PublicOrigin string `json:"public_origin,omitempty"`
	// AliasOrigins are optional additional host origins that also dispatch to published pages
	// (e.g. during domain migration); every entry must satisfy the same isolation checks.
	AliasOrigins []string `json:"alias_origins,omitempty"`
	// Mode selects URL layout: "path" (default, https://<origin>/s/<token>/).
	// Subdomain mode is reserved for a later phase.
	Mode string `json:"mode,omitempty"`
	// DefaultNetwork sets the default network policy for new publishes:
	// "standard" (default), "offline", or "open".
	DefaultNetwork string `json:"default_network,omitempty"`
	// StandardCDNHosts overrides the default public CDN allowlist used by network="standard".
	StandardCDNHosts []string `json:"standard_cdn_hosts,omitempty"`
	// DefaultAllowDownloads sets whether downloads are allowed by default (default false).
	DefaultAllowDownloads bool `json:"default_allow_downloads,omitempty"`
	// Banner optionally injects a subtle attribution footer banner into served HTML.
	Banner bool `json:"banner,omitempty"`
	// SecretScan enables Hub-side secret-looking-content scanning (default true).
	SecretScan *bool `json:"secret_scan,omitempty"`
	// AllowIndexing allows search-engine indexing (default false: X-Robots-Tag noindex + robots.txt Disallow: /).
	AllowIndexing bool `json:"allow_indexing,omitempty"`
	// CertFile and KeyFile are an optional TLS certificate and private key for PublicOrigin
	// (and AliasOrigins), served by public.tls_listen on matching SNI.
	CertFile string `json:"cert_file,omitempty"`
	KeyFile  string `json:"key_file,omitempty"`
	// Limits configures storage, site size, version retention, and rate limits.
	Limits ArtifactsLimitsConfig `json:"limits,omitzero"`
}

type ArtifactsLimitsConfig struct {
	MaxSiteBytes             int64 `json:"max_site_bytes,omitempty"`
	MaxFileBytes             int64 `json:"max_file_bytes,omitempty"`
	MaxFilesPerSite          int   `json:"max_files_per_site,omitempty"`
	MaxTotalHubBytes         int64 `json:"max_total_hub_bytes,omitempty"`
	MaxActivePerOwner        int   `json:"max_active_per_owner,omitempty"`
	MaxPendingDraftsPerOwner int   `json:"max_pending_drafts_per_owner,omitempty"`
	MaxVersionsPerSite       int   `json:"max_versions_per_site,omitempty"`
	RateLimitIPPerMin        int   `json:"rate_limit_ip_per_min,omitempty"`
	RateLimitTokenPerMin     int   `json:"rate_limit_token_per_min,omitempty"`

	// Page storage quotas (#26565, docs/server/web-publishing.md, "Keys and defaults").
	MaxStateValueBytes    int   `json:"max_state_value_bytes,omitempty"`
	MaxStateBytesPerPage  int64 `json:"max_state_bytes_per_page,omitempty"`
	MaxStateKeysPerPage   int   `json:"max_state_keys_per_page,omitempty"`
	MaxStateBytesPerOwner int64 `json:"max_state_bytes_per_owner,omitempty"`
	MaxStateTotalHubBytes int64 `json:"max_state_total_hub_bytes,omitempty"`
	MaxPreviewStateBytes  int64 `json:"max_preview_state_bytes,omitempty"`
	MaxPreviewStateKeys   int   `json:"max_preview_state_keys,omitempty"`
}

func defaultArtifactLimits() ArtifactsLimitsConfig {
	return ArtifactsLimitsConfig{
		MaxSiteBytes:             50 << 20, // 50 MiB
		MaxFileBytes:             10 << 20, // 10 MiB
		MaxFilesPerSite:          1000,
		MaxTotalHubBytes:         5 << 30, // 5 GiB
		MaxActivePerOwner:        100,
		MaxPendingDraftsPerOwner: 20,
		MaxVersionsPerSite:       20,
		RateLimitIPPerMin:        120,
		RateLimitTokenPerMin:     240,
		MaxStateValueBytes:       256 << 10, // 256 KiB
		MaxStateBytesPerPage:     10 << 20,  // 10 MiB
		MaxStateKeysPerPage:      5000,
		MaxStateBytesPerOwner:    100 << 20, // 100 MiB
		MaxStateTotalHubBytes:    1 << 30,   // 1 GiB
		MaxPreviewStateBytes:     1 << 20,   // 1 MiB
		MaxPreviewStateKeys:      200,
	}
}

func (c ArtifactsLimitsConfig) effective() ArtifactsLimitsConfig {
	d := defaultArtifactLimits()
	if c.MaxSiteBytes > 0 {
		d.MaxSiteBytes = c.MaxSiteBytes
	}
	if c.MaxFileBytes > 0 {
		d.MaxFileBytes = c.MaxFileBytes
	}
	if c.MaxFilesPerSite > 0 {
		d.MaxFilesPerSite = c.MaxFilesPerSite
	}
	if c.MaxTotalHubBytes > 0 {
		d.MaxTotalHubBytes = c.MaxTotalHubBytes
	}
	if c.MaxActivePerOwner > 0 {
		d.MaxActivePerOwner = c.MaxActivePerOwner
	}
	if c.MaxPendingDraftsPerOwner > 0 {
		d.MaxPendingDraftsPerOwner = c.MaxPendingDraftsPerOwner
	}
	if c.MaxVersionsPerSite > 0 {
		d.MaxVersionsPerSite = c.MaxVersionsPerSite
	}
	if c.RateLimitIPPerMin > 0 {
		d.RateLimitIPPerMin = c.RateLimitIPPerMin
	}
	if c.RateLimitTokenPerMin > 0 {
		d.RateLimitTokenPerMin = c.RateLimitTokenPerMin
	}
	if c.MaxStateValueBytes > 0 {
		d.MaxStateValueBytes = c.MaxStateValueBytes
	}
	if c.MaxStateBytesPerPage > 0 {
		d.MaxStateBytesPerPage = c.MaxStateBytesPerPage
	}
	if c.MaxStateKeysPerPage > 0 {
		d.MaxStateKeysPerPage = c.MaxStateKeysPerPage
	}
	if c.MaxStateBytesPerOwner > 0 {
		d.MaxStateBytesPerOwner = c.MaxStateBytesPerOwner
	}
	if c.MaxStateTotalHubBytes > 0 {
		d.MaxStateTotalHubBytes = c.MaxStateTotalHubBytes
	}
	if c.MaxPreviewStateBytes > 0 {
		d.MaxPreviewStateBytes = c.MaxPreviewStateBytes
	}
	if c.MaxPreviewStateKeys > 0 {
		d.MaxPreviewStateKeys = c.MaxPreviewStateKeys
	}
	return d
}

// artifactBundleLimits projects the effective quota config onto the pure bundle-rules Limits value object. The
// bundle rules own no defaults; this keeps the same effective() defaults the moved root functions applied.
func artifactBundleLimits(c ArtifactsLimitsConfig) artifactrules.Limits {
	e := c.effective()
	return artifactrules.NewLimits(e.MaxSiteBytes, e.MaxFileBytes, e.MaxFilesPerSite)
}

func defaultArtifactCDNHosts() []string {
	return []string{
		"https://cdnjs.cloudflare.com",
		"https://cdn.jsdelivr.net",
		"https://unpkg.com",
		"https://cdn.tailwindcss.com",
		"https://code.jquery.com",
	}
}

func normalizeArtifactCDNHost(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n;'\"\\*") {
		return "", fmt.Errorf("artifacts.standard_cdn_hosts: invalid host %q", raw)
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	orig := canonicalPreviewOrigin(s, false)
	if orig == "" || !strings.HasPrefix(orig, "https://") {
		return "", fmt.Errorf("artifacts.standard_cdn_hosts: %q must be an https:// origin or bare hostname", raw)
	}
	return orig, nil
}

func (a *ArtifactsConfig) effectiveCDNHosts() ([]string, error) {
	if a == nil || len(a.StandardCDNHosts) == 0 {
		return defaultArtifactCDNHosts(), nil
	}
	out := make([]string, 0, len(a.StandardCDNHosts))
	for _, raw := range a.StandardCDNHosts {
		h, err := normalizeArtifactCDNHost(raw)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out, nil
}

func (a *ArtifactsConfig) effectiveMode() string {
	if a == nil || strings.TrimSpace(a.Mode) == "" {
		return artifactModePath
	}
	return strings.ToLower(strings.TrimSpace(a.Mode))
}

func (a *ArtifactsConfig) effectiveDefaultNetwork() string {
	if a == nil || strings.TrimSpace(a.DefaultNetwork) == "" {
		return artifactNetStandard
	}
	return strings.ToLower(strings.TrimSpace(a.DefaultNetwork))
}

func (a *ArtifactsConfig) secretScanEnabled() bool {
	if a == nil || a.SecretScan == nil {
		return true
	}
	return *a.SecretScan
}

func validArtifactNetworkLevel(level string) bool {
	switch level {
	case artifactNetOffline, artifactNetStandard, artifactNetOpen:
		return true
	default:
		return false
	}
}

// canonicalArtifactOrigin validates and normalizes an http(s)://host[:port] origin
// for web publishing. Non-loopback origins must use https://. The pure rule and its
// startup error text live in artifactrules.CanonicalArtifactOrigin.
func canonicalArtifactOrigin(raw string) (string, error) {
	return artifactrules.CanonicalArtifactOrigin(raw)
}

func normalizeArtifactHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if o := canonicalPreviewOrigin(s, true); o != "" {
			if u, err := url.Parse(o); err == nil {
				return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			}
		}
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		}
		return ""
	}
	return previewRequestHost(s)
}

// artifactHostsConflict reports whether pubHost and otherHost violate the separate-origin rule:
// - same host (ignoring case, trailing dot, and port): refused
// - parent or child domain: refused (except RFC 6761 single-label "localhost" vs "<name>.localhost" for local dev)
// - sibling subdomains (e.g. pages.example.com vs app.example.com): allowed
func artifactHostsConflict(pubHost, otherHost string) bool {
	a := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pubHost), "."))
	b := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(otherHost), "."))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	// RFC 6761: "localhost" is a single-label loopback TLD (cookies cannot set Domain=localhost),
	// so local dev hubs using http://localhost:<port> may configure http://pages.localhost:<port>.
	if (a == "localhost" && strings.HasSuffix(b, ".localhost") && strings.Count(b, ".") == 1) ||
		(b == "localhost" && strings.HasSuffix(a, ".localhost") && strings.Count(a, ".") == 1) {
		return false
	}
	return strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}

// checkArtifacts validates hub.json's artifacts section at startup.
// Empty/nil artifacts (or empty public_origin with no other artifacts settings) disables the feature.
func (c *Config) checkArtifacts() error {
	if c == nil || c.Artifacts == nil {
		return nil
	}
	a := c.Artifacts
	hasOther := len(a.AliasOrigins) > 0 || strings.TrimSpace(a.Mode) != "" ||
		strings.TrimSpace(a.DefaultNetwork) != "" || len(a.StandardCDNHosts) > 0 ||
		a.CertFile != "" || a.KeyFile != "" || a.DefaultAllowDownloads || a.Banner || a.AllowIndexing
	if strings.TrimSpace(a.PublicOrigin) == "" {
		if hasOther {
			return errors.New("artifacts.public_origin is required when other artifacts.* settings are configured")
		}
		return nil
	}
	pubOrig, err := canonicalArtifactOrigin(a.PublicOrigin)
	if err != nil {
		return err
	}
	mode := a.effectiveMode()
	if mode != artifactModePath {
		return fmt.Errorf("artifacts.mode %q: only %q mode is supported", a.Mode, artifactModePath)
	}
	netDefault := a.effectiveDefaultNetwork()
	if !validArtifactNetworkLevel(netDefault) {
		return fmt.Errorf("artifacts.default_network %q: must be offline, standard, or open", a.DefaultNetwork)
	}
	if _, err := a.effectiveCDNHosts(); err != nil {
		return err
	}
	if (a.CertFile == "") != (a.KeyFile == "") {
		return errors.New("artifacts.cert_file and artifacts.key_file must be set together")
	}
	if a.CertFile != "" && strings.TrimSpace(c.Public.TLSListen) == "" {
		return errors.New("artifacts.cert_file requires public.tls_listen")
	}

	pubOrigins := []struct {
		label  string
		origin string
		host   string
	}{
		{label: "artifacts.public_origin", origin: pubOrig, host: normalizeArtifactHost(pubOrig)},
	}
	for _, rawAlias := range a.AliasOrigins {
		ao, err := canonicalArtifactOrigin(rawAlias)
		if err != nil {
			return fmt.Errorf("artifacts.alias_origins: %w", err)
		}
		pubOrigins = append(pubOrigins, struct {
			label  string
			origin string
			host   string
		}{label: "artifacts.alias_origins", origin: ao, host: normalizeArtifactHost(ao)})
	}

	type protectedHost struct {
		label string
		raw   string
		host  string
	}
	var protected []protectedHost
	addProtected := func(label, raw string) {
		if h := normalizeArtifactHost(raw); h != "" {
			protected = append(protected, protectedHost{label: label, raw: raw, host: h})
		}
	}
	addProtected("public_url", c.PublicURL)
	for _, adv := range c.Public.Advertise {
		addProtected("public.advertise", adv)
	}
	for _, la := range c.Public.LinkAdvertise {
		addProtected("public.link_advertise", la)
	}
	if c.Sharing != nil && strings.TrimSpace(c.Sharing.PublicOrigin) != "" {
		addProtected("sharing.public_origin", c.Sharing.PublicOrigin)
	}
	if strings.TrimSpace(c.Preview.Domain) != "" {
		addProtected("preview.domain", c.Preview.Domain)
	}
	for _, anc := range c.Preview.AllowedAncestors {
		addProtected("preview.allowed_ancestors", anc)
	}
	if strings.TrimSpace(c.SandboxOrigin) != "" {
		addProtected("sandbox_origin", c.SandboxOrigin)
	}

	for _, pub := range pubOrigins {
		for _, other := range protected {
			if artifactHostsConflict(pub.host, other.host) {
				return fmt.Errorf("%s %q conflicts with %s %q: publishing origin must not share a host or parent/child domain (sibling subdomains are allowed)",
					pub.label, pub.origin, other.label, other.raw)
			}
		}
	}
	return nil
}

// artifactsOrigin returns the canonical artifacts.public_origin when validly configured, else "".
func (h *Hub) artifactsOrigin() string {
	if h.cfg == nil || h.cfg.Artifacts == nil || strings.TrimSpace(h.cfg.Artifacts.PublicOrigin) == "" {
		return ""
	}
	if h.cfg.checkArtifacts() != nil {
		return ""
	}
	orig, err := canonicalArtifactOrigin(h.cfg.Artifacts.PublicOrigin)
	if err != nil {
		return ""
	}
	return orig
}

// localArtifactsAliasOrigins returns canonical configured artifacts.alias_origins.
func (h *Hub) localArtifactsAliasOrigins() []string {
	if h.cfg == nil || h.cfg.Artifacts == nil || len(h.cfg.Artifacts.AliasOrigins) == 0 {
		return nil
	}
	var out []string
	for _, alias := range h.cfg.Artifacts.AliasOrigins {
		if ao, err := canonicalArtifactOrigin(alias); err == nil && ao != "" && !slices.Contains(out, ao) {
			out = append(out, ao)
		}
	}
	return out
}

func (c *Config) artifactProtectedHosts() []string {
	if c == nil {
		return nil
	}
	var hosts []string
	add := func(raw string) {
		if h := normalizeArtifactHost(raw); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	add(c.PublicURL)
	for _, adv := range c.Public.Advertise {
		add(adv)
	}
	for _, la := range c.Public.LinkAdvertise {
		add(la)
	}
	if c.Sharing != nil && strings.TrimSpace(c.Sharing.PublicOrigin) != "" {
		add(c.Sharing.PublicOrigin)
	}
	if strings.TrimSpace(c.Preview.Domain) != "" {
		add(c.Preview.Domain)
	}
	for _, anc := range c.Preview.AllowedAncestors {
		add(anc)
	}
	if strings.TrimSpace(c.SandboxOrigin) != "" {
		add(c.SandboxOrigin)
	}
	return hosts
}

// centerArtifactsMeta returns the primary hub's advertised publishing origins for a member hub
// that has no local artifacts.public_origin configured, rejecting any origin conflicting with
// this hub's own protected App/Admin/Share/Preview hosts.
func (h *Hub) centerArtifactsMeta() (primary string, aliases []string, allowIndexing bool) {
	if !h.isMember() || h.cfg == nil || h.cfg.Security.PrivateNetworkOnly {
		return "", nil, false
	}
	centerID := h.centerID()
	rec := h.recordOf(centerID)
	if rec == nil || rec.HubID != centerID || rec.Center != centerID || strings.TrimSpace(rec.ArtifactsOrigin) == "" {
		return "", nil, false
	}
	protected := h.cfg.artifactProtectedHosts()
	safeOrigin := func(raw string) string {
		orig, err := canonicalArtifactOrigin(raw)
		if err != nil || orig == "" {
			return ""
		}
		host := normalizeArtifactHost(orig)
		for _, other := range protected {
			if artifactHostsConflict(host, other) {
				return ""
			}
		}
		return orig
	}
	primary = safeOrigin(rec.ArtifactsOrigin)
	if primary == "" {
		return "", nil, false
	}
	for _, rawAlias := range rec.ArtifactsAliasOrigins {
		if ao := safeOrigin(rawAlias); ao != "" && !slices.Contains(aliases, ao) {
			aliases = append(aliases, ao)
		}
	}
	return primary, aliases, rec.ArtifactsAllowIndexing
}

func (h *Hub) artifactsAllowIndexing() bool {
	if h.artifactsOrigin() != "" {
		return h.cfg != nil && h.cfg.Artifacts != nil && h.cfg.Artifacts.AllowIndexing
	}
	_, _, allow := h.centerArtifactsMeta()
	return allow
}

func (h *Hub) artifactsHostMatch(rawHost string) (canonicalOrigin string, matched bool) {
	reqHost := previewRequestHost(rawHost)
	if reqHost == "" {
		return "", false
	}
	primary := h.artifactsOrigin()
	var aliases []string
	if primary != "" {
		aliases = h.localArtifactsAliasOrigins()
	} else {
		primary, aliases, _ = h.centerArtifactsMeta()
	}
	if primary == "" {
		return "", false
	}
	if reqHost == normalizeArtifactHost(primary) {
		return primary, true
	}
	for _, ao := range aliases {
		if reqHost == normalizeArtifactHost(ao) {
			return ao, true
		}
	}
	return "", false
}

func (h *Hub) artifactsSNIMatch(serverName string) bool {
	_, ok := h.artifactsHostMatch(serverName)
	return ok
}

// localArtifactAppOrigins returns this hub's configured App origins (public_url and public.advertise).
func (h *Hub) localArtifactAppOrigins() []string {
	if h.cfg == nil {
		return nil
	}
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		o := canonicalPreviewOrigin(s, true)
		if o == "" && !strings.Contains(s, "://") {
			o = canonicalPreviewOrigin("https://"+s, true)
		}
		if o != "" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	add(h.cfg.PublicURL)
	for _, adv := range h.cfg.Public.Advertise {
		add(adv)
	}
	return out
}

// artifactAppOrigins returns the exact configured App origins permitted to embed
// pre-publish previews in CSP frame-ancestors (this hub's public_url/public.advertise
// plus authenticated group members' App origins that do not conflict with publishing origins).
func (h *Hub) artifactAppOrigins() []string {
	out := h.localArtifactAppOrigins()
	if !h.isCenter() {
		return out
	}
	var pubHosts []string
	if primary := h.artifactsOrigin(); primary != "" {
		pubHosts = append(pubHosts, normalizeArtifactHost(primary))
		for _, ao := range h.localArtifactsAliasOrigins() {
			pubHosts = append(pubHosts, normalizeArtifactHost(ao))
		}
	}
	conflictsPub := func(origin string) bool {
		oh := normalizeArtifactHost(origin)
		if oh == "" {
			return true
		}
		for _, ph := range pubHosts {
			if artifactHostsConflict(oh, ph) {
				return true
			}
		}
		return false
	}
	self := h.hubID()
	ms := &h.mesh
	ms.mu.Lock()
	var memberOrigins []string
	for id, rec := range ms.records {
		if id == self || rec == nil || rec.Center != self {
			continue
		}
		candidates := rec.AppOrigins
		if len(candidates) == 0 {
			candidates = rec.Endpoints
		}
		for _, raw := range candidates {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			o := canonicalPreviewOrigin(s, true)
			if o == "" && !strings.Contains(s, "://") {
				o = canonicalPreviewOrigin("https://"+s, true)
			}
			if o != "" && !conflictsPub(o) && !slices.Contains(memberOrigins, o) {
				memberOrigins = append(memberOrigins, o)
			}
		}
	}
	ms.mu.Unlock()
	slices.Sort(memberOrigins)
	for _, o := range memberOrigins {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

func (h *Hub) artifactPreviewFrameAncestors() string {
	origins := h.artifactAppOrigins()
	if len(origins) == 0 {
		return "'none'"
	}
	return strings.Join(origins, " ")
}

func (h *Hub) artifactLimits() ArtifactsLimitsConfig {
	if h.cfg == nil || h.cfg.Artifacts == nil {
		return defaultArtifactLimits()
	}
	return h.cfg.Artifacts.Limits.effective()
}

// artifactStateLimits are the quotas a write to a published page's stored data checks (db.SetArtifactState).
func (h *Hub) artifactStateLimits() db.ArtifactStateLimits {
	l := h.artifactLimits()
	return db.ArtifactStateLimits{
		MaxValueBytes: l.MaxStateValueBytes,
		MaxPageBytes:  l.MaxStateBytesPerPage,
		MaxPageKeys:   l.MaxStateKeysPerPage,
		MaxOwnerBytes: l.MaxStateBytesPerOwner,
		MaxHubBytes:   l.MaxStateTotalHubBytes,
	}
}

// artifactPreviewStateLimits are the quotas of a pre-publish preview's temporary data (db.SetArtifactPreviewState).
func (h *Hub) artifactPreviewStateLimits() db.ArtifactStateLimits {
	l := h.artifactLimits()
	return db.ArtifactStateLimits{
		MaxValueBytes: l.MaxStateValueBytes,
		MaxPageBytes:  l.MaxPreviewStateBytes,
		MaxPageKeys:   l.MaxPreviewStateKeys,
	}
}

func (h *Hub) artifactCDNHosts() []string {
	if h.cfg == nil || h.cfg.Artifacts == nil {
		return defaultArtifactCDNHosts()
	}
	hosts, err := h.cfg.Artifacts.effectiveCDNHosts()
	if err != nil {
		return defaultArtifactCDNHosts()
	}
	return hosts
}
