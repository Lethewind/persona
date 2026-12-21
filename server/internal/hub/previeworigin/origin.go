package previeworigin

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// DomainOf validates and normalizes a preview wildcard base domain. Empty returns "", nil.
// It is the Hub-free form of the root config previewDomainOf rule and is shared by preview,
// sandbox, artifact and pairing config validation.
func DomainOf(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return "", nil
	}
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 200 {
		return "", fmt.Errorf("preview.domain %q: invalid domain length", raw)
	}
	if strings.ContainsAny(s, ":/\\*? \t\r\n") {
		return "", fmt.Errorf("preview.domain %q: must be a bare domain name (no scheme, wildcard, port, or path)", raw)
	}
	if net.ParseIP(s) != nil {
		return "", fmt.Errorf("preview.domain %q: IP addresses are not supported; use a DNS domain", raw)
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "", fmt.Errorf("preview.domain %q: must contain at least two DNS labels", raw)
	}
	for _, label := range labels {
		if !ValidDNSLabel(label) {
			return "", fmt.Errorf("preview.domain %q: invalid DNS label %q", raw, label)
		}
	}
	return s, nil
}

// ValidDNSLabel reports whether label is a valid RFC-ish DNS label (1..63 chars, lowercase
// alphanumerics and hyphens, with no leading or trailing hyphen).
func ValidDNSLabel(label string) bool {
	if len(label) == 0 || len(label) > 63 {
		return false
	}
	for i := 0; i < len(label); i++ {
		c := label[i]
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && c != '-' {
			return false
		}
		if (i == 0 || i == len(label)-1) && c == '-' {
			return false
		}
	}
	return true
}

// RequestHost extracts the lowercase hostname (without port, brackets, or trailing dot) from an
// HTTP Host header or TLS SNI value.
func RequestHost(rawHost string) string {
	s := strings.TrimSpace(rawHost)
	if s == "" || strings.ContainsAny(s, "/\\ \t\r\n") {
		return ""
	}
	host := s
	if strings.HasPrefix(s, "[") {
		h, _, err := net.SplitHostPort(s)
		if err == nil {
			host = h
		} else if strings.HasSuffix(s, "]") {
			host = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
		} else {
			return ""
		}
	} else if strings.Contains(s, ":") {
		h, p, err := net.SplitHostPort(s)
		if err != nil {
			return ""
		}
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return ""
		}
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return host
}

// MatchesDomain reports whether host equals domain or is any subdomain of it.
func MatchesDomain(host, domain string) bool {
	if domain == "" {
		return false
	}
	h := RequestHost(host)
	return h != "" && (h == domain || strings.HasSuffix(h, "."+domain))
}

// HostLabel parses rHost against canonical preview domain.
// matched is true for both the bare domain and any subdomain of it (none of which may fall through
// to hub API/web routes). label is non-empty only for a valid single-level <label>.<domain>.
func HostLabel(rHost, domain string) (label string, matched bool) {
	if domain == "" {
		return "", false
	}
	h := RequestHost(rHost)
	if h == "" {
		return "", false
	}
	if h == domain {
		return "", true
	}
	prefix, ok := strings.CutSuffix(h, "."+domain)
	if !ok {
		return "", false
	}
	if prefix != "" && !strings.Contains(prefix, ".") && ValidDNSLabel(prefix) {
		return prefix, true
	}
	return "", true
}

// CanonicalOrigin parses an http(s) origin (or full URL, stripping path/query/fragment only
// when allowPath is true) into canonical "scheme://host[:port]" form (omitting default ports 80/443).
func CanonicalOrigin(raw string, allowPath bool) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\\ \t\r\n") {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return ""
	}
	if !allowPath && (u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "") {
		return ""
	}
	hostname := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if hostname == "" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
	}
	host := hostname
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" && !((u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443")) {
		host += ":" + port
	}
	return u.Scheme + "://" + host
}

// SetSessionCookie writes the host-only preview session cookie with the fixed security attributes.
// A zero/negative maxAge expires the cookie immediately (used on rejection).
func SetSessionCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:        CookieName,
		Value:       value,
		Path:        "/",
		MaxAge:      maxAge,
		HttpOnly:    true,
		Secure:      true,
		SameSite:    http.SameSiteNoneMode,
		Partitioned: true,
	})
}
