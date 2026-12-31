// Package conversationhistory extends the assistant.conversations read with the node's full session-history
// window. The root assistant package's live inventory is bounded by the
// node's 7-day / 100-quiet-conversation offline caps (and Codex's archived_sessions were hard-skipped), so an
// extension scanning an older period or asking for archived conversations could not see them — and, before
// Find, assistant.messages could not read them either. This package asks each assistant machine's node for
// sessions.history with assistant:true (the node's uncapped Claude/Codex assistant scans and the
// assistant-classified rows of history-capable runtimes), merges those rows with the decorated live inventory
// by canonical machine + session id (live rows win, they carry the manager's titles and archive/origin marks),
// applies the manager's archive/deletion ledgers and the include_archived contract, and provides Find for the
// assistant.messages lookup. A conversation whose transcript is gone from every computer still answers from the
// manager's durable copy (Keeper, #28304).
//
// The package is pure orchestration over injected callbacks so the root package's line ratchet stays closed: no
// new state or Service field lives here.
//
//persona:layer application
package conversationhistory

import (
	"context"
	"errors"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// LiveWindow mirrors the node's offlineWindow (server/internal/node/sessions_offline.go): the live assistant
// list guarantees only the last seven days of quiet conversations (plus the newest maxAssistantOffline=100 and
// the kept sessions). A since older than that, or any request for archived records, needs the history scan.
const LiveWindow = 7 * 24 * time.Hour

// maxHistoryPages bounds how many cursor pages one machine's assistant history is read for one RPC/Find.
const maxHistoryPages = 20

// DefaultOrigin is what the wire reports when neither the session nor the manager's origin book knows the
// origin (the root RPC used the same OriginUser constant, "user").
const DefaultOrigin = "user"

// ErrNotFound is returned by Find when neither the live list nor the node history window contains the id.
var ErrNotFound = errors.New("conversationhistory: conversation not found")

// ErrLogicalUnavailable means one id's logical identity is deleted, ambiguous or otherwise not safely resolvable.
// A whole-index read failure is returned as its own error instead, so a transient outage cannot become "unknown".
var ErrLogicalUnavailable = errors.New("conversationhistory: logical conversation unavailable")

func invalidParams(method, message string) error {
	return &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": " + message}
}

// ParseTimeParam decodes an optional RFC 3339 request bound, naming the method and field in invalid_params errors.
func ParseTimeParam(method, name, value string, required bool) (time.Time, error) {
	if value == "" {
		if required {
			return time.Time{}, invalidParams(method, name+" is required (an RFC 3339 time)")
		}
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, invalidParams(method, name+" must be an RFC 3339 time")
	}
	return t, nil
}

// CallFunc is the assistant Service's node call (Service.call), injected to keep this package independent of
// the root package.
type CallFunc func(ctx context.Context, machine, method string, params, out any) error

// LogicalLookup resolves one physical session through the manager's logical conversation index. A nil
// conversation means the session is ordinary and not folded into a logical chat. An error fails closed for
// that row. Implementations read one cached index snapshot, so a history page does not query once per row.
type LogicalLookup func(machine, session string) (*db.LogicalConversation, error)

