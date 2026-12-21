// Package deliveryrepo says which repository a delivery evidence request (delivery.gate_status,
// delivery.commit_exists) names, and whether a verifier registered in the node's local configuration, or a task
// checkout's canonical Git origin, is that repository. It is pure: the node root keeps the RPCs, the verifier
// registry and its configuration, and the checkout checks (docs/operations/node-repository-adapters.md).
//
//persona:layer library
package deliveryrepo

import (
	"net/url"
	"strconv"
	"strings"
)

// Normalize is raw as a lower-case repository name (owner/name, host/owner/name or host:port/owner/name) without a
// trailing .git, from such a name or an HTTP(S) repository URL. It is "" when raw is not a repository name.
func Normalize(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	raw = strings.TrimSuffix(raw, ".git")
	if raw == "" || strings.ContainsAny(raw, "?#\r\n\t ") {
		return ""
	}
	if strings.Contains(raw, "://") {
		raw = strings.TrimPrefix(raw, "https://")
		raw = strings.TrimPrefix(raw, "http://")
	}
	raw = strings.Trim(raw, "/")
	parts := strings.Split(raw, "/")
	if len(parts) < 2 {
		return ""
	}
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return ""
		}
		if i == 0 && strings.Contains(part, ":") {
			host, portText, ok := strings.Cut(part, ":")
			if !ok || host == "" || portText == "" || strings.Contains(portText, ":") || !validSegment(host) {
				return ""
			}
			port, err := strconv.Atoi(portText)
			if err != nil || port < 1 || port > 65535 {
				return ""
			}
			continue
		}
		if !validSegment(part) {
			return ""
		}
	}
	return raw
}

func validSegment(part string) bool {
	if part == "" || part == "." || part == ".." {
		return false
	}
	for _, r := range part {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return false
		}
	}
	return true
}

// Ref is a repository as a host and a path. The zero Ref names no repository and matches nothing; a Ref with a path
// and no host is a path-only name.
type Ref struct {
	host string
	path string
}

// Split reads a repository name as Normalize does; a first segment that looks like a host (it has a dot or a port,
// or is localhost) is the host.
func Split(raw string) Ref {
	normalized := Normalize(raw)
	first, rest, ok := strings.Cut(normalized, "/")
	if !ok {
		return Ref{}
	}
	if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
		return Ref{host: first, path: rest}
	}
	return Ref{path: normalized}
}

// Requested is the repository a request names: its HTTP(S) repository URL when that has a host and a path and no
// credentials, else its repository name.
func Requested(repository, repositoryURL string) Ref {
	if u, err := url.Parse(strings.TrimSpace(repositoryURL)); err == nil && u.Host != "" && u.User == nil &&
		(u.Scheme == "https" || u.Scheme == "http") {
		path := strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/")
		if path != "" {
			return Ref{host: strings.ToLower(u.Host), path: strings.ToLower(path)}
		}
	}
	return Split(repository)
}

// Path is the repository's path, such as owner/name; "" when r names no repository.
func (r Ref) Path() string { return r.path }

// Matches says whether r, a requested repository, is configured, a registered one.
func (r Ref) Matches(configured Ref) bool {
	if r.path == "" || configured.path == "" || r.path != configured.path {
		return false
	}
	if configured.host == "" {
		return true // an explicitly path-only registration deliberately applies to every host
	}
	return r.host != "" && r.host == configured.host
}

// MatchesOrigin says whether r, a requested repository, is the one a checkout's canonical Git origin names. A local
// (file:) origin never matches.
func (r Ref) MatchesOrigin(origin string) bool {
	if strings.HasPrefix(strings.ToLower(origin), "file:") {
		return false
	}
	if at := strings.LastIndex(origin, "@"); at >= 0 {
		origin = origin[at+1:]
	}
	return r.Matches(Split(origin))
}
