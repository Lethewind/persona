package hub

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/routeowner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Ownership (docs/assistant/managers.md, "Ownership"): everything belongs to one manager, and the hub sends what concerns a thing to
// the manager it belongs to. This file is the one place that says who that is, so moving a machine or a source to
// another manager (step 3: ownership_moves.go, ownership_sources.go) changes ownership here and nowhere else:
//
//   - a machine: one of hub.json's, the manager it was moved to (moveMachine), else the one that carries hub.json's
//     machines (devicesOwner); any other (a mesh member's), devicesOwner. Only the roster and the moves decide it,
//     never what a manager reports;
//   - a session: its machine's manager (a manager's own conversations run on its own machines; moving a machine
//     moves its sessions with it);
//   - an interaction: the manager that reported it, taken only on a machine of its own (cardAllowed);
//   - placements: the configured public owner (uiPlacementsOwner) or the explicitly addressed private owner;
//   - what names no thing the hub can place (the assistant's pages, the inbox, the knowledge base, the model
//     configuration, the todos, the extensions and sources…): the manager the request names (ManagerHeader, or the
//     query parameter ManagerQuery), else the default manager. An item of such a list (an inbox item, an extension)
//     is reached by naming the manager its list stamped on it.
//
// A request naming a manager the roster does not have is answered 404 no_manager; one whose manager is not connected
// 503 assistant_offline, as for the one assistant before.

const (
	// ManagerHeader names the manager a request is for (an id from GET /api/v1/managers).
	ManagerHeader = assistantwire.ManagerHeader
	// ManagerQuery is the same as a query parameter (a WebSocket, a link opened in a browser).
	ManagerQuery = assistantwire.ManagerQuery
)

// errUnknownManager: the request names a manager the roster does not have.
var errUnknownManager = errors.New("no such manager")

var errInvalidManager = errors.New("expected a single valid manager ID")

// errOtherManager: an extension's token is for a machine, session or card of another manager's than its own
// (extensionReach); answered 403 codeOtherManager.
var errOtherManager = errors.New("this extension's manager does not own it")

const codeOtherManager = "other_manager"

// namedManager is the manager r names itself, "" when it names none.
func namedManager(r *http.Request) string {
	return assistantwire.NamedManager(r)
}

// impliedManager is the manager r is for, "" for none: an extension's token acts as its manager (the one that knew
// the token: authorizeExtension) and only as it, so naming another (header or query) is errOtherManager; any other
// credential, the manager it names.
func impliedManager(r *http.Request) (string, error) {
	named := namedManager(r)
	if p := principalOf(r.Context()); p.Role == roleExtension && p.Manager != "" {
		if named != "" && named != p.Manager {
			return "", errOtherManager
		}
		return p.Manager, nil
	}
	return named, nil
}

// requestManager is the manager a request that names no thing goes to: the one it is for (impliedManager: the one it
// names, errUnknownManager when the roster has no such manager; an extension's, its own), else the default.
func (h *Hub) requestManager(r *http.Request) (string, error) {
	id, err := impliedManager(r)
	if err != nil {
		return "", err
	}
	return h.managerOrDefault(r.Context(), id)
}

func (h *Hub) managerOrDefault(ctx context.Context, id string) (string, error) {
	if id == "" {
		return h.defaultOwner(ctx), nil
	}
	if !h.knownManager(ctx, id) {
		return "", fmt.Errorf("%w: %q", errUnknownManager, clip(id, 64))
	}
	return id, nil
}

// byAdminExtension keeps the normal header precedence and distinguishes a missing selector from an invalid one.
func (h *Hub) byAdminExtension(r *http.Request) (string, error) {
	values := r.Header.Values(ManagerHeader)
	if len(values) == 0 {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return "", errInvalidManager
		}
		values = query[ManagerQuery]
	}
	switch len(values) {
	case 0:
		return h.managerOrDefault(r.Context(), "")
	case 1:
		if id := strings.TrimSpace(values[0]); busManagerID.MatchString(id) {
			return h.managerOrDefault(r.Context(), id)
		}
	}
	return "", errInvalidManager
}

// knownManager: id is a manager of the roster (connected or not). Without a database, the ones connected and the
// assistant the hub starts.
func (h *Hub) knownManager(ctx context.Context, id string) bool {
	has, _ := h.rosterHas(ctx, id)
	return has
}