// Options are one read's request window and paging, the machines to scan and the root's evidence callbacks. NewOptions
// starts them; Ledgers, Book and Read return a copy with more set. The zero Options scans nothing (no call).
type Options struct {
	since, until    time.Time
	includeArchived bool
	limit, offset   int
	main            string
	// machines are the assistant's own machine and its assistant machines, as ownConversations iterates them.
	machines []string
	// canonical maps a machine id to its canonical form for dedup keys (Service.canonical).
	canonical func(machine string) string
	call      CallFunc
	now       func() time.Time

	// isGuest reports a guest conversation on the machine (Service.isGuest).
	isGuest func(ctx context.Context, machine, sessionID string) bool
	// hidden reports a conversation the reading extension may not see (Service.extensionHidesConversation).
	hidden func(ctx context.Context, c proto.Session) bool
	// isArchived reports the manager's archive ledger (conversation/archive), which can mark a conversation the
	// node row does not carry as archived.
	isArchived func(sessionID string) bool
	// isDeleted reports the manager's logical-deletion ledger (Service.deletedConversation).
	isDeleted func(ctx context.Context, machine, sessionID string) bool
	// origins overlays the manager's rich origin book (Service.conversationOrigins).
	origins func(sessionID string) (origin string, ok bool)
	// startedAt returns when the manager knows the conversation began (Service.titleOf's started time).
	startedAt func(sessionID string) (time.Time, bool)
	// placeFacts returns authoritative space coordinates for the ids: map
	// presence means known, with "" meaning outside every space. leaders has a
	// key for each direction leader; its value is the bound project slug, which
	// may be empty.
	placeFacts func(ctx context.Context, ids []string) (spaces, leaders map[string]string)
	// spaceDomain resolves a non-main space slug to its configured memory domain
	// (e.g. "work", "life", "health", "general", or "" when unset); ResolvedSpaceDomain
	// turns unset named spaces into "work" and built-in health into "health". Nil omits space_domain.
	spaceDomain func(ctx context.Context, space string) string
	// logical resolves physical segments to their logical conversation; sameMachine recognizes an alias of
	// the logical root's machine. A nil lookup means logical conversations are not configured.
	logical     LogicalLookup
	sameMachine func(a, b string) bool
	// kept is the manager's durable copy, for the conversations no computer has a transcript of any more (Kept).
	kept Keeper
}

// Keeper is the manager's durable copy of its conversations (durablehistory.Component, #28304): Claude Code deletes a
// transcript left unchanged for cleanupPeriodDays (30 by default), and the conversation is then only in the copy.
type Keeper interface {
	// Booked are the conversations of the manager's origin book (Book.Sessions with no live list).
	Booked(ctx context.Context) []proto.Session
	// Stored are those of rows, booked conversations, the durable copy holds, each with its UpdatedAt the copy's latest
	// message when it has none; none while the copy is switched off.
	Stored(ctx context.Context, rows []proto.Session) []proto.Session
}

// Kept is o with the manager's durable copy: Run and Find also answer with a booked conversation it holds and neither
// the live list nor any computer's history scan has.
func (o Options) Kept(k Keeper) Options {
	o.kept = k
	return o
}

// NewOptions are a read of machines (canonical gives their dedup ids) through call, with archived conversations or
// without; now is the clock (nil: time.Now).
func NewOptions(includeArchived bool, machines []string, canonical func(string) string, call CallFunc, now func() time.Time) Options {
	return Options{includeArchived: includeArchived, machines: machines, canonical: canonical, call: call, now: now}
}

// Ledgers are o with the manager's guest, visibility, archive and deletion checks.
func (o Options) Ledgers(isGuest func(ctx context.Context, machine, sessionID string) bool, hidden func(ctx context.Context, c proto.Session) bool,
	isArchived func(sessionID string) bool, isDeleted func(ctx context.Context, machine, sessionID string) bool) Options {
	o.isGuest, o.hidden, o.isArchived, o.isDeleted = isGuest, hidden, isArchived, isDeleted
	return o
}

// Book is o with the manager's origin book and started times.
func (o Options) Book(origins func(sessionID string) (string, bool), startedAt func(sessionID string) (time.Time, bool)) Options {
	o.origins, o.startedAt = origins, startedAt
	return o
}

// Places is o with the manager's authoritative space and direction-project
// facts for one conversations read.
func (o Options) Places(facts func(ctx context.Context, ids []string) (spaces, leaders map[string]string)) Options {
	o.placeFacts = facts
	return o
}

// ResolvedSpaceDomain returns the Hub-resolved wire space_domain for a non-main
// space: "health" for the built-in health space, the explicitly configured
// memory domain when set, and "work" for unset named spaces. Main ("") and
// unrecognized non-empty domains return "" so space_domain is omitted.
func ResolvedSpaceDomain(space, configured string) string {
	sp := strings.ToLower(strings.TrimSpace(space))
	if sp == "" {
		return ""
	}
	if sp == "health" {
		return "health"
	}
	dom := strings.ToLower(strings.TrimSpace(configured))
	switch dom {
	case "":
		return "work"
	case "work", "life", "health", "general":
		return dom
	default:
		return ""
	}
}

