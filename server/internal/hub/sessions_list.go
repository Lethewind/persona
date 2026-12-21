package hub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

// The sessions_list feature vocabulary and its wire comments live in sessioncache/features.go. The root keeps the
// lowercase names the handlers, tests and feature advertisements reference as one-line aliases.
const (
	featureSessionsList                  = sessioncache.FeatureSessionsList
	featureSessionsLookup                = sessioncache.FeatureSessionsLookup
	featureSessionsPaneSource            = sessioncache.FeatureSessionsPaneSource
	featureSessionsManager               = sessioncache.FeatureSessionsManager
	featureSessionsPageCounts            = sessioncache.FeatureSessionsPageCounts
	featureAgentsPageCounts              = sessioncache.FeatureAgentsPageCounts
	featureAgentsProviderOR              = sessioncache.FeatureAgentsProviderOR
	featureSessionsListChanges           = sessioncache.FeatureSessionsListChanges
	featureSessionsHierarchy             = sessioncache.FeatureSessionsHierarchy
	featureSessionsCrossMachineHierarchy = sessioncache.FeatureSessionsCrossMachineHierarchy
	featureSessionsSideFold              = sessioncache.FeatureSessionsSideFold
	featureSessionsSpaceOrder            = sessioncache.FeatureSessionsSpaceOrder
	featureSessionsCatalog               = sessioncache.FeatureSessionsCatalog
	featureSessionsAgentsOnly            = sessioncache.FeatureSessionsAgentsOnly
	featureSessionsTodo                  = sessioncache.FeatureSessionsTodo
	featureSessionsQuickFilters          = sessioncache.FeatureSessionsQuickFilters
	featureSessionsJustFinished          = sessioncache.FeatureSessionsJustFinished
	featureSessionsAgentIntroduced       = sessioncache.FeatureSessionsAgentIntroduced
	featureSessionsBackgroundUnread      = sessioncache.FeatureSessionsBackgroundUnread
)

// sessionsManagerFeatures are the list features the managers make, each while every manager that carries Agents (the
// default one, each connected one and each computer's owner) is connected and names it, as agent_session_archives is
// (one look at the managers for both): a hub-wide feature cannot promise them for part of the fleet. Until then mixed
// versions keep side sessions as rows (sessions_side_fold) and clients order spaces themselves (sessions_space_order).
func (h *Hub) sessionsManagerFeatures() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ids := h.archiveManagers(ctx)
	if len(ids) == 0 {
		return nil
	}
	side, order := true, true
	for _, id := range ids {
		side = side && h.archiveManagerHas(id, assistantwire.CapabilitySessionsSideFold) == http.StatusOK
		order = order && h.archiveManagerHas(id, assistantwire.CapabilitySessionsSpaceOrder) == http.StatusOK
	}
	switch {
	case side && order:
		return []string{featureSessionsSideFold, featureSessionsSpaceOrder}
	case side:
		return []string{featureSessionsSideFold}
	case order:
		return []string{featureSessionsSpaceOrder}
	}
	return nil
}

// runtimeList is a transport cache of the manager's already-decorated rows. It
// does not derive agent state or store business data. sessionsMu orders updates
// with legacy list pushes, while the index serves readers independently.
type runtimeList struct {
	once     sync.Once
	index    sessionlist.Index
	machines map[string]bool // guarded by sessionsMu
	// unaligned: machines whose last pass had a row not encoded under an id of its own (indexSessionsLocked); guarded
	// by sessionsMu.
	unaligned map[string]bool
	// crossFold tracks parentMachine -> childMachines carrying cross-machine folded rows; the pure map/reconcile
	// core is sessioncache.CrossFoldBook, guarded by sessionsMu.
	crossFold sessioncache.CrossFoldBook
}

func (h *Hub) sessionListIndex() *sessionlist.Index {
	h.listCache.once.Do(func() {
		h.sessionsMu.Lock()
		defer h.sessionsMu.Unlock()
		h.listCache.machines = map[string]bool{}
		for _, m := range h.machinesNow() {
			h.indexKeptLocked(m)
		}
	})
	return &h.listCache.index
}

