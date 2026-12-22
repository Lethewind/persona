package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"unicode"
)

const (
	connectorID         = "hpcmail"
	defaultWaitTimeout  = 25
	minWaitTimeout      = 5
	maxWaitTimeout      = 50
	defaultBackfill     = 10
	maxBackfill         = 50
	defaultMaxAttach    = 10 * 1024 * 1024
	minMaxAttach        = 1024
	maxMaxAttach        = 25 * 1024 * 1024
	maxIsolationEntries = 20
	strategyLatestOnly  = "latest_only"
	strategyRecentWin   = "recent_window"
)

type config struct {
	TriageRules           string   `json:"triage_rules"`
	BaseURL               string   `json:"base_url"`
	AllowedAddresses      []string `json:"allowed_addresses"`
	AllowedDomains        []string `json:"allowed_domains"`
	IncludeShared         bool     `json:"include_shared"`
	InitialSyncStrategy   string   `json:"initial_sync_strategy"`
	InitialBackfillLimit  int      `json:"initial_backfill_limit"`
	WaitTimeoutSeconds    int      `json:"wait_timeout_seconds"`
	MaxAttachmentBytes    int64    `json:"max_attachment_bytes"`
	RedactSensitiveFields *bool    `json:"redact_sensitive_fields"`
}

type normalizedConfig struct {
	BaseURL               string
	AllowedAddresses      []string
	AllowedDomains        []string
	IncludeShared         bool
	InitialSyncStrategy   string
	InitialBackfillLimit  int
	WaitTimeoutSeconds    int
	MaxAttachmentBytes    int64
	RedactSensitiveFields bool
}

func (c config) normalize(allowLoopbackHTTP bool) (normalizedConfig, error) {
	out := normalizedConfig{
		IncludeShared:         c.IncludeShared,
		InitialSyncStrategy:   strategyLatestOnly,
		InitialBackfillLimit:  defaultBackfill,
		WaitTimeoutSeconds:    defaultWaitTimeout,
		MaxAttachmentBytes:    defaultMaxAttach,
		RedactSensitiveFields: true,
	}
	if c.RedactSensitiveFields != nil {
		out.RedactSensitiveFields = *c.RedactSensitiveFields
	}
	if raw := strings.TrimSpace(c.BaseURL); raw != "" {
		base, err := validateBaseURL(raw, allowLoopbackHTTP)
		if err != nil {
			return normalizedConfig{}, err
		}
		out.BaseURL = base
	}
	addrs, err := normalizeAddresses(c.AllowedAddresses)
	if err != nil {
		return normalizedConfig{}, err
	}
	out.AllowedAddresses = addrs

	domains, err := normalizeDomains(c.AllowedDomains)
	if err != nil {
		return normalizedConfig{}, err
	}
	out.AllowedDomains = domains

	switch strings.TrimSpace(c.InitialSyncStrategy) {
	case "", strategyLatestOnly:
		out.InitialSyncStrategy = strategyLatestOnly
	case strategyRecentWin:
		out.InitialSyncStrategy = strategyRecentWin
	default:
		return normalizedConfig{}, fmt.Errorf("unsupported initial_sync_strategy %q", c.InitialSyncStrategy)
	}
	if c.InitialBackfillLimit != 0 {
		if c.InitialBackfillLimit < 1 || c.InitialBackfillLimit > maxBackfill {
			return normalizedConfig{}, fmt.Errorf("initial_backfill_limit must be between 1 and %d", maxBackfill)
		}
		out.InitialBackfillLimit = c.InitialBackfillLimit
	}
	if c.WaitTimeoutSeconds != 0 {
		if c.WaitTimeoutSeconds < minWaitTimeout || c.WaitTimeoutSeconds > maxWaitTimeout {
			return normalizedConfig{}, fmt.Errorf("wait_timeout_seconds must be between %d and %d", minWaitTimeout, maxWaitTimeout)
		}
		out.WaitTimeoutSeconds = c.WaitTimeoutSeconds
	}
	if c.MaxAttachmentBytes != 0 {
		if c.MaxAttachmentBytes < minMaxAttach || c.MaxAttachmentBytes > maxMaxAttach {
			return normalizedConfig{}, fmt.Errorf("max_attachment_bytes must be between %d and %d", minMaxAttach, maxMaxAttach)
		}
		out.MaxAttachmentBytes = c.MaxAttachmentBytes
	}
	return out, nil
}