// ExplicitSpaceDomain returns the explicitly configured wire space_domain for a
// non-main space (or "health" for built-in health), returning "" for unset
// non-health spaces.
func ExplicitSpaceDomain(space, configured string) string {
	sp := strings.ToLower(strings.TrimSpace(space))
	if sp == "" {
		return ""
	}
	if sp == "health" {
		return "health"
	}
	dom := strings.ToLower(strings.TrimSpace(configured))
	switch dom {
	case "work", "life", "health", "general":
		return dom
	default:
		return ""
	}
}

// SpaceDomain is o with the manager's space-domain resolver for non-main spaces.
func (o Options) SpaceDomain(fn func(ctx context.Context, space string) string) Options {
	o.spaceDomain = fn
	return o
}

// applyPlaces asks once for the final page's ids, never for rows filtered out
// by since/until or cut by offset/limit and never once per row.
func (o *Options) applyPlaces(ctx context.Context, items []assistantwire.AssistantConversation) {
	if len(items) == 0 {
		return
	}
	if o.placeFacts != nil {
		ids := make([]string, len(items))
		for i := range items {
			ids[i] = items[i].ID
		}
		spaces, leaders := o.placeFacts(ctx, ids)
		for i := range items {
			e := &items[i]
			if e.Main {
				e.Space, e.SpaceDomain, e.Project = "", "", ""
				continue
			}
			if space, ok := spaces[e.ID]; ok {
				e.Space = space
			}
			if project, ok := leaders[e.ID]; ok {
				e.Space, e.SpaceDomain, e.Project = "", "", project
			}
		}
	}
	if o.spaceDomain == nil {
		return
	}
	domains := map[string]string{}
	for i := range items {
		e := &items[i]
		if e.Main || e.Space == "" {
			e.SpaceDomain = ""
			continue
		}
		dom, ok := domains[e.Space]
		if !ok {
			dom = ResolvedSpaceDomain(e.Space, o.spaceDomain(ctx, e.Space))
			domains[e.Space] = dom
		}
		e.SpaceDomain = dom
	}
}

// Logical is o with the manager's logical conversation index. Non-root physical segments are never listed
// or resolved as independent conversations; their newer activity is folded onto the existing logical root.
// Lookup errors and ambiguous aliases hide the affected row instead of exposing a private segment.
func (o Options) Logical(lookup LogicalLookup, sameMachine func(a, b string) bool) Options {
	o.logical, o.sameMachine = lookup, sameMachine
	return o
}

// ResolveLogicalRoot finds the one public logical conversation containing session across machines. A nil
// conversation and nil error mean an ordinary session. Deleted rows, conflicting roots and ambiguous aliases return
// ErrLogicalUnavailable; an index/read error passes through so the caller can retry rather than negatively cache it.
func ResolveLogicalRoot(lookup LogicalLookup, sameMachine func(a, b string) bool, machines []string, session string) (*db.LogicalConversation, error) {
	if lookup == nil || session == "" {
		return nil, nil
	}
	var found *db.LogicalConversation
	for _, machine := range machines {
		c, err := lookup(machine, session)
		if err != nil {
			if errors.Is(err, db.ErrConversationDeleted) || errors.Is(err, db.ErrConversationEpoch) {
				return nil, ErrLogicalUnavailable
			}
			return nil, err
		}
		if c == nil {
			continue
		}
		if c.Deleted {
			return nil, ErrLogicalUnavailable
		}
		if found != nil {
			sameRoot := found.MachineID == c.MachineID || sameMachine != nil && sameMachine(found.MachineID, c.MachineID)
			if found.SessionID != c.SessionID || !sameRoot {
				return nil, ErrLogicalUnavailable
			}
		}
		found = c
	}
	return found, nil
}

