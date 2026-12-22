package extmgr

// Cross-machine encrypted browser cookie sync:
//   - Route: POST /api/v1/machines/{mid}/browser/cookies/sync
//   - Strictly gated by byOwnDevice(r.Context()): never exposed to the assistant, MCP tools, CLI pairing tokens,
//     extensions, watches, or agents.
//   - Uses an ephemeral in-memory AES-256-GCM relay with a random per-Hub 256-bit key, a fresh 12-byte GCM nonce per
//     transfer, unambiguous structured AAD binding (token, source, target, sites), and a hard max TTL of 10 minutes.
//   - Entries are deleted and zeroized immediately upon completion or error; cookies are never persisted to disk or DB,
//     and neither cookie values nor cookie names are ever logged.
//   - The Hub strictly validates requested sites (rejecting wildcards, control chars, malformed labels, and public
//     suffixes) AND re-verifies every exported cookie's domain, count, and value size before sealing or importing.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	maxCookieSyncBody       = 64 << 10 // request body only carries source_machine_id and site names
	maxCookieSyncTTL        = 10 * time.Minute
	maxCookieSyncEntries    = 64
	maxCookieSyncBytes      = 32 << 20
	maxCookieSyncSites      = 100
	maxCookieSyncCount      = 20000
	maxCookieSyncValueBytes = 8192
)

type cookieSyncEntry struct {
	nonce      []byte
	ciphertext []byte
	expiresAt  time.Time
}

type cookieSyncAAD struct {
	Token  string   `json:"t"`
	Source string   `json:"s"`
	Target string   `json:"d"`
	Sites  []string `json:"sites"`
}

func buildCookieSyncAAD(tok, src, dst string, sites []string) []byte {
	raw, _ := json.Marshal(cookieSyncAAD{Token: tok, Source: src, Target: dst, Sites: sites})
	return raw
}

type cookieSyncVault struct {
	mu         sync.Mutex
	key        []byte
	entries    map[string]*cookieSyncEntry
	totalBytes int
	now        func() time.Time
}

func (v *cookieSyncVault) clock() time.Time {
	if v.now != nil {
		return v.now()
	}
	return time.Now()
}

func (v *cookieSyncVault) ensureKeyLocked() error {
	if len(v.key) == 32 {
		return nil
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return fmt.Errorf("init cookie sync key: %w", err)
	}
	v.key = k
	if v.entries == nil {
		v.entries = map[string]*cookieSyncEntry{}
	}
	return nil
}

func (v *cookieSyncVault) purgeExpiredLocked(now time.Time) {
	for tok, e := range v.entries {
		if !now.Before(e.expiresAt) {
			v.dropLocked(tok, e)
		}
	}
}

func (v *cookieSyncVault) dropLocked(tok string, e *cookieSyncEntry) {
	if e != nil {
		v.totalBytes -= len(e.ciphertext) + len(e.nonce)
		if v.totalBytes < 0 {
			v.totalBytes = 0
		}
		clear(e.nonce)
		clear(e.ciphertext)
	}
	delete(v.entries, tok)
}

func (v *cookieSyncVault) seal(plaintext []byte, src, dst string, sites []string, ttl time.Duration) (string, error) {
	if ttl <= 0 || ttl > maxCookieSyncTTL {
		ttl = maxCookieSyncTTL
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.clock()
	v.purgeExpiredLocked(now)
	if err := v.ensureKeyLocked(); err != nil {
		return "", err
	}
	if len(v.entries) >= maxCookieSyncEntries {
		return "", errors.New("too many concurrent browser cookie sync transfers; try again shortly")
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	// Check exact ciphertext + nonce byte budget BEFORE allocating or sealing plaintext.
	need := len(plaintext) + gcm.Overhead() + gcm.NonceSize()
	if need < 0 || v.totalBytes+need > maxCookieSyncBytes {
		return "", errors.New("browser cookie sync buffer is full; try again shortly")
	}
	tokBytes := make([]byte, 16)
	if _, err := rand.Read(tokBytes); err != nil {
		return "", fmt.Errorf("generate cookie sync token: %w", err)
	}
	tok := hex.EncodeToString(tokBytes)
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate cookie sync nonce: %w", err)
	}
	aad := buildCookieSyncAAD(tok, src, dst, sites)
	ct := gcm.Seal(nil, nonce, plaintext, aad)
	v.entries[tok] = &cookieSyncEntry{
		nonce:      nonce,
		ciphertext: ct,
		expiresAt:  now.Add(ttl),
	}
	v.totalBytes += len(ct) + len(nonce)
	return tok, nil
}

func (v *cookieSyncVault) open(tok, src, dst string, sites []string) ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.clock()
	v.purgeExpiredLocked(now)
	e, ok := v.entries[tok]
	if !ok {
		return nil, errors.New("cookie sync payload expired or unavailable")
	}
	if !now.Before(e.expiresAt) {
		v.dropLocked(tok, e)
		return nil, errors.New("cookie sync payload expired")
	}
	block, err := aes.NewCipher(v.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	aad := buildCookieSyncAAD(tok, src, dst, sites)
	plain, err := gcm.Open(nil, e.nonce, e.ciphertext, aad)
	if err != nil {
		return nil, errors.New("cookie sync decryption failed")
	}
	return plain, nil
}

func (v *cookieSyncVault) delete(tok string) {
	if tok == "" {
		return
	}
	v.mu.Lock()
	if e, ok := v.entries[tok]; ok {
		v.dropLocked(tok, e)
	}
	v.mu.Unlock()
}

func (v *cookieSyncVault) size() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.entries)
}

func isStrictSyncDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		ch := label[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9')
		if !isAlphaNum && !(ch == '-' && i > 0 && i < len(label)-1) {
			return false
		}
	}
	return true
}

// validateSyncSites strictly validates every requested site, failing closed on empty, wildcard, control-char,
// malformed-label, or bare public-suffix entries.
func validateSyncSites(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, errors.New("at least one valid site is required")
	}
	if len(in) > maxCookieSyncSites {
		return nil, fmt.Errorf("at most %d sites may be synced at once", maxCookieSyncSites)
	}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		if raw == "" || strings.TrimSpace(raw) != raw {
			return nil, fmt.Errorf("invalid site %q", raw)
		}
		for i := 0; i < len(raw); i++ {
			if raw[i] < 0x20 || raw[i] == 0x7f {
				return nil, fmt.Errorf("invalid control character in site %q", raw)
			}
		}
		if strings.HasPrefix(raw, "..") || strings.HasSuffix(raw, ".") {
			return nil, fmt.Errorf("invalid site %q", raw)
		}
		host := strings.ToLower(strings.TrimPrefix(raw, "."))
		if host == "" || len(host) > 253 || strings.Contains(host, "..") {
			return nil, fmt.Errorf("invalid site %q", raw)
		}
		labels := strings.Split(host, ".")
		if len(labels) < 2 {
			return nil, fmt.Errorf("site %q must be a registrable domain", raw)
		}
		for _, lbl := range labels {
			if !isStrictSyncDNSLabel(lbl) {
				return nil, fmt.Errorf("invalid domain label in site %q", raw)
			}
		}
		reg, err := publicsuffix.EffectiveTLDPlusOne(host)
		if err != nil || reg == "" {
			return nil, fmt.Errorf("site %q is a public suffix or not registrable", raw)
		}
		if !slices.Contains(out, reg) {
			out = append(out, reg)
		}
	}
	return out, nil
}

// verifyExportedCookiesScope enforces Hub-side fail-closed verification of every cookie returned by the source node
// BEFORE sealing or forwarding to the target machine.
func verifyExportedCookiesScope(cookies []proto.BrowserCookie, allowedSites []string) error {
	if len(cookies) > maxCookieSyncCount {
		return fmt.Errorf("source machine returned more than %d cookies", maxCookieSyncCount)
	}
	allowed := make(map[string]bool, len(allowedSites))
	for _, s := range allowedSites {
		allowed[s] = true
	}
	for _, c := range cookies {
		if c.Name == "" || len(c.Value) > maxCookieSyncValueBytes {
			return errors.New("source machine returned an invalid or oversized cookie")
		}
		rawDomain := strings.TrimSpace(c.Domain)
		if rawDomain == "" || strings.HasPrefix(rawDomain, "..") || strings.HasSuffix(rawDomain, ".") {
			return errors.New("source machine returned a cookie with an invalid domain")
		}
		host := strings.ToLower(strings.TrimPrefix(rawDomain, "."))
		if host == "" || len(host) > 253 || strings.Contains(host, "..") {
			return errors.New("source machine returned a cookie with an invalid domain")
		}
		labels := strings.Split(host, ".")
		if len(labels) < 2 {
			return errors.New("source machine returned a cookie outside the requested sites")
		}
		for _, lbl := range labels {
			if !isStrictSyncDNSLabel(lbl) {
				return errors.New("source machine returned a cookie with an invalid domain label")
			}
		}
		reg, err := publicsuffix.EffectiveTLDPlusOne(host)
		if err != nil || reg == "" || !allowed[reg] {
			return errors.New("source machine returned a cookie outside the requested sites")
		}
	}
	return nil
}

