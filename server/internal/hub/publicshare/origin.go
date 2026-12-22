package publicshare

import (
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// CanonicalOrigin validates and canonicalizes an HTTP(S) origin: lowercase host,
// default ports stripped and IPv6 bracketed. It returns "" for anything that is
// not a single canonical origin (userinfo, path, query, fragment, backslashes,
// whitespace or an out-of-range port).
func CanonicalOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(u.Host, "\\ \t\r\n") {
		return ""
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	port := 0
	if rawPort := u.Port(); rawPort != "" {
		var ok bool
		port, ok = parsePort(rawPort)
		if !ok {
			return ""
		}
	}
	host := hostname
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != 0 && !((u.Scheme == "http" && port == 80) || (u.Scheme == "https" && port == 443)) {
		host += ":" + strconv.Itoa(port)
	}
	return u.Scheme + "://" + host
}

// MatchesOriginHost reports whether the request's Host header canonicalizes to origin.
func MatchesOriginHost(r *http.Request, origin string) bool {
	if r == nil {
		return false
	}
	canon := CanonicalOrigin(origin)
	if canon == "" {
		return false
	}
	scheme, _, ok := strings.Cut(canon, "://")
	if !ok {
		return false
	}
	return CanonicalOrigin(scheme+"://"+r.Host) == canon
}

// PublicIP classifies a literal IP address as reachable on the public internet:
// it rejects loopback, RFC1918/ULA private, CGNAT (RFC 6598), link-local and
// unspecified addresses. The returned address is unmapped.
func PublicIP(ip netip.Addr) (netip.Addr, bool) {
	ip = ip.Unmap()
	addr := ip.WithZone("")
	if !addr.IsValid() || addr.IsPrivate() || sharedCarrier.Contains(addr) || addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() || addr.IsUnspecified() {
		return netip.Addr{}, false
	}
	return ip, true
}

// sharedCarrier is 100.64.0.0/10 (RFC 6598), the CGNAT range many VPNs hand out.
var sharedCarrier = netip.MustParsePrefix("100.64.0.0/10")

// IsPublicOrigin reports whether raw is a canonical HTTP(S) origin reachable from
// the internet (not a loopback, RFC1918/ULA private, CGNAT/VPN, link-local, or
// local-only hostname).
func IsPublicOrigin(raw string) bool {
	origin := CanonicalOrigin(raw)
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return false
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.Zone() != "" {
			return false
		}
		_, ok := PublicIP(ip)
		return ok && ip.IsGlobalUnicast()
	}
	if host == "localhost" || !strings.Contains(host, ".") || strings.HasPrefix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	for _, suffix := range []string{".localhost", ".local", ".home.arpa", ".internal", ".lan", ".localdomain", ".invalid"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	return true
}

// PublicURLOrigin parses an explicit http:// or https:// address whose path is empty or "/".
func PublicURLOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.Contains(raw, "://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return ""
	}
	return CanonicalOrigin(u.Scheme + "://" + u.Host)
}

// NormalizeSiteInput accepts what a person types: surrounding spaces, a missing scheme
// (https) and one trailing slash; the result is then held to CanonicalOrigin.
func NormalizeSiteInput(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	if u, err := url.Parse(raw); err == nil && u.Path == "/" && u.RawQuery == "" && u.Fragment == "" {
		raw = strings.TrimSuffix(raw, "/")
	}
	return raw
}

// RankOrigin orders candidate sharing origins for default selection: HTTPS, a
// non-IP hostname and a local configured origin rank lower (preferred).
func RankOrigin(origin string, local bool) int {
	u, err := url.Parse(origin)
	if err != nil {
		return 1 << 20
	}
	_, ipErr := netip.ParseAddr(u.Hostname())
	isIP := ipErr == nil
	rank := 0
	if u.Scheme != "https" {
		rank += 4
	}
	if isIP {
		rank += 2
	}
	if !local {
		rank++
	}
	return rank
}

// parsePort parses an all-digit decimal TCP port in 1..65535 without integer wraparound.
func parsePort(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	port, err := strconv.Atoi(s)
	if err != nil || port < 1 || port > 65535 {
		return 0, false
	}
	return port, true
}