func (o Options) resolveLogicalRoot(session string) (*db.LogicalConversation, error) {
	return ResolveLogicalRoot(o.logical, o.sameMachine, o.machines, session)
}

// SessionPlaces resolves a bounded batch in first-seen order. Empty ids are ignored and exact duplicates collapse.
// Logical roots are resolved first, then all distinct roots' place facts are read in one batch. An unknown id yields
// found=false; a deleted or ambiguous logical mapping is isolated to that item. A whole-index error fails the call.
func (o Options) SessionPlaces(ctx context.Context, ids []wireids.SessionID) (assistantwire.AssistantSessionPlacesResult, error) {
	out := assistantwire.AssistantSessionPlacesResult{Items: []assistantwire.AssistantSessionPlace{}}
	if ids == nil {
		return out, invalidParams(assistantwire.MethodAssistantSessionPlaces, "ids is required")
	}
	if len(ids) > assistantwire.AssistantSessionPlacesMost {
		return out, invalidParams(assistantwire.MethodAssistantSessionPlaces,
			"ids is at most "+strconv.Itoa(assistantwire.AssistantSessionPlacesMost))
	}
	order := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, raw := range ids {
		id := string(raw)
		if strings.TrimSpace(id) == "" || seen[id] {
			continue
		}
		seen[id] = true
		order = append(order, id)
	}
	out.Items = make([]assistantwire.AssistantSessionPlace, len(order))
	usable := make([]bool, len(order))
	logicalRows := make([]*db.LogicalConversation, len(order))
	roots := make([]string, 0, len(order))
	rootSeen := make(map[string]bool, len(order))
	for i, id := range order {
		item := assistantwire.AssistantSessionPlace{ID: wireids.SessionID(id), LogicalID: wireids.SessionID(id)}
		c, err := o.resolveLogicalRoot(id)
		switch {
		case errors.Is(err, ErrLogicalUnavailable):
			out.Items[i] = item
			continue
		case err != nil:
			return out, err
		}
		logicalRows[i] = c
		rootID := id
		if c != nil {
			item.LogicalID, item.Found = wireids.SessionID(c.SessionID), true
			rootID = c.SessionID
		}
		out.Items[i], usable[i] = item, true
		if !rootSeen[rootID] {
			rootSeen[rootID] = true
			roots = append(roots, rootID)
		}
	}
	spaces, leaders := map[string]string{}, map[string]string{}
	if o.placeFacts != nil && len(roots) > 0 {
		spaces, leaders = o.placeFacts(ctx, roots)
	}
	domains := map[string]string{}
	for i := range out.Items {
		if !usable[i] {
			continue
		}
		e := &out.Items[i]
		rawID, root := e.ID.String(), e.LogicalID.String()
		c := logicalRows[i]
		isMain := root == o.main
		project, isLeader := leaders[root]
		space, spaceKnown := spaces[root]
		if isMain {
			isLeader, space, project = false, "", ""
		} else if isLeader {
			space = ""
		}
		if c == nil && !isMain && !isLeader && !spaceKnown {
			continue // not a known conversation: keep found=false and no coordinates
		}

		// The same deletion, guest and extension-trust walls as Run. A hidden item becomes byte-for-byte an unknown
		// id, including its logical_id, so this lookup cannot reveal a private segment-to-root mapping.
		machines := slices.Clone(o.machines)
		if c != nil && c.MachineID != "" && !slices.Contains(machines, c.MachineID) {
			machines = append(machines, c.MachineID)
		}
		hidden := false
		for _, machine := range machines {
			if o.isDeleted != nil && (o.isDeleted(ctx, machine, rawID) || o.isDeleted(ctx, machine, root)) {
				hidden = true
				break
			}
			if o.isGuest != nil && (o.isGuest(ctx, machine, rawID) || o.isGuest(ctx, machine, root)) {
				hidden = true
				break
			}
		}
		if !hidden && o.hidden != nil {
			probe := proto.Session{SessionID: root, Assistant: true, Space: space}
			if c != nil {
				probe.MachineID = c.MachineID
			}
			if !isMain && !isLeader && !spaceKnown {
				// An unlocated logical row must fail closed in logicalRowSpace, never read as the main space.
				probe.LogicalPlaceholder = true
			}
			hidden = o.hidden(ctx, probe)
		}
		if hidden {
			out.Items[i] = assistantwire.AssistantSessionPlace{
				ID: wireids.SessionID(rawID), LogicalID: wireids.SessionID(rawID),
			}
			continue
		}
		e.Found = true
		switch {
		case isMain:
			e.Main, e.Space, e.SpaceDomain, e.Project = true, "", "", ""
		case isLeader:
			e.Space, e.SpaceDomain, e.Project = "", "", project
		case spaceKnown:
			e.Space = space
			if space != "" && o.spaceDomain != nil {
				dom, ok := domains[space]
				if !ok {
					dom = ResolvedSpaceDomain(space, o.spaceDomain(ctx, space))
					domains[space] = dom
				}
				e.SpaceDomain = dom
			}
		}
	}
	return out, nil
}

