package kb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

// Each index contains only the current directory's listing metadata. The
// ranked slice and rows are immutable after publication. No grant is cached.
type entryIndex struct {
	rows    map[string]*indexedEntry
	ranked  []*Entry
	catalog []entryFile
	zone    *time.Location
}

type indexedEntry struct {
	entry       Entry
	files       []entryFile
	usesCatalog bool
}

type entryFile struct {
	path  string
	stamp metaStamp
}

func entryStamp(path string) metaStamp {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return metaStamp{size: -1}
	}
	if err != nil || !info.Mode().IsRegular() {
		return metaStamp{size: -2}
	}
	return stampOf(info)
}

func filesCurrent(files []entryFile) bool {
	for _, f := range files {
		if f.stamp.size == -2 || entryStamp(f.path) != f.stamp {
			return false
		}
	}
	return true
}

// A URL can acquire delivery facts from any chat, even an unlinked one.
// Validate the shared catalog once, only when a project actually uses it.
func (s *Store) catalogVersion(ctx context.Context, old []entryFile) ([]entryFile, bool) {
	ids, _ := s.entityIDs(KindChat)
	if old != nil && len(ids) == len(old) && filesCurrent(old) && slices.EqualFunc(ids, old, func(id string, f entryFile) bool { return id == filepath.Base(filepath.Dir(f.path)) }) {
		return old, false
	}
	files := make([]entryFile, 0, len(ids))
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		path := s.entityPath(KindChat, id)
		files = append(files, entryFile{path, entryStamp(path)})
	}
	return files, true
}

func (s *Store) projectInputs(row *indexedEntry, p *Project) {
	add := func(path string) { row.files = append(row.files, entryFile{path, entryStamp(path)}) }
	for _, name := range []string{"summary.md", "log.md", "memory.jsonl"} {
		add(s.path(KindProject, p.Slug, name))
	}
	for _, id := range p.Chats {
		add(s.entityPath(KindChat, id))
		add(s.path(KindChat, id, "summary.md"))
	}
	for _, ref := range p.Items {
		if k, id, ok := strings.Cut(ref, "/"); ok && (k == KindDoc || k == KindMeeting || k == KindEvent) {
			add(s.entityPath(k, id))
		}
	}
	for _, m := range p.Moments {
		add(filepath.Join(s.momentsDir(), SafeID(m.ID)+".json"))
	}
}

func (e *Engine) indexedEntries(ctx context.Context, kind string) ([]*Entry, error) {
	s := e.Store
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	idx := &s.peopleList
	if kind == KindProject {
		idx = &s.projectList
	}
	ids, err := s.entityIDs(kind)
	if err != nil {
		return nil, err
	}
	zone := s.Zone()
	var catalog []entryFile
	var catalogChanged bool
	if idx.catalog != nil {
		catalog, catalogChanged = s.catalogVersion(ctx, idx.catalog)
	}
	lookup := e.projectSourceLookup()
	// Build replacements separately so a cancelled read never publishes a
	// partial directory or advances the shared dependency version.
	var changes map[string]*indexedEntry
	usesCatalog := false
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		old := idx.rows[id]
		if old != nil && zone == idx.zone && !(old.usesCatalog && catalogChanged) && filesCurrent(old.files) {
			usesCatalog = usesCatalog || old.usesCatalog
			continue
		}
		path := s.entityPath(kind, id)
		row := &indexedEntry{files: []entryFile{{path, entryStamp(path)}}}
		if kind == KindPerson {
			if p, ok := s.Person(id); ok && p.Status != "ignored" {
				row.entry = Entry{Kind: kind, ID: p.ID, Name: p.Name, OneLine: p.Note, Importance: p.Importance, Relevance: p.Relevance, Tags: p.Tags, Updated: p.LastSeen}
				sens, cat := SensitivityOfTagging(p.Tagging)
				applyEntrySensitivity(&row.entry, sens, cat)
			}
		} else if p, ok := s.Project(id); ok && p.Live() {
			s.projectInputs(row, p)
			row.entry = e.projectEntry(p, lookup)
			for _, src := range row.entry.Sources {
				if src.URL != "" {
					row.usesCatalog = true
					usesCatalog = true
					break
				}
			}
		}
		if changes == nil {
			changes = make(map[string]*indexedEntry)
		}
		changes[id] = row
	}
	if usesCatalog && catalog == nil {
		catalog, _ = s.catalogVersion(ctx, nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(changes) == 0 && len(ids) == len(idx.rows) {
		return idx.ranked, nil
	}
	next := entryIndex{rows: make(map[string]*indexedEntry, len(ids)), ranked: make([]*Entry, 0, len(ids)), zone: zone}
	if usesCatalog {
		next.catalog = catalog
	}
	for _, id := range ids {
		row := changes[id]
		if row == nil {
			row = idx.rows[id]
		}
		next.rows[id] = row
		if row.entry.Kind != "" {
			next.ranked = append(next.ranked, &row.entry)
		}
	}
	sort.SliceStable(next.ranked, func(i, j int) bool { return rankedBefore(next.ranked[i], next.ranked[j]) })
	*idx = next
	return next.ranked, nil
}

func copyEntry(en *Entry) Entry {
	out := *en
	if en.Sources != nil || en.Freshness != nil {
		cloneInto(reflect.ValueOf(&out).Elem(), reflect.ValueOf(en).Elem())
	} else {
		out.Tags = slices.Clone(en.Tags)
	}
	return out
}

func (e *Engine) copyIndexedEntries(ctx context.Context, kind string, has func([]string) bool) ([]Entry, error) {
	rows, err := e.indexedEntries(ctx, kind)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, row := range rows {
		if has(row.Tags) {
			out = append(out, copyEntry(row))
		}
	}
	return out, nil
}

// ListPage counts tags over the visible kind before applying query filters.
// Only page rows leave the index. Evidence is scrubbed by the request's reader.
func (e *Engine) ListPage(ctx context.Context, kind, tag string, untitled bool, states []string, since, observed time.Time, offset, limit int, hide func(bool, string) bool) ([]Entry, []string, int, error) {
	var indexed []*Entry
	var rows []Entry
	var err error
	if kind == KindPerson || kind == KindProject {
		indexed, err = e.indexedEntries(ctx, kind)
	} else {
		rows, err = e.ListByBodyStateContext(ctx, kind, "", untitled, states)
	}
	if err != nil {
		return nil, nil, 0, err
	}
	counts := map[string]int{}
	page := make([]Entry, 0, min(max(limit, 0), len(rows)+len(indexed)))
	total := 0
	for i := range len(indexed) + len(rows) {
		if err := ctx.Err(); err != nil {
			return nil, nil, 0, err
		}
		var en *Entry
		if indexed != nil {
			en = indexed[i]
		} else {
			en = &rows[i]
		}
		if hide != nil && hide(en.Sensitive, en.Category) {
			continue
		}
		for _, t := range en.Tags {
			counts[t]++
		}
		if tag != "" && !slices.Contains(en.Tags, tag) || !since.IsZero() && !e.EntryInRange(*en, false, since, time.Time{}) || !observed.IsZero() && EntryObservedAt(*en).Before(observed) {
			continue
		}
		if total >= offset && len(page) < limit {
			page = append(page, copyEntry(en))
		}
		total++
	}
	return page, rankedTags(counts, 30), total, nil
}
