package hub

import (
	"context"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// The catalog of a paged runtime list (catalog=1, featureSessionsCatalog): the projects and the spaces its sessions
// are in, counted over the same filtered rows as counts=1. The pure aggregation, naming and origin book live in
// hub/sessioncache; this file keeps the *Hub orchestration: the index counts, machine/session reads, the node
// git.status calls and the request predicate.

// Root type aliases keep the HTTP DTO names and the white-box catalog tests naming the old shapes; the records stay
// unexported in sessioncache so no exported-field record is added there.
type sessionCatalog = sessioncache.Catalog
type catalogProject = sessioncache.CatalogProject
type catalogPlace = sessioncache.CatalogPlace
type catalogSpace = sessioncache.CatalogSpace
type spaceAttr = sessioncache.SpaceAttr

// The origin cache tuning constants stay reachable under their old root names for the white-box tests.
const (
	catalogWait      = sessioncache.CatalogWait
	originFresh      = sessioncache.OriginFresh
	originRetry      = sessioncache.OriginRetry
	originAskTimeout = sessioncache.OriginAskTimeout
	originAsks       = sessioncache.OriginAsks
	originsKept      = sessioncache.OriginsKept
)

const (
	originUnanswered  = sessioncache.OriginUnanswered
	originSaid        = sessioncache.OriginSaid
	originUnsupported = sessioncache.OriginUnsupported
)

// folderName/projectOf/lastIfEmpty are the pure naming rules, now sessioncache implementations under root names.
func folderName(path string) string { return sessioncache.FolderName(path) }
func projectOf(path, origin string) (string, string) {
	return sessioncache.ProjectOf(path, origin)
}
func lastIfEmpty(a, b string) int { return sessioncache.LastIfEmpty(a, b) }

// repositoryOrigin asks p's computer for the directory's repository identity. Only a network remote is an origin:
// a remote that is a local path names a directory of that one computer.
func (h *Hub) repositoryOrigin(p sessionlist.Place) (string, int) {
	m := h.machineByID(p.Machine)
	if m == nil || p.Key == "" {
		return "", originUnanswered
	}
	ctx, cancel := context.WithTimeout(context.Background(), originAskTimeout)
	defer cancel()
	var identity proto.RepositoryIdentity
	if err := m.call(ctx, "git.status", map[string]any{"cwd": p.Key, "identity_only": true}, &identity); err != nil {
		return sessioncache.ClassifyRepositoryCall(err, identity, true, "")
	}
	return sessioncache.ClassifyRepositoryCall(nil, identity, identity.Version == 1, identity.Origin)
}

// sessionCatalogOf builds the catalog of the rows opts selects; with own (an extension token's manager-limited
// view), only of the machines in it. repositories: the directories' computers are asked what repository each holds.
// Without it every project goes by its folder's name: that answer is the Git routes', which take full credentials,
// so an extension's token neither gets it nor has a computer asked for it.
func (h *Hub) sessionCatalogOf(ctx context.Context, index *sessionlist.Index, opts sessionlist.Options, own []string, limited, repositories bool) (sessionCatalog, error) {
	opts.Cursor = "" // the current membership, as counts=1 reads it without a cursor
	counts, err := index.PlaceCounts(opts)
	if err != nil {
		return sessionCatalog{}, err
	}
	seen := func(mid string) bool { return !limited || slices.Contains(own, mid) }
	machines := map[string]bool{}
	var places []sessionlist.Place // the directories: the places with a path
	for p, n := range counts.Project {
		if !seen(p.Machine) {
			continue
		}
		if p.Key != "" {
			places = append(places, p)
		}
		_ = n
	}
	for p := range counts.Group {
		if seen(p.Machine) && p.Key != "" {
			machines[p.Machine] = true
		}
	}
	var origins map[sessionlist.Place]string
	var pending bool
	if repositories {
		origins, pending = h.origins.OriginsOf(ctx, places, func(_ context.Context, p sessionlist.Place) (string, int) {
			return h.repositoryOrigin(p)
		})
	}
	attrs := h.spaceAttrs(machines, counts.Group)
	out := sessioncache.BuildCatalog(counts, seen, origins, attrs)
	out.Pending = pending
	return out, nil
}

// repositoryOriginAsk adapts the Hub call to the OriginBook's asker signature.
func (h *Hub) repositoryOriginAsk(ctx context.Context, p sessionlist.Place) (string, int) {
	_ = ctx
	return h.repositoryOrigin(p)
}

// spaceAttrs is the root machine-session scan that feeds the pure folder tally in sessioncache. It walks the
// machines in the hub's current fleet and each machine's listed then archived rows.
func (h *Hub) spaceAttrs(machines map[string]bool, counted map[sessionlist.Place]sessionlist.PlaceCount) map[sessionlist.Place]spaceAttr {
	var rows []sessioncache.SpaceRow
	for _, m := range h.machinesNow() {
		if !machines[m.cfg.ID] {
			continue
		}
		list, archived := m.keptWhole()
		for kept, sessions := range [2][]proto.Session{list, archived} {
			for i := range sessions { // by index: a range value copies every (large) session it passes
				if s := &sessions[i]; s.SpaceID != "" || s.WorkspaceID != "" { // a row in no space says nothing of one
					rows = append(rows, sessioncache.SpaceRow{ // its space is on the machine it is kept on
						MachineID: m.cfg.ID, SpaceID: s.SpaceID, WorkspaceID: s.WorkspaceID, SpaceName: s.SpaceName,
						SpaceRole: s.SpaceRole, WorkspaceCwd: s.WorkspaceCwd, Cwd: s.Cwd, Archived: kept == 1,
					})
				}
			}
		}
	}
	return sessioncache.CollectSpaceAttrs(rows, counted)
}

// catalogAsked: the request asks for the catalog (catalog=1 / true), which sessionlist.Parse has validated.
func catalogAsked(r *http.Request) bool {
	v := r.URL.Query().Get("catalog")
	return v == "1" || v == "true"
}