// rosterHas: id is a manager of the roster (has), and whether the roster could tell (sure: a failed lookup is not
// "no").
func (h *Hub) rosterHas(ctx context.Context, id string) (has, sure bool) {
	if id == assistantwire.AssistantID {
		return true, true
	}
	if c := h.busConnOf(id); c != nil {
		return c.ident.Role != bus.RoleComponent, true
	}
	s := h.managerStore()
	if s == nil {
		return false, true
	}
	b, err := s.BusIdentityByID(ctx, id)
	if err != nil {
		return false, false
	}
	return b != nil && b.Role == bus.RoleManager, true
}

// ownerCache keeps the default manager and the roster's identities for a moment: the default is asked on every
// forwarded request, and both on every GET of a list the apps keep (/api/v1/extensions and the others of
// extwire.KeptRoutes, retainedListManagers) and of GET /api/v1/managers.
type ownerCache struct {
	mu    sync.Mutex
	def   string
	until time.Time
	gen   uint64 // bumped by ownersChanged: a read that began before it does not keep what it read

	lastDef    string    // stale-while-revalidate snapshot for broadcasts; cleared by ownersChanged
	refreshing bool      // coalesces background default-owner refreshes to one goroutine
	refreshID  uint64    // monotonic token so stale refreshes cannot clear a newer generation's state
	errUntil   time.Time // short failure backoff for broadcast hot path

	idents      []db.BusIdentity // nil: none kept
	identsFrom  busStore         // the store they were read from
	identsUntil time.Time
}

const defaultOwnerTTL = 2 * time.Second

// defaultOwner is defaultManager, kept for a couple of seconds (managersChanged drops it).
func (h *Hub) defaultOwner(ctx context.Context) string {
	def, _ := h.defaultOwnerOrErr(ctx)
	return def
}

// defaultOwnerOrErr is defaultManagerOrErr, kept as defaultOwner keeps it. A read that fails is not kept.
func (h *Hub) defaultOwnerOrErr(ctx context.Context) (string, error) {
	c := &h.owners
	c.mu.Lock()
	if c.def != "" && time.Now().Before(c.until) {
		def := c.def
		c.mu.Unlock()
		return def, nil
	}
	gen := c.gen
	c.mu.Unlock()
	def, err := h.defaultManagerOrErr(ctx)
	if err != nil {
		return def, err // the assistant, because the store did not answer: not kept
	}
	c.mu.Lock()
	if c.gen == gen { // the roster did not change while it was read
		c.def, c.lastDef, c.until = def, def, time.Now().Add(defaultOwnerTTL)
		c.errUntil = time.Time{}
	}
	c.mu.Unlock()
	return def, nil
}

// defaultOwnerForBroadcast returns the cached default manager without stalling broadcast delivery
// on TTL expiry or DB outages: warm hits return immediately, expired hits return lastDef while
// triggering one coalesced background refresh, and DB failures back off for defaultOwnerTTL.
func (h *Hub) defaultOwnerForBroadcast(ctx context.Context) (string, bool) {
	c := &h.owners
	now := time.Now()
	c.mu.Lock()
	if c.def != "" && now.Before(c.until) {
		def := c.def
		c.mu.Unlock()
		return def, true
	}
	if c.lastDef != "" {
		def := c.lastDef
		if !c.refreshing && !now.Before(c.errUntil) && (h.deployCtx == nil || h.deployCtx.Err() == nil) {
			c.refreshing = true
			c.refreshID++
			myID, gen := c.refreshID, c.gen
			c.mu.Unlock()
			parent := ctx
			if parent == nil || parent.Done() == nil {
				parent = cmp.Or(h.deployCtx, context.Background())
			}
			go h.refreshDefaultOwner(parent, gen, myID)
			return def, true
		}
		c.mu.Unlock()
		return def, true
	}
	if now.Before(c.errUntil) {
		c.mu.Unlock()
		return "", false
	}
	gen := c.gen
	c.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	lookup, cancel := context.WithTimeout(db.Control(ctx), defaultOwnerTTL)
	def, err := h.defaultOwnerOrErr(lookup)
	cancel()
	if err != nil {
		c.mu.Lock()
		if c.gen == gen {
			c.errUntil = time.Now().Add(defaultOwnerTTL)
		}
		c.mu.Unlock()
		return "", false
	}
	return def, true
}