// Read is o for one request: its window, page and the main conversation's id.
func (o Options) Read(since, until time.Time, limit, offset int, main string) Options {
	o.since, o.until, o.limit, o.offset, o.main = since, until, limit, offset, main
	return o
}

// NeedsScan reports whether the request can reach beyond the live inventory's guarantees.
func NeedsScan(since time.Time, includeArchived bool, now time.Time) bool {
	if includeArchived {
		return true // the live Codex assistant scan hard-skips archived_sessions
	}
	if now.IsZero() {
		now = time.Now()
	}
	return since.Before(now.Add(-LiveWindow))
}

// canonicalKey is the dedup key within one read.
func canonicalKey(canon func(string) string, machine, id string) string {
	if canon == nil {
		canon = func(m string) string { return m }
	}
	return canon(machine) + "\x00" + id
}

// overlayManagerState applies the manager's archive ledger to a node/live row. A node row already carrying
// archived wins; the ledger only adds the mark.
func overlayManagerState(o Options, c proto.Session) proto.Session {
	if !c.Archived && o.isArchived != nil && o.isArchived(c.SessionID) {
		c.Archived = true
	}
	return c
}

// historyRowAllowed applies the visibility, deletion and archive contract to a row fetched from node history.
// It returns the (possibly archive-overlaid) row and whether it may enter the merged list.
func historyRowAllowed(ctx context.Context, o Options, machine string, c proto.Session) (proto.Session, bool) {
	if c.IsDeleted() || c.IsAssistantSubagent() {
		return c, false
	}
	if o.isDeleted != nil && o.isDeleted(ctx, machine, c.SessionID) {
		return c, false
	}
	if o.isGuest != nil && o.isGuest(ctx, machine, c.SessionID) {
		return c, false
	}
	if o.hidden != nil && o.hidden(ctx, c) {
		return c, false
	}
	c = overlayManagerState(o, c)
	if c.Archived && !o.includeArchived {
		return c, false
	}
	return c, true
}

const (
	logicalOrdinary    = iota // not part of a logical conversation
	logicalRoot               // the public logical root on an equivalent machine
	logicalPrivate            // a non-root segment: never an independent conversation
	logicalUnavailable        // deleted or unresolved index state: fail closed
)

func (o Options) classifyLogical(machine, session string) (*db.LogicalConversation, int) {
	if o.logical == nil {
		return nil, logicalOrdinary
	}
	c, err := o.logical(machine, session)
	if err != nil {
		return nil, logicalUnavailable
	}
	if c == nil {
		return nil, logicalOrdinary
	}
	if c.Deleted {
		return c, logicalUnavailable
	}
	if session != c.SessionID {
		return c, logicalPrivate
	}
	sameRootMachine := machine == c.MachineID
	if o.sameMachine != nil {
		sameRootMachine = o.sameMachine(machine, c.MachineID)
	}
	if !sameRootMachine {
		return c, logicalPrivate
	}
	return c, logicalRoot
}

