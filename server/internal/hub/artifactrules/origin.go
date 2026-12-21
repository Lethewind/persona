package artifactrules

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

// IsLoopbackHost reports whether host is localhost, a .localhost name or a loopback IP.
func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// CanonicalArtifactOrigin validates and normalizes an http(s)://host[:port] origin for web publishing.
// The shared parser is previeworigin.CanonicalOrigin (the Hub-free canonicalizer also used by preview,
// sandbox and pairing config); this adds the publishing-only rule that non-loopback origins must use
// https:// and keeps the startup error text stable.
func CanonicalArtifactOrigin(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	orig := previeworigin.CanonicalOrigin(s, false)
	if orig == "" {
		return "", fmt.Errorf("artifacts.public_origin %q: must be a canonical http(s)://host[:port] origin without path, query, fragment, or credentials", raw)
	}
	u, err := url.Parse(orig)
	if err != nil {
		return "", fmt.Errorf("artifacts.public_origin %q: %w", raw, err)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if u.Scheme != "https" && !IsLoopbackHost(host) {
		return "", fmt.Errorf("artifacts.public_origin %q: non-loopback publishing origin must use https://", raw)
	}
	return orig, nil
}

// WriteOriginAllowed is the CSRF check for every page-storage write: exactly one Origin header whose canonical
// form is the publishing origin the request arrived on, this hub's publishing origin or one of its aliases. The
// Host is not used: an entry hub rewrites it. A missing, empty or "null" Origin, or more than one Origin value,
// fails closed.
func WriteOriginAllowed(originValues []string, served, own string, aliases []string) bool {
	if len(originValues) != 1 {
		return false
	}
	raw := originValues[0]
	if raw == "" || raw == "null" {
		return false
	}
	o, err := CanonicalArtifactOrigin(raw)
	if err != nil || o == "" {
		return false
	}
	if o == served || o == own {
		return true
	}
	for _, alias := range aliases {
		if o == alias {
			return true
		}
	}
	return false
}