// validateBaseURL requires an HTTPS origin with no credentials/query/path and rejects loopback hosts in production.
func validateBaseURL(raw string, allowLoopbackHTTP bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("base_url is required")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return "", errors.New("base_url must not contain whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", errors.New("base_url must be a valid absolute URL")
	}
	if u.User != nil {
		return "", errors.New("base_url must not include embedded credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("base_url must not include query parameters or fragments")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errors.New("base_url must include a host")
	}
	if !allowLoopbackHTTP && isLoopbackOrLocalHost(host) {
		return "", errors.New("base_url must not use localhost or loopback addresses")
	}
	if u.Scheme != "https" {
		if !(allowLoopbackHTTP && u.Scheme == "http" && isLoopbackOrLocalHost(host)) {
			return "", errors.New("base_url must use https://")
		}
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	if path != "" && path != "/" {
		return "", errors.New("base_url must be the site origin without a path suffix")
	}
	u.Path = ""
	u.RawPath = ""
	return strings.TrimRight(u.String(), "/"), nil
}

func isLoopbackOrLocalHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func validateAPIKey(raw string) (string, error) {
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", errors.New("api_key is required")
	}
	if strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", errors.New("api_key must not contain whitespace or control characters")
	}
	if len(key) < 12 || len(key) > 512 {
		return "", errors.New("api_key length is out of bounds")
	}
	if !strings.HasPrefix(key, "hpcm_") {
		return "", errors.New("api_key must start with hpcm_")
	}
	return key, nil
}

func normalizeAddresses(list []string) ([]string, error) {
	if len(list) > maxIsolationEntries {
		return nil, fmt.Errorf("allowed_addresses supports at most %d addresses", maxIsolationEntries)
	}
	var out []string
	seen := make(map[string]struct{}, len(list))
	for _, raw := range list {
		addr, err := normalizeEmailAddress(raw)
		if err != nil {
			return nil, fmt.Errorf("allowed_addresses: %w", err)
		}
		if _, ok := seen[addr]; ok {
			continue
		}
		seen[addr] = struct{}{}
		out = append(out, addr)
	}
	slices.Sort(out)
	return out, nil
}

func normalizeEmailAddress(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "<>\"'()[]\\,;:\r\n\t ") {
		return "", fmt.Errorf("invalid email address %q", raw)
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil || parsed.Name != "" || parsed.Address != trimmed {
		return "", fmt.Errorf("invalid email address %q", raw)
	}
	parts := strings.Split(trimmed, "@")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("invalid email address %q", raw)
	}
	domain, err := normalizeDomain(parts[1])
	if err != nil {
		return "", err
	}
	return strings.ToLower(parts[0]) + "@" + domain, nil
}

func normalizeDomains(list []string) ([]string, error) {
	if len(list) > maxIsolationEntries {
		return nil, fmt.Errorf("allowed_domains supports at most %d domains", maxIsolationEntries)
	}
	var out []string
	seen := make(map[string]struct{}, len(list))
	for _, raw := range list {
		d, err := normalizeDomain(raw)
		if err != nil {
			return nil, fmt.Errorf("allowed_domains: %w", err)
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	slices.Sort(out)
	return out, nil
}

func normalizeDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(raw, "@")))
	if d == "" || len(d) > 253 || !strings.Contains(d, ".") || strings.ContainsAny(d, "/\\:@ \t\r\n") {
		return "", fmt.Errorf("invalid domain %q", raw)
	}
	labels := strings.Split(d, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return "", fmt.Errorf("invalid domain %q", raw)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("invalid domain %q", raw)
		}
		for _, r := range label {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
				return "", fmt.Errorf("invalid domain %q", raw)
			}
		}
	}
	return d, nil
}

type isolationPolicy struct {
	AllowedAddresses []string
	AllowedDomains   []string
	IncludeShared    bool
	OwnedKnown       bool
	KeyMailboxIDs    []int64
	KeyDomains       []string
	KeyMailboxAddrs  map[string]struct{}
	OwnedAddresses   map[string]struct{}
	SharedOnly       map[string]struct{}
}