func (h *Hub) refreshDefaultOwner(parent context.Context, gen, myID uint64) {
	ctx, cancel := context.WithTimeout(db.Control(parent), defaultOwnerTTL)
	defer cancel()
	c := &h.owners
	defer func() {
		c.mu.Lock()
		if c.refreshID == myID {
			c.refreshing = false
		}
		c.mu.Unlock()
	}()
	def, err := h.defaultManagerOrErr(ctx)
	c.mu.Lock()
	if c.gen == gen {
		if err != nil {
			c.errUntil = time.Now().Add(defaultOwnerTTL)
		} else {
			c.def, c.lastDef, c.until = def, def, time.Now().Add(defaultOwnerTTL)
			c.errUntil = time.Time{}
		}
	}
	c.mu.Unlock()
}

// busIdentities is s's BusIdentities, kept as long as the default (ownersChanged drops them: the roster changed, a
// connection came or went, or the hub made or revoked a token). A read that fails is not kept. The list is shared:
// callers do not change it. A connection's token is not looked up here but afresh every time (busIdentity).
func (h *Hub) busIdentities(ctx context.Context, s busStore) ([]db.BusIdentity, error) {
	c := &h.owners
	c.mu.Lock()
	if c.idents != nil && c.identsFrom == s && time.Now().Before(c.identsUntil) {
		list := c.idents
		c.mu.Unlock()
		return list, nil
	}
	gen := c.gen
	c.mu.Unlock()
	list, err := s.BusIdentities(ctx)
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []db.BusIdentity{}
	}
	c.mu.Lock()
	if c.gen == gen {
		c.idents, c.identsFrom, c.identsUntil = list, s, time.Now().Add(defaultOwnerTTL)
	}
	c.mu.Unlock()
	return list, nil
}

// forgetIdentities drops the identities kept: the next read asks the store.
func (h *Hub) forgetIdentities() {
	c := &h.owners
	c.mu.Lock()
	c.idents, c.identsFrom = nil, nil
	c.gen++
	c.mu.Unlock()
}

// ownersChanged forgets the kept default and identities (the roster or the default changed), and the merged inbox
// answers kept (inbox_answers.go).
func (h *Hub) ownersChanged() {
	c := &h.owners
	c.mu.Lock()
	c.def, c.lastDef, c.errUntil = "", "", time.Time{}
	c.refreshing = false
	c.refreshID++
	c.idents, c.identsFrom = nil, nil
	c.gen++
	c.mu.Unlock()
	h.inboxAnswers.changedAll()
}

// machineOwner is the manager machine mid belongs to, the only one that may act on it or its sessions.
//
// It comes from the roster and the moves alone: a machine of hub.json's is its entry's (moved, else the carrier's);
// any other (a mesh member's: only the carrier is handed the mesh) the carrier's. Nothing a manager reports about
// itself (a derived report, its snapshot's sessions, its main conversation) makes a machine its own.
func (h *Hub) machineOwner(mid string) string {
	return h.entryOwner(mid)
}

// entryOwner is the manager that carries machine mid: for one its manager keeps out of hub.json, that one
// (machines_kept.go); for hub.json's, the one it was moved to (moveMachine), else the carrier. Any other machine is the
// carrier's, and so is one whose entry was removed while its move is still kept (forgetMachineOwner drops it).
func (h *Hub) entryOwner(mid string) string {
	owner, _ := h.entryOwnerKnown(mid)
	return owner
}

// entryOwnerKnown is entryOwner, and whether the hub has a record that says so: false for a machine it has no entry,
// keeper or connection of (the carrier's by default) and for an assignment it could not read.
func (h *Hub) entryOwnerKnown(mid string) (string, bool) {
	d := &h.devices
	d.mu.Lock()
	defer d.mu.Unlock()
	entries := d.entries // as cfgEntries reads them
	if !d.started && h.cfg != nil {
		entries = h.cfg.Machines
	}
	if !slices.ContainsFunc(entries, func(mc MachineConfig) bool { return mc.ID == mid }) {
		if k := d.kept[mid]; k != "" { // its manager keeps it out of hub.json (machines_kept.go)
			return k, true
		}
		if owner := d.transportOwners[mid]; owner != "" {
			return owner, true
		}
		return h.devicesOwner(), false
	}
	required := false
	for _, mc := range entries {
		if mc.ID == mid {
			required = mc.OwnerRequired
			break
		}
	}
	if required && d.assignFailed {
		return unknownMachineOwner, false
	}
	if o := d.assign[mid]; o != "" {
		return o, true
	}
	if required {
		return unknownMachineOwner, false
	}
	return h.devicesOwner(), true
}

