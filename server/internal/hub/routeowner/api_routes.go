package routeowner

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
)

// APIReports returns manager's API contributions, or nil when it has no current report.
type APIReports func(manager string) []extwire.APIPrefix

// apiOwnerIDs is the priority for an extension API: the request's named manager, then the default, the built-in
// assistant and the remaining reporters by id. extReporters supplies the latter order and already starts with the
// assistant. Repeated ids are visited once.
func apiOwnerIDs(named, def string, reporters []string) []string {
	var ids []string
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	add(named)
	add(def)
	for _, id := range reporters {
		add(id)
	}
	return ids
}

// PrefixOwner is the first manager reporting prefix ("": none), in API owner priority.
func PrefixOwner(named, def string, reporters []string, reports APIReports, prefix string) string {
	for _, id := range apiOwnerIDs(named, def, reporters) {
		if slices.ContainsFunc(reports(id), func(a extwire.APIPrefix) bool { return a.Prefix == prefix }) {
			return id
		}
	}
	return ""
}

// APIOwner selects the manager and exact declaration matching method and escapedPath. Receipt wrapping and relay
// target use this same pair. A named request considers only that manager, so another manager's route cannot capture
// it. A narrowed API wildcard cannot take a literal Core recording route without naming that route exactly.
func APIOwner(named, def string, reporters []string, reports APIReports, prefix, method, escapedPath string) (string, *extwire.APIPrefix) {
	ids := apiOwnerIDs(named, def, reporters)
	if named != "" && len(ids) > 1 {
		ids = ids[:1]
	}
	for _, id := range ids {
		for _, a := range reports(id) {
			if a.Prefix != prefix || !a.MatchesRoute(method, escapedPath) ||
				!assistantwire.RecordingRouteDelegable(a.Prefix, a.Routes, method, escapedPath) {
				continue
			}
			selected := a
			return id, &selected
		}
	}
	return "", nil
}