// indexSessionsLocked consumes the same encoded whole rows used by the legacy
// push path. Bounded rows add the scalar origin; summaries encode once per update.
// A row whose encoded bytes the index already holds keeps its indexed payloads
// (indexedRow): usually one row of a list changed since the last update.
func (h *Hub) indexSessionsLocked(mid string, list []proto.Session, encoded []sentSession) {
	h.indexStampedLocked(mid, list, false, "", encoded)
}

// indexKeptLocked indexes m's kept list as the apps get it (shown, stamped with its manager) from the rows a push
// sends: those whose bytes, rev and manager are unchanged are the kept rows themselves (encodeKept), so neither a copy
// of the list nor an encoding of every row is made. sessionsMu is held; encodeKept then takes rowsMu, in the order
// snapshotSessions takes them.
func (h *Hub) indexKeptLocked(m *Machine) {
	kept := m.keptSessions()
	owner := h.machineOwner(m.cfg.ID)
	shown := h.shown(m.cfg.ID, kept)
	h.indexStampedLocked(m.cfg.ID, shown, true, owner, m.encodeKept(shown, owner, m.rawsFor(kept)))
}

// indexStampedLocked is indexSessionsLocked of list as stamped with manager when stamp (stamped), without the copy
// of the list: of what the index reads only a summary has the manager, and indexedRow puts it there. The pure pass
// planning (alignment, fold counts, root resolution, IndexedRow projection) lives in sessioncache.PlanIndexPass; this
// keeps the alignment/cross-fold state, the parent-machine shown lookup and the index replacement.
func (h *Hub) indexStampedLocked(mid string, list []proto.Session, stamp bool, manager string, encoded []sentSession) {
	if h.listCache.machines == nil {
		return // no paginated reader yet; legacy users pay no indexing overhead
	}
	reuse := !h.listCache.unaligned[mid]
	parents := shownSessions{}
	plan := sessioncache.PlanIndexPass(sessioncache.IndexPass{
		Mid: mid, List: list, Encoded: encoded, Stamp: stamp, Manager: manager, AllowReuse: reuse,
		ReuseItems: func(ids []string) []sessionlist.Item {
			return h.listCache.index.Items(ids) // what each row was indexed as, to compare
		},
		ParentShown: func(pm, sid string) bool { return parents.lists(h, pm, sid) },
	})
	if plan.Aligned {
		delete(h.listCache.unaligned, mid)
	} else {
		if h.listCache.unaligned == nil {
			h.listCache.unaligned = map[string]bool{}
		}
		h.listCache.unaligned[mid] = true
	}
	h.listCache.index.ReplaceOwned(mid, plan.Manager, plan.Items)
	h.listCache.machines[mid] = true
	if len(plan.CrossParents) > 0 || len(h.listCache.crossFold.Parents()) > 0 {
		h.updateCrossFoldedLocked(mid, plan.CrossParents)
		h.reindexCrossDependentsLocked(mid)
	}
}

// shownSessions answers, for one index pass, whether the hub lists a session of another machine as a shown session:
// each machine's shown session ids are read once, on first use, so the pass walks a parent machine's list once rather
// than once for every row folded under it (#15899). The zero value is ready. It lives for one pass and is never kept:
// a parent machine's update re-indexes the machines folded under it (reindexCrossDependentsLocked), whose passes read
// the parent's list again. Caller holds h.sessionsMu.
type shownSessions map[string]map[string]struct{}

// lists reports whether the hub lists (mid, sid) as a shown session (Hub.shown of mid's kept list).
func (p *shownSessions) lists(h *Hub, mid, sid string) bool {
	if mid == "" || sid == "" {
		return false
	}
	ids, read := (*p)[mid]
	if !read {
		if m := h.localMachine(mid); m != nil {
			shown := h.shown(mid, m.keptSessions())
			ids = make(map[string]struct{}, len(shown))
			for i := range shown {
				ids[shown[i].SessionID] = struct{}{}
			}
		}
		if *p == nil {
			*p = shownSessions{}
		}
		(*p)[mid] = ids // nil when the hub has no such machine: it lists none of its sessions
	}
	_, ok := ids[sid]
	return ok
}

// updateCrossFoldedLocked tracks which parent machines child machine mid references across machine boundaries.
// Caller holds h.sessionsMu.
func (h *Hub) updateCrossFoldedLocked(childMid string, parentMachines map[string]bool) {
	h.listCache.crossFold.Update(childMid, parentMachines)
}