func newIsolationPolicy(cfg normalizedConfig, me *meData, ownedKnown bool, owned []mailbox, shared []mailbox) isolationPolicy {
	p := isolationPolicy{
		AllowedAddresses: slices.Clone(cfg.AllowedAddresses),
		AllowedDomains:   slices.Clone(cfg.AllowedDomains),
		IncludeShared:    cfg.IncludeShared,
		OwnedKnown:       ownedKnown,
		KeyMailboxAddrs:  make(map[string]struct{}),
		OwnedAddresses:   make(map[string]struct{}),
		SharedOnly:       make(map[string]struct{}),
	}
	if me != nil {
		idSet := make(map[int64]struct{}, len(me.Key.AllowedMailboxIDs))
		for _, id := range me.Key.AllowedMailboxIDs {
			if id <= 0 {
				continue
			}
			if _, ok := idSet[id]; ok {
				continue
			}
			idSet[id] = struct{}{}
			p.KeyMailboxIDs = append(p.KeyMailboxIDs, id)
		}
		slices.Sort(p.KeyMailboxIDs)

		domSet := make(map[string]struct{}, len(me.Key.AllowedDomains))
		for _, d := range me.Key.AllowedDomains {
			if nd, err := normalizeDomain(d); err == nil {
				if _, ok := domSet[nd]; !ok {
					domSet[nd] = struct{}{}
					p.KeyDomains = append(p.KeyDomains, nd)
				}
			}
		}
		slices.Sort(p.KeyDomains)
	}
	if !ownedKnown {
		return p
	}
	keyIDMap := make(map[int64]struct{}, len(p.KeyMailboxIDs))
	for _, id := range p.KeyMailboxIDs {
		keyIDMap[id] = struct{}{}
	}
	for _, m := range owned {
		addr := strings.ToLower(strings.TrimSpace(m.Address))
		if addr == "" {
			continue
		}
		p.OwnedAddresses[addr] = struct{}{}
		if _, ok := keyIDMap[m.effectiveID()]; ok {
			p.KeyMailboxAddrs[addr] = struct{}{}
		}
	}
	for _, m := range shared {
		addr := strings.ToLower(strings.TrimSpace(m.Address))
		if addr == "" {
			continue
		}
		if _, isOwned := p.OwnedAddresses[addr]; !isOwned {
			p.SharedOnly[addr] = struct{}{}
		}
		if p.IncludeShared {
			if _, ok := keyIDMap[m.effectiveID()]; ok {
				p.KeyMailboxAddrs[addr] = struct{}{}
			}
		}
	}
	return p
}

// canDetermineScope enforces that include_shared=false takes priority over explicit allowlists:
// when shared mailboxes are excluded, mailbox.read is required to prove address ownership.
func (p isolationPolicy) canDetermineScope() bool {
	return p.OwnedKnown || p.IncludeShared
}

func (p isolationPolicy) scopeError() error {
	return errors.New("mailbox.read API key scope is required to verify mailbox ownership when include_shared is false (or enable include_shared)")
}

// allowsKeyScope follows upstream union semantics: an address passes if it matches KeyDomains OR KeyMailboxIDs.
func (p isolationPolicy) allowsKeyScope(addr, domain string) bool {
	if len(p.KeyDomains) == 0 && len(p.KeyMailboxIDs) == 0 {
		return true
	}
	// Numeric KeyMailboxIDs cannot be mapped client-side without mailbox.read; rely on server authorization.
	if !p.OwnedKnown && len(p.KeyMailboxIDs) > 0 {
		return true
	}
	if slices.Contains(p.KeyDomains, domain) {
		return true
	}
	if _, ok := p.KeyMailboxAddrs[addr]; ok {
		return true
	}
	return false
}

func (p isolationPolicy) allowsAddress(addr string) bool {
	if !p.canDetermineScope() {
		return false
	}
	norm := strings.ToLower(strings.TrimSpace(addr))
	if norm == "" {
		return false
	}
	if p.OwnedKnown {
		_, isOwned := p.OwnedAddresses[norm]
		_, isShared := p.SharedOnly[norm]
		if !p.IncludeShared && !isOwned {
			return false
		}
		if p.IncludeShared && !isOwned && !isShared {
			return false
		}
	}
	if len(p.AllowedAddresses) > 0 && !slices.Contains(p.AllowedAddresses, norm) {
		return false
	}
	domain := addressDomain(norm)
	if len(p.AllowedDomains) > 0 && !slices.Contains(p.AllowedDomains, domain) {
		return false
	}
	return p.allowsKeyScope(norm, domain)
}

