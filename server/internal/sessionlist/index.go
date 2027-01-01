// Package sessionlist provides a bounded, in-memory transport index for session
// adapters. It does not know about runtimes, extensions, or persistent storage.
package sessionlist

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"time"
)

const (
	defaultLimit        = 50
	maxLimit            = 200
	maxCache            = 64
	maxSnapshots        = 32
	snapshotTTL         = 5 * time.Minute
	maxJournalRevisions = 4096
	maxJournalChanges   = 16384
)

// Item is an adapter's immutable session projection. ID must be a globally
// unique, opaque composite identifier, including any adapter/machine namespace.
// Source is a filterable attribute, independent of Replace's batch owner key.
// PaneSource is an adapter-supplied origin, independent of Source; this index
// never derives it from transport metadata. Full and Summary should be
// JSON-compatible values. Replace detaches exported
// maps, slices, and pointers; hidden state in custom payload types must be
// immutable. Callers must not mutate payloads concurrently with Replace.
type Item struct {
	ID                                                           string
	Machine, Project, Group, State, Source, Provider, PaneSource string
	// BackgroundWaiting: a working row that only waits on background commands (#6045). It stays in State's count
	// (older apps call it working) and is counted apart in Counts.BackgroundWaiting too.
	BackgroundWaiting bool
	// JustFinished: a seen row whose done turn nobody had looked at, while it is new (proto.WorkState.JustFinished,
	// #9751). It stays in State's count (older apps call it seen) and is counted apart in Counts.JustFinished too.
	JustFinished bool
	// Private: a row a reader with Options.NoPrivate is never shown, in its rows, totals or counts (a health-space
	// conversation, which an extension's token does not see).
	Private bool
	// HiddenByDirectory remains indexed for explicit inspection, but is excluded by default.
	HiddenByDirectory bool
	// Assistant marks a Persona conversation, excluded from the Agents list and active Agent aggregate unless Fold.ListedInAgents is set.
	Assistant bool
	// Subagent marks a delegated subagent session. Under Options.Roots, subagents (including orphans whose parent is
	// archived or not listed) are excluded from the main Agents list so they never leak as top-level rows.
	Subagent bool
	// Archived marks a manager-archived Agent session supplied outside the active index (SearchContext.ArchivedItems
	// or exact archived lookup). Packed alongside the other bools without growing Item.
	Archived bool
	// AgentIntroduced: row was introduced by an Agent rather than opened directly by the user (#19545).
	AgentIntroduced bool
	// Fold is the item's optional per-row metadata: its place in the session hierarchy (#5120) and its open to-do
	// (#6662). Nil for an item with neither, which shows its own State and BackgroundWaiting. It sits behind a pointer
	// to keep Item in its allocation size class: an adapter builds a whole batch as one []Item, as the hub does on every
	// pass.
	Fold       *Fold
	UpdatedAt  time.Time
	SearchText string
	Summary    any
	Full       any
}