// foldLogicalActivity advances the public root row's timestamp with activity the logical index or any of
// its physical segments knows about. Live rows keep winning on title, archive and origin.
func foldLogicalActivity(root *proto.Session, c *db.LogicalConversation, candidate proto.Session) {
	if c != nil && c.UpdatedAt.After(root.UpdatedAt) {
		root.UpdatedAt = c.UpdatedAt
	}
	if candidate.UpdatedAt.After(root.UpdatedAt) {
		root.UpdatedAt = candidate.UpdatedAt
	}
}

// Run merges the live list with the node history window when needed and returns the paged wire result. The live
// slice is never modified; live rows already passed ownConversations' deletion/guest/hidden/archive filters.
// Logical roots keep one public identity, private segments only contribute newer activity to that root, and an
// unavailable logical index hides history rows instead of degrading to physical-session disclosure.
func Run(ctx context.Context, o Options, live []proto.Session) assistantwire.AssistantConversationsResult {
	merged := make([]proto.Session, 0, len(live))
	at := make(map[string]int, len(live))
	var pendingActivity map[string]time.Time
	recordActivity := func(rootKey string, c *db.LogicalConversation, candidate proto.Session) {
		if i, exists := at[rootKey]; exists {
			foldLogicalActivity(&merged[i], c, candidate)
			return
		}
		latest := candidate.UpdatedAt
		if c != nil && c.UpdatedAt.After(latest) {
			latest = c.UpdatedAt
		}
		if latest.IsZero() {
			return
		}
		if pendingActivity == nil {
			pendingActivity = map[string]time.Time{}
		}
		if latest.After(pendingActivity[rootKey]) {
			pendingActivity[rootKey] = latest
		}
	}
	applyPending := func(rootKey string, row *proto.Session) {
		if t, ok := pendingActivity[rootKey]; ok {
			if t.After(row.UpdatedAt) {
				row.UpdatedAt = t
			}
			delete(pendingActivity, rootKey)
		}
	}
	for _, row := range live {
		c, kind := o.classifyLogical(row.MachineID, row.SessionID)
		if kind == logicalUnavailable {
			continue
		}
		if kind == logicalPrivate {
			recordActivity(canonicalKey(o.canonical, c.MachineID, c.SessionID), c, row)
			continue
		}
		if kind == logicalRoot {
			row.MachineID, row.SessionID = c.MachineID, c.SessionID
			foldLogicalActivity(&row, c, row)
		}
		key := canonicalKey(o.canonical, row.MachineID, row.SessionID)
		if kind == logicalRoot {
			applyPending(key, &row)
		}
		if _, exists := at[key]; !exists {
			at[key] = len(merged)
		}
		merged = append(merged, row)
	}
	seen := make(map[string]bool, len(at))
	for key := range at {
		seen[key] = true
	}
	// add merges one row a computer's history scan or the durable copy has of machine's conversation c.
	add := func(machine string, c proto.Session) {
		logical, kind := o.classifyLogical(machine, c.SessionID)
		if kind == logicalUnavailable {
			return
		}
		allowed, ok := historyRowAllowed(ctx, o, machine, c)
		if !ok {
			return
		}
		if logical != nil {
			rootKey := canonicalKey(o.canonical, logical.MachineID, logical.SessionID)
			if kind == logicalPrivate {
				recordActivity(rootKey, logical, allowed)
				return // activity only; never emit the private physical id
			}
			if i, exists := at[rootKey]; exists {
				foldLogicalActivity(&merged[i], logical, allowed)
			}
			allowed.MachineID, allowed.SessionID = logical.MachineID, logical.SessionID
			foldLogicalActivity(&allowed, logical, allowed)
			applyPending(rootKey, &allowed)
		}
		key := canonicalKey(o.canonical, allowed.MachineID, allowed.SessionID)
		if seen[key] {
			return // the decorated live row wins (titles, archive and origin marks)
		}
		seen[key] = true
		at[key] = len(merged)
		merged = append(merged, allowed)
	}
	if NeedsScan(o.since, o.includeArchived, nowOr(o.now)) {
		for _, machine := range o.machines {
			if o.call == nil {
				break
			}
			rows, err := FetchMachine(ctx, o.call, machine, o.since, o.until)
			if err != nil {
				// A machine's history failure must not fail the whole conversations read: the decorated live
				// list still answers, and the node marks its sources incomplete for callers that query history
				// directly. The extension retries on its daily/backfill cadence.
				continue
			}
			for _, r := range rows {
				c := r.Session
				c.MachineID = machine
				add(machine, c)
			}
		}
		// What no computer has a transcript of any more, from the durable copy (#28304).
		for _, c := range o.storedOnly(ctx, seen) {
			add(c.MachineID, c)
		}
	}
	res := Page(o, merged)
	o.applyPlaces(ctx, res.Items)
	return res
}

