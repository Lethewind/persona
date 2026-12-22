package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	assetCDNHost  = "shared.fastly.steamstatic.com"
	avatarCDNHost = "avatars.steamstatic.com"
	assetCDNBase  = "https://" + assetCDNHost
	avatarCDNBase = "https://" + avatarCDNHost

	imageConcurrency     = 6
	imageReadTimeout     = 6 * time.Second
	maxImageBytes        = 1 << 20 // 1 MiB, well below wire.ImageBytesMost (4 MiB)
	imageCacheMaxItems   = 256
	imageCacheMaxBytes   = 16 << 20 // 16 MiB in-memory cache ceiling
	imageCacheTTL        = 30 * 24 * time.Hour
	imageMaxAge          = wire.ImageMaxAgeMost // 86400s for Hub persistence
	artworkRegistryCap   = 2048
	coverFallbackTimeout = 4 * time.Second
	coverMissTTL         = 30 * time.Second
	avatarHashHexLength  = 40
	maxStoreScreenshots  = 6

	refAppHeader     = "app-header"
	refAppCapsule    = "app-capsule"
	refAppScreenshot = "app-screenshot"
	refAvatar        = "avatar"
)

// appArtwork holds verified paths relative to the Steam asset CDN.
type appArtwork struct {
	HeaderPath      string                      `json:"header_path,omitempty"`
	CapsulePath     string                      `json:"capsule_path,omitempty"`
	ScreenshotPaths [maxStoreScreenshots]string `json:"screenshot_paths,omitzero"`
}

func (a appArtwork) path(capsule bool) string {
	if capsule {
		return a.CapsulePath
	}
	return a.HeaderPath
}

func appHeaderRef(appID uint32) string {
	return refAppHeader + ":" + appIDText(appID)
}

func appCapsuleRef(appID uint32) string {
	return refAppCapsule + ":" + appIDText(appID)
}

func appScreenshotRef(appID uint32, screenshotPath string) string {
	if !validStoreScreenshotPath(appID, screenshotPath) {
		return ""
	}
	hash := sha256.Sum256([]byte(screenshotPath))
	return refAppScreenshot + ":" + appIDText(appID) + ":" + hex.EncodeToString(hash[:8])
}

func validStoreScreenshotPath(appID uint32, screenshotPath string) bool {
	return appID != 0 && strings.HasPrefix(screenshotPath, artworkPrefix(appID)) && validStoreAssetPath(screenshotPath)
}

func extractStoreScreenshotPath(appID uint32, rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawPath != "" || u.Fragment != "" {
		return ""
	}
	// Steam also returns its Akamai mirror. The common path is served only
	// from assetCDNBase by the image proxy.
	if u.Host != assetCDNHost && u.Host != "shared.akamai.steamstatic.com" {
		return ""
	}
	candidate := storeAssetPath(u.Path)
	if u.Path != "/"+candidate || !validStoreScreenshotPath(appID, candidate) {
		return ""
	}
	return candidate
}

func avatarRef(hash string) string {
	if !validAvatarHash(hash) {
		return ""
	}
	return refAvatar + ":" + strings.ToLower(hash)
}

func validAvatarHash(s string) bool {
	if len(s) != avatarHashHexLength {
		return false
	}
	nonZero := false
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			if c != '0' {
				nonZero = true
			}
		case c >= 'a' && c <= 'f':
			nonZero = true
		case c >= 'A' && c <= 'F':
			nonZero = true
		default:
			return false
		}
	}
	return nonZero
}

// parseAvatarURL extracts a validated 40-hex SHA-1 avatar hash from official Steam avatar URLs.
func parseAvatarURL(raws ...string) string {
	for _, raw := range raws {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.User != nil || !isOfficialAvatarHost(strings.ToLower(u.Hostname())) {
			continue
		}
		base := path.Base(u.Path)
		lower := strings.ToLower(base)
		var candidate string
		switch {
		case strings.HasSuffix(lower, "_full.jpg"):
			candidate = lower[:len(lower)-len("_full.jpg")]
		case strings.HasSuffix(lower, "_medium.jpg"):
			candidate = lower[:len(lower)-len("_medium.jpg")]
		case strings.HasSuffix(lower, ".jpg"):
			candidate = lower[:len(lower)-len(".jpg")]
		default:
			continue
		}
		if validAvatarHash(candidate) {
			return candidate
		}
	}
	return ""
}