// Fold is how an Item folds and the open to-do it is on. Root is the session id (as parent_session_id names it, not the
// composite ID) of the listed parent this item is folded under; RootMachine is that parent's machine id when it lives
// on another computer (empty means the same Machine as this item). State is the state the item shows with the items
// folded under it ("" for its own); BackgroundWaiting is Item.BackgroundWaiting for Options.Roots: none of the items
// folded under it works or needs the user either. Todo is the id of the open to-do the row is on ("" for none): what
// Options.Todo selects and Counts.Todo counts. The adapter knows which to-dos are open; the index only compares ids.
// Options.Roots leaves out the items with a Root (and Subagent orphans) and filters and counts the others by their
// folded state; Options.Under (with UnderMachine) selects the items folded under one parent across machines. SearchAs
// is the ID of the item (Root's) a search with Options.Roots returns a hit in this item as, and SearchSession the
// session id the hit names it by (SearchHit.HitSessionID): the adapter sets both on a side session folded under Root
// (#7944), whose chat is reached from Root's. Like the rest of an Item it is immutable once handed to Replace: copies
// of the item share it.
type Fold struct {
	Root, RootMachine, State, Todo    string
	DirectParent, DirectParentMachine string
	SearchAs, SearchSession           string
	LegacyState                       string
	BackgroundWaiting                 bool
	HasLegacyFold                     bool
	LegacyBackgroundWaiting           bool
	BackgroundUnread                  bool
	BackgroundUnreadSet               bool
	// ListedInAgents marks an eligible Lark-originated assistant conversation moved into the Agents sidebar list (#37843).
	ListedInAgents bool
	// HiddenInAgents marks a conversation-dispatched Agent hidden from the Agents list while staying under its owning conversation (#40686).
	HiddenInAgents bool
	// BotHome marks a bot's open Home Chat (Session.bot.home == true, #42034) so Counts can report BotHomes in the
	// same shape without growing Item past its allocation size class.
	BotHome bool
	// Lead puts the item before those with a lower one, however recent they are, in a view of one provider's items alone
	// (Options.Provider, or a single one of Providers). Every other view keeps to the time.
	Lead uint8
	// UnreadDisplay contains the list-only representations for older clients
	// when the selected Unread group differs from actual origin.
	UnreadDisplay *UnreadDisplay
}

// UnreadDisplay is immutable, shared with frozen pages just like Fold.
type UnreadDisplay struct {
	full, summary json.RawMessage
}

// NewUnreadDisplay keeps the two immutable display encodings of a list row.
func NewUnreadDisplay(full, summary json.RawMessage) *UnreadDisplay {
	return &UnreadDisplay{full: full, summary: summary}
}

// root is the session v is folded under ("" for none).
func (v *Item) root() string {
	if v.Fold == nil {
		return ""
	}
	return v.Fold.Root
}

// rootMachine is the machine of the session v is folded under ("" when not folded).
func (v *Item) rootMachine() string {
	if v.Fold == nil || v.Fold.Root == "" {
		return ""
	}
	if v.Fold.RootMachine != "" {
		return v.Fold.RootMachine
	}
	return v.Machine
}

// isCrossMachineFolded reports whether v is folded under a listed parent on another machine.
func (v *Item) isCrossMachineFolded() bool {
	return v.Fold != nil && v.Fold.Root != "" && v.Fold.RootMachine != "" && v.Fold.RootMachine != v.Machine
}

// isSameMachineFolded reports whether v is folded under a listed parent on its own machine.
func (v *Item) isSameMachineFolded() bool {
	return v.Fold != nil && v.Fold.Root != "" && (v.Fold.RootMachine == "" || v.Fold.RootMachine == v.Machine)
}

// hiddenByRoots reports whether Options.Roots excludes v. When crossMachine is true
// (cross_machine_hierarchy=1), all folded children (same- and cross-machine) and all orphan
// subagents are excluded. Without cross_machine_hierarchy=1, legacy clients do not read
// folded_under_machine_id, so cross-machine folded rows and needs_you orphan subagents stay
// listed so blocked subagents and their approval cards remain reachable.
func (v *Item) hiddenByRoots(crossMachine bool) bool {
	if crossMachine {
		return v.root() != "" || v.Subagent
	}
	if v.isSameMachineFolded() {
		return true
	}
	return v.Subagent && v.root() == "" && v.State != "needs_you"
}

// matchesUnder reports whether v belongs under parent (machine, session): either folded under it
// (all depths) or, for an orphan subagent whose parent is no longer listed (e.g. archived), directly
// naming that parent so the parent's Session Overview can still inspect its subagents.
func (v *Item) matchesUnder(machine, session string) bool {
	if v.Fold == nil {
		return false
	}
	if v.Fold.Root != "" {
		return v.Fold.Root == session && v.rootMachine() == machine
	}
	if v.Subagent && v.Fold.DirectParent != "" {
		pm := v.Fold.DirectParentMachine
		if pm == "" {
			pm = v.Machine
		}
		return v.Fold.DirectParent == session && pm == machine
	}
	return false
}

func (v *Item) backgroundUnread() bool { return v.Fold != nil && v.Fold.BackgroundUnread }