// reindexCrossDependentsLocked refreshes machines whose rows fold under sessions on parentMid.
// Caller holds h.sessionsMu.
func (h *Hub) reindexCrossDependentsLocked(parentMid string) {
	book := &h.listCache.crossFold
	if book.Reindexing {
		return
	}
	mids := book.Dependents(parentMid, func(mid string) bool { return h.listCache.machines[mid] })
	if len(mids) == 0 {
		return
	}
	book.Reindexing = true
	defer func() { book.Reindexing = false }()
	for _, childMid := range mids {
		if m := h.localMachine(childMid); m != nil {
			h.indexKeptLocked(m)
		}
	}
}

// sessionsManager is the manager GET /api/v1/sessions is asked for with ?manager=<id> (featureSessionsManager): only
// the sessions on that manager's computers are listed and counted. "" when the request has no such key: every
// manager's, as before. Only the query names it here, not the X-Persona-Manager header an app may send with every
// request: this list was never routed by it. False once it answered: the key given twice or empty (400
// invalid_query), a manager the roster does not have (404 no_manager), an extension's token naming another manager
// than its own (403 other_manager).
func (h *Hub) sessionsManager(w http.ResponseWriter, r *http.Request) (string, bool) {
	values, asked := r.URL.Query()[ManagerQuery]
	if !asked {
		return "", true
	}
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" {
		sessionListErr(w, errors.New("manager must have exactly one nonempty value"))
		return "", false
	}
	named := strings.TrimSpace(values[0])
	if em := extensionManager(r); em != "" && named != em {
		writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		return "", false
	}
	if !h.knownManager(r.Context(), named) {
		writeErrCode(w, http.StatusNotFound, "no_manager", fmt.Errorf("%w: %q", errUnknownManager, clip(named, 64)))
		return "", false
	}
	return named, true
}

