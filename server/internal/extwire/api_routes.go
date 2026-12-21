package extwire

import "strings"

// MatchesRoute reports whether fullPath lies under the API prefix and method is declared. An empty Routes keeps
// the original whole-prefix behavior. Declared routes are "<METHOD> /<subpath>", relative to /api/v1/<prefix>;
// methods match exactly, so a GET rule never allows HEAD unless HEAD is declared too.
func (a APIPrefix) MatchesRoute(method, fullPath string) bool {
	base := "/api/v1/" + a.Prefix
	if a.Prefix == "" || (fullPath != base && !strings.HasPrefix(fullPath, base+"/")) {
		return false
	}
	if len(a.Routes) == 0 {
		return true
	}
	relative := strings.TrimPrefix(fullPath, base)
	for _, declared := range a.Routes {
		wantMethod, wantPath, ok := splitAPIRoute(declared)
		if !ok || wantMethod != method {
			continue
		}
		if wantPath == "/" {
			if relative == "" || relative == "/" {
				return true
			}
			continue
		}
		if matchAPIPath(wantPath, relative) {
			return true
		}
	}
	return false
}

// MatchRoutePatterns reports whether method and fullPath match one of patterns, each "<METHOD> /full/path".
// Paths use ServeMux-like {name} single-segment wildcards and a terminal {name...} remainder. Methods match
// exactly: GET does not also match HEAD.
func MatchRoutePatterns(patterns []string, method, fullPath string) bool {
	for _, pattern := range patterns {
		wantMethod, wantPath, ok := splitAPIRoute(pattern)
		if ok && wantMethod == method && matchAPIPath(wantPath, fullPath) {
			return true
		}
	}
	return false
}

func splitAPIRoute(route string) (method, path string, ok bool) {
	method, path, ok = strings.Cut(route, " ")
	if !ok || method == "" || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, " \t\r\n?#") {
		return "", "", false
	}
	return method, path, true
}

func matchAPIPath(pattern, path string) bool {
	if pattern == path {
		return true
	}
	if pattern == "/" || path == "/" {
		return false
	}
	subtree := strings.HasSuffix(pattern, "/")
	want := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	got := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if subtree {
		want = want[:len(want)-1]
	}
	for i, segment := range want {
		if segment == "{$}" {
			return i == len(got)
		}
		if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "...}") {
			return i <= len(got)
		}
		if i >= len(got) || got[i] == "" {
			return false
		}
		if isAPIWildcard(segment) {
			continue
		}
		if segment != got[i] {
			return false
		}
	}
	if subtree {
		return len(got) > len(want) || len(got) == len(want) && strings.HasSuffix(path, "/")
	}
	return len(want) == len(got)
}

func isAPIWildcard(segment string) bool {
	return len(segment) >= 3 && strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}")
}