func (v *Item) listedInAgents() bool { return v.Fold != nil && v.Fold.ListedInAgents }

func (v *Item) hiddenInAgents() bool { return v.Fold != nil && v.Fold.HiddenInAgents }

func (v *Item) botHome() bool { return v.Fold != nil && v.Fold.BotHome }

// lead is how far ahead of the others e's item goes: a removal has no item, and no place to keep.
func (e event) lead() uint8 {
	if e.value == nil || e.value.item.Fold == nil {
		return 0
	}
	return e.value.item.Fold.Lead
}

// todo is the open to-do v is on ("" for none).
func (v *Item) todo() string {
	if v.Fold == nil {
		return ""
	}
	return v.Fold.Todo
}

// Options selects a filtered full list or an incremental change list. Limit zero
// means the default. Cursor binds the filters, Summary, and Since, but not Limit.
// ID is an adapter-supplied exact composite identity, not a public query key;
// it selects at most one row and cannot be combined with Cursor or Since.
type Options struct {
	// Search is the runtime palette's opt-in grammar. Context is captured only on
	// the first page; AllowedMachines is an adapter-owned authorization boundary.
	Search                                                                             string
	SearchContext                                                                      *SearchContext
	AllowedMachines                                                                    []string
	Limit                                                                              int
	ID, Cursor, Since, State, Machine, Project, Group, Source, Provider, Q, PaneSource string
	// Providers is the personal-Agent OR-set form of Provider. ParseProviderSets
	// uses it for every nonempty provider value, including a singleton. Values are
	// exact and case-sensitive; order and duplicates do not affect matching, cache
	// keys or cursor bindings. At most 64 supplied values, none empty.
	Providers []string
	// Manager selects the rows of the batches replaced with that owner (ReplaceOwned); like the other filters, a
	// cursor is bound to it. It is the adapter's to set (not a key Parse reads): the adapter knows which owners exist
	// and who may ask for which.
	Manager string
	// Roots (roots=1) leaves the items folded under another (Fold.Root) and orphan subagents out of the rows,
	// totals and every count, and filters and counts the rest by their folded state (Fold.State). When
	// CrossMachineHierarchy (cross_machine_hierarchy=1) is set, cross-machine folded rows and all orphan subagents
	// are folded/hidden too; without it, legacy clients keep cross-machine folded rows and needs_you orphan
	// subagents reachable. Under (parent_session_id, with UnderMachine from parent_machine_id or machine_id)
	// selects the items folded under that parent, all depths; optional Machine filters child rows to one machine
	// when UnderMachine is given. Roots and Under cannot be combined. All bind a cursor.
	Roots                 bool
	CrossMachineHierarchy bool
	Under                 string
	UnderMachine          string
	Summary               bool
	// NoPrivate leaves the Private items out of the rows, the totals and every count; like Manager it is the adapter's
	// to set (who asks), not a key Parse reads, and it binds a cursor as the other filters do.
	NoPrivate bool
	// ProjectUnread is set by the runtime list adapter only for display pages.
	// An exact lookup or a provenance consumer always gets the original row.
	ProjectUnread bool
	// IncludeHidden opts into directory-hidden rows without changing the stored rules.
	IncludeHidden bool
	// IncludeArchived opts into archived Agent rows on exact lookup and ranked search (include_archived=1).
	IncludeArchived bool
	// AgentsOnly excludes assistant and health-space conversations from the filtered view.
	AgentsOnly bool
	// Places (place=["<machine>","<project>"], repeatable) selects the items at any of these machine and project
	// pairs: one project's directories across computers. Spaces (space=["<machine>","<group>"]) does the same by
	// machine and group. An empty key selects the items of that machine without the attribute. Each combines with
	// the other filters and binds a cursor as they do, whatever order its pairs come in. At most maxPlaces each,
	// every pair with a machine.
	Places []Place
	Spaces []Place
	// Todo (todo=<id>) selects the items on that to-do; TodoNone (todo=none) the items on none. Both bind a cursor as
	// the other filters do (#6662).
	Todo string
	// Waiting (waiting=1) selects the items that only wait in the background (BackgroundWaiting, by their folded state
	// with Roots), waiting=0 the others: with state=working, the sidebar's "Waiting in the background" and "Working"
	// quick filters. ExcludePaneSource (exclude_pane_source=<origin>) leaves out the items of that origin (the
	// sidebar's hidden botmux sessions). Both bind a cursor as the other filters do (#6662).
	Waiting           string
	ExcludePaneSource string
	// JustFinished (just_finished=1) selects the Just finished items (Item.JustFinished, by their folded state with
	// Roots: idle), just_finished=0 the others: with state=idle, the web's Just finished and Seen sections (#9751). It
	// binds a cursor as the other filters do.
	JustFinished string
	// AgentIntroduced (agent_introduced=0|1) selects items by Item.AgentIntroduced (#19545): agent_introduced=0 leaves
	// out Agent-introduced rows (e.g. in Unread when quiet mode is on), and agent_introduced=1 selects only them.
	AgentIntroduced  string
	BackgroundUnread string
}

