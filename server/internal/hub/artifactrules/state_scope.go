package artifactrules

import (
	"net/url"

	"github.com/nwverse/persona/server/internal/db"
)

// ParseStateScope reads the ?scope= query parameter: one of the stored scopes, or, when allowAll is true, an
// empty or "all" value meaning every scope (returned as ""). An unknown scope is rejected.
func ParseStateScope(q url.Values, allowAll bool) (string, bool) {
	scope := q.Get("scope")
	switch {
	case db.ValidArtifactStateScope(scope):
		return scope, true
	case allowAll && (scope == "" || scope == "all"):
		return "", true
	}
	return "", false
}