func isOfficialAvatarHost(host string) bool {
	switch host {
	case avatarCDNHost,
		"avatars.fastly.steamstatic.com",
		"avatars.akamai.steamstatic.com",
		"avatars.cloudflare.steamstatic.com",
		"steamcdn-a.akamaihd.net",
		"cdn.akamai.steamstatic.com",
		"cdn.cloudflare.steamstatic.com":
		return true
	default:
		return false
	}
}

// resolveStoreArtwork extracts verified Steam CDN asset paths from StoreBrowse storeAssets.
func resolveStoreArtwork(assets *storeAssets) *appArtwork {
	if assets == nil || assets.URLFormat == "" {
		return nil
	}
	header := buildStoreAssetPath(assets.URLFormat, assets.Header)
	if header == "" {
		header = buildStoreAssetPath(assets.URLFormat, assets.MainCapsule)
	}
	capsule := buildStoreAssetPath(assets.URLFormat, assets.SmallCapsule)
	if capsule == "" {
		capsule = buildStoreAssetPath(assets.URLFormat, assets.MainCapsule)
	}
	if capsule == "" {
		capsule = header
	}
	if header == "" && capsule == "" {
		return nil
	}
	return &appArtwork{HeaderPath: header, CapsulePath: capsule}
}

func buildStoreAssetPath(format, filename string) string {
	format = strings.TrimSpace(format)
	filename = strings.TrimSpace(filename)
	if format == "" || filename == "" || !strings.Contains(format, "${FILENAME}") {
		return ""
	}
	// Strip cache-busting query suffixes if present on the filename.
	if base, _, hasQuery := strings.Cut(filename, "?"); hasQuery {
		filename = base
	}
	combined := strings.ReplaceAll(format, "${FILENAME}", filename)
	if base, _, hasQuery := strings.Cut(combined, "?"); hasQuery {
		combined = base
	}
	combined = strings.TrimPrefix(combined, "/")
	if !strings.HasPrefix(combined, "store_item_assets/") {
		combined = "store_item_assets/" + combined
	}
	if !validStoreAssetPath(combined) {
		return ""
	}
	return combined
}

func validStoreAssetPath(p string) bool {
	if len(p) == 0 || len(p) > 256 {
		return false
	}
	if !strings.HasPrefix(p, "store_item_assets/steam/apps/") {
		return false
	}
	if strings.Contains(p, "..") || strings.Contains(p, "://") || strings.ContainsAny(p, "\\?#%@\r\n\t ") {
		return false
	}
	lower := strings.ToLower(p)
	if !strings.HasSuffix(lower, ".jpg") && !strings.HasSuffix(lower, ".jpeg") &&
		!strings.HasSuffix(lower, ".png") && !strings.HasSuffix(lower, ".webp") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for i := range len(seg) {
			c := seg[i]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
				return false
			}
		}
	}
	return true
}

func standardHeaderPath(appID uint32) string {
	return "store_item_assets/steam/apps/" + appIDText(appID) + "/header.jpg"
}

func standardCapsulePath(appID uint32) string {
	return "store_item_assets/steam/apps/" + appIDText(appID) + "/capsule_231x87.jpg"
}

// imageProxy fetches, validates, and caches Steam static artwork and player avatars
// for Persona UI v6 ui.image requests without sharing API or Store concurrency slots.
type imageProxy struct {
	http  *http.Client
	slots chan struct{}
	now   func() time.Time
	disk  *cacheDisk
	work  *cacheWork

	mu              sync.Mutex
	epoch           uint64
	artLoaded       bool
	artwork         map[uint32]cachedArtwork
	artOrder        []uint32
	artworkInFlight map[uint32]*artworkFlight
	artPending      map[uint32]struct{}
	artPrewarm      cache.Batch
	artSave         cache.Batch
	cache           map[string]cachedImage
	order           []string // oldest first for LRU eviction
	bytes           int
	inFlight        map[string]*imageFlight
}

type cachedArtwork struct {
	art     appArtwork
	retryAt time.Time // set for negative metadata lookups
}

type artworkFlight struct {
	done chan struct{}
	art  appArtwork
}

type cachedImage struct {
	data      []byte
	mime      string
	fetchedAt time.Time
	miss      error
	retryAt   time.Time
}

type imageFlight struct {
	done chan struct{}
	img  *wire.UIImage
	err  error
}

