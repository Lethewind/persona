package artifactrules

import (
	"path"
	"strings"
)

// PublicSitePrefix and PublicPreviewPrefix are the center's rewritten public mount paths for a published page
// and a pre-publish preview. The root dispatcher keeps its own same-valued constants as aliases so route assembly
// and log masking keep naming the literal through the root.
const (
	PublicSitePrefix    = "/api/public/artifacts/site/"
	PublicPreviewPrefix = "/api/public/artifacts/preview/"
)

// IsPublicStateRoute reports whether path is a page's (or preview's) __state route as the dispatcher passes it on.
func IsPublicStateRoute(path string) bool {
	rest, ok := strings.CutPrefix(path, PublicSitePrefix)
	if !ok {
		rest, ok = strings.CutPrefix(path, PublicPreviewPrefix)
	}
	_, rel, _ := strings.Cut(rest, "/")
	return ok && strings.HasPrefix(rel, "__state/")
}

// IsHTMLRequestPath reports whether rel is a page path served as HTML: the document root, a directory index, or
// an .html/.htm file (including an extensionless clean path).
func IsHTMLRequestPath(rel string) bool {
	if rel == "" || strings.HasSuffix(rel, "/") {
		return true
	}
	ext := strings.ToLower(path.Ext(rel))
	return ext == "" || ext == ".html" || ext == ".htm"
}