func (h *Hub) pagedSessions(w http.ResponseWriter, r *http.Request, manager string) {
	opts, err := sessionlist.Parse(r.URL.Query())
	if err != nil {
		sessionListErr(w, err)
		return
	}
	withSpaceOrder, err := spaceOrderAsked(r.URL.Query()) // a page's only: counts, a catalog and a search leave it out
	if err != nil {
		sessionListErr(w, err)
		return
	}
	// Paged Agents clients use agents_only, a folded summary, or a complete
	// list with space order. Keep ordinary inventory and explicit background
	// queries canonical. Bind this choice to the cursor and the count cache.
	opts.ProjectUnread = !restrictedAgentData(r) && opts.Search == "" && opts.Under == "" &&
		opts.BackgroundUnread == "" && !r.URL.Query().Has("session_id") &&
		(opts.AgentsOnly || opts.Roots && opts.Summary || withSpaceOrder)
	opts.Manager = manager
	opts.NoPrivate = h.spacesHidden(r) // external Agent clients cannot see a space's conversations, but the user's own extension (#13246)
	if values, lookup := r.URL.Query()["session_id"]; lookup {
		if len(values) != 1 || values[0] == "" || opts.Machine == "" || opts.Since != "" || opts.Cursor != "" {
			sessionListErr(w, errors.New("exact session lookup requires one nonempty session_id and machine_id, without since or cursor"))
			return
		}
		opts.ID = sessionlist.ListID(opts.Machine, values[0])
		// Match the legacy machine-specific ownership check before initializing
		// the index; missing/foreign machines must not weaken token boundaries.
		if em := extensionManager(r); em != "" && h.machineOwner(opts.Machine) != em {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
			return
		}
	}
	index := h.sessionListIndex()
	// Machine disappearance does not always carry a final sessions event.
	h.pruneSessionListMachines()
	// An extension's token: its manager's machines only (ownership.go), as if it had asked for those.
	own, limited := h.extensionMachines(r)
	if limited {
		if opts.Machine != "" && !slices.Contains(own, opts.Machine) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
			return
		}
		if opts.UnderMachine != "" && !slices.Contains(own, opts.UnderMachine) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
			return
		}
		opts, limited = sessioncache.ResolveLimitedScope(opts, own)
	}
	if opts.Search != "" {
		// Search authorizes before matching and freezing totals/evidence. Never
		// apply ownPage after pagination: foreign hits would already be counted.
		if em := extensionManager(r); em != "" {
			opts.Manager = em
			opts.AllowedMachines = append([]string{}, own...)
		}
		if opts.Cursor == "" {
			opts.SearchContext, err = h.runtimeSearchContext(r, opts)
			if err != nil {
				writeErr(w, http.StatusServiceUnavailable, err)
				return
			}
		}
		page, err := index.Query(opts)
		if err != nil {
			sessionListErr(w, err)
			return
		}
		sessioncache.LocalizePage(h.requestLang(r), page.Sessions)
		// A successful empty search still identifies this contract to new clients.
		writeJSON(w, struct {
			sessionlist.Page
			Hits map[string]sessionlist.SearchHit `json:"search_hits"`
		}{page, page.SearchHits})
		return
	}
	if limited && opts.PaneSource != "" {
		// The legacy ownership projection recomputes totals outside the frozen view.
		// Require one authorized machine for this stricter origin contract.
		sessionListErr(w, errors.New("pane_source requires machine_id for a manager-scoped aggregate"))
		return
	}
	if catalogAsked(r) {
		catalog, err := h.sessionCatalogOf(r.Context(), index, opts, own, limited, !restrictedAgentData(r))
		if err != nil {
			sessionListErr(w, err)
			return
		}
		writeJSON(w, catalog)
		return
	}
	if counts := r.URL.Query().Get("counts"); counts == "1" || counts == "true" {
		counts, err := h.countsWithHeld(index, opts, own, limited)
		if err != nil {
			sessionListErr(w, err)
			return
		}
		writeJSON(w, counts)
		return
	}
	page, err := index.Query(opts)
	if err != nil {
		sessionListErr(w, err)
		return
	}
	if opts.ID != "" && opts.IncludeArchived && len(page.Sessions) == 0 {
		if row, ok := h.archivedExactRow(opts, r.URL.Query().Get("session_id")); ok {
			page.Sessions = []any{row}
			page.Total = 1
		}
	}
	if limited {
		if page, err = sessionlist.OwnPage(index, opts, own, page); err != nil {
			sessionListErr(w, err)
			return
		}
	}
	sessioncache.LocalizePage(h.requestLang(r), page.Sessions)
	var counts *sessionlist.Counts
	if with := r.URL.Query().Get("with_counts"); with == "1" || with == "true" {
		o := opts
		o.Since, o.Cursor = "", "" // current membership, as the separate counts read asks for it
		c, err := h.countsWithHeld(index, o, own, limited)
		if err != nil {
			sessionListErr(w, err)
			return
		}
		counts = &c
	}
	switch {
	case withSpaceOrder:
		writeJSON(w, spaceOrderedPage{Page: page, Counts: counts, SpaceOrder: h.spaceOrder(opts, own, limited)})
	case counts != nil:
		writeJSON(w, sessionlist.PageWithCounts{Page: page, Counts: *counts})
	default:
		writeJSON(w, page)
	}
}

// extensionMachines are the machines of the manager whose extension's token r carries, and whether that limits what
// it is shown: not for any other credential, nor while every machine is that manager's (one manager: as before).
func (h *Hub) extensionMachines(r *http.Request) (own []string, limited bool) {
	em := extensionManager(r)
	if em == "" {
		return nil, false
	}
	for _, m := range h.machinesNow() {
		if h.machineOwner(m.cfg.ID) == em {
			own = append(own, m.cfg.ID)
		} else {
			limited = true
		}
	}
	return own, limited
}

// heldNeedsIDs are the list ids of the sessions whose pending cards are all held: held, only P1/P2 cards for push
// grading (no supervisor's among them counted either way); supervised, only cards their supervisor holds.
// When crossMachine is false (legacy client without cross_machine_hierarchy=1), cross-machine folded children stay
// listed on their own machine, so their cards are credited to their own row rather than a parent on another machine.
func (h *Hub) heldNeedsIDs(crossMachine bool) (held, supervised []string) {
	return sessioncache.HeldNeedsIDs(h.pendingInteractions(), crossMachine)
}