// Find locates one conversation for assistant.messages: first in the decorated live list (which the messages
// path loads with includeArchived), then by paging each machine's assistant history over the full window. The
// returned session carries the authoritative logical root identity the items call must use. The same deletion,
// guest, hidden, archive and logical-segment checks as Run apply; the messages path always reads archived
// conversations (Options.IncludeArchived is set by the caller). A private segment or an unreadable logical
// index is ErrNotFound, never a physical id that the logical call later refuses.
func Find(ctx context.Context, o Options, live []proto.Session, id string) (*proto.Session, error) {
	for i := range live {
		if live[i].SessionID != id {
			continue
		}
		c, kind := o.classifyLogical(live[i].MachineID, id)
		if kind == logicalPrivate || kind == logicalUnavailable {
			return nil, ErrNotFound
		}
		found := overlayManagerState(o, live[i])
		if kind == logicalRoot {
			found.MachineID, found.SessionID = c.MachineID, c.SessionID
			foldLogicalActivity(&found, c, found)
		}
		return &found, nil
	}
	if o.call == nil {
		return nil, ErrNotFound
	}
	for _, machine := range o.machines {
		rows, err := FetchMachine(ctx, o.call, machine, time.Time{}, time.Time{})
		if err != nil {
			continue
		}
		for _, r := range rows {
			if r.Session.SessionID != id {
				continue
			}
			c := r.Session
			c.MachineID = machine
			logical, kind := o.classifyLogical(machine, id)
			if kind == logicalPrivate || kind == logicalUnavailable {
				return nil, ErrNotFound
			}
			allowed, ok := historyRowAllowed(ctx, o, machine, c)
			if !ok {
				return nil, ErrNotFound
			}
			if kind == logicalRoot {
				allowed.MachineID, allowed.SessionID = logical.MachineID, logical.SessionID
				foldLogicalActivity(&allowed, logical, allowed)
			}
			return &allowed, nil
		}
	}
	return o.findStored(ctx, id)
}

// findStored is Find's last look: a booked conversation no computer has a transcript of any more, which the durable
// copy holds (#28304). The checks are Find's; reads of it then answer from the copy (durablehistory's Answer).
func (o Options) findStored(ctx context.Context, id string) (*proto.Session, error) {
	if o.kept == nil {
		return nil, ErrNotFound
	}
	for _, c := range o.kept.Booked(ctx) {
		if c.SessionID != id {
			continue
		}
		logical, kind := o.classifyLogical(c.MachineID, id)
		if kind == logicalPrivate || kind == logicalUnavailable {
			return nil, ErrNotFound
		}
		allowed, ok := historyRowAllowed(ctx, o, c.MachineID, c)
		if !ok {
			return nil, ErrNotFound
		}
		stored := o.kept.Stored(ctx, []proto.Session{allowed})
		if len(stored) != 1 {
			return nil, ErrNotFound
		}
		allowed = stored[0]
		if kind == logicalRoot {
			allowed.MachineID, allowed.SessionID = logical.MachineID, logical.SessionID
			foldLogicalActivity(&allowed, logical, allowed)
		}
		return &allowed, nil
	}
	return nil, ErrNotFound
}