func wipeBrowserCookies(cs []proto.BrowserCookie) {
	for i := range cs {
		cs[i] = proto.BrowserCookie{}
	}
}

// syncBrowserCookies: POST /api/v1/machines/{mid}/browser/cookies/sync
// Body: {"source_machine_id": "<src>", "sites": ["example.com"]}
func (h *Manager) syncBrowserCookies(w http.ResponseWriter, r *http.Request, dst *Machine) {
	if !byOwnDevice(r.Context()) {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-browser_cookies.err_forbidden"))
		return
	}
	var in struct {
		SourceMachineID string   `json:"source_machine_id"`
		Sites           []string `json:"sites"`
	}
	if err := decodeJSONBody(w, r, &in, maxCookieSyncBody); err != nil {
		writeBodyErr(w, err, i18n.Err("hub-browser_cookies.err_bad_cookies"))
		return
	}
	srcID := strings.TrimSpace(in.SourceMachineID)
	if srcID == "" {
		writeErr(w, http.StatusBadRequest, errors.New("source_machine_id is required"))
		return
	}
	if srcID == dst.cfg.ID {
		writeErr(w, http.StatusBadRequest, errors.New("source_machine_id must differ from the target machine"))
		return
	}
	sites, err := validateSyncSites(in.Sites)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}

	if b := h.browserOf(dst); b == nil || !b.Enabled {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-browser_cookies.err_off"))
		return
	}
	if !dst.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_offline"))
		return
	}
	src := h.localMachine(srcID)
	if src == nil {
		writeErr(w, http.StatusNotFound, errors.New("unknown source machine"))
		return
	}
	if sb := h.browserOf(src); sb == nil || !sb.Enabled {
		writeErr(w, http.StatusNotFound, i18n.Err("hub-browser_cookies.err_off"))
		return
	}
	if !src.isOnline() {
		writeErr(w, http.StatusConflict, i18n.Err("hub-browser_cookies.err_offline"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute+15*time.Second)
	defer cancel()

	var exported proto.BrowserCookieExport
	if err := src.callBuiltin(ctx, "browser.cookies.export", map[string]any{"sites": sites}, &exported); err != nil {
		if strings.Contains(err.Error(), "unknown method") {
			err = i18n.Err("hub-browser_cookies.err_outdated")
		}
		writeErr(w, http.StatusConflict, err)
		return
	}
	if err := verifyExportedCookiesScope(exported.Cookies, sites); err != nil {
		wipeBrowserCookies(exported.Cookies)
		exported.Cookies = nil
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	exportedCount := len(exported.Cookies)

	var out proto.BrowserCookies
	if exportedCount == 0 {
		if err := dst.callBuiltin(ctx, "browser.cookies.list", map[string]any{}, &out); err != nil {
			if strings.Contains(err.Error(), "unknown method") {
				err = i18n.Err("hub-browser_cookies.err_outdated")
			}
			writeErr(w, http.StatusConflict, err)
			return
		}
	} else {
		plain, err := json.Marshal(exported.Cookies)
		wipeBrowserCookies(exported.Cookies)
		exported.Cookies = nil
		if err != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("failed to prepare cookie sync payload"))
			return
		}
		tok, err := h.cookieSync.seal(plain, src.cfg.ID, dst.cfg.ID, sites, maxCookieSyncTTL)
		clear(plain)
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		defer h.cookieSync.delete(tok)

		decrypted, err := h.cookieSync.open(tok, src.cfg.ID, dst.cfg.ID, sites)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		var toImport []proto.BrowserCookie
		unmarshalErr := json.Unmarshal(decrypted, &toImport)
		clear(decrypted)
		if unmarshalErr != nil {
			writeErr(w, http.StatusInternalServerError, errors.New("failed to decode cookie sync payload"))
			return
		}
		importErr := dst.callBuiltin(ctx, "browser.cookies.import", map[string]any{"cookies": toImport}, &out)
		wipeBrowserCookies(toImport)
		toImport = nil
		if importErr != nil {
			if strings.Contains(importErr.Error(), "unknown method") {
				importErr = i18n.Err("hub-browser_cookies.err_outdated")
			}
			writeErr(w, http.StatusConflict, importErr)
			return
		}
	}

	h.logf("[%s -> %s] browser cookies sync by %s: sites=%s exported=%d imported=%d skipped=%d",
		src.cfg.ID, dst.cfg.ID, principalOf(r.Context()).Name, strings.Join(sites, ","), exportedCount, out.Imported, out.Skipped)
	if out.Sites == nil {
		out.Sites = []proto.BrowserCookieSite{}
	}
	writeJSON(w, out)
}