// sessionOwner is the manager session sid on machine mid belongs to: its machine's (a manager's own conversation runs
// on a machine of its own).
func (h *Hub) sessionOwner(mid, _ string) string {
	return h.machineOwner(mid)
}

// conversationOwner is the manager whose snapshot lists conversation sid; "" for none.
func (h *Hub) conversationOwner(sid string) string {
	id, _ := h.conversation(sid)
	return id
}

// interactionOwner is the manager that reported pending interaction id; "" when it is not pending.
func (h *Hub) interactionOwner(id string) string {
	if ix, ok := h.pendingInteraction(id); ok {
		return ix.Manager
	}
	return ""
}

// reviewOwnedBy checks whether manager `from` may access a review snapshot tied to `sourceMachine`.
// Unattached snapshots (empty sourceMachine) belong only to the default manager.
func (h *Hub) reviewOwnedBy(ctx context.Context, from, sourceMachine string) bool {
	if from == "" {
		return true
	}
	if sourceMachine == "" {
		return from == h.defaultOwner(ctx)
	}
	return h.machineOwner(sourceMachine) == from
}

// reviewMachineScope returns the pre-LIMIT SQL machine filter for manager `from`:
//   - when `restrictToAllowed` is true (non-default manager), only `allowed` known machines match;
//   - otherwise (default manager), `excluded` known machines belonging to other managers are omitted.
func (h *Hub) reviewMachineScope(ctx context.Context, from string) (allowed, excluded []string, restrictToAllowed bool) {
	if from == "" {
		return nil, nil, false
	}
	isDefault := from == h.defaultOwner(ctx)
	seen := make(map[string]struct{})
	d := &h.devices
	d.mu.Lock()
	entries := d.entries
	if !d.started && h.cfg != nil {
		entries = h.cfg.Machines
	}
	for _, mc := range entries {
		seen[mc.ID] = struct{}{}
	}
	for mid := range d.assign {
		seen[mid] = struct{}{}
	}
	for mid := range d.kept {
		seen[mid] = struct{}{}
	}
	for mid := range d.transportOwners {
		seen[mid] = struct{}{}
	}
	d.mu.Unlock()
	for mid := range seen {
		if h.machineOwner(mid) == from {
			allowed = append(allowed, mid)
		} else {
			excluded = append(excluded, mid)
		}
	}
	return allowed, excluded, !isDefault
}

// ---- forwarding by owner ----

// ownerOf resolves the manager a request goes to.
type ownerOf func(r *http.Request) (string, error)

// byRequest: the manager the request names, else the default.
func (h *Hub) byRequest(r *http.Request) (string, error) { return h.requestManager(r) }

// byMachine: the request's machine ({mid}) decides; a request that also names a manager still goes to the
// machine's (the machine is the thing it is about). An extension's token goes only to its own manager's machine.
func (h *Hub) byMachine(r *http.Request) (string, error) {
	mid := r.PathValue("mid")
	if mid == "" {
		mid = r.PathValue("id")
	}
	return h.extensionsOwn(r, h.machineOwner(mid))
}

// byExecutionMachine: the manager of the computer an execution check names in its query or body
// (routeowner.ExecutionMachine), as byMachine goes by {mid} (#33685). A request that names a manager or carries an
// extension's token, names no computer, or one the hub has no record of goes by the request.
func (h *Hub) byExecutionMachine(r *http.Request) (string, error) {
	if named, err := impliedManager(r); err != nil || named != "" {
		return h.requestManager(r)
	}
	if mid := routeowner.ExecutionMachine(r); mid != "" {
		if owner, known := h.entryOwnerKnown(mid); known && owner != unknownMachineOwner {
			return owner, nil
		}
	}
	return h.requestManager(r)
}

// bySession: the request's session ({mid}/{sid}); an extension's token, only its own manager's.
func (h *Hub) bySession(r *http.Request) (string, error) {
	return h.extensionsOwn(r, h.sessionOwner(r.PathValue("mid"), r.PathValue("sid")))
}

// byInteraction: the pending interaction ({id}) decides (an extension's token: only its own manager's); one that is
// no longer pending goes by the request.
func (h *Hub) byInteraction(r *http.Request) (string, error) {
	if id := h.interactionOwner(r.PathValue("id")); id != "" {
		return h.extensionsOwn(r, id)
	}
	return h.requestManager(r)
}