// storedOnly are the booked conversations Run has not seen (seen: canonicalKey) that the durable copy holds; one known
// to have been last active before the window is left out unread.
func (o Options) storedOnly(ctx context.Context, seen map[string]bool) []proto.Session {
	if o.kept == nil {
		return nil
	}
	var unseen []proto.Session
	for _, c := range o.kept.Booked(ctx) {
		if !seen[canonicalKey(o.canonical, c.MachineID, c.SessionID)] && (c.UpdatedAt.IsZero() || !c.UpdatedAt.Before(o.since)) {
			unseen = append(unseen, c)
		}
	}
	if len(unseen) == 0 {
		return nil
	}
	return o.kept.Stored(ctx, unseen)
}

// FetchMachine pages one machine's assistant history (sessions.history with assistant:true) until the cursor is
// exhausted or maxHistoryPages is reached. A zero since means the node's year-zero start (the full catalog).
func FetchMachine(ctx context.Context, call CallFunc, machine string, since, until time.Time) ([]historywire.Row, error) {
	var rows []historywire.Row
	cursor := ""
	for range maxHistoryPages {
		params := map[string]any{
			"since":     since.UTC().Format(time.RFC3339Nano),
			"limit":     historywire.MaxLimit,
			"assistant": true,
		}
		if !until.IsZero() {
			params["until"] = until.UTC().Format(time.RFC3339Nano)
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var ans historywire.Answer
		if err := call(ctx, machine, "sessions.history", params, &ans); err != nil {
			return rows, err
		}
		rows = append(rows, ans.Rows...)
		if ans.NextCursor == "" || ans.NextCursor == cursor {
			break
		}
		cursor = ans.NextCursor
	}
	return rows, nil
}

// Page applies the conversation window filters, maps sessions to the extension wire shape, sorts newest first
// and applies offset/limit exactly as the root RPC did before the logic moved here.
func Page(o Options, list []proto.Session) assistantwire.AssistantConversationsResult {
	var hits []assistantwire.AssistantConversation
	for _, c := range list {
		if c.UpdatedAt.Before(o.since) {
			continue
		}
		var started time.Time
		hasStarted := false
		if o.startedAt != nil {
			started, hasStarted = o.startedAt(c.SessionID)
		}
		if !o.until.IsZero() && hasStarted && !started.IsZero() && !started.Before(o.until) {
			continue
		}
		e := assistantwire.AssistantConversation{
			ID:       c.SessionID,
			Title:    OwnTitle(c),
			Main:     c.SessionID == o.main,
			Archived: c.Archived,
			Origin:   c.Origin,
			Updated:  c.UpdatedAt,
		}
		space, project := c.Space, ""
		if e.Main {
			space, project = "", ""
		}
		e.Space, e.Project = space, project
		if o.origins != nil {
			if origin, ok := o.origins(c.SessionID); ok && e.Origin == "" {
				e.Origin = origin
			}
		}
		if e.Origin == "" {
			e.Origin = DefaultOrigin // what the hub cannot tell is the user's (origins.go)
		}
		if hasStarted && !started.IsZero() {
			t := started
			e.Started = &t
		}
		hits = append(hits, e)
	}
	slices.SortStableFunc(hits, func(a, b assistantwire.AssistantConversation) int {
		return b.Updated.Compare(a.Updated)
	})
	res := assistantwire.AssistantConversationsResult{Items: []assistantwire.AssistantConversation{}, Total: len(hits)}
	if o.offset < len(hits) {
		end := min(o.offset+o.limit, len(hits))
		res.Items = hits[o.offset:end]
		if end < len(hits) {
			next := end
			res.NextOffset = &next
		}
	}
	return res
}

// OwnTitle is the conversation title an extension sees: the manager's own title unless it is empty, Claude
// Code's default or the directory name (the node then gives the directory's name or Claude Code's default).
func OwnTitle(c proto.Session) string {
	if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
		return t
	}
	return ""
}

func nowOr(now func() time.Time) time.Time {
	if now != nil {
		return now()
	}
	return time.Now()
}