func newImageProxy(baseClient *http.Client, now func() time.Time) *imageProxy {
	if now == nil {
		now = time.Now
	}
	var transport http.RoundTripper
	if baseClient != nil && baseClient.Transport != nil {
		transport = baseClient.Transport
		if st, ok := transport.(*steamTransport); ok {
			// Bypass the API/Store concurrency slots so artwork fetches never block data reads.
			transport = st.base
		}
	}
	if transport == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.TLSHandshakeTimeout = 5 * time.Second
		t.ResponseHeaderTimeout = imageReadTimeout
		t.IdleConnTimeout = 45 * time.Second
		transport = t
	}
	timeout := imageReadTimeout
	if baseClient != nil && baseClient.Timeout > 0 && baseClient.Timeout < timeout {
		timeout = baseClient.Timeout
	}
	return &imageProxy{
		http: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			// Never follow redirects to arbitrary hosts.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		slots:           make(chan struct{}, imageConcurrency),
		now:             now,
		artwork:         make(map[uint32]cachedArtwork),
		artworkInFlight: make(map[uint32]*artworkFlight),
		artPending:      make(map[uint32]struct{}),
		cache:           make(map[string]cachedImage),
		inFlight:        make(map[string]*imageFlight),
	}
}

type imageCandidates struct {
	urls    []string
	appID   uint32
	capsule bool
	ref     string
	epoch   uint64
}

func (p *imageProxy) resolveCandidates(ref string) (imageCandidates, bool) {
	if len(ref) == 0 || len(ref) > 128 {
		return imageCandidates{}, false
	}
	kind, value, _ := strings.Cut(ref, ":")
	switch kind {
	case refAppHeader, refAppCapsule:
		id, revision, versioned := strings.Cut(value, ":")
		if versioned {
			if hash, err := hex.DecodeString(revision); err != nil || len(hash) != 8 {
				return imageCandidates{}, false
			}
		}
		appID, ok := parseStrictAppID(id)
		if !ok {
			return imageCandidates{}, false
		}
		capsule := kind == refAppCapsule
		p.mu.Lock()
		p.syncLocked()
		storePath, epoch := p.artwork[appID].art.path(capsule), p.epoch
		p.mu.Unlock()
		candidates := imageCandidates{appID: appID, capsule: capsule, ref: kind + ":" + id, epoch: epoch}
		if storePath != "" {
			p.disk.Touch(artworkFile, epoch)
			candidates.urls = append(candidates.urls, assetCDNBase+"/"+storePath)
		}
		if path := standardCapsulePath(appID); capsule && path != storePath {
			candidates.urls = append(candidates.urls, assetCDNBase+"/"+path)
		}
		if path := standardHeaderPath(appID); path != storePath {
			candidates.urls = append(candidates.urls, assetCDNBase+"/"+path)
		}
		return candidates, true

	case refAppScreenshot:
		id, _, _ := strings.Cut(value, ":")
		appID, ok := parseStrictAppID(id)
		if !ok {
			return imageCandidates{}, false
		}
		p.mu.Lock()
		p.syncLocked()
		paths, epoch := p.artwork[appID].art.ScreenshotPaths, p.epoch
		p.mu.Unlock()
		for _, path := range paths {
			if path != "" && ref == appScreenshotRef(appID, path) {
				p.disk.Touch(artworkFile, epoch)
				return imageCandidates{ref: ref, epoch: epoch, urls: []string{assetCDNBase + "/" + path}}, true
			}
		}
		return imageCandidates{}, false

	case refAvatar:
		if !validAvatarHash(value) || value != strings.ToLower(value) {
			return imageCandidates{}, false
		}
		return imageCandidates{ref: ref, epoch: p.disk.Generation(), urls: []string{
			avatarCDNBase + "/" + value + "_full.jpg",
			avatarCDNBase + "/" + value + "_medium.jpg",
		}}, true

	default:
		return imageCandidates{}, false
	}
}