// extensionsOwn is owner, the manager of the thing r is about; errOtherManager when r carries an extension's token
// of another manager (an extension acts on its own manager's things only, as its manager does).
func (h *Hub) extensionsOwn(r *http.Request, owner string) (string, error) {
	if p := principalOf(r.Context()); p.Role == roleExtension && p.Manager != "" && owner != p.Manager {
		return "", errOtherManager
	}
	return owner, nil
}

// extensionReach checks, before the request is served, that an extension's token p is about its own manager's
// things only: a route of a machine ({mid}, machines/{id}), a session ({mid}/{sid}), a pending card
// (interactions/{id}) or a conversation (assistant/conversations/{id}) of another manager's is errOtherManager. What a
// route takes in its query or body is the route's to check (TestEveryExtensionRouteIsBounded). This covers the routes the hub serves itself as much
// as the ones it forwards by owner (byMachine, bySession, byInteraction check the same).
func (h *Hub) extensionReach(r *http.Request, p principal) error {
	if p.Role != roleExtension || p.Manager == "" || h.apiMux == nil {
		return nil
	}
	_, pattern := h.apiMux.Handler(r)
	route, values := routeowner.PathValues(pattern, r)
	mid := values["mid"]
	if mid == "" && strings.HasPrefix(route, "/api/v1/machines/{id}") {
		mid = values["id"]
	}
	if mid != "" && h.machineOwner(mid) != p.Manager {
		return errOtherManager
	}
	if strings.HasPrefix(route, "/api/v1/interactions/{id}") {
		if o := h.interactionOwner(values["id"]); o != "" && o != p.Manager {
			return errOtherManager
		}
	}
	if strings.HasPrefix(route, "/api/v1/assistant/conversations/{id}") {
		if o := h.conversationOwner(values["id"]); o != "" && o != p.Manager {
			return errOtherManager
		}
	}
	return nil
}

// extensionManager is the manager whose extension's token r carries; "" for any other credential (then nothing is
// limited by it).
func extensionManager(r *http.Request) string {
	if p := principalOf(r.Context()); p.Role == roleExtension {
		return p.Manager
	}
	return ""
}

// byConversation: the manager whose conversation {id} is; one no snapshot lists goes by the request.
// An extension's token reaches only its own manager's conversations.
func (h *Hub) byConversation(r *http.Request) (string, error) {
	if p := principalOf(r.Context()); p.Role == roleExtension && p.Manager != "" {
		if id := h.conversationOwner(r.PathValue("id")); id != "" {
			if _, err := h.extensionsOwn(r, id); err != nil {
				return "", err
			}
		}
		return h.requestManager(r)
	}
	if named := namedManager(r); named == "" {
		if id := h.conversationOwner(r.PathValue("id")); id != "" {
			return id, nil
		}
	}
	return h.requestManager(r)
}

func (h *Hub) todoOwner(id string) string {
	if id == "" {
		return ""
	}
	h.todoOwnersMu.RLock()
	defer h.todoOwnersMu.RUnlock()
	return h.todoOwners[id]
}

func (h *Hub) noteTodoOwner(id, manager string) {
	if id == "" || manager == "" {
		return
	}
	h.todoOwnersMu.Lock()
	if h.todoOwners == nil {
		h.todoOwners = make(map[string]string)
	}
	h.todoOwners[id] = manager
	h.todoOwnersMu.Unlock()
}

// byTodo: the manager that owns todo {id}; when not known or not named, goes by the request.
// An extension's token reaches only its own manager's todos.
func (h *Hub) byTodo(r *http.Request) (string, error) {
	if p := principalOf(r.Context()); p.Role == roleExtension && p.Manager != "" {
		if id := h.todoOwner(r.PathValue("id")); id != "" {
			if _, err := h.extensionsOwn(r, id); err != nil {
				return "", err
			}
		}
		return h.requestManager(r)
	}
	if named := namedManager(r); named == "" {
		if id := h.todoOwner(r.PathValue("id")); id != "" {
			return id, nil
		}
	}
	return h.requestManager(r)
}

// owner resolves r's manager with by and answers routing errors before forwarding.
func (h *Hub) owner(w http.ResponseWriter, r *http.Request, by ownerOf) (string, bool) {
	id, err := by(r)
	switch {
	case errors.Is(err, errInvalidManager):
		writeErrCode(w, http.StatusBadRequest, "invalid_manager", err)
	case errors.Is(err, errOtherManager):
		writeErrCode(w, http.StatusForbidden, codeOtherManager, err)
	case err != nil:
		writeErrCode(w, http.StatusNotFound, "no_manager", err)
	default:
		return id, true
	}
	return "", false
}