// TodoNone is the todo value that selects the items on no to-do: no to-do id is spelled so ("todo_<hex>").
const TodoNone = "none"

// Page contains transport values rather than adapter-specific session types.
// Total is the filtered membership at Revision, not the number of delta events.
// Sessions and Remove together consume Limit slots in an incremental page.
type Page struct {
	SearchHits map[string]SearchHit `json:"search_hits,omitempty"`
	Sessions   []any                `json:"sessions"`
	Remove     []string             `json:"remove"`
	// Added identifies rows created or newly entering the filter after a delta's baseline, not rows that already
	// matched and only changed. It is always an array so a client can distinguish no additions from an older hub that
	// omits the field (#11801, #16389).
	Added      []string `json:"added"`
	HasMore    bool     `json:"has_more"`
	NextCursor string   `json:"next_cursor,omitempty"`
	Revision   string   `json:"revision"`
	Total      int      `json:"total"`
}

// Counts describes the complete filtered membership, ignoring page size.
// Empty attribute values are counted under the empty string key. PaneSource
// is omitted for adapters that do not supply an origin attribute.
type Counts struct {
	Total   int            `json:"total"`
	Machine map[string]int `json:"machine"`
	// ActiveAgentsByMachine is populated for roots counts, including an empty map for a known zero.
	ActiveAgentsByMachine map[string]int `json:"active_agents_by_machine,omitzero"`
	Project               map[string]int `json:"project"`
	Group                 map[string]int `json:"group"`
	State                 map[string]int `json:"state"`
	PaneSource            map[string]int `json:"pane_source,omitempty"`
	// Todo counts the items by Fold.Todo, "" for the items on no to-do (#6662).
	Todo map[string]int `json:"todo"`
	// BackgroundWaiting: how many of State["working"] only wait in the background (#6045): a client that shows them
	// apart takes them out of its Working count.
	BackgroundWaiting int `json:"background_waiting,omitempty"`
	// JustFinished: how many of State["idle"] are Just finished (#9751): a client that shows them apart takes them out
	// of its Seen count.
	JustFinished int `json:"just_finished,omitempty"`
	// BackgroundUnread counts selective Unread candidates, independent of origin.
	BackgroundUnread int `json:"background_unread,omitempty"`
	// AgentIntroducedUnread: how many of State["unread"] were introduced by an Agent (#19545): clients hiding them in
	// Unread subtract this from State["unread"] and show the hidden count; when off, a non-zero count powers the hint.
	AgentIntroducedUnread int `json:"agent_introduced_unread,omitempty"`
	// HeldNeeds: how many of State["needs_you"] only wait on held non-interrupting cards (P1/P2) for push grading.
	HeldNeeds int `json:"held_needs,omitempty"`
	// SupervisorHeld: how many of State["needs_you"] only wait on cards their task's supervisor holds (a non-question
	// card marked delegating, docs/assistant/unified-entry.md "Asks go to the supervisor first"): not the user's until
	// the supervisor escalates them, so clients take them out of every Needs you count. None of them is in HeldNeeds.
	SupervisorHeld int `json:"supervisor_held,omitempty"`
	// BotHomes counts how many of this view's counted rows are bots' open Home Chats (Session.bot.home == true, #42034),
	// in the same shape as Counts (without Revision or nested BotHomes). Omitted when there are none.
	BotHomes *Counts `json:"bot_homes,omitempty"`
	Revision string  `json:"revision,omitempty"`
}

