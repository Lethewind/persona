// Package browsersite holds the pure rules for canonicalizing and matching the HTTPS origins a browser may run
// against. The extension permission core and the computer-use node browser module share these rules so a site grant
// means the same thing at the hub and on the node; the package owns no state and depends only on the standard
// library, third-party packages and leaf libraries.
//
//persona:layer library
package browsersite

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"golang.org/x/net/publicsuffix"
)

// CodeDenied is the rpc error code a browser call returns when its target origin is not among the approved sites.
// Data carries {"origin":"https://…"}. It is the wire-stable value extension.CodeBrowserSiteDenied re-exports.
const CodeDenied = "browser_site_denied"

// HostPattern matches a DNS host (with one optional leading wildcard label). It is the same pattern the extension
// manifest validation uses.
var HostPattern = lazyre.New(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ParseOrigin canonicalizes raw to an exact https origin ("https://host[:port]") or reports why it is invalid.
func ParseOrigin(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("an HTTPS origin is required")
	}
	if raw != strings.TrimSpace(raw) {
		return "", errors.New("surrounding whitespace is not allowed")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", errors.New("only https origins are allowed")
	}
	if u.User != nil {
		return "", errors.New("user information is not allowed")
	}
	if u.Host == "" {
		return "", errors.New("a host is required")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("a path is not allowed")
	}
	if strings.ContainsAny(raw, "?#") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" {
		return "", errors.New("a query or fragment is not allowed")
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return "", errors.New("a host is required")
	}
	if strings.Contains(hostname, "*") {
		return "", errors.New("host wildcards are not supported")
	}
	if ip := net.ParseIP(hostname); ip == nil {
		if len(hostname) > 253 || !HostPattern.MatchString(hostname) {
			return "", errors.New("a DNS host or IP address is required")
		}
	} else {
		hostname = strings.ToLower(ip.String())
	}
	port := u.Port()
	if strings.HasSuffix(u.Host, ":") {
		return "", errors.New("a port after ':' is required")
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("the port must be between 1 and 65535")
		}
		if n == 443 {
			port = ""
		}
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	}
	return "https://" + host, nil
}

// OriginAllowed reports whether raw is an HTTPS URL whose exact origin is one of sites.
func OriginAllowed(raw string, sites []string) bool {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Host == "" {
		return false
	}
	origin, err := ParseOrigin("https://" + u.Host)
	if err != nil {
		return false
	}
	for _, site := range sites {
		canonical, err := ParseOrigin(site)
		if err == nil && canonical == origin {
			return true
		}
	}
	return false
}

func canonicalMatchHost(raw string) string {
	host := strings.ToLower(strings.TrimSuffix(raw, "."))
	if host == "" {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return strings.ToLower(ip.String())
	}
	return host
}

func parseMatchPort(u *url.URL) (port int, named, ok bool) {
	if strings.HasSuffix(u.Host, ":") {
		return 0, false, false
	}
	raw := u.Port()
	if raw == "" {
		return 0, false, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > 65535 {
		return 0, false, false
	}
	return n, true, true
}

// Matches reports whether origin, an https page's or frame's, is on one of websites (a secret item's, as its
// provider describes them), as 1Password matches an item: the website's host or a subdomain of it ("www." left off
// the website), the same port when the website names one. A website whose host is a public suffix (com, co.uk) or an
// IP address matches only itself. The manager holds a secret fill's page to it, and the node a frame the fill goes
// into (docs/extensions/secret-providers.md "Filling a page in the browser").
func Matches(origin string, websites []string) bool {
	page, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(page.Scheme, "https") || page.User != nil {
		return false
	}
	host := canonicalMatchHost(page.Hostname())
	if host == "" {
		return false
	}
	pagePort, pageNamed, ok := parseMatchPort(page)
	if !ok {
		return false
	}
	if !pageNamed {
		pagePort = 443
	}
	for _, w := range websites {
		w = strings.TrimSpace(w)
		if !strings.Contains(w, "://") {
			w = "https://" + w
		}
		site, err := url.Parse(w)
		if err != nil || site.User != nil {
			continue
		}
		if !strings.EqualFold(site.Scheme, "https") && !strings.EqualFold(site.Scheme, "http") {
			continue
		}
		wHost := canonicalMatchHost(site.Hostname())
		if wHost == "" {
			continue
		}
		wPort, wNamed, ok := parseMatchPort(site)
		if !ok {
			continue
		}
		if wNamed {
			if wPort != pagePort {
				continue
			}
		} else if pagePort != 443 {
			continue
		}
		if host == wHost {
			return true
		}
		if net.ParseIP(wHost) != nil {
			continue
		}
		if stripped, hadWWW := strings.CutPrefix(wHost, "www."); hadWWW && net.ParseIP(stripped) == nil {
			if suffix, err := publicsuffix.EffectiveTLDPlusOne(stripped); err == nil && suffix != "" {
				wHost = stripped
			}
		}
		if suffix, err := publicsuffix.EffectiveTLDPlusOne(wHost); err != nil || suffix == "" {
			continue // a public suffix itself
		}
		if host == wHost || strings.HasSuffix(host, "."+wHost) {
			return true
		}
	}
	return false
}