// forwardOwned is forwardHTTP to the manager by resolves.
func (h *Hub) forwardOwned(w http.ResponseWriter, r *http.Request, by ownerOf) {
	if id, ok := h.owner(w, r, by); ok {
		h.forwardHTTP(w, r, id)
	}
}

// managerKey carries a resolved manager in a request's context (a handler wrapped around the forwarding, such as a
// reply's receipt, resolves it first).
type managerKey struct{}

func withManager(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), managerKey{}, id))
}

// managerOfContext is the manager withManager put on r; the assistant the hub starts when none.
func managerOfContext(r *http.Request) string {
	if id, ok := r.Context().Value(managerKey{}).(string); ok && id != "" {
		return id
	}
	return assistantwire.AssistantID
}

// managerID is the manager c is; the assistant the hub starts for none (a test that plays the bus).
func (c *busConn) managerID() string {
	if c == nil || c.ident.ID == "" {
		return assistantwire.AssistantID
	}
	return c.ident.ID
}

// ownsMachine: manager c carries machine mid (what only its manager may do or ask for: report it, answer for its
// node, its credential); else a coded refusal.
func (h *Hub) ownsMachine(c *busConn, mid string) error {
	if h.machineOwner(mid) != c.managerID() {
		return h.otherManagersMachine(mid, fmt.Sprintf("machine %q is another manager's", clip(mid, 64)))
	}
	return nil
}

// otherManagersMachine is the no_device refusal of a call about machine mid, which another manager owns. When the hub
// has a record of that owner (entryOwnerKnown) its data says so (devicewire.RefusalOtherManager), so the caller can
// wait for the machine to change hands instead of asking again; a machine it only assumes is the carrier's says nothing.
func (h *Hub) otherManagersMachine(mid, msg string) *rpc.Error {
	err := &rpc.Error{Code: devicewire.CodeNoDevice, Message: msg}
	if _, known := h.entryOwnerKnown(mid); known {
		err.Data = json.RawMessage(`{"reason":"` + devicewire.RefusalOtherManager + `"}`)
	}
	return err
}

// ownsRef: what manager owner says may name machine mid and session sid (either may be ""): only a machine of its
// own. A session named without its machine goes by where it is (the machines that list it, the manager whose
// conversation it is): none of another manager's. What names neither is its own.
func (h *Hub) ownsRef(owner, mid, sid string) bool {
	if mid != "" {
		return h.machineOwner(mid) == owner
	}
	if sid == "" {
		return true
	}
	if id, _ := h.conversation(sid); id != "" && id != owner {
		return false
	}
	for _, m := range h.machinesNow() {
		if _, ok := m.session(sid); ok && h.machineOwner(m.cfg.ID) != owner {
			return false
		}
	}
	return true
}

// cardAllowed: manager owner may report pending card ix: one naming a machine, or a session, only on a machine of its
// own (ownsRef), so no card looks like it comes from another manager's session and gets its answer; a card naming
// neither is its own.
func (h *Hub) cardAllowed(owner string, ix proto.Interaction) bool {
	return h.ownsRef(owner, ix.MachineID, ix.SessionID)
}

// callerKey carries the manager whose device.call a node call is (withCaller).
type callerKey struct{}

// withCaller marks ctx as manager id's device.call: the node is reached only while the machine is id's (busNode.Call).
func withCaller(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callerKey{}, id)
}

// callerOf is the manager withCaller put on ctx.
func callerOf(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(callerKey{}).(string)
	return id, ok
}

// deviceCallAllowed: manager id may make device.call p: on a machine of its own only (the calls about every machine,
// devices.list, answer with its own machines). Another manager's machine, its sessions and its node are refused
// no_device and never reached; the assistant the hub starts is a manager like the others.
func (h *Hub) deviceCallAllowed(id string, p assistantwire.DeviceCall) error {
	if p.Device == assistantwire.DeviceAll || h.machineOwner(p.Device) == id {
		return nil
	}
	return h.otherManagersMachine(p.Device, fmt.Sprintf("%s on machine %q: another manager's", clip(p.Method, 64), clip(p.Device, 64)))
}