// PageWithCounts is a page with its view's current counts (with_counts=1): what a separate ?counts=1 read with the
// same filters returns, ignoring since, cursor and limit (#4858; the personal Agents too, #6496).
type PageWithCounts struct {
	Page
	Counts Counts `json:"counts"`
}

// Error lets adapters map invalid_query to HTTP 400 and cursor_expired or
// revision_expired to HTTP 409 without interpreting human-readable messages.
type Error struct {
	Code    string
	message string
}

func (e *Error) Error() string { return e.Code + ": " + e.message }

func failure(code, message string) error { return &Error{Code: code, message: message} }

type record struct {
	searchDocument *searchRecord // lazy immutable projection; Item remains in its allocation class
	item           Item
	search         string
	// owner is the manager its batch was replaced with (ReplaceOwned), "" for none: what filters.Manager selects by.
	// It is the batch's, not an Item attribute, so the items an adapter builds for every update stay the size they were.
	owner string
}

type change struct{ before, after *record }
type journalEntry struct {
	revision uint64
	changes  map[string]change
}

type filters struct {
	ID, State, Machine, Project, Group, Source, Provider, Q, PaneSource, Manager, Under, UnderMachine, Todo, Waiting, ExcludePaneSource, JustFinished, AgentIntroduced, BackgroundUnread string
	// Places and Spaces are Options' as placesKey spells them, Providers as
	// providersKey spells the set, and AllowedMachines as allowedMachineKey
	// spells the authorization allowlist: filters stay comparable.
	Places, Spaces, Providers, AllowedMachines                                                         string
	Roots, CrossMachineHierarchy, NoPrivate, IncludeHidden, IncludeArchived, AgentsOnly, ProjectUnread bool
	// Leads: the view is of one provider's items, which Fold.Lead orders.
	Leads bool
}

type binding struct {
	Search string
	filters
	Summary bool
	Since   string
}

type cacheKey struct {
	filters
	Since string
}

type event struct {
	id      string
	updated time.Time
	value   *record // nil means a removal
	added   bool    // created or newly entering the filter after a delta's baseline; full pages leave this false
}

type result struct {
	searchHits  map[string]rankedHit
	searchTerms []string // the terms a page's evidence is built for
	events      []event
	counts      Counts
	ordered     bool // counts-only views must not be mistaken for an empty ordered list
}

type cacheEntry struct {
	result *result
	used   uint64
}

// countedAt is a filter's counts as of revision, shared with that revision's results: read only.
type countedAt struct {
	counts   Counts
	revision uint64
}

type snapshot struct {
	binding binding
	result  *result
	// members holds the frozen matching records for delta cursor snapshots (Since != ""),
	// where result.events contains only changed/removed items rather than full membership.
	members map[string]*record
	expires time.Time
	ended   bool // before its time (EndCursors)
}

// Index is safe for concurrent use. Its zero value is ready to use; do not copy
// it after first use. Cached views live only for the current revision. Cursors
// retain at most 32 immutable views for five minutes, and the journal retains
// at most 4,096 revisions and 16,384 changed IDs (whole revisions are evicted).
type Index struct {
	mu             sync.Mutex
	epoch          string
	secret         []byte
	revision       uint64
	floor          uint64
	items          map[string]*record
	counts         Counts // current unfiltered counts, maintained on changed records only
	sources        map[string]map[string]*record
	journal        []journalEntry
	journalChanges int
	cache          map[cacheKey]*cacheEntry
	cacheClock     uint64
	counted        map[filters]countedAt // the last counts of at most maxCache filters (carriedCounts)
	snapshots      map[string]*snapshot
	snapshotOrder  []string
	withheld       map[string]map[string]bool // by source, the items no page may have (Withhold)
	// undecoded counts the current records without a search document: a search with none to decode lists none
	// (decodeSearchDocuments).
	undecoded int
	now       func() time.Time // optional clock used by package tests
}

func randomToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("sessionlist: random token: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (i *Index) initialize() {
	if i.epoch != "" {
		return
	}
	i.epoch = randomToken()
	i.secret = []byte(randomToken())
	i.items = make(map[string]*record)
	i.sources = make(map[string]map[string]*record)
	i.cache = make(map[cacheKey]*cacheEntry)
	i.counted = make(map[filters]countedAt)
	i.snapshots = make(map[string]*snapshot)
	i.counts = emptyCounts(i.revisionToken(), false)
	if i.now == nil {
		i.now = time.Now
	}
}

// Revision returns a lightweight highwater token, including an index-specific
// epoch so clients cannot silently reuse tokens after a restart.
func (i *Index) Revision() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.initialize()
	i.pruneSnapshots()
	return i.revisionToken()
}

// Replace atomically replaces one owner's entire batch. Unchanged batches do
// not advance Revision, even if their input order changes. IDs must be nonempty
// and unique within and across owners; violating this adapter contract panics.
func (i *Index) Replace(source string, items []Item) { i.ReplaceOwned(source, "", items) }

// ReplaceOwned is Replace of a batch that belongs to owner (a manager's id, "" for none): Options.Manager selects
// its rows. A batch whose owner changed is a change of every row of it, even when nothing else of them did: each
// leaves the old owner's filtered list as a removal and enters the new owner's.
func (i *Index) ReplaceOwned(source, owner string, items []Item) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.initialize()
	i.pruneSnapshots()
	old := i.sources[source]
	next := make(map[string]*record, len(items))
	changes := make(map[string]change)
	for _, item := range items {
		if item.ID == "" {
			panic("sessionlist: empty item ID")
		}
		if _, exists := next[item.ID]; exists {
			panic("sessionlist: duplicate item ID in batch")
		}
		if existing := i.items[item.ID]; existing != nil && old[item.ID] == nil {
			panic("sessionlist: item ID belongs to another batch owner")
		}
		// Strip monotonic clock data and normalize zones before comparison.
		item.UpdatedAt = item.UpdatedAt.Round(0).UTC()
		previous := old[item.ID]
		if previous != nil && previous.owner == owner && sameItem(&previous.item, &item) {
			next[item.ID] = previous
			continue
		}
		item.Full = clone(item.Full)
		item.Summary = clone(item.Summary)
		r := &record{item: item, search: normalizeQ(item.SearchText), owner: owner}
		next[item.ID] = r
		changes[item.ID] = change{before: previous, after: r}
	}
	for id, previous := range old {
		if next[id] == nil {
			changes[id] = change{before: previous}
		}
	}
	if len(changes) == 0 {
		return
	}
	for id, c := range changes {
		if c.before != nil {
			if !c.before.item.HiddenByDirectory {
				addCount(&i.counts, c.before.item, filters{}, -1)
			}
			if c.before.searchDocument == nil {
				i.undecoded--
			}
		}
		if c.after != nil {
			if !c.after.item.HiddenByDirectory {
				addCount(&i.counts, c.after.item, filters{}, 1)
			}
			i.undecoded++ // a new record: its document is decoded by the first search that reads it
		}
		if c.after == nil {
			delete(i.items, id)
		} else {
			i.items[id] = c.after
		}
	}
	if len(next) == 0 {
		delete(i.sources, source)
	} else {
		i.sources[source] = next
	}
	i.revision++
	i.counts.Revision = i.revisionToken()
	i.journal = append(i.journal, journalEntry{revision: i.revision, changes: changes})
	i.journalChanges += len(changes)
	for len(i.journal) > maxJournalRevisions || i.journalChanges > maxJournalChanges {
		first := i.journal[0]
		i.floor = first.revision
		i.journalChanges -= len(first.changes)
		copy(i.journal, i.journal[1:])
		i.journal[len(i.journal)-1] = journalEntry{}
		i.journal = i.journal[:len(i.journal)-1]
	}
	// Do not retain historical views except bounded cursor snapshots.
	i.cache = make(map[cacheKey]*cacheEntry)
	i.endWithheld(source)
}