func (h *Hub) countsWithHeld(index *sessionlist.Index, opts sessionlist.Options, own []string, limited bool) (sessionlist.Counts, error) {
	return sessioncache.CountsWithHeld(index, opts, own, limited, h.pendingInteractions)
}

// pruneSessionListMachines scans only machine ids, never session rows. Called
// before machine broadcasts as well as requests, so removals wake list clients.
func (h *Hub) pruneSessionListMachines() bool {
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	if h.listCache.machines == nil {
		return false
	}
	present := map[string]bool{}
	for _, m := range h.machinesNow() {
		present[m.cfg.ID] = true
	}
	changed := false
	for mid := range h.listCache.machines {
		if !present[mid] {
			h.listCache.index.RemoveSource(mid)
			delete(h.listCache.machines, mid)
			delete(h.listCache.unaligned, mid)
			if len(h.listCache.crossFold.Parents()) > 0 {
				h.updateCrossFoldedLocked(mid, nil)
				h.reindexCrossDependentsLocked(mid)
				h.listCache.crossFold.RemoveMachine(mid)
			}
			changed = true
		}
	}
	return changed
}

// reindexSessions refreshes m's paged rows after a change that sends no legacy
// list (sessions.revs): the "revs" broadcast updates whole-list apps, but paged
// readers only ever see what the index holds.
func (h *Hub) reindexSessions(m *Machine) {
	h.sessionsMu.Lock()
	defer h.sessionsMu.Unlock()
	if !h.listCache.machines[m.cfg.ID] {
		return // no paginated reader yet, or the machine was pruned
	}
	before := h.listCache.index.Revision()
	h.indexKeptLocked(m)
	revision := h.listCache.index.Revision()
	if revision == before {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var hint *listHint // worked out for the first app that lists, as broadcastSessions does: none may
	for c := range h.clients {
		if c.listMode {
			if hint == nil {
				x := h.sessionListHint(before, revision)
				hint = &x
			}
			hint.send(c)
		}
	}
}

// sessionListChangedMax bounds a hint's `changed`: past it the hint goes without, and an app reads as if it did not
// know which rows changed.
const sessionListChangedMax = sessioncache.ListHintMax

// listHint is one sessions_list hint, encoded once for every app it goes to: plain, and with `since` and `changed`
// (nil when the index's journal cannot say which ids changed, or there are too many).
type listHint struct{ plain, detailed []byte }

// sessionListHint is the hint for the index's change from revision before to revision: `changed` holds the ids changed
// after before up to revision, the ["<machine>","<session>"] tuples a page's `remove` holds. A change made by
// another pass in between is in it too, which only makes an app read once more.
func (h *Hub) sessionListHint(before, revision string) listHint {
	ids, ok := h.listCache.index.Changed(before, revision, sessionListChangedMax)
	plain, detailed := sessioncache.ListHintBytes(revision, before, ids, ok)
	return listHint{plain: plain, detailed: detailed}
}

// send queues the hint for c: with since and changed when c asked for them in its URL and is not restricted from
// space conversations (which must not see a space conversation's id change either).
func (hint listHint) send(c *client) {
	if hint.detailed != nil && c.urlFeatures[featureSessionsListChanges] && c.role != roleExtension && c.role != roleReadOnly && c.role != roleScoped {
		c.queue(hint.detailed)
		return
	}
	c.queue(hint.plain)
}

func (h *Hub) broadcastSessionListNotice() {
	revision := h.listCache.index.Revision()
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		if c.listMode {
			c.sendJSON(proto.NewSessionsListEvent(revision))
		}
	}
}

func sessionListErr(w http.ResponseWriter, err error) {
	code, status := "invalid_query", http.StatusBadRequest
	var typed *sessionlist.Error
	if errors.As(err, &typed) {
		code = typed.Code
		if code == "cursor_expired" || code == "revision_expired" {
			status = http.StatusConflict
		}
	}
	writeErrCode(w, status, code, i18n.Err("session-list."+code))
}

// A paginated subscriber gets no whole list, including on reconnect. The HTTP
// page/revision is authoritative; this event only wakes a delta/count request.
func (h *Hub) sessionListNotice(c *client) {
	c.sendJSON(proto.NewSessionsListEvent(h.sessionListIndex().Revision()))
}
