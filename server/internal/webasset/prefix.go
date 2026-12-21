package webasset

import (
	"net/http"
	"strings"
)

// MaxPrefix bounds X-Forwarded-Prefix: a proxy's sub-path is a few short segments.
const MaxPrefix = 256

// ForwardedPrefix is the sub-path a reverse proxy serves the hub under, from its X-Forwarded-Prefix ("/persona",
// trailing slashes dropped), or "" at the root: what the hub writes into the web build's `<base href="/" />`.
// Only plain path segments count: no dot segments, nothing that could leave the attribute (quotes, angle brackets,
// spaces, control characters, percent escapes); anything else is ignored.
func ForwardedPrefix(r *http.Request) string {
	v := r.Header.Get("X-Forwarded-Prefix")
	if v == "" || len(v) > MaxPrefix || v[0] != '/' {
		return ""
	}
	p := strings.TrimRight(v, "/")
	if p == "" {
		return ""
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return ""
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~') {
				return ""
			}
		}
	}
	return p
}
