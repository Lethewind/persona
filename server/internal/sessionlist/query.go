package sessionlist

import (
	"context"
	"maps"
	"reflect"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/telemetry"
)

// QueryContext is Query as the sessions list's collect phase, a span in a traced request (telemetry.ListPhase,
// #38442).
func (i *Index) QueryContext(ctx context.Context, options Options) (Page, error) {
	_, collected := telemetry.ListPhase(ctx, telemetry.ListSessions, telemetry.PhaseCollect)
	page, err := i.Query(options)
	collected(len(page.Sessions))
	return page, err
}

// Query returns a full list or, with Since, collapsed changes since a retained
// revision. Continuations are frozen: both their order and revision remain
// unchanged while new batches arrive, even if the original journal is evicted.
func (i *Index) Query(options Options) (Page, error) {
	o, err := validate(options)
	if err != nil {
		return Page{}, err
	}
	var decoded map[*record]decodedDocument
	var archived []*record
	if o.Search != "" && o.Cursor == "" {
		decoded = i.decodeSearchDocuments(o) // before the lock: see decodeSearchDocuments
		archived, err = decodeArchivedSearchDocuments(o)
		if err != nil {
			return Page{}, err
		}
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.initialize()
	i.pruneSnapshots()
	var r *result
	var id string
	var offset int
	if o.Cursor != "" {
		s, snapshotID, position, err := i.cursorSnapshot(o)
		if err != nil {
			return Page{}, err
		}
		r, id, offset = s.result, snapshotID, position
	} else {
		if o.Since != "" {
			if _, err := i.sinceRevision(o.Since); err != nil {
				return Page{}, err
			}
		}
		if o.Search != "" {
			r, err = i.searchResult(o, decoded, archived)
			if err != nil {
				return Page{}, err
			}
		} else {
			r = i.queryResult(o)
		}
		if len(r.events) > o.Limit {
			id = randomToken()
			if len(i.snapshots) == maxSnapshots {
				i.dropOldestSnapshot()
			}
			var members map[string]*record
			if o.Since != "" {
				f := o.filters()
				members = make(map[string]*record, r.counts.Total)
				for itemID, rec := range i.items {
					if f.matches(rec) {
						members[itemID] = rec
					}
				}
			}
			i.snapshots[id] = &snapshot{binding: o.binding(), result: r, members: members, expires: i.now().Add(snapshotTTL)}
			i.snapshotOrder = append(i.snapshotOrder, id)
		}
	}
	end := min(offset+o.Limit, len(r.events))
	p := Page{Sessions: make([]any, 0, end-offset), Remove: make([]string, 0), Added: make([]string, 0), Revision: r.counts.Revision, Total: r.counts.Total, HasMore: end < len(r.events)}
	if o.Search != "" {
		p.SearchHits = make(map[string]SearchHit, end-offset)
	}
	for _, e := range r.events[offset:end] {
		if e.value == nil {
			p.Remove = append(p.Remove, e.id)
			continue
		}
		value := e.value.item.Full
		if o.Summary {
			value = e.value.item.Summary
		}
		if fold := e.value.item.Fold; o.ProjectUnread && fold != nil && fold.UnreadDisplay != nil {
			value = fold.UnreadDisplay.full
			if o.Summary {
				value = fold.UnreadDisplay.summary
			}
		}
		p.Sessions = append(p.Sessions, clone(value))
		if e.added {
			p.Added = append(p.Added, e.id)
		}
		if o.Search != "" {
			ranked := r.searchHits[e.id]
			hit := ranked.SearchHit
			if ranked.snippet != nil {
				hit.Evidence = searchSnippet(*ranked.snippet, r.searchTerms) // only the page's hits: see rankedHit
			}
			p.SearchHits[e.id] = hit
		}
	}
	if p.HasMore {
		p.NextCursor = i.cursorToken(id, end)
	}
	return p, nil
}

// Counts uses the same filtered view as Query. Without Cursor it reports current
// membership, validating Since if supplied; with Cursor it reports that frozen
// view's membership and revision rather than a newer revision.
func (i *Index) Counts(options Options) (Counts, error) {
	if options.Search != "" {
		return Counts{}, failure("invalid_query", "search does not support counts")
	}
	o, err := validate(options)
	if err != nil {
		return Counts{}, err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.initialize()
	i.pruneSnapshots()
	if o.Cursor != "" {
		s, _, _, err := i.cursorSnapshot(o)
		if err != nil {
			return Counts{}, err
		}
		return copyCounts(s.result.counts), nil
	}
	if o.Since != "" {
		if _, err := i.sinceRevision(o.Since); err != nil {
			return Counts{}, err
		}
	}
	return copyCounts(i.countsResult(o.filters()).counts), nil
}

// CountMatchingState counts distinct items named by ids matching options whose state (under Roots) equals state.
func (i *Index) CountMatchingState(options Options, state string, ids []string) (int, error) {
	n, _, err := i.CountMatchingStateWithBotHomes(options, state, ids)
	return n, err
}

// CountMatchingStateWithBotHomes counts distinct items named by ids matching options whose state (under Roots) equals
// state, along with how many of those matched items are bots' open Home Chats (#42034).
func (i *Index) CountMatchingStateWithBotHomes(options Options, state string, ids []string) (total, botHomes int, err error) {
	if len(ids) == 0 {
		return 0, 0, nil
	}
	if options.Search != "" {
		return 0, 0, failure("invalid_query", "search does not support counts")
	}
	o, err := validate(options)
	if err != nil {
		return 0, 0, err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.initialize()
	i.pruneSnapshots()
	f := o.filters()
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	if o.Cursor != "" {
		s, _, _, err := i.cursorSnapshot(o)
		if err != nil {
			return 0, 0, err
		}
		if s.members != nil {
			for id := range want {
				if r := s.members[id]; r != nil && stateOf(r.item, f.Roots, f.CrossMachineHierarchy) == state {
					total++
					if r.item.botHome() {
						botHomes++
					}
				}
			}
			return total, botHomes, nil
		}
		for _, e := range s.result.events {
			if e.value != nil && want[e.value.item.ID] && f.matches(e.value) && stateOf(e.value.item, f.Roots, f.CrossMachineHierarchy) == state {
				total++
				if e.value.item.botHome() {
					botHomes++
				}
			}
		}
		return total, botHomes, nil
	}
	if o.Since != "" {
		if _, err := i.sinceRevision(o.Since); err != nil {
			return 0, 0, err
		}
	}
	for id := range want {
		if r := i.items[id]; r != nil && f.matches(r) && stateOf(r.item, f.Roots, f.CrossMachineHierarchy) == state {
			total++
			if r.item.botHome() {
				botHomes++
			}
		}
	}
	return total, botHomes, nil
}

func copyCounts(c Counts) Counts {
	c.Machine = maps.Clone(c.Machine)
	c.ActiveAgentsByMachine = maps.Clone(c.ActiveAgentsByMachine)
	c.Project = maps.Clone(c.Project)
	c.Group = maps.Clone(c.Group)
	c.State = maps.Clone(c.State)
	c.PaneSource = maps.Clone(c.PaneSource)
	c.Todo = maps.Clone(c.Todo)
	if c.BotHomes != nil {
		bh := copyCounts(*c.BotHomes)
		c.BotHomes = &bh
	}
	return c
}

// MatchesExact reports whether an out-of-index item (such as an archived session during exact lookup)
// satisfies all filters of o.
func (o Options) MatchesExact(item Item, owner string) bool {
	valid, err := validate(o)
	if err != nil {
		return false
	}
	item.UpdatedAt = item.UpdatedAt.Round(0).UTC()
	return valid.filters().matches(&record{item: item, search: normalizeQ(item.SearchText), owner: owner})
}

func (f filters) introduced(v *Item) bool {
	if f.ProjectUnread && v.Fold != nil && (v.Fold.UnreadDisplay != nil || v.Fold.BackgroundUnreadSet) {
		return v.Fold.BackgroundUnread
	}
	return v.AgentIntroduced
}

func (f filters) matches(r *record) bool {
	if r == nil {
		return false
	}
	v := r.item
	todo := v.todo()
	paneSource := f.paneSource(v)
	return (f.ID != "" || f.IncludeHidden || !v.HiddenByDirectory) && (f.ID == "" || f.ID == v.ID) && (!f.NoPrivate || !v.Private) &&
		(!f.AgentsOnly || ((!v.Assistant || v.listedInAgents()) && !v.hiddenInAgents() && !v.Private)) &&
		(!f.Roots || !v.hiddenByRoots(f.CrossMachineHierarchy)) &&
		(f.Under == "" || v.matchesUnder(f.UnderMachine, f.Under)) &&
		(f.State == "" || f.State == stateOf(v, f.Roots, f.CrossMachineHierarchy)) &&
		(f.Machine == "" || f.Machine == v.Machine) &&
		(f.AllowedMachines == "" || inAllowedMachines(f.AllowedMachines, v.Machine)) &&
		(f.Project == "" || f.Project == v.Project) &&
		(f.Places == "" || inPlaces(f.Places, v.Machine, v.Project)) &&
		(f.Spaces == "" || inPlaces(f.Spaces, v.Machine, v.Group)) &&
		(f.Group == "" || f.Group == v.Group) &&
		(f.Source == "" || f.Source == v.Source) &&
		(f.PaneSource == "" || f.PaneSource == paneSource) &&
		(f.ExcludePaneSource == "" || f.ExcludePaneSource != paneSource) &&
		(f.Waiting == "" || (f.Waiting == "1") == waitingOf(v, f.Roots, f.CrossMachineHierarchy)) &&
		(f.JustFinished == "" || (f.JustFinished == "1") == justFinishedOf(v, f.Roots, f.CrossMachineHierarchy)) &&
		(f.BackgroundUnread == "" || (f.BackgroundUnread == "1") == v.backgroundUnread()) &&
		(f.AgentIntroduced == "" || (f.AgentIntroduced == "1") == f.introduced(&v)) &&
		(f.Manager == "" || f.Manager == r.owner) &&
		(f.Provider == "" || f.Provider == v.Provider) &&
		(f.Providers == "" || inProviders(f.Providers, v.Provider)) &&
		(f.Todo == "" || f.Todo == todo || f.Todo == TodoNone && todo == "") &&
		(f.Q == "" || strings.Contains(r.search, f.Q))
}

// sortEvents puts the newest first; with leads, those that go before the others (Fold.Lead) before that.
func sortEvents(events []event, leads bool) {
	sort.Slice(events, func(a, b int) bool {
		if x, y := events[a].lead(), events[b].lead(); leads && x != y {
			return x > y
		}
		if events[a].updated.Equal(events[b].updated) {
			return events[a].id < events[b].id
		}
		return events[a].updated.After(events[b].updated)
	})
}

func (i *Index) cached(key cacheKey) *result {
	entry := i.cache[key]
	if entry == nil {
		return nil
	}
	i.cacheClock++
	entry.used = i.cacheClock
	return entry.result
}

func (i *Index) remember(key cacheKey, r *result) *result {
	if i.cache[key] == nil && len(i.cache) == maxCache {
		var oldestKey cacheKey
		oldest := ^uint64(0)
		for k, entry := range i.cache {
			if entry.used < oldest {
				oldestKey, oldest = k, entry.used
			}
		}
		delete(i.cache, oldestKey)
	}
	i.cacheClock++
	i.cache[key] = &cacheEntry{result: r, used: i.cacheClock}
	return r
}

func emptyCounts(revision string, roots bool) Counts {
	counts := Counts{Machine: make(map[string]int), Project: make(map[string]int), Group: make(map[string]int), State: make(map[string]int), PaneSource: make(map[string]int), Todo: make(map[string]int), Revision: revision}
	if roots {
		counts.ActiveAgentsByMachine = make(map[string]int)
	}
	return counts
}

// stateOf is the state v is filtered and counted by: its folded state for Options.Roots (Fold.State, or
// Fold.LegacyState for legacy roots=1 queries without cross_machine_hierarchy=1 so cross-machine children that
// stay listed separately are not double-counted on their parent).
func stateOf(v Item, roots, crossMachine bool) string {
	if roots && v.Fold != nil {
		if !crossMachine && v.Fold.HasLegacyFold && v.Fold.LegacyState != "" {
			return v.Fold.LegacyState
		}
		if v.Fold.State != "" {
			return v.Fold.State
		}
	}
	return v.State
}

// waitingOf is whether v only waits in the background, as it is filtered and counted: by its folded state for
// Options.Roots (Fold.BackgroundWaiting, or Fold.LegacyBackgroundWaiting for legacy roots=1), its own when it folds none.
func waitingOf(v Item, roots, crossMachine bool) bool {
	if !v.BackgroundWaiting || !roots || v.Fold == nil {
		return v.BackgroundWaiting
	}
	if !crossMachine && v.Fold.HasLegacyFold {
		return v.Fold.LegacyBackgroundWaiting
	}
	return v.Fold.BackgroundWaiting
}

// justFinishedOf is whether v is Just finished, as it is filtered and counted: only while it shows idle (by its folded
// state for Options.Roots: a parent whose children work is not).
func justFinishedOf(v Item, roots, crossMachine bool) bool {
	return v.JustFinished && stateOf(v, roots, crossMachine) == "idle"
}

// The Agents tab filter uses current membership. A saved reference on an offline
// session still describes its origin in general session queries.
func (f filters) paneSource(v Item) string {
	if f.AgentsOnly && v.PaneSource == "terminal" && stateOf(v, f.Roots, f.CrossMachineHierarchy) == "offline" {
		return ""
	}
	return v.PaneSource
}

func addCount(c *Counts, v Item, f filters, delta int) {
	addCountFields(c, v, f, delta)
	if !v.botHome() {
		return
	}
	if c.BotHomes == nil {
		if delta <= 0 {
			return
		}
		bh := emptyCounts("", f.Roots)
		c.BotHomes = &bh
	}
	addCountFields(c.BotHomes, v, f, delta)
	if c.BotHomes.Total <= 0 {
		c.BotHomes = nil
	}
}

func addCountFields(c *Counts, v Item, f filters, delta int) {
	c.Total += delta
	state := stateOf(v, f.Roots, f.CrossMachineHierarchy)
	if f.Roots && (!v.Assistant || v.listedInAgents()) && !v.hiddenInAgents() && state != "offline" {
		c.ActiveAgentsByMachine[v.Machine] += delta
		if c.ActiveAgentsByMachine[v.Machine] == 0 {
			delete(c.ActiveAgentsByMachine, v.Machine)
		}
	}
	if source := f.paneSource(v); source != "" {
		c.PaneSource[source] += delta
		if c.PaneSource[source] == 0 {
			delete(c.PaneSource, source)
		}
	}
	if waitingOf(v, f.Roots, f.CrossMachineHierarchy) {
		c.BackgroundWaiting += delta
	}
	if justFinishedOf(v, f.Roots, f.CrossMachineHierarchy) {
		c.JustFinished += delta
	}
	if state == "unread" && v.backgroundUnread() {
		c.BackgroundUnread += delta
	}
	if state == "unread" && f.introduced(&v) {
		c.AgentIntroducedUnread += delta
	}
	for _, pair := range []struct {
		m   map[string]int
		key string
	}{
		{c.Machine, v.Machine}, {c.Project, v.Project}, {c.Group, v.Group}, {c.State, state}, {c.Todo, v.todo()},
	} {
		pair.m[pair.key] += delta
		if pair.m[pair.key] == 0 {
			delete(pair.m, pair.key)
		}
	}
}

// exactResult deliberately bypasses ordered views and their caches. A miss,
// changed revision or new filter still touches only the selected map entry.
func (i *Index) exactResult(f filters) *result {
	r := &result{counts: emptyCounts(i.revisionToken(), f.Roots), ordered: true}
	if item := i.items[f.ID]; f.matches(item) {
		addCount(&r.counts, item.item, f, 1)
		r.events = []event{{id: f.ID, updated: item.item.UpdatedAt, value: item}}
	}
	return r
}

// countsResult never builds or sorts an ordered list. Unfiltered counts are
// maintained on updates, so a one-row delta does not scan 8,000 unrelated rows
// merely to report Total. Filtered counts are carried forward from their last
// revision, and scanned only when that is not possible or not worth it.
func (i *Index) countsResult(f filters) *result {
	if f.ID != "" {
		return i.exactResult(f)
	}
	key := cacheKey{filters: f}
	if r := i.cached(key); r != nil {
		return r
	}
	var counts Counts
	if f == (filters{}) {
		counts = copyCounts(i.counts)
	} else {
		var ok bool
		if counts, ok = i.carriedCounts(f); !ok {
			counts = emptyCounts(i.revisionToken(), f.Roots)
			for _, item := range i.items {
				if f.matches(item) {
					addCount(&counts, item.item, f, 1)
				}
			}
		}
		i.counted[f] = countedAt{counts: counts, revision: i.revision}
		if len(i.counted) > maxCache {
			clear(i.counted)
		}
	}
	return i.remember(key, &result{counts: counts})
}

// carriedCounts is f's last counts with the changes since applied. ok is false when there are none, when the journal
// no longer goes back to them, or when counting every item again is less work: a change is matched twice.
func (i *Index) carriedCounts(f filters) (counts Counts, ok bool) {
	was, counted := i.counted[f]
	if !counted || was.revision < i.floor {
		return Counts{}, false
	}
	since := i.journal[was.revision-i.floor:] // the journal has one entry for every revision after floor
	changes := 0
	for _, entry := range since {
		if changes += len(entry.changes); 2*changes > len(i.items) {
			return Counts{}, false
		}
	}
	counts = copyCounts(was.counts)
	counts.Revision = i.revisionToken()
	for _, entry := range since {
		for _, c := range entry.changes {
			if f.matches(c.before) {
				addCount(&counts, c.before.item, f, -1)
			}
			if f.matches(c.after) {
				addCount(&counts, c.after.item, f, 1)
			}
		}
	}
	return counts, true
}

func (i *Index) fullResult(f filters) *result {
	if f.ID != "" {
		return i.exactResult(f)
	}
	key := cacheKey{filters: f}
	if r := i.cached(key); r != nil && r.ordered {
		return r
	}
	r := &result{counts: i.countsResult(f).counts, ordered: true}
	for id, item := range i.items {
		if !f.matches(item) {
			continue
		}
		r.events = append(r.events, event{id: id, updated: item.item.UpdatedAt, value: item})
	}
	sortEvents(r.events, key.Leads)
	return i.remember(key, r)
}

func (i *Index) queryResult(o Options) *result {
	if o.Since == "" {
		return i.fullResult(o.filters())
	}
	key := cacheKey{filters: o.filters(), Since: o.Since}
	if r := i.cached(key); r != nil {
		return r
	}
	// Query already validated this baseline. Cursor continuations never touch
	// the journal, so retaining a frozen delta does not retain journal history.
	_, since, _ := parseRevision(o.Since)
	collapsed := make(map[string]change)
	for _, entry := range i.journal {
		if entry.revision <= since {
			continue
		}
		for id, c := range entry.changes {
			if previous, exists := collapsed[id]; exists {
				c.before = previous.before
			}
			collapsed[id] = c
		}
	}
	r := &result{counts: i.countsResult(o.filters()).counts}
	f := o.filters()
	for id, c := range collapsed {
		before, after := f.matches(c.before), f.matches(c.after)
		if after {
			if before && reflect.DeepEqual(c.before.item, c.after.item) {
				continue
			}
			r.events = append(r.events, event{id: id, updated: c.after.item.UpdatedAt, value: c.after, added: !before})
		} else if before {
			updated := c.before.item.UpdatedAt
			if c.after != nil {
				updated = c.after.item.UpdatedAt
			}
			r.events = append(r.events, event{id: id, updated: updated})
		}
	}
	sortEvents(r.events, key.Leads)
	return i.remember(key, r)
}