// sameItem is reflect.DeepEqual(*a, *b) without walking what is plainly the same: the attributes compared as values,
// a payload that is the very bytes stored (an item Items returned, handed back) by its slice. Anything else, such as
// a payload built again, is left to reflect.DeepEqual.
func sameItem(a, b *Item) bool {
	if !samePayload(a.Full, b.Full) || !samePayload(a.Summary, b.Summary) {
		return false
	}
	x, y := *a, *b
	x.Full, x.Summary, y.Full, y.Summary = nil, nil, nil, nil
	return x == y || reflect.DeepEqual(x, y)
}

func samePayload(a, b any) bool {
	if x, ok := a.(json.RawMessage); ok {
		if y, ok := b.(json.RawMessage); ok && len(x) > 0 && len(x) == len(y) && &x[0] == &y[0] {
			return true
		}
	}
	return reflect.DeepEqual(a, b)
}

// RemoveSource removes an owner's entire batch in one revision.
func (i *Index) RemoveSource(source string) { i.Replace(source, nil) }

// Items returns the current items with the given IDs, in order, and the zero
// Item for an ID the index does not hold, all under one lock. The items are
// copies, but their Full and Summary are the index's own: callers only read
// them, or hand them back to Replace unchanged, which then keeps the record.
func (i *Index) Items(ids []string) []Item {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make([]Item, len(ids))
	for k, id := range ids {
		if r := i.items[id]; r != nil {
			out[k] = r.item
		}
	}
	return out
}

// Withhold has ids be all the items of source that no page may have from now on. A cursor into a result that has one ends, as when its time
// is over, and so does one given while the source still has the item: once a batch without it comes. An item outside the index, as a
// search in the archive has, counts too. Every other cursor goes on.
func (i *Index) Withhold(source string, ids []string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	delete(i.withheld, source)
	if len(ids) == 0 {
		return
	}
	if i.withheld == nil {
		i.withheld = map[string]map[string]bool{}
	}
	i.withheld[source] = make(map[string]bool, len(ids))
	for _, id := range ids {
		i.withheld[source][id] = true
	}
	i.endWithheld(source)
}

func (i *Index) endWithheld(source string) {
	withheld := i.withheld[source]
	if len(withheld) == 0 {
		return
	}
	for _, s := range i.snapshots {
		s.ended = s.ended || slices.ContainsFunc(s.result.events, func(e event) bool {
			// A side session's hit is in the row it folds under, with its words as the evidence.
			return withheld[e.id] || e.value != nil && withheld[ListID(e.value.item.Machine, s.result.searchHits[e.id].HitSessionID)]
		})
	}
}

// EndCursors ends every cursor given so far, as when its time is over: what its next page holds is not to be read any more.
func (i *Index) EndCursors() {
	i.mu.Lock()
	defer i.mu.Unlock()
	for _, s := range i.snapshots { // kept until then, to tell a cursor of another query as before
		s.ended = true
	}
}

func (i *Index) pruneSnapshots() {
	now := i.now()
	for len(i.snapshotOrder) > 0 {
		id := i.snapshotOrder[0]
		if s := i.snapshots[id]; s != nil && now.Before(s.expires) {
			break
		}
		i.dropOldestSnapshot()
	}
}

func (i *Index) dropOldestSnapshot() {
	delete(i.snapshots, i.snapshotOrder[0])
	copy(i.snapshotOrder, i.snapshotOrder[1:])
	i.snapshotOrder[len(i.snapshotOrder)-1] = ""
	i.snapshotOrder = i.snapshotOrder[:len(i.snapshotOrder)-1]
}