func parseStrictAppID(raw string) (uint32, bool) {
	if len(raw) == 0 || len(raw) > 10 || raw[0] == '0' {
		return 0, false
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || n == 0 {
		return 0, false
	}
	return uint32(n), true
}

func (c imageCandidates) cacheKey(target string) string {
	return c.ref + "/" + target
}

func (p *imageProxy) fetchCandidates(ctx context.Context, candidates imageCandidates) (cachedImage, string) {
	var lastErr error
	var saw404 bool
	key := candidates.cacheKey(candidates.urls[0])
	for _, target := range candidates.urls {
		data, mime, status, err := p.fetchOne(ctx, target)
		if err == nil {
			return cachedImage{data: data, mime: mime}, key
		}
		lastErr = err
		switch status {
		case http.StatusNotFound:
			saw404 = true
		case http.StatusGone:
		default:
			return cachedImage{miss: err}, ""
		}
	}
	if saw404 && candidates.appID != 0 && ctx.Err() == nil && !hashedCoverTarget(candidates.urls[0], candidates.appID) {
		fallbackCtx, cancel := context.WithTimeout(ctx, coverFallbackTimeout)
		defer cancel()
		art := p.fallbackArtwork(fallbackCtx, candidates)
		path := art.path(candidates.capsule)
		target := assetCDNBase + "/" + path
		if path != "" && !slices.Contains(candidates.urls, target) {
			key = candidates.cacheKey(target)
			if data, mime, _, err := p.fetchOne(fallbackCtx, target); err == nil {
				return cachedImage{data: data, mime: mime}, key
			}
		}
	}
	if candidates.appID == 0 || ctx.Err() != nil {
		key = ""
	}
	return cachedImage{miss: lastErr}, key
}

func (p *imageProxy) fetchOne(ctx context.Context, target string) ([]byte, string, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil || req.URL.Scheme != "https" || req.URL.User != nil ||
		(req.URL.Host != assetCDNHost && req.URL.Host != avatarCDNHost) {
		return nil, "", 0, invalid("Invalid Steam image target.")
	}
	req.Header.Set("Accept", "image/webp,image/jpeg,image/png,image/gif")

	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return nil, "", 0, &ext.Error{Code: string(sanitizeError(ctx.Err())), Message: "Steam artwork request timed out."}
	}

	resp, err := p.http.Do(req)
	if err != nil {
		issue := sanitizeError(err)
		if issue == problemTimeout {
			p.http.CloseIdleConnections()
		}
		return nil, "", 0, &ext.Error{Code: string(issue), Message: "Steam artwork is temporarily unavailable."}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		code := "unavailable"
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			code = "not_found"
		}
		return nil, "", resp.StatusCode, &ext.Error{Code: code, Message: "Steam artwork is unavailable."}
	}
	if resp.ContentLength > maxImageBytes {
		return nil, "", resp.StatusCode, &ext.Error{Code: "too_large", Message: "Steam artwork exceeds size limit."}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, "", resp.StatusCode, &ext.Error{Code: string(sanitizeError(err)), Message: "Steam artwork could not be read."}
	}
	if len(data) == 0 || len(data) > maxImageBytes {
		return nil, "", resp.StatusCode, &ext.Error{Code: "too_large", Message: "Steam artwork exceeds size limit."}
	}
	checked, err := wire.CheckImage(ext.Image("", data, imageMaxAge))
	if err != nil {
		return nil, "", resp.StatusCode, &ext.Error{Code: "invalid_image", Message: "Steam returned an unsupported image."}
	}
	return checked.Data, checked.Mime, resp.StatusCode, nil
}

func (a *app) image(ctx context.Context, r *ext.ImageRequest) (*wire.UIImage, error) {
	if isMahjongImageRef(r.Ref) {
		return a.serveMahjongImage(r.Ref)
	}
	if a.images == nil {
		return nil, &ext.Error{Code: "unavailable", Message: "Steam artwork is unavailable."}
	}
	return a.images.serve(ctx, r.Ref)
}

func playerAvatar(p *player, fallbackName string) *wire.Avatar {
	initials := avatarInitials(fallbackName)
	var ref string
	if p != nil {
		ref = avatarRef(p.AvatarHash)
	}
	if ref == "" && initials == "" {
		initials = "S"
	}
	return &wire.Avatar{Ref: ref, Text: initials}
}

// avatarInitials produces 1 to 2 runes suitable for wire.Avatar.Text (maxLength 2).
func avatarInitials(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "S"
	}
	words := strings.Fields(name)
	if len(words) >= 2 {
		r1, ok1 := firstVisibleRune(words[0])
		r2, ok2 := firstVisibleRune(words[1])
		if ok1 && ok2 && r1 <= unicode.MaxASCII && r2 <= unicode.MaxASCII {
			return string([]rune{unicode.ToUpper(r1), unicode.ToUpper(r2)})
		}
	}
	if r, ok := firstVisibleRune(name); ok {
		return string(unicode.ToUpper(r))
	}
	return "S"
}

func firstVisibleRune(s string) (rune, bool) {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r, true
		}
	}
	for _, r := range s {
		if !unicode.IsSpace(r) && !unicode.IsControl(r) {
			return r, true
		}
	}
	return 0, false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			if maxRunes > 1 {
				// Step back one rune to make room for an ellipsis when possible.
				prev := 0
				k := 0
				for j := range s {
					if k == maxRunes-1 {
						prev = j
						break
					}
					k++
				}
				return strings.TrimSpace(s[:prev]) + "…"
			}
			return s[:i]
		}
		n++
	}
	return s
}