func (p isolationPolicy) allowsDomain(domain string) bool {
	if !p.canDetermineScope() {
		return false
	}
	norm, err := normalizeDomain(domain)
	if err != nil {
		return false
	}
	if len(p.AllowedDomains) > 0 && !slices.Contains(p.AllowedDomains, norm) {
		return false
	}
	if len(p.AllowedAddresses) > 0 {
		matched := false
		for _, a := range p.AllowedAddresses {
			if addressDomain(a) == norm {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if len(p.KeyDomains) > 0 || len(p.KeyMailboxIDs) > 0 {
		if !p.OwnedKnown && len(p.KeyMailboxIDs) > 0 {
			return true
		}
		if !slices.Contains(p.KeyDomains, norm) {
			matchedAddr := false
			for addr := range p.KeyMailboxAddrs {
				if addressDomain(addr) == norm {
					matchedAddr = true
					break
				}
			}
			if !matchedAddr {
				return false
			}
		}
	}
	return true
}

// waitServerFilter emits a query filter for /v1/messages/wait only when the filter scope is fixed.
func (p isolationPolicy) waitServerFilter() (addresses []string, domain string) {
	if len(p.AllowedAddresses) > 0 {
		for _, a := range p.AllowedAddresses {
			if p.allowsAddress(a) {
				addresses = append(addresses, a)
			}
		}
		return addresses, ""
	}
	if len(p.AllowedDomains) == 1 {
		return nil, p.AllowedDomains[0]
	}
	if len(p.AllowedDomains) == 0 && len(p.KeyDomains) == 1 && len(p.KeyMailboxIDs) == 0 {
		return nil, p.KeyDomains[0]
	}
	return nil, ""
}

func (p isolationPolicy) activeAddresses() []string {
	if !p.canDetermineScope() {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(addr string) {
		if _, ok := seen[addr]; ok || !p.allowsAddress(addr) {
			return
		}
		seen[addr] = struct{}{}
		out = append(out, addr)
	}
	for _, a := range p.AllowedAddresses {
		add(a)
	}
	if p.OwnedKnown {
		for a := range p.OwnedAddresses {
			add(a)
		}
		if p.IncludeShared {
			for a := range p.SharedOnly {
				add(a)
			}
		}
	}
	slices.Sort(out)
	return out
}

func (p isolationPolicy) scopeKey() string {
	var b strings.Builder
	b.WriteString("addr=")
	b.WriteString(strings.Join(p.AllowedAddresses, ","))
	b.WriteString("|dom=")
	b.WriteString(strings.Join(p.AllowedDomains, ","))
	if p.IncludeShared {
		b.WriteString("|shared=1")
	} else {
		b.WriteString("|shared=0")
	}
	if p.OwnedKnown {
		b.WriteString("|ownedknown=1")
	} else {
		b.WriteString("|ownedknown=0")
	}
	if len(p.KeyMailboxIDs) > 0 {
		b.WriteString("|kbox=")
		for i, id := range p.KeyMailboxIDs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(fmt.Sprintf("%d", id))
		}
	}
	if len(p.KeyDomains) > 0 {
		b.WriteString("|kdom=")
		b.WriteString(strings.Join(p.KeyDomains, ","))
	}
	return b.String()
}

// accountScopeFingerprint always hashes the API key alongside user/key IDs, normalized scopes, and isolation rules
// so rotating keys or shrinking permissions on the same account never reuses stale cursors or Inbox caches.
func accountScopeFingerprint(baseURL string, me *meData, apiKey string, policy isolationPolicy) string {
	h := sha256.New()
	h.Write([]byte(strings.TrimRight(strings.ToLower(baseURL), "/")))
	h.Write([]byte("|"))
	kh := sha256.Sum256([]byte(apiKey))
	h.Write([]byte("keyhash:" + hex.EncodeToString(kh[:]) + "|"))
	if me != nil {
		if me.User.ID > 0 {
			h.Write([]byte(fmt.Sprintf("user:%d|", me.User.ID)))
		}
		if me.Key.ID > 0 {
			h.Write([]byte(fmt.Sprintf("keyid:%d|", me.Key.ID)))
		}
		if scopes := me.Key.normalizedScopes(); len(scopes) > 0 {
			h.Write([]byte("scopes:" + strings.Join(scopes, ",") + "|"))
		}
	}
	h.Write([]byte(policy.scopeKey()))
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

func addressDomain(addr string) string {
	if i := strings.LastIndex(addr, "@"); i >= 0 {
		return strings.ToLower(strings.TrimSpace(addr[i+1:]))
	}
	return ""
}
